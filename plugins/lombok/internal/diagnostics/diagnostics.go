package diagnostics

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/buildcheck"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/javaparse"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/lombokify"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

// Diagnostic codes published by the Lombok plugin.
const (
	CodeJPAData                    = "lombok.jpa.data"
	CodeJPAEqualsAndHashCode       = "lombok.jpa.equals-hashcode"
	CodeJPAToString                = "lombok.jpa.to-string"
	CodeBuilderMissingDefault      = "lombok.builder.default"
	CodeValueWithSetter            = "lombok.value.setter"
	CodeValueWithData              = "lombok.value.data"
	CodeBuilderMissingConstructors = "lombok.builder.missing-constructors"
	CodeRedundantGetter            = "lombok.redundant.getter"
	CodeRedundantSetter            = "lombok.redundant.setter"
	CodeRedundantLogger            = "lombok.redundant.logger"
	CodeMissingDependency          = "lombok.missing.dependency"
)

// Options controls diagnostic analysis for a single Java file.
type Options struct {
	Settings    model.Settings
	Config      config.EffectiveConfig
	BuildStatus buildcheck.Status
}

// AnalyzeJava inspects a parsed Java file for Lombok bugs, pitfalls, and redundancies.
func AnalyzeJava(jf *model.JavaFile, opts Options) []pluginapi.EditorDiagnostic {
	if jf == nil || !opts.Settings.EnableDiagnostics {
		return nil
	}

	var diags []pluginapi.EditorDiagnostic
	add := func(span model.Span, severity, code, msg string) {
		diags = append(diags, pluginapi.EditorDiagnostic{
			Range:    jf.LineIndex.SpanToRange(span),
			Severity: severity,
			Source:   "lombok",
			Code:     code,
			Message:  msg,
		})
	}

	// 1. Missing org.projectlombok:lombok dependency in Maven/Gradle project.
	if opts.Settings.WarnMissingDependency && opts.BuildStatus.HasBuildFile && !opts.BuildStatus.HasLombok && javaparse.FileUsesLombok(jf) {
		targetSpan := firstLombokSpan(jf)
		add(targetSpan, "warning", CodeMissingDependency,
			"Lombok annotations are used, but `org.projectlombok:lombok` is not declared in this project's Maven/Gradle build file.")
	}

	for _, cls := range jf.AllClasses {
		if cls.Kind != "class" {
			continue
		}

		dataAnno := javaparse.FindLombokAnnotation(cls.Annotations, "Data")
		valueAnno := javaparse.FindLombokAnnotation(cls.Annotations, "Value")
		getterAnno := javaparse.FindLombokAnnotation(cls.Annotations, "Getter")
		setterAnno := javaparse.FindLombokAnnotation(cls.Annotations, "Setter")
		eqAnno := javaparse.FindLombokAnnotation(cls.Annotations, "EqualsAndHashCode")
		tsAnno := javaparse.FindLombokAnnotation(cls.Annotations, "ToString")
		builderAnno := javaparse.FindLombokAnnotation(cls.Annotations, "Builder")
		superBuilderAnno := javaparse.FindLombokAnnotation(cls.Annotations, "SuperBuilder")
		noArgsAnno := javaparse.FindLombokAnnotation(cls.Annotations, "NoArgsConstructor")
		allArgsAnno := javaparse.FindLombokAnnotation(cls.Annotations, "AllArgsConstructor")
		var loggerAnno *model.Annotation
		for i := range cls.Annotations {
			if javaparse.IsLoggerAnnotation(cls.Annotations[i]) {
				loggerAnno = &cls.Annotations[i]
				break
			}
		}

		isEntity := javaparse.IsJPAEntity(cls)
		isJackson := javaparse.IsJacksonAnnotated(cls)

		// 2. JPA @Entity pitfalls: @Data, @EqualsAndHashCode, @ToString
		if opts.Settings.WarnJPAEntityPitfalls && isEntity {
			if dataAnno != nil {
				add(dataAnno.Span, "warning", CodeJPAData,
					"Using `@Data` on JPA `@Entity` classes can cause severe performance, lazy-loading (`LazyInitializationException`), and Hibernate proxy `equals`/`hashCode` bugs. Prefer `@Getter`, `@Setter`, and explicit `@ToString(onlyExplicitlyIncluded = true)`.")
			}
			if eqAnno != nil && !hasSafeExplicitInclusion(*eqAnno, false) {
				add(eqAnno.Span, "warning", CodeJPAEqualsAndHashCode,
					"Using `@EqualsAndHashCode` on a JPA `@Entity` without `onlyExplicitlyIncluded = true` or explicit `of` can trigger lazy associations and break Set/Map membership across persistence states.")
			}
			if tsAnno != nil && !hasSafeExplicitInclusion(*tsAnno, opts.Config.ToStringOnlyExplicit) {
				add(tsAnno.Span, "warning", CodeJPAToString,
					"Using `@ToString` on a JPA `@Entity` without `onlyExplicitlyIncluded = true` or `exclude` can trigger lazy-loading queries or infinite recursion on bidirectional relationships.")
			}
		}

		// 3. @Value combined with @Data or @Setter
		if valueAnno != nil && dataAnno != nil {
			add(dataAnno.Span, "warning", CodeValueWithData,
				"`@Data` and `@Value` are redundant and conflict: `@Value` already implies immutable `@Getter`, `@AllArgsConstructor`, `@EqualsAndHashCode`, and `@ToString`.")
		}
		if valueAnno != nil && setterAnno != nil && !isAccessNone(*setterAnno) {
			add(setterAnno.Span, "warning", CodeValueWithSetter,
				"`@Setter` is incompatible with `@Value` because `@Value` makes all fields `final` (unless annotated with `@NonFinal`).")
		}
		if valueAnno != nil {
			for _, f := range cls.Fields {
				if f.IsStatic() {
					continue
				}
				if fs := javaparse.FindLombokAnnotation(f.Annotations, "Setter"); fs != nil {
					if _, isNone := javaparse.ParseAccessLevel(*fs, "value"); !isNone {
						if javaparse.FindLombokAnnotation(f.Annotations, "NonFinal") == nil {
							add(fs.Span, "warning", CodeValueWithSetter,
								fmt.Sprintf("`@Setter` on field `%s` has no effect in a `@Value` class because the field is implicitly `final` (add `@NonFinal` or remove `@Setter`).", f.Name))
						}
					}
				}
			}
		}

		// 4. @Builder / @SuperBuilder field with initializer missing @Builder.Default
		if builderAnno != nil || superBuilderAnno != nil {
			for _, f := range cls.Fields {
				if f.IsStatic() || !f.HasInit {
					continue
				}
				if f.IsFinal() {
					// Initialized final fields are excluded from Lombok builders.
					continue
				}
				if javaparse.FindLombokAnnotation(f.Annotations, "Builder.Default") == nil {
					add(f.NameSpan, "warning", CodeBuilderMissingDefault,
						fmt.Sprintf("`@Builder` will ignore the initializing expression for field `%s` unless annotated with `@Builder.Default`.", f.Name))
				}
			}
		}

		// 5. @Builder on JPA @Entity or Jackson class missing @NoArgsConstructor / @AllArgsConstructor
		// Note: @Jacksonized @Builder configures Jackson to deserialize through the builder directly.
		// Also, @Value implicitly generates an all-args constructor.
		jacksonized := javaparse.FindLombokAnnotation(cls.Annotations, "Jacksonized") != nil
		if builderAnno != nil && (isEntity || (isJackson && !jacksonized)) {
			hasNoArgs := noArgsAnno != nil || hasConstructorArity(cls, 0)
			allCount := countAllArgsFields(cls)
			hasAllArgs := allArgsAnno != nil || valueAnno != nil || (allCount > 0 && hasConstructorArity(cls, allCount))

			var missing []string
			if !hasNoArgs {
				missing = append(missing, "`@NoArgsConstructor`")
			}
			if !hasAllArgs && allCount > 0 {
				missing = append(missing, "`@AllArgsConstructor`")
			}
			if len(missing) > 0 {
				framework := "JPA `@Entity`"
				if !isEntity {
					framework = "Jackson"
				}
				add(builderAnno.Span, "warning", CodeBuilderMissingConstructors,
					fmt.Sprintf("`@Builder` on %s class `%s` requires %s so framework instantiation and builder construction both work.", framework, cls.Name, strings.Join(missing, " and ")))
			}
		}

		// 6. Duplicate/redundant explicit logger field alongside @Slf4j / @Log4j2 / @Log / etc.
		if loggerAnno != nil {
			logName := opts.Config.LogFieldName
			if logName == "" {
				logName = "log"
			}
			for _, f := range cls.Fields {
				if f.Name == logName {
					add(f.NameSpan, "warning", CodeRedundantLogger,
						fmt.Sprintf("Field `%s` conflicts with the logger generated by `@%s`.", f.Name, loggerAnno.SimpleName))
				}
			}
		}

		// 7. Duplicate/redundant trivial explicit getter or setter alongside @Data / @Value / @Getter / @Setter
		classGetterVis, classGetterCovered := effectiveClassAccessorVis(dataAnno != nil || valueAnno != nil, getterAnno)
		classSetterVis, classSetterCovered := effectiveClassAccessorVis(dataAnno != nil && valueAnno == nil, setterAnno)
		if valueAnno != nil {
			classSetterCovered = false
		}

		fieldsByName := make(map[string]model.FieldDecl, len(cls.Fields))
		for _, f := range cls.Fields {
			if !f.IsStatic() {
				fieldsByName[f.Name] = f
			}
		}

		for _, m := range cls.Methods {
			if m.IsStatic() || !m.HasBody || m.Visibility() != "public" {
				continue
			}
			// Explicit methods with behavioral/serialization annotations (e.g. @JsonProperty, @Transient, @Deprecated)
			// are intentional overrides and must not be flagged as redundant.
			if hasBehavioralAnnotation(m.Annotations) {
				continue
			}
			if len(m.Params) == 0 {
				if f, ok := matchStandardGetter(m, fieldsByName); ok && lombokify.IsTrivialGetterBody(m.Body, f.Name) {
					genVis, covered := effectiveFieldAccessorVis(classGetterCovered, classGetterVis, javaparse.FindLombokAnnotation(f.Annotations, "Getter"))
					if covered && visibilityRank(m.Visibility()) <= visibilityRank(genVis) {
						add(m.NameSpan, "info", CodeRedundantGetter,
							fmt.Sprintf("Redundant explicit getter `%s()` is already generated by Lombok.", m.Name))
					}
				}
			} else if len(m.Params) == 1 && m.ReturnType == "void" {
				if f, ok := matchStandardSetter(m, fieldsByName); ok && !f.IsFinal() && lombokify.IsTrivialSetterBody(m.Body, f.Name, m.Params[0].Name) {
					// Under Accessors(chain = true), Lombok generates a chained setter returning the class type,
					// so an explicit `void` setter has a different signature and is not redundant.
					if effectiveChainForField(cls, f, opts.Config) {
						continue
					}
					genVis, covered := effectiveFieldAccessorVis(classSetterCovered, classSetterVis, javaparse.FindLombokAnnotation(f.Annotations, "Setter"))
					if covered && visibilityRank(m.Visibility()) <= visibilityRank(genVis) {
						add(m.NameSpan, "info", CodeRedundantSetter,
							fmt.Sprintf("Redundant explicit setter `%s(...)` is already generated by Lombok.", m.Name))
					}
				}
			}
		}
	}

	return diags
}

func firstLombokSpan(jf *model.JavaFile) model.Span {
	for _, imp := range jf.Imports {
		if strings.HasPrefix(imp.Path, "lombok.") {
			return imp.StmtSpan
		}
	}
	for _, cls := range jf.AllClasses {
		for _, a := range cls.Annotations {
			if javaparse.IsLombokAnnotation(a) {
				return a.Span
			}
		}
		for _, f := range cls.Fields {
			for _, a := range f.Annotations {
				if javaparse.IsLombokAnnotation(a) {
					return a.Span
				}
			}
		}
	}
	return model.Span{Start: 0, End: 0}
}

func hasSafeExplicitInclusion(ann model.Annotation, cfgOnlyExplicit bool) bool {
	if only, explicit := javaparse.ParseBoolArg(ann, "onlyExplicitlyIncluded", cfgOnlyExplicit); explicit {
		if only {
			return true
		}
	} else if cfgOnlyExplicit {
		return true
	}
	if len(javaparse.ParseStringListArg(ann, "of")) > 0 {
		return true
	}
	if ann.SimpleName == "ToString" && len(javaparse.ParseStringListArg(ann, "exclude")) > 0 {
		return true
	}
	return false
}

func isAccessNone(ann model.Annotation) bool {
	_, isNone := javaparse.ParseAccessLevel(ann, "value")
	return isNone
}

func hasConstructorArity(cls *model.ClassDecl, arity int) bool {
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

func hasBehavioralAnnotation(annos []model.Annotation) bool {
	for _, a := range annos {
		if a.SimpleName != "Override" && a.SimpleName != "Generated" {
			return true
		}
	}
	return false
}

func effectiveClassAccessorVis(impliedPublic bool, explicit *model.Annotation) (string, bool) {
	if explicit != nil {
		vis, isNone := javaparse.ParseAccessLevel(*explicit, "value")
		if isNone {
			return "", false
		}
		return vis, true
	}
	if impliedPublic {
		return "public", true
	}
	return "", false
}

func effectiveFieldAccessorVis(classCovered bool, classVis string, fieldAnno *model.Annotation) (string, bool) {
	if fieldAnno != nil {
		vis, isNone := javaparse.ParseAccessLevel(*fieldAnno, "value")
		if isNone {
			return "", false
		}
		return vis, true
	}
	return classVis, classCovered
}

func visibilityRank(vis string) int {
	switch vis {
	case "public":
		return 3
	case "protected":
		return 2
	case "":
		return 1 // package-private
	case "private":
		return 0
	default:
		return 0
	}
}

func effectiveChainForField(cls *model.ClassDecl, f model.FieldDecl, cfg config.EffectiveConfig) bool {
	chain := cfg.AccessorsChain
	if ca := javaparse.FindLombokAnnotation(cls.Annotations, "Accessors"); ca != nil {
		if v, ok := javaparse.ParseBoolArg(*ca, "chain", chain); ok {
			chain = v
		}
	}
	if fa := javaparse.FindLombokAnnotation(f.Annotations, "Accessors"); fa != nil {
		if v, ok := javaparse.ParseBoolArg(*fa, "chain", chain); ok {
			chain = v
		}
	}
	return chain
}

func matchStandardGetter(m model.MethodDecl, fields map[string]model.FieldDecl) (model.FieldDecl, bool) {
	var cand string
	if strings.HasPrefix(m.Name, "get") && len(m.Name) > 3 {
		cand = lowerFirst(m.Name[3:])
	} else if strings.HasPrefix(m.Name, "is") && len(m.Name) > 2 && m.ReturnType == "boolean" {
		if f, ok := fields[m.Name]; ok && f.Type == "boolean" {
			return f, true
		}
		cand = lowerFirst(m.Name[2:])
	} else {
		return model.FieldDecl{}, false
	}
	f, ok := fields[cand]
	if !ok || f.Type != m.ReturnType {
		return model.FieldDecl{}, false
	}
	return f, true
}

func matchStandardSetter(m model.MethodDecl, fields map[string]model.FieldDecl) (model.FieldDecl, bool) {
	if !strings.HasPrefix(m.Name, "set") || len(m.Name) <= 3 {
		return model.FieldDecl{}, false
	}
	cand := lowerFirst(m.Name[3:])
	f, ok := fields[cand]
	if !ok {
		if bf, ok2 := fields["is"+m.Name[3:]]; ok2 && bf.Type == "boolean" {
			f = bf
			ok = true
		}
	}
	if !ok || f.Type != m.Params[0].Type {
		return model.FieldDecl{}, false
	}
	return f, true
}

func lowerFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}
