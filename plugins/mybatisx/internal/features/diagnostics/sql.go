package diagnostics

import (
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/sqlspan"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/schema"
)

const (
	CodeUnknownTable  = "mybatisx.unknown_table"
	CodeUnknownColumn = "mybatisx.unknown_column"
)

// AnalyzeFileWithSchema runs all static MyBatis diagnostics plus optional live-database
// schema-level SQL validation when a connected SQL catalog is cached and
// settings.EnableLiveDBSQLValidation is enabled.
func AnalyzeFileWithSchema(
	store *index.Store,
	cache *schema.Cache,
	relPath string,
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
			if xm := store.XMLMapper(norm); xm != nil && xm.IsMapper {
				diags = append(diags, analyzeXMLSQLSchema(xm, cache, settings, onNeedDetails)...)
			}
		}
	case strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt"):
		diags = AnalyzeJava(store, norm, settings)
		if settings.EnableLiveDBSQLValidation && cache != nil && cache.HasLiveSchema() {
			if jf := store.JavaFile(norm); jf != nil {
				diags = append(diags, analyzeAnnotationSQLSchema(jf, cache, settings, onNeedDetails)...)
			}
		}
	}
	return diags
}

func analyzeXMLSQLSchema(
	xm *model.XMLMapper,
	cache *schema.Cache,
	settings model.Settings,
	onNeedDetails func(schemaName, tableName string),
) []pluginapi.EditorDiagnostic {
	spans := sqlspan.ExtractXMLSpans(xm)
	if len(spans) == 0 {
		return nil
	}
	li := model.NewLineIndex(xm.Text)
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
	cache *schema.Cache,
	settings model.Settings,
	onNeedDetails func(schemaName, tableName string),
) []pluginapi.EditorDiagnostic {
	spans := sqlspan.ExtractAnnotationSpans(jf.Text, jf.Language == "kotlin")
	if len(spans) == 0 {
		return nil
	}
	li := model.NewLineIndex(jf.Text)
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
	allTablesLoaded := !analysis.HasSubquery && len(analysis.SubqueryAliases) == 0

	// 1. Validate referenced tables against live catalog.
	for _, ref := range analysis.Tables {
		tbl, found := cache.FindTable(ref.Schema, ref.Table)
		if !found {
			allTablesLoaded = false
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
			allTablesLoaded = false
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

	for _, col := range analysis.Columns {
		if col.Column == "" || col.Column == "*" {
			continue
		}

		// Qualified column reference (alias.col or table.col)
		if col.Qualifier != "" {
			q := strings.ToLower(col.Qualifier)
			if analysis.SubqueryAliases[q] || analysis.CTEs[q] {
				continue
			}
			ref, ok := analysis.AliasToTable[q]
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

		// Unqualified column reference: only validate when every table in scope has loaded details.
		if !allTablesLoaded {
			continue
		}
		if (col.Clause == "ORDER BY" || col.Clause == "GROUP BY" || col.Clause == "HAVING") &&
			analysis.SelectAliases[strings.ToLower(col.Column)] {
			continue
		}

		foundCol := false
		for i := range resolvedTables {
			if _, ok := resolvedTables[i].FindColumn(col.Column); ok {
				foundCol = true
				break
			}
		}
		if !foundCol {
			tblName := ""
			if len(resolvedTables) == 1 {
				tblName = resolvedTables[0].Name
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
