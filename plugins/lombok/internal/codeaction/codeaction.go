package codeaction

import (
	"fmt"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/buildcheck"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/delombok"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/diagnostics"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/javaparse"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/lombokify"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

const PayloadRestricted = "restricted_mode"

// Context provides workspace context needed for code actions.
type Context struct {
	Trusted     bool
	Settings    model.Settings
	Config      config.EffectiveConfig
	BuildStatus buildcheck.Status
}

// Handle serves both "provide" and "execute" phases of nativeidea.languages.v1 registerCodeActionProvider.
func Handle(req pluginapi.CodeActionProviderRequest, ctx Context) pluginapi.CodeActionProviderResponse {
	if req.Phase == pluginapi.CodeActionPhaseExecute {
		if !ctx.Trusted || req.CommandPayload == PayloadRestricted {
			return pluginapi.CodeActionProviderResponse{
				Message: "Lombok code actions that modify source files are disabled in Restricted Mode.",
			}
		}
		return pluginapi.CodeActionProviderResponse{}
	}

	if req.LanguageID != "java" && !strings.HasSuffix(strings.ToLower(req.Path), ".java") {
		return pluginapi.CodeActionProviderResponse{}
	}
	if req.Text == "" {
		return pluginapi.CodeActionProviderResponse{}
	}

	jf := javaparse.Parse(req.Path, req.Text)
	startOff := jf.LineIndex.PosToOffset(req.Range.Start.Line, req.Range.Start.Column)
	endOff := jf.LineIndex.PosToOffset(req.Range.End.Line, req.Range.End.Column)
	if endOff < startOff {
		endOff = startOff
	}

	var actions []pluginapi.CodeAction
	addAction := func(id, title, kind string, preferred bool, newText string) {
		if newText == "" || newText == req.Text {
			return
		}
		act := pluginapi.CodeAction{
			ID:        id,
			Title:     title,
			Kind:      kind,
			Preferred: preferred,
		}
		if ctx.Trusted {
			act.Edit = &pluginapi.WorkspaceEdit{
				Edits: map[string][]pluginapi.LanguageTextEdit{
					req.Path: {jf.LineIndex.FullDocumentEdit(newText)},
				},
			}
		} else {
			act.CommandPayload = PayloadRestricted
		}
		actions = append(actions, act)
	}

	// 1. Quick fixes for Lombok diagnostics intersecting the requested range.
	diags := diagnostics.AnalyzeJava(jf, diagnostics.Options{
		Settings:    ctx.Settings,
		Config:      ctx.Config,
		BuildStatus: ctx.BuildStatus,
	})

	for _, cls := range jf.AllClasses {
		if cls.Kind != "class" || !spansIntersect(cls.Span, model.Span{Start: startOff, End: endOff}) {
			continue
		}
		eol := model.DetectLineEnding(req.Text)

		// Quick fix: @Data on JPA @Entity (deduplicating annotations already present on cls)
		if da := javaparse.FindLombokAnnotation(cls.Annotations, "Data"); da != nil &&
			javaparse.IsJPAEntity(cls) && spansIntersect(da.Span, model.Span{Start: startOff, End: endOff}) {
			buildReplacement := func(includeEq bool) (string, []string) {
				var lines []string
				var imps []string
				if javaparse.FindLombokAnnotation(cls.Annotations, "Getter") == nil {
					lines = append(lines, cls.Indent+"@Getter"+eol)
					imps = append(imps, "lombok.Getter")
				}
				if javaparse.FindLombokAnnotation(cls.Annotations, "Setter") == nil {
					lines = append(lines, cls.Indent+"@Setter"+eol)
					imps = append(imps, "lombok.Setter")
				}
				if javaparse.FindLombokAnnotation(cls.Annotations, "ToString") == nil {
					lines = append(lines, cls.Indent+"@ToString(onlyExplicitlyIncluded = true)"+eol)
					imps = append(imps, "lombok.ToString")
				}
				if includeEq && javaparse.FindLombokAnnotation(cls.Annotations, "EqualsAndHashCode") == nil {
					lines = append(lines, cls.Indent+"@EqualsAndHashCode(onlyExplicitlyIncluded = true)"+eol)
					imps = append(imps, "lombok.EqualsAndHashCode")
				}
				return strings.Join(lines, ""), imps
			}

			rep1, imps1 := buildReplacement(false)
			text1 := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{Start: da.LineSpan.Start, End: da.LineSpan.End, NewText: rep1}})
			text1 = javaparse.UpdateImports(text1, imps1, nil)
			text1 = javaparse.PruneUnusedLombokImports(text1, []string{"lombok.Data"})
			addAction("lombok.fix.jpa-data-getter-setter",
				"Replace @Data with @Getter, @Setter, and @ToString(onlyExplicitlyIncluded = true)",
				pluginapi.CodeActionKindQuickFix, true, text1)

			rep2, imps2 := buildReplacement(true)
			text2 := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{Start: da.LineSpan.Start, End: da.LineSpan.End, NewText: rep2}})
			text2 = javaparse.UpdateImports(text2, imps2, nil)
			text2 = javaparse.PruneUnusedLombokImports(text2, []string{"lombok.Data"})
			addAction("lombok.fix.jpa-data-explicit-eq",
				"Replace @Data with @Getter, @Setter, @ToString(onlyExplicitlyIncluded = true), and @EqualsAndHashCode(onlyExplicitlyIncluded = true)",
				pluginapi.CodeActionKindQuickFix, false, text2)
		}

		// Quick fix: @EqualsAndHashCode on JPA @Entity (preserving existing arguments such as callSuper = true)
		if eq := javaparse.FindLombokAnnotation(cls.Annotations, "EqualsAndHashCode"); eq != nil &&
			javaparse.IsJPAEntity(cls) && spansIntersect(eq.Span, model.Span{Start: startOff, End: endOff}) {
			if diagAtRange(diags, diagnostics.CodeJPAEqualsAndHashCode, req.Range) {
				updated := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{
					Start:   eq.Span.Start,
					End:     eq.Span.End,
					NewText: withAnnotationParam(*eq, "onlyExplicitlyIncluded", "true"),
				}})
				addAction("lombok.fix.jpa-equals-explicit",
					"Add onlyExplicitlyIncluded = true to @EqualsAndHashCode",
					pluginapi.CodeActionKindQuickFix, true, updated)
			}
		}

		// Quick fix: @ToString on JPA @Entity (preserving existing arguments such as callSuper = true)
		if ts := javaparse.FindLombokAnnotation(cls.Annotations, "ToString"); ts != nil &&
			javaparse.IsJPAEntity(cls) && spansIntersect(ts.Span, model.Span{Start: startOff, End: endOff}) {
			if diagAtRange(diags, diagnostics.CodeJPAToString, req.Range) {
				updated := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{
					Start:   ts.Span.Start,
					End:     ts.Span.End,
					NewText: withAnnotationParam(*ts, "onlyExplicitlyIncluded", "true"),
				}})
				addAction("lombok.fix.jpa-tostring-explicit",
					"Add onlyExplicitlyIncluded = true to @ToString",
					pluginapi.CodeActionKindQuickFix, true, updated)
			}
		}

		// Quick fix: @Value + @Data
		if va := javaparse.FindLombokAnnotation(cls.Annotations, "Value"); va != nil {
			if da := javaparse.FindLombokAnnotation(cls.Annotations, "Data"); da != nil &&
				(spansIntersect(da.Span, model.Span{Start: startOff, End: endOff}) || spansIntersect(va.Span, model.Span{Start: startOff, End: endOff})) {
				t1 := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{Start: da.LineSpan.Start, End: da.LineSpan.End, NewText: ""}})
				t1 = javaparse.PruneUnusedLombokImports(t1, []string{"lombok.Data"})
				addAction("lombok.fix.remove-data-keep-value",
					"Remove redundant @Data (keep @Value)",
					pluginapi.CodeActionKindQuickFix, true, t1)

				t2 := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{Start: va.LineSpan.Start, End: va.LineSpan.End, NewText: ""}})
				t2 = javaparse.PruneUnusedLombokImports(t2, []string{"lombok.Value"})
				addAction("lombok.fix.remove-value-keep-data",
					"Remove @Value (keep @Data)",
					pluginapi.CodeActionKindQuickFix, false, t2)
			}

			// Quick fix: @Value + @Setter (class-level; skip AccessLevel.NONE)
			if sa := javaparse.FindLombokAnnotation(cls.Annotations, "Setter"); sa != nil &&
				spansIntersect(sa.Span, model.Span{Start: startOff, End: endOff}) {
				if _, isNone := javaparse.ParseAccessLevel(*sa, "value"); !isNone {
					updated := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{Start: sa.LineSpan.Start, End: sa.LineSpan.End, NewText: ""}})
					updated = javaparse.PruneUnusedLombokImports(updated, []string{"lombok.Setter"})
					addAction("lombok.fix.remove-setter-on-value",
						"Remove incompatible @Setter",
						pluginapi.CodeActionKindQuickFix, true, updated)
				}
			}

			// Quick fix: @Value + field-level @Setter (skip @NonFinal fields and AccessLevel.NONE)
			for _, f := range cls.Fields {
				if f.IsStatic() || javaparse.FindLombokAnnotation(f.Annotations, "NonFinal") != nil {
					continue
				}
				if fs := javaparse.FindLombokAnnotation(f.Annotations, "Setter"); fs != nil &&
					spansIntersect(fs.Span, model.Span{Start: startOff, End: endOff}) {
					if _, isNone := javaparse.ParseAccessLevel(*fs, "value"); !isNone {
						updated := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{Start: fs.LineSpan.Start, End: fs.LineSpan.End, NewText: ""}})
						updated = javaparse.PruneUnusedLombokImports(updated, []string{"lombok.Setter"})
						addAction("lombok.fix.remove-field-setter-on-value",
							fmt.Sprintf("Remove incompatible @Setter on `%s`", f.Name),
							pluginapi.CodeActionKindQuickFix, true, updated)
					}
				}
			}
		}

		// Quick fix: @Builder field with initializer missing @Builder.Default
		if javaparse.FindLombokAnnotation(cls.Annotations, "Builder") != nil ||
			javaparse.FindLombokAnnotation(cls.Annotations, "SuperBuilder") != nil {
			for _, f := range cls.Fields {
				if f.IsStatic() || f.IsFinal() || !f.HasInit {
					continue
				}
				if javaparse.FindLombokAnnotation(f.Annotations, "Builder.Default") != nil {
					continue
				}
				if spansIntersect(f.Span, model.Span{Start: startOff, End: endOff}) {
					indent := cls.MemberIndent
					updated := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{
						Start:   f.DeclLineSpan.Start,
						End:     f.DeclLineSpan.Start,
						NewText: indent + "@Builder.Default" + eol,
					}})
					updated = javaparse.UpdateImports(updated, []string{"lombok.Builder"}, nil)
					addAction("lombok.fix.add-builder-default",
						fmt.Sprintf("Add @Builder.Default to `%s`", f.Name),
						pluginapi.CodeActionKindQuickFix, true, updated)
				}
			}
		}

		// Quick fix: @Builder on JPA @Entity or Jackson class missing @NoArgsConstructor / @AllArgsConstructor
		if ba := javaparse.FindLombokAnnotation(cls.Annotations, "Builder"); ba != nil &&
			spansIntersect(ba.Span, model.Span{Start: startOff, End: endOff}) &&
			diagAtRange(diags, diagnostics.CodeBuilderMissingConstructors, req.Range) {
			var toInsert []string
			var addImps []string
			if javaparse.FindLombokAnnotation(cls.Annotations, "NoArgsConstructor") == nil && !hasCtorArity(cls, 0) {
				toInsert = append(toInsert, "@NoArgsConstructor")
				addImps = append(addImps, "lombok.NoArgsConstructor")
			}
			allCount := countAllArgsFields(cls)
			hasAllArgs := javaparse.FindLombokAnnotation(cls.Annotations, "AllArgsConstructor") != nil ||
				javaparse.FindLombokAnnotation(cls.Annotations, "Value") != nil ||
				(allCount > 0 && hasCtorArity(cls, allCount))
			if !hasAllArgs && allCount > 0 {
				toInsert = append(toInsert, "@AllArgsConstructor")
				addImps = append(addImps, "lombok.AllArgsConstructor")
			}
			if len(toInsert) > 0 {
				var ins strings.Builder
				for _, a := range toInsert {
					ins.WriteString(cls.Indent + a + eol)
				}
				updated := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{
					Start:   ba.LineSpan.End,
					End:     ba.LineSpan.End,
					NewText: ins.String(),
				}})
				updated = javaparse.UpdateImports(updated, addImps, nil)
				addAction("lombok.fix.builder-add-constructors",
					fmt.Sprintf("Add %s", strings.Join(toInsert, " and ")),
					pluginapi.CodeActionKindQuickFix, true, updated)
			}
		}

		// Quick fix: redundant explicit logger field
		for _, d := range diags {
			if d.Code == diagnostics.CodeRedundantLogger && rangesOverlap(d.Range, req.Range) {
				logName := ctx.Config.LogFieldName
				if logName == "" {
					logName = "log"
				}
				for _, f := range cls.Fields {
					if f.Name == logName && spansIntersect(f.Span, model.Span{Start: startOff, End: endOff}) {
						updated := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{
							Start:   f.DeclLineSpan.Start,
							End:     f.DeclLineSpan.End,
							NewText: "",
						}})
						addAction("lombok.fix.remove-redundant-logger",
							fmt.Sprintf("Remove duplicate logger field `%s`", f.Name),
							pluginapi.CodeActionKindQuickFix, true, updated)
					}
				}
			}
			if (d.Code == diagnostics.CodeRedundantGetter || d.Code == diagnostics.CodeRedundantSetter) && rangesOverlap(d.Range, req.Range) {
				for _, m := range cls.Methods {
					if spansIntersect(m.Span, model.Span{Start: startOff, End: endOff}) {
						mRange := jf.LineIndex.SpanToRange(m.NameSpan)
						if rangesOverlap(mRange, d.Range) {
							updated := javaparse.ApplyPatches(req.Text, []javaparse.TextPatch{{
								Start:   m.LineSpan.Start,
								End:     m.LineSpan.End,
								NewText: "",
							}})
							addAction("lombok.fix.remove-redundant-accessor-"+m.Name,
								fmt.Sprintf("Remove redundant `%s()` method", m.Name),
								pluginapi.CodeActionKindQuickFix, true, updated)
						}
					}
				}
			}
		}
	}

	// 2. Context-aware Delombok & Refactor-to-Lombok intentions at cursor!
	delombokOpts := delombok.Options{Config: ctx.Config, Settings: ctx.Settings}
	if cls, field, ann := jf.FindAnnotationAtOffset(startOff); cls != nil && ann != nil && javaparse.IsDelombokableAnnotation(*ann) {
		res := delombok.DelombokAnnotationAtOffset(req.Text, startOff, delombokOpts)
		if res.Changed {
			targetLabel := "@" + ann.SimpleName
			if field != nil {
				targetLabel = fmt.Sprintf("@%s on %s", ann.SimpleName, field.Name)
			}
			addAction("lombok.refactor.delombok-annotation",
				fmt.Sprintf("Delombok %s", targetLabel),
				pluginapi.CodeActionKindRefactor, false, res.NewText)
		}
	}

	if cls := jf.FindClassAtOffset(startOff); cls != nil && cls.Kind == "class" {
		// Offer full-class Delombok if the class has any delombokable annotations.
		if classHasDelombokable(cls) {
			res := delombok.DelombokClassAtOffset(req.Text, startOff, delombokOpts)
			if res.Changed {
				addAction("lombok.refactor.delombok-class",
					fmt.Sprintf("Delombok all annotations in %s", cls.Name),
					pluginapi.CodeActionKindRefactor, false, res.NewText)
			}
		}

		// Offer Refactor-to-Lombok intentions when standard boilerplate is detected in this class.
		cand := lombokify.InspectClass(jf, cls, ctx.Config)
		if cand.HasGetters || cand.HasSetters || cand.HasToString || cand.HasEqualsHash || cand.LoggerAnnotation != "" || cand.CtorAnnotation != "" {
			fullRes := lombokify.LombokifyClassAtOffset(req.Text, startOff, lombokify.Options{Config: ctx.Config})
			if fullRes.Changed {
				addAction("lombok.refactor.lombokify-class",
					fmt.Sprintf("Refactor %s to Lombok (%s)", cls.Name, strings.Join(fullRes.Annotations, ", ")),
					pluginapi.CodeActionKindRefactor, false, fullRes.NewText)
			}
		}
		if cand.LoggerAnnotation != "" {
			res := lombokify.LombokifyClassAtOffset(req.Text, startOff, lombokify.Options{Config: ctx.Config, Aspect: lombokify.AspectLogger})
			if res.Changed {
				addAction("lombok.refactor.lombokify-logger",
					fmt.Sprintf("Replace Logger field with @%s", cand.LoggerAnnotation),
					pluginapi.CodeActionKindRefactor, false, res.NewText)
			}
		}
		if cand.CtorAnnotation != "" {
			res := lombokify.LombokifyClassAtOffset(req.Text, startOff, lombokify.Options{Config: ctx.Config, Aspect: lombokify.AspectConstructors})
			if res.Changed {
				addAction("lombok.refactor.lombokify-ctor",
					fmt.Sprintf("Replace constructor with @%s", cand.CtorAnnotation),
					pluginapi.CodeActionKindRefactor, false, res.NewText)
			}
		}
	}

	return pluginapi.CodeActionProviderResponse{Actions: actions}
}

func classHasDelombokable(cls *model.ClassDecl) bool {
	for _, a := range cls.Annotations {
		if javaparse.IsDelombokableAnnotation(a) {
			return true
		}
	}
	for _, f := range cls.Fields {
		for _, a := range f.Annotations {
			if javaparse.IsDelombokableAnnotation(a) {
				return true
			}
		}
	}
	return false
}

func hasCtorArity(cls *model.ClassDecl, arity int) bool {
	for _, ct := range cls.Constructors {
		if len(ct.Params) == arity {
			return true
		}
	}
	return false
}

func countAllArgsFields(cls *model.ClassDecl) int {
	n := 0
	for _, f := range cls.Fields {
		if f.IsStatic() {
			continue
		}
		if f.IsFinal() && f.HasInit && javaparse.FindLombokAnnotation(f.Annotations, "Builder.Default") == nil {
			continue
		}
		n++
	}
	return n
}

// withAnnotationParam returns ann updated to include key = value while preserving existing attributes.
func withAnnotationParam(ann model.Annotation, key, value string) string {
	raw := strings.TrimSpace(ann.RawArgs)
	if raw == "" {
		return fmt.Sprintf("@%s(%s = %s)", ann.Name, key, value)
	}
	if _, exists := ann.Args[key]; exists {
		// Replace existing key = ... entry while preserving other args.
		parts := splitAnnotationArgList(raw)
		for i, p := range parts {
			if eq := strings.IndexByte(p, '='); eq > 0 && strings.TrimSpace(p[:eq]) == key {
				parts[i] = fmt.Sprintf("%s = %s", key, value)
			}
		}
		return fmt.Sprintf("@%s(%s)", ann.Name, strings.Join(parts, ", "))
	}
	return fmt.Sprintf("@%s(%s, %s = %s)", ann.Name, raw, key, value)
}

func splitAnnotationArgList(raw string) []string {
	var parts []string
	start := 0
	depth := 0
	inStr := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inStr {
			if c == '\\' && i+1 < len(raw) {
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(raw[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(raw[start:]))
	return parts
}

func spansIntersect(a, b model.Span) bool {
	if !a.Valid() || !b.Valid() {
		return false
	}
	return a.Start <= b.End && b.Start <= a.End
}

func rangesOverlap(a, b pluginapi.EditorRange) bool {
	if a.End.Line < b.Start.Line || b.End.Line < a.Start.Line {
		return false
	}
	if a.End.Line == b.Start.Line && a.End.Column < b.Start.Column {
		return false
	}
	if b.End.Line == a.Start.Line && b.End.Column < a.Start.Column {
		return false
	}
	return true
}

func diagAtRange(diags []pluginapi.EditorDiagnostic, code string, r pluginapi.EditorRange) bool {
	for _, d := range diags {
		if d.Code == code && rangesOverlap(d.Range, r) {
			return true
		}
	}
	return false
}
