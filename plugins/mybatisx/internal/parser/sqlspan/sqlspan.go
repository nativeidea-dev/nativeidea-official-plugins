package sqlspan

import (
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

// Span represents one SQL body extracted from a Mapper XML statement/<sql> fragment
// or a Java/Kotlin @Select/@Update/@Delete/@Insert annotation, with exact 1:1 byte
// offset mapping back to the original source document.
type Span struct {
	StatementTag     string // "select", "insert", "update", "delete", "sql"
	StatementID      string
	DocStart         int
	DocEnd           int
	Cleaned          string // MyBatis tags and #{}/${} replaced with equal-length SQL-safe text
	OrigOffsets      []int  // optional per-byte document offsets (len == len(Cleaned)+1); when nil, DocStart+idx
	HasInclude       bool   // true if <include .../> appears inside the statement
	HasDynamicDollar bool   // true if ${...} appears inside the statement
}

// OrigOffset maps a byte index in s.Cleaned back to its exact byte offset in the source document.
func (s Span) OrigOffset(idx int) int {
	if idx < 0 {
		idx = 0
	}
	if idx > len(s.Cleaned) {
		idx = len(s.Cleaned)
	}
	if len(s.OrigOffsets) == len(s.Cleaned)+1 {
		return s.OrigOffsets[idx]
	}
	return s.DocStart + idx
}

// CleanOffsetForDoc converts a document byte offset inside s into its byte index in s.Cleaned.
func (s Span) CleanOffsetForDoc(docOffset int) (int, bool) {
	if docOffset < s.DocStart || docOffset > s.DocEnd {
		return 0, false
	}
	if len(s.OrigOffsets) == len(s.Cleaned)+1 {
		// Find the greatest index whose original offset is <= docOffset.
		// Only match if docOffset actually falls inside one of the extracted string literal segments.
		for i := 0; i < len(s.Cleaned); i++ {
			a := s.OrigOffsets[i]
			b := s.OrigOffsets[i+1]
			if docOffset >= a && docOffset <= b {
				if docOffset == b && i+1 < len(s.Cleaned) && s.OrigOffsets[i+1] == b {
					return i + 1, true
				}
				return i, true
			}
		}
		if len(s.Cleaned) > 0 && docOffset == s.OrigOffsets[len(s.Cleaned)] {
			return len(s.Cleaned), true
		}
		return 0, false
	}
	return docOffset - s.DocStart, true
}

// ExtractXMLSpans extracts cleaned SQL spans from all <select|insert|update|delete> statements
// and <sql> fragments in a parsed Mapper XML file.
func ExtractXMLSpans(xm *model.XMLMapper) []Span {
	if xm == nil || !xm.IsMapper {
		return nil
	}
	var out []Span
	addSpan := func(tag, id string, innerStart, innerEnd int) {
		if innerStart < 0 || innerEnd <= innerStart || innerEnd > len(xm.Text) {
			return
		}
		raw := xm.Text[innerStart:innerEnd]
		cleaned, hasInc, hasDollar := cleanMyBatisXMLBody(raw)
		out = append(out, Span{
			StatementTag:     tag,
			StatementID:      id,
			DocStart:         innerStart,
			DocEnd:           innerEnd,
			Cleaned:          cleaned,
			HasInclude:       hasInc,
			HasDynamicDollar: hasDollar,
		})
	}
	for _, st := range xm.Statements {
		addSpan(st.Tag, st.ID, st.InnerStart, st.InnerEnd)
	}
	for _, frag := range xm.SQLFragments {
		addSpan("sql", frag.ID, frag.InnerStart, frag.InnerEnd)
	}
	return out
}

// ExtractAnnotationSpans extracts cleaned SQL spans from @Select, @Update, @Delete, and @Insert
// annotations in Java and Kotlin source files (supporting single strings, string concatenations,
// Java {"...", "..."} string arrays, and JDK 17 / Kotlin """...""" text blocks).
func ExtractAnnotationSpans(text string, isKotlin bool) []Span {
	var out []Span
	n := len(text)
	i := 0
	for i < n {
		// Skip comments and string literals outside annotations.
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
		if text[i] == '"' || text[i] == '\'' {
			q := text[i]
			i++
			for i < n {
				if text[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if text[i] == q {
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

		tag := ""
		annoLen := 0
		switch {
		case hasAnnoPrefix(text, i, "@Select"):
			tag, annoLen = "select", len("@Select")
		case hasAnnoPrefix(text, i, "@Update"):
			tag, annoLen = "update", len("@Update")
		case hasAnnoPrefix(text, i, "@Delete"):
			tag, annoLen = "delete", len("@Delete")
		case hasAnnoPrefix(text, i, "@Insert"):
			tag, annoLen = "insert", len("@Insert")
		}
		if tag == "" {
			i++
			continue
		}

		openParen := i + annoLen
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

		if sp, ok := buildAnnotationSpan(text, tag, openParen+1, closeParen, isKotlin); ok {
			out = append(out, sp)
		}
		i = closeParen + 1
	}
	return out
}

// FindSpanAtOffset returns the span covering docOffset and the corresponding byte offset in Span.Cleaned.
func FindSpanAtOffset(spans []Span, docOffset int) (*Span, int, bool) {
	for i := range spans {
		if cleanOff, ok := spans[i].CleanOffsetForDoc(docOffset); ok {
			return &spans[i], cleanOff, true
		}
	}
	return nil, 0, false
}

func hasAnnoPrefix(text string, idx int, anno string) bool {
	if !strings.HasPrefix(text[idx:], anno) {
		return false
	}
	after := idx + len(anno)
	if after >= len(text) {
		return false
	}
	ch := text[after]
	return ch == '(' || ch == ' ' || ch == '\t'
}

func findMatchingJavaParen(text string, openIdx int) int {
	depth := 0
	n := len(text)
	for i := openIdx; i < n; i++ {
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
			i++
			continue
		}
		if strings.HasPrefix(text[i:], `"""`) {
			i += 3
			endRel := strings.Index(text[i:], `"""`)
			if endRel < 0 {
				return -1
			}
			i += endRel + 2
			continue
		}
		if text[i] == '"' || text[i] == '\'' {
			q := text[i]
			i++
			for i < n {
				if text[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if text[i] == q {
					break
				}
				i++
			}
			continue
		}
		if text[i] == '(' {
			depth++
		} else if text[i] == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// buildAnnotationSpan collects all string literal segments inside @Select(...) into one
// continuous SQL buffer with exact per-byte offsets back into text.
func buildAnnotationSpan(text, tag string, argStart, argEnd int, _ bool) (Span, bool) {
	var rawBuf strings.Builder
	var offsets []int

	docStart := -1
	docEnd := -1

	appendSegByte := func(b byte, origPos int) {
		if docStart < 0 {
			docStart = origPos
		}
		rawBuf.WriteByte(b)
		offsets = append(offsets, origPos)
		if origPos+1 > docEnd {
			docEnd = origPos + 1
		}
	}

	i := argStart
	for i < argEnd {
		if text[i] == '/' && i+1 < argEnd && text[i+1] == '/' {
			for i < argEnd && text[i] != '\n' {
				i++
			}
			continue
		}
		if text[i] == '/' && i+1 < argEnd && text[i+1] == '*' {
			i += 2
			for i+1 < argEnd && !(text[i] == '*' && text[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		if strings.HasPrefix(text[i:argEnd], `"""`) {
			contentStart := i + 3
			endRel := strings.Index(text[contentStart:argEnd], `"""`)
			if endRel < 0 {
				break
			}
			contentEnd := contentStart + endRel
			if rawBuf.Len() > 0 {
				appendSegByte('\n', contentStart)
			}
			if docStart < 0 {
				docStart = contentStart
			}
			if contentEnd > docEnd {
				docEnd = contentEnd
			}
			for j := contentStart; j < contentEnd; j++ {
				appendSegByte(text[j], j)
			}
			i = contentEnd + 3
			continue
		}
		if text[i] == '"' {
			contentStart := i + 1
			if rawBuf.Len() > 0 {
				appendSegByte(' ', contentStart)
			}
			if docStart < 0 {
				docStart = contentStart
			}
			j := contentStart
			for j < argEnd {
				if text[j] == '\\' && j+1 < argEnd {
					switch text[j+1] {
					case 'n':
						appendSegByte('\n', j)
					case 'r':
						appendSegByte('\r', j)
					case 't':
						appendSegByte('\t', j)
					case '"', '\\', '\'':
						appendSegByte(text[j+1], j+1)
					default:
						appendSegByte(text[j+1], j+1)
					}
					j += 2
					continue
				}
				if text[j] == '"' {
					if j > docEnd {
						docEnd = j
					}
					j++
					break
				}
				appendSegByte(text[j], j)
				j++
			}
			i = j
			continue
		}
		i++
	}

	if docStart < 0 {
		return Span{}, false
	}
	if docEnd < docStart {
		docEnd = docStart
	}
	offsets = append(offsets, docEnd)

	cleaned, hasInc, hasDollar := cleanMyBatisXMLBody(rawBuf.String())
	return Span{
		StatementTag:     tag,
		DocStart:         docStart,
		DocEnd:           docEnd,
		Cleaned:          cleaned,
		OrigOffsets:      offsets,
		HasInclude:       hasInc,
		HasDynamicDollar: hasDollar,
	}, true
}

// cleanMyBatisXMLBody strips MyBatis dynamic XML tags, XML comments, CDATA wrappers, and #{}/${}
// placeholders into equal-byte-length SQL-safe text so every byte offset is preserved 1:1.
func cleanMyBatisXMLBody(raw string) (cleaned string, hasInclude bool, hasDynamicDollar bool) {
	buf := []byte(raw)
	n := len(buf)
	blankRange := func(start, end int) {
		for k := start; k < end && k < n; k++ {
			if buf[k] != '\n' && buf[k] != '\r' {
				buf[k] = ' '
			}
		}
	}

	i := 0
	for i < n {
		// XML comment: <!-- ... -->
		if i+4 <= n && string(buf[i:i+4]) == "<!--" {
			endRel := strings.Index(string(buf[i+4:]), "-->")
			if endRel < 0 {
				blankRange(i, n)
				break
			}
			end := i + 4 + endRel + 3
			blankRange(i, end)
			i = end
			continue
		}

		// CDATA: <![CDATA[ ... ]]> — strip markers, keep SQL body verbatim!
		if i+9 <= n && string(buf[i:i+9]) == "<![CDATA[" {
			blankRange(i, i+9)
			i += 9
			endRel := strings.Index(string(buf[i:]), "]]>")
			if endRel >= 0 {
				// Leave inner SQL intact, mask any #{}/${} inside it as normal loop continues,
				// and blank the closing ]]> right now.
				closePos := i + endRel
				blankRange(closePos, closePos+3)
			}
			continue
		}

		// #{...} or ${...} placeholder
		if (buf[i] == '#' || buf[i] == '$') && i+1 < n && buf[i+1] == '{' {
			isDollar := buf[i] == '$'
			if isDollar {
				hasDynamicDollar = true
			}
			j := i + 2
			for j < n && buf[j] != '}' && buf[j] != '\n' {
				j++
			}
			end := j
			if j < n && buf[j] == '}' {
				end = j + 1
			}
			// Replace with SQL parameter placeholder '?' + spaces so WHERE col = #{x} parses cleanly.
			buf[i] = '?'
			blankRange(i+1, end)
			i = end
			continue
		}

		// XML tag: <if ...>, </if>, <where>, <set>, <foreach ...>, <include .../>, <script>, etc.
		if buf[i] == '<' && i+1 < n && (buf[i+1] == '/' || isXMLTagStartByte(buf[i+1])) {
			end := findXMLTagEnd(buf, i+1)
			if end < 0 {
				blankRange(i, n)
				break
			}
			tagText := string(buf[i : end+1])
			lowerTag := strings.ToLower(tagText)
			if strings.HasPrefix(lowerTag, "<include") {
				hasInclude = true
			}
			switch lowerTag {
			case "<where>":
				// Exact same length (7 bytes): preserves 1:1 byte offsets and clause context!
				copy(buf[i:end+1], " WHERE ")
			case "<set>":
				// Exact same length (5 bytes): preserves 1:1 byte offsets and clause context!
				copy(buf[i:end+1], " SET ")
			default:
				blankRange(i, end+1)
			}
			i = end + 1
			continue
		}

		i++
	}

	return string(buf), hasInclude, hasDynamicDollar
}

func isXMLTagStartByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func findXMLTagEnd(buf []byte, start int) int {
	inQuote := byte(0)
	for i := start; i < len(buf); i++ {
		ch := buf[i]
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

// --- SQL Tokenizer & Reference Analyzer ---

// TokenKind classifies a SQL token.
type TokenKind int

const (
	TokIdent TokenKind = iota
	TokQuotedIdent
	TokNumber
	TokString
	TokParam // '?'
	TokPunct
)

// Token represents one SQL lexical token inside Span.Cleaned.
type Token struct {
	Kind  TokenKind
	Raw   string
	Value string // unquoted identifier value for TokIdent/TokQuotedIdent
	Upper string // uppercase Value for keyword matching (empty for quoted idents)
	Start int
	End   int
}

// TableRef represents a concrete table reference in a SQL statement.
type TableRef struct {
	Schema string
	Table  string
	Alias  string
	Start  int // start byte offset in Span.Cleaned
	End    int // end byte offset in Span.Cleaned
}

// ColumnRef represents a column identifier reference in a SQL statement.
type ColumnRef struct {
	Qualifier string // optional table/alias qualifier before '.'
	Column    string
	Start     int // start byte offset of column identifier in Span.Cleaned
	End       int // end byte offset of column identifier in Span.Cleaned
	Clause    string
}

// Analysis contains extracted CTEs, table references, aliases, and column references for one SQL span.
type Analysis struct {
	Tokens          []Token
	CTEs            map[string]bool     // lowercase CTE names
	SubqueryAliases map[string]bool     // lowercase aliases of derived subqueries or CTEs
	Tables          []TableRef          // concrete non-CTE table references
	AliasToTable    map[string]TableRef // lowercase alias or table name -> TableRef
	SelectAliases   map[string]bool     // lowercase output column aliases in SELECT list
	Columns         []ColumnRef         // candidate column references
	HasSubquery     bool
}

// TokenizeSQL tokenizes cleaned SQL into Tokens with exact byte offsets.
func TokenizeSQL(sql string) []Token {
	var toks []Token
	n := len(sql)
	i := 0
	for i < n {
		ch := sql[i]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			i++
			continue
		}
		// Line comment -- ...
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		// Block comment /* ... */
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			i += 2
			for i+1 < n && !(sql[i] == '*' && sql[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			continue
		}
		// Single-quoted string literal
		if ch == '\'' {
			start := i
			i++
			for i < n {
				if sql[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			toks = append(toks, Token{Kind: TokString, Raw: sql[start:i], Start: start, End: i})
			continue
		}
		// Backtick or double-quoted identifier
		if ch == '`' || ch == '"' {
			q := ch
			start := i
			i++
			for i < n {
				if sql[i] == q {
					if i+1 < n && sql[i+1] == q {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			raw := sql[start:i]
			val := raw
			if len(raw) >= 2 && raw[len(raw)-1] == q {
				val = strings.ReplaceAll(raw[1:len(raw)-1], string([]byte{q, q}), string(q))
			}
			toks = append(toks, Token{Kind: TokQuotedIdent, Raw: raw, Value: val, Start: start, End: i})
			continue
		}
		// Parameter placeholder '?'
		if ch == '?' {
			toks = append(toks, Token{Kind: TokParam, Raw: "?", Start: i, End: i + 1})
			i++
			continue
		}
		// Number literal
		if ch >= '0' && ch <= '9' {
			start := i
			for i < n && ((sql[i] >= '0' && sql[i] <= '9') || sql[i] == '.' || sql[i] == 'x' || sql[i] == 'X' || (sql[i] >= 'a' && sql[i] <= 'f') || (sql[i] >= 'A' && sql[i] <= 'F')) {
				i++
			}
			toks = append(toks, Token{Kind: TokNumber, Raw: sql[start:i], Start: start, End: i})
			continue
		}
		// Unquoted identifier or keyword
		if isSQLIdentStart(ch) {
			start := i
			i++
			for i < n && isSQLIdentPart(sql[i]) {
				i++
			}
			raw := sql[start:i]
			toks = append(toks, Token{
				Kind:  TokIdent,
				Raw:   raw,
				Value: raw,
				Upper: strings.ToUpper(raw),
				Start: start,
				End:   i,
			})
			continue
		}
		// Operators & punctuation
		start := i
		if i+1 < n {
			two := sql[i : i+2]
			if two == "<=" || two == ">=" || two == "<>" || two == "!=" || two == "||" || two == "::" || two == "->>" || two == "->" {
				i += 2
				toks = append(toks, Token{Kind: TokPunct, Raw: two, Start: start, End: i})
				continue
			}
		}
		i++
		toks = append(toks, Token{Kind: TokPunct, Raw: sql[start:i], Start: start, End: i})
	}
	return toks
}

func isSQLIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isSQLIdentPart(b byte) bool {
	return isSQLIdentStart(b) || (b >= '0' && b <= '9') || b == '$'
}

func isIdentToken(t Token) bool {
	return t.Kind == TokIdent || t.Kind == TokQuotedIdent
}

// AnalyzeSQL extracts CTEs, table references, aliases, and column references from a cleaned SQL span.
func AnalyzeSQL(span Span) Analysis {
	toks := TokenizeSQL(span.Cleaned)
	a := Analysis{
		Tokens:          toks,
		CTEs:            make(map[string]bool),
		SubqueryAliases: make(map[string]bool),
		AliasToTable:    make(map[string]TableRef),
		SelectAliases:   make(map[string]bool),
	}
	n := len(toks)
	if n == 0 {
		return a
	}

	// Pass 1: Collect CTE names from WITH [RECURSIVE] name [(...)] AS (...), name2 AS (...)
	collectCTEs(toks, a.CTEs)

	// Pass 2: Collect table references, aliases, and derived subquery aliases.
	collectTables(toks, &a)

	// Pass 3: Collect SELECT aliases and candidate column references.
	collectColumns(toks, &a)

	return a
}

func collectCTEs(toks []Token, ctes map[string]bool) {
	n := len(toks)
	for i := 0; i < n; i++ {
		if toks[i].Upper != "WITH" {
			continue
		}
		j := i + 1
		if j < n && toks[j].Upper == "RECURSIVE" {
			j++
		}
		for j < n {
			if !isIdentToken(toks[j]) || isSQLKeyword(toks[j].Upper) {
				break
			}
			cteName := strings.ToLower(toks[j].Value)
			j++
			// Optional column list: cte(a, b)
			if j < n && toks[j].Raw == "(" {
				j = skipBalancedParens(toks, j)
			}
			if j >= n || toks[j].Upper != "AS" {
				break
			}
			j++
			// Optional PG MATERIALIZED / NOT MATERIALIZED
			if j < n && toks[j].Upper == "NOT" {
				j++
			}
			if j < n && toks[j].Upper == "MATERIALIZED" {
				j++
			}
			if j >= n || toks[j].Raw != "(" {
				break
			}
			ctes[cteName] = true
			j = skipBalancedParens(toks, j)
			if j < n && toks[j].Raw == "," {
				j++
				continue
			}
			break
		}
	}
}

func skipBalancedParens(toks []Token, openIdx int) int {
	if openIdx >= len(toks) || toks[openIdx].Raw != "(" {
		return openIdx
	}
	depth := 0
	for i := openIdx; i < len(toks); i++ {
		if toks[i].Raw == "(" {
			depth++
		} else if toks[i].Raw == ")" {
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(toks)
}

func collectTables(toks []Token, a *Analysis) {
	n := len(toks)
	inFuncFromParen := make([]bool, 0, 4)

	for i := 0; i < n; i++ {
		t := toks[i]
		if t.Raw == "(" {
			// Detect EXTRACT(... FROM ...) / TRIM(... FROM ...) / SUBSTRING(... FROM ...)
			prevUpper := ""
			if i > 0 {
				prevUpper = toks[i-1].Upper
			}
			isFuncFrom := prevUpper == "EXTRACT" || prevUpper == "TRIM" || prevUpper == "SUBSTRING" || prevUpper == "OVERLAY" || prevUpper == "POSITION"
			inFuncFromParen = append(inFuncFromParen, isFuncFrom)
			continue
		}
		if t.Raw == ")" {
			if len(inFuncFromParen) > 0 {
				inFuncFromParen = inFuncFromParen[:len(inFuncFromParen)-1]
			}
			continue
		}

		switch t.Upper {
		case "FROM":
			if len(inFuncFromParen) > 0 && inFuncFromParen[len(inFuncFromParen)-1] {
				continue
			}
			// Parse one or more comma-separated table specs after FROM.
			j := i + 1
			for j < n {
				nextJ, ok := parseTableSpec(toks, j, a)
				if !ok {
					break
				}
				j = nextJ
				if j < n && toks[j].Raw == "," {
					j++
					continue
				}
				break
			}

		case "JOIN":
			parseTableSpec(toks, i+1, a)

		case "INTO":
			// INSERT [IGNORE] INTO table
			if i > 0 && (toks[i-1].Upper == "INSERT" || toks[i-1].Upper == "IGNORE" || toks[i-1].Upper == "REPLACE" || toks[i-1].Upper == "OR") {
				parseTableSpec(toks, i+1, a)
			}

		case "UPDATE":
			// Skip "FOR UPDATE" and "ON DUPLICATE KEY UPDATE" and "ON CONFLICT ... DO UPDATE".
			if i > 0 && (toks[i-1].Upper == "FOR" || toks[i-1].Upper == "KEY" || toks[i-1].Upper == "DO") {
				continue
			}
			j := i + 1
			if j < n && (toks[j].Upper == "LOW_PRIORITY" || toks[j].Upper == "IGNORE" || toks[j].Upper == "ONLY") {
				j++
			}
			parseTableSpec(toks, j, a)
		}
	}
}

func parseTableSpec(toks []Token, start int, a *Analysis) (int, bool) {
	n := len(toks)
	if start >= n {
		return start, false
	}
	// Derived table subquery: (SELECT ...) [AS] alias
	if toks[start].Raw == "(" {
		a.HasSubquery = true
		after := skipBalancedParens(toks, start)
		alias, next := parseOptionalAlias(toks, after)
		if alias != "" {
			a.SubqueryAliases[strings.ToLower(alias)] = true
		}
		return next, true
	}
	if toks[start].Kind == TokParam {
		// Dynamic table like FROM ${tableName} -> masked as '?'
		a.HasSubquery = true
		return start + 1, true
	}
	if !isIdentToken(toks[start]) || (toks[start].Kind == TokIdent && isTableStopKeyword(toks[start].Upper)) {
		return start, false
	}

	schemaName := ""
	tableTok := toks[start]
	j := start + 1
	if j+1 < n && toks[j].Raw == "." && isIdentToken(toks[j+1]) {
		schemaName = tableTok.Value
		tableTok = toks[j+1]
		j += 2
	}

	// Skip SQL pseudo-table DUAL
	if strings.EqualFold(tableTok.Value, "DUAL") && schemaName == "" {
		return j, true
	}

	alias, next := parseOptionalAlias(toks, j)
	lowerTbl := strings.ToLower(tableTok.Value)

	if schemaName == "" && a.CTEs[lowerTbl] {
		a.SubqueryAliases[lowerTbl] = true
		if alias != "" {
			a.SubqueryAliases[strings.ToLower(alias)] = true
		}
		return next, true
	}

	ref := TableRef{
		Schema: schemaName,
		Table:  tableTok.Value,
		Alias:  alias,
		Start:  tableTok.Start,
		End:    tableTok.End,
	}
	a.Tables = append(a.Tables, ref)
	a.AliasToTable[lowerTbl] = ref
	if alias != "" {
		a.AliasToTable[strings.ToLower(alias)] = ref
	}
	return next, true
}

func parseOptionalAlias(toks []Token, idx int) (string, int) {
	n := len(toks)
	if idx >= n {
		return "", idx
	}
	if toks[idx].Upper == "AS" {
		if idx+1 < n && isIdentToken(toks[idx+1]) && !(toks[idx+1].Kind == TokIdent && isTableStopKeyword(toks[idx+1].Upper)) {
			return toks[idx+1].Value, idx + 2
		}
		return "", idx
	}
	if isIdentToken(toks[idx]) && !(toks[idx].Kind == TokIdent && isTableStopKeyword(toks[idx].Upper)) {
		return toks[idx].Value, idx + 1
	}
	return "", idx
}

func collectColumns(toks []Token, a *Analysis) {
	n := len(toks)
	clause := ""
	insertTable := ""
	parenDepth := 0
	inInsertCols := false
	insertColsDepth := 0
	skipFromUntilClause := false

	for i := 0; i < n; i++ {
		t := toks[i]
		if t.Raw == "(" {
			parenDepth++
			// INSERT INTO tbl (col1, col2) VALUES (...)
			if clause == "INTO" && insertTable != "" && !inInsertCols && parenDepth == 1 {
				// Make sure it's not a subquery "(SELECT ..."
				if i+1 < n && toks[i+1].Upper != "SELECT" && toks[i+1].Upper != "WITH" {
					inInsertCols = true
					insertColsDepth = parenDepth
				}
			}
			continue
		}
		if t.Raw == ")" {
			if inInsertCols && parenDepth == insertColsDepth {
				inInsertCols = false
			}
			if parenDepth > 0 {
				parenDepth--
			}
			continue
		}

		// Track top-level and subquery clauses.
		switch t.Upper {
		case "SELECT":
			clause = "SELECT"
			skipFromUntilClause = false
			continue
		case "FROM":
			// Only switch out of SELECT if not inside EXTRACT(... FROM ...)
			if i > 0 && toks[i-1].Upper != "EXTRACT" {
				clause = "FROM"
				skipFromUntilClause = true
			}
			continue
		case "JOIN":
			clause = "JOIN"
			skipFromUntilClause = true
			continue
		case "ON":
			clause = "ON"
			skipFromUntilClause = false
			continue
		case "WHERE":
			clause = "WHERE"
			skipFromUntilClause = false
			continue
		case "SET":
			clause = "SET"
			skipFromUntilClause = false
			continue
		case "GROUP":
			if i+1 < n && toks[i+1].Upper == "BY" {
				clause = "GROUP BY"
				skipFromUntilClause = false
				i++
				continue
			}
		case "ORDER":
			if i+1 < n && toks[i+1].Upper == "BY" {
				clause = "ORDER BY"
				skipFromUntilClause = false
				i++
				continue
			}
		case "HAVING":
			clause = "HAVING"
			skipFromUntilClause = false
			continue
		case "VALUES", "VALUE":
			clause = "VALUES"
			inInsertCols = false
			skipFromUntilClause = false
			continue
		case "LIMIT", "OFFSET", "FETCH", "UNION", "INTERSECT", "EXCEPT", "RETURNING":
			if t.Upper == "RETURNING" {
				clause = "SELECT"
			} else {
				clause = t.Upper
			}
			skipFromUntilClause = false
			continue
		case "INTO":
			clause = "INTO"
			insertTable = ""
			if i+1 < n && isIdentToken(toks[i+1]) {
				insertTable = toks[i+1].Value
				if i+3 < n && toks[i+2].Raw == "." && isIdentToken(toks[i+3]) {
					insertTable = toks[i+3].Value
				}
			}
			continue
		case "UPDATE":
			if i > 0 && (toks[i-1].Upper == "FOR" || toks[i-1].Upper == "KEY" || toks[i-1].Upper == "DO") {
				clause = "SET"
				skipFromUntilClause = false
				continue
			}
			clause = "UPDATE"
			skipFromUntilClause = true
			continue
		}

		// Record explicit SELECT aliases: "... AS alias"
		if clause == "SELECT" && t.Upper == "AS" && i+1 < n && isIdentToken(toks[i+1]) {
			a.SelectAliases[strings.ToLower(toks[i+1].Value)] = true
			i++
			continue
		}

		if skipFromUntilClause {
			continue
		}
		if clause == "LIMIT" || clause == "OFFSET" || clause == "FETCH" || clause == "VALUES" || clause == "UPDATE" || clause == "" {
			continue
		}
		if clause == "INTO" && !inInsertCols {
			continue
		}

		// Skip PostgreSQL type cast "::type"
		if i > 0 && toks[i-1].Raw == "::" {
			continue
		}

		// Qualified reference: qualifier.column
		if isIdentToken(t) && i+2 < n && toks[i+1].Raw == "." {
			qual := t.Value
			nextTok := toks[i+2]
			if nextTok.Raw == "*" {
				i += 2
				continue
			}
			if isIdentToken(nextTok) {
				// Skip function calls like schema.func(...)
				if i+3 < n && toks[i+3].Raw == "(" {
					i += 2
					continue
				}
				a.Columns = append(a.Columns, ColumnRef{
					Qualifier: qual,
					Column:    nextTok.Value,
					Start:     nextTok.Start,
					End:       nextTok.End,
					Clause:    clause,
				})
				// If in SELECT list, check for implicit alias right after qualifier.col (e.g. "u.name uname,")
				if clause == "SELECT" && i+3 < n && isImplicitSelectAlias(toks, i+3) {
					a.SelectAliases[strings.ToLower(toks[i+3].Value)] = true
					i += 3
					continue
				}
				i += 2
				continue
			}
		}

		// Unqualified column identifier
		if !isIdentToken(t) {
			continue
		}
		if t.Kind == TokIdent && isSQLKeyword(t.Upper) {
			continue
		}
		// Skip function calls: ident(
		if i+1 < n && toks[i+1].Raw == "(" {
			continue
		}
		// Skip implicit SELECT aliases immediately after an expression/closing paren/literal/ident
		if clause == "SELECT" && i > 0 && isPrecededByExprEnd(toks[i-1]) {
			a.SelectAliases[strings.ToLower(t.Value)] = true
			continue
		}
		// Skip interval units like INTERVAL 7 DAY
		if i > 0 && toks[i-1].Kind == TokNumber {
			continue
		}

		qual := ""
		if inInsertCols {
			qual = insertTable
		}
		a.Columns = append(a.Columns, ColumnRef{
			Qualifier: qual,
			Column:    t.Value,
			Start:     t.Start,
			End:       t.End,
			Clause:    clause,
		})
	}
}

func isImplicitSelectAlias(toks []Token, idx int) bool {
	if idx >= len(toks) {
		return false
	}
	t := toks[idx]
	if !isIdentToken(t) {
		return false
	}
	if t.Kind == TokIdent && isSQLKeyword(t.Upper) {
		return false
	}
	if idx+1 < len(toks) {
		next := toks[idx+1]
		return next.Raw == "," || next.Upper == "FROM" || next.Upper == "INTO" || next.Raw == ")"
	}
	return true
}

func isPrecededByExprEnd(prev Token) bool {
	if prev.Raw == ")" || prev.Kind == TokNumber || prev.Kind == TokString || prev.Kind == TokParam {
		return true
	}
	if isIdentToken(prev) && !(prev.Kind == TokIdent && isSQLKeyword(prev.Upper)) {
		return true
	}
	return false
}

func isTableStopKeyword(u string) bool {
	switch u {
	case "WHERE", "SET", "VALUES", "VALUE", "SELECT", "FROM", "JOIN", "INNER", "LEFT", "RIGHT",
		"FULL", "CROSS", "OUTER", "NATURAL", "ON", "USING", "GROUP", "ORDER", "HAVING", "LIMIT",
		"OFFSET", "UNION", "INTERSECT", "EXCEPT", "AS", "INTO", "AND", "OR", "FOR", "LOCK",
		"FORCE", "USE", "IGNORE", "RETURNING", "WITH", "WINDOW", "QUALIFY":
		return true
	}
	return false
}

// isSQLKeyword returns true for standard SQL keywords, literals, data types, and common
// dialect pseudo-columns/constants so they are never misidentified as column names.
func isSQLKeyword(u string) bool {
	if u == "" {
		return false
	}
	_, ok := sqlKeywords[u]
	return ok
}

var sqlKeywords = map[string]struct{}{
	"SELECT": {}, "DISTINCT": {}, "ALL": {}, "TOP": {}, "FROM": {}, "WHERE": {}, "AND": {}, "OR": {}, "NOT": {},
	"IN": {}, "IS": {}, "NULL": {}, "TRUE": {}, "FALSE": {}, "UNKNOWN": {}, "LIKE": {}, "ILIKE": {}, "RLIKE": {},
	"REGEXP": {}, "BETWEEN": {}, "EXISTS": {}, "ANY": {}, "SOME": {}, "CASE": {}, "WHEN": {}, "THEN": {}, "ELSE": {},
	"END": {}, "AS": {}, "ON": {}, "USING": {}, "JOIN": {}, "INNER": {}, "LEFT": {}, "RIGHT": {}, "FULL": {},
	"OUTER": {}, "CROSS": {}, "NATURAL": {}, "STRAIGHT_JOIN": {}, "GROUP": {}, "ORDER": {}, "BY": {}, "ASC": {},
	"DESC": {}, "NULLS": {}, "FIRST": {}, "LAST": {}, "HAVING": {}, "LIMIT": {}, "OFFSET": {}, "FETCH": {},
	"NEXT": {}, "ROW": {}, "ROWS": {}, "ONLY": {}, "UNION": {}, "INTERSECT": {}, "EXCEPT": {}, "INSERT": {},
	"INTO": {}, "VALUES": {}, "VALUE": {}, "DEFAULT": {}, "UPDATE": {}, "SET": {}, "DELETE": {}, "MERGE": {},
	"REPLACE": {}, "TRUNCATE": {}, "CREATE": {}, "ALTER": {}, "DROP": {}, "TABLE": {}, "VIEW": {}, "INDEX": {},
	"WITH": {}, "RECURSIVE": {}, "MATERIALIZED": {}, "OVER": {}, "PARTITION": {}, "RANGE": {}, "UNBOUNDED": {},
	"PRECEDING": {}, "FOLLOWING": {}, "CURRENT": {}, "FILTER": {}, "WITHIN": {}, "WINDOW": {},
	"FOR": {}, "SHARE": {}, "NOWAIT": {}, "SKIP": {}, "LOCKED": {}, "DUPLICATE": {}, "KEY": {}, "CONFLICT": {},
	"DO": {}, "NOTHING": {}, "EXCLUDED": {}, "RETURNING": {}, "IGNORE": {}, "LOW_PRIORITY": {}, "HIGH_PRIORITY": {},
	"STRAIGHT": {}, "SQL_CALC_FOUND_ROWS": {}, "SQL_NO_CACHE": {}, "SQL_CACHE": {}, "FORCE": {}, "USE": {},
	"COLLATE": {}, "BINARY": {}, "ESCAPE": {}, "SOUNDS": {}, "GLOB": {}, "MATCH": {}, "AGAINST": {},
	"DIV": {}, "MOD": {}, "XOR": {}, "CAST": {}, "CONVERT": {}, "INTERVAL": {}, "EXTRACT": {}, "TRIM": {},
	"LEADING": {}, "TRAILING": {}, "BOTH": {}, "SUBSTRING": {}, "POSITION": {}, "OVERLAY": {}, "PLACING": {},
	// Common SQL date/time units & pseudo-constants
	"YEAR": {}, "QUARTER": {}, "MONTH": {}, "WEEK": {}, "DAY": {}, "HOUR": {}, "MINUTE": {}, "SECOND": {},
	"MICROSECOND": {}, "MILLISECOND": {}, "EPOCH": {}, "TIMEZONE": {}, "ZONE": {},
	"CURRENT_TIMESTAMP": {}, "CURRENT_DATE": {}, "CURRENT_TIME": {}, "CURRENT_USER": {}, "SESSION_USER": {},
	"LOCALTIME": {}, "LOCALTIMESTAMP": {}, "SYSDATE": {}, "SYSTIMESTAMP": {}, "ROWNUM": {}, "ROWID": {},
	"LEVEL": {}, "NEXTVAL": {}, "CURRVAL": {}, "DUAL": {},
	// Common SQL types used inside CAST(... AS TYPE)
	"CHAR": {}, "NCHAR": {}, "VARCHAR": {}, "VARCHAR2": {}, "NVARCHAR": {}, "TEXT": {}, "CLOB": {}, "BLOB": {},
	"INT": {}, "INTEGER": {}, "BIGINT": {}, "SMALLINT": {}, "TINYINT": {}, "MEDIUMINT": {}, "SIGNED": {},
	"UNSIGNED": {}, "DECIMAL": {}, "NUMERIC": {}, "NUMBER": {}, "FLOAT": {}, "DOUBLE": {}, "REAL": {},
	"PRECISION": {}, "BOOLEAN": {}, "BOOL": {}, "BIT": {}, "DATE": {}, "TIME": {}, "DATETIME": {},
	"TIMESTAMP": {}, "TIMESTAMPTZ": {}, "JSON": {}, "JSONB": {}, "UUID": {}, "BYTEA": {}, "VARBINARY": {},
	"ARRAY": {}, "CHARACTER": {}, "VARYING": {}, "ZONE_OFFSET": {},
}

// IsWordChar reports whether r is a valid SQL identifier rune.
func IsWordChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}
