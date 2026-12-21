package formatter

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
)

// Format handles nativeidea.languages.v1 registerFormattingProvider requests for
// Mapper XML files and Java/Kotlin MyBatis SQL annotations (@Select/@Update/@Delete/@Insert).
func Format(req pluginapi.FormattingProviderRequest, cfg Config, settings model.Settings) pluginapi.FormattingProviderResponse {
	if !settings.EnableSQLFormatter {
		return pluginapi.FormattingProviderResponse{}
	}
	norm := index.NormalizePath(req.Path)
	lower := strings.ToLower(norm)

	if strings.HasSuffix(lower, ".xml") || req.LanguageID == "xml" {
		return formatMapperXML(norm, req, cfg)
	}
	if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") ||
		req.LanguageID == "java" || req.LanguageID == "kotlin" {
		return formatAnnotationSQL(req, cfg)
	}
	return pluginapi.FormattingProviderResponse{}
}

func formatMapperXML(normPath string, req pluginapi.FormattingProviderRequest, cfg Config) pluginapi.FormattingProviderResponse {
	xm := xmlparser.Parse(normPath, req.Text)
	if !xm.IsMapper {
		return pluginapi.FormattingProviderResponse{}
	}
	li := model.NewLineIndex(req.Text)
	reqStartOff, reqEndOff := 0, len(req.Text)
	if req.Range != nil {
		reqStartOff = li.PosToOffset(req.Range.Start.Line, req.Range.Start.Column)
		reqEndOff = li.PosToOffset(req.Range.End.Line, req.Range.End.Column)
	}

	var edits []pluginapi.LanguageTextEdit
	formatSpan := func(innerStart, innerEnd, endOffset, tagStart int) {
		// Strictly skip unclosed tags (where parser left EndOffset <= InnerEnd).
		if innerStart <= 0 || innerEnd <= innerStart || endOffset <= innerEnd || innerEnd > len(req.Text) {
			return
		}
		if req.Range != nil && (innerEnd < reqStartOff || innerStart > reqEndOff) {
			return
		}
		rawBody := req.Text[innerStart:innerEnd]
		if strings.TrimSpace(rawBody) == "" {
			return
		}
		baseIndent := lineIndentAt(req.Text, tagStart)
		bodyIndent := baseIndent + cfg.indentUnit()
		formatted := FormatMyBatisSQL(rawBody, cfg, bodyIndent)
		replacement := "\n" + formatted + "\n" + baseIndent
		if replacement == rawBody {
			return
		}
		rng := li.RangeFromOffsets(innerStart, innerEnd)
		edits = append(edits, pluginapi.LanguageTextEdit{
			StartLine:   rng.Start.Line,
			StartColumn: rng.Start.Column,
			EndLine:     rng.End.Line,
			EndColumn:   rng.End.Column,
			NewText:     replacement,
		})
	}

	for _, st := range xm.Statements {
		formatSpan(st.InnerStart, st.InnerEnd, st.EndOffset, st.StartOffset)
	}
	for _, frag := range xm.SQLFragments {
		formatSpan(frag.InnerStart, frag.InnerEnd, frag.EndOffset, frag.StartOffset)
	}

	return pluginapi.FormattingProviderResponse{
		Handled: true,
		Edits:   edits,
	}
}

// --- Java / Kotlin Annotation SQL Formatting ---

var sqlAnnotationNames = []string{"@Select", "@Update", "@Delete", "@Insert"}

func formatAnnotationSQL(req pluginapi.FormattingProviderRequest, cfg Config) pluginapi.FormattingProviderResponse {
	text := req.Text
	isKotlin := strings.HasSuffix(strings.ToLower(index.NormalizePath(req.Path)), ".kt") || req.LanguageID == "kotlin"
	li := model.NewLineIndex(text)
	reqStartOff, reqEndOff := 0, len(text)
	if req.Range != nil {
		reqStartOff = li.PosToOffset(req.Range.Start.Line, req.Range.Start.Column)
		reqEndOff = li.PosToOffset(req.Range.End.Line, req.Range.End.Column)
	}

	var edits []pluginapi.LanguageTextEdit
	foundAny := false
	n := len(text)
	i := 0
	for i < n {
		// Skip Java/Kotlin line comments, block comments, and string literals so we never
		// misinterpret @Select(...) mentioned inside comments or string constants.
		if text[i] == '/' && i+1 < n && text[i+1] == '/' {
			for i < n && text[i] != '\n' {
				i++
			}
			continue
		}
		if text[i] == '/' && i+1 < n && text[i+1] == '*' {
			i += 2
			for i+1 < n && !(text[i] == '*' && text[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			continue
		}
		if strings.HasPrefix(text[i:], `"""`) {
			i += 3
			endRel := strings.Index(text[i:], `"""`)
			if endRel < 0 {
				break
			}
			i += endRel + 3
			continue
		}
		if text[i] == '"' {
			i++
			for i < n {
				if text[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if text[i] == '"' {
					i++
					break
				}
				i++
			}
			continue
		}
		if text[i] == '\'' {
			i++
			for i < n {
				if text[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if text[i] == '\'' {
					i++
					break
				}
				i++
			}
			continue
		}
		if text[i] != '@' {
			i++
			continue
		}
		matchedAnno := ""
		for _, an := range sqlAnnotationNames {
			if strings.HasPrefix(text[i:], an) {
				after := i + len(an)
				if after < n && (text[after] == '(' || text[after] == ' ' || text[after] == '\t') {
					matchedAnno = an
					break
				}
			}
		}
		if matchedAnno == "" {
			i++
			continue
		}
		openParen := i + len(matchedAnno)
		for openParen < n && (text[openParen] == ' ' || text[openParen] == '\t') {
			openParen++
		}
		if openParen >= n || text[openParen] != '(' {
			i++
			continue
		}
		closeParen := findMatchingJavaParen(text, openParen)
		if closeParen < 0 {
			break
		}
		foundAny = true
		if req.Range != nil && (closeParen < reqStartOff || openParen > reqEndOff) {
			i = closeParen + 1
			continue
		}

		argStart := openParen + 1
		argEnd := closeParen
		rawArg := text[argStart:argEnd]
		trimmedArg := strings.TrimSpace(rawArg)
		annoIndent := lineIndentAt(text, i)
		innerIndent := annoIndent + cfg.indentUnit()

		if replacement, ok := formatAnnotationArg(trimmedArg, cfg, annoIndent, innerIndent, isKotlin); ok && replacement != rawArg {
			rng := li.RangeFromOffsets(argStart, argEnd)
			edits = append(edits, pluginapi.LanguageTextEdit{
				StartLine:   rng.Start.Line,
				StartColumn: rng.Start.Column,
				EndLine:     rng.End.Line,
				EndColumn:   rng.End.Column,
				NewText:     replacement,
			})
		}
		i = closeParen + 1
	}

	if !foundAny {
		return pluginapi.FormattingProviderResponse{}
	}
	return pluginapi.FormattingProviderResponse{
		Handled: true,
		Edits:   edits,
	}
}

func formatAnnotationArg(trimmed string, cfg Config, annoIndent, innerIndent string, isKotlin bool) (string, bool) {
	// 1. Triple-quoted text block: """...""" (must be a single balanced triple-quoted block)
	if strings.HasPrefix(trimmed, `"""`) && strings.HasSuffix(trimmed, `"""`) && len(trimmed) >= 6 &&
		!strings.Contains(trimmed[3:len(trimmed)-3], `"""`) {
		body := trimmed[3 : len(trimmed)-3]
		// Strip Java 17 text-block opening line trailing horizontal whitespace + newline.
		body = strings.TrimLeft(body, " \t")
		body = strings.TrimPrefix(body, "\r\n")
		body = strings.TrimPrefix(body, "\n")
		formatted := FormatMyBatisSQL(body, cfg, innerIndent)
		return "\"\"\"\n" + formatted + "\n" + innerIndent + "\"\"\"", true
	}

	// 2. Single string literal: "..."
	if strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) && isSingleJavaString(trimmed) {
		unquoted, err := strconv.Unquote(trimmed)
		if err != nil {
			return "", false
		}
		formatted := FormatMyBatisSQL(unquoted, cfg, "")
		if !strings.ContainsRune(formatted, '\n') {
			return strconv.Quote(formatted), true
		}
		// Keep single-line annotation compact when originally single-line without dynamic tags.
		if !strings.Contains(unquoted, "<script") && !strings.ContainsRune(unquoted, '\n') {
			return strconv.Quote(collapseSingleLineSQL(formatted)), true
		}
		// Kotlin does not support Java {"...", "..."} annotation array syntax.
		if isKotlin {
			if !strings.Contains(formatted, `"""`) && !strings.ContainsRune(formatted, '$') {
				indented := FormatMyBatisSQL(unquoted, cfg, innerIndent)
				return "\"\"\"\n" + indented + "\n" + innerIndent + "\"\"\"", true
			}
			lines := strings.Split(formatted, "\n")
			var b strings.Builder
			for idx, ln := range lines {
				if idx > 0 {
					b.WriteString(" +\n" + innerIndent)
				}
				suffix := ""
				if idx < len(lines)-1 {
					suffix = "\n"
				}
				b.WriteString(quoteKotlinString(ln + suffix))
			}
			return b.String(), true
		}
		lines := strings.Split(formatted, "\n")
		var b strings.Builder
		b.WriteString("{\n")
		for idx, ln := range lines {
			b.WriteString(innerIndent)
			b.WriteString(strconv.Quote(ln))
			if idx < len(lines)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString(annoIndent)
		b.WriteByte('}')
		return b.String(), true
	}

	// 3. Java string array: {"...", "..."}
	if !isKotlin && strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		parts, ok := parseJavaStringArray(trimmed[1 : len(trimmed)-1])
		if !ok || len(parts) == 0 {
			return "", false
		}
		joined := strings.Join(parts, "\n")
		formatted := FormatMyBatisSQL(joined, cfg, "")
		lines := strings.Split(formatted, "\n")
		var b strings.Builder
		b.WriteString("{\n")
		for idx, ln := range lines {
			b.WriteString(innerIndent)
			b.WriteString(strconv.Quote(ln))
			if idx < len(lines)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString(annoIndent)
		b.WriteByte('}')
		return b.String(), true
	}

	return "", false
}

func quoteKotlinString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '$':
			b.WriteString(`\$`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// --- Tag-Preserving MyBatis SQL Formatter Core ---

type mbTokKind int

const (
	mbTokSQL mbTokKind = iota
	mbTokXMLOpen
	mbTokXMLClose
	mbTokXMLSelfClose
	mbTokCDATA
	mbTokXMLComment
	mbTokPlaceholder
)

type mbToken struct {
	kind    mbTokKind
	raw     string
	tagName string // lowercase tag name for XML tokens
}

// FormatMyBatisSQL formats SQL containing MyBatis dynamic tags (<if>, <where>, <set>,
// <choose>, <when>, <otherwise>, <foreach>, <trim>, <bind>, <include>, <script>),
// <![CDATA[...]]>, XML comments, and #{...}/${...} placeholders without corrupting any of them.
// FormatMyBatisSQL is strictly idempotent: FormatMyBatisSQL(FormatMyBatisSQL(s)) == FormatMyBatisSQL(s).
func FormatMyBatisSQL(src string, cfg Config, baseIndent string) string {
	tokens := tokenizeMyBatisBody(src)
	if len(tokens) == 0 {
		return ""
	}
	unit := cfg.indentUnit()
	var lines []string
	var cur strings.Builder
	depth := 0
	parenDepth := 0

	indentStr := func(extra int) string {
		d := depth + extra
		if d < 0 {
			d = 0
		}
		return baseIndent + strings.Repeat(unit, d)
	}
	flushLine := func(extraIndent int) {
		s := strings.TrimRight(cur.String(), " \t")
		cur.Reset()
		if strings.TrimSpace(s) == "" {
			return
		}
		lines = append(lines, indentStr(extraIndent)+strings.TrimLeft(s, " \t"))
	}
	appendInline := func(piece string) {
		if piece == "" {
			return
		}
		if cur.Len() > 0 {
			prev := cur.String()
			last := prev[len(prev)-1]
			first := piece[0]
			if needsSpaceBetween(last, first) {
				cur.WriteByte(' ')
			}
		}
		cur.WriteString(piece)
	}

	for _, tok := range tokens {
		switch tok.kind {
		case mbTokXMLComment:
			flushLine(0)
			lines = append(lines, indentStr(0)+strings.TrimSpace(tok.raw))

		case mbTokCDATA:
			// Preserve <![CDATA[...]]> byte-for-byte!
			appendInline(tok.raw)

		case mbTokPlaceholder:
			// Preserve #{...} / ${...} byte-for-byte!
			appendInline(tok.raw)

		case mbTokXMLSelfClose:
			if tok.tagName == "include" {
				// <include refid="..."/> stays inline (e.g. "SELECT <include refid="Cols"/>").
				appendInline(tok.raw)
			} else {
				// <bind .../> and other self-closing tags stand on their own indented line.
				flushLine(0)
				lines = append(lines, indentStr(0)+tok.raw)
			}

		case mbTokXMLOpen:
			flushLine(0)
			lines = append(lines, indentStr(0)+tok.raw)
			depth++

		case mbTokXMLClose:
			flushLine(0)
			if depth > 0 {
				depth--
			}
			lines = append(lines, indentStr(0)+tok.raw)

		case mbTokSQL:
			sqlTokens := tokenizeSQLRun(tok.raw)
			for idx := 0; idx < len(sqlTokens); idx++ {
				st := sqlTokens[idx]
				if st.kind == sqlTokLineComment {
					if cur.Len() > 0 {
						cur.WriteByte(' ')
						cur.WriteString(st.raw)
						flushLine(0)
					} else {
						lines = append(lines, indentStr(0)+st.raw)
					}
					continue
				}
				if st.kind == sqlTokBlockComment {
					appendInline(st.raw)
					continue
				}
				if st.kind == sqlTokPunct {
					switch st.raw {
					case "(":
						parenDepth++
						if cur.Len() > 0 {
							prev := cur.String()
							if shouldSpaceBeforeOpenParen(prev) {
								cur.WriteByte(' ')
							}
						}
						cur.WriteByte('(')
					case ")":
						if parenDepth > 0 {
							parenDepth--
						}
						cur.WriteByte(')')
					case ",":
						cur.WriteString(",")
					case ".":
						cur.WriteByte('.')
					case ";":
						cur.WriteByte(';')
					default:
						appendInline(st.raw)
					}
					continue
				}

				if st.kind == sqlTokWord {
					// Check multi-word SQL clause breaks at parenDepth == 0.
					if parenDepth == 0 {
						if clause, consumed := matchMultiWordClause(sqlTokens, idx, cfg.KeywordCase); consumed > 0 {
							flushLine(0)
							cur.WriteString(clause)
							idx += consumed - 1
							continue
						}
						if isLineBreakKeyword(st.upper) {
							flushLine(0)
							cur.WriteString(formatKeyword(st.raw, cfg.KeywordCase))
							continue
						}
						if st.upper == "AND" || st.upper == "OR" {
							// Keep BETWEEN x AND y on the same line!
							if !isBetweenAndContext(cur.String()) {
								flushLine(0)
								cur.WriteString(formatKeyword(st.raw, cfg.KeywordCase))
								continue
							}
						}
					}
					if sqlKeywords[st.upper] {
						appendInline(formatKeyword(st.raw, cfg.KeywordCase))
					} else {
						appendInline(st.raw)
					}
					continue
				}

				// String literal, quoted ident, XML entity (&lt;, &gt;), number, operator.
				appendInline(st.raw)
			}
		}
	}

	flushLine(0)
	return strings.Join(lines, "\n")
}

func tokenizeMyBatisBody(src string) []mbToken {
	var out []mbToken
	n := len(src)
	i := 0
	sqlStart := 0

	flushSQL := func(end int) {
		if end > sqlStart {
			out = append(out, mbToken{kind: mbTokSQL, raw: src[sqlStart:end]})
		}
	}

	for i < n {
		// Skip SQL line comments (-- ...) so apostrophes (e.g. "-- don't") do not swallow tags/placeholders.
		if src[i] == '-' && i+1 < n && src[i+1] == '-' {
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}

		// Skip SQL block comments (/* ... */) so apostrophes or '<' inside comments do not swallow tags.
		if src[i] == '/' && i+1 < n && src[i+1] == '*' {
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

		// Preserve #{...} and ${...} as atomic tokens (even inside SQL strings/expressions).
		if (src[i] == '#' || src[i] == '$') && i+1 < n && src[i+1] == '{' {
			flushSQL(i)
			end := scanPlaceholderEnd(src, i)
			out = append(out, mbToken{kind: mbTokPlaceholder, raw: src[i:end]})
			i = end
			sqlStart = i
			continue
		}

		// Skip SQL single-quoted string literals so '<' inside strings isn't mistaken for XML.
		if src[i] == '\'' {
			i++
			for i < n {
				if src[i] == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}

		if src[i] != '<' {
			i++
			continue
		}

		// XML Comment <!-- ... -->
		if strings.HasPrefix(src[i:], "<!--") {
			flushSQL(i)
			endRel := strings.Index(src[i+4:], "-->")
			end := n
			if endRel >= 0 {
				end = i + 4 + endRel + 3
			}
			out = append(out, mbToken{kind: mbTokXMLComment, raw: src[i:end]})
			i = end
			sqlStart = i
			continue
		}

		// CDATA <![CDATA[ ... ]]>
		if strings.HasPrefix(src[i:], "<![CDATA[") {
			flushSQL(i)
			endRel := strings.Index(src[i+9:], "]]>")
			end := n
			if endRel >= 0 {
				end = i + 9 + endRel + 3
			}
			out = append(out, mbToken{kind: mbTokCDATA, raw: src[i:end]})
			i = end
			sqlStart = i
			continue
		}

		// Closing XML tag </tag>
		if i+1 < n && src[i+1] == '/' {
			nameStart := i + 2
			nameEnd := nameStart
			for nameEnd < n && isXMLNameChar(src[nameEnd]) {
				nameEnd++
			}
			tagName := strings.ToLower(src[nameStart:nameEnd])
			if tagName != "" && isMyBatisTag(tagName) {
				closeIdx := findXMLTagEnd(src, nameEnd)
				if closeIdx >= 0 {
					flushSQL(i)
					out = append(out, mbToken{kind: mbTokXMLClose, raw: src[i : closeIdx+1], tagName: tagName})
					i = closeIdx + 1
					sqlStart = i
					continue
				}
			}
			i++
			continue
		}

		// Opening or self-closing XML tag <tag ... [/]>
		if i+1 < n && isXMLNameStart(src[i+1]) {
			nameStart := i + 1
			nameEnd := nameStart
			for nameEnd < n && isXMLNameChar(src[nameEnd]) {
				nameEnd++
			}
			tagName := strings.ToLower(src[nameStart:nameEnd])
			if isMyBatisTag(tagName) {
				closeIdx := findXMLTagEnd(src, nameEnd)
				if closeIdx >= 0 {
					flushSQL(i)
					rawTag := src[i : closeIdx+1]
					kind := mbTokXMLOpen
					if strings.HasSuffix(strings.TrimSpace(rawTag[:len(rawTag)-1]), "/") {
						kind = mbTokXMLSelfClose
					}
					out = append(out, mbToken{kind: kind, raw: rawTag, tagName: tagName})
					i = closeIdx + 1
					sqlStart = i
					continue
				}
			}
		}

		i++
	}
	flushSQL(n)
	return out
}

func isMyBatisTag(tag string) bool {
	switch tag {
	case "if", "where", "set", "choose", "when", "otherwise",
		"foreach", "trim", "bind", "include", "script", "selectkey", "property":
		return true
	}
	return false
}

type sqlTokKind int

const (
	sqlTokWord sqlTokKind = iota
	sqlTokString
	sqlTokNumber
	sqlTokEntity // &lt;, &gt;, &amp;, &lt;=, &gt;=
	sqlTokOperator
	sqlTokPunct
	sqlTokLineComment
	sqlTokBlockComment
)

type sqlToken struct {
	kind  sqlTokKind
	raw   string
	upper string
}

func tokenizeSQLRun(s string) []sqlToken {
	var out []sqlToken
	n := len(s)
	i := 0
	for i < n {
		ch := s[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}
		// SQL line comment -- ...
		if ch == '-' && i+1 < n && s[i+1] == '-' {
			start := i
			for i < n && s[i] != '\n' {
				i++
			}
			out = append(out, sqlToken{kind: sqlTokLineComment, raw: strings.TrimRight(s[start:i], "\r")})
			continue
		}
		// SQL block comment /* ... */
		if ch == '/' && i+1 < n && s[i+1] == '*' {
			start := i
			i += 2
			for i+1 < n && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			out = append(out, sqlToken{kind: sqlTokBlockComment, raw: s[start:i]})
			continue
		}
		// Single-quoted string literal
		if ch == '\'' {
			start := i
			i++
			for i < n {
				if s[i] == '\'' {
					if i+1 < n && s[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			out = append(out, sqlToken{kind: sqlTokString, raw: s[start:i]})
			continue
		}
		// Double-quoted or backtick-quoted identifier
		if ch == '"' || ch == '`' {
			start := i
			q := ch
			i++
			for i < n && s[i] != q {
				i++
			}
			if i < n {
				i++
			}
			out = append(out, sqlToken{kind: sqlTokString, raw: s[start:i]})
			continue
		}
		// XML entities (&lt;, &gt;, &amp;, &quot;, &apos;), plus compound &lt;&gt;, &lt;=, &gt;=
		if ch == '&' {
			if strings.HasPrefix(s[i:], "&lt;&gt;") {
				out = append(out, sqlToken{kind: sqlTokEntity, raw: "&lt;&gt;"})
				i += len("&lt;&gt;")
				continue
			}
			if semi := strings.IndexByte(s[i:], ';'); semi > 1 && semi <= 8 {
				end := i + semi + 1
				if end < n && s[end] == '=' {
					end++
				}
				out = append(out, sqlToken{kind: sqlTokEntity, raw: s[i:end]})
				i = end
				continue
			}
		}
		// 3-char operators: ->>
		if i+2 < n && s[i:i+3] == "->>" {
			out = append(out, sqlToken{kind: sqlTokOperator, raw: "->>"})
			i += 3
			continue
		}
		// 2-char operators: !=, <>, <=, >=, ||, ::, ->, :=
		if i+1 < n {
			two := s[i : i+2]
			if two == "!=" || two == "<>" || two == "<=" || two == ">=" || two == "||" || two == "::" || two == "->" || two == ":=" {
				out = append(out, sqlToken{kind: sqlTokOperator, raw: two})
				i += 2
				continue
			}
		}
		// Punctuation
		if ch == '(' || ch == ')' || ch == ',' || ch == '.' || ch == ';' {
			out = append(out, sqlToken{kind: sqlTokPunct, raw: string(ch)})
			i++
			continue
		}
		// Single-char operators
		if ch == '=' || ch == '<' || ch == '>' || ch == '+' || ch == '-' || ch == '*' || ch == '/' || ch == '%' {
			out = append(out, sqlToken{kind: sqlTokOperator, raw: string(ch)})
			i++
			continue
		}
		// Numbers (decimal, hex 0xFF, scientific 1e5 / 1.5e-3)
		if ch >= '0' && ch <= '9' {
			start := i
			if ch == '0' && i+1 < n && (s[i+1] == 'x' || s[i+1] == 'X') {
				i += 2
				for i < n && isHexDigit(s[i]) {
					i++
				}
			} else {
				for i < n && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.') {
					i++
				}
				if i < n && (s[i] == 'e' || s[i] == 'E') {
					expPos := i + 1
					if expPos < n && (s[expPos] == '+' || s[expPos] == '-') {
						expPos++
					}
					if expPos < n && s[expPos] >= '0' && s[expPos] <= '9' {
						i = expPos
						for i < n && s[i] >= '0' && s[i] <= '9' {
							i++
						}
					}
				}
			}
			out = append(out, sqlToken{kind: sqlTokNumber, raw: s[start:i]})
			continue
		}
		// Words / identifiers / keywords (full UTF-8 rune-aware decoding so non-ASCII never loops)
		r, sz := utf8.DecodeRuneInString(s[i:])
		if sz <= 0 {
			sz = 1
		}
		if unicode.IsLetter(r) || r == '_' {
			start := i
			i += sz
			for i < n {
				nr, nsz := utf8.DecodeRuneInString(s[i:])
				if nsz <= 0 {
					break
				}
				if unicode.IsLetter(nr) || unicode.IsDigit(nr) || nr == '_' || nr == '$' {
					i += nsz
				} else {
					break
				}
			}
			w := s[start:i]
			out = append(out, sqlToken{kind: sqlTokWord, raw: w, upper: strings.ToUpper(w)})
			continue
		}
		out = append(out, sqlToken{kind: sqlTokOperator, raw: s[i : i+sz]})
		i += sz
	}
	return out
}

var sqlKeywords = map[string]bool{
	"SELECT": true, "DISTINCT": true, "FROM": true, "WHERE": true, "AND": true, "OR": true, "NOT": true,
	"IN": true, "IS": true, "NULL": true, "LIKE": true, "ILIKE": true, "BETWEEN": true, "EXISTS": true,
	"JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true, "FULL": true, "OUTER": true, "CROSS": true, "ON": true,
	"GROUP": true, "BY": true, "HAVING": true, "ORDER": true, "ASC": true, "DESC": true,
	"LIMIT": true, "OFFSET": true, "FETCH": true, "FIRST": true, "NEXT": true, "ROWS": true, "ONLY": true,
	"UNION": true, "ALL": true, "AS": true,
	"INSERT": true, "INTO": true, "VALUES": true, "UPDATE": true, "SET": true, "DELETE": true,
	"CASE": true, "WHEN": true, "THEN": true, "ELSE": true, "END": true,
	"TRUE": true, "FALSE": true, "DUAL": true, "WITH": true, "RETURNING": true,
	"COUNT": true, "SUM": true, "AVG": true, "MIN": true, "MAX": true, "COALESCE": true, "CONCAT": true,
}

func isLineBreakKeyword(upper string) bool {
	switch upper {
	case "SELECT", "FROM", "WHERE", "HAVING", "LIMIT", "OFFSET", "VALUES", "SET", "UPDATE", "UNION", "RETURNING":
		return true
	}
	return false
}

func matchMultiWordClause(toks []sqlToken, idx int, kwCase string) (string, int) {
	w0 := toks[idx].upper
	wordAt := func(offset int) (string, string, bool) {
		if idx+offset >= len(toks) || toks[idx+offset].kind != sqlTokWord {
			return "", "", false
		}
		return toks[idx+offset].raw, toks[idx+offset].upper, true
	}
	r0 := toks[idx].raw
	r1, w1, ok1 := wordAt(1)
	r2, w2, ok2 := wordAt(2)

	if ok1 && ok2 {
		if (w0 == "LEFT" || w0 == "RIGHT" || w0 == "FULL") && w1 == "OUTER" && w2 == "JOIN" {
			return formatKeyword(r0, kwCase) + " " + formatKeyword(r1, kwCase) + " " + formatKeyword(r2, kwCase), 3
		}
	}
	if ok1 {
		pair := w0 + " " + w1
		switch pair {
		case "LEFT JOIN", "RIGHT JOIN", "INNER JOIN", "CROSS JOIN", "FULL JOIN",
			"GROUP BY", "ORDER BY", "UNION ALL", "INSERT INTO", "INSERT ALL", "DELETE FROM":
			return formatKeyword(r0, kwCase) + " " + formatKeyword(r1, kwCase), 2
		}
	}
	return "", 0
}

func formatKeyword(raw, kwCase string) string {
	switch kwCase {
	case "lower":
		return strings.ToLower(raw)
	case "preserve":
		return raw
	default:
		return strings.ToUpper(raw)
	}
}

func isBetweenAndContext(lineSoFar string) bool {
	upper := strings.ToUpper(lineSoFar)
	bIdx := strings.LastIndex(upper, "BETWEEN")
	if bIdx < 0 {
		return false
	}
	// If there is no AND after the last BETWEEN on this line, this AND closes the BETWEEN!
	after := upper[bIdx+len("BETWEEN"):]
	return !strings.Contains(after, " AND ")
}

func needsSpaceBetween(prev, next byte) bool {
	if prev == '(' || prev == '.' || prev == ' ' || prev == '\t' {
		return false
	}
	if next == ')' || next == ',' || next == '.' || next == ';' {
		return false
	}
	return true
}

var spaceBeforeOpenParenKeywords = map[string]bool{
	"IN": true, "NOT": true, "WHERE": true, "AND": true, "OR": true,
	"VALUES": true, "SET": true, "ON": true, "USING": true, "HAVING": true,
	"SELECT": true, "FROM": true, "JOIN": true, "WHEN": true, "THEN": true,
	"ELSE": true, "CASE": true, "AS": true, "ANY": true, "ALL": true,
	"SOME": true, "OVER": true, "FILTER": true, "WITH": true, "INTO": true,
	"UNION": true, "INTERSECT": true, "EXCEPT": true, "CHECK": true,
	"DEFAULT": true, "PRIMARY": true, "UNIQUE": true, "REFERENCES": true,
	"BETWEEN": true, "LIKE": true, "ILIKE": true, "DISTINCT": true,
}

func shouldSpaceBeforeOpenParen(prev string) bool {
	trimmed := strings.TrimRight(prev, " \t")
	if trimmed == "" {
		return false
	}
	last := trimmed[len(trimmed)-1]
	if last == '(' || last == '.' {
		return false
	}
	// If preceded by an identifier/function name, only insert a space for SQL clauses/keywords,
	// preserving arbitrary function calls like my_func(...), DATE_FORMAT(...), JSON_EXTRACT(...).
	r, _ := utf8.DecodeLastRuneInString(trimmed)
	if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$' {
		i := len(trimmed)
		for i > 0 {
			pr, sz := utf8.DecodeLastRuneInString(trimmed[:i])
			if unicode.IsLetter(pr) || unicode.IsDigit(pr) || pr == '_' || pr == '$' {
				i -= sz
			} else {
				break
			}
		}
		word := strings.ToUpper(trimmed[i:])
		return spaceBeforeOpenParenKeywords[word]
	}
	return true
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func scanPlaceholderEnd(src string, start int) int {
	n := len(src)
	i := start + 2
	for i < n {
		if src[i] == '}' {
			return i + 1
		}
		if src[i] == '\n' {
			return i
		}
		i++
	}
	return n
}

func findXMLTagEnd(src string, start int) int {
	inQuote := byte(0)
	for i := start; i < len(src); i++ {
		ch := src[i]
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

func findMatchingJavaParen(src string, openIdx int) int {
	depth := 0
	n := len(src)
	for i := openIdx; i < n; i++ {
		if strings.HasPrefix(src[i:], `"""`) {
			i += 3
			endRel := strings.Index(src[i:], `"""`)
			if endRel < 0 {
				return -1
			}
			i += endRel + 2
			continue
		}
		if src[i] == '"' {
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == '"' {
					break
				}
				i++
			}
			continue
		}
		if src[i] == '(' {
			depth++
		} else if src[i] == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isSingleJavaString(s string) bool {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		if s[i] == '\\' && i+1 < len(s)-1 {
			i++
			continue
		}
		if s[i] == '"' {
			return false
		}
	}
	return true
}

func parseJavaStringArray(body string) ([]string, bool) {
	var parts []string
	i := 0
	n := len(body)
	for i < n {
		for i < n && (body[i] == ' ' || body[i] == '\t' || body[i] == '\r' || body[i] == '\n' || body[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		if body[i] != '"' {
			return nil, false
		}
		start := i
		i++
		for i < n {
			if body[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if body[i] == '"' {
				i++
				break
			}
			i++
		}
		s, err := strconv.Unquote(body[start:i])
		if err != nil {
			return nil, false
		}
		parts = append(parts, s)
	}
	return parts, true
}

// collapseSingleLineSQL collapses whitespace to single spaces while preserving
// spaces inside single-quoted string literals and quoted identifiers.
func collapseSingleLineSQL(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	inSpace := false
	for i := 0; i < n; {
		ch := s[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			if inSpace && b.Len() > 0 {
				b.WriteByte(' ')
				inSpace = false
			}
			q := ch
			b.WriteByte(q)
			i++
			for i < n {
				b.WriteByte(s[i])
				if s[i] == q {
					if q == '\'' && i+1 < n && s[i+1] == '\'' {
						i++
						b.WriteByte(s[i])
						i++
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			inSpace = true
			i++
			continue
		}
		if inSpace && b.Len() > 0 {
			b.WriteByte(' ')
			inSpace = false
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func lineIndentAt(text string, off int) string {
	if off < 0 {
		off = 0
	}
	if off > len(text) {
		off = len(text)
	}
	lineStart := off
	for lineStart > 0 && text[lineStart-1] != '\n' {
		lineStart--
	}
	indentEnd := lineStart
	for indentEnd < len(text) && (text[indentEnd] == ' ' || text[indentEnd] == '\t') {
		indentEnd++
	}
	return text[lineStart:indentEnd]
}

func isXMLNameStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isXMLNameChar(b byte) bool {
	return isXMLNameStart(b) || (b >= '0' && b <= '9') || b == '-' || b == ':'
}

var _ = fmt.Sprintf
