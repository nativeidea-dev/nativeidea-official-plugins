package sqlengine

import (
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// StatementSpan represents one SQL statement extracted from a script along with
// byte and 0-based line offsets for gutter run icons and caret-based execution.
type StatementSpan struct {
	SQL       string
	StartByte int
	EndByte   int
	StartLine int
	EndLine   int
}

// SplitStatements splits sql into individual statements according to engine dialect rules.
// Handles single/double/backtick quotes, escaped quotes, `--` and MySQL `#` line comments,
// block comments (nested in PostgreSQL), PostgreSQL dollar-quoted strings (`$$...$$` / `$tag$...$tag$`),
// and `DELIMITER` directives.
func SplitStatements(sql string, engine model.Engine) []StatementSpan {
	if len(sql) == 0 {
		return nil
	}
	lineStarts := computeLineStarts(sql)
	delimiter := ";"

	var spans []StatementSpan
	stmtStart := -1
	stmtHasCode := false
	inLineStart := true
	n := len(sql)
	i := 0

	emit := func(endPos int) {
		if stmtStart < 0 || !stmtHasCode {
			stmtStart = -1
			stmtHasCode = false
			return
		}
		raw := sql[stmtStart:endPos]
		trimLeft := len(raw) - len(strings.TrimLeftFunc(raw, unicode.IsSpace))
		trimRight := len(raw) - len(strings.TrimRightFunc(raw, unicode.IsSpace))
		sByte := stmtStart + trimLeft
		eByte := endPos - trimRight
		if sByte < eByte {
			spans = append(spans, StatementSpan{
				SQL:       sql[sByte:eByte],
				StartByte: sByte,
				EndByte:   eByte,
				StartLine: byteOffsetToLine(lineStarts, sByte),
				EndLine:   byteOffsetToLine(lineStarts, eByte-1),
			})
		}
		stmtStart = -1
		stmtHasCode = false
	}

	for i < n {
		// Handle DELIMITER directive at start of a line when not inside a statement.
		if inLineStart && !stmtHasCode {
			if newDelim, nextPos, ok := parseDelimiterDirective(sql, i); ok {
				delimiter = newDelim
				i = nextPos
				inLineStart = true
				continue
			}
		}

		ch := sql[i]

		// Track newlines / whitespace.
		if ch == '\n' {
			i++
			inLineStart = true
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' {
			i++
			continue
		}

		// Line comment: -- (in MySQL requires whitespace/control/EOF after --).
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			isComment := true
			if engine == model.EngineMySQL {
				isComment = i+2 == n || sql[i+2] == ' ' || sql[i+2] == '\t' || sql[i+2] == '\r' || sql[i+2] == '\n'
			}
			if isComment {
				i += 2
				for i < n && sql[i] != '\n' {
					i++
				}
				continue
			}
		}

		// MySQL # line comment.
		if engine == model.EngineMySQL && ch == '#' {
			i++
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}

		// Block comment /* ... */ (nested in PostgreSQL).
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if engine == model.EnginePostgres && sql[i] == '/' && i+1 < n && sql[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if sql[i] == '*' && i+1 < n && sql[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			continue
		}

		// Active delimiter match (outside quotes/comments).
		if delimiter != "" && strings.HasPrefix(sql[i:], delimiter) {
			emit(i)
			i += len(delimiter)
			inLineStart = false
			continue
		}

		inLineStart = false
		if stmtStart < 0 {
			stmtStart = i
		}
		stmtHasCode = true

		// PostgreSQL E'...' backslash-escaped string literal.
		if engine == model.EnginePostgres && (ch == 'E' || ch == 'e') && i+1 < n && sql[i+1] == '\'' {
			prevOK := i == 0 || !isSQLIdentByte(sql[i-1])
			if prevOK {
				i = scanSingleQuoted(sql, i+1, true)
				continue
			}
		}

		// Single-quoted string literal.
		if ch == '\'' {
			i = scanSingleQuoted(sql, i, engine == model.EngineMySQL)
			continue
		}

		// Double-quoted identifier / string literal.
		if ch == '"' {
			i = scanQuoted(sql, i, '"', engine == model.EngineMySQL)
			continue
		}

		// Backtick-quoted identifier (MySQL / SQLite).
		if ch == '`' && (engine == model.EngineMySQL || engine == model.EngineSQLite) {
			i = scanQuoted(sql, i, '`', false)
			continue
		}

		// PostgreSQL dollar-quoted string literal ($tag$...$tag$).
		if engine == model.EnginePostgres && ch == '$' {
			if tag, endTag, ok := matchDollarTag(sql, i); ok {
				if closeIdx := strings.Index(sql[endTag:], tag); closeIdx >= 0 {
					i = endTag + closeIdx + len(tag)
				} else {
					i = n
				}
				continue
			}
		}

		i++
	}

	emit(n)
	return spans
}

// StatementAtOffset returns the SQL statement spanning byteOffset, or the closest preceding
// statement on the same line (for example when the caret is right after a semicolon).
func StatementAtOffset(sql string, engine model.Engine, byteOffset int) (*StatementSpan, bool) {
	spans := SplitStatements(sql, engine)
	if len(spans) == 0 {
		return nil, false
	}
	if byteOffset < 0 {
		byteOffset = 0
	}
	if byteOffset > len(sql) {
		byteOffset = len(sql)
	}
	for i := range spans {
		if byteOffset >= spans[i].StartByte && byteOffset <= spans[i].EndByte {
			s := spans[i]
			return &s, true
		}
	}
	// If caret sits on a delimiter/whitespace right after a statement on the same line, pick it.
	lineStarts := computeLineStarts(sql)
	caretLine := byteOffsetToLine(lineStarts, max(0, byteOffset-1))
	for i := len(spans) - 1; i >= 0; i-- {
		if spans[i].EndByte <= byteOffset && spans[i].EndLine == caretLine {
			s := spans[i]
			return &s, true
		}
	}
	// Otherwise if caret is before the first statement or between statements, pick the nearest preceding or next.
	for i := len(spans) - 1; i >= 0; i-- {
		if spans[i].EndByte <= byteOffset {
			s := spans[i]
			return &s, true
		}
	}
	s := spans[0]
	return &s, true
}

func parseDelimiterDirective(sql string, pos int) (newDelim string, nextPos int, ok bool) {
	n := len(sql)
	i := pos
	for i < n && (sql[i] == ' ' || sql[i] == '\t' || sql[i] == '\r') {
		i++
	}
	const kw = "DELIMITER"
	if i+len(kw) > n || !strings.EqualFold(sql[i:i+len(kw)], kw) {
		return "", pos, false
	}
	j := i + len(kw)
	if j >= n || (sql[j] != ' ' && sql[j] != '\t') {
		return "", pos, false
	}
	for j < n && (sql[j] == ' ' || sql[j] == '\t') {
		j++
	}
	lineEnd := j
	for lineEnd < n && sql[lineEnd] != '\n' && sql[lineEnd] != '\r' {
		lineEnd++
	}
	delim := strings.TrimSpace(sql[j:lineEnd])
	if delim == "" {
		return "", pos, false
	}
	// Advance past newline.
	next := lineEnd
	if next < n && sql[next] == '\r' {
		next++
	}
	if next < n && sql[next] == '\n' {
		next++
	}
	return delim, next, true
}

func scanSingleQuoted(sql string, start int, allowBackslash bool) int {
	n := len(sql)
	i := start + 1
	for i < n {
		if allowBackslash && sql[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if sql[i] == '\'' {
			if i+1 < n && sql[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

func scanQuoted(sql string, start int, quote byte, allowBackslash bool) int {
	n := len(sql)
	i := start + 1
	for i < n {
		if allowBackslash && sql[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if sql[i] == quote {
			if i+1 < n && sql[i+1] == quote {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

// matchDollarTag matches PostgreSQL dollar quote tags: $$ or $ident$ where ident starts with letter/_.
func matchDollarTag(sql string, pos int) (tag string, endPos int, ok bool) {
	n := len(sql)
	if pos >= n || sql[pos] != '$' {
		return "", pos, false
	}
	if pos+1 < n && sql[pos+1] == '$' {
		return "$$", pos + 2, true
	}
	i := pos + 1
	if i >= n || !isDollarTagStart(sql[i]) {
		return "", pos, false
	}
	i++
	for i < n && isDollarTagContinue(sql[i]) {
		i++
	}
	if i < n && sql[i] == '$' {
		return sql[pos : i+1], i + 1, true
	}
	return "", pos, false
}

func isDollarTagStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_' || b >= 0x80
}

func isDollarTagContinue(b byte) bool {
	return isDollarTagStart(b) || (b >= '0' && b <= '9')
}

func isSQLIdentByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func computeLineStarts(s string) []int {
	starts := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func byteOffsetToLine(lineStarts []int, offset int) int {
	if offset <= 0 {
		return 0
	}
	lo, hi := 0, len(lineStarts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if lineStarts[mid] <= offset {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}
