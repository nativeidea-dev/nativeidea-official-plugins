package lombokify

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/javaparse"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

// Aspect restricts which boilerplate category to refactor (empty = all).
type Aspect string

const (
	AspectAll          Aspect = ""
	AspectGetters      Aspect = "getters"
	AspectSetters      Aspect = "setters"
	AspectConstructors Aspect = "constructors"
	AspectToString     Aspect = "toString"
	AspectEqualsHash   Aspect = "equalsAndHashCode"
	AspectLogger       Aspect = "logger"
)

// Options controls Refactor-to-Lombok behavior.
type Options struct {
	Config config.EffectiveConfig
	Aspect Aspect
}

// Result describes a Refactor-to-Lombok transformation.
type Result struct {
	Changed     bool
	NewText     string
	Summary     string
	Annotations []string
}

// LombokifyFile converts standard Java boilerplate across all classes in src into Lombok annotations.
func LombokifyFile(src string, opts Options) Result {
	jf := javaparse.Parse("", src)
	if len(jf.AllClasses) == 0 {
		return Result{NewText: src}
	}
	return lombokifyClasses(jf, jf.AllClasses, opts)
}

// LombokifyClassAtOffset converts standard Java boilerplate in the class containing offset.
func LombokifyClassAtOffset(src string, offset int, opts Options) Result {
	jf := javaparse.Parse("", src)
	cls := jf.FindClassAtOffset(offset)
	if cls == nil {
		return Result{NewText: src}
	}
	return lombokifyClasses(jf, []*model.ClassDecl{cls}, opts)
}

// ClassCandidateSummary reports what boilerplate can be converted to Lombok in cls (for quick intentions).
type ClassCandidateSummary struct {
	HasGetters       bool
	HasSetters       bool
	HasToString      bool
	HasEqualsHash    bool
	LoggerAnnotation string // "Slf4j", "Log4j2", "Log", or ""
	CtorAnnotation   string // "NoArgsConstructor", "AllArgsConstructor", "RequiredArgsConstructor", or ""
}

// InspectClass analyzes a class for convertible boilerplate without modifying code.
func InspectClass(jf *model.JavaFile, cls *model.ClassDecl, cfg config.EffectiveConfig) ClassCandidateSummary {
	var s ClassCandidateSummary
	if cls == nil || cls.Kind != "class" {
		return s
	}
	if len(findTrivialGetters(cls)) > 0 {
		s.HasGetters = true
	}
	if len(findTrivialSetters(cls)) > 0 {
		s.HasSetters = true
	}
	if !javaparse.IsJPAEntity(cls) {
		if findTrivialToString(cls) != nil {
			s.HasToString = true
		}
		if eq, hc := findTrivialEqualsHashCode(cls); eq != nil && hc != nil {
			s.HasEqualsHash = true
		}
	}
	if _, logAnno, _ := findLoggerField(jf, cls, cfg); logAnno != "" {
		s.LoggerAnnotation = logAnno
	}
	if _, ctorAnno := findTrivialConstructor(cls); ctorAnno != "" {
		s.CtorAnnotation = ctorAnno
	}
	return s
}

func lombokifyClasses(jf *model.JavaFile, classes []*model.ClassDecl, opts Options) Result {
	src := jf.Text
	eol := model.DetectLineEnding(src)

	var patches []javaparse.TextPatch
	var addImports []string
	var removeImports []string
	var addedAnnotations []string

	want := func(a Aspect) bool {
		return opts.Aspect == AspectAll || opts.Aspect == a
	}

	for _, cls := range classes {
		if cls.Kind != "class" {
			continue
		}
		var classAnnosToAdd []string
		var classAddImports []string
		var classAddedNames []string
		hasClassAnno := func(name string) bool {
			if javaparse.FindLombokAnnotation(cls.Annotations, name) != nil {
				return true
			}
			for _, a := range classAnnosToAdd {
				if a == name || a == "@"+name || strings.HasPrefix(a, "@"+name+"(") {
					return true
				}
			}
			return false
		}
		isEntity := javaparse.IsJPAEntity(cls)

		// 1. Logger field -> @Slf4j / @Log4j2 / @Log
		if want(AspectLogger) {
			if lf, logAnno, topic := findLoggerField(jf, cls, opts.Config); lf != nil && logAnno != "" {
				patches = append(patches, javaparse.TextPatch{
					Start:   lf.DeclLineSpan.Start,
					End:     lf.DeclLineSpan.End,
					NewText: "",
				})
				annoDecl := "@" + logAnno
				if topic != "" {
					annoDecl = fmt.Sprintf("@%s(topic = %q)", logAnno, topic)
				}
				if !hasClassAnno(logAnno) {
					classAnnosToAdd = append(classAnnosToAdd, annoDecl)
					classAddImports = append(classAddImports, javaparse.LombokFQNForSimpleName(logAnno))
					classAddedNames = append(classAddedNames, "@"+logAnno)
				}
				switch logAnno {
				case "Slf4j":
					removeImports = append(removeImports, "org.slf4j.Logger", "org.slf4j.LoggerFactory")
				case "Log4j2":
					removeImports = append(removeImports, "org.apache.logging.log4j.Logger", "org.apache.logging.log4j.LogManager")
				case "Log":
					removeImports = append(removeImports, "java.util.logging.Logger")
				}
			}
		}

		// 2. Getters -> @Getter
		addedGetter := false
		if want(AspectGetters) {
			getters := findTrivialGetters(cls)
			if len(getters) > 0 {
				eligible := nonStaticFields(cls)
				allEligibleMatched := len(eligible) > 0 && len(getters) == len(eligible)
				if allEligibleMatched || hasClassAnno("Getter") || hasClassAnno("Data") || hasClassAnno("Value") {
					for _, g := range getters {
						patches = append(patches, javaparse.TextPatch{
							Start:   g.method.LineSpan.Start,
							End:     g.method.LineSpan.End,
							NewText: "",
						})
					}
					if !hasClassAnno("Getter") && !hasClassAnno("Data") && !hasClassAnno("Value") {
						classAnnosToAdd = append(classAnnosToAdd, "@Getter")
						classAddImports = append(classAddImports, "lombok.Getter")
						classAddedNames = append(classAddedNames, "@Getter")
						addedGetter = true
					}
				} else {
					// Partial match: put @Getter directly on matched single-declarator fields.
					// Skip MultiDeclar fields (`int a, b;`) to avoid annotating sibling fields or emitting duplicates.
					annotatedOffsets := make(map[int]bool)
					anyApplied := false
					for _, g := range getters {
						if g.field.MultiDeclar {
							continue
						}
						anyApplied = true
						patches = append(patches, javaparse.TextPatch{
							Start:   g.method.LineSpan.Start,
							End:     g.method.LineSpan.End,
							NewText: "",
						})
						if javaparse.FindLombokAnnotation(g.field.Annotations, "Getter") == nil && !annotatedOffsets[g.field.DeclLineSpan.Start] {
							annotatedOffsets[g.field.DeclLineSpan.Start] = true
							indent := cls.MemberIndent
							patches = append(patches, javaparse.TextPatch{
								Start:   g.field.DeclLineSpan.Start,
								End:     g.field.DeclLineSpan.Start,
								NewText: indent + "@Getter" + eol,
							})
						}
					}
					if anyApplied {
						classAddImports = append(classAddImports, "lombok.Getter")
						classAddedNames = append(classAddedNames, "@Getter")
					}
				}
			}
		}

		// 3. Setters -> @Setter
		addedSetter := false
		if want(AspectSetters) {
			setters := findTrivialSetters(cls)
			if len(setters) > 0 {
				eligible := mutableNonStaticFields(cls)
				allEligibleMatched := len(eligible) > 0 && len(setters) == len(eligible)
				if allEligibleMatched || hasClassAnno("Setter") || hasClassAnno("Data") {
					for _, st := range setters {
						patches = append(patches, javaparse.TextPatch{
							Start:   st.method.LineSpan.Start,
							End:     st.method.LineSpan.End,
							NewText: "",
						})
					}
					if !hasClassAnno("Setter") && !hasClassAnno("Data") {
						classAnnosToAdd = append(classAnnosToAdd, "@Setter")
						classAddImports = append(classAddImports, "lombok.Setter")
						classAddedNames = append(classAddedNames, "@Setter")
						addedSetter = true
					}
				} else {
					annotatedOffsets := make(map[int]bool)
					anyApplied := false
					for _, st := range setters {
						if st.field.MultiDeclar {
							continue
						}
						anyApplied = true
						patches = append(patches, javaparse.TextPatch{
							Start:   st.method.LineSpan.Start,
							End:     st.method.LineSpan.End,
							NewText: "",
						})
						if javaparse.FindLombokAnnotation(st.field.Annotations, "Setter") == nil && !annotatedOffsets[st.field.DeclLineSpan.Start] {
							annotatedOffsets[st.field.DeclLineSpan.Start] = true
							indent := cls.MemberIndent
							patches = append(patches, javaparse.TextPatch{
								Start:   st.field.DeclLineSpan.Start,
								End:     st.field.DeclLineSpan.Start,
								NewText: indent + "@Setter" + eol,
							})
						}
					}
					if anyApplied {
						classAddImports = append(classAddImports, "lombok.Setter")
						classAddedNames = append(classAddedNames, "@Setter")
					}
				}
			}
		}

		// 4. Constructors -> @NoArgsConstructor / @RequiredArgsConstructor / @AllArgsConstructor
		addedReqArgs := false
		if want(AspectConstructors) {
			for _, cMatch := range findAllTrivialConstructors(cls) {
				patches = append(patches, javaparse.TextPatch{
					Start:   cMatch.ctor.LineSpan.Start,
					End:     cMatch.ctor.LineSpan.End,
					NewText: "",
				})
				if !hasClassAnno(cMatch.annoName) {
					classAnnosToAdd = append(classAnnosToAdd, "@"+cMatch.annoName)
					classAddImports = append(classAddImports, javaparse.LombokFQNForSimpleName(cMatch.annoName))
					classAddedNames = append(classAddedNames, "@"+cMatch.annoName)
					if cMatch.annoName == "RequiredArgsConstructor" {
						addedReqArgs = true
					}
				}
			}
		}

		// 5. toString() -> @ToString (skipped on JPA @Entity to avoid introducing lazy-loading pitfalls)
		addedToString := false
		if want(AspectToString) && !isEntity {
			if ts := findTrivialToString(cls); ts != nil {
				patches = append(patches, javaparse.TextPatch{
					Start:   ts.LineSpan.Start,
					End:     ts.LineSpan.End,
					NewText: "",
				})
				if !hasClassAnno("ToString") && !hasClassAnno("Data") && !hasClassAnno("Value") {
					classAnnosToAdd = append(classAnnosToAdd, "@ToString")
					classAddImports = append(classAddImports, "lombok.ToString")
					classAddedNames = append(classAddedNames, "@ToString")
					addedToString = true
				}
			}
		}

		// 6. equals() & hashCode() -> @EqualsAndHashCode (skipped on JPA @Entity to avoid proxy/identity bugs)
		addedEq := false
		if want(AspectEqualsHash) && !isEntity {
			if eq, hc := findTrivialEqualsHashCode(cls); eq != nil && hc != nil {
				patches = append(patches,
					javaparse.TextPatch{Start: eq.LineSpan.Start, End: eq.LineSpan.End, NewText: ""},
					javaparse.TextPatch{Start: hc.LineSpan.Start, End: hc.LineSpan.End, NewText: ""},
				)
				// Also remove matching Lombok-style canEqual(Object) if present.
				for _, m := range cls.Methods {
					if m.Name == "canEqual" && len(m.Params) == 1 && m.ReturnType == "boolean" {
						patches = append(patches, javaparse.TextPatch{Start: m.LineSpan.Start, End: m.LineSpan.End, NewText: ""})
					}
				}
				if !hasClassAnno("EqualsAndHashCode") && !hasClassAnno("Data") && !hasClassAnno("Value") {
					classAnnosToAdd = append(classAnnosToAdd, "@EqualsAndHashCode")
					classAddImports = append(classAddImports, "lombok.EqualsAndHashCode")
					classAddedNames = append(classAddedNames, "@EqualsAndHashCode")
					addedEq = true
				}
				removeImports = append(removeImports, "java.util.Objects")
			}
		}

		// 7. Smart collapse to @Data when all 4 standard aspects are present (and NOT a JPA @Entity!).
		// Operate only on this class's own import/annotation slices so sibling classes' imports are never stripped.
		if opts.Aspect == AspectAll && !isEntity && addedGetter && addedSetter && addedToString && addedEq {
			classAnnosToAdd = slices.DeleteFunc(classAnnosToAdd, func(a string) bool {
				return a == "@Getter" || a == "@Setter" || a == "@ToString" || a == "@EqualsAndHashCode" || (addedReqArgs && a == "@RequiredArgsConstructor")
			})
			classAnnosToAdd = append([]string{"@Data"}, classAnnosToAdd...)
			classAddImports = slices.DeleteFunc(classAddImports, func(imp string) bool {
				return imp == "lombok.Getter" || imp == "lombok.Setter" || imp == "lombok.ToString" || imp == "lombok.EqualsAndHashCode" || (addedReqArgs && imp == "lombok.RequiredArgsConstructor")
			})
			classAddImports = append(classAddImports, "lombok.Data")
			classAddedNames = slices.DeleteFunc(classAddedNames, func(a string) bool {
				return a == "@Getter" || a == "@Setter" || a == "@ToString" || a == "@EqualsAndHashCode" || (addedReqArgs && a == "@RequiredArgsConstructor")
			})
			classAddedNames = append([]string{"@Data"}, classAddedNames...)
		}

		addImports = append(addImports, classAddImports...)
		addedAnnotations = append(addedAnnotations, classAddedNames...)

		// Emit class-level annotations before the class header.
		if len(classAnnosToAdd) > 0 {
			insPos := cls.Span.Start
			// Walk back to start of line so annotations align cleanly with cls.Indent.
			lineStart := insPos
			for lineStart > 0 && src[lineStart-1] != '\n' {
				lineStart--
			}
			var sb strings.Builder
			for _, a := range classAnnosToAdd {
				sb.WriteString(cls.Indent)
				sb.WriteString(a)
				sb.WriteString(eol)
			}
			patches = append(patches, javaparse.TextPatch{
				Start:   lineStart,
				End:     lineStart,
				NewText: sb.String(),
			})
		}
	}

	if len(patches) == 0 {
		return Result{NewText: src}
	}

	updated := javaparse.ApplyPatches(src, patches)

	// Only remove non-Lombok imports (like Objects or Logger) if they are truly unused in the updated file body.
	var safeRemove []string
	bodyAfterImports := bodyAfterLastImport(updated)
	for _, imp := range removeImports {
		simple := imp[strings.LastIndex(imp, ".")+1:]
		if !containsIdentifier(bodyAfterImports, simple) {
			safeRemove = append(safeRemove, imp)
		}
	}
	updated = javaparse.UpdateImports(updated, addImports, safeRemove)

	dedupAnnos := dedupStrings(addedAnnotations)
	return Result{
		Changed:     updated != src,
		NewText:     updated,
		Summary:     fmt.Sprintf("Refactored to Lombok (%s)", strings.Join(dedupAnnos, ", ")),
		Annotations: dedupAnnos,
	}
}

type fieldMethodMatch struct {
	field  model.FieldDecl
	method model.MethodDecl
}

func nonStaticFields(cls *model.ClassDecl) []model.FieldDecl {
	var out []model.FieldDecl
	for _, f := range cls.Fields {
		if !f.IsStatic() {
			out = append(out, f)
		}
	}
	return out
}

func mutableNonStaticFields(cls *model.ClassDecl) []model.FieldDecl {
	var out []model.FieldDecl
	for _, f := range cls.Fields {
		if !f.IsStatic() && !f.IsFinal() {
			out = append(out, f)
		}
	}
	return out
}

func findTrivialGetters(cls *model.ClassDecl) []fieldMethodMatch {
	var matches []fieldMethodMatch
	fieldsByName := make(map[string]model.FieldDecl, len(cls.Fields))
	for _, f := range cls.Fields {
		if !f.IsStatic() {
			fieldsByName[f.Name] = f
		}
	}
	for _, m := range cls.Methods {
		if m.IsStatic() || !m.HasBody || len(m.Params) != 0 || m.Visibility() != "public" {
			continue
		}
		if hasNonOverrideAnnotation(m.Annotations) {
			continue
		}
		f, ok := matchGetterField(m, fieldsByName)
		if !ok {
			continue
		}
		if IsTrivialGetterBody(m.Body, f.Name) {
			matches = append(matches, fieldMethodMatch{field: f, method: m})
		}
	}
	return matches
}

func matchGetterField(m model.MethodDecl, fieldsByName map[string]model.FieldDecl) (model.FieldDecl, bool) {
	var cand string
	if strings.HasPrefix(m.Name, "get") && len(m.Name) > 3 {
		cand = lowerFirst(m.Name[3:])
	} else if strings.HasPrefix(m.Name, "is") && len(m.Name) > 2 && m.ReturnType == "boolean" {
		if f, ok := fieldsByName[m.Name]; ok && f.Type == "boolean" {
			return f, true
		}
		cand = lowerFirst(m.Name[2:])
	} else {
		return model.FieldDecl{}, false
	}
	f, ok := fieldsByName[cand]
	if !ok || f.Type != m.ReturnType {
		return model.FieldDecl{}, false
	}
	return f, true
}

// IsTrivialGetterBody reports whether body is strictly `return field;` or `return this.field;`.
func IsTrivialGetterBody(body, fieldName string) bool {
	norm := normalizeBody(body)
	return norm == "return "+fieldName+";" || norm == "return this."+fieldName+";"
}

func findTrivialSetters(cls *model.ClassDecl) []fieldMethodMatch {
	var matches []fieldMethodMatch
	fieldsByName := make(map[string]model.FieldDecl, len(cls.Fields))
	for _, f := range cls.Fields {
		if !f.IsStatic() && !f.IsFinal() {
			fieldsByName[f.Name] = f
		}
	}
	for _, m := range cls.Methods {
		if m.IsStatic() || !m.HasBody || len(m.Params) != 1 || m.Visibility() != "public" {
			continue
		}
		if m.ReturnType != "void" {
			continue
		}
		if hasNonOverrideAnnotation(m.Annotations) {
			continue
		}
		if !strings.HasPrefix(m.Name, "set") || len(m.Name) <= 3 {
			continue
		}
		cand := lowerFirst(m.Name[3:])
		f, ok := fieldsByName[cand]
		if !ok {
			// Also check boolean field named isActive with setActive(boolean)
			if bf, ok2 := fieldsByName["is"+m.Name[3:]]; ok2 && bf.Type == "boolean" {
				f = bf
				ok = true
			}
		}
		if !ok || f.Type != m.Params[0].Type {
			continue
		}
		if IsTrivialSetterBody(m.Body, f.Name, m.Params[0].Name) {
			matches = append(matches, fieldMethodMatch{field: f, method: m})
		}
	}
	return matches
}

// IsTrivialSetterBody reports whether body is strictly `this.field = param;` or `field = param;`.
func IsTrivialSetterBody(body, fieldName, paramName string) bool {
	norm := normalizeBody(body)
	return norm == "this."+fieldName+" = "+paramName+";" ||
		norm == "this."+fieldName+"="+paramName+";" ||
		norm == fieldName+" = "+paramName+";" ||
		norm == fieldName+"="+paramName+";"
}

type ctorMatch struct {
	ctor     model.ConstructorDecl
	annoName string
}

func findTrivialConstructor(cls *model.ClassDecl) (*model.ConstructorDecl, string) {
	all := findAllTrivialConstructors(cls)
	if len(all) == 0 {
		return nil, ""
	}
	return &all[0].ctor, all[0].annoName
}

func findAllTrivialConstructors(cls *model.ClassDecl) []ctorMatch {
	var out []ctorMatch
	reqFields := make([]model.FieldDecl, 0)
	allFields := make([]model.FieldDecl, 0)
	for _, f := range cls.Fields {
		if f.IsStatic() {
			continue
		}
		if !(f.IsFinal() && f.HasInit) {
			allFields = append(allFields, f)
		}
		if (f.IsFinal() && !f.HasInit) || (javaparse.HasNonNullAnnotation(f) && !(f.IsFinal() && f.HasInit)) {
			reqFields = append(reqFields, f)
		}
	}

	for _, ct := range cls.Constructors {
		if ct.Visibility() != "public" || len(ct.Annotations) > 0 {
			continue
		}
		norm := normalizeBody(ct.Body)
		if len(ct.Params) == 0 && (norm == "" || norm == "super();") {
			out = append(out, ctorMatch{ctor: ct, annoName: "NoArgsConstructor"})
			continue
		}
		if len(reqFields) > 0 && ctorMatchesFields(ct, reqFields) && len(reqFields) != len(allFields) {
			out = append(out, ctorMatch{ctor: ct, annoName: "RequiredArgsConstructor"})
			continue
		}
		if len(allFields) > 0 && ctorMatchesFields(ct, allFields) {
			// If every field is final/required (e.g. Spring service with private final deps), prefer @RequiredArgsConstructor!
			if len(reqFields) == len(allFields) {
				out = append(out, ctorMatch{ctor: ct, annoName: "RequiredArgsConstructor"})
			} else {
				out = append(out, ctorMatch{ctor: ct, annoName: "AllArgsConstructor"})
			}
		}
	}
	return out
}

func ctorMatchesFields(ct model.ConstructorDecl, fields []model.FieldDecl) bool {
	if len(ct.Params) != len(fields) {
		return false
	}
	for i, f := range fields {
		if ct.Params[i].Type != f.Type {
			return false
		}
	}
	// Verify body consists solely of field assignments matching parameters.
	stmts := splitStatements(normalizeBody(ct.Body))
	if len(stmts) != len(fields) {
		return false
	}
	assigned := make(map[string]bool, len(fields))
	for i, f := range fields {
		pName := ct.Params[i].Name
		want1 := "this." + f.Name + " = " + pName
		want2 := "this." + f.Name + "=" + pName
		want3 := f.Name + " = " + pName
		want4 := f.Name + "=" + pName
		matched := false
		for _, st := range stmts {
			if st == want1 || st == want2 || st == want3 || st == want4 {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
		assigned[f.Name] = true
	}
	return len(assigned) == len(fields)
}

func eligibleToStringFields(cls *model.ClassDecl) []model.FieldDecl {
	var out []model.FieldDecl
	for _, f := range cls.Fields {
		if f.IsStatic() || strings.HasPrefix(f.Name, "$") {
			continue
		}
		out = append(out, f)
	}
	return out
}

func eligibleEqualsFields(cls *model.ClassDecl) []model.FieldDecl {
	var out []model.FieldDecl
	for _, f := range cls.Fields {
		if f.IsStatic() || f.IsTransient() || strings.HasPrefix(f.Name, "$") {
			continue
		}
		out = append(out, f)
	}
	return out
}

func findTrivialToString(cls *model.ClassDecl) *model.MethodDecl {
	expectedFields := eligibleToStringFields(cls)
	expectedMap := make(map[string]model.FieldDecl, len(expectedFields))
	for _, f := range expectedFields {
		expectedMap[f.Name] = f
	}

	for i := range cls.Methods {
		m := &cls.Methods[i]
		if m.Name != "toString" || len(m.Params) != 0 || m.ReturnType != "String" || !m.HasBody || m.Visibility() != "public" {
			continue
		}
		if hasNonOverrideAnnotation(m.Annotations) {
			continue
		}
		norm := normalizeBody(m.Body)
		if len(splitStatements(norm)) != 1 || !strings.HasPrefix(norm, "return ") || !strings.HasSuffix(norm, ";") {
			continue
		}
		expr := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(norm, "return "), ";"))
		if !isStrictFullFieldToStringExpr(expr, cls.Name, expectedMap) {
			continue
		}
		return m
	}
	return nil
}

func isStrictFullFieldToStringExpr(expr, className string, expectedFields map[string]model.FieldDecl) bool {
	parts := splitConcatOperands(expr)
	if len(parts) == 0 {
		return false
	}
	// First operand must be a string literal starting with "<ClassName>(" or "<ClassName>{".
	firstLit, ok := unquoteJavaString(parts[0])
	if !ok {
		return false
	}
	if !strings.HasPrefix(firstLit, className+"(") && !strings.HasPrefix(firstLit, className+"{") {
		return false
	}
	// Last operand must be a string literal ending with ")" or "}".
	lastLit, ok := unquoteJavaString(parts[len(parts)-1])
	if !ok || (!strings.HasSuffix(lastLit, ")") && !strings.HasSuffix(lastLit, "}")) {
		return false
	}

	// Empty-fields class: strictly `"ClassName()"` or `"ClassName{}"`.
	if len(expectedFields) == 0 {
		return len(parts) == 1 && (firstLit == className+"()" || firstLit == className+"{}")
	}

	seen := make(map[string]bool, len(expectedFields))
	for idx, p := range parts {
		if lit, isStr := unquoteJavaString(p); isStr {
			if !isAllowedToStringLiteral(lit, className, expectedFields, idx == 0, idx == len(parts)-1) {
				return false
			}
			continue
		}
		fname, valid := matchSimpleFieldAccess(p, expectedFields)
		if !valid {
			return false
		}
		seen[fname] = true
	}
	return len(seen) == len(expectedFields)
}

func isAllowedToStringLiteral(lit, className string, fields map[string]model.FieldDecl, isFirst, isLast bool) bool {
	s := lit
	if isFirst {
		if strings.HasPrefix(s, className+"(") {
			s = strings.TrimPrefix(s, className+"(")
		} else if strings.HasPrefix(s, className+"{") {
			s = strings.TrimPrefix(s, className+"{")
		} else {
			return false
		}
	}
	if isLast {
		s = strings.TrimSuffix(s, ")")
		s = strings.TrimSuffix(s, "}")
		s = strings.TrimSuffix(s, "'")
		return strings.TrimSpace(s) == ""
	}
	// Strip standard separator tokens: `, `, optional closing `'` from previous string field, optional opening `'` before next value.
	s = strings.TrimPrefix(s, "'")
	s = strings.TrimPrefix(s, ",")
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "'")
	if s == "" {
		return true
	}
	if strings.HasSuffix(s, "=") {
		label := strings.TrimSpace(strings.TrimSuffix(s, "="))
		_, ok := fields[label]
		return ok
	}
	return false
}

func matchSimpleFieldAccess(expr string, fields map[string]model.FieldDecl) (string, bool) {
	e := strings.TrimSpace(expr)
	// Allow Arrays.toString(...) / Arrays.deepToString(...) wrapping a field access.
	for _, prefix := range []string{"java.util.Arrays.toString(", "java.util.Arrays.deepToString(", "Arrays.toString(", "Arrays.deepToString("} {
		if strings.HasPrefix(e, prefix) && strings.HasSuffix(e, ")") {
			e = strings.TrimSpace(e[len(prefix) : len(e)-1])
			break
		}
	}
	e = strings.TrimPrefix(e, "this.")
	if _, ok := fields[e]; ok {
		return e, true
	}
	// Allow standard getter calls: getField() / isField()
	if strings.HasSuffix(e, "()") {
		mName := strings.TrimSuffix(e, "()")
		if strings.HasPrefix(mName, "get") && len(mName) > 3 {
			cand := lowerFirst(mName[3:])
			if _, ok := fields[cand]; ok {
				return cand, true
			}
		}
		if strings.HasPrefix(mName, "is") && len(mName) > 2 {
			if _, ok := fields[mName]; ok {
				return mName, true
			}
			cand := lowerFirst(mName[2:])
			if _, ok := fields[cand]; ok {
				return cand, true
			}
		}
	}
	return "", false
}

func splitConcatOperands(expr string) []string {
	var out []string
	start := 0
	paren := 0
	inStr := false
	inChar := false
	for i := 0; i < len(expr); i++ {
		c := expr[i]
		if inStr {
			if c == '\\' && i+1 < len(expr) {
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		if inChar {
			if c == '\\' && i+1 < len(expr) {
				i++
				continue
			}
			if c == '\'' {
				inChar = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '\'':
			inChar = true
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '+':
			if paren == 0 {
				out = append(out, strings.TrimSpace(expr[start:i]))
				start = i + 1
			}
		}
	}
	out = append(out, strings.TrimSpace(expr[start:]))
	return out
}

func unquoteJavaString(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", false
	}
	// Make sure there is no unescaped closing quote earlier in the token.
	for i := 1; i < len(s)-1; i++ {
		if s[i] == '\\' && i+1 < len(s)-1 {
			i++
			continue
		}
		if s[i] == '"' {
			return "", false
		}
	}
	return s[1 : len(s)-1], true
}

var customLogicTokensRe = regexp.MustCompile(`\b(equalsIgnoreCase|compareTo|compareToIgnoreCase|toLowerCase|toUpperCase|trim|matches|contains|startsWith|endsWith|isEmpty|isBlank|getClass\(\)\.hashCode)\b`)

func findTrivialEqualsHashCode(cls *model.ClassDecl) (*model.MethodDecl, *model.MethodDecl) {
	expectedFields := eligibleEqualsFields(cls)
	expectedMap := make(map[string]model.FieldDecl, len(expectedFields))
	for _, f := range expectedFields {
		expectedMap[f.Name] = f
	}

	var eq, hc *model.MethodDecl
	for i := range cls.Methods {
		m := &cls.Methods[i]
		if !m.HasBody || m.Visibility() != "public" || hasNonOverrideAnnotation(m.Annotations) {
			continue
		}
		if m.Name == "equals" && len(m.Params) == 1 && m.ReturnType == "boolean" && m.Params[0].Type == "Object" {
			if isStrictFullFieldEquals(m, cls.Name, expectedMap) {
				eq = m
			}
		}
		if m.Name == "hashCode" && len(m.Params) == 0 && m.ReturnType == "int" {
			if isStrictFullFieldHashCode(m, expectedMap) {
				hc = m
			}
		}
	}
	return eq, hc
}

func isStrictFullFieldEquals(m *model.MethodDecl, className string, expectedFields map[string]model.FieldDecl) bool {
	norm := normalizeBody(m.Body)
	pName := m.Params[0].Name
	if !strings.Contains(norm, "if (this == "+pName+")") && !strings.Contains(norm, "if ("+pName+" == this)") {
		return false
	}
	if !strings.Contains(norm, "instanceof "+className) && !strings.Contains(norm, "getClass()") {
		return false
	}
	// Reject any custom string/value comparison or conditional business-key logic (e.g. `id != null && ...`, ternary `?:`).
	if customLogicTokensRe.MatchString(norm) || strings.Contains(norm, "?") {
		return false
	}
	// Reject field-level null guards (like `id != null` / `this.id != null`); allow only parameter null check `o == null`.
	for fName := range expectedFields {
		if strings.Contains(norm, fName+" != null") || strings.Contains(norm, fName+" == null") ||
			strings.Contains(norm, fName+"!=null") || strings.Contains(norm, fName+"==null") {
			return false
		}
	}
	// Verify every eligible field is referenced in equals().
	for fName := range expectedFields {
		getter1 := "get" + upperFirst(fName) + "()"
		getter2 := "is" + upperFirst(fName) + "()"
		if !containsIdentifier(norm, fName) && !strings.Contains(norm, getter1) && !strings.Contains(norm, getter2) {
			return false
		}
	}
	return true
}

func isStrictFullFieldHashCode(m *model.MethodDecl, expectedFields map[string]model.FieldDecl) bool {
	norm := normalizeBody(m.Body)
	if customLogicTokensRe.MatchString(norm) {
		return false
	}
	if len(expectedFields) == 0 {
		return norm == "return 1;" || norm == "return Objects.hash();" || norm == "return 0;"
	}
	// Case 1: Single-line `return Objects.hash(f1, f2, ...);`
	if strings.HasPrefix(norm, "return Objects.hash(") && strings.HasSuffix(norm, ");") && len(splitStatements(norm)) == 1 {
		inner := strings.TrimSuffix(strings.TrimPrefix(norm, "return Objects.hash("), ");")
		args := splitTopLevelComma(inner)
		if len(args) != len(expectedFields) {
			return false
		}
		seen := make(map[string]bool, len(expectedFields))
		for _, a := range args {
			a = strings.TrimSpace(a)
			for _, prefix := range []string{"java.util.Arrays.hashCode(", "java.util.Arrays.deepHashCode(", "Arrays.hashCode(", "Arrays.deepHashCode("} {
				if strings.HasPrefix(a, prefix) && strings.HasSuffix(a, ")") {
					a = strings.TrimSpace(a[len(prefix) : len(a)-1])
					break
				}
			}
			fname, ok := matchSimpleFieldAccess(a, expectedFields)
			if !ok {
				return false
			}
			seen[fname] = true
		}
		return len(seen) == len(expectedFields)
	}
	// Case 2: Classic prime accumulation (`PRIME` or `31 *`) covering all eligible fields.
	if strings.Contains(norm, "PRIME") || strings.Contains(norm, "31 *") {
		for fName := range expectedFields {
			getter1 := "get" + upperFirst(fName) + "()"
			getter2 := "is" + upperFirst(fName) + "()"
			if !containsIdentifier(norm, fName) && !strings.Contains(norm, getter1) && !strings.Contains(norm, getter2) {
				return false
			}
		}
		return true
	}
	return false
}

func splitTopLevelComma(s string) []string {
	var out []string
	start := 0
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

func upperFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

var (
	slf4jInitRe  = regexp.MustCompile(`^(?:org\.slf4j\.)?LoggerFactory\.getLogger\(([^)]+)\)$`)
	log4j2InitRe = regexp.MustCompile(`^(?:org\.apache\.logging\.log4j\.)?LogManager\.getLogger\(([^)]+)\)$`)
	julInitRe    = regexp.MustCompile(`^(?:java\.util\.logging\.)?Logger\.getLogger\(([^)]+)\)$`)
)

func findLoggerField(jf *model.JavaFile, cls *model.ClassDecl, cfg config.EffectiveConfig) (*model.FieldDecl, string, string) {
	wantName := cfg.LogFieldName
	if wantName == "" {
		wantName = "log"
	}
	for i := range cls.Fields {
		f := &cls.Fields[i]
		if f.Name != wantName || !f.IsFinal() || !f.HasInit {
			continue
		}
		if cfg.LogFieldIsStatic && !f.IsStatic() {
			continue
		}
		if f.Type != "Logger" && f.Type != "org.slf4j.Logger" && f.Type != "org.apache.logging.log4j.Logger" && f.Type != "java.util.logging.Logger" {
			continue
		}
		initExpr := strings.TrimSpace(f.Initializer)
		if m := slf4jInitRe.FindStringSubmatch(initExpr); len(m) == 2 {
			if topic, ok := extractLoggerTopic(m[1], cls.Name); ok {
				return f, "Slf4j", topic
			}
		}
		if m := log4j2InitRe.FindStringSubmatch(initExpr); len(m) == 2 {
			if topic, ok := extractLoggerTopic(m[1], cls.Name); ok {
				return f, "Log4j2", topic
			}
		}
		if m := julInitRe.FindStringSubmatch(initExpr); len(m) == 2 {
			if topic, ok := extractLoggerTopic(m[1], cls.Name); ok {
				return f, "Log", topic
			}
		}
	}
	return nil, "", ""
}

func extractLoggerTopic(arg, className string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if arg == className+".class" || arg == className+".class.getName()" {
		return "", true
	}
	if len(arg) >= 2 && arg[0] == '"' && arg[len(arg)-1] == '"' {
		return arg[1 : len(arg)-1], true
	}
	// Non-self class literal (e.g. OtherClass.class) or dynamic expression would change logger name semantics.
	return "", false
}

func hasNonOverrideAnnotation(annos []model.Annotation) bool {
	for _, a := range annos {
		if a.SimpleName != "Override" && a.SimpleName != "Generated" {
			return true
		}
	}
	return false
}

func lowerFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

func normalizeBody(body string) string {
	return strings.Join(strings.Fields(body), " ")
}

func splitStatements(normBody string) []string {
	var out []string
	for _, part := range strings.Split(normBody, ";") {
		p := strings.TrimSpace(part)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func bodyAfterLastImport(src string) string {
	jf := javaparse.Parse("", src)
	if len(jf.Imports) > 0 {
		return src[jf.Imports[len(jf.Imports)-1].Span.End:]
	}
	return src
}

func containsIdentifier(s, ident string) bool {
	if ident == "" {
		return false
	}
	idx := 0
	for {
		found := strings.Index(s[idx:], ident)
		if found < 0 {
			return false
		}
		abs := idx + found
		beforeOK := abs == 0 || !isIdentRune(rune(s[abs-1]))
		afterPos := abs + len(ident)
		afterOK := afterPos >= len(s) || !isIdentRune(rune(s[afterPos]))
		if beforeOK && afterOK {
			return true
		}
		idx = abs + len(ident)
	}
}

func isIdentRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$'
}

func dedupStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
