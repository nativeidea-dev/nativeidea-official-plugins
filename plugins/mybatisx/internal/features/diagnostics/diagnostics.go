package diagnostics

import (
	"html"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
)

const (
	DiagnosticSource = "MybatisX"

	CodeMissingStatement   = "mybatisx.missing_statement"
	CodeInvalidNamespace   = "mybatisx.invalid_namespace"
	CodeInvalidStatementID = "mybatisx.invalid_statement_id"
	CodeInvalidResultMap   = "mybatisx.invalid_result_map"
	CodeInvalidRefID       = "mybatisx.invalid_refid"
	CodeInvalidTypeAlias   = "mybatisx.invalid_type_alias"
	CodeOgnlTripleEquals   = "mybatisx.ognl_triple_equals"
	CodeOgnlAssignment     = "mybatisx.ognl_assignment"
	CodeOgnlEmpty          = "mybatisx.ognl_empty"
	CodeOgnlUnbalanced     = "mybatisx.ognl_unbalanced"
)

// AnalyzeFile computes all MybatisX semantic diagnostics for a Java/Kotlin or XML file.
func AnalyzeFile(store *index.Store, relPath string, settings model.Settings) []pluginapi.EditorDiagnostic {
	if !settings.EnableDiagnostics {
		return nil
	}
	norm := index.NormalizePath(relPath)
	lower := strings.ToLower(norm)
	if strings.HasSuffix(lower, ".xml") {
		return AnalyzeXML(store, norm, settings)
	}
	if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") {
		return AnalyzeJava(store, norm, settings)
	}
	return nil
}

// AnalyzeJava validates Java/Kotlin Mapper methods against XML statements while exempting
// MyBatis-Plus 2/3 BaseMapper inherited methods, annotation SQL, @*Provider, and default/static/private methods.
func AnalyzeJava(store *index.Store, relPath string, settings model.Settings) []pluginapi.EditorDiagnostic {
	jf := store.JavaFile(relPath)
	if jf == nil {
		return nil
	}
	msg := i18n.New(settings.Locale)
	var diags []pluginapi.EditorDiagnostic

	for _, jt := range jf.Types {
		if !store.IsMapper(jt.FQN) {
			continue
		}
		for _, m := range jt.Methods {
			if !m.RequiresXMLStatement() {
				continue
			}
			// Exempt MyBatis-Plus 2/3 BaseMapper built-in methods when interface extends BaseMapper<T>.
			if jt.ExtendsBaseMP && javaparser.IsBaseMapperBuiltin(m.Name) {
				continue
			}
			if len(store.StatementsForMethod(jt.FQN, m.Name)) == 0 {
				diags = append(diags, pluginapi.EditorDiagnostic{
					Range:    m.NameRange.ToEditorRange(),
					Severity: "error",
					Source:   DiagnosticSource,
					Code:     CodeMissingStatement,
					Message:  msg.DiagMissingStatement(m.Name, jt.FQN),
				})
			}
		}
	}
	return diags
}

// AnalyzeXML validates Mapper XML namespace, statement IDs, resultMap/refid references,
// resultType/parameterType aliases, and <if|when test> OGNL expressions.
func AnalyzeXML(store *index.Store, relPath string, settings model.Settings) []pluginapi.EditorDiagnostic {
	xm := store.XMLMapper(relPath)
	if xm == nil || !xm.IsMapper {
		return nil
	}
	msg := i18n.New(settings.Locale)
	var diags []pluginapi.EditorDiagnostic

	// 1. Validate namespace -> Mapper interface.
	mapper := store.MapperByFQN(xm.Namespace)
	if xm.Namespace == "" || mapper == nil {
		rng := xm.NamespaceRange
		if xm.Namespace == "" {
			rng = xm.MapperTagRange
		}
		diags = append(diags, pluginapi.EditorDiagnostic{
			Range:    rng.ToEditorRange(),
			Severity: "error",
			Source:   DiagnosticSource,
			Code:     CodeInvalidNamespace,
			Message:  msg.DiagInvalidNamespace(xm.Namespace),
		})
	}

	// Build local + sibling XML sets for resultMap and <sql> fragment lookup.
	resultMaps := make(map[string]bool)
	sqlFrags := make(map[string]bool)
	for _, rm := range xm.ResultMaps {
		if rm.ID != "" {
			resultMaps[rm.ID] = true
		}
	}
	for _, f := range xm.SQLFragments {
		if f.ID != "" {
			sqlFrags[f.ID] = true
		}
	}
	for _, sibling := range store.XMLsForNamespace(xm.Namespace) {
		for _, rm := range sibling.ResultMaps {
			if rm.ID != "" {
				resultMaps[rm.ID] = true
			}
		}
		for _, f := range sibling.SQLFragments {
			if f.ID != "" {
				sqlFrags[f.ID] = true
			}
		}
	}

	// 2. Validate <resultMap type="...">
	for _, rm := range xm.ResultMaps {
		if rm.Type != "" {
			if _, _, ok := store.ResolveTypeOrAlias(rm.Type); !ok {
				diags = append(diags, pluginapi.EditorDiagnostic{
					Range:    rm.TypeRange.ToEditorRange(),
					Severity: "warning",
					Source:   DiagnosticSource,
					Code:     CodeInvalidTypeAlias,
					Message:  msg.DiagInvalidTypeAlias(rm.Type),
				})
			}
		}
	}

	// 3. Validate statements (id, resultMap, resultType, parameterType).
	for _, st := range xm.Statements {
		if mapper != nil && st.ID != "" {
			_, method := store.MethodForStatement(xm.Namespace, st.ID)
			if method == nil && !(mapper.ExtendsBaseMP && javaparser.IsBaseMapperBuiltin(st.ID)) {
				diags = append(diags, pluginapi.EditorDiagnostic{
					Range:    st.IDRange.ToEditorRange(),
					Severity: "error",
					Source:   DiagnosticSource,
					Code:     CodeInvalidStatementID,
					Message:  msg.DiagInvalidStatementID(st.ID, xm.Namespace),
				})
			}
		}
		if st.ResultMap != "" && !hasReference(store, resultMaps, st.ResultMap, true) {
			diags = append(diags, pluginapi.EditorDiagnostic{
				Range:    st.ResultMapRange.ToEditorRange(),
				Severity: "error",
				Source:   DiagnosticSource,
				Code:     CodeInvalidResultMap,
				Message:  msg.DiagInvalidResultMap(st.ResultMap),
			})
		}
		if st.ResultType != "" {
			if _, _, ok := store.ResolveTypeOrAlias(st.ResultType); !ok {
				diags = append(diags, pluginapi.EditorDiagnostic{
					Range:    st.ResultTypeRange.ToEditorRange(),
					Severity: "warning",
					Source:   DiagnosticSource,
					Code:     CodeInvalidTypeAlias,
					Message:  msg.DiagInvalidTypeAlias(st.ResultType),
				})
			}
		}
		if st.ParameterType != "" {
			if _, _, ok := store.ResolveTypeOrAlias(st.ParameterType); !ok {
				diags = append(diags, pluginapi.EditorDiagnostic{
					Range:    st.ParameterTypeRange.ToEditorRange(),
					Severity: "warning",
					Source:   DiagnosticSource,
					Code:     CodeInvalidTypeAlias,
					Message:  msg.DiagInvalidTypeAlias(st.ParameterType),
				})
			}
		}
	}

	// 4. Validate <include refid="..."/>
	for _, inc := range xm.Includes {
		if inc.RefID != "" && !hasReference(store, sqlFrags, inc.RefID, false) {
			diags = append(diags, pluginapi.EditorDiagnostic{
				Range:    inc.RefIDRange.ToEditorRange(),
				Severity: "error",
				Source:   DiagnosticSource,
				Code:     CodeInvalidRefID,
				Message:  msg.DiagInvalidRefID(inc.RefID),
			})
		}
	}

	// 5. Validate <if test="..."> and <when test="..."> OGNL expressions.
	for _, st := range xm.Statements {
		for _, ognl := range st.OgnlTests {
			diags = append(diags, validateOGNLTest(ognl, msg)...)
		}
	}
	for _, ognl := range xm.OgnlTests {
		diags = append(diags, validateOGNLTest(ognl, msg)...)
	}

	return diags
}

func hasReference(store *index.Store, local map[string]bool, ref string, isResultMap bool) bool {
	if local[ref] {
		return true
	}
	if dot := strings.LastIndexByte(ref, '.'); dot > 0 {
		ns := ref[:dot]
		id := ref[dot+1:]
		for _, xm := range store.XMLsForNamespace(ns) {
			if isResultMap {
				for _, rm := range xm.ResultMaps {
					if rm.ID == id {
						return true
					}
				}
			} else {
				for _, f := range xm.SQLFragments {
					if f.ID == id {
						return true
					}
				}
			}
		}
	}
	return false
}

// validateOGNLTest checks common MyBatis OGNL bugs: empty test, === / !==, single '=' assignment,
// and unbalanced quotes or parentheses. XML entities (&lt;, &gt;, &quot;, &apos;, &amp;) are
// decoded first so valid XML expressions such as "age &gt;= 18" are not falsely flagged.
func validateOGNLTest(ognl model.XMLOgnlTest, msg i18n.Messages) []pluginapi.EditorDiagnostic {
	expr := strings.TrimSpace(html.UnescapeString(ognl.Expr))
	if expr == "" {
		return []pluginapi.EditorDiagnostic{{
			Range:    ognl.ExprRange.ToEditorRange(),
			Severity: "error",
			Source:   DiagnosticSource,
			Code:     CodeOgnlEmpty,
			Message:  msg.DiagOgnlEmpty(),
		}}
	}

	var out []pluginapi.EditorDiagnostic
	inQuote := byte(0)
	parenDepth := 0
	foundTriple := false
	foundAssign := false

	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(expr) {
				i++
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			inQuote = ch
			continue
		}
		switch ch {
		case '(':
			parenDepth++
		case ')':
			parenDepth--
			if parenDepth < 0 {
				out = append(out, pluginapi.EditorDiagnostic{
					Range:    ognl.ExprRange.ToEditorRange(),
					Severity: "error",
					Source:   DiagnosticSource,
					Code:     CodeOgnlUnbalanced,
					Message:  msg.DiagOgnlUnbalanced(),
				})
				return out
			}
		case '=':
			// Check "==="
			if i+2 < len(expr) && expr[i+1] == '=' && expr[i+2] == '=' {
				if !foundTriple {
					foundTriple = true
					out = append(out, pluginapi.EditorDiagnostic{
						Range:    ognl.ExprRange.ToEditorRange(),
						Severity: "error",
						Source:   DiagnosticSource,
						Code:     CodeOgnlTripleEquals,
						Message:  msg.DiagOgnlTripleEquals(),
					})
				}
				i += 2
				continue
			}
			// Valid "=="
			if i+1 < len(expr) && expr[i+1] == '=' {
				i++
				continue
			}
			// Check previous char for !=, <=, >=
			prev := byte(0)
			if i > 0 {
				prev = expr[i-1]
			}
			if prev == '!' || prev == '<' || prev == '>' {
				continue
			}
			if !foundAssign {
				foundAssign = true
				out = append(out, pluginapi.EditorDiagnostic{
					Range:    ognl.ExprRange.ToEditorRange(),
					Severity: "error",
					Source:   DiagnosticSource,
					Code:     CodeOgnlAssignment,
					Message:  msg.DiagOgnlAssignment(),
				})
			}
		case '!':
			if i+2 < len(expr) && expr[i+1] == '=' && expr[i+2] == '=' {
				if !foundTriple {
					foundTriple = true
					out = append(out, pluginapi.EditorDiagnostic{
						Range:    ognl.ExprRange.ToEditorRange(),
						Severity: "error",
						Source:   DiagnosticSource,
						Code:     CodeOgnlTripleEquals,
						Message:  msg.DiagOgnlTripleEquals(),
					})
				}
				i += 2
			}
		}
	}

	if inQuote != 0 || parenDepth != 0 {
		out = append(out, pluginapi.EditorDiagnostic{
			Range:    ognl.ExprRange.ToEditorRange(),
			Severity: "error",
			Source:   DiagnosticSource,
			Code:     CodeOgnlUnbalanced,
			Message:  msg.DiagOgnlUnbalanced(),
		})
	}
	return out
}
