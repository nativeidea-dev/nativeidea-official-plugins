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

// Classification summarizes read-only and destructive-operation analysis for a SQL statement or batch.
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

// sqliteReadOnlyNoArgPragmas lists SQLite PRAGMAs that are strictly read-only ONLY when called without arguments.
var sqliteReadOnlyNoArgPragmas = map[string]bool{
	"DATABASE_LIST":     true,
	"COMPILE_OPTIONS":   true,
	"COLLATION_LIST":    true,
	"FUNCTION_LIST":     true,
	"MODULE_LIST":       true,
	"PRAGMA_LIST":       true,
	"TABLE_LIST":        true,
	"QUERY_ONLY":        true,
	"FOREIGN_KEYS":      true,
	"JOURNAL_MODE":      true,
	"SYNCHRONOUS":       true,
	"BUSY_TIMEOUT":      true,
	"CACHE_SIZE":        true,
	"PAGE_SIZE":         true,
	"PAGE_COUNT":        true,
	"FREELIST_COUNT":    true,
	"ENCODING":          true,
	"USER_VERSION":      true,
	"APPLICATION_ID":    true,
	"SCHEMA_VERSION":    true,
	"DATA_VERSION":      true,
	"INTEGRITY_CHECK":   true,
	"QUICK_CHECK":       true,
	"FOREIGN_KEY_CHECK": true,
}

// sqliteReadOnlyOneArgPragmas lists SQLite metadata PRAGMAs that are read-only with a single object-name argument.
var sqliteReadOnlyOneArgPragmas = map[string]bool{
	"TABLE_INFO":       true,
	"TABLE_XINFO":      true,
	"INDEX_LIST":       true,
	"INDEX_INFO":       true,
	"INDEX_XINFO":      true,
	"FOREIGN_KEY_LIST": true,
}

// pgSideEffectFunctions lists PostgreSQL built-in functions that mutate session/server state when called inside SELECT.
var pgSideEffectFunctions = map[string]bool{
	"SET_CONFIG":           true,
	"PG_TERMINATE_BACKEND": true,
	"PG_CANCEL_BACKEND":    true,
	"PG_RELOAD_CONF":       true,
	"PG_ROTATE_LOGFILE":    true,
	"LO_IMPORT":            true,
	"LO_EXPORT":            true,
	"LO_UNLINK":            true,
	"LO_CREAT":             true,
	"LO_CREATE":            true,
	"LO_PUT":               true,
	"LO_TRUNCATE":          true,
	"PG_FILE_WRITE":        true,
	"PG_FILE_RENAME":       true,
	"PG_FILE_UNLINK":       true,
	"PG_ADVISORY_LOCK":     true,
	"SETVAL":               true,
	"NEXTVAL":              true,
}

// Classify analyzes a SQL statement (or multi-statement script) for read-only safety and destructive operations.
// Multi-statement batches are split via SplitStatements and aggregated conservatively:
// if any statement is non-read-only, IsReadOnly is false; if any statement is destructive, IsDestructive is true.
func Classify(sql string, engine model.Engine) Classification {
	spans := SplitStatements(sql, engine)
	if len(spans) == 0 {
		return Classification{Kind: KindUnknown, IsReadOnly: true}
	}
	if len(spans) == 1 {
		return classifySingle(spans[0].SQL, engine)
	}

	agg := classifySingle(spans[0].SQL, engine)
	for _, sp := range spans[1:] {
		c := classifySingle(sp.SQL, engine)
		if !c.IsReadOnly {
			agg.IsReadOnly = false
			if agg.Kind == KindRead || agg.Kind == KindUnknown {
				agg.Kind = c.Kind
				agg.PrimaryVerb = c.PrimaryVerb
			}
		}
		if c.IsDestructive {
			if !agg.IsDestructive {
				agg.IsDestructive = true
				agg.DestructiveReason = c.DestructiveReason
			} else if c.DestructiveReason != "" && !strings.Contains(agg.DestructiveReason, c.DestructiveReason) {
				agg.DestructiveReason += "; " + c.DestructiveReason
			}
			if agg.Kind == KindRead || agg.Kind == KindUnknown {
				agg.Kind = c.Kind
				agg.PrimaryVerb = c.PrimaryVerb
			}
		}
	}
	return agg
}

func classifySingle(sql string, engine model.Engine) Classification {
	rawTokens := tokenizeSQL(sql, engine)
	tokens := make([]sqlToken, 0, len(rawTokens))
	for _, t := range rawTokens {
		if t.kind != tokComment {
			tokens = append(tokens, t)
		}
	}
	if len(tokens) == 0 {
		return Classification{Kind: KindUnknown, IsReadOnly: true}
	}

	// Handle leading WITH [RECURSIVE] CTEs: inspect both ALL CTE bodies AND the main top-level statement.
	if tokens[0].kind == tokWord && tokens[0].upper == "WITH" {
		return classifyWithCTE(tokens, engine)
	}

	return classifyTokensFromVerb(tokens, 0, sql, engine)
}

func classifyWithCTE(tokens []sqlToken, engine model.Engine) Classification {
	mainIdx := findMainVerbAfterCTE(tokens)
	cteLimit := len(tokens)
	if mainIdx >= 0 {
		cteLimit = mainIdx
	}

	// Scan all parenthesized CTE body subqueries for data-modifying CTEs (e.g. WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d).
	cteWriteFound := false
	cteWriteKind := KindRead
	cteWriteVerb := ""
	cteDestructive := false
	cteDestructiveReason := ""

	depth := 0
	for i := 1; i < cteLimit; i++ {
		t := tokens[i]
		if t.kind == tokSymbol && t.text == "(" {
			depth++
			if depth == 1 {
				bodyEnd := findMatchingRParen(tokens, i)
				// Only inspect CTE query bodies introduced by AS [NOT] [MATERIALIZED] (...);
				// skip CTE column lists such as WITH a(id, name) AS (SELECT 1, 'x').
				if isCTEBodyOpen(tokens, i) {
					bodyTokens := tokens[i+1 : bodyEnd]
					bodyCls := classifyCTEBody(bodyTokens, engine)
					if !bodyCls.IsReadOnly {
						cteWriteFound = true
						if cteWriteKind == KindRead {
							cteWriteKind = bodyCls.Kind
							cteWriteVerb = bodyCls.PrimaryVerb
						}
					}
					if bodyCls.IsDestructive {
						cteDestructive = true
						if cteDestructiveReason == "" {
							cteDestructiveReason = bodyCls.DestructiveReason
						} else if bodyCls.DestructiveReason != "" && !strings.Contains(cteDestructiveReason, bodyCls.DestructiveReason) {
							cteDestructiveReason += "; " + bodyCls.DestructiveReason
						}
					}
				}
				i = bodyEnd
				depth = 0
			}
			continue
		}
		if t.kind == tokSymbol && t.text == ")" && depth > 0 {
			depth--
		}
	}

	var mainCls Classification
	if mainIdx >= 0 {
		mainCls = classifyTokensFromVerb(tokens, mainIdx, "", engine)
	} else {
		// Malformed or incomplete WITH statement: fail closed for read-only safety.
		mainCls = Classification{Kind: KindUnknown, PrimaryVerb: "WITH", IsReadOnly: false}
	}

	if cteWriteFound {
		mainCls.IsReadOnly = false
		if mainCls.Kind == KindRead || mainCls.Kind == KindUnknown {
			mainCls.Kind = cteWriteKind
			if cteWriteVerb != "" {
				mainCls.PrimaryVerb = cteWriteVerb
			}
		}
	}
	if cteDestructive {
		mainCls.IsDestructive = true
		if mainCls.DestructiveReason == "" {
			mainCls.DestructiveReason = cteDestructiveReason
		} else if cteDestructiveReason != "" && !strings.Contains(mainCls.DestructiveReason, cteDestructiveReason) {
			mainCls.DestructiveReason += "; " + cteDestructiveReason
		}
	}
	return mainCls
}

// classifyCTEBody inspects a CTE body (including nested sub-CTEs or subqueries inside it).
func classifyCTEBody(bodyTokens []sqlToken, engine model.Engine) Classification {
	if len(bodyTokens) == 0 {
		return Classification{Kind: KindRead, IsReadOnly: true}
	}
	if bodyTokens[0].kind == tokWord && bodyTokens[0].upper == "WITH" {
		return classifyWithCTE(bodyTokens, engine)
	}
	cls := classifyTokensFromVerb(bodyTokens, 0, "", engine)

	// Also recursively scan any nested parenthesized subqueries for hidden writes.
	for i := 0; i < len(bodyTokens); i++ {
		if bodyTokens[i].kind == tokSymbol && bodyTokens[i].text == "(" {
			end := findMatchingRParen(bodyTokens, i)
			inner := bodyTokens[i+1 : end]
			if len(inner) > 0 && inner[0].kind == tokWord {
				switch inner[0].upper {
				case "WITH", "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE", "DROP", "TRUNCATE", "ALTER", "CREATE", "SELECT":
					sub := classifyCTEBody(inner, engine)
					if !sub.IsReadOnly {
						cls.IsReadOnly = false
						if cls.Kind == KindRead {
							cls.Kind = sub.Kind
							cls.PrimaryVerb = sub.PrimaryVerb
						}
					}
					if sub.IsDestructive {
						cls.IsDestructive = true
						if cls.DestructiveReason == "" {
							cls.DestructiveReason = sub.DestructiveReason
						}
					}
				}
			}
			i = end
		}
	}
	return cls
}

func isCTEBodyOpen(tokens []sqlToken, openIdx int) bool {
	if openIdx <= 0 {
		return false
	}
	prev := tokens[openIdx-1]
	if prev.kind == tokWord && prev.upper == "AS" {
		return true
	}
	// PostgreSQL / SQLite: AS [NOT] MATERIALIZED (...)
	if prev.kind == tokWord && prev.upper == "MATERIALIZED" {
		if openIdx >= 2 && tokens[openIdx-2].kind == tokWord && tokens[openIdx-2].upper == "AS" {
			return true
		}
		if openIdx >= 3 && tokens[openIdx-2].kind == tokWord && tokens[openIdx-2].upper == "NOT" &&
			tokens[openIdx-3].kind == tokWord && tokens[openIdx-3].upper == "AS" {
			return true
		}
	}
	return false
}

func findMatchingRParen(tokens []sqlToken, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(tokens); i++ {
		if tokens[i].kind == tokSymbol {
			if tokens[i].text == "(" {
				depth++
			} else if tokens[i].text == ")" {
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return len(tokens)
}

func classifyTokensFromVerb(tokens []sqlToken, verbIdx int, rawSQL string, engine model.Engine) Classification {
	if verbIdx < 0 || verbIdx >= len(tokens) {
		return Classification{Kind: KindUnknown, IsReadOnly: false}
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
		// Detect PostgreSQL side-effect function calls such as set_config(...).
		if engine == model.EnginePostgres && hasPGSideEffectCall(tokens[verbIdx+1:]) {
			return Classification{
				Kind:        KindAdmin,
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
		return classifyExplain(tokens[verbIdx+1:], rawSQL, engine)

	case "PRAGMA":
		return classifySQLitePragma(tokens[verbIdx+1:])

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

	case "SET", "RESET", "DISCARD", "USE", "GRANT", "REVOKE", "CALL", "DO", "EXEC", "EXECUTE",
		"ATTACH", "DETACH", "LOCK", "UNLOCK", "KILL", "LISTEN", "NOTIFY", "PREPARE", "DEALLOCATE", "LOAD":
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

func classifyExplain(rest []sqlToken, rawSQL string, engine model.Engine) Classification {
	innerIdx := findExplainInnerStart(rest)
	optTokens := rest[:innerIdx]

	executesInner := explainOptionsEnableAnalyze(optTokens)
	if !executesInner {
		return Classification{
			Kind:        KindRead,
			PrimaryVerb: "EXPLAIN",
			IsReadOnly:  true,
		}
	}

	// EXPLAIN ANALYZE / EXPLAIN (ANALYZE ...) actually executes the inner statement.
	if innerIdx >= len(rest) {
		// Fail closed if inner statement cannot be located.
		return Classification{
			Kind:        KindUnknown,
			PrimaryVerb: "EXPLAIN",
			IsReadOnly:  false,
		}
	}

	var innerCls Classification
	if rawSQL != "" && rest[innerIdx].start < len(rawSQL) {
		innerCls = classifySingle(rawSQL[rest[innerIdx].start:], engine)
	} else if rest[innerIdx].upper == "WITH" {
		innerCls = classifyWithCTE(rest[innerIdx:], engine)
	} else {
		innerCls = classifyTokensFromVerb(rest, innerIdx, "", engine)
	}

	if !innerCls.IsReadOnly {
		return Classification{
			Kind:              innerCls.Kind,
			PrimaryVerb:       "EXPLAIN",
			IsReadOnly:        false,
			IsDestructive:     innerCls.IsDestructive,
			DestructiveReason: innerCls.DestructiveReason,
		}
	}
	return Classification{
		Kind:        KindRead,
		PrimaryVerb: "EXPLAIN",
		IsReadOnly:  true,
	}
}

// explainOptionsEnableAnalyze checks both bare EXPLAIN ANALYZE and PostgreSQL EXPLAIN (ANALYZE [TRUE|ON|1], ...).
func explainOptionsEnableAnalyze(optTokens []sqlToken) bool {
	for i := 0; i < len(optTokens); i++ {
		t := optTokens[i]
		if t.kind != tokWord {
			continue
		}
		if t.upper != "ANALYZE" && t.upper != "ANALYSE" {
			continue
		}
		// Check if explicitly disabled: ANALYZE FALSE / ANALYZE OFF / ANALYZE 0.
		if i+1 < len(optTokens) {
			next := optTokens[i+1]
			if next.kind == tokWord && (next.upper == "FALSE" || next.upper == "OFF") {
				continue
			}
			if next.kind == tokNumber && next.text == "0" {
				continue
			}
		}
		return true
	}
	return false
}

// classifySQLitePragma enforces a strict read-only allowlist for SQLite PRAGMA statements (fail-closed).
func classifySQLitePragma(rest []sqlToken) Classification {
	if len(rest) == 0 {
		return Classification{Kind: KindAdmin, PrimaryVerb: "PRAGMA", IsReadOnly: false}
	}
	// Reject any assignment form: PRAGMA name = value.
	for _, t := range rest {
		if t.kind == tokSymbol && t.text == "=" {
			return Classification{Kind: KindAdmin, PrimaryVerb: "PRAGMA", IsReadOnly: false}
		}
	}

	// Parse optional [schema.]name.
	idx := 0
	if rest[idx].kind != tokWord && rest[idx].kind != tokIdent {
		return Classification{Kind: KindAdmin, PrimaryVerb: "PRAGMA", IsReadOnly: false}
	}
	name := strings.ToUpper(unquoteIdent(rest[idx].text))
	idx++
	if idx+1 < len(rest) && rest[idx].kind == tokSymbol && rest[idx].text == "." &&
		(rest[idx+1].kind == tokWord || rest[idx+1].kind == tokIdent) {
		name = strings.ToUpper(unquoteIdent(rest[idx+1].text))
		idx += 2
	}

	// No arguments: only allowed if in either read-only allowlist.
	if idx == len(rest) {
		if sqliteReadOnlyNoArgPragmas[name] || sqliteReadOnlyOneArgPragmas[name] {
			return Classification{Kind: KindRead, PrimaryVerb: "PRAGMA", IsReadOnly: true}
		}
		return Classification{Kind: KindAdmin, PrimaryVerb: "PRAGMA", IsReadOnly: false}
	}

	// Function-call form: PRAGMA name(arg).
	// Only single-target metadata inspection PRAGMAs (table_info, index_list, etc.) are read-only with an argument.
	// PRAGMA query_only(0), writable_schema(1), wal_checkpoint(TRUNCATE), etc. are rejected as writes!
	if sqliteReadOnlyOneArgPragmas[name] &&
		idx+2 == len(rest)-1 &&
		rest[idx].kind == tokSymbol && rest[idx].text == "(" &&
		rest[idx+2].kind == tokSymbol && rest[idx+2].text == ")" &&
		(rest[idx+1].kind == tokWord || rest[idx+1].kind == tokIdent || rest[idx+1].kind == tokString) {
		return Classification{Kind: KindRead, PrimaryVerb: "PRAGMA", IsReadOnly: true}
	}

	return Classification{Kind: KindAdmin, PrimaryVerb: "PRAGMA", IsReadOnly: false}
}

func hasPGSideEffectCall(tokens []sqlToken) bool {
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.kind != tokWord && t.kind != tokIdent {
			continue
		}
		name := strings.ToUpper(unquoteIdent(t.text))
		if !pgSideEffectFunctions[name] {
			continue
		}
		// Must be invoked as a function call: name(...)
		if i+1 < len(tokens) && tokens[i+1].kind == tokSymbol && tokens[i+1].text == "(" {
			return true
		}
	}
	return false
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
		case "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE", "VALUES", "TABLE":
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
		case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE", "VALUES", "TABLE", "CREATE", "DROP", "ALTER", "TRUNCATE":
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
