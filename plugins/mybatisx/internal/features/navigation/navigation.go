package navigation

import (
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/assets"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
)

const GutterGroupMybatisX = "mybatisx"

// GutterMarkersForFile builds bidirectional gutter markers for a Java/Kotlin file or Mapper XML file.
func GutterMarkersForFile(store *index.Store, relPath string, settings model.Settings) []pluginapi.GutterMarker {
	norm := index.NormalizePath(relPath)
	lower := strings.ToLower(norm)
	msg := i18n.New(settings.Locale)
	mapperSVG, stmtSVG := assets.GutterIcons(settings.IconStyle)

	if strings.HasSuffix(lower, ".xml") {
		return xmlGutterMarkers(store, norm, stmtSVG, msg)
	}
	if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") {
		return javaGutterMarkers(store, norm, mapperSVG, msg)
	}
	return nil
}

func javaGutterMarkers(store *index.Store, relPath, mapperSVG string, msg i18n.Messages) []pluginapi.GutterMarker {
	jf := store.JavaFile(relPath)
	if jf == nil {
		return nil
	}
	var markers []pluginapi.GutterMarker
	for _, jt := range jf.Types {
		// 1. Mapper interface -> XML <mapper> (supports 1-to-many XML files).
		if store.IsMapper(jt.FQN) {
			xmls := store.XMLsForNamespace(jt.FQN)
			if len(xmls) > 0 {
				targets := make([]pluginapi.EditorLocation, 0, len(xmls))
				for _, xm := range xmls {
					targets = append(targets, pluginapi.EditorLocation{
						Path:   xm.FilePath,
						Line:   xm.MapperTagRange.Start.Line,
						Column: xm.MapperTagRange.Start.Column,
						Label:  path.Base(xm.FilePath),
						Detail: xm.FilePath,
					})
				}
				tip := msg.GutterJumpToXML(path.Base(xmls[0].FilePath))
				if len(xmls) > 1 {
					tip = msg.GutterJumpToXMLMulti(len(xmls))
				}
				markers = append(markers, pluginapi.GutterMarker{
					ID:      "mapper:" + jt.FQN,
					Line:    jt.NameRange.Start.Line,
					IconSVG: mapperSVG,
					Tooltip: tip,
					Group:   GutterGroupMybatisX,
					Targets: targets,
				})
			}

			// 2. Mapper methods -> XML statements.
			for _, m := range jt.Methods {
				matches := store.StatementsForMethod(jt.FQN, m.Name)
				if len(matches) == 0 {
					continue
				}
				targets := make([]pluginapi.EditorLocation, 0, len(matches))
				for _, match := range matches {
					targets = append(targets, pluginapi.EditorLocation{
						Path:   match.XML.FilePath,
						Line:   match.Stmt.TagRange.Start.Line,
						Column: match.Stmt.TagRange.Start.Column,
						Label:  fmt.Sprintf("<%s id=%q> (%s)", match.Stmt.Tag, match.Stmt.ID, path.Base(match.XML.FilePath)),
						Detail: match.XML.FilePath,
					})
				}
				tip := msg.GutterJumpToXML(fmt.Sprintf("%s#%s", path.Base(matches[0].XML.FilePath), m.Name))
				if len(matches) > 1 {
					tip = msg.GutterJumpToXMLMulti(len(matches))
				}
				markers = append(markers, pluginapi.GutterMarker{
					ID:      fmt.Sprintf("method:%s#%s:%d", jt.FQN, m.Name, m.NameRange.Start.Line),
					Line:    m.NameRange.Start.Line,
					IconSVG: mapperSVG,
					Tooltip: tip,
					Group:   GutterGroupMybatisX,
					Targets: targets,
				})
			}
		}

		// 3. Service / Controller @Autowired / @Resource -> Mapper interface.
		for _, inj := range jt.Injections {
			targetMapper := store.ResolveMapperForType(inj.FieldTypeFQN, inj.FieldType)
			if targetMapper == nil {
				continue
			}
			markers = append(markers, pluginapi.GutterMarker{
				ID:      fmt.Sprintf("inject:%s.%s:%d", jt.FQN, inj.FieldName, inj.Line),
				Line:    inj.Line,
				IconSVG: mapperSVG,
				Tooltip: msg.GutterJumpToMapper(targetMapper.Name),
				Group:   GutterGroupMybatisX,
				Targets: []pluginapi.EditorLocation{
					{
						Path:   targetMapper.FilePath,
						Line:   targetMapper.NameRange.Start.Line,
						Column: targetMapper.NameRange.Start.Column,
						Label:  targetMapper.Name,
						Detail: targetMapper.FQN,
					},
				},
			})
		}
	}
	return markers
}

func xmlGutterMarkers(store *index.Store, relPath, stmtSVG string, msg i18n.Messages) []pluginapi.GutterMarker {
	xm := store.XMLMapper(relPath)
	if xm == nil || !xm.IsMapper || xm.Namespace == "" {
		return nil
	}
	mapper := store.MapperByFQN(xm.Namespace)
	if mapper == nil {
		return nil
	}
	var markers []pluginapi.GutterMarker
	markers = append(markers, pluginapi.GutterMarker{
		ID:      "xml-mapper:" + xm.Namespace,
		Line:    xm.MapperTagRange.Start.Line,
		IconSVG: stmtSVG,
		Tooltip: msg.GutterJumpToJava(mapper.Name),
		Group:   GutterGroupMybatisX,
		Targets: []pluginapi.EditorLocation{
			{
				Path:   mapper.FilePath,
				Line:   mapper.NameRange.Start.Line,
				Column: mapper.NameRange.Start.Column,
				Label:  mapper.Name,
				Detail: mapper.FQN,
			},
		},
	})

	for _, st := range xm.Statements {
		if st.ID == "" {
			continue
		}
		_, method := store.MethodForStatement(xm.Namespace, st.ID)
		if method == nil {
			continue
		}
		markers = append(markers, pluginapi.GutterMarker{
			ID:      fmt.Sprintf("xml-stmt:%s:%d", st.ID, st.TagRange.Start.Line),
			Line:    st.TagRange.Start.Line,
			IconSVG: stmtSVG,
			Tooltip: msg.GutterJumpToJava(mapper.Name + "." + method.Name + "()"),
			Group:   GutterGroupMybatisX,
			Targets: []pluginapi.EditorLocation{
				{
					Path:   mapper.FilePath,
					Line:   method.NameRange.Start.Line,
					Column: method.NameRange.Start.Column,
					Label:  mapper.Name + "." + method.Name + "()",
					Detail: mapper.FilePath,
				},
			},
		})
	}
	return markers
}

// Definition resolves Cmd+Click / Cmd+B bidirectional navigation across Java/Kotlin and Mapper XML.
func Definition(store *index.Store, req pluginapi.DefinitionProviderRequest) pluginapi.DefinitionProviderResponse {
	norm := index.NormalizePath(req.Path)
	lower := strings.ToLower(norm)
	if strings.HasSuffix(lower, ".xml") || req.LanguageID == "xml" {
		return xmlDefinition(store, norm, req)
	}
	if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") || req.LanguageID == "java" || req.LanguageID == "kotlin" {
		return javaDefinition(store, norm, req)
	}
	return pluginapi.DefinitionProviderResponse{}
}

func javaDefinition(store *index.Store, normPath string, req pluginapi.DefinitionProviderRequest) pluginapi.DefinitionProviderResponse {
	jf := store.JavaFile(normPath)
	if req.Text != "" {
		jf = javaparser.Parse(normPath, req.Text)
	}
	if jf == nil {
		return pluginapi.DefinitionProviderResponse{}
	}

	for _, jt := range jf.Types {
		// Mapper interface name -> XML <mapper>.
		if jt.NameRange.Contains(req.Line, req.Column) && store.IsMapper(jt.FQN) {
			xmls := store.XMLsForNamespace(jt.FQN)
			if len(xmls) > 0 {
				sr := jt.NameRange.ToEditorRange()
				locs := make([]pluginapi.EditorLocation, 0, len(xmls))
				for _, xm := range xmls {
					locs = append(locs, pluginapi.EditorLocation{
						Path:   xm.FilePath,
						Line:   xm.MapperTagRange.Start.Line,
						Column: xm.MapperTagRange.Start.Column,
						Label:  path.Base(xm.FilePath),
						Detail: xm.FilePath,
					})
				}
				return pluginapi.DefinitionProviderResponse{Handled: true, SourceRange: &sr, Locations: locs}
			}
		}

		// Mapper method name -> XML statements.
		if store.IsMapper(jt.FQN) {
			for _, m := range jt.Methods {
				if m.NameRange.Contains(req.Line, req.Column) {
					matches := store.StatementsForMethod(jt.FQN, m.Name)
					if len(matches) > 0 {
						sr := m.NameRange.ToEditorRange()
						locs := make([]pluginapi.EditorLocation, 0, len(matches))
						for _, match := range matches {
							locs = append(locs, pluginapi.EditorLocation{
								Path:   match.XML.FilePath,
								Line:   match.Stmt.IDRange.Start.Line,
								Column: match.Stmt.IDRange.Start.Column,
								Label:  fmt.Sprintf("<%s id=%q> (%s)", match.Stmt.Tag, match.Stmt.ID, path.Base(match.XML.FilePath)),
								Detail: match.XML.FilePath,
							})
						}
						return pluginapi.DefinitionProviderResponse{Handled: true, SourceRange: &sr, Locations: locs}
					}
				}
			}
		}

		// Service @Autowired/@Resource field -> Mapper interface.
		for _, inj := range jt.Injections {
			if inj.Range.Contains(req.Line, req.Column) {
				if mapper := store.ResolveMapperForType(inj.FieldTypeFQN, inj.FieldType); mapper != nil {
					sr := inj.Range.ToEditorRange()
					return pluginapi.DefinitionProviderResponse{
						Handled:     true,
						SourceRange: &sr,
						Locations: []pluginapi.EditorLocation{
							{
								Path:   mapper.FilePath,
								Line:   mapper.NameRange.Start.Line,
								Column: mapper.NameRange.Start.Column,
								Label:  mapper.Name,
								Detail: mapper.FQN,
							},
						},
					}
				}
			}
		}
	}
	return pluginapi.DefinitionProviderResponse{}
}

func xmlDefinition(store *index.Store, normPath string, req pluginapi.DefinitionProviderRequest) pluginapi.DefinitionProviderResponse {
	xm := store.XMLMapper(normPath)
	xmlText := req.Text
	if xmlText != "" {
		xm = xmlparser.Parse(normPath, xmlText)
	} else if text, ok := store.ReadFileText(normPath); ok && text != "" {
		xmlText = text
		xm = xmlparser.Parse(normPath, xmlText)
	}
	if xm == nil || !xm.IsMapper {
		return pluginapi.DefinitionProviderResponse{}
	}

	// 1. namespace="..." -> Mapper interface
	if xm.Namespace != "" && xm.NamespaceRange.Contains(req.Line, req.Column) {
		if mapper := store.MapperByFQN(xm.Namespace); mapper != nil {
			sr := xm.NamespaceRange.ToEditorRange()
			return pluginapi.DefinitionProviderResponse{
				Handled:     true,
				SourceRange: &sr,
				Locations: []pluginapi.EditorLocation{
					{
						Path:   mapper.FilePath,
						Line:   mapper.NameRange.Start.Line,
						Column: mapper.NameRange.Start.Column,
						Label:  mapper.Name,
						Detail: mapper.FQN,
					},
				},
			}
		}
	}

	// 2. <include refid="..."/> -> <sql id="...">
	for _, inc := range xm.Includes {
		if inc.RefIDRange.Contains(req.Line, req.Column) {
			if loc, ok := findSQLFragmentLocation(store, xm, inc.RefID); ok {
				sr := inc.RefIDRange.ToEditorRange()
				return pluginapi.DefinitionProviderResponse{
					Handled:     true,
					SourceRange: &sr,
					Locations:   []pluginapi.EditorLocation{loc},
				}
			}
		}
	}

	// 3. <resultMap type="..."> and <result property="...">
	for _, rm := range xm.ResultMaps {
		if rm.Type != "" && rm.TypeRange.Contains(req.Line, req.Column) {
			if jt, _, ok := store.ResolveTypeOrAlias(rm.Type); ok && jt != nil {
				sr := rm.TypeRange.ToEditorRange()
				return singleTypeDef(sr, jt)
			}
		}
		for _, prop := range rm.Properties {
			if prop.Property != "" && prop.PropertyRange.Contains(req.Line, req.Column) {
				if jt, _, ok := store.ResolveTypeOrAlias(rm.Type); ok && jt != nil {
					parts := strings.Split(prop.Property, ".")
					ownerType := jt
					if len(parts) > 1 {
						ownerType, _ = store.ResolveFieldPath(jt, parts[:len(parts)-1])
					}
					if ownerType != nil {
						if _, f := store.ResolveFieldPath(ownerType, []string{parts[len(parts)-1]}); f != nil {
							sr := prop.PropertyRange.ToEditorRange()
							return singleFieldDef(sr, ownerType, f)
						}
					}
				}
			}
			if prop.JavaType != "" && prop.JavaTypeRange.Contains(req.Line, req.Column) {
				if jt, _, ok := store.ResolveTypeOrAlias(prop.JavaType); ok && jt != nil {
					sr := prop.JavaTypeRange.ToEditorRange()
					return singleTypeDef(sr, jt)
				}
			}
		}
	}

	// 4. Statements: id, resultMap, resultType, parameterType, ofType/javaType, #{...}, <if test="...">
	for _, st := range xm.Statements {
		if st.ID != "" && st.IDRange.Contains(req.Line, req.Column) {
			if mapper, method := store.MethodForStatement(xm.Namespace, st.ID); mapper != nil && method != nil {
				sr := st.IDRange.ToEditorRange()
				return pluginapi.DefinitionProviderResponse{
					Handled:     true,
					SourceRange: &sr,
					Locations: []pluginapi.EditorLocation{
						{
							Path:   mapper.FilePath,
							Line:   method.NameRange.Start.Line,
							Column: method.NameRange.Start.Column,
							Label:  mapper.Name + "." + method.Name + "()",
							Detail: mapper.FilePath,
						},
					},
				}
			}
		}
		if st.ResultMap != "" && st.ResultMapRange.Contains(req.Line, req.Column) {
			if loc, ok := findResultMapLocation(store, xm, st.ResultMap); ok {
				sr := st.ResultMapRange.ToEditorRange()
				return pluginapi.DefinitionProviderResponse{
					Handled:     true,
					SourceRange: &sr,
					Locations:   []pluginapi.EditorLocation{loc},
				}
			}
		}
		if st.ResultType != "" && st.ResultTypeRange.Contains(req.Line, req.Column) {
			if jt, _, ok := store.ResolveTypeOrAlias(st.ResultType); ok && jt != nil {
				sr := st.ResultTypeRange.ToEditorRange()
				return singleTypeDef(sr, jt)
			}
		}
		if st.ParameterType != "" && st.ParameterTypeRange.Contains(req.Line, req.Column) {
			if jt, _, ok := store.ResolveTypeOrAlias(st.ParameterType); ok && jt != nil {
				sr := st.ParameterTypeRange.ToEditorRange()
				return singleTypeDef(sr, jt)
			}
		}
		for _, ref := range append(append([]model.XMLAttr{}, st.OfTypeRefs...), st.JavaTypeRefs...) {
			if ref.Value != "" && ref.ValueRange.Contains(req.Line, req.Column) {
				if jt, _, ok := store.ResolveTypeOrAlias(ref.Value); ok && jt != nil {
					sr := ref.ValueRange.ToEditorRange()
					return singleTypeDef(sr, jt)
				}
			}
		}

		// #{param.prop} / ${param.prop} -> Java parameter or Entity field.
		for _, ph := range st.Placeholders {
			if !ph.FullRange.Contains(req.Line, req.Column) {
				continue
			}
			if resp := resolveExpressionDef(store, xm.Namespace, st.ID, ph.Root, ph.RootRange, ph.Props, ph.PropRanges, req.Line, req.Column); resp.Handled {
				return resp
			}
		}

		// <if test="..."> / <when test="..."> -> Java parameter or Entity field.
		for _, ognl := range st.OgnlTests {
			if !ognl.ExprRange.Contains(req.Line, req.Column) {
				continue
			}
			var rootRange model.Range
			var propRanges []model.Range
			var parts []string
			if xmlText != "" {
				li := model.NewLineIndex(xmlText)
				cursorOff := li.PosToOffset(req.Line, req.Column)
				relOff := cursorOff - ognl.StartOffset
				if relOff < 0 || relOff > len(ognl.Expr) {
					continue
				}
				tok, tokStart, _ := extractDottedIdentAt(ognl.Expr, relOff)
				if tok == "" {
					continue
				}
				parts = strings.Split(tok, ".")
				rootStart := ognl.StartOffset + tokStart
				rootRange = li.RangeFromOffsets(rootStart, rootStart+len(parts[0]))
				off := rootStart + len(parts[0]) + 1
				for _, p := range parts[1:] {
					propRanges = append(propRanges, li.RangeFromOffsets(off, off+len(p)))
					off += len(p) + 1
				}
			} else {
				// Fallback when full XML text is unavailable: compute offsets within ognl.Expr anchored at ognl.ExprRange.Start.
				exprLI := model.NewLineIndex(ognl.Expr)
				relLine := req.Line - ognl.ExprRange.Start.Line
				relCol := req.Column
				if relLine == 0 {
					relCol -= ognl.ExprRange.Start.Column
				}
				relOff := exprLI.PosToOffset(relLine, relCol)
				tok, tokStart, _ := extractDottedIdentAt(ognl.Expr, relOff)
				if tok == "" {
					continue
				}
				shiftPos := func(p model.Position) model.Position {
					if p.Line == 0 {
						return model.Position{Line: ognl.ExprRange.Start.Line, Column: ognl.ExprRange.Start.Column + p.Column}
					}
					return model.Position{Line: ognl.ExprRange.Start.Line + p.Line, Column: p.Column}
				}
				shiftRange := func(s, e int) model.Range {
					r := exprLI.RangeFromOffsets(s, e)
					return model.Range{Start: shiftPos(r.Start), End: shiftPos(r.End)}
				}
				parts = strings.Split(tok, ".")
				rootRange = shiftRange(tokStart, tokStart+len(parts[0]))
				off := tokStart + len(parts[0]) + 1
				for _, p := range parts[1:] {
					propRanges = append(propRanges, shiftRange(off, off+len(p)))
					off += len(p) + 1
				}
			}
			if resp := resolveExpressionDef(store, xm.Namespace, st.ID, parts[0], rootRange, parts[1:], propRanges, req.Line, req.Column); resp.Handled {
				return resp
			}
		}
	}

	return pluginapi.DefinitionProviderResponse{}
}

func resolveExpressionDef(
	store *index.Store,
	namespace, stmtID, root string,
	rootRange model.Range,
	props []string,
	propRanges []model.Range,
	line, col int,
) pluginapi.DefinitionProviderResponse {
	mapper, method := store.MethodForStatement(namespace, stmtID)
	if mapper == nil || method == nil || root == "" {
		return pluginapi.DefinitionProviderResponse{}
	}

	// Match parameter by @Param alias or Java parameter name.
	var matchedParam *model.JavaParam
	for i := range method.Params {
		p := &method.Params[i]
		if p.EffectiveName() == root || p.Name == root {
			matchedParam = p
			break
		}
	}

	if matchedParam != nil {
		// Cursor on root segment -> jump to parameter declaration.
		if len(props) == 0 || rootRange.Contains(line, col) {
			sr := rootRange.ToEditorRange()
			return pluginapi.DefinitionProviderResponse{
				Handled:     true,
				SourceRange: &sr,
				Locations: []pluginapi.EditorLocation{
					{
						Path:   mapper.FilePath,
						Line:   matchedParam.NameRange.Start.Line,
						Column: matchedParam.NameRange.Start.Column,
						Label:  matchedParam.Name,
						Detail: matchedParam.TypeName,
					},
				},
			}
		}
		// Cursor on nested property segment -> walk entity fields.
		rootType := store.ResolveParamType(*matchedParam, mapper)
		if rootType != nil {
			depth := len(props)
			targetRange := propRanges[len(propRanges)-1]
			for idx, pr := range propRanges {
				if pr.Contains(line, col) {
					depth = idx + 1
					targetRange = pr
					break
				}
			}
			ownerType := rootType
			if depth > 1 {
				ownerType, _ = store.ResolveFieldPath(rootType, props[:depth-1])
			}
			if ownerType != nil {
				if _, f := store.ResolveFieldPath(ownerType, []string{props[depth-1]}); f != nil {
					sr := targetRange.ToEditorRange()
					return singleFieldDef(sr, ownerType, f)
				}
			}
		}
		return pluginapi.DefinitionProviderResponse{}
	}

	// Single-entity parameter without @Param: root itself may be a field on the single entity parameter.
	if len(method.Params) == 1 && !method.Params[0].HasParamAnnotation {
		if rootType := store.ResolveParamType(method.Params[0], mapper); rootType != nil {
			fullPath := append([]string{root}, props...)
			allRanges := append([]model.Range{rootRange}, propRanges...)
			depth := len(fullPath)
			targetRange := allRanges[len(allRanges)-1]
			for idx, r := range allRanges {
				if r.Contains(line, col) {
					depth = idx + 1
					targetRange = r
					break
				}
			}
			ownerType := rootType
			if depth > 1 {
				ownerType, _ = store.ResolveFieldPath(rootType, fullPath[:depth-1])
			}
			if ownerType != nil {
				if _, f := store.ResolveFieldPath(ownerType, []string{fullPath[depth-1]}); f != nil {
					sr := targetRange.ToEditorRange()
					return singleFieldDef(sr, ownerType, f)
				}
			}
		}
	}

	return pluginapi.DefinitionProviderResponse{}
}

// JumpBetweenMapperAndXML resolves the navigation targets for the Jump Between Mapper and XML action.
func JumpBetweenMapperAndXML(store *index.Store, doc *pluginapi.EditorDocumentSnapshot, settings model.Settings) (string, []pluginapi.EditorLocation) {
	if doc == nil || doc.Path == "" {
		return "", nil
	}
	msg := i18n.New(settings.Locale)
	norm := index.NormalizePath(doc.Path)
	lower := strings.ToLower(norm)

	if strings.HasSuffix(lower, ".xml") {
		xm := xmlparser.Parse(norm, doc.Text)
		if !xm.IsMapper || xm.Namespace == "" {
			return "", nil
		}
		li := model.NewLineIndex(doc.Text)
		off := li.PosToOffset(doc.Caret.Line, doc.Caret.Column)
		for _, st := range xm.Statements {
			if off >= st.StartOffset && off <= st.EndOffset && st.ID != "" {
				if mapper, method := store.MethodForStatement(xm.Namespace, st.ID); mapper != nil && method != nil {
					return msg.ChooserTitleMapper(), []pluginapi.EditorLocation{
						{
							Path:   mapper.FilePath,
							Line:   method.NameRange.Start.Line,
							Column: method.NameRange.Start.Column,
							Label:  mapper.Name + "." + method.Name + "()",
							Detail: mapper.FilePath,
						},
					}
				}
			}
		}
		if mapper := store.MapperByFQN(xm.Namespace); mapper != nil {
			return msg.ChooserTitleMapper(), []pluginapi.EditorLocation{
				{
					Path:   mapper.FilePath,
					Line:   mapper.NameRange.Start.Line,
					Column: mapper.NameRange.Start.Column,
					Label:  mapper.Name,
					Detail: mapper.FQN,
				},
			}
		}
		return "", nil
	}

	if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") {
		jf := javaparser.Parse(norm, doc.Text)
		for _, jt := range jf.Types {
			if !store.IsMapper(jt.FQN) {
				continue
			}
			// If caret is inside a specific method, jump to its XML statement(s).
			for _, m := range jt.Methods {
				if m.DeclRange.Contains(doc.Caret.Line, doc.Caret.Column) {
					matches := store.StatementsForMethod(jt.FQN, m.Name)
					if len(matches) > 0 {
						locs := make([]pluginapi.EditorLocation, 0, len(matches))
						for _, match := range matches {
							locs = append(locs, pluginapi.EditorLocation{
								Path:   match.XML.FilePath,
								Line:   match.Stmt.TagRange.Start.Line,
								Column: match.Stmt.TagRange.Start.Column,
								Label:  fmt.Sprintf("<%s id=%q> (%s)", match.Stmt.Tag, match.Stmt.ID, path.Base(match.XML.FilePath)),
								Detail: match.XML.FilePath,
							})
						}
						return msg.ChooserTitleXML(), locs
					}
				}
			}
			// Otherwise jump to the Mapper XML <mapper> tag(s).
			xmls := store.XMLsForNamespace(jt.FQN)
			if len(xmls) > 0 {
				locs := make([]pluginapi.EditorLocation, 0, len(xmls))
				for _, xm := range xmls {
					locs = append(locs, pluginapi.EditorLocation{
						Path:   xm.FilePath,
						Line:   xm.MapperTagRange.Start.Line,
						Column: xm.MapperTagRange.Start.Column,
						Label:  path.Base(xm.FilePath),
						Detail: xm.FilePath,
					})
				}
				return msg.ChooserTitleXML(), locs
			}
		}
	}
	return "", nil
}

func findSQLFragmentLocation(store *index.Store, cur *model.XMLMapper, refID string) (pluginapi.EditorLocation, bool) {
	// Check local file first, then qualified namespace.id, then sibling XMLs for same namespace.
	for _, frag := range cur.SQLFragments {
		if frag.ID == refID {
			return pluginapi.EditorLocation{
				Path:   cur.FilePath,
				Line:   frag.IDRange.Start.Line,
				Column: frag.IDRange.Start.Column,
				Label:  fmt.Sprintf("<sql id=%q>", frag.ID),
				Detail: cur.FilePath,
			}, true
		}
	}
	if dot := strings.LastIndexByte(refID, '.'); dot > 0 {
		ns := refID[:dot]
		id := refID[dot+1:]
		for _, xm := range store.XMLsForNamespace(ns) {
			for _, frag := range xm.SQLFragments {
				if frag.ID == id {
					return pluginapi.EditorLocation{
						Path:   xm.FilePath,
						Line:   frag.IDRange.Start.Line,
						Column: frag.IDRange.Start.Column,
						Label:  fmt.Sprintf("<sql id=%q>", frag.ID),
						Detail: xm.FilePath,
					}, true
				}
			}
		}
	}
	for _, xm := range store.XMLsForNamespace(cur.Namespace) {
		for _, frag := range xm.SQLFragments {
			if frag.ID == refID {
				return pluginapi.EditorLocation{
					Path:   xm.FilePath,
					Line:   frag.IDRange.Start.Line,
					Column: frag.IDRange.Start.Column,
					Label:  fmt.Sprintf("<sql id=%q>", frag.ID),
					Detail: xm.FilePath,
				}, true
			}
		}
	}
	return pluginapi.EditorLocation{}, false
}

func findResultMapLocation(store *index.Store, cur *model.XMLMapper, rmID string) (pluginapi.EditorLocation, bool) {
	for _, rm := range cur.ResultMaps {
		if rm.ID == rmID {
			return pluginapi.EditorLocation{
				Path:   cur.FilePath,
				Line:   rm.IDRange.Start.Line,
				Column: rm.IDRange.Start.Column,
				Label:  fmt.Sprintf("<resultMap id=%q>", rm.ID),
				Detail: cur.FilePath,
			}, true
		}
	}
	if dot := strings.LastIndexByte(rmID, '.'); dot > 0 {
		ns := rmID[:dot]
		id := rmID[dot+1:]
		for _, xm := range store.XMLsForNamespace(ns) {
			for _, rm := range xm.ResultMaps {
				if rm.ID == id {
					return pluginapi.EditorLocation{
						Path:   xm.FilePath,
						Line:   rm.IDRange.Start.Line,
						Column: rm.IDRange.Start.Column,
						Label:  fmt.Sprintf("<resultMap id=%q>", rm.ID),
						Detail: xm.FilePath,
					}, true
				}
			}
		}
	}
	for _, xm := range store.XMLsForNamespace(cur.Namespace) {
		for _, rm := range xm.ResultMaps {
			if rm.ID == rmID {
				return pluginapi.EditorLocation{
					Path:   xm.FilePath,
					Line:   rm.IDRange.Start.Line,
					Column: rm.IDRange.Start.Column,
					Label:  fmt.Sprintf("<resultMap id=%q>", rm.ID),
					Detail: xm.FilePath,
				}, true
			}
		}
	}
	return pluginapi.EditorLocation{}, false
}

func singleTypeDef(sr pluginapi.EditorRange, jt *model.JavaType) pluginapi.DefinitionProviderResponse {
	return pluginapi.DefinitionProviderResponse{
		Handled:     true,
		SourceRange: &sr,
		Locations: []pluginapi.EditorLocation{
			{
				Path:   jt.FilePath,
				Line:   jt.NameRange.Start.Line,
				Column: jt.NameRange.Start.Column,
				Label:  jt.Name,
				Detail: jt.FQN,
			},
		},
	}
}

func singleFieldDef(sr pluginapi.EditorRange, owner *model.JavaType, f *model.JavaField) pluginapi.DefinitionProviderResponse {
	return pluginapi.DefinitionProviderResponse{
		Handled:     true,
		SourceRange: &sr,
		Locations: []pluginapi.EditorLocation{
			{
				Path:   owner.FilePath,
				Line:   f.NameRange.Start.Line,
				Column: f.NameRange.Start.Column,
				Label:  owner.Name + "." + f.Name,
				Detail: f.TypeName,
			},
		},
	}
}

func extractDottedIdentAt(expr string, off int) (string, int, int) {
	if off < 0 || off > len(expr) {
		return "", 0, 0
	}
	isIdentOrDot := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.'
	}
	// Align off to a valid UTF-8 rune boundary if it landed mid-rune.
	for off > 0 && off < len(expr) && !utf8.RuneStart(expr[off]) {
		off--
	}
	start := off
	for start > 0 {
		r, sz := utf8.DecodeLastRuneInString(expr[:start])
		if sz == 0 || !isIdentOrDot(r) {
			break
		}
		start -= sz
	}
	end := off
	for end < len(expr) {
		r, sz := utf8.DecodeRuneInString(expr[end:])
		if sz == 0 || !isIdentOrDot(r) {
			break
		}
		end += sz
	}
	raw := expr[start:end]
	leadTrim := len(raw) - len(strings.TrimLeft(raw, "."))
	tok := strings.Trim(raw, ".")
	if tok == "" {
		return "", 0, 0
	}
	return tok, start + leadTrim, start + leadTrim + len(tok)
}
