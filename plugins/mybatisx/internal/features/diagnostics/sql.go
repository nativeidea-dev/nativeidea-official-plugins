package diagnostics

import (
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/sqlspan"
	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/schema"
)

const (
	CodeUnknownTable  = "mybatisx.unknown_table"
	CodeUnknownColumn = "mybatisx.unknown_column"
)

// AnalyzeFileWithSchema runs all static MyBatis diagnostics plus optional live-database
// schema-level SQL validation when a connected SQL catalog is cached and
// settings.EnableLiveDBSQLValidation is enabled. When active editor text is not supplied,
// it reads only the target file on demand through store.ReadFileText.
func AnalyzeFileWithSchema(
	store *index.Store,
	cache *schema.Cache,
	relPath string,
	settings model.Settings,
	onNeedDetails func(schemaName, tableName string),
) []pluginapi.EditorDiagnostic {
	return AnalyzeFileWithSchemaAndText(store, cache, relPath, "", settings, onNeedDetails)
}

// AnalyzeFileWithSchemaAndText runs static diagnostics plus optional live-database SQL validation,
// using fileText when already available from an open editor event and falling back to
// bounded on-demand file reading only when live DB validation actually needs source text.
func AnalyzeFileWithSchemaAndText(
	store *index.Store,
	cache *schema.Cache,
	relPath string,
	fileText string,
	settings model.Settings,
	onNeedDetails func(schemaName, tableName string),
) []pluginapi.EditorDiagnostic {
	if !settings.EnableDiagnostics {
		return nil
	}
	norm := index.NormalizePath(relPath)
	lower := strings.ToLower(norm)

	var diags []pluginapi.EditorDiagnostic
	switch {
	case strings.HasSuffix(lower, ".xml"):
		diags = AnalyzeXML(store, norm, settings)
		if settings.EnableLiveDBSQLValidation && cache != nil && cache.HasLiveSchema() {
			text := fileText
			if text == "" {
				if xm := store.XMLMapper(norm); xm != nil && xm.IsMapper {
					text, _ = store.ReadFileText(norm)
				}
			}
			if text != "" {
				if liveXM := xmlparser.ParseForIndex(norm, text, nil); liveXM != nil && liveXM.IsMapper {
					diags = append(diags, analyzeXMLSQLSchema(liveXM, text, cache, settings, onNeedDetails)...)
				}
			}
		}
	case strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt"):
		diags = AnalyzeJava(store, norm, settings)
		if settings.EnableLiveDBSQLValidation && cache != nil && cache.HasLiveSchema() {
			if jf := store.JavaFile(norm); jf != nil && jf.HasAnnotationSQL {
				text := fileText
				if text == "" {
					text, _ = store.ReadFileText(norm)
				}
				if text != "" {
					diags = append(diags, analyzeAnnotationSQLSchema(jf, text, cache, settings, onNeedDetails)...)
				}
			}
		}
	}
	return diags
}

func analyzeXMLSQLSchema(
	xm *model.XMLMapper,
	text string,
	cache *schema.Cache,
	settings model.Settings,
	onNeedDetails func(schemaName, tableName string),
) []pluginapi.EditorDiagnostic {
	spans := sqlspan.ExtractXMLSpans(xm, text)
	if len(spans) == 0 {
		return nil
	}
	li := model.NewLineIndex(text)
	msg := i18n.New(settings.Locale)
	var diags []pluginapi.EditorDiagnostic
	for _, sp := range spans {
		// Reusable <sql> fragments often lack a FROM clause; validate concrete statements only.
		if sp.StatementTag == "sql" {
			continue
		}
		diags = append(diags, validateSQLSpan(sp, li, cache, msg, onNeedDetails)...)
	}
	return diags
}

func analyzeAnnotationSQLSchema(
	jf *model.JavaFile,
	text string,
	cache *schema.Cache,
	settings model.Settings,
	onNeedDetails func(schemaName, tableName string),
) []pluginapi.EditorDiagnostic {
	spans := sqlspan.ExtractAnnotationSpans(text, jf.Language == "kotlin")
	if len(spans) == 0 {
		return nil
	}
	li := model.NewLineIndex(text)
	msg := i18n.New(settings.Locale)
	var diags []pluginapi.EditorDiagnostic
	for _, sp := range spans {
		diags = append(diags, validateSQLSpan(sp, li, cache, msg, onNeedDetails)...)
	}
	return diags
}

func validateSQLSpan(
	sp sqlspan.Span,
	li *model.LineIndex,
	cache *schema.Cache,
	msg i18n.Messages,
	onNeedDetails func(schemaName, tableName string),
) []pluginapi.EditorDiagnostic {
	analysis := sqlspan.AnalyzeSQL(sp)
	if len(analysis.Tables) == 0 {
		return nil
	}

	var diags []pluginapi.EditorDiagnostic
	var resolvedTables []schema.TableEntry

	// 1. Validate referenced tables against live catalog.
	for _, ref := range analysis.Tables {
		tbl, found := cache.FindTable(ref.Schema, ref.Table)
		if !found {
			rng := li.RangeFromOffsets(sp.OrigOffset(ref.Start), sp.OrigOffset(ref.End))
			displayName := ref.Table
			if ref.Schema != "" {
				displayName = ref.Schema + "." + ref.Table
			}
			diags = append(diags, pluginapi.EditorDiagnostic{
				Range:    rng.ToEditorRange(),
				Severity: "warning",
				Source:   DiagnosticSource,
				Code:     CodeUnknownTable,
				Message:  msg.DiagUnknownTable(displayName),
			})
			continue
		}
		if !tbl.DetailsLoaded {
			if onNeedDetails != nil {
				onNeedDetails(tbl.Schema, tbl.Name)
			}
			continue
		}
		resolvedTables = append(resolvedTables, tbl)
	}

	// 2. Validate referenced columns (skip when statement contains <include> or ${...} dynamic fragments).
	if sp.HasInclude || sp.HasDynamicDollar || len(resolvedTables) == 0 {
		return diags
	}

	// Build per-scope resolved tables so UNION branches & subqueries validate strictly within their own scope.
	type scopeMeta struct {
		tables    []schema.TableEntry
		allLoaded bool
	}
	scopeMetas := make([]scopeMeta, len(analysis.Scopes))
	for i := range analysis.Scopes {
		sc := &analysis.Scopes[i]
		sm := scopeMeta{
			allLoaded: !sc.HasSubquery && len(sc.SubqueryAliases) == 0,
		}
		for _, ref := range sc.Tables {
			tbl, found := cache.FindTable(ref.Schema, ref.Table)
			if !found || !tbl.DetailsLoaded {
				sm.allLoaded = false
				continue
			}
			sm.tables = append(sm.tables, tbl)
		}
		scopeMetas[i] = sm
	}

	for _, col := range analysis.Columns {
		if col.Column == "" || col.Column == "*" {
			continue
		}

		// Qualified column reference (alias.col or table.col) resolved strictly within col.ScopeID (+ parent scopes for correlated subqueries).
		if col.Qualifier != "" {
			q := strings.ToLower(col.Qualifier)
			if analysis.IsSubqueryOrCTEAliasInScope(col.ScopeID, q) {
				continue
			}
			ref, ok := analysis.ResolveAliasInScope(col.ScopeID, q)
			if !ok {
				continue
			}
			tbl, found := cache.FindTable(ref.Schema, ref.Table)
			if !found || !tbl.DetailsLoaded {
				continue
			}
			if _, hasCol := tbl.FindColumn(col.Column); !hasCol {
				rng := li.RangeFromOffsets(sp.OrigOffset(col.Start), sp.OrigOffset(col.End))
				diags = append(diags, pluginapi.EditorDiagnostic{
					Range:    rng.ToEditorRange(),
					Severity: "warning",
					Source:   DiagnosticSource,
					Code:     CodeUnknownColumn,
					Message:  msg.DiagUnknownColumn(col.Column, tbl.Name),
				})
			}
			continue
		}

		// Unqualified column reference: resolve against visible tables in col.ScopeID (+ parent scopes for correlated subqueries).
		if col.ScopeID < 0 || col.ScopeID >= len(scopeMetas) {
			continue
		}
		var visibleTables []schema.TableEntry
		visibleAllLoaded := true
		for sid := col.ScopeID; sid >= 0 && sid < len(analysis.Scopes); {
			sm := scopeMetas[sid]
			if !sm.allLoaded {
				visibleAllLoaded = false
				break
			}
			visibleTables = append(visibleTables, sm.tables...)
			sid = analysis.Scopes[sid].ParentID
		}
		if !visibleAllLoaded || len(visibleTables) == 0 {
			continue
		}
		if (col.Clause == "ORDER BY" || col.Clause == "GROUP BY" || col.Clause == "HAVING") &&
			analysis.Scopes[col.ScopeID].SelectAliases[strings.ToLower(col.Column)] {
			continue
		}

		foundCol := false
		for i := range visibleTables {
			if _, ok := visibleTables[i].FindColumn(col.Column); ok {
				foundCol = true
				break
			}
		}
		if !foundCol {
			tblName := ""
			if len(visibleTables) == 1 {
				tblName = visibleTables[0].Name
			}
			rng := li.RangeFromOffsets(sp.OrigOffset(col.Start), sp.OrigOffset(col.End))
			diags = append(diags, pluginapi.EditorDiagnostic{
				Range:    rng.ToEditorRange(),
				Severity: "warning",
				Source:   DiagnosticSource,
				Code:     CodeUnknownColumn,
				Message:  msg.DiagUnknownColumn(col.Column, tblName),
			})
		}
	}

	return diags
}
