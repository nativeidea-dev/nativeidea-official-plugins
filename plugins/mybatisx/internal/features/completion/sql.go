package completion

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/sqlspan"
	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/schema"
)

type sqlTableSource struct {
	Schema  string
	Name    string
	Kind    string
	Comment string
	Columns []sqlColSource
	Live    bool
}

type sqlColSource struct {
	Name          string
	DataType      string
	Nullable      bool
	PrimaryKey    bool
	AutoIncrement bool
	Comment       string
	TableName     string
	Live          bool
}

// CompleteJavaAnnotationSQL offers SQL table and column completion when the cursor is inside a
// Java/Kotlin @Select/@Update/@Delete/@Insert SQL string. Returns handled=false when the cursor
// is outside annotation SQL so callers can fall back to SmartJPA completion.
func CompleteJavaAnnotationSQL(
	store *index.Store,
	cache *schema.Cache,
	req pluginapi.CompletionProviderRequest,
) (pluginapi.CompletionProviderResponse, bool) {
	norm := strings.ToLower(index.NormalizePath(req.Path))
	isKotlin := strings.HasSuffix(norm, ".kt") || req.LanguageID == "kotlin"
	if !isKotlin && !strings.HasSuffix(norm, ".java") && req.LanguageID != "java" {
		return pluginapi.CompletionProviderResponse{}, false
	}
	spans := sqlspan.ExtractAnnotationSpans(req.Text, isKotlin)
	if len(spans) == 0 {
		return pluginapi.CompletionProviderResponse{}, false
	}
	li := model.NewLineIndex(req.Text)
	docOff := li.PosToOffset(req.Line, req.Column)
	sp, cleanOff, ok := sqlspan.FindSpanAtOffset(spans, docOff)
	if !ok {
		return pluginapi.CompletionProviderResponse{}, false
	}
	items := completeSQLInSpan(store, cache, *sp, cleanOff, li)
	return pluginapi.CompletionProviderResponse{Items: items}, true
}

// completeXMLSQLBody offers SQL table and column completion inside <select|insert|update|delete|sql> bodies.
func completeXMLSQLBody(
	store *index.Store,
	cache *schema.Cache,
	xm *model.XMLMapper,
	text string,
	cursorOff int,
	li *model.LineIndex,
) []pluginapi.CompletionItem {
	spans := sqlspan.ExtractXMLSpans(xm, text)
	sp, cleanOff, ok := sqlspan.FindSpanAtOffset(spans, cursorOff)
	if !ok {
		return nil
	}
	return completeSQLInSpan(store, cache, *sp, cleanOff, li)
}

// completeResultMapColumn offers column completion inside <id column="..."/> and <result column="..."/>.
func completeResultMapColumn(
	store *index.Store,
	cache *schema.Cache,
	xm *model.XMLMapper,
	ctx xmlparser.CursorContext,
	rr pluginapi.EditorRange,
) []pluginapi.CompletionItem {
	var targetRM *model.XMLResultMap
	for _, rm := range xm.ResultMaps {
		if ctx.CursorOffset >= rm.StartOffset && ctx.CursorOffset <= rm.EndOffset {
			targetRM = rm
			break
		}
	}

	pl := strings.ToLower(ctx.Prefix)
	tables := collectSQLSources(store, cache)

	// Prefer the table matching targetRM's Java/Kotlin entity if resolvable.
	var preferredTable string
	if targetRM != nil && store != nil {
		if jt, _, ok := store.ResolveTypeOrAlias(targetRM.Type); ok && jt != nil {
			preferredTable = strings.TrimSpace(jt.TableName)
			if preferredTable == "" {
				preferredTable = store.ProjectConfig().TablePrefix + model.CamelToSnake(jt.Name)
			}
		}
	}

	if preferredTable != "" {
		for _, t := range tables {
			if strings.EqualFold(t.Name, preferredTable) && len(t.Columns) > 0 {
				return buildColumnItems(t.Columns, pl, rr, "0_")
			}
		}
	}

	// Fallback: all columns from live/entity sources.
	var allCols []sqlColSource
	for _, t := range tables {
		allCols = append(allCols, t.Columns...)
	}
	return buildColumnItems(allCols, pl, rr, "1_")
}

func completeSQLInSpan(
	store *index.Store,
	cache *schema.Cache,
	sp sqlspan.Span,
	cleanOff int,
	li *model.LineIndex,
) []pluginapi.CompletionItem {
	if cleanOff < 0 {
		cleanOff = 0
	}
	if cleanOff > len(sp.Cleaned) {
		cleanOff = len(sp.Cleaned)
	}

	// Extract current identifier prefix and optional "qualifier." before cursor.
	tokStart := cleanOff
	for tokStart > 0 && isIdentByte(sp.Cleaned[tokStart-1]) {
		tokStart--
	}
	prefix := sp.Cleaned[tokStart:cleanOff]
	pl := strings.ToLower(prefix)

	qualifier := ""
	beforeExpr := tokStart
	if tokStart > 0 && sp.Cleaned[tokStart-1] == '.' {
		qEnd := tokStart - 1
		qStart := qEnd
		for qStart > 0 && isIdentByte(sp.Cleaned[qStart-1]) {
			qStart--
		}
		qualifier = sp.Cleaned[qStart:qEnd]
		beforeExpr = qStart
	}

	rr := li.RangeFromOffsets(sp.OrigOffset(tokStart), sp.OrigOffset(cleanOff)).ToEditorRange()
	analysis := sqlspan.AnalyzeSQL(sp)
	sources := collectSQLSources(store, cache)
	if len(sources) == 0 {
		return nil
	}

	byLowerName := make(map[string]*sqlTableSource, len(sources))
	byQualified := make(map[string]*sqlTableSource, len(sources))
	for i := range sources {
		s := &sources[i]
		ln := strings.ToLower(s.Name)
		if _, exists := byLowerName[ln]; !exists {
			byLowerName[ln] = s
		}
		if s.Schema != "" {
			byQualified[strings.ToLower(s.Schema)+"."+ln] = s
		}
	}

	lookupTable := func(schemaName, tableName string) *sqlTableSource {
		tn := strings.ToLower(strings.TrimSpace(tableName))
		sn := strings.ToLower(strings.TrimSpace(schemaName))
		if sn != "" {
			if t, ok := byQualified[sn+"."+tn]; ok {
				return t
			}
		}
		return byLowerName[tn]
	}

	// Case 1: Qualified completion (alias.col | table.col | schema.table)
	curScope := analysis.ScopeAtOffset(cleanOff)
	if qualifier != "" {
		lq := strings.ToLower(qualifier)
		if curScope != nil {
			if ref, ok := analysis.ResolveAliasInScope(curScope.ID, lq); ok {
				if tbl := lookupTable(ref.Schema, ref.Table); tbl != nil {
					return buildColumnItems(tbl.Columns, pl, rr, "0_")
				}
			}
		} else if ref, ok := analysis.AliasToTable[lq]; ok {
			if tbl := lookupTable(ref.Schema, ref.Table); tbl != nil {
				return buildColumnItems(tbl.Columns, pl, rr, "0_")
			}
		}
		if tbl := lookupTable("", qualifier); tbl != nil {
			return buildColumnItems(tbl.Columns, pl, rr, "0_")
		}
		if cache != nil && cache.HasSchema(qualifier) {
			var schemaTables []sqlTableSource
			for _, s := range sources {
				if strings.EqualFold(s.Schema, qualifier) {
					schemaTables = append(schemaTables, s)
				}
			}
			return buildTableItems(schemaTables, "", pl, rr, false)
		}
		return nil
	}

	// Determine SQL context by inspecting tokens strictly before beforeExpr.
	prevTok, activeClause := sqlContextBefore(sp.Cleaned[:beforeExpr])

	// Case 2: Table name position
	if isTableCompletionPosition(prevTok, activeClause) {
		defaultSchema := ""
		if cache != nil {
			_, _, _, defaultSchema, _ = cache.ActiveDataSource()
		}
		return buildTableItems(sources, defaultSchema, pl, rr, true)
	}

	// Case 3: Column name position
	if isColumnCompletionPosition(prevTok, activeClause) {
		var scoped []sqlColSource
		seenTable := make(map[string]bool)
		scopeTables := analysis.Tables
		if curScope != nil && len(curScope.Tables) > 0 {
			scopeTables = curScope.Tables
		}
		for _, ref := range scopeTables {
			if tbl := lookupTable(ref.Schema, ref.Table); tbl != nil {
				key := strings.ToLower(tbl.Schema + "." + tbl.Name)
				if seenTable[key] {
					continue
				}
				seenTable[key] = true
				scoped = append(scoped, tbl.Columns...)
			}
		}
		if len(scoped) > 0 {
			return buildColumnItems(scoped, pl, rr, "0_")
		}
		// If no FROM table has been written yet (e.g., typing "SELECT us|"), offer columns from all known tables.
		var allCols []sqlColSource
		for _, s := range sources {
			allCols = append(allCols, s.Columns...)
		}
		return buildColumnItems(allCols, pl, rr, "1_")
	}

	return nil
}

func sqlContextBefore(before string) (prevTok string, activeClause string) {
	toks := sqlspan.TokenizeSQL(before)
	if len(toks) == 0 {
		return "", ""
	}
	prev := toks[len(toks)-1]
	prevTok = prev.Upper
	if prevTok == "" {
		prevTok = prev.Raw
	}

	for i := len(toks) - 1; i >= 0; i-- {
		u := toks[i].Upper
		switch u {
		case "SELECT", "FROM", "JOIN", "WHERE", "ON", "SET", "HAVING", "INTO", "UPDATE", "VALUES", "LIMIT":
			activeClause = u
			return prevTok, activeClause
		case "BY":
			if i > 0 && (toks[i-1].Upper == "ORDER" || toks[i-1].Upper == "GROUP") {
				activeClause = toks[i-1].Upper + " BY"
				return prevTok, activeClause
			}
		}
	}
	return prevTok, activeClause
}

func isTableCompletionPosition(prevTok, activeClause string) bool {
	switch prevTok {
	case "FROM", "JOIN", "INTO", "UPDATE", "TABLE":
		return true
	case ",":
		return activeClause == "FROM"
	}
	return false
}

func isColumnCompletionPosition(prevTok, activeClause string) bool {
	switch prevTok {
	case "SELECT", "DISTINCT", "WHERE", "ON", "SET", "AND", "OR", "NOT", "HAVING", "BY",
		",", "=", "!=", "<>", "<", "<=", ">", ">=", "(", "+", "-", "*", "/":
		if activeClause == "FROM" || activeClause == "JOIN" || activeClause == "UPDATE" {
			return false
		}
		return true
	}
	switch activeClause {
	case "SELECT", "WHERE", "ON", "SET", "HAVING", "GROUP BY", "ORDER BY":
		return true
	}
	return false
}

func collectSQLSources(store *index.Store, cache *schema.Cache) []sqlTableSource {
	// Live database schema takes precedence when connected.
	if cache != nil && cache.HasLiveSchema() {
		liveTables := cache.AllTables()
		out := make([]sqlTableSource, 0, len(liveTables))
		for _, t := range liveTables {
			cols := make([]sqlColSource, 0, len(t.Columns))
			for _, c := range t.Columns {
				cols = append(cols, sqlColSource{
					Name:          c.Name,
					DataType:      c.DataType,
					Nullable:      c.Nullable,
					PrimaryKey:    c.PrimaryKey,
					AutoIncrement: c.AutoIncrement,
					Comment:       c.Comment,
					TableName:     t.Name,
					Live:          true,
				})
			}
			out = append(out, sqlTableSource{
				Schema:  t.Schema,
				Name:    t.Name,
				Kind:    t.Kind,
				Comment: t.Comment,
				Columns: cols,
				Live:    true,
			})
		}
		return out
	}

	// Graceful offline degradation: derive table/column sources from indexed Java/Kotlin Entities.
	if store == nil {
		return nil
	}
	cfg := store.ProjectConfig()
	var out []sqlTableSource
	seen := make(map[string]bool)
	for _, jt := range store.AllJavaTypes() {
		if jt == nil || jt.Kind == "interface" || len(jt.Fields) == 0 {
			continue
		}
		tableName := strings.TrimSpace(jt.TableName)
		if tableName == "" {
			tableName = cfg.TablePrefix + model.CamelToSnake(jt.Name)
		}
		if tableName == "" {
			continue
		}
		key := strings.ToLower(tableName)
		if seen[key] {
			continue
		}
		seen[key] = true

		var cols []sqlColSource
		for _, f := range jt.Fields {
			if !f.Exist || f.Name == "" || f.Name == "serialVersionUID" {
				continue
			}
			colName := strings.TrimSpace(f.ColumnName)
			if colName == "" {
				colName = model.CamelToSnake(f.Name)
			}
			cols = append(cols, sqlColSource{
				Name:       colName,
				DataType:   f.TypeName,
				PrimaryKey: f.IsTableID,
				Nullable:   !f.IsTableID,
				TableName:  tableName,
				Live:       false,
			})
		}
		if len(cols) == 0 {
			continue
		}
		out = append(out, sqlTableSource{
			Name:    tableName,
			Kind:    "entity",
			Comment: fmt.Sprintf("Entity %s (offline)", jt.Name),
			Columns: cols,
			Live:    false,
		})
	}
	return out
}

func buildTableItems(
	sources []sqlTableSource,
	defaultSchema string,
	prefixLower string,
	rr pluginapi.EditorRange,
	includeQualified bool,
) []pluginapi.CompletionItem {
	seen := make(map[string]bool)
	var out []pluginapi.CompletionItem

	add := func(label, detail, doc, sortPfx string) {
		k := strings.ToLower(label)
		if seen[k] {
			return
		}
		if prefixLower != "" && !strings.Contains(k, prefixLower) {
			return
		}
		seen[k] = true
		r := rr
		out = append(out, pluginapi.CompletionItem{
			Label:         label,
			Detail:        detail,
			Documentation: doc,
			Kind:          "struct",
			InsertText:    label,
			SortText:      sortPfx + label,
			ReplaceRange:  &r,
		})
	}

	for _, t := range sources {
		kind := t.Kind
		if kind == "" {
			kind = "table"
		}
		detail := kind
		if t.Schema != "" {
			detail = fmt.Sprintf("%s (%s)", kind, t.Schema)
		}
		isDefault := defaultSchema == "" || t.Schema == "" || strings.EqualFold(t.Schema, defaultSchema)
		sortPfx := "1_"
		if isDefault {
			sortPfx = "0_"
		}
		add(t.Name, detail, t.Comment, sortPfx)
		if includeQualified && t.Schema != "" && !isDefault {
			add(t.Schema+"."+t.Name, detail, t.Comment, "2_")
		}
	}

	slices.SortFunc(out, func(a, b pluginapi.CompletionItem) int {
		if a.SortText != b.SortText {
			return strings.Compare(a.SortText, b.SortText)
		}
		return strings.Compare(a.Label, b.Label)
	})
	return out
}

func buildColumnItems(
	cols []sqlColSource,
	prefixLower string,
	rr pluginapi.EditorRange,
	sortPfx string,
) []pluginapi.CompletionItem {
	seen := make(map[string]bool)
	var out []pluginapi.CompletionItem
	for _, c := range cols {
		k := strings.ToLower(c.Name)
		if k == "" || seen[k] {
			continue
		}
		if prefixLower != "" && !strings.HasPrefix(k, prefixLower) {
			continue
		}
		seen[k] = true

		var flags []string
		if c.PrimaryKey {
			flags = append(flags, "PK")
		}
		if c.AutoIncrement {
			flags = append(flags, "AUTO")
		}
		if c.Live {
			if c.Nullable && !c.PrimaryKey {
				flags = append(flags, "NULL")
			} else {
				flags = append(flags, "NOT NULL")
			}
		}
		detail := c.DataType
		if len(flags) > 0 {
			if detail != "" {
				detail += " "
			}
			detail += "[" + strings.Join(flags, ", ") + "]"
		}
		if c.TableName != "" {
			detail += " (" + c.TableName + ")"
		}
		r := rr
		out = append(out, pluginapi.CompletionItem{
			Label:         c.Name,
			Detail:        strings.TrimSpace(detail),
			Documentation: c.Comment,
			Kind:          "field",
			InsertText:    c.Name,
			SortText:      sortPfx + c.Name,
			ReplaceRange:  &r,
		})
	}

	slices.SortFunc(out, func(a, b pluginapi.CompletionItem) int {
		if a.SortText != b.SortText {
			return strings.Compare(a.SortText, b.SortText)
		}
		return strings.Compare(a.Label, b.Label)
	})
	return out
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}
