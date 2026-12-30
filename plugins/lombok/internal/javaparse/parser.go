package javaparse

import (
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

type tokKind int

const (
	tokEOF tokKind = iota
	tokIdent
	tokString
	tokChar
	tokNumber
	tokSymbol // single punctuation: { } ( ) [ ] ; , . @ = < > : ? & | + - * / ! ~ ^ %
)

type token struct {
	kind  tokKind
	text  string
	start int
	end   int
}

func tokenize(src string) []token {
	var toks []token
	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		// Whitespace
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' {
			i++
			continue
		}
		// Line comment
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		// Block comment / Javadoc
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			continue
		}
		// Text block """...""" (JLS 3.10.6: handle 4-quote """" and 5-quote """"" endings)
		if c == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
			start := i
			i += 3
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
					// If followed by 1 or 2 more quotes (4-quote or 5-quote ending),
					// the leading 1 or 2 quotes are content and the final 3 close the block.
					extra := 0
					for extra < 2 && i+3+extra < n && src[i+3+extra] == '"' {
						extra++
					}
					i += 3 + extra
					break
				}
				i++
			}
			toks = append(toks, token{kind: tokString, text: src[start:i], start: start, end: i})
			continue
		}
		// String literal
		if c == '"' {
			start := i
			i++
			for i < n && src[i] != '"' && src[i] != '\n' {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				i++
			}
			if i < n && src[i] == '"' {
				i++
			}
			toks = append(toks, token{kind: tokString, text: src[start:i], start: start, end: i})
			continue
		}
		// Char literal
		if c == '\'' {
			start := i
			i++
			for i < n && src[i] != '\'' && src[i] != '\n' {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				i++
			}
			if i < n && src[i] == '\'' {
				i++
			}
			toks = append(toks, token{kind: tokChar, text: src[start:i], start: start, end: i})
			continue
		}
		// Identifier / keyword
		if isIdentStart(c) || c >= 0x80 {
			start := i
			for i < n && (isIdentPart(src[i]) || src[i] >= 0x80) {
				i++
			}
			toks = append(toks, token{kind: tokIdent, text: src[start:i], start: start, end: i})
			continue
		}
		// Number
		if c >= '0' && c <= '9' {
			start := i
			for i < n && (isIdentPart(src[i]) || src[i] == '.') {
				i++
			}
			toks = append(toks, token{kind: tokNumber, text: src[start:i], start: start, end: i})
			continue
		}
		// Single punctuation symbol
		toks = append(toks, token{kind: tokSymbol, text: src[i : i+1], start: i, end: i + 1})
		i++
	}
	return toks
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

var javaModifiers = map[string]bool{
	"public":       true,
	"protected":    true,
	"private":      true,
	"static":       true,
	"final":        true,
	"abstract":     true,
	"synchronized": true,
	"volatile":     true,
	"transient":    true,
	"native":       true,
	"strictfp":     true,
	"default":      true,
	"sealed":       true,
	"non-sealed":   true,
}

type parser struct {
	src       string
	toks      []token
	pos       int
	jf        *model.JavaFile
	importMap map[string]string // simpleName -> FQN
	wildcards []string          // package prefixes like "lombok"
}

// Parse parses a Java source file into a model.JavaFile with accurate UTF-8 spans and LineIndex.
func Parse(path, src string) *model.JavaFile {
	jf := &model.JavaFile{
		Path:      path,
		Text:      src,
		LineIndex: model.NewLineIndex(src),
	}
	p := &parser{
		src:       src,
		toks:      tokenize(src),
		jf:        jf,
		importMap: make(map[string]string),
	}
	p.parseFile()
	return jf
}

func (p *parser) eof() bool {
	return p.pos >= len(p.toks)
}

func (p *parser) peek() token {
	if p.pos >= len(p.toks) {
		return token{kind: tokEOF, start: len(p.src), end: len(p.src)}
	}
	return p.toks[p.pos]
}

func (p *parser) peekAt(delta int) token {
	idx := p.pos + delta
	if idx < 0 || idx >= len(p.toks) {
		return token{kind: tokEOF, start: len(p.src), end: len(p.src)}
	}
	return p.toks[idx]
}

func (p *parser) next() token {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *parser) parseFile() {
	for !p.eof() {
		t := p.peek()
		if t.kind == tokIdent && t.text == "package" {
			p.parsePackage()
			continue
		}
		if t.kind == tokIdent && t.text == "import" {
			p.parseImport()
			continue
		}
		if t.text == ";" {
			p.next()
			continue
		}
		cls := p.tryParseTypeDecl(nil)
		if cls != nil {
			p.jf.Classes = append(p.jf.Classes, cls)
			continue
		}
		// Skip unrecognized top-level token safely to guarantee forward progress.
		p.next()
	}
}

func (p *parser) parsePackage() {
	startTok := p.next() // "package"
	var parts []string
	end := startTok.end
	for !p.eof() {
		t := p.next()
		end = t.end
		if t.text == ";" {
			break
		}
		parts = append(parts, t.text)
	}
	p.jf.Package = strings.Join(parts, "")
	p.jf.PackageSpan = model.Span{Start: startTok.start, End: end}
}

func (p *parser) parseImport() {
	startTok := p.next() // "import"
	isStatic := false
	if p.peek().kind == tokIdent && p.peek().text == "static" {
		isStatic = true
		p.next()
	}
	var parts []string
	end := startTok.end
	for !p.eof() {
		t := p.next()
		end = t.end
		if t.text == ";" {
			break
		}
		parts = append(parts, t.text)
	}
	impPath := strings.Join(parts, "")
	wildcard := strings.HasSuffix(impPath, ".*")
	stmtSpan := model.Span{Start: startTok.start, End: end}
	lineSpan := expandToFullLine(p.src, stmtSpan)
	decl := model.ImportDecl{
		Path:     impPath,
		IsStatic: isStatic,
		Wildcard: wildcard,
		StmtSpan: stmtSpan,
		Span:     lineSpan,
	}
	p.jf.Imports = append(p.jf.Imports, decl)
	if !isStatic {
		if wildcard {
			p.wildcards = append(p.wildcards, strings.TrimSuffix(impPath, ".*"))
		} else if idx := strings.LastIndex(impPath, "."); idx >= 0 {
			simple := impPath[idx+1:]
			p.importMap[simple] = impPath
		}
	}
}

func (p *parser) parseAnnotationsAndModifiers() ([]model.Annotation, []string, int) {
	var annos []model.Annotation
	var mods []string
	firstStart := -1
	for !p.eof() {
		t := p.peek()
		if t.text == "@" {
			// Check for "@interface" (annotation type declaration).
			if p.peekAt(1).kind == tokIdent && p.peekAt(1).text == "interface" {
				break
			}
			a := p.parseAnnotation()
			if firstStart < 0 {
				firstStart = a.Span.Start
			}
			annos = append(annos, a)
			continue
		}
		// Handle Java 17+ "non-sealed" modifier (tokenized as "non", "-", "sealed").
		if t.kind == tokIdent && t.text == "non" && p.peekAt(1).text == "-" && p.peekAt(2).kind == tokIdent && p.peekAt(2).text == "sealed" {
			if firstStart < 0 {
				firstStart = t.start
			}
			p.next()
			p.next()
			p.next()
			mods = append(mods, "non-sealed")
			continue
		}
		if t.kind == tokIdent && javaModifiers[t.text] {
			if firstStart < 0 {
				firstStart = t.start
			}
			mods = append(mods, p.next().text)
			continue
		}
		break
	}
	return annos, mods, firstStart
}

func (p *parser) parseAnnotation() model.Annotation {
	atTok := p.next() // "@"
	var nameParts []string
	end := atTok.end
	if !p.eof() && p.peek().kind == tokIdent {
		t := p.next()
		nameParts = append(nameParts, t.text)
		end = t.end
		for !p.eof() && p.peek().text == "." && p.peekAt(1).kind == tokIdent {
			p.next() // "."
			nt := p.next()
			nameParts = append(nameParts, nt.text)
			end = nt.end
		}
	}
	rawName := strings.Join(nameParts, ".")
	var rawArgs string
	args := make(map[string]string)
	if !p.eof() && p.peek().text == "(" {
		openParen := p.next()
		closeParen := p.skipBalanced("(", ")")
		if closeParen.end > openParen.end {
			rawArgs = strings.TrimSpace(p.src[openParen.end:closeParen.start])
			args = parseAnnotationArgs(rawArgs)
			end = closeParen.end
		}
	}
	simple, fqn := p.resolveAnnotationName(rawName)
	span := model.Span{Start: atTok.start, End: end}
	return model.Annotation{
		Name:       rawName,
		SimpleName: simple,
		FQN:        fqn,
		RawArgs:    rawArgs,
		Args:       args,
		Span:       span,
		LineSpan:   expandToFullLineIfAlone(p.src, span),
	}
}

func (p *parser) resolveAnnotationName(rawName string) (simple string, fqn string) {
	if rawName == "" {
		return "", ""
	}
	// If fully qualified e.g. lombok.Data, lombok.Builder.Default, jakarta.persistence.Entity
	if strings.HasPrefix(rawName, "lombok.") {
		rest := strings.TrimPrefix(rawName, "lombok.")
		if strings.HasPrefix(rest, "extern.") {
			parts := strings.Split(rest, ".")
			return parts[len(parts)-1], rawName
		}
		return rest, rawName
	}
	if strings.Contains(rawName, ".") {
		first := rawName[:strings.IndexByte(rawName, '.')]
		rest := rawName[strings.IndexByte(rawName, '.')+1:]
		if baseFQN, ok := p.importMap[first]; ok {
			return rawName, baseFQN + "." + rest
		}
		// Could be a full FQN like jakarta.persistence.Entity
		if unicode.IsLower(rune(first[0])) {
			parts := strings.Split(rawName, ".")
			return parts[len(parts)-1], rawName
		}
		// Nested annotation like Builder.Default with wildcard import
		for _, w := range p.wildcards {
			if w == "lombok" {
				return rawName, "lombok." + rawName
			}
		}
		return rawName, ""
	}
	if resolved, ok := p.importMap[rawName]; ok {
		return rawName, resolved
	}
	for _, w := range p.wildcards {
		if w == "lombok" && IsKnownLombokSimpleName(rawName) {
			return rawName, "lombok." + rawName
		}
		if w == "lombok.extern.slf4j" && rawName == "Slf4j" {
			return rawName, "lombok.extern.slf4j.Slf4j"
		}
		if w == "lombok.extern.log4j" && (rawName == "Log4j2" || rawName == "Log4j") {
			return rawName, w + "." + rawName
		}
		if w == "lombok.extern.java" && rawName == "Log" {
			return rawName, "lombok.extern.java.Log"
		}
		if w == "lombok.extern.jackson" && rawName == "Jacksonized" {
			return rawName, "lombok.extern.jackson.Jacksonized"
		}
		if (w == "jakarta.persistence" || w == "javax.persistence") && isJPASimpleName(rawName) {
			return rawName, w + "." + rawName
		}
	}
	return rawName, ""
}

func (p *parser) tryParseTypeDecl(parent *model.ClassDecl) *model.ClassDecl {
	saved := p.pos
	annos, mods, firstStart := p.parseAnnotationsAndModifiers()
	t := p.peek()
	kind := ""
	if t.text == "@" && p.peekAt(1).kind == tokIdent && p.peekAt(1).text == "interface" {
		if firstStart < 0 {
			firstStart = t.start
		}
		p.next() // @
		p.next() // interface
		kind = "@interface"
	} else if t.kind == tokIdent && (t.text == "class" || t.text == "interface" || t.text == "enum" || t.text == "record") {
		if firstStart < 0 {
			firstStart = t.start
		}
		kind = p.next().text
	} else {
		p.pos = saved
		return nil
	}

	nameTok := p.peek()
	if nameTok.kind != tokIdent {
		p.pos = saved
		return nil
	}
	p.next()

	// Optional type parameters <T, U>
	typeParams := ""
	if p.peek().text == "<" {
		tpStart := p.peek().start
		p.next()
		endTok := p.skipBalanced("<", ">")
		typeParams = strings.TrimSpace(p.src[tpStart:endTok.end])
	}

	// Optional record components (...)
	if kind == "record" && p.peek().text == "(" {
		p.next()
		p.skipBalanced("(", ")")
	}

	// Parse extends / implements / permits up to '{'
	var extendsBuf, implementsBuf []string
	clause := ""
	for !p.eof() && p.peek().text != "{" && p.peek().text != ";" {
		ct := p.next()
		if ct.kind == tokIdent && (ct.text == "extends" || ct.text == "implements" || ct.text == "permits") {
			clause = ct.text
			continue
		}
		switch clause {
		case "extends":
			extendsBuf = append(extendsBuf, ct.text)
		case "implements":
			implementsBuf = append(implementsBuf, ct.text)
		}
	}

	if p.peek().text != "{" {
		p.pos = saved
		return nil
	}
	openBrace := p.next()
	bodyStartTokPos := p.pos
	closeBrace := p.skipBalanced("{", "}")

	classIndent := lineLeadingIndent(p.src, firstStart)
	unitIndent := model.DetectIndent(p.src, "auto")
	memberIndent := classIndent + unitIndent

	cls := &model.ClassDecl{
		Kind:         kind,
		Name:         nameTok.text,
		TypeParams:   typeParams,
		Extends:      strings.TrimSpace(strings.Join(extendsBuf, " ")),
		Implements:   strings.TrimSpace(strings.Join(implementsBuf, " ")),
		Annotations:  annos,
		Modifiers:    mods,
		Indent:       classIndent,
		MemberIndent: memberIndent,
		Span:         model.Span{Start: firstStart, End: closeBrace.end},
		HeaderSpan:   model.Span{Start: firstStart, End: openBrace.end},
		NameSpan:     model.Span{Start: nameTok.start, End: nameTok.end},
		OpenBrace:    openBrace.start,
		CloseBrace:   closeBrace.start,
		Parent:       parent,
	}
	p.jf.AllClasses = append(p.jf.AllClasses, cls)

	// Parse class body members
	bodyEndTokPos := p.pos - 1 // token index of matching '}'
	if bodyEndTokPos >= bodyStartTokPos {
		sub := &parser{
			src:       p.src,
			toks:      p.toks[bodyStartTokPos:bodyEndTokPos],
			pos:       0,
			jf:        p.jf,
			importMap: p.importMap,
			wildcards: p.wildcards,
		}
		sub.parseClassBody(cls)
	}
	return cls
}

func (p *parser) parseClassBody(cls *model.ClassDecl) {
	// For enums, skip enum constants before ';' if present.
	if cls.Kind == "enum" {
		p.skipEnumConstants()
	}

	for !p.eof() {
		t := p.peek()
		if t.text == ";" {
			p.next()
			continue
		}
		// Static or instance initializer block: static { ... } or { ... }
		if t.text == "{" {
			p.next()
			p.skipBalanced("{", "}")
			continue
		}
		if t.kind == tokIdent && t.text == "static" && p.peekAt(1).text == "{" {
			p.next()
			p.next()
			p.skipBalanced("{", "}")
			continue
		}

		saved := p.pos
		annos, mods, firstStart := p.parseAnnotationsAndModifiers()
		if p.eof() {
			break
		}

		// Nested class / interface / enum / record
		nt := p.peek()
		if (nt.text == "@" && p.peekAt(1).text == "interface") ||
			(nt.kind == tokIdent && (nt.text == "class" || nt.text == "interface" || nt.text == "enum" || nt.text == "record")) {
			p.pos = saved
			if nested := p.tryParseTypeDecl(cls); nested != nil {
				cls.Nested = append(cls.Nested, nested)
				continue
			}
			p.next()
			continue
		}

		// Static initializer block with annotations/mods? Skip if '{' follows directly.
		if nt.text == "{" {
			p.next()
			p.skipBalanced("{", "}")
			continue
		}

		// Optional method/constructor type parameters <T>
		typeParams := ""
		if nt.text == "<" {
			if firstStart < 0 {
				firstStart = nt.start
			}
			tpStart := nt.start
			p.next()
			endTok := p.skipBalanced("<", ">")
			typeParams = strings.TrimSpace(p.src[tpStart:endTok.end])
		}

		// Constructor: ClassName(...)
		if p.peek().kind == tokIdent && p.peek().text == cls.Name && p.peekAt(1).text == "(" {
			ctorNameTok := p.next()
			if firstStart < 0 {
				firstStart = ctorNameTok.start
			}
			params := p.parseParamList()
			// Optional throws clause
			for !p.eof() && p.peek().text != "{" && p.peek().text != ";" {
				p.next()
			}
			bodyText := ""
			endPos := ctorNameTok.end
			headerEnd := endPos
			if p.peek().text == "{" {
				ob := p.next()
				headerEnd = ob.end
				cb := p.skipBalanced("{", "}")
				bodyText = p.src[ob.end:cb.start]
				endPos = cb.end
			} else if p.peek().text == ";" {
				endPos = p.next().end
				headerEnd = endPos
			}
			span := model.Span{Start: firstStart, End: endPos}
			cls.Constructors = append(cls.Constructors, model.ConstructorDecl{
				Annotations: annos,
				Modifiers:   mods,
				Name:        ctorNameTok.text,
				Params:      params,
				Body:        bodyText,
				Span:        span,
				LineSpan:    expandToFullLine(p.src, span),
				HeaderSpan:  model.Span{Start: firstStart, End: headerEnd},
			})
			p.updateMemberIndent(cls, firstStart)
			continue
		}

		// Otherwise parse a type expression (for field or method return type).
		typeStartTok := p.peek()
		if firstStart < 0 {
			firstStart = typeStartTok.start
		}
		typeStr, ok := p.parseTypeExpr()
		if !ok || p.eof() || p.peek().kind != tokIdent {
			// Skip to next ';' or '}' to recover safely.
			p.recoverMember()
			continue
		}
		memberNameTok := p.next()

		// Method: followed by '('
		if p.peek().text == "(" {
			params := p.parseParamList()
			// Optional array brackets on return type (rare Java syntax) or throws clause or default value
			for !p.eof() && p.peek().text != "{" && p.peek().text != ";" {
				p.next()
			}
			bodyText := ""
			hasBody := false
			endPos := memberNameTok.end
			if p.peek().text == "{" {
				ob := p.next()
				cb := p.skipBalanced("{", "}")
				bodyText = p.src[ob.end:cb.start]
				hasBody = true
				endPos = cb.end
			} else if p.peek().text == ";" {
				endPos = p.next().end
			}
			span := model.Span{Start: firstStart, End: endPos}
			cls.Methods = append(cls.Methods, model.MethodDecl{
				Annotations: annos,
				Modifiers:   mods,
				TypeParams:  typeParams,
				ReturnType:  typeStr,
				Name:        memberNameTok.text,
				Params:      params,
				Body:        bodyText,
				HasBody:     hasBody,
				Span:        span,
				LineSpan:    expandToFullLine(p.src, span),
				NameSpan:    model.Span{Start: memberNameTok.start, End: memberNameTok.end},
			})
			p.updateMemberIndent(cls, firstStart)
			continue
		}

		// Field declaration: may have C-style array brackets [], optional '= init', and possibly comma-separated declarators
		p.parseFieldRest(cls, annos, mods, firstStart, typeStr, memberNameTok)
		p.updateMemberIndent(cls, firstStart)
	}
}

func (p *parser) updateMemberIndent(cls *model.ClassDecl, firstStart int) {
	if indent := lineLeadingIndent(p.src, firstStart); len(indent) > len(cls.Indent) {
		cls.MemberIndent = indent
	}
}

func (p *parser) skipEnumConstants() {
	// Enum constants appear before the first top-level ';' inside the enum body.
	// If there is no ';' at depth 0, there are no member declarations after constants.
	depth := 0
	for i := p.pos; i < len(p.toks); i++ {
		tx := p.toks[i].text
		switch tx {
		case "(", "{", "[":
			depth++
		case ")", "}", "]":
			if depth > 0 {
				depth--
			}
		case ";":
			if depth == 0 {
				p.pos = i + 1
				return
			}
		}
	}
	// No semicolon found -> entire enum body is constants.
	p.pos = len(p.toks)
}

func (p *parser) parseFieldRest(
	cls *model.ClassDecl,
	annos []model.Annotation,
	mods []string,
	firstStart int,
	baseType string,
	firstName token,
) {
	type declarator struct {
		nameTok  token
		typeStr  string
		initStr  string
		hasInit  bool
		initSpan model.Span
	}

	var decls []declarator
	curName := firstName
	for {
		curType := baseType
		for p.peek().text == "[" && p.peekAt(1).text == "]" {
			p.next()
			p.next()
			curType += "[]"
		}
		hasInit := false
		initStr := ""
		var initSpan model.Span
		if p.peek().text == "=" {
			hasInit = true
			eqTok := p.next()
			initSpanStart := eqTok.start
			for initSpanStart > 0 && (p.src[initSpanStart-1] == ' ' || p.src[initSpanStart-1] == '\t') {
				initSpanStart--
			}
			initStart := eqTok.end
			initEnd := initStart
			depth := 0
			angleDepth := 0
			for !p.eof() {
				t := p.peek()
				if depth == 0 && angleDepth == 0 {
					if t.text == ";" {
						break
					}
					if t.text == "," && p.isMultiVarComma() {
						break
					}
				}
				switch t.text {
				case "(", "{", "[":
					depth++
				case ")", "}", "]":
					if depth > 0 {
						depth--
					}
				case "<":
					if depth == 0 && p.looksLikeGenericTypeArgs() {
						angleDepth++
					}
				case ">":
					if depth == 0 && angleDepth > 0 {
						angleDepth--
					}
				}
				initEnd = t.end
				p.next()
			}
			initStr = strings.TrimSpace(p.src[initStart:initEnd])
			initSpan = model.Span{Start: initSpanStart, End: initEnd}
		}
		decls = append(decls, declarator{
			nameTok:  curName,
			typeStr:  curType,
			initStr:  initStr,
			hasInit:  hasInit,
			initSpan: initSpan,
		})
		if p.peek().text == "," {
			p.next()
			if p.peek().kind == tokIdent {
				curName = p.next()
				continue
			}
		}
		break
	}
	endPos := firstName.end
	if p.peek().text == ";" {
		endPos = p.next().end
	} else {
		p.recoverMember()
		if p.pos > 0 {
			endPos = p.toks[p.pos-1].end
		}
	}

	fullSpan := model.Span{Start: firstStart, End: endPos}
	lineSpan := expandToFullLine(p.src, fullSpan)
	multi := len(decls) > 1
	for _, d := range decls {
		cls.Fields = append(cls.Fields, model.FieldDecl{
			Annotations:  annos,
			Modifiers:    mods,
			Type:         d.typeStr,
			Name:         d.nameTok.text,
			Initializer:  d.initStr,
			HasInit:      d.hasInit,
			InitSpan:     d.initSpan,
			MultiDeclar:  multi,
			Span:         fullSpan,
			DeclLineSpan: lineSpan,
			NameSpan:     model.Span{Start: d.nameTok.start, End: d.nameTok.end},
		})
	}
}

// isMultiVarComma reports whether the current ',' token begins another field declarator
// (`<ident> ('[' ']')* ('=' | ',' | ';')`) rather than a comma inside a generic argument list.
func (p *parser) isMultiVarComma() bool {
	if p.peek().text != "," {
		return false
	}
	idx := 1
	if p.peekAt(idx).kind != tokIdent {
		return false
	}
	idx++
	for p.peekAt(idx).text == "[" && p.peekAt(idx+1).text == "]" {
		idx += 2
	}
	next := p.peekAt(idx).text
	return next == "=" || next == "," || next == ";"
}

// looksLikeGenericTypeArgs performs a bounded lookahead from '<' to distinguish generic
// type arguments (e.g. `new HashMap<String, Integer>()`) from a less-than comparison (`a < b`).
func (p *parser) looksLikeGenericTypeArgs() bool {
	if p.peek().text != "<" {
		return false
	}
	depth := 1
	for delta := 1; p.pos+delta < len(p.toks); delta++ {
		t := p.peekAt(delta)
		switch t.text {
		case "<":
			depth++
		case ">":
			depth--
			if depth == 0 {
				return true
			}
		case ",", ".", "?", "[", "]", "@", "&":
			continue
		default:
			if t.kind == tokIdent {
				continue
			}
			// Any other operator/literal/delimiter (e.g. ';', '(', ')', '+', '-', '=', '==')
			// means this '<' is not a generic type argument list.
			return false
		}
	}
	return false
}

func (p *parser) parseTypeExpr() (string, bool) {
	if p.eof() {
		return "", false
	}
	// Skip type-use annotations on types (e.g. @Nullable String)
	for p.peek().text == "@" {
		p.parseAnnotation()
	}
	if p.peek().kind != tokIdent {
		return "", false
	}
	start := p.peek().start
	end := p.next().end

	// Dotted qualified type names and generic arguments: java.util.Map<String, List<User>>
	for !p.eof() {
		if p.peek().text == "." && p.peekAt(1).kind == tokIdent {
			p.next()
			end = p.next().end
			continue
		}
		if p.peek().text == "<" {
			p.next()
			gt := p.skipBalanced("<", ">")
			end = gt.end
			continue
		}
		if p.peek().text == "[" && p.peekAt(1).text == "]" {
			p.next()
			end = p.next().end
			continue
		}
		if p.peek().text == "." && p.peekAt(1).text == "." && p.peekAt(2).text == "." {
			p.next()
			p.next()
			end = p.next().end
			continue
		}
		break
	}
	return normalizeWhitespace(p.src[start:end]), true
}

func (p *parser) parseParamList() []model.ParamDecl {
	var params []model.ParamDecl
	if p.peek().text != "(" {
		return params
	}
	p.next() // '('
	for !p.eof() && p.peek().text != ")" {
		paramStart := p.peek().start
		var annos []model.Annotation
		isFinal := false
		for !p.eof() {
			if p.peek().text == "@" {
				annos = append(annos, p.parseAnnotation())
				continue
			}
			if p.peek().kind == tokIdent && p.peek().text == "final" {
				isFinal = true
				p.next()
				continue
			}
			break
		}
		typeStr, ok := p.parseTypeExpr()
		if !ok {
			// Skip until ',' or ')'
			for !p.eof() && p.peek().text != "," && p.peek().text != ")" {
				p.next()
			}
			if p.peek().text == "," {
				p.next()
			}
			continue
		}
		name := ""
		endPos := p.peek().start
		if p.peek().kind == tokIdent {
			nt := p.next()
			name = nt.text
			endPos = nt.end
			// C-style array brackets after param name: String args[]
			for p.peek().text == "[" && p.peekAt(1).text == "]" {
				p.next()
				endPos = p.next().end
				typeStr += "[]"
			}
		}
		params = append(params, model.ParamDecl{
			Annotations: annos,
			IsFinal:     isFinal,
			Type:        typeStr,
			Name:        name,
			Span:        model.Span{Start: paramStart, End: endPos},
		})
		if p.peek().text == "," {
			p.next()
		} else {
			break
		}
	}
	if p.peek().text == ")" {
		p.next()
	}
	return params
}

func (p *parser) skipBalanced(openSym, closeSym string) token {
	depth := 1
	var last token
	for !p.eof() && depth > 0 {
		t := p.next()
		last = t
		if t.text == openSym {
			depth++
		} else if t.text == closeSym {
			depth--
		}
	}
	return last
}

func (p *parser) recoverMember() {
	depth := 0
	for !p.eof() {
		t := p.next()
		switch t.text {
		case "{":
			depth++
		case "}":
			if depth == 0 {
				return
			}
			depth--
			if depth == 0 {
				return
			}
		case ";":
			if depth == 0 {
				return
			}
		}
	}
}

// parseAnnotationArgs splits top-level comma-separated key=value pairs or a single positional value.
func parseAnnotationArgs(raw string) map[string]string {
	out := make(map[string]string)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out
	}
	parts := splitTopLevel(trimmed, ',')
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		eqIdx := findTopLevelChar(part, '=')
		if eqIdx > 0 {
			k := strings.TrimSpace(part[:eqIdx])
			v := strings.TrimSpace(part[eqIdx+1:])
			out[k] = v
		} else if len(parts) == 1 {
			out["value"] = part
		}
	}
	return out
}

func splitTopLevel(s string, sep byte) []string {
	var parts []string
	start := 0
	paren, brace, bracket := 0, 0, 0
	inStr := false
	inChar := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		if inChar {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '\'' {
				inChar = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '\'':
			inChar = true
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		default:
			if c == sep && paren == 0 && brace == 0 && bracket == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func findTopLevelChar(s string, target byte) int {
	paren, brace, bracket := 0, 0, 0
	inStr := false
	inChar := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		if inChar {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '\'' {
				inChar = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '\'':
			inChar = true
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		default:
			if c == target && paren == 0 && brace == 0 && bracket == 0 {
				return i
			}
		}
	}
	return -1
}

func expandToFullLine(src string, s model.Span) model.Span {
	start := s.Start
	for start > 0 && (src[start-1] == ' ' || src[start-1] == '\t') {
		start--
	}
	end := s.End
	for end < len(src) && (src[end] == ' ' || src[end] == '\t') {
		end++
	}
	if end < len(src) && src[end] == '\r' {
		end++
	}
	if end < len(src) && src[end] == '\n' {
		end++
	}
	return model.Span{Start: start, End: end}
}

func expandToFullLineIfAlone(src string, s model.Span) model.Span {
	// Check if there are only spaces/tabs before s.Start on its line, and only spaces/tabs before newline after s.End.
	lineStart := s.Start
	for lineStart > 0 && src[lineStart-1] != '\n' {
		if src[lineStart-1] != ' ' && src[lineStart-1] != '\t' {
			return s
		}
		lineStart--
	}
	lineEnd := s.End
	for lineEnd < len(src) && src[lineEnd] != '\n' && src[lineEnd] != '\r' {
		if src[lineEnd] != ' ' && src[lineEnd] != '\t' {
			return s
		}
		lineEnd++
	}
	if lineEnd < len(src) && src[lineEnd] == '\r' {
		lineEnd++
	}
	if lineEnd < len(src) && src[lineEnd] == '\n' {
		lineEnd++
	}
	return model.Span{Start: lineStart, End: lineEnd}
}

func lineLeadingIndent(src string, offset int) string {
	if offset < 0 {
		offset = 0
	}
	if offset > len(src) {
		offset = len(src)
	}
	lineStart := offset
	for lineStart > 0 && src[lineStart-1] != '\n' {
		lineStart--
	}
	i := lineStart
	for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	return src[lineStart:i]
}

func normalizeWhitespace(s string) string {
	fields := strings.Fields(s)
	res := strings.Join(fields, " ")
	res = strings.ReplaceAll(res, " <", "<")
	res = strings.ReplaceAll(res, "< ", "<")
	res = strings.ReplaceAll(res, " >", ">")
	res = strings.ReplaceAll(res, " ,", ",")
	res = strings.ReplaceAll(res, " []", "[]")
	res = strings.ReplaceAll(res, " . ", ".")
	return res
}
