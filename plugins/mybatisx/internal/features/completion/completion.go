package completion

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/schema"
)

var jdbcTypes = []string{
	"VARCHAR", "BIGINT", "INTEGER", "TINYINT", "SMALLINT", "DECIMAL", "NUMERIC",
	"DOUBLE", "FLOAT", "BOOLEAN", "BIT", "CHAR", "DATE", "TIME", "TIMESTAMP",
	"BLOB", "CLOB", "BINARY", "VARBINARY", "LONGVARCHAR", "NVARCHAR", "OTHER",
}

var paramModes = []string{"IN", "OUT", "INOUT"}

var placeholderAttrKeys = []struct {
	label  string
	insert string
	detail string
}{
	{"jdbcType", "jdbcType=", "JDBC column type"},
	{"mode", "mode=", "Parameter mode (IN/OUT/INOUT)"},
	{"typeHandler", "typeHandler=", "Custom MyBatis TypeHandler FQN"},
	{"javaType", "javaType=", "Explicit Java type or alias"},
	{"numericScale", "numericScale=", "Decimal scale for numeric parameters"},
}

var xmlTagSuggestions = []struct {
	name   string
	detail string
}{
	{"select", "MyBatis SELECT statement"},
	{"insert", "MyBatis INSERT statement"},
	{"update", "MyBatis UPDATE statement"},
	{"delete", "MyBatis DELETE statement"},
	{"resultMap", "MyBatis result mapping"},
	{"sql", "Reusable SQL fragment"},
	{"include", "Include reusable <sql> fragment"},
	{"if", "Dynamic OGNL conditional"},
	{"choose", "Dynamic choose/when/otherwise"},
	{"when", "Dynamic choose branch"},
	{"otherwise", "Dynamic choose fallback"},
	{"where", "Dynamic WHERE clause"},
	{"set", "Dynamic SET clause"},
	{"trim", "Dynamic prefix/suffix trim"},
	{"foreach", "Iterate over collection"},
	{"bind", "Bind OGNL expression variable"},
	{"id", "Primary key column mapping"},
	{"result", "Column-to-property mapping"},
	{"association", "Nested object association"},
	{"collection", "Nested collection mapping"},
}

var tagAttributes = map[string][]string{
	"mapper":      {"namespace"},
	"select":      {"id", "resultType", "resultMap", "parameterType", "useCache", "flushCache", "timeout", "fetchSize"},
	"insert":      {"id", "parameterType", "useGeneratedKeys", "keyProperty", "keyColumn", "flushCache", "timeout"},
	"update":      {"id", "parameterType", "flushCache", "timeout"},
	"delete":      {"id", "parameterType", "flushCache", "timeout"},
	"resultmap":   {"id", "type", "extends", "autoMapping"},
	"sql":         {"id"},
	"include":     {"refid"},
	"if":          {"test"},
	"when":        {"test"},
	"foreach":     {"collection", "item", "index", "open", "close", "separator"},
	"bind":        {"name", "value"},
	"id":          {"column", "property", "javaType", "jdbcType", "typeHandler"},
	"result":      {"column", "property", "javaType", "jdbcType", "typeHandler"},
	"association": {"property", "javaType", "resultMap", "select", "column"},
	"collection":  {"property", "ofType", "javaType", "resultMap", "select", "column"},
}

// Complete provides intelligent MyBatis XML DOM, TypeAlias, #{}/${}, <if test>/<foreach>,
// and offline entity-backed SQL completion. It uses only the in-memory index and req.Text with zero disk I/O.
func Complete(store *index.Store, req pluginapi.CompletionProviderRequest) pluginapi.CompletionProviderResponse {
	return CompleteWithSchema(store, nil, req)
}

// CompleteWithSchema provides intelligent MyBatis XML DOM, TypeAlias, #{}/${}, <if test>/<foreach>,
// and live database schema-aware SQL table/column completion (with offline Entity fallback).
func CompleteWithSchema(store *index.Store, cache *schema.Cache, req pluginapi.CompletionProviderRequest) pluginapi.CompletionProviderResponse {
	norm := index.NormalizePath(req.Path)
	lower := strings.ToLower(norm)
	if !strings.HasSuffix(lower, ".xml") && req.LanguageID != "xml" {
		return pluginapi.CompletionProviderResponse{}
	}
	xm := xmlparser.Parse(norm, req.Text)
	if !xm.IsMapper && !strings.Contains(req.Text, "<mapper") {
		return pluginapi.CompletionProviderResponse{}
	}
	ctx := xmlparser.ContextAt(xm, req.Text, req.Line, req.Column)
	li := model.NewLineIndex(req.Text)
	replaceRange := li.RangeFromOffsets(ctx.ReplaceStart, ctx.ReplaceEnd).ToEditorRange()

	var items []pluginapi.CompletionItem
	switch ctx.Kind {
	case xmlparser.CursorTagName:
		items = completeTagNames(ctx.Prefix, replaceRange)
	case xmlparser.CursorAttrName:
		items = completeAttrNames(ctx.TagName, ctx.Prefix, replaceRange)
	case xmlparser.CursorAttrValue:
		items = completeAttrValues(store, cache, xm, ctx, replaceRange)
	case xmlparser.CursorPlaceholderExpr:
		items = completeExpressionVars(store, xm, ctx.StatementID, ctx.CursorOffset, ctx.Prefix, replaceRange, li)
	case xmlparser.CursorPlaceholderAttr:
		items = completePlaceholderAttrs(req.Text, ctx, replaceRange, li)
	case xmlparser.CursorOgnlTest:
		items = completeOgnlTest(store, xm, ctx, li)
	case xmlparser.CursorNone:
		items = completeXMLSQLBody(store, cache, xm, req.Text, ctx.CursorOffset, li)
	}

	return pluginapi.CompletionProviderResponse{Items: items}
}

func completeTagNames(prefix string, rr pluginapi.EditorRange) []pluginapi.CompletionItem {
	pl := strings.ToLower(prefix)
	var out []pluginapi.CompletionItem
	for _, t := range xmlTagSuggestions {
		if pl != "" && !strings.HasPrefix(strings.ToLower(t.name), pl) {
			continue
		}
		r := rr
		out = append(out, pluginapi.CompletionItem{
			Label:        t.name,
			Detail:       t.detail,
			Kind:         "keyword",
			InsertText:   t.name,
			ReplaceRange: &r,
		})
	}
	return out
}

func completeAttrNames(tagName, prefix string, rr pluginapi.EditorRange) []pluginapi.CompletionItem {
	attrs := tagAttributes[strings.ToLower(tagName)]
	pl := strings.ToLower(prefix)
	var out []pluginapi.CompletionItem
	for _, a := range attrs {
		if pl != "" && !strings.HasPrefix(strings.ToLower(a), pl) {
			continue
		}
		r := rr
		out = append(out, pluginapi.CompletionItem{
			Label:        a,
			Detail:       fmt.Sprintf("<%s> attribute", tagName),
			Kind:         "property",
			InsertText:   a + `=""`,
			ReplaceRange: &r,
		})
	}
	return out
}

func completeAttrValues(store *index.Store, cache *schema.Cache, xm *model.XMLMapper, ctx xmlparser.CursorContext, rr pluginapi.EditorRange) []pluginapi.CompletionItem {
	pl := strings.ToLower(ctx.Prefix)
	var out []pluginapi.CompletionItem

	switch ctx.AttrName {
	case "namespace":
		for _, m := range store.AllMappers() {
			if pl != "" && !strings.Contains(strings.ToLower(m.FQN), pl) {
				continue
			}
			r := rr
			out = append(out, pluginapi.CompletionItem{
				Label:        m.FQN,
				Detail:       "Mapper interface " + m.Name,
				Kind:         "interface",
				InsertText:   m.FQN,
				ReplaceRange: &r,
			})
		}

	case "id":
		if ctx.TagName == "select" || ctx.TagName == "insert" || ctx.TagName == "update" || ctx.TagName == "delete" {
			if mapper := store.MapperByFQN(xm.Namespace); mapper != nil {
				existing := make(map[string]bool)
				for _, st := range xm.Statements {
					if st.ID != "" {
						existing[st.ID] = true
					}
				}
				for _, m := range mapper.Methods {
					if !m.RequiresXMLStatement() {
						continue
					}
					if pl != "" && !strings.HasPrefix(strings.ToLower(m.Name), pl) {
						continue
					}
					r := rr
					sortPfx := "0_"
					if existing[m.Name] {
						sortPfx = "1_"
					}
					out = append(out, pluginapi.CompletionItem{
						Label:        m.Name,
						Detail:       fmt.Sprintf("%s.%s() -> %s", mapper.Name, m.Name, m.ReturnType),
						Kind:         "method",
						InsertText:   m.Name,
						SortText:     sortPfx + m.Name,
						ReplaceRange: &r,
					})
				}
			}
		}

	case "resultmap":
		seen := make(map[string]bool)
		for _, rm := range xm.ResultMaps {
			if rm.ID == "" || seen[rm.ID] {
				continue
			}
			seen[rm.ID] = true
			if pl != "" && !strings.HasPrefix(strings.ToLower(rm.ID), pl) {
				continue
			}
			r := rr
			out = append(out, pluginapi.CompletionItem{
				Label:        rm.ID,
				Detail:       "resultMap -> " + rm.Type,
				Kind:         "reference",
				InsertText:   rm.ID,
				ReplaceRange: &r,
			})
		}

	case "refid":
		seen := make(map[string]bool)
		for _, frag := range xm.SQLFragments {
			if frag.ID == "" || seen[frag.ID] {
				continue
			}
			seen[frag.ID] = true
			if pl != "" && !strings.HasPrefix(strings.ToLower(frag.ID), pl) {
				continue
			}
			r := rr
			out = append(out, pluginapi.CompletionItem{
				Label:        frag.ID,
				Detail:       "SQL fragment",
				Kind:         "reference",
				InsertText:   frag.ID,
				ReplaceRange: &r,
			})
		}

	case "resulttype", "parametertype", "type", "oftype", "javatype":
		for _, entry := range store.AllTypeAliases() {
			if pl != "" && !strings.Contains(strings.ToLower(entry.Label), pl) && !strings.Contains(strings.ToLower(entry.FQN), pl) {
				continue
			}
			r := rr
			detail := entry.FQN
			if entry.IsAlias {
				detail = "TypeAlias -> " + entry.FQN
			}
			out = append(out, pluginapi.CompletionItem{
				Label:        entry.Label,
				Detail:       detail,
				Kind:         "class",
				InsertText:   entry.Label,
				ReplaceRange: &r,
			})
		}

	case "property":
		// Locate the specific enclosing <resultMap> containing ctx.CursorOffset.
		var targetRM *model.XMLResultMap
		for _, rm := range xm.ResultMaps {
			if ctx.CursorOffset >= rm.StartOffset && ctx.CursorOffset <= rm.EndOffset {
				targetRM = rm
				break
			}
		}
		if targetRM != nil {
			if jt, _, ok := store.ResolveTypeOrAlias(targetRM.Type); ok && jt != nil {
				for _, f := range jt.Fields {
					if pl != "" && !strings.HasPrefix(strings.ToLower(f.Name), pl) {
						continue
					}
					r := rr
					out = append(out, pluginapi.CompletionItem{
						Label:        f.Name,
						Detail:       fmt.Sprintf("%s.%s (%s)", jt.Name, f.Name, f.TypeName),
						Kind:         "field",
						InsertText:   f.Name,
						ReplaceRange: &r,
					})
				}
			}
		}

	case "column":
		if ctx.TagName == "id" || ctx.TagName == "result" {
			out = completeResultMapColumn(store, cache, xm, ctx, rr)
		}

	case "collection":
		out = completeForeachCollection(store, xm, ctx.StatementID, ctx.Prefix, rr)

	case "jdbctype":
		for _, jt := range jdbcTypes {
			if pl != "" && !strings.HasPrefix(strings.ToLower(jt), pl) {
				continue
			}
			r := rr
			out = append(out, pluginapi.CompletionItem{
				Label:        jt,
				Detail:       "JDBC type",
				Kind:         "enum",
				InsertText:   jt,
				ReplaceRange: &r,
			})
		}
	}

	return out
}

func completeForeachCollection(store *index.Store, xm *model.XMLMapper, stmtID, prefix string, rr pluginapi.EditorRange) []pluginapi.CompletionItem {
	pl := strings.ToLower(prefix)
	seen := make(map[string]bool)
	var out []pluginapi.CompletionItem
	add := func(label, detail, kind string) {
		if seen[label] {
			return
		}
		if pl != "" && !strings.HasPrefix(strings.ToLower(label), pl) {
			return
		}
		seen[label] = true
		r := rr
		out = append(out, pluginapi.CompletionItem{
			Label:        label,
			Detail:       detail,
			Kind:         kind,
			InsertText:   label,
			ReplaceRange: &r,
		})
	}

	if mapper, method := store.MethodForStatement(xm.Namespace, stmtID); mapper != nil && method != nil {
		for _, p := range method.Params {
			add(p.EffectiveName(), p.TypeName, "variable")
			if len(method.Params) == 1 && !p.HasParamAnnotation {
				if jt := store.ResolveParamType(p, mapper); jt != nil {
					for _, f := range jt.Fields {
						add(f.Name, fmt.Sprintf("%s.%s (%s)", jt.Name, f.Name, f.TypeName), "field")
					}
				}
			}
		}
	}
	add("list", "Built-in MyBatis List collection", "variable")
	add("collection", "Built-in MyBatis Collection parameter", "variable")
	add("array", "Built-in MyBatis Array parameter", "variable")
	return out
}

func completeExpressionVars(
	store *index.Store,
	xm *model.XMLMapper,
	stmtID string,
	cursorOff int,
	prefix string,
	rr pluginapi.EditorRange,
	li *model.LineIndex,
) []pluginapi.CompletionItem {
	mapper, method := store.MethodForStatement(xm.Namespace, stmtID)
	var stmt *model.XMLStatement
	for _, st := range xm.Statements {
		if st.ID == stmtID {
			stmt = st
			break
		}
	}

	// Dotted property navigation: e.g. "user." or "user.addr.ci"
	if dot := strings.LastIndexByte(prefix, '.'); dot >= 0 {
		parentExpr := prefix[:dot]
		propPrefix := strings.ToLower(prefix[dot+1:])
		propStartOff := cursorOff - len(prefix[dot+1:])
		propRange := li.RangeFromOffsets(propStartOff, cursorOff).ToEditorRange()

		parentParts := strings.Split(parentExpr, ".")
		parentType := resolveRootTypeForExpr(store, mapper, method, stmt, cursorOff, parentParts[0])
		if parentType != nil && len(parentParts) > 1 {
			parentType, _ = store.ResolveFieldPath(parentType, parentParts[1:])
		}
		if parentType == nil {
			return nil
		}
		var out []pluginapi.CompletionItem
		for _, f := range parentType.Fields {
			if propPrefix != "" && !strings.HasPrefix(strings.ToLower(f.Name), propPrefix) {
				continue
			}
			r := propRange
			detail := f.TypeName
			if f.ColumnName != "" {
				detail += " (column: " + f.ColumnName + ")"
			}
			out = append(out, pluginapi.CompletionItem{
				Label:        f.Name,
				Detail:       detail,
				Kind:         "field",
				InsertText:   f.Name,
				ReplaceRange: &r,
			})
		}
		return out
	}

	// Root variable completion.
	pl := strings.ToLower(prefix)
	seen := make(map[string]bool)
	var out []pluginapi.CompletionItem
	add := func(label, detail, kind, sortPfx string) {
		if label == "" || seen[label] {
			return
		}
		if pl != "" && !strings.HasPrefix(strings.ToLower(label), pl) {
			return
		}
		seen[label] = true
		r := rr
		out = append(out, pluginapi.CompletionItem{
			Label:        label,
			Detail:       detail,
			Kind:         kind,
			InsertText:   label,
			SortText:     sortPfx + label,
			ReplaceRange: &r,
		})
	}

	if stmt != nil {
		// Active <foreach item/index> variables in scope at cursorOff.
		for _, fe := range stmt.ForeachBlocks {
			if cursorOff >= fe.OpenOffset && cursorOff <= fe.CloseOffset {
				if fe.Item != "" {
					add(fe.Item, fmt.Sprintf("foreach item of %s", fe.Collection), "variable", "0_")
				}
				if fe.Index != "" {
					add(fe.Index, fmt.Sprintf("foreach index of %s", fe.Collection), "variable", "0_")
				}
			}
		}
		// <bind name="..."/> variables declared before cursor.
		for _, b := range stmt.BindVars {
			if b.Offset <= cursorOff && b.Name != "" {
				add(b.Name, "bind variable = "+b.Value, "variable", "0_")
			}
		}
	}

	if method != nil {
		for idx, p := range method.Params {
			add(p.EffectiveName(), fmt.Sprintf("parameter (%s)", p.TypeName), "variable", "1_")
			if len(method.Params) == 1 && !p.HasParamAnnotation {
				if jt := store.ResolveParamType(p, mapper); jt != nil {
					for _, f := range jt.Fields {
						add(f.Name, fmt.Sprintf("%s.%s (%s)", jt.Name, f.Name, f.TypeName), "field", "1_")
					}
				}
			}
			add(fmt.Sprintf("param%d", idx+1), fmt.Sprintf("MyBatis positional param (%s %s)", p.TypeName, p.Name), "variable", "3_")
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

func completePlaceholderAttrs(text string, ctx xmlparser.CursorContext, rr pluginapi.EditorRange, li *model.LineIndex) []pluginapi.CompletionItem {
	prefix := ctx.Prefix
	// Check if cursor is after "key="
	if eq := strings.IndexByte(prefix, '='); eq >= 0 {
		key := strings.ToLower(strings.TrimSpace(prefix[:eq]))
		rawVal := prefix[eq+1:]
		leadSpaces := len(rawVal) - len(strings.TrimLeft(rawVal, " \t\r\n"))
		valStartOff := ctx.ReplaceStart + eq + 1 + leadSpaces
		if valStartOff > ctx.CursorOffset {
			valStartOff = ctx.CursorOffset
		}
		if valStartOff > len(text) {
			valStartOff = len(text)
		}
		valPfx := strings.ToLower(strings.TrimSpace(rawVal))
		valRange := li.RangeFromOffsets(valStartOff, ctx.CursorOffset).ToEditorRange()
		switch key {
		case "jdbctype":
			var out []pluginapi.CompletionItem
			for _, jt := range jdbcTypes {
				if valPfx != "" && !strings.HasPrefix(strings.ToLower(jt), valPfx) {
					continue
				}
				r := valRange
				out = append(out, pluginapi.CompletionItem{
					Label:        jt,
					Detail:       "JDBC type",
					Kind:         "enum",
					InsertText:   jt,
					ReplaceRange: &r,
				})
			}
			return out
		case "mode":
			var out []pluginapi.CompletionItem
			for _, m := range paramModes {
				if valPfx != "" && !strings.HasPrefix(strings.ToLower(m), valPfx) {
					continue
				}
				r := valRange
				out = append(out, pluginapi.CompletionItem{
					Label:        m,
					Detail:       "MyBatis parameter mode",
					Kind:         "enum",
					InsertText:   m,
					ReplaceRange: &r,
				})
			}
			return out
		}
		return nil
	}

	pl := strings.ToLower(prefix)
	var out []pluginapi.CompletionItem
	for _, attr := range placeholderAttrKeys {
		if pl != "" && !strings.HasPrefix(strings.ToLower(attr.label), pl) {
			continue
		}
		r := rr
		out = append(out, pluginapi.CompletionItem{
			Label:        attr.label,
			Detail:       attr.detail,
			Kind:         "property",
			InsertText:   attr.insert,
			ReplaceRange: &r,
		})
	}
	return out
}

func completeOgnlTest(store *index.Store, xm *model.XMLMapper, ctx xmlparser.CursorContext, li *model.LineIndex) []pluginapi.CompletionItem {
	// Extract the last identifier/dotted token before the cursor inside test="...".
	exprBefore := ctx.Prefix
	tokStart := len(exprBefore)
	for tokStart > 0 {
		ch := exprBefore[tokStart-1]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '.' {
			tokStart--
		} else {
			break
		}
	}
	tok := exprBefore[tokStart:]
	repStart := ctx.CursorOffset - len(tok)
	rr := li.RangeFromOffsets(repStart, ctx.CursorOffset).ToEditorRange()
	return completeExpressionVars(store, xm, ctx.StatementID, ctx.CursorOffset, tok, rr, li)
}

func resolveRootTypeForExpr(
	store *index.Store,
	mapper *model.JavaType,
	method *model.JavaMethod,
	stmt *model.XMLStatement,
	cursorOff int,
	root string,
) *model.JavaType {
	if method != nil {
		for _, p := range method.Params {
			if p.EffectiveName() == root || p.Name == root {
				return store.ResolveParamType(p, mapper)
			}
		}
		if len(method.Params) == 1 && !method.Params[0].HasParamAnnotation {
			if jt := store.ResolveParamType(method.Params[0], mapper); jt != nil {
				if next, f := store.ResolveFieldPath(jt, []string{root}); f != nil {
					return next
				}
			}
		}
	}
	// Resolve <foreach item="u" collection="users"> where users is List<User>.
	if stmt != nil && method != nil {
		for _, fe := range stmt.ForeachBlocks {
			if cursorOff >= fe.OpenOffset && cursorOff <= fe.CloseOffset && fe.Item == root {
				for _, p := range method.Params {
					if p.EffectiveName() == fe.Collection || p.Name == fe.Collection {
						// Extract inner generic type of List<T>/Set<T>.
						if lt := strings.IndexByte(p.TypeName, '<'); lt >= 0 {
							if gt := strings.LastIndexByte(p.TypeName, '>'); gt > lt {
								inner := strings.TrimSpace(p.TypeName[lt+1 : gt])
								if jt, _, ok := store.ResolveTypeOrAlias(inner); ok && jt != nil {
									return jt
								}
							}
						}
					}
				}
			}
		}
	}
	return nil
}
