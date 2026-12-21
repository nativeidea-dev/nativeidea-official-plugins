package generator

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

// TableMeta is the unified table schema model shared across DDL SQL parsing,
// Java/Kotlin Entity extraction, and future direct database introspection.
type TableMeta struct {
	Name          string
	Comment       string
	Dialect       string
	EntityName    string // optional explicit entity class name (preserved from Java/Kotlin Entity)
	EntityPackage string // optional explicit entity package (preserved from Java/Kotlin Entity)
	Columns       []ColumnMeta
	PrimaryKeys   []string
}

// ColumnMeta describes one database column and its mapped Java/Kotlin/JDBC types.
type ColumnMeta struct {
	Name          string
	PropertyName  string
	SQLType       string
	JavaType      string
	JavaImport    string
	KotlinType    string
	JdbcType      string
	Length        int
	Precision     int
	Scale         int
	Nullable      bool
	PrimaryKey    bool
	AutoIncrement bool
	DefaultValue  string
	Comment       string
}

var (
	reCreateTableHead = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:(?:GLOBAL\s+)?TEMPORARY\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([^\s(]+)`)
	reCommentOnTable  = regexp.MustCompile(`(?is)^\s*COMMENT\s+ON\s+TABLE\s+([^\s]+)\s+IS\s+'((?:''|\\'|[^'])*)'`)
	reCommentOnColumn = regexp.MustCompile(`(?is)^\s*COMMENT\s+ON\s+COLUMN\s+([^\s]+)\s+IS\s+'((?:''|\\'|[^'])*)'`)
	reTableCommentOpt = regexp.MustCompile(`(?is)\bCOMMENT\s*=?\s*'((?:''|\\'|[^'])*)'`)
	reColComment      = regexp.MustCompile(`(?is)\bCOMMENT\s+'((?:''|\\'|[^'])*)'`)
	reColDefault      = regexp.MustCompile(`(?is)\bDEFAULT\s+('(?:''|\\'|[^'])*'|[^\s,]+)`)
	reParenPK         = regexp.MustCompile(`(?is)\bPRIMARY\s+KEY\s+(?:USING\s+\w+\s*)?\(([^)]+)\)`)
)

// ParseDDL parses one or more CREATE TABLE DDL statements (MySQL, PostgreSQL, Oracle, H2)
// plus optional COMMENT ON TABLE / COMMENT ON COLUMN statements into unified TableMeta slices.
func ParseDDL(ddlSQL string) ([]TableMeta, error) {
	cleaned := stripSQLComments(ddlSQL)
	stmts := splitTopLevelStatements(cleaned)

	var tables []TableMeta
	byName := make(map[string]int) // lowercase table name -> index

	for _, raw := range stmts {
		stmt := strings.TrimSpace(raw)
		if stmt == "" {
			continue
		}

		if m := reCommentOnTable.FindStringSubmatch(stmt); m != nil {
			tName := normalizeTableIdent(m[1])
			if idx, ok := byName[strings.ToLower(tName)]; ok {
				tables[idx].Comment = unescapeSQLString(m[2])
			}
			continue
		}
		if m := reCommentOnColumn.FindStringSubmatch(stmt); m != nil {
			target := m[1]
			comment := unescapeSQLString(m[2])
			parts := splitQualifiedIdent(target)
			if len(parts) >= 2 {
				colName := unquoteIdent(parts[len(parts)-1])
				tblName := unquoteIdent(parts[len(parts)-2])
				if idx, ok := byName[strings.ToLower(tblName)]; ok {
					for ci := range tables[idx].Columns {
						if strings.EqualFold(tables[idx].Columns[ci].Name, colName) {
							tables[idx].Columns[ci].Comment = comment
							break
						}
					}
				}
			}
			continue
		}

		if tm, ok, err := parseCreateTable(stmt); err != nil {
			return nil, err
		} else if ok {
			byName[strings.ToLower(tm.Name)] = len(tables)
			tables = append(tables, tm)
		}
	}

	if len(tables) == 0 {
		return nil, fmt.Errorf("no valid CREATE TABLE statement found")
	}
	return tables, nil
}

func parseCreateTable(stmt string) (TableMeta, bool, error) {
	head := reCreateTableHead.FindStringSubmatchIndex(stmt)
	if head == nil {
		return TableMeta{}, false, nil
	}
	rawTable := stmt[head[2]:head[3]]
	tableName := normalizeTableIdent(rawTable)
	if tableName == "" {
		return TableMeta{}, false, fmt.Errorf("empty table name in CREATE TABLE")
	}

	openIdx := strings.IndexByte(stmt[head[1]:], '(')
	if openIdx < 0 {
		return TableMeta{}, false, fmt.Errorf("missing column list '(' in CREATE TABLE %s", tableName)
	}
	openAbs := head[1] + openIdx
	closeAbs := findMatchingParen(stmt, openAbs)
	if closeAbs < 0 {
		return TableMeta{}, false, fmt.Errorf("unclosed '(' in CREATE TABLE %s", tableName)
	}

	body := stmt[openAbs+1 : closeAbs]
	tail := stmt[closeAbs+1:]

	tm := TableMeta{
		Name:    tableName,
		Dialect: detectDDLDialect(stmt),
	}
	if cm := reTableCommentOpt.FindStringSubmatch(tail); cm != nil {
		tm.Comment = unescapeSQLString(cm[1])
	}

	items := splitTopLevelCSV(body)
	pkSet := make(map[string]bool)

	for _, rawItem := range items {
		item := strings.TrimSpace(rawItem)
		if item == "" {
			continue
		}
		upper := strings.ToUpper(item)

		// Table-level constraints & index definitions.
		if isTableConstraint(upper) {
			if pm := reParenPK.FindStringSubmatch(item); pm != nil {
				for _, pkCol := range strings.Split(pm[1], ",") {
					fields := strings.Fields(pkCol)
					if len(fields) == 0 {
						continue
					}
					col := unquoteIdent(strings.TrimSpace(fields[0]))
					if col != "" {
						pkSet[strings.ToLower(col)] = true
					}
				}
			}
			continue
		}

		col, ok := parseColumnDef(item)
		if !ok {
			continue
		}
		if col.PrimaryKey {
			pkSet[strings.ToLower(col.Name)] = true
		}
		tm.Columns = append(tm.Columns, col)
	}

	if len(tm.Columns) == 0 {
		return TableMeta{}, false, fmt.Errorf("no columns parsed in CREATE TABLE %s", tableName)
	}

	for i := range tm.Columns {
		if pkSet[strings.ToLower(tm.Columns[i].Name)] {
			tm.Columns[i].PrimaryKey = true
			tm.Columns[i].Nullable = false
			tm.PrimaryKeys = append(tm.PrimaryKeys, tm.Columns[i].Name)
		}
	}

	return tm, true, nil
}

func isTableConstraint(upper string) bool {
	prefixes := []string{
		"PRIMARY KEY",
		"CONSTRAINT ",
		"UNIQUE ",
		"UNIQUE(",
		"KEY ",
		"KEY(",
		"INDEX ",
		"INDEX(",
		"FULLTEXT ",
		"SPATIAL ",
		"FOREIGN KEY",
		"CHECK ",
		"CHECK(",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(upper, p) {
			return true
		}
	}
	return false
}

func parseColumnDef(def string) (ColumnMeta, bool) {
	colName, rest := readLeadingIdent(def)
	if colName == "" || strings.TrimSpace(rest) == "" {
		return ColumnMeta{}, false
	}

	sqlType, baseType, length, prec, scale, attrs := parseSQLColumnType(rest)
	if baseType == "" {
		return ColumnMeta{}, false
	}

	comment := ""
	if cm := reColComment.FindStringSubmatch(attrs); cm != nil {
		comment = unescapeSQLString(cm[1])
	}
	defVal := ""
	if dm := reColDefault.FindStringSubmatch(attrs); dm != nil {
		defVal = strings.TrimSpace(dm[1])
	}

	// Strip COMMENT and DEFAULT string literals before scanning constraint keywords so
	// text inside comments (e.g. COMMENT 'identity / primary key') never triggers false flags.
	cleanAttrs := reColComment.ReplaceAllString(attrs, " ")
	cleanAttrs = reColDefault.ReplaceAllString(cleanAttrs, " ")
	upperAttrs := strings.ToUpper(cleanAttrs)
	nullable := !strings.Contains(upperAttrs, "NOT NULL")
	isPK := strings.Contains(upperAttrs, "PRIMARY KEY")
	autoInc := strings.Contains(upperAttrs, "AUTO_INCREMENT") ||
		strings.Contains(upperAttrs, "AUTOINCREMENT") ||
		strings.Contains(upperAttrs, "AS IDENTITY") ||
		strings.Contains(upperAttrs, "IDENTITY") ||
		baseType == "SERIAL" || baseType == "BIGSERIAL" || baseType == "SMALLSERIAL"

	javaType, javaImport, kotlinType, jdbcType := mapSQLType(baseType, length, prec, scale)
	return ColumnMeta{
		Name:          colName,
		PropertyName:  safePropertyIdent(model.SnakeToCamel(colName, false)),
		SQLType:       sqlType,
		JavaType:      javaType,
		JavaImport:    javaImport,
		KotlinType:    kotlinType,
		JdbcType:      jdbcType,
		Length:        length,
		Precision:     prec,
		Scale:         scale,
		Nullable:      nullable && !isPK,
		PrimaryKey:    isPK,
		AutoIncrement: autoInc,
		DefaultValue:  defVal,
		Comment:       comment,
	}, true
}

func parseSQLColumnType(s string) (fullType, baseType string, length, prec, scale int, rest string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", 0, 0, 0, ""
	}
	// Read base type word.
	i := 0
	for i < len(s) && (unicode.IsLetter(rune(s[i])) || unicode.IsDigit(rune(s[i])) || s[i] == '_') {
		i++
	}
	word1 := strings.ToUpper(s[:i])
	pos := i
	// Handle multi-word SQL types like DOUBLE PRECISION, CHARACTER VARYING, NATIONAL VARCHAR.
	after1 := strings.TrimLeft(s[pos:], " \t")
	if word1 == "DOUBLE" && hasWordPrefixCI(after1, "PRECISION") {
		pos = len(s) - len(after1) + len("PRECISION")
		word1 = "DOUBLE PRECISION"
	} else if (word1 == "CHARACTER" || word1 == "CHAR") && hasWordPrefixCI(after1, "VARYING") {
		pos = len(s) - len(after1) + len("VARYING")
		word1 = "VARCHAR"
	} else if word1 == "LONG" && hasWordPrefixCI(after1, "RAW") {
		pos = len(s) - len(after1) + len("RAW")
		word1 = "BLOB"
	}

	// Optional (len) or (prec, scale).
	afterType := strings.TrimLeft(s[pos:], " \t")
	typeEnd := pos
	if strings.HasPrefix(afterType, "(") {
		openAbs := len(s) - len(afterType)
		closeAbs := findMatchingParen(s, openAbs)
		if closeAbs > openAbs {
			args := strings.Split(s[openAbs+1:closeAbs], ",")
			if len(args) == 1 {
				// Handle Oracle VARCHAR2(100 CHAR) or BIGINT(20)
				numFields := strings.Fields(strings.TrimSpace(args[0]))
				if len(numFields) > 0 {
					if v, err := strconv.Atoi(numFields[0]); err == nil {
						length = v
						prec = v
					}
				}
			} else if len(args) >= 2 {
				if v, err := strconv.Atoi(strings.TrimSpace(args[0])); err == nil {
					prec = v
				}
				if v, err := strconv.Atoi(strings.TrimSpace(args[1])); err == nil {
					scale = v
				}
			}
			typeEnd = closeAbs + 1
		}
	}

	// Optional trailing type modifiers: WITH/WITHOUT TIME ZONE, UNSIGNED, ZEROFILL, [] (PG array)
	tail := strings.TrimLeft(s[typeEnd:], " \t")
	for {
		if hasWordPrefixCI(tail, "UNSIGNED") {
			typeEnd = len(s) - len(tail) + len("UNSIGNED")
			tail = strings.TrimLeft(s[typeEnd:], " \t")
			continue
		}
		if hasWordPrefixCI(tail, "ZEROFILL") {
			typeEnd = len(s) - len(tail) + len("ZEROFILL")
			tail = strings.TrimLeft(s[typeEnd:], " \t")
			continue
		}
		if hasWordPrefixCI(tail, "WITH TIME ZONE") {
			typeEnd = len(s) - len(tail) + len("WITH TIME ZONE")
			tail = strings.TrimLeft(s[typeEnd:], " \t")
			continue
		}
		if hasWordPrefixCI(tail, "WITHOUT TIME ZONE") {
			typeEnd = len(s) - len(tail) + len("WITHOUT TIME ZONE")
			tail = strings.TrimLeft(s[typeEnd:], " \t")
			continue
		}
		break
	}

	return strings.TrimSpace(s[:typeEnd]), word1, length, prec, scale, strings.TrimSpace(s[typeEnd:])
}

func mapSQLType(base string, length, prec, scale int) (javaType, javaImport, kotlinType, jdbcType string) {
	switch base {
	case "BIGINT", "INT8", "BIGSERIAL":
		return "Long", "", "Long", "BIGINT"
	case "TINYINT":
		if length == 1 {
			return "Boolean", "", "Boolean", "TINYINT"
		}
		return "Integer", "", "Int", "TINYINT"
	case "BIT":
		if length <= 1 {
			return "Boolean", "", "Boolean", "BIT"
		}
		return "byte[]", "", "ByteArray", "BINARY"
	case "BOOL", "BOOLEAN":
		return "Boolean", "", "Boolean", "BOOLEAN"
	case "INT", "INTEGER", "INT4", "MEDIUMINT", "SMALLINT", "INT2", "SERIAL", "SMALLSERIAL", "PLS_INTEGER", "BINARY_INTEGER":
		return "Integer", "", "Int", "INTEGER"
	case "NUMBER":
		if scale > 0 {
			return "BigDecimal", "java.math.BigDecimal", "BigDecimal", "DECIMAL"
		}
		if prec == 1 {
			return "Boolean", "", "Boolean", "NUMERIC"
		}
		if prec >= 10 || prec == 0 {
			return "Long", "", "Long", "BIGINT"
		}
		return "Integer", "", "Int", "INTEGER"
	case "DECIMAL", "NUMERIC", "DEC", "MONEY":
		return "BigDecimal", "java.math.BigDecimal", "BigDecimal", "DECIMAL"
	case "FLOAT", "FLOAT4", "REAL", "BINARY_FLOAT":
		return "Float", "", "Float", "FLOAT"
	case "DOUBLE", "DOUBLE PRECISION", "FLOAT8", "BINARY_DOUBLE":
		return "Double", "", "Double", "DOUBLE"
	case "DATE":
		return "LocalDate", "java.time.LocalDate", "LocalDate", "DATE"
	case "TIME":
		return "LocalTime", "java.time.LocalTime", "LocalTime", "TIME"
	case "DATETIME", "TIMESTAMP", "TIMESTAMPTZ":
		return "LocalDateTime", "java.time.LocalDateTime", "LocalDateTime", "TIMESTAMP"
	case "BLOB", "LONGBLOB", "MEDIUMBLOB", "TINYBLOB", "BYTEA", "BINARY", "VARBINARY", "RAW":
		return "byte[]", "", "ByteArray", "BLOB"
	default:
		// VARCHAR, VARCHAR2, NVARCHAR, NVARCHAR2, CHAR, NCHAR, TEXT, MEDIUMTEXT, LONGTEXT, CLOB, JSON, JSONB, UUID, ENUM
		return "String", "", "String", "VARCHAR"
	}
}

func detectDDLDialect(stmt string) string {
	upper := strings.ToUpper(stmt)
	switch {
	case strings.Contains(stmt, "`") || strings.Contains(upper, "AUTO_INCREMENT") || strings.Contains(upper, "ENGINE="):
		return "mysql"
	case strings.Contains(upper, "VARCHAR2") || strings.Contains(upper, "NUMBER(") || strings.Contains(upper, "CLOB"):
		return "oracle"
	case strings.Contains(upper, "BIGSERIAL") || strings.Contains(upper, "SERIAL") || strings.Contains(upper, "JSONB") || strings.Contains(upper, "BYTEA"):
		return "postgresql"
	default:
		return "mysql"
	}
}

func stripSQLComments(sql string) string {
	var b strings.Builder
	b.Grow(len(sql))
	inSingle := false
	inDouble := false
	inBacktick := false
	n := len(sql)
	for i := 0; i < n; i++ {
		ch := sql[i]
		if inSingle {
			b.WriteByte(ch)
			if ch == '\\' && i+1 < n {
				i++
				b.WriteByte(sql[i])
				continue
			}
			if ch == '\'' {
				if i+1 < n && sql[i+1] == '\'' {
					i++
					b.WriteByte('\'')
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			b.WriteByte(ch)
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inBacktick {
			b.WriteByte(ch)
			if ch == '`' {
				inBacktick = false
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			b.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inDouble = true
			b.WriteByte(ch)
			continue
		}
		if ch == '`' {
			inBacktick = true
			b.WriteByte(ch)
			continue
		}
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			for i < n && sql[i] != '\n' {
				i++
			}
			if i < n {
				b.WriteByte('\n')
			}
			continue
		}
		if ch == '#' {
			for i < n && sql[i] != '\n' {
				i++
			}
			if i < n {
				b.WriteByte('\n')
			}
			continue
		}
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			i += 2
			for i+1 < n && !(sql[i] == '*' && sql[i+1] == '/') {
				i++
			}
			i++
			// Emit a space so tokens separated only by /* comment */ never glue together.
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func splitTopLevelStatements(sql string) []string {
	var out []string
	start := 0
	inSingle, inDouble, inBacktick := false, false, false
	for i := 0; i < len(sql); i++ {
		ch := sql[i]
		if inSingle {
			if ch == '\\' && i+1 < len(sql) {
				i++
				continue
			}
			if ch == '\'' {
				if i+1 < len(sql) && sql[i+1] == '\'' {
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inBacktick {
			if ch == '`' {
				inBacktick = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '`':
			inBacktick = true
		case ';':
			out = append(out, sql[start:i])
			start = i + 1
		}
	}
	if tail := strings.TrimSpace(sql[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}

func splitTopLevelCSV(body string) []string {
	var out []string
	start := 0
	depth := 0
	inSingle, inDouble, inBacktick := false, false, false
	for i := 0; i < len(body); i++ {
		ch := body[i]
		if inSingle {
			if ch == '\\' && i+1 < len(body) {
				i++
				continue
			}
			if ch == '\'' {
				if i+1 < len(body) && body[i+1] == '\'' {
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inBacktick {
			if ch == '`' {
				inBacktick = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '`':
			inBacktick = true
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, body[start:i])
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(body[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}

func findMatchingParen(s string, openIdx int) int {
	depth := 0
	inSingle, inDouble, inBacktick := false, false, false
	for i := openIdx; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inBacktick {
			if ch == '`' {
				inBacktick = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '`':
			inBacktick = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func readLeadingIdent(s string) (ident, rest string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	switch s[0] {
	case '`', '"':
		q := s[0]
		if end := strings.IndexByte(s[1:], q); end >= 0 {
			return s[1 : 1+end], s[2+end:]
		}
	case '[':
		if end := strings.IndexByte(s[1:], ']'); end >= 0 {
			return s[1 : 1+end], s[2+end:]
		}
	}
	i := 0
	for i < len(s) && !unicode.IsSpace(rune(s[i])) && s[i] != '(' && s[i] != ',' {
		i++
	}
	return unquoteIdent(s[:i]), s[i:]
}

func normalizeTableIdent(raw string) string {
	parts := splitQualifiedIdent(raw)
	if len(parts) == 0 {
		return ""
	}
	return unquoteIdent(parts[len(parts)-1])
}

func splitQualifiedIdent(raw string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inQuote != 0 {
			cur.WriteByte(ch)
			if (inQuote == '[' && ch == ']') || (inQuote != '[' && ch == inQuote) {
				inQuote = 0
			}
			continue
		}
		if ch == '`' || ch == '"' || ch == '[' {
			inQuote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == '.' {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func unquoteIdent(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '`' && s[len(s)-1] == '`') ||
			(s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '[' && s[len(s)-1] == ']') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func unescapeSQLString(s string) string {
	s = strings.ReplaceAll(s, "''", "'")
	s = strings.ReplaceAll(s, `\'`, "'")
	return s
}

func hasWordPrefixCI(s, phrase string) bool {
	if len(s) < len(phrase) {
		return false
	}
	if !strings.EqualFold(s[:len(phrase)], phrase) {
		return false
	}
	if len(s) == len(phrase) {
		return true
	}
	next := s[len(phrase)]
	return next == ' ' || next == '\t' || next == '\n' || next == '\r' || next == '(' || next == ','
}
