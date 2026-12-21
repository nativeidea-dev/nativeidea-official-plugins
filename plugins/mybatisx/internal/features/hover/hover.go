package hover

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
)

// Hover handles nativeidea.languages.v1 registerHoverProvider for Mapper XML and Java/Kotlin Mapper files.
func Hover(store *index.Store, req pluginapi.HoverProviderRequest) pluginapi.HoverProviderResponse {
	norm := index.NormalizePath(req.Path)
	lower := strings.ToLower(norm)
	if strings.HasSuffix(lower, ".xml") || req.LanguageID == "xml" {
		return hoverXML(store, norm, req)
	}
	if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") ||
		req.LanguageID == "java" || req.LanguageID == "kotlin" {
		return hoverJava(store, norm, req)
	}
	return pluginapi.HoverProviderResponse{}
}

func hoverXML(store *index.Store, normPath string, req pluginapi.HoverProviderRequest) pluginapi.HoverProviderResponse {
	xm := store.XMLMapper(normPath)
	if req.Text != "" {
		xm = xmlparser.Parse(normPath, req.Text)
	}
	if xm == nil || !xm.IsMapper {
		return pluginapi.HoverProviderResponse{}
	}

	// 1. namespace="..."
	if xm.Namespace != "" && xm.NamespaceRange.Contains(req.Line, req.Column) {
		mapper := store.MapperByFQN(xm.Namespace)
		var b strings.Builder
		b.WriteString(fmt.Sprintf("**MyBatis Mapper Namespace** `%s`\n", xm.Namespace))
		if mapper != nil {
			b.WriteString(fmt.Sprintf("- Interface: `%s` (`%s`)\n", mapper.Name, mapper.FilePath))
			if entity := store.ResolveEntityForMapper(mapper); entity != nil {
				b.WriteString(fmt.Sprintf("- Entity: `%s`", entity.FQN))
				if entity.TableName != "" {
					b.WriteString(fmt.Sprintf(" (`@TableName(%q)`)", entity.TableName))
				}
				b.WriteByte('\n')
			}
		}
		b.WriteString(fmt.Sprintf("- Statements in file: %d", len(xm.Statements)))
		r := xm.NamespaceRange.ToEditorRange()
		return pluginapi.HoverProviderResponse{Handled: true, Markdown: b.String(), Range: &r}
	}

	// 2. <include refid="..."/>
	for _, inc := range xm.Includes {
		if inc.RefID != "" && inc.RefIDRange.Contains(req.Line, req.Column) {
			targetXML, frag := store.FindSQLFragment(xm, inc.RefID)
			if frag != nil && targetXML != nil {
				var b strings.Builder
				b.WriteString(fmt.Sprintf("**MyBatis `<sql>` Fragment** `%s`\n", frag.ID))
				b.WriteString(fmt.Sprintf("- File: `%s` (line %d)\n", targetXML.FilePath, frag.TagRange.Start.Line+1))
				if snippet := extractInnerSnippet(targetXML.Text, frag.InnerStart, frag.InnerEnd, 320); snippet != "" {
					b.WriteString("\n" + mdCodeFence("sql", snippet))
				}
				r := inc.RefIDRange.ToEditorRange()
				return pluginapi.HoverProviderResponse{Handled: true, Markdown: b.String(), Range: &r}
			}
		}
	}

	// 3. <resultMap type="...">
	for _, rm := range xm.ResultMaps {
		if rm.Type != "" && rm.TypeRange.Contains(req.Line, req.Column) {
			if resp := hoverTypeOrAlias(store, rm.Type, rm.TypeRange); resp.Handled {
				return resp
			}
		}
	}

	// 4. Statements: id, resultMap, resultType, parameterType, ofType/javaType, #{...}/${...}
	for _, st := range xm.Statements {
		if st.ID != "" && st.IDRange.Contains(req.Line, req.Column) {
			mapper, method := store.MethodForStatement(xm.Namespace, st.ID)
			if mapper != nil && method != nil {
				var b strings.Builder
				b.WriteString(fmt.Sprintf("**Mapper Method** `%s.%s`\n", mapper.Name, method.Name))
				b.WriteString(mdCodeFence(mapper.Language, formatMethodSignature(method)) + "\n")
				b.WriteString(fmt.Sprintf("- File: `%s` (line %d)", mapper.FilePath, method.NameRange.Start.Line+1))
				r := st.IDRange.ToEditorRange()
				return pluginapi.HoverProviderResponse{Handled: true, Markdown: b.String(), Range: &r}
			}
		}

		if st.ResultMap != "" && st.ResultMapRange.Contains(req.Line, req.Column) {
			targetXML, rm := store.FindResultMap(xm, st.ResultMap)
			if rm != nil && targetXML != nil {
				var b strings.Builder
				b.WriteString(fmt.Sprintf("**MyBatis `<resultMap>`** `%s`\n", rm.ID))
				if rm.Type != "" {
					_, fqn, ok := store.ResolveTypeOrAlias(rm.Type)
					if ok && fqn != "" && fqn != rm.Type {
						b.WriteString(fmt.Sprintf("- Type: `%s` -> `%s`\n", rm.Type, fqn))
					} else {
						b.WriteString(fmt.Sprintf("- Type: `%s`\n", rm.Type))
					}
				}
				b.WriteString(fmt.Sprintf("- File: `%s` (line %d)\n", targetXML.FilePath, rm.TagRange.Start.Line+1))
				if len(rm.Properties) > 0 {
					b.WriteString("- Mappings:\n")
					limit := min(len(rm.Properties), 10)
					for _, p := range rm.Properties[:limit] {
						b.WriteString(fmt.Sprintf("  - `%s` -> `%s`", p.Column, p.Property))
						if p.JdbcType != "" {
							b.WriteString(fmt.Sprintf(" (`%s`)", p.JdbcType))
						}
						b.WriteByte('\n')
					}
					if len(rm.Properties) > limit {
						b.WriteString(fmt.Sprintf("  - ... (+%d more)\n", len(rm.Properties)-limit))
					}
				}
				r := st.ResultMapRange.ToEditorRange()
				return pluginapi.HoverProviderResponse{Handled: true, Markdown: strings.TrimRight(b.String(), "\n"), Range: &r}
			}
		}

		if st.ResultType != "" && st.ResultTypeRange.Contains(req.Line, req.Column) {
			if resp := hoverTypeOrAlias(store, st.ResultType, st.ResultTypeRange); resp.Handled {
				return resp
			}
		}
		if st.ParameterType != "" && st.ParameterTypeRange.Contains(req.Line, req.Column) {
			if resp := hoverTypeOrAlias(store, st.ParameterType, st.ParameterTypeRange); resp.Handled {
				return resp
			}
		}
		for _, attr := range append(append([]model.XMLAttr{}, st.OfTypeRefs...), st.JavaTypeRefs...) {
			if attr.Value != "" && attr.ValueRange.Contains(req.Line, req.Column) {
				if resp := hoverTypeOrAlias(store, attr.Value, attr.ValueRange); resp.Handled {
					return resp
				}
			}
		}

		// #{param.prop} / ${param.prop}
		for _, ph := range st.Placeholders {
			if ph.FullRange.Contains(req.Line, req.Column) {
				if resp := hoverPlaceholder(store, xm, st, ph); resp.Handled {
					return resp
				}
			}
		}
	}

	return pluginapi.HoverProviderResponse{}
}

func hoverTypeOrAlias(store *index.Store, raw string, rng model.Range) pluginapi.HoverProviderResponse {
	jt, fqn, ok := store.ResolveTypeOrAlias(raw)
	if !ok {
		return pluginapi.HoverProviderResponse{}
	}
	var b strings.Builder
	if fqn != "" && !strings.EqualFold(fqn, raw) {
		b.WriteString(fmt.Sprintf("**MyBatis TypeAlias** `%s` -> `%s`\n", raw, fqn))
	} else {
		b.WriteString(fmt.Sprintf("**MyBatis Type** `%s`\n", fqn))
	}
	if jt != nil {
		b.WriteString(fmt.Sprintf("- File: `%s`\n", jt.FilePath))
		if jt.TableName != "" {
			b.WriteString(fmt.Sprintf("- `@TableName`: `%s`\n", jt.TableName))
		}
		if len(jt.Fields) > 0 {
			b.WriteString("- Fields:\n")
			shown := 0
			for _, f := range jt.Fields {
				if !f.Exist {
					continue
				}
				col := f.ColumnName
				if col == "" {
					col = model.CamelToSnake(f.Name)
				}
				b.WriteString(fmt.Sprintf("  - `%s`: `%s` (column `%s`)\n", f.Name, f.TypeName, col))
				shown++
				if shown >= 8 {
					break
				}
			}
		}
	}
	r := rng.ToEditorRange()
	return pluginapi.HoverProviderResponse{Handled: true, Markdown: strings.TrimRight(b.String(), "\n"), Range: &r}
}

func hoverPlaceholder(store *index.Store, xm *model.XMLMapper, st *model.XMLStatement, ph model.XMLPlaceholder) pluginapi.HoverProviderResponse {
	mapper, method := store.MethodForStatement(xm.Namespace, st.ID)
	if mapper == nil || method == nil || ph.Root == "" {
		return pluginapi.HoverProviderResponse{}
	}

	var b strings.Builder
	prefix := ph.Kind + "{" + ph.Expr + "}"
	b.WriteString(fmt.Sprintf("**MyBatis Parameter** %s\n", mdInlineCode(prefix)))

	resolved := false

	// 1. Check lexical <foreach item/index> and <bind> variables in scope first so they are never
	// shadowed or skipped when the Mapper method has a single unannotated parameter.
	for _, fe := range st.ForeachBlocks {
		if ph.StartOffset >= fe.OpenOffset && ph.StartOffset <= fe.CloseOffset {
			if fe.Item != "" && fe.Item == ph.Root {
				b.WriteString(fmt.Sprintf("- `<foreach>` item of %s\n", mdInlineCode(fe.Collection)))
				resolved = true
				break
			}
			if fe.Index != "" && fe.Index == ph.Root {
				b.WriteString(fmt.Sprintf("- `<foreach>` index of %s\n", mdInlineCode(fe.Collection)))
				resolved = true
				break
			}
		}
	}
	if !resolved {
		for _, bind := range st.BindVars {
			if bind.Offset <= ph.StartOffset && bind.Name != "" && bind.Name == ph.Root {
				b.WriteString(fmt.Sprintf("- `<bind>` variable = %s\n", mdInlineCode(bind.Value)))
				resolved = true
				break
			}
		}
	}

	// 2. Match explicit method parameters by @Param alias or Java/Kotlin parameter name.
	if !resolved {
		var matchedParam *model.JavaParam
		for i := range method.Params {
			p := &method.Params[i]
			if p.EffectiveName() == ph.Root || p.Name == ph.Root {
				matchedParam = p
				break
			}
		}
		if matchedParam != nil {
			if len(ph.Props) == 0 {
				b.WriteString(fmt.Sprintf("- Parameter: %s", mdInlineCode(matchedParam.TypeName+" "+matchedParam.Name)))
				if matchedParam.HasParamAnnotation {
					b.WriteString(fmt.Sprintf(" (`@Param(%q)`)", matchedParam.EffectiveName()))
				}
				b.WriteByte('\n')
				resolved = true
			} else if rootType := store.ResolveParamType(*matchedParam, mapper); rootType != nil {
				ownerType := rootType
				if len(ph.Props) > 1 {
					ownerType, _ = store.ResolveFieldPath(rootType, ph.Props[:len(ph.Props)-1])
				}
				if ownerType != nil {
					if _, field := store.ResolveFieldPath(ownerType, []string{ph.Props[len(ph.Props)-1]}); field != nil {
						writeFieldHoverDetails(&b, ownerType, field)
						resolved = true
					}
				}
			}
		}
	}

	// 3. Single unannotated entity parameter: ph.Root may be a direct field on that entity.
	if !resolved && len(method.Params) == 1 && !method.Params[0].HasParamAnnotation {
		if rootType := store.ResolveParamType(method.Params[0], mapper); rootType != nil {
			fullPath := append([]string{ph.Root}, ph.Props...)
			ownerType := rootType
			if len(fullPath) > 1 {
				ownerType, _ = store.ResolveFieldPath(rootType, fullPath[:len(fullPath)-1])
			}
			if ownerType != nil {
				if _, field := store.ResolveFieldPath(ownerType, []string{fullPath[len(fullPath)-1]}); field != nil {
					writeFieldHoverDetails(&b, ownerType, field)
					resolved = true
				}
			}
		}
	}

	if !resolved {
		return pluginapi.HoverProviderResponse{}
	}

	if len(ph.Attrs) > 0 {
		keys := make([]string, 0, len(ph.Attrs))
		for k := range ph.Attrs {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k, ph.Attrs[k]))
		}
		b.WriteString(fmt.Sprintf("- Attributes: `%s`\n", strings.Join(parts, ", ")))
	}

	r := ph.FullRange.ToEditorRange()
	return pluginapi.HoverProviderResponse{Handled: true, Markdown: strings.TrimRight(b.String(), "\n"), Range: &r}
}

func writeFieldHoverDetails(b *strings.Builder, owner *model.JavaType, field *model.JavaField) {
	b.WriteString(fmt.Sprintf("- Java Type: `%s` (`%s.%s`)\n", field.TypeName, owner.Name, field.Name))
	col := field.ColumnName
	colSrc := "camelCase fallback"
	if field.IsTableID {
		if col == "" {
			col = model.CamelToSnake(field.Name)
		}
		colSrc = "@TableId"
	} else if col != "" {
		colSrc = "@TableField"
	} else {
		col = model.CamelToSnake(field.Name)
	}
	b.WriteString(fmt.Sprintf("- Column: `%s` (%s)\n", col, colSrc))
}

func hoverJava(store *index.Store, normPath string, req pluginapi.HoverProviderRequest) pluginapi.HoverProviderResponse {
	jf := store.JavaFile(normPath)
	if req.Text != "" {
		jf = javaparser.Parse(normPath, req.Text)
	}
	if jf == nil {
		return pluginapi.HoverProviderResponse{}
	}

	for _, jt := range jf.Types {
		if store.IsMapper(jt.FQN) {
			// 1. Mapper interface name hover.
			if jt.NameRange.Contains(req.Line, req.Column) {
				xmls := store.XMLsForNamespace(jt.FQN)
				var b strings.Builder
				b.WriteString(fmt.Sprintf("**MyBatis Mapper** `%s`\n", jt.FQN))
				if entity := store.ResolveEntityForMapper(jt); entity != nil {
					b.WriteString(fmt.Sprintf("- Entity: `%s`", entity.FQN))
					if entity.TableName != "" {
						b.WriteString(fmt.Sprintf(" (table `%s`)", entity.TableName))
					}
					b.WriteByte('\n')
				}
				if len(xmls) > 0 {
					b.WriteString("- Bound Mapper XML:\n")
					for _, xm := range xmls {
						b.WriteString(fmt.Sprintf("  - `%s` (%d statements)\n", xm.FilePath, len(xm.Statements)))
					}
				}
				r := jt.NameRange.ToEditorRange()
				return pluginapi.HoverProviderResponse{Handled: true, Markdown: strings.TrimRight(b.String(), "\n"), Range: &r}
			}

			// 2. Mapper method name hover -> linked XML statement summary & SQL preview.
			for _, m := range jt.Methods {
				if m.NameRange.Contains(req.Line, req.Column) {
					matches := store.StatementsForMethod(jt.FQN, m.Name)
					if len(matches) == 0 {
						continue
					}
					var b strings.Builder
					b.WriteString(fmt.Sprintf("**MyBatis XML Statement** `%s`\n", m.Name))
					for _, match := range matches {
						b.WriteString(fmt.Sprintf("- `<%s id=%q>` in `%s` (line %d)",
							match.Stmt.Tag, match.Stmt.ID, path.Base(match.XML.FilePath), match.Stmt.TagRange.Start.Line+1))
						if match.Stmt.ResultType != "" {
							b.WriteString(fmt.Sprintf(" · `resultType=%q`", match.Stmt.ResultType))
						} else if match.Stmt.ResultMap != "" {
							b.WriteString(fmt.Sprintf(" · `resultMap=%q`", match.Stmt.ResultMap))
						}
						b.WriteByte('\n')
						if snippet := extractInnerSnippet(match.XML.Text, match.Stmt.InnerStart, match.Stmt.InnerEnd, 360); snippet != "" {
							b.WriteString("\n" + mdCodeFence("sql", snippet) + "\n")
						}
					}
					r := m.NameRange.ToEditorRange()
					return pluginapi.HoverProviderResponse{Handled: true, Markdown: strings.TrimRight(b.String(), "\n"), Range: &r}
				}
			}
		}

		// 3. Service @Autowired/@Resource Mapper field hover.
		for _, inj := range jt.Injections {
			if inj.Range.Contains(req.Line, req.Column) {
				if mapper := store.ResolveMapperForType(inj.FieldTypeFQN, inj.FieldType); mapper != nil {
					var b strings.Builder
					b.WriteString(fmt.Sprintf("**Injected MyBatis Mapper** `%s`\n", mapper.FQN))
					b.WriteString(fmt.Sprintf("- File: `%s`\n", mapper.FilePath))
					xmls := store.XMLsForNamespace(mapper.FQN)
					if len(xmls) > 0 {
						b.WriteString(fmt.Sprintf("- XML: `%s`\n", xmls[0].FilePath))
					}
					r := inj.Range.ToEditorRange()
					return pluginapi.HoverProviderResponse{Handled: true, Markdown: strings.TrimRight(b.String(), "\n"), Range: &r}
				}
			}
		}
	}

	return pluginapi.HoverProviderResponse{}
}

func formatMethodSignature(m *model.JavaMethod) string {
	params := make([]string, 0, len(m.Params))
	for _, p := range m.Params {
		if p.HasParamAnnotation {
			params = append(params, fmt.Sprintf(`@Param("%s") %s %s`, p.EffectiveName(), p.TypeName, p.Name))
		} else {
			params = append(params, fmt.Sprintf("%s %s", p.TypeName, p.Name))
		}
	}
	ret := m.ReturnType
	if ret == "" {
		ret = "void"
	}
	return fmt.Sprintf("%s %s(%s)", ret, m.Name, strings.Join(params, ", "))
}

func extractInnerSnippet(text string, start, end, maxRunes int) string {
	if start <= 0 || end <= start || end > len(text) {
		return ""
	}
	raw := strings.TrimSpace(text[start:end])
	if raw == "" {
		return ""
	}
	lines := strings.Split(raw, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	out := strings.Join(lines, "\n")
	runes := []rune(out)
	if len(runes) > maxRunes {
		if maxRunes <= 3 {
			return string(runes[:maxRunes])
		}
		out = string(runes[:maxRunes-3]) + "..."
	}
	return out
}

func mdInlineCode(s string) string {
	maxRun := maxBacktickRun(s)
	fence := strings.Repeat("`", maxRun+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		return fence + " " + s + " " + fence
	}
	return fence + s + fence
}

func mdCodeFence(lang, code string) string {
	fenceLen := maxBacktickRun(code) + 1
	if fenceLen < 3 {
		fenceLen = 3
	}
	fence := strings.Repeat("`", fenceLen)
	return fence + lang + "\n" + code + "\n" + fence
}

func maxBacktickRun(s string) int {
	best, cur := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			cur++
			if cur > best {
				best = cur
			}
		} else {
			cur = 0
		}
	}
	return best
}
