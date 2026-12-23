package sqlengine

import (
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// StatementKind categorizes the high-level effect of a SQL statement.
type StatementKind string

const (
	KindRead        StatementKind = "read"
	KindWrite       StatementKind = "write"
	KindDDL         StatementKind = "ddl"
	KindTransaction StatementKind = "transaction"
	KindAdmin       StatementKind = "admin"
	KindUnknown     StatementKind = "unknown"
)

// Classification summarizes read-only and destructive-operation analysis for one SQL statement.
type Classification struct {
	Kind              StatementKind
	PrimaryVerb       string
	IsReadOnly        bool
	IsDestructive     bool
	DestructiveReason string
}

type sqlTokKind int

const (
	tokWord sqlTokKind = iota
	tokString
	tokIdent
	tokNumber
	tokComment
	tokSymbol
	tokParam
)

type sqlToken struct {
	kind  sqlTokKind
	text  string
	upper string
	start int
	end   int
}

// Classify analyzes a SQL statement for read-only safety and destructive operations
// (DROP, TRUNCATE, ALTER, and DELETE/UPDATE without a top-level WHERE clause, including after CTEs).
func Classify(sql string, engine model.Engine) Classification {
	rawTokens := tokenizeSQL(sql, engine)
	// Filter out comments for semantic classification.
	tokens := make([]sqlToken, 0, len(rawTokens))
	for _, t := range rawTokens {
		if t.kind != tokComment {
			tokens = append(tokens, t)
		}
	}
	if len(tokens) == 0 {
		return Classification{Kind: KindUnknown, IsReadOnly: true}
	}

	// Resolve leading WITH [RECURSIVE] CTEs to locate the effective main verb and its token index.
	verbIdx := 0
	if tokens[0].kind == tokWord && tokens[0].upper == "WITH" {
		if mainIdx := findMainVerbAfterCTE(tokens); mainIdx >= 0 {
			verbIdx = mainIdx
		}
	}

	verb := tokens[verbIdx].upper
	switch verb {
	case "SELECT", "VALUES", "TABLE":
		// Detect SELECT ... INTO (PostgreSQL table creation / MySQL INTO OUTFILE).
		if hasTopLevelKeyword(tokens[verbIdx+1:], "INTO") {
			return Classification{
				Kind:        KindWrite,
				PrimaryVerb: verb,
				IsReadOnly:  false,
			}
		}
		return Classification{
			Kind:        KindRead,
			PrimaryVerb: verb,
			IsReadOnly:  true,
		}

	case "SHOW", "DESCRIBE", "DESC", "HELP":
		return Classification{
			Kind:        KindRead,
			PrimaryVerb: verb,
			IsReadOnly:  true,
		}

	case "EXPLAIN":
		// EXPLAIN ANALYZE executes the underlying statement; check if underlying statement writes.
		rest := tokens[verbIdx+1:]
		if hasTopLevelKeyword(rest, "ANALYZE") || hasTopLevelKeyword(rest, "ANALYSE") {
			innerStart := findExplainInnerStart(rest)
			if innerStart < len(rest) {
				innerSQL := sql[rest[innerStart].start:]
				innerCls := Classify(innerSQL, engine)
				if !innerCls.IsReadOnly {
					return Classification{
						Kind:              innerCls.Kind,
						PrimaryVerb:       "EXPLAIN",
						IsReadOnly:        false,
						IsDestructive:     innerCls.IsDestructive,
						DestructiveReason: innerCls.DestructiveReason,
					}
				}
			}
		}
		return Classification{
			Kind:        KindRead,
			PrimaryVerb: "EXPLAIN",
			IsReadOnly:  true,
		}

	case "PRAGMA":
		// PRAGMA foo = val mutates SQLite settings; PRAGMA foo or PRAGMA foo(...) reads metadata.
		for _, t := range tokens[verbIdx+1:] {
			if t.kind == tokSymbol && t.text == "=" {
				return Classification{
					Kind:        KindAdmin,
					PrimaryVerb: "PRAGMA",
					IsReadOnly:  false,
				}
			}
		}
		return Classification{
			Kind:        KindRead,
			PrimaryVerb: "PRAGMA",
			IsReadOnly:  true,
		}

	case "INSERT", "REPLACE", "MERGE", "UPSERT", "COPY":
		return Classification{
			Kind:        KindWrite,
			PrimaryVerb: verb,
			IsReadOnly:  false,
		}

	case "UPDATE":
		hasWhere := hasTopLevelKeyword(tokens[verbIdx+1:], "WHERE")
		cls := Classification{
			Kind:        KindWrite,
			PrimaryVerb: "UPDATE",
			IsReadOnly:  false,
		}
		if !hasWhere {
			cls.IsDestructive = true
			cls.DestructiveReason = "UPDATE without WHERE clause"
		}
		return cls

	case "DELETE":
		hasWhere := hasTopLevelKeyword(tokens[verbIdx+1:], "WHERE")
		cls := Classification{
			Kind:        KindWrite,
			PrimaryVerb: "DELETE",
			IsReadOnly:  false,
		}
		if !hasWhere {
			cls.IsDestructive = true
			cls.DestructiveReason = "DELETE without WHERE clause"
		}
		return cls

	case "DROP":
		return Classification{
			Kind:              KindDDL,
			PrimaryVerb:       "DROP",
			IsReadOnly:        false,
			IsDestructive:     true,
			DestructiveReason: "DROP statement",
		}

	case "TRUNCATE":
		return Classification{
			Kind:              KindDDL,
			PrimaryVerb:       "TRUNCATE",
			IsReadOnly:        false,
			IsDestructive:     true,
			DestructiveReason: "TRUNCATE statement",
		}

	case "ALTER":
		return Classification{
			Kind:              KindDDL,
			PrimaryVerb:       "ALTER",
			IsReadOnly:        false,
			IsDestructive:     true,
			DestructiveReason: "ALTER statement",
		}

	case "CREATE", "COMMENT", "RENAME", "VACUUM", "REINDEX", "ANALYZE", "REFRESH":
		return Classification{
			Kind:        KindDDL,
			PrimaryVerb: verb,
			IsReadOnly:  false,
		}

	case "BEGIN", "START", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE":
		return Classification{
			Kind:        KindTransaction,
			PrimaryVerb: verb,
			IsReadOnly:  false,
		}

	case "SET", "USE", "GRANT", "REVOKE", "CALL", "DO", "EXEC", "EXECUTE", "ATTACH", "DETACH", "LOCK", "UNLOCK", "KILL":
		return Classification{
			Kind:        KindAdmin,
			PrimaryVerb: verb,
			IsReadOnly:  false,
		}

	default:
		return Classification{
			Kind:        KindUnknown,
			PrimaryVerb: verb,
			IsReadOnly:  false,
		}
	}
}

func findMainVerbAfterCTE(tokens []sqlToken) int {
	depth := 0
	for i := 1; i < len(tokens); i++ {
		t := tokens[i]
		if t.kind == tokSymbol {
			if t.text == "(" {
				depth++
			} else if t.text == ")" && depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || t.kind != tokWord {
			continue
		}
		switch t.upper {
		case "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE", "VALUES":
			return i
		}
	}
	return -1
}

func hasTopLevelKeyword(tokens []sqlToken, keyword string) bool {
	depth := 0
	for _, t := range tokens {
		if t.kind == tokSymbol {
			if t.text == "(" {
				depth++
			} else if t.text == ")" && depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && t.kind == tokWord && t.upper == keyword {
			return true
		}
	}
	return false
}

func findExplainInnerStart(tokens []sqlToken) int {
	depth := 0
	for i, t := range tokens {
		if t.kind == tokSymbol {
			if t.text == "(" {
				depth++
			} else if t.text == ")" && depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || t.kind != tokWord {
			continue
		}
		switch t.upper {
		case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE", "VALUES", "CREATE", "DROP", "ALTER", "TRUNCATE":
			return i
		}
	}
	return len(tokens)
}

func tokenizeSQL(sql string, engine model.Engine) []sqlToken {
	var tokens []sqlToken
	n := len(sql)
	i := 0
	for i < n {
		ch := sql[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}

		// Line comment --
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			isComment := true
			if engine == model.EngineMySQL {
				isComment = i+2 == n || sql[i+2] == ' ' || sql[i+2] == '\t' || sql[i+2] == '\r' || sql[i+2] == '\n'
			}
			if isComment {
				start := i
				i += 2
				for i < n && sql[i] != '\n' {
					i++
				}
				tokens = append(tokens, sqlToken{kind: tokComment, text: sql[start:i], start: start, end: i})
				continue
			}
		}

		// MySQL # comment
		if engine == model.EngineMySQL && ch == '#' {
			start := i
			i++
			for i < n && sql[i] != '\n' {
				i++
			}
			tokens = append(tokens, sqlToken{kind: tokComment, text: sql[start:i], start: start, end: i})
			continue
		}

		// Block comment /* ... */ (nested in PG)
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			start := i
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
			tokens = append(tokens, sqlToken{kind: tokComment, text: sql[start:i], start: start, end: i})
			continue
		}

		// Postgres E'...' string
		if engine == model.EnginePostgres && (ch == 'E' || ch == 'e') && i+1 < n && sql[i+1] == '\'' {
			start := i
			i = scanSingleQuoted(sql, i+1, true)
			tokens = append(tokens, sqlToken{kind: tokString, text: sql[start:i], start: start, end: i})
			continue
		}

		// Single-quoted string
		if ch == '\'' {
			start := i
			i = scanSingleQuoted(sql, i, engine == model.EngineMySQL)
			tokens = append(tokens, sqlToken{kind: tokString, text: sql[start:i], start: start, end: i})
			continue
		}

		// Double-quoted identifier
		if ch == '"' {
			start := i
			i = scanQuoted(sql, i, '"', engine == model.EngineMySQL)
			tokens = append(tokens, sqlToken{kind: tokIdent, text: sql[start:i], start: start, end: i})
			continue
		}

		// Backtick-quoted identifier
		if ch == '`' {
			start := i
			i = scanQuoted(sql, i, '`', false)
			tokens = append(tokens, sqlToken{kind: tokIdent, text: sql[start:i], start: start, end: i})
			continue
		}

		// PostgreSQL dollar-quoted string or positional param $1
		if ch == '$' {
			if engine == model.EnginePostgres {
				if tag, endTag, ok := matchDollarTag(sql, i); ok {
					start := i
					if closeIdx := strings.Index(sql[endTag:], tag); closeIdx >= 0 {
						i = endTag + closeIdx + len(tag)
					} else {
						i = n
					}
					tokens = append(tokens, sqlToken{kind: tokString, text: sql[start:i], start: start, end: i})
					continue
				}
			}
			if i+1 < n && sql[i+1] >= '0' && sql[i+1] <= '9' {
				start := i
				i += 2
				for i < n && sql[i] >= '0' && sql[i] <= '9' {
					i++
				}
				tokens = append(tokens, sqlToken{kind: tokParam, text: sql[start:i], start: start, end: i})
				continue
			}
		}

		// MyBatis-style placeholders #{...} / ${...}
		if (ch == '#' || ch == '$') && i+1 < n && sql[i+1] == '{' {
			start := i
			i += 2
			for i < n && sql[i] != '}' {
				i++
			}
			if i < n {
				i++
			}
			tokens = append(tokens, sqlToken{kind: tokParam, text: sql[start:i], start: start, end: i})
			continue
		}

		// Bind parameters: ?, :name (not :: cast), @name
		if ch == '?' {
			tokens = append(tokens, sqlToken{kind: tokParam, text: "?", start: i, end: i + 1})
			i++
			continue
		}
		if ch == ':' && i+1 < n && sql[i+1] == ':' {
			tokens = append(tokens, sqlToken{kind: tokSymbol, text: "::", start: i, end: i + 2})
			i += 2
			continue
		}
		if (ch == ':' || ch == '@') && i+1 < n && (isAlpha(sql[i+1]) || sql[i+1] == '_') {
			start := i
			i += 2
			for i < n && isSQLIdentByte(sql[i]) {
				i++
			}
			tokens = append(tokens, sqlToken{kind: tokParam, text: sql[start:i], start: start, end: i})
			continue
		}

		// Numbers
		if ch >= '0' && ch <= '9' {
			start := i
			i++
			for i < n && ((sql[i] >= '0' && sql[i] <= '9') || sql[i] == '.') {
				i++
			}
			tokens = append(tokens, sqlToken{kind: tokNumber, text: sql[start:i], start: start, end: i})
			continue
		}

		// Words / unquoted identifiers
		if isAlpha(ch) || ch == '_' {
			start := i
			i++
			for i < n && isSQLIdentByte(sql[i]) {
				i++
			}
			txt := sql[start:i]
			tokens = append(tokens, sqlToken{
				kind:  tokWord,
				text:  txt,
				upper: strings.ToUpper(txt),
				start: start,
				end:   i,
			})
			continue
		}

		// Multi-character operators
		if i+1 < n {
			two := sql[i : i+2]
			switch two {
			case "<=", ">=", "<>", "!=", "||", "->", "->>", "::":
				tokens = append(tokens, sqlToken{kind: tokSymbol, text: two, start: i, end: i + 2})
				i += 2
				continue
			}
		}

		tokens = append(tokens, sqlToken{kind: tokSymbol, text: sql[i : i+1], start: i, end: i + 1})
		i++
	}
	return tokens
}

func isAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b >= 0x80
}
