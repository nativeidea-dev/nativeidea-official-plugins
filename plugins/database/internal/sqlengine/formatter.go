package sqlengine

import (
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

var sqlKeywords = map[string]bool{
	"SELECT": true, "DISTINCT": true, "FROM": true, "WHERE": true,
	"JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true, "FULL": true, "OUTER": true, "CROSS": true, "NATURAL": true,
	"ON": true, "USING": true, "AS": true,
	"AND": true, "OR": true, "NOT": true, "IN": true, "IS": true, "NULL": true, "LIKE": true, "ILIKE": true, "BETWEEN": true, "EXISTS": true,
	"GROUP": true, "BY": true, "HAVING": true, "ORDER": true, "ASC": true, "DESC": true, "NULLS": true, "FIRST": true, "LAST": true,
	"LIMIT": true, "OFFSET": true, "FETCH": true, "NEXT": true, "ROWS": true, "ONLY": true,
	"UNION": true, "ALL": true, "INTERSECT": true, "EXCEPT": true,
	"INSERT": true, "INTO": true, "VALUES": true, "DEFAULT": true, "RETURNING": true,
	"UPDATE": true, "SET": true, "DELETE": true,
	"CREATE": true, "TABLE": true, "VIEW": true, "INDEX": true, "UNIQUE": true, "IF": true, "TEMP": true, "TEMPORARY": true,
	"PRIMARY": true, "KEY": true, "FOREIGN": true, "REFERENCES": true, "CONSTRAINT": true, "CHECK": true,
	"ALTER": true, "DROP": true, "TRUNCATE": true, "CASCADE": true, "RESTRICT": true,
	"WITH": true, "RECURSIVE": true,
	"CASE": true, "WHEN": true, "THEN": true, "ELSE": true, "END": true,
	"TRUE": true, "FALSE": true, "CAST": true, "OVER": true, "PARTITION": true,
	"CONFLICT": true, "DO": true, "NOTHING": true,
}

// FormatSQL deterministically formats SQL statements while preserving string literals,
// quoted identifiers, comments, and bind parameters verbatim.
func FormatSQL(sql string, engine model.Engine) string {
	trimmed := strings.TrimSpace(sql)
	if trimmed == "" {
		return ""
	}

	tokens := tokenizeSQL(trimmed, engine)
	if len(tokens) == 0 {
		return trimmed
	}

	var b strings.Builder
	parenDepth := 0
	inSelectList := false
	inCreateCols := false
	inBetween := false
	atLineStart := true
	prevTok := sqlToken{}
	hasPrev := false

	writeIndent := func(extra int) {
		level := parenDepth + extra
		if level < 0 {
			level = 0
		}
		for k := 0; k < level; k++ {
			b.WriteString("  ")
		}
	}

	newline := func(extraIndent int) {
		// Trim trailing spaces on current line.
		s := b.String()
		trimmedEnd := strings.TrimRight(s, " \t")
		if len(trimmedEnd) != len(s) {
			b.Reset()
			b.WriteString(trimmedEnd)
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		writeIndent(extraIndent)
		atLineStart = true
	}

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]

		// Preserve comments verbatim.
		if tok.kind == tokComment {
			if !atLineStart {
				b.WriteByte(' ')
			}
			b.WriteString(tok.text)
			if strings.HasPrefix(tok.text, "--") || strings.HasPrefix(tok.text, "#") {
				newline(0)
			} else {
				atLineStart = false
			}
			prevTok = tok
			hasPrev = true
			continue
		}

		// Statement separator ';'.
		if tok.kind == tokSymbol && tok.text == ";" {
			b.WriteByte(';')
			inSelectList = false
			inCreateCols = false
			if i+1 < len(tokens) {
				b.WriteString("\n\n")
				atLineStart = true
			}
			prevTok = tok
			hasPrev = true
			continue
		}

		// Check multi-word top-level clauses.
		upper := tok.upper
		nextUpper := ""
		if i+1 < len(tokens) && tokens[i+1].kind == tokWord {
			nextUpper = tokens[i+1].upper
		}

		if tok.kind == tokWord && parenDepth == 0 {
			switch {
			case upper == "SELECT":
				if hasPrev && !atLineStart && prevTok.text != ";" {
					newline(0)
				}
				b.WriteString("SELECT")
				inSelectList = true
				atLineStart = false
				prevTok = tok
				hasPrev = true
				continue

			case upper == "FROM", upper == "WHERE", upper == "HAVING", upper == "LIMIT", upper == "OFFSET",
				upper == "VALUES", upper == "SET", upper == "RETURNING":
				inSelectList = false
				if hasPrev {
					newline(0)
				}
				b.WriteString(upper)
				atLineStart = false
				prevTok = tok
				hasPrev = true
				continue

			case (upper == "GROUP" || upper == "ORDER") && nextUpper == "BY":
				inSelectList = false
				if hasPrev {
					newline(0)
				}
				b.WriteString(upper)
				b.WriteString(" BY")
				i++
				atLineStart = false
				prevTok = tokens[i]
				hasPrev = true
				continue

			case upper == "UNION":
				inSelectList = false
				if hasPrev {
					newline(0)
				}
				if nextUpper == "ALL" {
					b.WriteString("UNION ALL")
					i++
				} else {
					b.WriteString("UNION")
				}
				newline(0)
				prevTok = tokens[i]
				hasPrev = true
				continue

			case (upper == "LEFT" || upper == "RIGHT" || upper == "INNER" || upper == "FULL" || upper == "CROSS") &&
				(nextUpper == "JOIN" || nextUpper == "OUTER"):
				inSelectList = false
				if hasPrev {
					newline(0)
				}
				b.WriteString(upper)
				atLineStart = false
				prevTok = tok
				hasPrev = true
				continue

			case upper == "JOIN":
				inSelectList = false
				if hasPrev && !(prevTok.kind == tokWord && (prevTok.upper == "LEFT" || prevTok.upper == "RIGHT" || prevTok.upper == "INNER" || prevTok.upper == "OUTER" || prevTok.upper == "FULL" || prevTok.upper == "CROSS" || prevTok.upper == "NATURAL")) {
					newline(0)
				} else if !atLineStart {
					b.WriteByte(' ')
				}
				b.WriteString("JOIN")
				atLineStart = false
				prevTok = tok
				hasPrev = true
				continue

			case upper == "BETWEEN":
				if !atLineStart && hasPrev && needsSpaceBetween(prevTok, tok) {
					b.WriteByte(' ')
				}
				b.WriteString("BETWEEN")
				inBetween = true
				atLineStart = false
				prevTok = tok
				hasPrev = true
				continue

			case upper == "AND" || upper == "OR":
				if upper == "AND" && inBetween {
					if !atLineStart {
						b.WriteByte(' ')
					}
					b.WriteString("AND")
					inBetween = false
					atLineStart = false
					prevTok = tok
					hasPrev = true
					continue
				}
				inBetween = false
				if hasPrev {
					newline(1)
				}
				b.WriteString(upper)
				atLineStart = false
				prevTok = tok
				hasPrev = true
				continue

			case upper == "CREATE" && (nextUpper == "TABLE" || nextUpper == "TEMP" || nextUpper == "TEMPORARY"):
				if hasPrev && !atLineStart {
					newline(0)
				}
				inCreateCols = true
				b.WriteString("CREATE")
				atLineStart = false
				prevTok = tok
				hasPrev = true
				continue
			}
		}

		// Handle parentheses.
		if tok.kind == tokSymbol && tok.text == "(" {
			if !atLineStart && needsSpaceBeforeLParen(prevTok) {
				b.WriteByte(' ')
			}
			b.WriteByte('(')
			parenDepth++
			if inCreateCols && parenDepth == 1 {
				newline(0)
			} else {
				atLineStart = false
			}
			prevTok = tok
			hasPrev = true
			continue
		}
		if tok.kind == tokSymbol && tok.text == ")" {
			wasCreateBlock := inCreateCols && parenDepth == 1
			if parenDepth > 0 {
				parenDepth--
			}
			if wasCreateBlock {
				newline(0)
				inCreateCols = false
			}
			b.WriteByte(')')
			atLineStart = false
			prevTok = tok
			hasPrev = true
			continue
		}

		// Handle commas.
		if tok.kind == tokSymbol && tok.text == "," {
			b.WriteByte(',')
			if inCreateCols && parenDepth == 1 {
				newline(0)
			} else if inSelectList && parenDepth == 0 {
				newline(1)
			} else {
				atLineStart = false
			}
			prevTok = tok
			hasPrev = true
			continue
		}

		// Decide spacing before current token.
		if !atLineStart && hasPrev && needsSpaceBetween(prevTok, tok) {
			b.WriteByte(' ')
		}

		// Uppercase SQL keywords, preserve identifiers/literals/params verbatim.
		if tok.kind == tokWord && sqlKeywords[tok.upper] {
			// Do not uppercase column/table names right after a dot (e.g. t.order, u.key).
			if !(hasPrev && prevTok.kind == tokSymbol && prevTok.text == ".") {
				b.WriteString(tok.upper)
			} else {
				b.WriteString(tok.text)
			}
		} else {
			b.WriteString(tok.text)
		}
		atLineStart = false
		prevTok = tok
		hasPrev = true
	}

	return strings.TrimSpace(b.String())
}

func needsSpaceBeforeLParen(prev sqlToken) bool {
	if prev.kind == tokSymbol {
		switch prev.text {
		case "(", ".", "::":
			return false
		default:
			return true
		}
	}
	if prev.kind == tokWord {
		// Keywords like IN, VALUES, AS, ON, TABLE take a space before '('.
		switch prev.upper {
		case "IN", "VALUES", "AS", "ON", "FROM", "WHERE", "AND", "OR", "NOT", "EXISTS", "USING", "KEY", "REFERENCES", "OVER", "TABLE", "CONFLICT":
			return true
		default:
			// Function call like COUNT(, SUM(, COALESCE(
			return false
		}
	}
	return true
}

func needsSpaceBetween(prev, curr sqlToken) bool {
	if prev.kind == tokSymbol {
		switch prev.text {
		case "(", ".", "::":
			return false
		}
	}
	if curr.kind == tokSymbol {
		switch curr.text {
		case ".", ",", ")", ";", "::":
			return false
		}
	}
	return true
}
