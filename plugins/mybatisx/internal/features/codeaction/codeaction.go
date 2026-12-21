package codeaction

import (
	"fmt"
	"path"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/smartjpa"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
)

const (
	ActionIDGenerateStatement = "mybatisx.generate_statement"
	ActionIDCreateMapperXML   = "mybatisx.create_mapper_xml"
	ActionIDAddParam          = "mybatisx.add_param"
	ActionIDAddAllParams      = "mybatisx.add_all_params"

	PayloadRestricted = "restricted_mode"
)

// Handle processes both "provide" and "execute" phases of nativeidea.languages.v1 registerCodeActionProvider.
func Handle(store *index.Store, req pluginapi.CodeActionProviderRequest, settings model.Settings) pluginapi.CodeActionProviderResponse {
	msg := i18n.New(settings.Locale)
	if req.Phase == pluginapi.CodeActionPhaseExecute {
		if !store.Trusted() || req.CommandPayload == PayloadRestricted {
			return pluginapi.CodeActionProviderResponse{
				Message: msg.NotifyRestrictedMode(),
			}
		}
		return pluginapi.CodeActionProviderResponse{}
	}

	norm := index.NormalizePath(req.Path)
	lower := strings.ToLower(norm)
	if !strings.HasSuffix(lower, ".java") && !strings.HasSuffix(lower, ".kt") &&
		req.LanguageID != "java" && req.LanguageID != "kotlin" {
		return pluginapi.CodeActionProviderResponse{}
	}

	jf := store.JavaFile(norm)
	if req.Text != "" {
		jf = javaparser.Parse(norm, req.Text)
	}
	if jf == nil {
		return pluginapi.CodeActionProviderResponse{}
	}

	trusted := store.Trusted()
	line := req.Range.Start.Line
	col := req.Range.Start.Column
	var actions []pluginapi.CodeAction

	for _, jt := range jf.Types {
		if jt.Kind != "interface" {
			continue
		}
		isMapper := store.IsMapper(jt.FQN) || jt.HasMapperAnno || jt.ExtendsBaseMP
		xmls := store.XMLsForNamespace(jt.FQN)

		// Find method under cursor (if any).
		var activeMethod *model.JavaMethod
		for i := range jt.Methods {
			if jt.Methods[i].DeclRange.Contains(line, col) {
				activeMethod = &jt.Methods[i]
				break
			}
		}

		if activeMethod != nil {
			// 1. Missing XML Statement quick fix (when XML exists) or Create Mapper XML (when no XML exists).
			if isMapper && activeMethod.RequiresXMLStatement() &&
				!(jt.ExtendsBaseMP && javaparser.IsBaseMapperBuiltin(activeMethod.Name)) &&
				len(store.StatementsForMethod(jt.FQN, activeMethod.Name)) == 0 {
				tag := settings.InferStatementTag(activeMethod.Name)
				if len(xmls) > 0 {
					edit := buildInsertStatementEdit(store, xmls[0], jt, activeMethod, tag)
					act := pluginapi.CodeAction{
						ID:        ActionIDGenerateStatement,
						Title:     msg.ActionGenerateStatement(tag, activeMethod.Name),
						Kind:      pluginapi.CodeActionKindQuickFix,
						Preferred: true,
					}
					if trusted {
						act.Edit = edit
					} else {
						act.CommandPayload = PayloadRestricted
					}
					actions = append(actions, act)
				} else if xmlPath := store.DefaultXMLPathForMapper(jt, settings.DefaultXMLDir); xmlPath != "" {
					edit := buildCreateMapperXMLEdit(store, jt, activeMethod, xmlPath, tag)
					act := pluginapi.CodeAction{
						ID:        ActionIDCreateMapperXML,
						Title:     msg.ActionCreateMapperXML(path.Base(xmlPath)),
						Kind:      pluginapi.CodeActionKindQuickFix,
						Preferred: true,
					}
					if trusted {
						act.Edit = edit
					} else {
						act.CommandPayload = PayloadRestricted
					}
					actions = append(actions, act)
				}
			}

			// 2. Add @Param("...") annotation to parameter under cursor or all missing parameters
			// (only for Mapper interface non-static/non-default/non-private methods).
			if isMapper && !activeMethod.IsStatic && !activeMethod.IsDefault && !activeMethod.IsPrivate {
				var missingParams []model.JavaParam
				var cursorParam *model.JavaParam
				for i := range activeMethod.Params {
					p := &activeMethod.Params[i]
					if !p.HasParamAnnotation {
						missingParams = append(missingParams, *p)
						if p.ParamRange.Contains(line, col) {
							cursorParam = p
						}
					}
				}
				if cursorParam != nil {
					edit := buildAddParamEdit(jf, []model.JavaParam{*cursorParam})
					act := pluginapi.CodeAction{
						ID:    ActionIDAddParam,
						Title: msg.ActionAddParam(cursorParam.Name),
						Kind:  pluginapi.CodeActionKindRefactor,
					}
					if trusted {
						act.Edit = edit
					} else {
						act.CommandPayload = PayloadRestricted
					}
					actions = append(actions, act)
				}
				if len(missingParams) > 1 || (len(missingParams) == 1 && cursorParam == nil) {
					edit := buildAddParamEdit(jf, missingParams)
					title := msg.ActionAddAllParams()
					if len(missingParams) == 1 {
						title = msg.ActionAddParam(missingParams[0].Name)
					}
					act := pluginapi.CodeAction{
						ID:    ActionIDAddAllParams,
						Title: title,
						Kind:  pluginapi.CodeActionKindRefactor,
					}
					if trusted {
						act.Edit = edit
					} else {
						act.CommandPayload = PayloadRestricted
					}
					actions = append(actions, act)
				}
			}
		} else if isMapper && len(xmls) == 0 && jt.NameRange.Contains(line, col) {
			// 3. Cursor on Mapper interface name without XML -> Create *Mapper.xml.
			if xmlPath := store.DefaultXMLPathForMapper(jt, settings.DefaultXMLDir); xmlPath != "" {
				edit := buildCreateMapperXMLEdit(store, jt, nil, xmlPath, "")
				act := pluginapi.CodeAction{
					ID:        ActionIDCreateMapperXML,
					Title:     msg.ActionCreateMapperXML(path.Base(xmlPath)),
					Kind:      pluginapi.CodeActionKindQuickFix,
					Preferred: true,
				}
				if trusted {
					act.Edit = edit
				} else {
					act.CommandPayload = PayloadRestricted
				}
				actions = append(actions, act)
			}
		}
	}

	// Append SmartJPA method signature & SQL generation actions when applicable.
	actions = append(actions, smartjpa.CodeActions(store, jf, req, settings)...)

	return pluginapi.CodeActionProviderResponse{Actions: actions}
}

// BuildGenerateStatementCommand builds a workspace edit for the "MybatisX: Generate XML Statement" command.
func BuildGenerateStatementCommand(store *index.Store, doc *pluginapi.EditorDocumentSnapshot, settings model.Settings) (*pluginapi.ApplyWorkspaceEditRequest, string) {
	if doc == nil || doc.Path == "" {
		return nil, ""
	}
	resp := Handle(store, pluginapi.CodeActionProviderRequest{
		Phase:      pluginapi.CodeActionPhaseProvide,
		Path:       doc.Path,
		LanguageID: doc.LanguageID,
		Version:    doc.Version,
		Range: pluginapi.EditorRange{
			Start: doc.Caret,
			End:   doc.Caret,
		},
		Text: doc.Text,
	}, settings)
	for _, act := range resp.Actions {
		if (act.ID == ActionIDGenerateStatement || act.ID == ActionIDCreateMapperXML) && act.Edit != nil {
			return &pluginapi.ApplyWorkspaceEditRequest{
				Title:       act.Title,
				CreateFiles: act.Edit.CreateFiles,
				Edits:       act.Edit.Edits,
				OpenFirst:   true,
			}, act.Title
		}
	}
	return nil, ""
}

func buildInsertStatementEdit(store *index.Store, xm *model.XMLMapper, mapper *model.JavaType, m *model.JavaMethod, tag string) *pluginapi.WorkspaceEdit {
	snippet := renderStatementSnippet(store, mapper, m, tag)
	pos := xm.CloseTagPos
	edit := pluginapi.LanguageTextEdit{
		StartLine:   pos.Line,
		StartColumn: pos.Column,
		EndLine:     pos.Line,
		EndColumn:   pos.Column,
		NewText:     snippet + "\n",
	}
	return &pluginapi.WorkspaceEdit{
		Edits: map[string][]pluginapi.LanguageTextEdit{
			xm.FilePath: {edit},
		},
	}
}

func buildCreateMapperXMLEdit(store *index.Store, mapper *model.JavaType, m *model.JavaMethod, xmlPath, tag string) *pluginapi.WorkspaceEdit {
	if xmlPath == "" {
		return nil
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE mapper PUBLIC "-//mybatis.org//DTD Mapper 3.0//EN" "http://mybatis.org/dtd/mybatis-3-mapper.dtd">` + "\n")
	b.WriteString(fmt.Sprintf(`<mapper namespace="%s">`+"\n", escapeXMLAttr(mapper.FQN)))
	if m != nil && tag != "" {
		b.WriteString("\n")
		b.WriteString(renderStatementSnippet(store, mapper, m, tag))
		b.WriteString("\n")
	}
	b.WriteString("</mapper>\n")
	return &pluginapi.WorkspaceEdit{
		CreateFiles: []pluginapi.WorkspaceCreateFile{
			{
				Path:             xmlPath,
				Text:             b.String(),
				OverwriteIfEmpty: true,
			},
		},
	}
}

func renderStatementSnippet(store *index.Store, mapper *model.JavaType, m *model.JavaMethod, tag string) string {
	attrs := fmt.Sprintf(`id="%s"`, escapeXMLAttr(m.Name))
	if tag == "select" {
		if rt := resolveReturnResultType(store, mapper, m); rt != "" {
			attrs += fmt.Sprintf(` resultType="%s"`, escapeXMLAttr(rt))
		}
	}
	return fmt.Sprintf("    <%s %s>\n        \n    </%s>", tag, attrs, tag)
}

var xmlAttrEscaper = strings.NewReplacer(
	"&", "&amp;",
	`"`, "&quot;",
	"'", "&apos;",
	"<", "&lt;",
	">", "&gt;",
)

func escapeXMLAttr(s string) string {
	return xmlAttrEscaper.Replace(s)
}

func resolveReturnResultType(store *index.Store, mapper *model.JavaType, m *model.JavaMethod) string {
	candidate := strings.TrimSpace(m.ReturnInnerType)
	if candidate == "" {
		candidate = strings.TrimSpace(m.ReturnType)
	}
	if candidate == "" || candidate == "void" || candidate == "Unit" {
		return ""
	}
	fqn := javaparser.ResolveTypeFQN(candidate, mapper.Imports, mapper.Package)
	if jt, resolved, ok := store.ResolveTypeOrAlias(fqn); ok {
		if jt != nil {
			return jt.FQN
		}
		return resolved
	}
	if jt, resolved, ok := store.ResolveTypeOrAlias(candidate); ok {
		if jt != nil {
			return jt.FQN
		}
		return resolved
	}
	return fqn
}

func buildAddParamEdit(jf *model.JavaFile, params []model.JavaParam) *pluginapi.WorkspaceEdit {
	var edits []pluginapi.LanguageTextEdit
	const paramImport = "org.apache.ibatis.annotations.Param"

	// Insert import org.apache.ibatis.annotations.Param if not yet imported.
	if _, hasImport := jf.Imports["Param"]; !hasImport {
		hasWildcard := false
		for _, w := range jf.WildcardImports {
			if w == "org.apache.ibatis.annotations" {
				hasWildcard = true
				break
			}
		}
		if !hasWildcard {
			insertLine := findImportInsertLine(jf.Text)
			importStmt := "import " + paramImport + ";\n"
			if jf.Language == "kotlin" {
				importStmt = "import " + paramImport + "\n"
			}
			edits = append(edits, pluginapi.LanguageTextEdit{
				StartLine:   insertLine,
				StartColumn: 0,
				EndLine:     insertLine,
				EndColumn:   0,
				NewText:     importStmt,
			})
		}
	}

	for _, p := range params {
		edits = append(edits, pluginapi.LanguageTextEdit{
			StartLine:   p.ParamRange.Start.Line,
			StartColumn: p.ParamRange.Start.Column,
			EndLine:     p.ParamRange.Start.Line,
			EndColumn:   p.ParamRange.Start.Column,
			NewText:     fmt.Sprintf(`@Param("%s") `, p.Name),
		})
	}

	return &pluginapi.WorkspaceEdit{
		Edits: map[string][]pluginapi.LanguageTextEdit{
			jf.FilePath: edits,
		},
	}
}

func findImportInsertLine(text string) int {
	lines := strings.Split(text, "\n")
	lastImport := -1
	pkgLine := -1
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		if strings.HasPrefix(trimmed, "package ") {
			pkgLine = i
			continue
		}
		if strings.HasPrefix(trimmed, "import ") {
			lastImport = i
			continue
		}
		// Stop before the first top-level annotation or type declaration so strings
		// inside class/method bodies are never mistaken for import statements.
		if strings.HasPrefix(trimmed, "@") ||
			strings.HasPrefix(trimmed, "public ") ||
			strings.HasPrefix(trimmed, "interface ") ||
			strings.HasPrefix(trimmed, "class ") ||
			strings.HasPrefix(trimmed, "record ") ||
			strings.HasPrefix(trimmed, "enum ") ||
			strings.HasPrefix(trimmed, "abstract ") ||
			strings.HasPrefix(trimmed, "final ") ||
			strings.HasPrefix(trimmed, "sealed ") ||
			strings.HasPrefix(trimmed, "internal ") ||
			strings.HasPrefix(trimmed, "data ") ||
			strings.HasPrefix(trimmed, "object ") {
			break
		}
	}
	if lastImport >= 0 {
		return lastImport + 1
	}
	if pkgLine >= 0 {
		return pkgLine + 1
	}
	return 0
}
