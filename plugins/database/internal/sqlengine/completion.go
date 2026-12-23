package sqlengine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// CompletionKind classifies a SQL completion suggestion.
type CompletionKind string

const (
	CompletionSchema   CompletionKind = "schema"
	CompletionTable    CompletionKind = "table"
	CompletionColumn   CompletionKind = "column"
	CompletionKeyword  CompletionKind = "keyword"
	CompletionFunction CompletionKind = "function"
)

// CompletionItem represents one schema-aware SQL completion suggestion.
type CompletionItem struct {
	Label         string
	InsertText    string
	Detail        string
	Documentation string
	Kind          CompletionKind
	Score         int
}

// HoverInfo holds Markdown hover documentation for a SQL symbol under the cursor.
type HoverInfo struct {
	Title    string
	Markdown string
}

type tableRef struct {
	Schema string
	Table  string
	Alias  string
}

// Complete returns ranked schema-aware SQL completion items at byteOffset in sql.
func Complete(catalog *model.SchemaCatalog, engine model.Engine, sql string, byteOffset int) []CompletionItem {
	if byteOffset < 0 {
		byteOffset = 0
	}
	if byteOffset > len(sql) {
		byteOffset = len(sql)
	}

	// Scope alias resolution to the active statement containing byteOffset.
	activeSQL := sql
	relOffset := byteOffset
	if span, ok := StatementAtOffset(sql, engine, byteOffset); ok && byteOffset >= span.StartByte && byteOffset <= span.EndByte {
		activeSQL = span.SQL
		relOffset = byteOffset - span.StartByte
	}

	refs := extractTableRefs(activeSQL, engine)
	qualifier, prefix, prevKeyword := analyzeCursorContext(activeSQL, relOffset, engine)

	var items []CompletionItem
	seen := make(map[string]struct{})
	add := func(item CompletionItem) {
		key := string(item.Kind) + ":" + strings.ToLower(item.Label)
		if _, exists := seen[key]; exists {
			return
		}
		if prefix != "" && !strings.HasPrefix(strings.ToLower(item.Label), strings.ToLower(prefix)) {
			return
		}
		seen[key] = struct{}{}
		items = append(items, item)
	}

	// 1. Dot-qualified completion: "alias.", "table.", or "schema."
	if qualifier != "" {
		if catalog != nil {
			// Match table alias first.
			if tbl, schemaName := resolveAliasOrTable(catalog, refs, qualifier); tbl != nil {
				for _, col := range tbl.Columns {
					add(columnCompletionItem(col, schemaName, tbl.Name, 100))
				}
			}
			// Match schema name -> suggest tables/views in that schema.
			for i := range catalog.Schemas {
				sc := &catalog.Schemas[i]
				if strings.EqualFold(sc.Name, qualifier) {
					for _, tbl := range sc.Tables {
						add(tableCompletionItem(tbl, sc.Name, 95))
					}
				}
			}
		}
		sortCompletionItems(items)
		return items
	}

	// 2. Context-aware unqualified completion.
	expectTable := prevKeyword == "FROM" || prevKeyword == "JOIN" || prevKeyword == "INTO" || prevKeyword == "UPDATE" || prevKeyword == "TABLE"
	expectExpr := prevKeyword == "SELECT" || prevKeyword == "WHERE" || prevKeyword == "ON" ||
		prevKeyword == "SET" || prevKeyword == "AND" || prevKeyword == "OR" ||
		prevKeyword == "BY" || prevKeyword == "HAVING" || prevKeyword == "," || prevKeyword == "="

	if catalog != nil {
		if expectTable {
			for i := range catalog.Schemas {
				sc := &catalog.Schemas[i]
				add(CompletionItem{
					Label:      sc.Name,
					InsertText: sc.Name,
					Detail:     "schema",
					Kind:       CompletionSchema,
					Score:      85,
				})
				for _, tbl := range sc.Tables {
					score := 95
					if sc.IsDefault {
						score = 100
					}
					add(tableCompletionItem(tbl, sc.Name, score))
				}
			}
		} else {
			// Prioritize columns from tables referenced in FROM / JOIN.
			if expectExpr || len(refs) > 0 {
				for _, ref := range refs {
					if tbl, schemaName := catalog.FindTable(ref.Schema, ref.Table); tbl != nil {
						for _, col := range tbl.Columns {
							add(columnCompletionItem(col, schemaName, tbl.Name, 100))
						}
					}
				}
			}
			// Also include schemas and tables at medium priority.
			for i := range catalog.Schemas {
				sc := &catalog.Schemas[i]
				add(CompletionItem{
					Label:      sc.Name,
					InsertText: sc.Name,
					Detail:     "schema",
					Kind:       CompletionSchema,
					Score:      50,
				})
				for _, tbl := range sc.Tables {
					add(tableCompletionItem(tbl, sc.Name, 60))
				}
			}
		}
	}

	// 3. Dialect functions & keywords.
	for _, fn := range dialectFunctions(engine) {
		score := 45
		if expectExpr {
			score = 70
		}
		add(CompletionItem{
			Label:      fn.name,
			InsertText: fn.name + "()",
			Detail:     fn.signature,
			Kind:       CompletionFunction,
			Score:      score,
		})
	}
	for _, kw := range dialectKeywords(engine) {
		add(CompletionItem{
			Label:      kw,
			InsertText: kw,
			Detail:     "keyword",
			Kind:       CompletionKeyword,
			Score:      30,
		})
	}

	sortCompletionItems(items)
	return items
}

// Hover returns Markdown documentation for the table, alias, or column at byteOffset.
func Hover(catalog *model.SchemaCatalog, engine model.Engine, sql string, byteOffset int) (*HoverInfo, bool) {
	if catalog == nil || len(sql) == 0 {
		return nil, false
	}
	if byteOffset < 0 {
		byteOffset = 0
	}
	if byteOffset > len(sql) {
		byteOffset = len(sql)
	}

	activeSQL := sql
	relOffset := byteOffset
	if span, ok := StatementAtOffset(sql, engine, byteOffset); ok && byteOffset >= span.StartByte && byteOffset <= span.EndByte {
		activeSQL = span.SQL
		relOffset = byteOffset - span.StartByte
	}

	qualifier, word := identAtOffset(activeSQL, relOffset)
	if word == "" {
		return nil, false
	}

	refs := extractTableRefs(activeSQL, engine)

	// 1. Qualified reference: alias.col, table.col, or schema.table.
	if qualifier != "" {
		if tbl, schemaName := resolveAliasOrTable(catalog, refs, qualifier); tbl != nil {
			if col := findColumn(tbl, word); col != nil {
				return formatColumnHover(schemaName, tbl, col), true
			}
		}
		if tbl, schemaName := catalog.FindTable(qualifier, word); tbl != nil {
			return formatTableHover(schemaName, tbl), true
		}
		return nil, false
	}

	// 2. Unqualified word: check alias -> referenced table columns -> catalog table.
	for _, ref := range refs {
		if ref.Alias != "" && strings.EqualFold(ref.Alias, word) {
			if tbl, schemaName := catalog.FindTable(ref.Schema, ref.Table); tbl != nil {
				return formatTableHover(schemaName, tbl), true
			}
		}
	}
	for _, ref := range refs {
		if tbl, schemaName := catalog.FindTable(ref.Schema, ref.Table); tbl != nil {
			if col := findColumn(tbl, word); col != nil {
				return formatColumnHover(schemaName, tbl, col), true
			}
		}
	}
	if tbl, schemaName := catalog.FindTable("", word); tbl != nil {
		return formatTableHover(schemaName, tbl), true
	}

	return nil, false
}

func extractTableRefs(sql string, engine model.Engine) []tableRef {
	raw := tokenizeSQL(sql, engine)
	tokens := make([]sqlToken, 0, len(raw))
	for _, t := range raw {
		if t.kind != tokComment {
			tokens = append(tokens, t)
		}
	}

	var refs []tableRef
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.kind != tokWord {
			continue
		}
		switch t.upper {
		case "FROM", "JOIN", "UPDATE", "INTO":
			j := i + 1
			for j < len(tokens) {
				if tokens[j].kind == tokSymbol && tokens[j].text == "(" {
					// Subquery; skip parsing as direct table ref.
					break
				}
				if tokens[j].kind != tokWord && tokens[j].kind != tokIdent {
					break
				}
				if tokens[j].kind == tokWord && isClauseBoundary(tokens[j].upper) {
					break
				}
				schema := ""
				table := unquoteIdent(tokens[j].text)
				j++
				if j+1 < len(tokens) && tokens[j].kind == tokSymbol && tokens[j].text == "." &&
					(tokens[j+1].kind == tokWord || tokens[j+1].kind == tokIdent) {
					schema = table
					table = unquoteIdent(tokens[j+1].text)
					j += 2
				}

				alias := ""
				if j < len(tokens) && tokens[j].kind == tokWord && tokens[j].upper == "AS" && j+1 < len(tokens) {
					alias = unquoteIdent(tokens[j+1].text)
					j += 2
				} else if j < len(tokens) && (tokens[j].kind == tokWord || tokens[j].kind == tokIdent) &&
					!(tokens[j].kind == tokWord && isClauseBoundary(tokens[j].upper)) {
					alias = unquoteIdent(tokens[j].text)
					j++
				}

				refs = append(refs, tableRef{Schema: schema, Table: table, Alias: alias})

				// Handle comma-separated tables in FROM a, b.
				if t.upper == "FROM" && j < len(tokens) && tokens[j].kind == tokSymbol && tokens[j].text == "," {
					j++
					continue
				}
				break
			}
		}
	}
	return refs
}

func isClauseBoundary(upper string) bool {
	switch upper {
	case "WHERE", "ON", "USING", "JOIN", "INNER", "LEFT", "RIGHT", "FULL", "CROSS", "OUTER", "NATURAL",
		"GROUP", "ORDER", "HAVING", "LIMIT", "OFFSET", "UNION", "INTERSECT", "EXCEPT",
		"SET", "VALUES", "SELECT", "RETURNING", "INTO", "FROM", "AND", "OR":
		return true
	default:
		return false
	}
}

func resolveAliasOrTable(catalog *model.SchemaCatalog, refs []tableRef, qualifier string) (*model.TableInfo, string) {
	for _, ref := range refs {
		if ref.Alias != "" && strings.EqualFold(ref.Alias, qualifier) {
			if tbl, sc := catalog.FindTable(ref.Schema, ref.Table); tbl != nil {
				return tbl, sc
			}
		}
		if strings.EqualFold(ref.Table, qualifier) {
			if tbl, sc := catalog.FindTable(ref.Schema, ref.Table); tbl != nil {
				return tbl, sc
			}
		}
	}
	return catalog.FindTable("", qualifier)
}

func analyzeCursorContext(sql string, offset int, engine model.Engine) (qualifier, prefix, prevKeyword string) {
	if offset > len(sql) {
		offset = len(sql)
	}
	before := sql[:offset]

	// Scan backwards over current identifier prefix.
	pStart := offset
	for pStart > 0 && isSQLIdentByte(before[pStart-1]) {
		pStart--
	}
	prefix = before[pStart:offset]

	// Check for dot qualifier right before prefix.
	qEnd := pStart
	if qEnd > 0 && before[qEnd-1] == '.' {
		qEnd--
		if ident, ok := scanBackwardQuotedIdent(before, qEnd); ok {
			qualifier = ident
		} else {
			qStart := qEnd
			for qStart > 0 && isSQLIdentByte(before[qStart-1]) {
				qStart--
			}
			qualifier = before[qStart:qEnd]
		}
	}

	// Find preceding SQL keyword/symbol before prefix.
	tokens := tokenizeSQL(before[:pStart], engine)
	for i := len(tokens) - 1; i >= 0; i-- {
		t := tokens[i]
		if t.kind == tokComment {
			continue
		}
		if t.kind == tokWord {
			prevKeyword = t.upper
			break
		}
		if t.kind == tokSymbol && (t.text == "," || t.text == "=") {
			prevKeyword = t.text
			break
		}
		break
	}
	return qualifier, prefix, prevKeyword
}

func identAtOffset(sql string, offset int) (qualifier, word string) {
	n := len(sql)
	if n == 0 {
		return "", ""
	}
	if offset >= n {
		offset = n - 1
	}
	if !isSQLIdentByte(sql[offset]) && offset > 0 && isSQLIdentByte(sql[offset-1]) {
		offset--
	}
	if !isSQLIdentByte(sql[offset]) {
		return "", ""
	}
	start := offset
	for start > 0 && isSQLIdentByte(sql[start-1]) {
		start--
	}
	end := offset + 1
	for end < n && isSQLIdentByte(sql[end]) {
		end++
	}
	word = sql[start:end]

	// Check for preceding qualifier before '.'.
	qPos := start
	if qPos > 0 && (sql[qPos-1] == '"' || sql[qPos-1] == '`') {
		qPos--
	}
	if qPos > 0 && sql[qPos-1] == '.' {
		qEnd := qPos - 1
		if ident, ok := scanBackwardQuotedIdent(sql, qEnd); ok {
			qualifier = ident
		} else {
			qStart := qEnd
			for qStart > 0 && isSQLIdentByte(sql[qStart-1]) {
				qStart--
			}
			qualifier = sql[qStart:qEnd]
		}
	}
	return qualifier, word
}

// scanBackwardQuotedIdent scans backward from end over a double-quoted or backtick-quoted
// identifier, properly handling doubled escape quotes such as `"a""b"` or “ `a“b` “.
func scanBackwardQuotedIdent(s string, end int) (string, bool) {
	if end < 2 {
		return "", false
	}
	quote := s[end-1]
	if quote != '"' && quote != '`' {
		return "", false
	}
	i := end - 2
	for i >= 0 {
		if s[i] == quote {
			if i > 0 && s[i-1] == quote {
				// Doubled escape quote inside identifier; skip both.
				i -= 2
				continue
			}
			return unquoteIdent(s[i:end]), true
		}
		i--
	}
	return "", false
}

func unquoteIdent(s string) string {
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
		}
		if s[0] == '`' && s[len(s)-1] == '`' {
			return strings.ReplaceAll(s[1:len(s)-1], "``", "`")
		}
	}
	return s
}

func findColumn(tbl *model.TableInfo, name string) *model.ColumnInfo {
	for i := range tbl.Columns {
		if tbl.Columns[i].Name == name || strings.EqualFold(tbl.Columns[i].Name, name) {
			return &tbl.Columns[i]
		}
	}
	return nil
}

func columnCompletionItem(col model.ColumnInfo, schema, table string, score int) CompletionItem {
	detail := col.DataType
	if col.PrimaryKey {
		detail += " PK"
	}
	if !col.Nullable {
		detail += " NOT NULL"
	}
	doc := fmt.Sprintf("Column `%s.%s.%s` (%s)", schema, table, col.Name, detail)
	if col.Comment != "" {
		doc += "\n\n" + col.Comment
	}
	return CompletionItem{
		Label:         col.Name,
		InsertText:    col.Name,
		Detail:        strings.TrimSpace(detail),
		Documentation: doc,
		Kind:          CompletionColumn,
		Score:         score,
	}
}

func tableCompletionItem(tbl model.TableInfo, schema string, score int) CompletionItem {
	detail := fmt.Sprintf("%s (%s)", tbl.Kind, schema)
	doc := fmt.Sprintf("%s `%s.%s`", tbl.Kind, schema, tbl.Name)
	if tbl.Comment != "" {
		doc += "\n\n" + tbl.Comment
	}
	return CompletionItem{
		Label:         tbl.Name,
		InsertText:    tbl.Name,
		Detail:        detail,
		Documentation: doc,
		Kind:          CompletionTable,
		Score:         score,
	}
}

func formatColumnHover(schema string, tbl *model.TableInfo, col *model.ColumnInfo) *HoverInfo {
	var b strings.Builder
	title := fmt.Sprintf("%s.%s", tbl.Name, col.Name)
	b.WriteString(fmt.Sprintf("**%s.%s.%s** `%s`\n", schema, tbl.Name, col.Name, col.DataType))

	var attrs []string
	if col.PrimaryKey {
		attrs = append(attrs, "PRIMARY KEY")
	}
	if col.AutoIncrement {
		attrs = append(attrs, "AUTO_INCREMENT")
	}
	if col.Nullable {
		attrs = append(attrs, "NULL")
	} else {
		attrs = append(attrs, "NOT NULL")
	}
	if col.HasDefault && col.DefaultExpr != "" {
		attrs = append(attrs, "DEFAULT "+col.DefaultExpr)
	}
	b.WriteString("\n- " + strings.Join(attrs, " · "))

	for _, fk := range tbl.ForeignKeys {
		for idx, c := range fk.Columns {
			if strings.EqualFold(c, col.Name) && idx < len(fk.RefColumns) {
				refTarget := fk.RefTable
				if fk.RefSchema != "" {
					refTarget = fk.RefSchema + "." + fk.RefTable
				}
				b.WriteString(fmt.Sprintf("\n- FOREIGN KEY → `%s(%s)`", refTarget, fk.RefColumns[idx]))
			}
		}
	}
	if col.Comment != "" {
		b.WriteString("\n\n" + col.Comment)
	}
	return &HoverInfo{Title: title, Markdown: b.String()}
}

func formatTableHover(schema string, tbl *model.TableInfo) *HoverInfo {
	var b strings.Builder
	title := tbl.Name
	if schema != "" {
		title = schema + "." + tbl.Name
	}
	b.WriteString(fmt.Sprintf("**%s** (`%s`)\n", title, tbl.Kind))
	if tbl.Comment != "" {
		b.WriteString("\n" + tbl.Comment + "\n")
	}
	if tbl.RowEstimate > 0 {
		b.WriteString(fmt.Sprintf("\nEstimated rows: ~%d\n", tbl.RowEstimate))
	}
	if len(tbl.Columns) > 0 {
		b.WriteString("\n| Column | Type | Key | Nullable |\n| --- | --- | --- | --- |\n")
		for _, c := range tbl.Columns {
			key := ""
			if c.PrimaryKey {
				key = "PK"
			}
			nullText := "YES"
			if !c.Nullable {
				nullText = "NO"
			}
			b.WriteString(fmt.Sprintf("| %s | %s | %s | %s |\n", c.Name, c.DataType, key, nullText))
		}
	}
	return &HoverInfo{Title: title, Markdown: strings.TrimSpace(b.String())}
}

func sortCompletionItems(items []CompletionItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return strings.ToLower(items[i].Label) < strings.ToLower(items[j].Label)
	})
}

type sqlFuncSpec struct {
	name      string
	signature string
}

func dialectFunctions(engine model.Engine) []sqlFuncSpec {
	common := []sqlFuncSpec{
		{"COUNT", "COUNT(expr)"},
		{"SUM", "SUM(expr)"},
		{"AVG", "AVG(expr)"},
		{"MIN", "MIN(expr)"},
		{"MAX", "MAX(expr)"},
		{"COALESCE", "COALESCE(a, b, ...)"},
		{"NULLIF", "NULLIF(a, b)"},
		{"LOWER", "LOWER(text)"},
		{"UPPER", "UPPER(text)"},
		{"LENGTH", "LENGTH(text)"},
		{"TRIM", "TRIM(text)"},
		{"SUBSTR", "SUBSTR(text, start, len)"},
		{"ABS", "ABS(num)"},
		{"ROUND", "ROUND(num, digits)"},
	}
	switch engine {
	case model.EnginePostgres:
		return append(common,
			sqlFuncSpec{"NOW", "NOW()"},
			sqlFuncSpec{"DATE_TRUNC", "DATE_TRUNC(field, source)"},
			sqlFuncSpec{"JSONB_EXTRACT_PATH_TEXT", "JSONB_EXTRACT_PATH_TEXT(from_json, path...)"},
			sqlFuncSpec{"STRING_AGG", "STRING_AGG(expr, delimiter)"},
			sqlFuncSpec{"ARRAY_AGG", "ARRAY_AGG(expr)"},
			sqlFuncSpec{"GEN_RANDOM_UUID", "GEN_RANDOM_UUID()"},
		)
	case model.EngineMySQL:
		return append(common,
			sqlFuncSpec{"NOW", "NOW()"},
			sqlFuncSpec{"IFNULL", "IFNULL(expr1, expr2)"},
			sqlFuncSpec{"GROUP_CONCAT", "GROUP_CONCAT(expr)"},
			sqlFuncSpec{"DATE_FORMAT", "DATE_FORMAT(date, format)"},
			sqlFuncSpec{"JSON_EXTRACT", "JSON_EXTRACT(json_doc, path)"},
		)
	case model.EngineSQLite:
		return append(common,
			sqlFuncSpec{"IFNULL", "IFNULL(x, y)"},
			sqlFuncSpec{"GROUP_CONCAT", "GROUP_CONCAT(x, sep)"},
			sqlFuncSpec{"STRFTIME", "STRFTIME(format, timestring)"},
			sqlFuncSpec{"JSON_EXTRACT", "JSON_EXTRACT(json, path)"},
			sqlFuncSpec{"TYPEOF", "TYPEOF(x)"},
		)
	default:
		return common
	}
}

func dialectKeywords(engine model.Engine) []string {
	base := []string{
		"SELECT", "DISTINCT", "FROM", "WHERE", "JOIN", "LEFT JOIN", "INNER JOIN", "RIGHT JOIN",
		"ON", "GROUP BY", "HAVING", "ORDER BY", "ASC", "DESC", "LIMIT", "OFFSET",
		"INSERT INTO", "VALUES", "UPDATE", "SET", "DELETE FROM", "WITH", "AS",
		"AND", "OR", "NOT", "IN", "IS NULL", "IS NOT NULL", "LIKE", "BETWEEN", "EXISTS",
		"CASE", "WHEN", "THEN", "ELSE", "END", "UNION", "UNION ALL",
		"CREATE TABLE", "ALTER TABLE", "DROP TABLE",
	}
	switch engine {
	case model.EnginePostgres:
		return append(base, "ILIKE", "RETURNING", "ON CONFLICT", "LATERAL", "MATERIALIZED VIEW")
	case model.EngineMySQL:
		return append(base, "SHOW TABLES", "SHOW CREATE TABLE", "ON DUPLICATE KEY UPDATE", "STRAIGHT_JOIN")
	case model.EngineSQLite:
		return append(base, "PRAGMA", "RETURNING", "ON CONFLICT", "WITHOUT ROWID")
	default:
		return base
	}
}
