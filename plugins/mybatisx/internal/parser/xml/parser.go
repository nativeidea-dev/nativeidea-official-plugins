package xmlparser

import (
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

// CursorContextKind classifies what construct the cursor sits inside in a Mapper XML file.
type CursorContextKind int

const (
	CursorNone CursorContextKind = iota
	CursorTagName
	CursorAttrName
	CursorAttrValue
	CursorPlaceholderExpr // inside #{...} or ${...} before comma
	CursorPlaceholderAttr // inside #{expr, ...} after comma (jdbcType/mode/typeHandler)
	CursorOgnlTest        // inside <if test="..."> or <when test="...">
)

// CursorContext describes the XML/MyBatis completion or definition context at a cursor offset.
type CursorContext struct {
	Kind         CursorContextKind
	TagName      string
	AttrName     string
	AttrValue    string
	Prefix       string // text from start of current token up to cursor
	StatementID  string
	Placeholder  *model.XMLPlaceholder
	ReplaceStart int
	ReplaceEnd   int
	CursorOffset int
}

// Parse parses a MyBatis Mapper XML document with full fault tolerance (never panics on
// unclosed tags, incomplete attributes, or half-typed placeholders).
func Parse(filePath, text string) *model.XMLMapper {
	return parseXML(filePath, text, false, nil)
}

// ParseForIndex parses a MyBatis Mapper XML document into a compact representation for
// long-lived workspace indexing. Per-file cursor details (placeholders, foreach, bind,
// ofType/javaType attr refs) are omitted and parsed on demand from live document text,
// and all retained strings are detached/interned so zero slices pin the raw XML buffer.
func ParseForIndex(filePath, text string, intern *model.StringInterner) *model.XMLMapper {
	return parseXML(filePath, text, true, intern)
}

func parseXML(filePath, text string, forIndex bool, intern *model.StringInterner) *model.XMLMapper {
	li := model.NewLineIndex(text)
	m := &model.XMLMapper{
		FilePath:        intern.Intern(filePath),
		CloseTagOffset:  len(text),
		CloseTagPos:     li.OffsetToPos(len(text)),
		EndsWithNewline: len(text) > 0 && text[len(text)-1] == '\n',
	}

	var curStmt *model.XMLStatement
	var curSQLFrag *model.XMLSqlFragment
	var curResultMap *model.XMLResultMap
	var foreachStack []int // indices into curStmt.ForeachBlocks

	n := len(text)
	i := 0
	for i < n {
		// Inside a statement body, scan #{...} and ${...} as we pass text runs.
		if text[i] != '<' {
			if !forIndex && curStmt != nil && (text[i] == '#' || text[i] == '$') && i+1 < n && text[i+1] == '{' {
				ph, next := parsePlaceholder(text, i, li, curStmt.ID, intern)
				curStmt.Placeholders = append(curStmt.Placeholders, ph)
				i = next
				continue
			}
			i++
			continue
		}

		// XML comment: <!-- ... -->
		if strings.HasPrefix(text[i:], "<!--") {
			end := strings.Index(text[i+4:], "-->")
			if end < 0 {
				break
			}
			i = i + 4 + end + 3
			continue
		}

		// CDATA section: <![CDATA[ ... ]]> (MyBatis evaluates #{}/${} inside CDATA!)
		if strings.HasPrefix(text[i:], "<![CDATA[") {
			bodyStart := i + len("<![CDATA[")
			endRel := strings.Index(text[bodyStart:], "]]>")
			bodyEnd := n
			nextI := n
			if endRel >= 0 {
				bodyEnd = bodyStart + endRel
				nextI = bodyEnd + 3
			}
			if !forIndex && curStmt != nil {
				scanPlaceholdersInSpan(text, bodyStart, bodyEnd, li, curStmt, intern)
			}
			i = nextI
			continue
		}

		// Processing instruction / DOCTYPE: <?...?> or <!DOCTYPE ...>
		if i+1 < n && (text[i+1] == '?' || text[i+1] == '!') {
			end := findTagEnd(text, i+2)
			if end < 0 {
				break
			}
			i = end + 1
			continue
		}

		// Closing tag: </name>
		if i+1 < n && text[i+1] == '/' {
			nameStart := skipSpaces(text, i+2)
			nameEnd := scanTagName(text, nameStart)
			tagName := strings.ToLower(text[nameStart:nameEnd])
			tagClose := findTagEnd(text, nameEnd)
			nextI := n
			if tagClose >= 0 {
				nextI = tagClose + 1
			}
			switch tagName {
			case "mapper":
				m.CloseTagOffset = i
				m.CloseTagPos = li.OffsetToPos(i)
				m.HasCloseTag = true
			case "select", "insert", "update", "delete":
				if curStmt != nil && curStmt.Tag == tagName {
					curStmt.InnerEnd = i
					curStmt.EndOffset = nextI
					curStmt.PreviewSnippet = model.ExtractInnerSnippet(text, curStmt.InnerStart, curStmt.InnerEnd, 360)
					curStmt = nil
					foreachStack = nil
				}
			case "sql":
				if curSQLFrag != nil {
					curSQLFrag.InnerEnd = i
					curSQLFrag.EndOffset = nextI
					curSQLFrag.PreviewSnippet = model.ExtractInnerSnippet(text, curSQLFrag.InnerStart, curSQLFrag.InnerEnd, 320)
					curSQLFrag = nil
				}
			case "resultmap":
				if curResultMap != nil {
					curResultMap.EndOffset = nextI
					curResultMap = nil
				}
			case "foreach":
				if !forIndex && curStmt != nil && len(foreachStack) > 0 {
					idx := foreachStack[len(foreachStack)-1]
					foreachStack = foreachStack[:len(foreachStack)-1]
					curStmt.ForeachBlocks[idx].CloseOffset = nextI
				}
			}
			i = nextI
			continue
		}

		// Opening tag: <name attr="val" ... [/]>
		nameStart := i + 1
		if nameStart >= n || !isTagNameStart(text[nameStart]) {
			i++
			continue
		}
		nameEnd := scanTagName(text, nameStart)
		tagName := strings.ToLower(text[nameStart:nameEnd])
		attrs, tagEnd, selfClosing := parseTagAttrs(text, nameEnd, li)
		nextI := n
		if tagEnd >= 0 {
			nextI = tagEnd + 1
		}
		tagRange := li.RangeFromOffsets(i, nextI)

		switch tagName {
		case "mapper":
			m.IsMapper = true
			m.MapperTagRange = tagRange
			if ns, ok := attrs["namespace"]; ok {
				m.Namespace = intern.Intern(ns.Value)
				m.NamespaceRange = ns.ValueRange
			}
		case "select", "insert", "update", "delete":
			stmt := &model.XMLStatement{
				Tag:         intern.Intern(tagName),
				TagRange:    tagRange,
				StartOffset: i,
				InnerStart:  nextI,
				InnerEnd:    n,
				EndOffset:   n,
			}
			if a, ok := attrs["id"]; ok {
				stmt.ID = intern.Intern(a.Value)
				stmt.IDRange = a.ValueRange
			}
			if a, ok := attrs["resulttype"]; ok {
				stmt.ResultType = intern.Intern(a.Value)
				stmt.ResultTypeRange = a.ValueRange
			}
			if a, ok := attrs["resultmap"]; ok {
				stmt.ResultMap = intern.Intern(a.Value)
				stmt.ResultMapRange = a.ValueRange
			}
			if a, ok := attrs["parametertype"]; ok {
				stmt.ParameterType = intern.Intern(a.Value)
				stmt.ParameterTypeRange = a.ValueRange
			}
			m.Statements = append(m.Statements, stmt)
			if !selfClosing {
				curStmt = stmt
				foreachStack = nil
			} else {
				stmt.InnerStart = nextI
				stmt.InnerEnd = nextI
				stmt.EndOffset = nextI
			}
		case "sql":
			frag := &model.XMLSqlFragment{
				TagRange:    tagRange,
				StartOffset: i,
				InnerStart:  nextI,
				InnerEnd:    n,
				EndOffset:   n,
			}
			if a, ok := attrs["id"]; ok {
				frag.ID = intern.Intern(a.Value)
				frag.IDRange = a.ValueRange
			}
			m.SQLFragments = append(m.SQLFragments, frag)
			if !selfClosing {
				curSQLFrag = frag
			} else {
				frag.InnerEnd = nextI
				frag.EndOffset = nextI
			}
		case "resultmap":
			rm := &model.XMLResultMap{
				TagRange:    tagRange,
				StartOffset: i,
				EndOffset:   n,
			}
			if a, ok := attrs["id"]; ok {
				rm.ID = intern.Intern(a.Value)
				rm.IDRange = a.ValueRange
			}
			if a, ok := attrs["type"]; ok {
				rm.Type = intern.Intern(a.Value)
				rm.TypeRange = a.ValueRange
			}
			m.ResultMaps = append(m.ResultMaps, rm)
			if !selfClosing {
				curResultMap = rm
			} else {
				rm.EndOffset = nextI
			}
		case "id", "result", "association", "collection":
			if curResultMap != nil {
				prop := model.XMLResultProp{}
				if a, ok := attrs["property"]; ok {
					prop.Property = intern.Intern(a.Value)
					prop.PropertyRange = a.ValueRange
				}
				if a, ok := attrs["column"]; ok {
					prop.Column = intern.Intern(a.Value)
					prop.ColumnRange = a.ValueRange
				}
				if a, ok := attrs["javatype"]; ok {
					prop.JavaType = intern.Intern(a.Value)
					prop.JavaTypeRange = a.ValueRange
				}
				if a, ok := attrs["oftype"]; ok && prop.JavaType == "" {
					prop.JavaType = intern.Intern(a.Value)
					prop.JavaTypeRange = a.ValueRange
				}
				if a, ok := attrs["jdbctype"]; ok {
					prop.JdbcType = intern.Intern(a.Value)
				}
				if prop.Property != "" || prop.Column != "" {
					curResultMap.Properties = append(curResultMap.Properties, prop)
				}
			}
		case "include":
			if a, ok := attrs["refid"]; ok {
				stmtID := ""
				if curStmt != nil {
					stmtID = curStmt.ID
				}
				ref := model.XMLIncludeRef{
					RefID:       intern.Intern(a.Value),
					RefIDRange:  a.ValueRange,
					StatementID: stmtID,
				}
				m.Includes = append(m.Includes, ref)
				if !forIndex && curStmt != nil {
					curStmt.Includes = append(curStmt.Includes, ref)
				}
			}
		case "if", "when":
			if a, ok := attrs["test"]; ok {
				stmtID := ""
				if curStmt != nil {
					stmtID = curStmt.ID
				}
				t := model.XMLOgnlTest{
					Tag:         intern.Intern(tagName),
					Expr:        intern.Intern(a.Value),
					ExprRange:   a.ValueRange,
					StartOffset: a.ValueStart,
					EndOffset:   a.ValueEnd,
					StatementID: stmtID,
				}
				if curStmt != nil {
					curStmt.OgnlTests = append(curStmt.OgnlTests, t)
				} else {
					m.OgnlTests = append(m.OgnlTests, t)
				}
			}
		case "foreach":
			if !forIndex && curStmt != nil {
				fe := model.XMLForeach{
					OpenOffset:  i,
					CloseOffset: n,
					StatementID: curStmt.ID,
				}
				if a, ok := attrs["collection"]; ok {
					fe.Collection = intern.Intern(a.Value)
					fe.CollectionRange = a.ValueRange
				}
				if a, ok := attrs["item"]; ok {
					fe.Item = intern.Intern(a.Value)
				}
				if a, ok := attrs["index"]; ok {
					fe.Index = intern.Intern(a.Value)
				}
				idx := len(curStmt.ForeachBlocks)
				curStmt.ForeachBlocks = append(curStmt.ForeachBlocks, fe)
				if !selfClosing {
					foreachStack = append(foreachStack, idx)
				} else {
					curStmt.ForeachBlocks[idx].CloseOffset = nextI
				}
			}
		case "bind":
			if !forIndex && curStmt != nil {
				b := model.XMLBind{Offset: i, StatementID: curStmt.ID}
				if a, ok := attrs["name"]; ok {
					b.Name = intern.Intern(a.Value)
				}
				if a, ok := attrs["value"]; ok {
					b.Value = intern.Intern(a.Value)
				}
				if b.Name != "" {
					curStmt.BindVars = append(curStmt.BindVars, b)
				}
			}
		}

		if !forIndex && curStmt != nil {
			if a, ok := attrs["oftype"]; ok {
				a.Name = intern.Intern(a.Name)
				a.Value = intern.Intern(a.Value)
				curStmt.OfTypeRefs = append(curStmt.OfTypeRefs, a)
			}
			if a, ok := attrs["javatype"]; ok {
				a.Name = intern.Intern(a.Name)
				a.Value = intern.Intern(a.Value)
				curStmt.JavaTypeRefs = append(curStmt.JavaTypeRefs, a)
			}
		}

		i = nextI
	}

	if curStmt != nil && curStmt.PreviewSnippet == "" {
		curStmt.PreviewSnippet = model.ExtractInnerSnippet(text, curStmt.InnerStart, curStmt.InnerEnd, 360)
	}
	if curSQLFrag != nil && curSQLFrag.PreviewSnippet == "" {
		curSQLFrag.PreviewSnippet = model.ExtractInnerSnippet(text, curSQLFrag.InnerStart, curSQLFrag.InnerEnd, 320)
	}

	return m
}

// ContextAt inspects the XML text at (line, col) using a forward state-machine scan
// that safely handles XML comments, CDATA sections (including '<' / '>' inside CDATA
// and unclosed CDATA), multiline quoted attributes, and '>' inside quoted values.
func ContextAt(m *model.XMLMapper, text string, line, col int) CursorContext {
	if m == nil {
		return CursorContext{}
	}
	li := model.NewLineIndex(text)
	off := li.PosToOffset(line, col)
	if off < 0 {
		off = 0
	}
	if off > len(text) {
		off = len(text)
	}

	ctx := CursorContext{CursorOffset: off}
	for _, st := range m.Statements {
		if off >= st.StartOffset && off <= st.EndOffset {
			ctx.StatementID = st.ID
			break
		}
	}

	n := len(text)
	i := 0
	for i < n && i < off {
		if text[i] != '<' {
			i++
			continue
		}

		// 1. XML comment: <!-- ... -->
		if strings.HasPrefix(text[i:], "<!--") {
			bodyStart := i + 4
			endRel := strings.Index(text[bodyStart:], "-->")
			if endRel < 0 {
				// Unclosed comment covers to EOF.
				return ctx
			}
			end := bodyStart + endRel + 3
			if off < end {
				return ctx
			}
			i = end
			continue
		}

		// 2. CDATA section: <![CDATA[ ... ]]>
		// Never interpret '<' or '>' inside CDATA as XML tags; only allow #{...}/${...} inside CDATA body.
		if strings.HasPrefix(text[i:], "<![CDATA[") {
			bodyStart := i + len("<![CDATA[")
			endRel := strings.Index(text[bodyStart:], "]]>")
			bodyEnd := n
			nextI := n
			if endRel >= 0 {
				bodyEnd = bodyStart + endRel
				nextI = bodyEnd + 3
			}
			if off <= bodyEnd {
				if off >= bodyStart {
					if phCtx, ok := placeholderContextAt(text, off, bodyStart, ctx.StatementID, li); ok {
						return phCtx
					}
				}
				return ctx
			}
			if off < nextI {
				return ctx
			}
			i = nextI
			continue
		}

		// 3. Processing instruction / DOCTYPE: <?...?> or <!...>
		if i+1 < n && (text[i+1] == '?' || text[i+1] == '!') {
			end := findTagEnd(text, i+2)
			if end < 0 || off <= end {
				return ctx
			}
			i = end + 1
			continue
		}

		// 4. Closing tag: </name>
		if i+1 < n && text[i+1] == '/' {
			end := findTagEnd(text, i+2)
			if end < 0 || off <= end {
				return ctx
			}
			i = end + 1
			continue
		}

		// 5. Opening tag: <name ...> (only if followed by valid tag name start or cursor right after '<').
		nameStart := i + 1
		if nameStart == off {
			ctx.Kind = CursorTagName
			ctx.ReplaceStart = nameStart
			ctx.ReplaceEnd = nameStart
			return ctx
		}
		if nameStart >= n || !isTagNameStart(text[nameStart]) {
			i++
			continue
		}

		// Scan to the end of this opening tag respecting quotes and multiline attribute values.
		_, tagEnd, _ := parseTagAttrs(text, scanTagName(text, nameStart), li)
		if tagEnd >= 0 && off > tagEnd {
			i = tagEnd + 1
			continue
		}

		// Cursor is inside this opening tag [i, tagEnd] (or unclosed tag).
		return contextInOpenTag(text, i, off, ctx.StatementID)
	}

	// Cursor is in text content outside any XML tag/comment/CDATA: check #{...}/${...}.
	if phCtx, ok := placeholderContextAt(text, off, 0, ctx.StatementID, li); ok {
		return phCtx
	}
	return ctx
}

func contextInOpenTag(text string, tagStart, off int, stmtID string) CursorContext {
	ctx := CursorContext{
		CursorOffset: off,
		StatementID:  stmtID,
	}
	n := len(text)
	nameStart := tagStart + 1
	if nameStart >= n || !isTagNameStart(text[nameStart]) {
		return ctx
	}
	nameEnd := scanTagName(text, nameStart)
	if off <= nameEnd {
		ctx.Kind = CursorTagName
		ctx.TagName = strings.ToLower(text[nameStart:off])
		ctx.Prefix = text[nameStart:off]
		ctx.ReplaceStart = nameStart
		ctx.ReplaceEnd = nameEnd
		return ctx
	}
	ctx.TagName = strings.ToLower(text[nameStart:nameEnd])

	pos := nameEnd
	for pos < off {
		pos = skipSpaces(text, pos)
		if pos >= off {
			ctx.Kind = CursorAttrName
			ctx.ReplaceStart = off
			ctx.ReplaceEnd = off
			return ctx
		}
		if text[pos] == '/' || text[pos] == '>' {
			return CursorContext{CursorOffset: off, StatementID: stmtID}
		}
		attrStart := pos
		attrEnd := scanAttrName(text, attrStart)
		if attrEnd == attrStart {
			// Guaranteed forward progress on unexpected characters.
			pos++
			continue
		}
		attrName := strings.ToLower(text[attrStart:attrEnd])
		if off <= attrEnd {
			ctx.Kind = CursorAttrName
			ctx.AttrName = attrName
			ctx.Prefix = text[attrStart:off]
			ctx.ReplaceStart = attrStart
			ctx.ReplaceEnd = attrEnd
			return ctx
		}
		pos = skipSpaces(text, attrEnd)
		if pos >= off || text[pos] != '=' {
			continue
		}
		pos = skipSpaces(text, pos+1)
		if pos >= off {
			return ctx
		}
		if text[pos] == '"' || text[pos] == '\'' {
			quote := text[pos]
			valStart := pos + 1
			valEnd := valStart
			// Allow multiline attribute values and '>' inside quotes; only stop on matching quote
			// or a likely next XML tag if the quote was left unclosed.
			for valEnd < n && text[valEnd] != quote {
				if text[valEnd] == '<' && valEnd+1 < n && (text[valEnd+1] == '/' || isTagNameStart(text[valEnd+1])) {
					break
				}
				valEnd++
			}
			if off >= valStart && off <= valEnd {
				ctx.AttrName = attrName
				ctx.AttrValue = text[valStart:valEnd]
				ctx.Prefix = text[valStart:off]
				ctx.ReplaceStart = valStart
				ctx.ReplaceEnd = valEnd
				if (ctx.TagName == "if" || ctx.TagName == "when") && attrName == "test" {
					ctx.Kind = CursorOgnlTest
				} else {
					ctx.Kind = CursorAttrValue
				}
				return ctx
			}
			if valEnd < n && text[valEnd] == quote {
				pos = valEnd + 1
			} else {
				pos = valEnd
			}
		} else {
			pos++
		}
	}

	ctx.Kind = CursorAttrName
	ctx.ReplaceStart = off
	ctx.ReplaceEnd = off
	return ctx
}

func placeholderContextAt(text string, off, minOffset int, stmtID string, li *model.LineIndex) (CursorContext, bool) {
	if off < minOffset || off > len(text) {
		return CursorContext{}, false
	}
	limit := off - 256
	if limit < minOffset {
		limit = minOffset
	}
	openIdx := -1
	for j := off - 1; j >= limit; j-- {
		ch := text[j]
		if ch == '}' || ch == '<' || ch == '>' {
			return CursorContext{}, false
		}
		if ch == '{' && j > minOffset && (text[j-1] == '#' || text[j-1] == '$') {
			openIdx = j - 1
			break
		}
	}
	if openIdx < 0 {
		return CursorContext{}, false
	}
	ph, _ := parsePlaceholder(text, openIdx, li, stmtID, nil)
	innerStart := openIdx + 2
	prefix := text[innerStart:off]
	ctx := CursorContext{
		StatementID:  stmtID,
		Placeholder:  &ph,
		CursorOffset: off,
	}
	if comma := strings.IndexByte(prefix, ','); comma >= 0 {
		ctx.Kind = CursorPlaceholderAttr
		afterComma := prefix[comma+1:]
		if lastComma := strings.LastIndexByte(afterComma, ','); lastComma >= 0 {
			afterComma = afterComma[lastComma+1:]
		}
		trimmed := strings.TrimLeft(afterComma, " \t\r\n")
		ctx.Prefix = trimmed
		ctx.ReplaceStart = off - len(trimmed)
		ctx.ReplaceEnd = off
	} else {
		ctx.Kind = CursorPlaceholderExpr
		trimmed := strings.TrimLeft(prefix, " \t")
		ctx.Prefix = trimmed
		ctx.ReplaceStart = off - len(trimmed)
		end := off
		for end < len(text) && (isIdentByte(text[end]) || text[end] == '.') {
			end++
		}
		ctx.ReplaceEnd = end
	}
	return ctx, true
}

func scanPlaceholdersInSpan(text string, start, end int, li *model.LineIndex, st *model.XMLStatement, intern *model.StringInterner) {
	for i := start; i < end; {
		if (text[i] == '#' || text[i] == '$') && i+1 < end && text[i+1] == '{' {
			ph, next := parsePlaceholder(text, i, li, st.ID, intern)
			st.Placeholders = append(st.Placeholders, ph)
			i = next
			continue
		}
		i++
	}
}

func parsePlaceholder(text string, start int, li *model.LineIndex, stmtID string, intern *model.StringInterner) (model.XMLPlaceholder, int) {
	kind := "#"
	if text[start] == '$' {
		kind = "$"
	}
	innerStart := start + 2
	n := len(text)
	end := innerStart
	closed := false
	for end < n {
		ch := text[end]
		if ch == '}' {
			closed = true
			break
		}
		if ch == '\n' || ch == '<' {
			break
		}
		end++
	}
	nextIdx := end
	if closed {
		nextIdx = end + 1
	}

	raw := text[innerStart:end]
	ph := model.XMLPlaceholder{
		Kind:        kind,
		Raw:         intern.Intern(raw),
		FullRange:   li.RangeFromOffsets(start, nextIdx),
		StartOffset: start,
		EndOffset:   nextIdx,
		StatementID: stmtID,
	}

	exprPart := raw
	exprEndOff := end
	if comma := strings.IndexByte(raw, ','); comma >= 0 {
		exprPart = raw[:comma]
		exprEndOff = innerStart + comma
		attrRest := raw[comma+1:]
		for _, kv := range strings.Split(attrRest, ",") {
			if eq := strings.IndexByte(kv, '='); eq > 0 {
				k := intern.Intern(strings.TrimSpace(kv[:eq]))
				v := intern.Intern(strings.TrimSpace(kv[eq+1:]))
				if k != "" {
					if ph.Attrs == nil {
						ph.Attrs = make(map[string]string, 2)
					}
					ph.Attrs[k] = v
				}
			}
		}
	}

	leadSpaces := len(exprPart) - len(strings.TrimLeftFunc(exprPart, unicode.IsSpace))
	trimmedExpr := strings.TrimSpace(exprPart)
	exprStartOff := innerStart + leadSpaces
	exprTrimEnd := exprStartOff + len(trimmedExpr)
	if exprTrimEnd > exprEndOff {
		exprTrimEnd = exprEndOff
	}
	ph.Expr = intern.Intern(trimmedExpr)
	ph.ExprRange = li.RangeFromOffsets(exprStartOff, exprTrimEnd)

	if trimmedExpr != "" {
		segOff := exprStartOff
		parts := strings.Split(trimmedExpr, ".")
		for idx, part := range parts {
			segEnd := segOff + len(part)
			rng := li.RangeFromOffsets(segOff, segEnd)
			if idx == 0 {
				ph.Root = intern.Intern(part)
				ph.RootRange = rng
			} else if part != "" {
				ph.Props = append(ph.Props, intern.Intern(part))
				ph.PropRanges = append(ph.PropRanges, rng)
			}
			segOff = segEnd + 1
		}
	}

	return ph, nextIdx
}

func parseTagAttrs(text string, start int, li *model.LineIndex) (map[string]model.XMLAttr, int, bool) {
	attrs := make(map[string]model.XMLAttr)
	n := len(text)
	i := start
	selfClosing := false
	for i < n {
		i = skipSpaces(text, i)
		if i >= n {
			return attrs, -1, false
		}
		if text[i] == '>' {
			return attrs, i, selfClosing
		}
		if text[i] == '/' {
			if i+1 < n && text[i+1] == '>' {
				return attrs, i + 1, true
			}
			i++
			continue
		}
		if text[i] == '<' {
			// Unclosed tag before next tag starts.
			return attrs, i - 1, false
		}
		nameStart := i
		nameEnd := scanAttrName(text, nameStart)
		if nameEnd == nameStart {
			i++
			continue
		}
		name := strings.ToLower(text[nameStart:nameEnd])
		i = skipSpaces(text, nameEnd)
		if i < n && text[i] == '=' {
			i = skipSpaces(text, i+1)
			if i < n && (text[i] == '"' || text[i] == '\'') {
				quote := text[i]
				valStart := i + 1
				valEnd := valStart
				for valEnd < n && text[valEnd] != quote {
					if text[valEnd] == '<' && (valEnd+1 < n && (text[valEnd+1] == '/' || isTagNameStart(text[valEnd+1]))) {
						// Unclosed quote before next tag.
						break
					}
					valEnd++
				}
				attrs[name] = model.XMLAttr{
					Name:       name,
					Value:      text[valStart:valEnd],
					ValueRange: li.RangeFromOffsets(valStart, valEnd),
					ValueStart: valStart,
					ValueEnd:   valEnd,
				}
				if valEnd < n && text[valEnd] == quote {
					i = valEnd + 1
				} else {
					i = valEnd
				}
			}
		}
	}
	return attrs, -1, false
}

func findTagEnd(text string, start int) int {
	inQuote := byte(0)
	for i := start; i < len(text); i++ {
		ch := text[i]
		if inQuote != 0 {
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == '>' {
			return i
		}
	}
	return -1
}

func skipSpaces(text string, i int) int {
	for i < len(text) && (text[i] == ' ' || text[i] == '\t' || text[i] == '\r' || text[i] == '\n') {
		i++
	}
	return i
}

func isTagNameStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == ':'
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func scanTagName(text string, i int) int {
	for i < len(text) {
		b := text[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-' || b == ':' || b == '.' {
			i++
		} else {
			break
		}
	}
	return i
}

func scanAttrName(text string, i int) int {
	return scanTagName(text, i)
}
