package delombok

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/javaparse"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

// Options controls Delombok code generation.
type Options struct {
	Config   config.EffectiveConfig
	Settings model.Settings
}

// Result describes the outcome of a Delombok transformation.
type Result struct {
	Changed  bool
	NewText  string
	Summary  string
	Expanded []string // human-readable names of annotations expanded
}

// DelombokFile expands all supported Lombok annotations across every class in the file.
func DelombokFile(src string, opts Options) Result {
	jf := javaparse.Parse("", src)
	if len(jf.AllClasses) == 0 {
		return Result{NewText: src}
	}
	return delombokClasses(jf, jf.AllClasses, nil, opts)
}

// DelombokClassAtOffset expands all supported Lombok annotations on the class containing offset.
func DelombokClassAtOffset(src string, offset int, opts Options) Result {
	jf := javaparse.Parse("", src)
	cls := jf.FindClassAtOffset(offset)
	if cls == nil {
		return Result{NewText: src}
	}
	return delombokClasses(jf, []*model.ClassDecl{cls}, nil, opts)
}

// DelombokAnnotationAtOffset expands only the Lombok annotation under offset (class-level or field-level).
// If the caret is not directly on a Lombok annotation, returns Changed=false.
func DelombokAnnotationAtOffset(src string, offset int, opts Options) Result {
	jf := javaparse.Parse("", src)
	cls, field, ann := jf.FindAnnotationAtOffset(offset)
	if cls == nil || ann == nil || !javaparse.IsDelombokableAnnotation(*ann) {
		return Result{NewText: src}
	}
	if field != nil {
		return delombokFieldAnnotation(jf, cls, field, ann, opts)
	}
	only := map[string]bool{ann.SimpleName: true}
	return delombokClasses(jf, []*model.ClassDecl{cls}, only, opts)
}

// DelombokSpecificAnnotation expands a single named class-level annotation on the class at offset.
func DelombokSpecificAnnotation(src string, className string, annotationSimpleName string, opts Options) Result {
	jf := javaparse.Parse("", src)
	var target *model.ClassDecl
	for _, c := range jf.AllClasses {
		if c.Name == className {
			target = c
			break
		}
	}
	if target == nil {
		return Result{NewText: src}
	}
	only := map[string]bool{annotationSimpleName: true}
	return delombokClasses(jf, []*model.ClassDecl{target}, only, opts)
}

type accessorOpts struct {
	chain          bool
	fluent         bool
	makeFinal      bool
	prefix         []string
	capitalization string
	noIsPrefix     bool
}

func resolveAccessors(cls *model.ClassDecl, field *model.FieldDecl, cfg config.EffectiveConfig) accessorOpts {
	a := accessorOpts{
		chain:          cfg.AccessorsChain,
		fluent:         cfg.AccessorsFluent,
		makeFinal:      cfg.AccessorsMakeFinal,
		prefix:         slices.Clone(cfg.AccessorsPrefix),
		capitalization: cfg.AccessorsCapitalization,
		noIsPrefix:     cfg.GetterNoIsPrefix,
	}
	applyAnno := func(ann *model.Annotation) {
		if ann == nil {
			return
		}
		if v, ok := javaparse.ParseBoolArg(*ann, "chain", a.chain); ok {
			a.chain = v
		}
		if v, ok := javaparse.ParseBoolArg(*ann, "fluent", a.fluent); ok {
			a.fluent = v
		}
		if v, ok := javaparse.ParseBoolArg(*ann, "makeFinal", a.makeFinal); ok {
			a.makeFinal = v
		}
		if ps := javaparse.ParseStringListArg(*ann, "prefix"); len(ps) > 0 {
			a.prefix = ps
		}
	}
	if cls != nil {
		applyAnno(javaparse.FindLombokAnnotation(cls.Annotations, "Accessors"))
	}
	if field != nil {
		applyAnno(javaparse.FindLombokAnnotation(field.Annotations, "Accessors"))
	}
	return a
}

func delombokFieldAnnotation(jf *model.JavaFile, cls *model.ClassDecl, field *model.FieldDecl, ann *model.Annotation, opts Options) Result {
	if ann.SimpleName != "Getter" && ann.SimpleName != "Setter" {
		return Result{NewText: jf.Text}
	}
	eol := model.DetectLineEnding(jf.Text)
	unitIndent := model.DetectIndent(jf.Text, opts.Settings.DelombokIndent)
	memberIndent := cls.Indent + unitIndent
	if cls.MemberIndent != "" && opts.Settings.DelombokIndent == "auto" {
		memberIndent = cls.MemberIndent
	}
	addGen := opts.Config.EffectiveAddGenerated(opts.Settings)
	acc := resolveAccessors(cls, field, opts.Config)

	var gen string
	switch ann.SimpleName {
	case "Getter":
		vis, isNone := javaparse.ParseAccessLevel(*ann, "value")
		if isNone {
			return Result{NewText: jf.Text}
		}
		if !hasMethodWithSig(cls, getterName(*field, acc), 0) {
			gen = generateGetter(*field, vis, acc, memberIndent, unitIndent, eol, addGen)
		}
	case "Setter":
		if field.IsFinal() {
			return Result{NewText: jf.Text}
		}
		vis, isNone := javaparse.ParseAccessLevel(*ann, "value")
		if isNone {
			return Result{NewText: jf.Text}
		}
		if !hasMethodWithSig(cls, setterName(*field, acc), 1) {
			gen = generateSetter(cls, *field, vis, acc, opts.Config.NonNullExceptionType, memberIndent, unitIndent, eol, addGen)
		}
	}

	var patches []javaparse.TextPatch
	patches = append(patches, removeAnnotationPatch(jf.Text, *ann))
	if gen != "" {
		var sb strings.Builder
		before := jf.Text[:cls.CloseBrace]
		if !strings.HasSuffix(before, "\n\n") && !strings.HasSuffix(before, "\r\n\r\n") {
			if strings.HasSuffix(before, "\n") {
				sb.WriteString(eol)
			} else {
				sb.WriteString(eol)
				sb.WriteString(eol)
			}
		}
		sb.WriteString(gen)
		sb.WriteString(cls.Indent)
		lineStart := cls.CloseBrace
		for lineStart > 0 && (jf.Text[lineStart-1] == ' ' || jf.Text[lineStart-1] == '\t') {
			lineStart--
		}
		patches = append(patches, javaparse.TextPatch{
			Start:   lineStart,
			End:     cls.CloseBrace,
			NewText: sb.String(),
		})
	}
	updated := javaparse.ApplyPatches(jf.Text, patches)
	var addImports []string
	if addGen {
		addImports = append(addImports, "lombok.Generated")
	}
	updated = javaparse.UpdateImports(updated, addImports, nil)
	updated = javaparse.PruneUnusedLombokImports(updated, []string{javaparse.LombokFQNForSimpleName(ann.SimpleName)})

	return Result{
		Changed:  updated != jf.Text,
		NewText:  updated,
		Summary:  fmt.Sprintf("Delomboked @%s on field %s.%s", ann.SimpleName, cls.Name, field.Name),
		Expanded: []string{"@" + ann.SimpleName},
	}
}

func delombokClasses(jf *model.JavaFile, classes []*model.ClassDecl, only map[string]bool, opts Options) Result {
	src := jf.Text
	eol := model.DetectLineEnding(src)
	unitIndent := model.DetectIndent(src, opts.Settings.DelombokIndent)
	addGen := opts.Config.EffectiveAddGenerated(opts.Settings)

	var patches []javaparse.TextPatch
	var addImports []string
	var removeCandidateImports []string
	var expandedNames []string

	for _, cls := range classes {
		if cls.Kind != "class" {
			continue
		}
		memberIndent := cls.Indent + unitIndent
		if cls.MemberIndent != "" && opts.Settings.DelombokIndent == "auto" {
			memberIndent = cls.MemberIndent
		}

		// Determine which annotations on this class (and its fields) will be expanded.
		hasAnno := func(name string) *model.Annotation {
			ann := javaparse.FindLombokAnnotation(cls.Annotations, name)
			if ann == nil {
				return nil
			}
			if only != nil && !only[name] {
				return nil
			}
			return ann
		}

		dataAnno := hasAnno("Data")
		valueAnno := hasAnno("Value")
		getterAnno := hasAnno("Getter")
		setterAnno := hasAnno("Setter")
		toStringAnno := hasAnno("ToString")
		eqAnno := hasAnno("EqualsAndHashCode")
		noArgsAnno := hasAnno("NoArgsConstructor")
		allArgsAnno := hasAnno("AllArgsConstructor")
		reqArgsAnno := hasAnno("RequiredArgsConstructor")
		builderAnno := hasAnno("Builder")
		slf4jAnno := hasAnno("Slf4j")
		log4j2Anno := hasAnno("Log4j2")
		logAnno := hasAnno("Log")

		// Track original unfiltered constructor-generating annotations so single-annotation
		// Delombok (when only != nil) never emits a duplicate constructor alongside sibling annotations.
		origValue := javaparse.FindLombokAnnotation(cls.Annotations, "Value")
		origNoArgs := javaparse.FindLombokAnnotation(cls.Annotations, "NoArgsConstructor")
		origAllArgs := javaparse.FindLombokAnnotation(cls.Annotations, "AllArgsConstructor")
		origReqArgs := javaparse.FindLombokAnnotation(cls.Annotations, "RequiredArgsConstructor")

		// Check field-level @Getter / @Setter when expanding full class (only == nil).
		hasFieldGetterSetter := false
		if only == nil {
			for _, f := range cls.Fields {
				if ga := javaparse.FindLombokAnnotation(f.Annotations, "Getter"); ga != nil {
					if _, isNone := javaparse.ParseAccessLevel(*ga, "value"); !isNone {
						hasFieldGetterSetter = true
					}
				}
				if sa := javaparse.FindLombokAnnotation(f.Annotations, "Setter"); sa != nil {
					if _, isNone := javaparse.ParseAccessLevel(*sa, "value"); !isNone {
						hasFieldGetterSetter = true
					}
				}
			}
		}

		if dataAnno == nil && valueAnno == nil && getterAnno == nil && setterAnno == nil &&
			toStringAnno == nil && eqAnno == nil && noArgsAnno == nil && allArgsAnno == nil &&
			reqArgsAnno == nil && builderAnno == nil && slf4jAnno == nil && log4j2Anno == nil &&
			logAnno == nil && !hasFieldGetterSetter {
			continue
		}

		var topMembers []string
		var bottomMembers []string
		generatedMethods := make(map[string]bool) // "name/arity" to prevent duplicates
		generatedCtors := make(map[int]bool)      // arity

		for _, m := range cls.Methods {
			generatedMethods[fmt.Sprintf("%s/%d", m.Name, len(m.Params))] = true
		}
		for _, ct := range cls.Constructors {
			generatedCtors[len(ct.Params)] = true
		}
		if origNoArgs != nil && noArgsAnno == nil {
			generatedCtors[0] = true
		}
		if origAllArgs != nil && allArgsAnno == nil {
			generatedCtors[len(allArgsFields(cls))] = true
		}
		if origReqArgs != nil && reqArgsAnno == nil {
			generatedCtors[len(requiredFields(cls, origValue != nil))] = true
		}
		if origValue != nil && valueAnno == nil {
			generatedCtors[len(allArgsFields(cls))] = true
		}

		recordExpanded := func(ann *model.Annotation) {
			if ann == nil {
				return
			}
			patches = append(patches, removeAnnotationPatch(src, *ann))
			if fqn := javaparse.LombokFQNForSimpleName(ann.SimpleName); fqn != "" {
				removeCandidateImports = append(removeCandidateImports, fqn)
			}
			tag := "@" + ann.SimpleName
			if !slices.Contains(expandedNames, tag) {
				expandedNames = append(expandedNames, tag)
			}
		}

		// 1. Logging annotations (@Slf4j, @Log4j2, @Log)
		if slf4jAnno != nil {
			recordExpanded(slf4jAnno)
			topMembers = append(topMembers, generateLoggerField(cls, slf4jAnno, "slf4j", opts.Config, memberIndent, eol))
			addImports = append(addImports, "org.slf4j.Logger", "org.slf4j.LoggerFactory")
		}
		if log4j2Anno != nil {
			recordExpanded(log4j2Anno)
			topMembers = append(topMembers, generateLoggerField(cls, log4j2Anno, "log4j2", opts.Config, memberIndent, eol))
			addImports = append(addImports, "org.apache.logging.log4j.Logger", "org.apache.logging.log4j.LogManager")
		}
		if logAnno != nil {
			recordExpanded(logAnno)
			topMembers = append(topMembers, generateLoggerField(cls, logAnno, "jul", opts.Config, memberIndent, eol))
			addImports = append(addImports, "java.util.logging.Logger")
		}

		// 2. @Value makes class final (unless @NonFinal) and non-static fields private final.
		isValueExpansion := valueAnno != nil
		if isValueExpansion {
			if !cls.IsFinal() && javaparse.FindLombokAnnotation(cls.Annotations, "NonFinal") == nil {
				if classKwIdx := findClassKeywordOffset(src, cls); classKwIdx >= 0 {
					patches = append(patches, javaparse.TextPatch{
						Start:   classKwIdx,
						End:     classKwIdx,
						NewText: "final ",
					})
				}
			}
			for _, f := range cls.Fields {
				if f.IsStatic() || f.MultiDeclar {
					continue
				}
				if javaparse.FindLombokAnnotation(f.Annotations, "NonFinal") != nil {
					continue
				}
				if p, ok := makeFieldPrivateFinalPatch(src, f); ok {
					patches = append(patches, p)
				}
			}
		}

		// 3. Constructors (@NoArgsConstructor, @RequiredArgsConstructor, @AllArgsConstructor, plus @Data/@Value/@Builder implied constructors)
		if noArgsAnno != nil {
			recordExpanded(noArgsAnno)
			if !generatedCtors[0] {
				generatedCtors[0] = true
				bottomMembers = append(bottomMembers, generateNoArgsConstructor(cls, noArgsAnno, memberIndent, unitIndent, eol, addGen))
			}
		}

		wantReqArgs := reqArgsAnno != nil || (dataAnno != nil && origAllArgs == nil && origNoArgs == nil && origReqArgs == nil && origValue == nil)
		if reqArgsAnno != nil {
			recordExpanded(reqArgsAnno)
		}
		if wantReqArgs {
			reqFields := requiredFields(cls, isValueExpansion)
			if !generatedCtors[len(reqFields)] {
				generatedCtors[len(reqFields)] = true
				sourceAnno := reqArgsAnno
				if sourceAnno == nil {
					sourceAnno = dataAnno
				}
				bottomMembers = append(bottomMembers, generateFieldsConstructor(cls, reqFields, sourceAnno, opts.Config.NonNullExceptionType, memberIndent, unitIndent, eol, addGen))
			}
		}

		wantAllArgs := allArgsAnno != nil || isValueExpansion || (builderAnno != nil && !generatedCtors[len(allArgsFields(cls))])
		if allArgsAnno != nil {
			recordExpanded(allArgsAnno)
		}
		if wantAllArgs {
			fields := allArgsFields(cls)
			if !generatedCtors[len(fields)] {
				generatedCtors[len(fields)] = true
				sourceAnno := allArgsAnno
				if sourceAnno == nil {
					sourceAnno = valueAnno
				}
				bottomMembers = append(bottomMembers, generateFieldsConstructor(cls, fields, sourceAnno, opts.Config.NonNullExceptionType, memberIndent, unitIndent, eol, addGen))
			}
		}

		// 4. @Getter (from @Getter, @Data, @Value, or field-level @Getter)
		wantClassGetter := getterAnno != nil || dataAnno != nil || isValueExpansion
		classGetterVis := "public"
		classGetterNone := false
		if getterAnno != nil {
			classGetterVis, classGetterNone = javaparse.ParseAccessLevel(*getterAnno, "value")
			recordExpanded(getterAnno)
		}
		for _, f := range cls.Fields {
			fieldGetterAnno := javaparse.FindLombokAnnotation(f.Annotations, "Getter")
			if fieldGetterAnno != nil {
				vis, isNone := javaparse.ParseAccessLevel(*fieldGetterAnno, "value")
				if only == nil {
					patches = append(patches, removeAnnotationPatch(src, *fieldGetterAnno))
					removeCandidateImports = append(removeCandidateImports, "lombok.Getter")
				}
				if isNone {
					continue
				}
				if only == nil || wantClassGetter {
					acc := resolveAccessors(cls, &f, opts.Config)
					mName := getterName(f, acc)
					sig := fmt.Sprintf("%s/0", mName)
					if !generatedMethods[sig] {
						generatedMethods[sig] = true
						bottomMembers = append(bottomMembers, generateGetter(f, vis, acc, memberIndent, unitIndent, eol, addGen))
					}
				}
				continue
			}
			if !wantClassGetter || classGetterNone || f.IsStatic() {
				continue
			}
			acc := resolveAccessors(cls, &f, opts.Config)
			mName := getterName(f, acc)
			sig := fmt.Sprintf("%s/0", mName)
			if !generatedMethods[sig] {
				generatedMethods[sig] = true
				bottomMembers = append(bottomMembers, generateGetter(f, classGetterVis, acc, memberIndent, unitIndent, eol, addGen))
			}
		}

		// 5. @Setter (from @Setter, @Data, or field-level @Setter; skipped for @Value)
		wantClassSetter := (setterAnno != nil || dataAnno != nil) && !isValueExpansion
		classSetterVis := "public"
		classSetterNone := false
		if setterAnno != nil {
			classSetterVis, classSetterNone = javaparse.ParseAccessLevel(*setterAnno, "value")
			recordExpanded(setterAnno)
		}
		for _, f := range cls.Fields {
			fieldSetterAnno := javaparse.FindLombokAnnotation(f.Annotations, "Setter")
			if fieldSetterAnno != nil {
				vis, isNone := javaparse.ParseAccessLevel(*fieldSetterAnno, "value")
				if only == nil {
					patches = append(patches, removeAnnotationPatch(src, *fieldSetterAnno))
					removeCandidateImports = append(removeCandidateImports, "lombok.Setter")
				}
				if isNone || f.IsFinal() {
					continue
				}
				if only == nil || wantClassSetter {
					acc := resolveAccessors(cls, &f, opts.Config)
					mName := setterName(f, acc)
					sig := fmt.Sprintf("%s/1", mName)
					if !generatedMethods[sig] {
						generatedMethods[sig] = true
						bottomMembers = append(bottomMembers, generateSetter(cls, f, vis, acc, opts.Config.NonNullExceptionType, memberIndent, unitIndent, eol, addGen))
					}
				}
				continue
			}
			if !wantClassSetter || classSetterNone || f.IsStatic() || f.IsFinal() {
				continue
			}
			acc := resolveAccessors(cls, &f, opts.Config)
			mName := setterName(f, acc)
			sig := fmt.Sprintf("%s/1", mName)
			if !generatedMethods[sig] {
				generatedMethods[sig] = true
				bottomMembers = append(bottomMembers, generateSetter(cls, f, classSetterVis, acc, opts.Config.NonNullExceptionType, memberIndent, unitIndent, eol, addGen))
			}
		}

		// 6. @EqualsAndHashCode (or from @Data / @Value)
		if eqAnno != nil || dataAnno != nil || isValueExpansion {
			if eqAnno != nil {
				recordExpanded(eqAnno)
			}
			if !generatedMethods["equals/1"] && !generatedMethods["hashCode/0"] {
				generatedMethods["equals/1"] = true
				generatedMethods["hashCode/0"] = true
				eqCode, needsObjects := generateEqualsAndHashCode(cls, eqAnno, isValueExpansion, opts.Config, memberIndent, unitIndent, eol, addGen)
				bottomMembers = append(bottomMembers, eqCode)
				if needsObjects {
					addImports = append(addImports, "java.util.Objects")
				}
			}
			// Remove @EqualsAndHashCode.Include / Exclude field markers when delomboking.
			for _, f := range cls.Fields {
				for _, fa := range f.Annotations {
					if fa.SimpleName == "EqualsAndHashCode.Include" || fa.SimpleName == "EqualsAndHashCode.Exclude" {
						patches = append(patches, removeAnnotationPatch(src, fa))
					}
				}
			}
		}

		// 7. @ToString (or from @Data / @Value)
		if toStringAnno != nil || dataAnno != nil || isValueExpansion {
			if toStringAnno != nil {
				recordExpanded(toStringAnno)
			}
			if !generatedMethods["toString/0"] {
				generatedMethods["toString/0"] = true
				bottomMembers = append(bottomMembers, generateToString(cls, toStringAnno, opts.Config, memberIndent, unitIndent, eol, addGen))
			}
			for _, f := range cls.Fields {
				for _, fa := range f.Annotations {
					if fa.SimpleName == "ToString.Include" || fa.SimpleName == "ToString.Exclude" {
						patches = append(patches, removeAnnotationPatch(src, fa))
					}
				}
			}
		}

		// 8. @Builder
		if builderAnno != nil {
			recordExpanded(builderAnno)
			bottomMembers = append(bottomMembers, generateBuilder(cls, builderAnno, opts.Config, memberIndent, unitIndent, eol, addGen))
			for _, f := range cls.Fields {
				if bd := javaparse.FindLombokAnnotation(f.Annotations, "Builder.Default"); bd != nil {
					patches = append(patches, removeAnnotationPatch(src, *bd))
					// Strip inline initializer on final fields (explicit final or made final by @Value)
					// because the generated constructor assigns the field and the builder holds the default expression.
					isFieldFinal := f.IsFinal() || (isValueExpansion && javaparse.FindLombokAnnotation(f.Annotations, "NonFinal") == nil)
					if isFieldFinal && f.HasInit && !f.MultiDeclar && f.InitSpan.Valid() && f.InitSpan.End > f.InitSpan.Start {
						patches = append(patches, javaparse.TextPatch{
							Start:   f.InitSpan.Start,
							End:     f.InitSpan.End,
							NewText: "",
						})
					}
				}
			}
		}

		// Record @Data and @Value removals last so all sub-generators have inspected them.
		if dataAnno != nil {
			recordExpanded(dataAnno)
		}
		if valueAnno != nil {
			recordExpanded(valueAnno)
		}

		if addGen && len(bottomMembers) > 0 {
			addImports = append(addImports, "lombok.Generated")
		}

		// Insert logger fields immediately after '{'
		if len(topMembers) > 0 {
			insPos := cls.OpenBrace + 1
			if insPos < len(src) && src[insPos] == '\r' {
				insPos++
			}
			if insPos < len(src) && src[insPos] == '\n' {
				insPos++
			}
			var sb strings.Builder
			for _, tm := range topMembers {
				sb.WriteString(tm)
				sb.WriteString(eol)
			}
			patches = append(patches, javaparse.TextPatch{
				Start:   insPos,
				End:     insPos,
				NewText: sb.String(),
			})
		}

		// Insert generated constructors, methods, and builder class right before closing '}'
		if len(bottomMembers) > 0 {
			var sb strings.Builder
			// Ensure a blank line separator before generated members.
			before := src[:cls.CloseBrace]
			if !strings.HasSuffix(before, "\n\n") && !strings.HasSuffix(before, "\r\n\r\n") {
				if strings.HasSuffix(before, "\n") {
					sb.WriteString(eol)
				} else {
					sb.WriteString(eol)
					sb.WriteString(eol)
				}
			}
			for i, bm := range bottomMembers {
				if i > 0 {
					sb.WriteString(eol)
				}
				sb.WriteString(bm)
			}
			sb.WriteString(cls.Indent)
			insPos := cls.CloseBrace
			// Consume leading whitespace before '}' on its own line so closing brace keeps cls.Indent.
			lineStart := insPos
			for lineStart > 0 && (src[lineStart-1] == ' ' || src[lineStart-1] == '\t') {
				lineStart--
			}
			patches = append(patches, javaparse.TextPatch{
				Start:   lineStart,
				End:     insPos,
				NewText: sb.String(),
			})
		}
	}

	if len(patches) == 0 {
		return Result{NewText: src}
	}

	updated := javaparse.ApplyPatches(src, patches)
	updated = javaparse.UpdateImports(updated, addImports, nil)
	updated = javaparse.PruneUnusedLombokImports(updated, removeCandidateImports)

	summary := fmt.Sprintf("Delomboked %s", strings.Join(expandedNames, ", "))
	if len(expandedNames) == 0 {
		summary = "Delomboked Lombok annotations"
	}
	return Result{
		Changed:  updated != src,
		NewText:  updated,
		Summary:  summary,
		Expanded: expandedNames,
	}
}

func removeAnnotationPatch(src string, ann model.Annotation) javaparse.TextPatch {
	if ann.LineSpan.Start < ann.Span.Start || ann.LineSpan.End > ann.Span.End {
		return javaparse.TextPatch{Start: ann.LineSpan.Start, End: ann.LineSpan.End, NewText: ""}
	}
	// Inline annotation (e.g. "@Getter private String name;"): also consume one trailing space if present.
	end := ann.Span.End
	if end < len(src) && src[end] == ' ' {
		end++
	}
	return javaparse.TextPatch{Start: ann.Span.Start, End: end, NewText: ""}
}

func findClassKeywordOffset(src string, cls *model.ClassDecl) int {
	sub := src[cls.HeaderSpan.Start:cls.HeaderSpan.End]
	idx := strings.Index(sub, "class "+cls.Name)
	if idx < 0 {
		idx = strings.Index(sub, "class\t"+cls.Name)
	}
	if idx < 0 {
		return -1
	}
	return cls.HeaderSpan.Start + idx
}

func makeFieldPrivateFinalPatch(src string, f model.FieldDecl) (javaparse.TextPatch, bool) {
	needPrivate := f.Visibility() == ""
	needFinal := !f.IsFinal()
	if !needPrivate && !needFinal {
		return javaparse.TextPatch{}, false
	}
	// Insert after last annotation on the field.
	insertAt := f.Span.Start
	if len(f.Annotations) > 0 {
		lastAnn := f.Annotations[len(f.Annotations)-1]
		insertAt = lastAnn.Span.End
		for insertAt < f.Span.End && (src[insertAt] == ' ' || src[insertAt] == '\t' || src[insertAt] == '\r' || src[insertAt] == '\n') {
			insertAt++
		}
	}
	// If already has visibility modifier (e.g., private/protected/public), insert "final " after visibility.
	if !needPrivate && needFinal {
		vis := f.Visibility()
		sub := src[insertAt:f.Span.End]
		if idx := strings.Index(sub, vis); idx >= 0 {
			pos := insertAt + idx + len(vis)
			if pos < len(src) && src[pos] == ' ' {
				pos++
			}
			return javaparse.TextPatch{Start: pos, End: pos, NewText: "final "}, true
		}
	}
	var prefix strings.Builder
	if needPrivate {
		prefix.WriteString("private ")
	}
	if needFinal {
		prefix.WriteString("final ")
	}
	return javaparse.TextPatch{Start: insertAt, End: insertAt, NewText: prefix.String()}, true
}

func stripFieldPrefix(name string, prefixes []string) string {
	for _, p := range prefixes {
		if p == "" || !strings.HasPrefix(name, p) || len(name) <= len(p) {
			continue
		}
		rest := name[len(p):]
		// Lombok only strips prefix when either prefix ends with non-letter or next char is uppercase.
		lastPrefixChar := rune(p[len(p)-1])
		firstRest := rune(rest[0])
		if !unicode.IsLetter(lastPrefixChar) || unicode.IsUpper(firstRest) {
			// Lowercase first letter of rest unless rest starts with two uppercase letters (acronym).
			if len(rest) >= 2 && unicode.IsUpper(rune(rest[0])) && unicode.IsUpper(rune(rest[1])) {
				return rest
			}
			return strings.ToLower(rest[:1]) + rest[1:]
		}
	}
	return name
}

func capitalizeField(name string, capitalization string) string {
	if name == "" {
		return ""
	}
	runes := []rune(name)
	if strings.EqualFold(capitalization, "beanspec") && len(runes) >= 2 && unicode.IsLower(runes[0]) && unicode.IsUpper(runes[1]) {
		return name
	}
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func getterName(f model.FieldDecl, acc accessorOpts) string {
	base := stripFieldPrefix(f.Name, acc.prefix)
	if acc.fluent {
		return base
	}
	if f.Type == "boolean" && !acc.noIsPrefix {
		// Lombok: if boolean field starts with "is" followed by uppercase, getter is field name itself (e.g. isActive -> isActive).
		if strings.HasPrefix(base, "is") && len(base) > 2 && unicode.IsUpper(rune(base[2])) {
			return base
		}
		return "is" + capitalizeField(base, acc.capitalization)
	}
	return "get" + capitalizeField(base, acc.capitalization)
}

func setterName(f model.FieldDecl, acc accessorOpts) string {
	base := stripFieldPrefix(f.Name, acc.prefix)
	if acc.fluent {
		return base
	}
	if f.Type == "boolean" && strings.HasPrefix(base, "is") && len(base) > 2 && unicode.IsUpper(rune(base[2])) {
		base = base[2:]
	}
	return "set" + capitalizeField(base, acc.capitalization)
}

func hasMethodWithSig(cls *model.ClassDecl, name string, arity int) bool {
	for _, m := range cls.Methods {
		if m.Name == name && len(m.Params) == arity {
			return true
		}
	}
	return false
}

func formatModifiers(vis string, isStatic, isFinal bool) string {
	var parts []string
	if vis != "" {
		parts = append(parts, vis)
	}
	if isStatic {
		parts = append(parts, "static")
	}
	if isFinal {
		parts = append(parts, "final")
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ") + " "
}

func generateGetter(f model.FieldDecl, vis string, acc accessorOpts, indent, unit, eol string, addGen bool) string {
	var sb strings.Builder
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	mods := formatModifiers(vis, f.IsStatic(), acc.makeFinal)
	sb.WriteString(fmt.Sprintf("%s%s%s %s() {%s", indent, mods, f.Type, getterName(f, acc), eol))
	if f.IsStatic() {
		sb.WriteString(fmt.Sprintf("%s%sreturn %s;%s", indent, unit, f.Name, eol))
	} else {
		sb.WriteString(fmt.Sprintf("%s%sreturn this.%s;%s", indent, unit, f.Name, eol))
	}
	sb.WriteString(indent + "}" + eol)
	return sb.String()
}

func generateSetter(cls *model.ClassDecl, f model.FieldDecl, vis string, acc accessorOpts, nonNullExc string, indent, unit, eol string, addGen bool) string {
	var sb strings.Builder
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	mods := formatModifiers(vis, f.IsStatic(), acc.makeFinal)
	retType := "void"
	if acc.chain && !f.IsStatic() {
		retType = cls.Name + stripTypeParamBounds(cls.TypeParams)
	}
	sb.WriteString(fmt.Sprintf("%s%s%s %s(%s %s) {%s", indent, mods, retType, setterName(f, acc), f.Type, f.Name, eol))
	if javaparse.HasNonNullAnnotation(f) {
		sb.WriteString(generateNonNullCheck(f.Name, nonNullExc, indent+unit, unit, eol))
	}
	if f.IsStatic() {
		sb.WriteString(fmt.Sprintf("%s%s%s.%s = %s;%s", indent, unit, cls.Name, f.Name, f.Name, eol))
	} else {
		sb.WriteString(fmt.Sprintf("%s%sthis.%s = %s;%s", indent, unit, f.Name, f.Name, eol))
	}
	if acc.chain && !f.IsStatic() {
		sb.WriteString(fmt.Sprintf("%s%sreturn this;%s", indent, unit, eol))
	}
	sb.WriteString(indent + "}" + eol)
	return sb.String()
}

func generateNonNullCheck(paramName, excType, indent, unit, eol string) string {
	msg := fmt.Sprintf("\"%s is marked non-null but is null\"", paramName)
	switch strings.ToLower(strings.TrimSpace(excType)) {
	case "illegalargumentexception":
		return fmt.Sprintf("%sif (%s == null) {%s%s%sthrow new IllegalArgumentException(%s);%s%s}%s", indent, paramName, eol, indent, unit, msg, eol, indent, eol)
	case "jdk":
		return fmt.Sprintf("%sjava.util.Objects.requireNonNull(%s, %s);%s", indent, paramName, msg, eol)
	default:
		return fmt.Sprintf("%sif (%s == null) {%s%s%sthrow new NullPointerException(%s);%s%s}%s", indent, paramName, eol, indent, unit, msg, eol, indent, eol)
	}
}

func requiredFields(cls *model.ClassDecl, allFinal bool) []model.FieldDecl {
	var out []model.FieldDecl
	for _, f := range cls.Fields {
		if f.IsStatic() {
			continue
		}
		isFinal := f.IsFinal() || (allFinal && javaparse.FindLombokAnnotation(f.Annotations, "NonFinal") == nil)
		if isFinal && !f.HasInit {
			out = append(out, f)
		} else if javaparse.HasNonNullAnnotation(f) && !(isFinal && f.HasInit) {
			out = append(out, f)
		}
	}
	return out
}

func allArgsFields(cls *model.ClassDecl) []model.FieldDecl {
	var out []model.FieldDecl
	for _, f := range cls.Fields {
		if f.IsStatic() {
			continue
		}
		if f.IsFinal() && f.HasInit && javaparse.FindLombokAnnotation(f.Annotations, "Builder.Default") == nil {
			continue
		}
		out = append(out, f)
	}
	return out
}

// stripTypeParamBounds converts a generic type parameter declaration such as
// "<K extends Comparable<K>, V extends List<K>>" into bare type arguments "<K, V>".
func stripTypeParamBounds(typeParams string) string {
	names := extractTypeParamNames(typeParams)
	if len(names) == 0 {
		return ""
	}
	return "<" + strings.Join(names, ", ") + ">"
}

// wildcardTypeArgs converts "<K extends Comparable<K>, V>" into "<?, ?>".
func wildcardTypeArgs(typeParams string) string {
	names := extractTypeParamNames(typeParams)
	if len(names) == 0 {
		return ""
	}
	qs := make([]string, len(names))
	for i := range qs {
		qs[i] = "?"
	}
	return "<" + strings.Join(qs, ", ") + ">"
}

func extractTypeParamNames(typeParams string) []string {
	s := strings.TrimSpace(typeParams)
	if len(s) < 2 || s[0] != '<' || s[len(s)-1] != '>' {
		return nil
	}
	inner := s[1 : len(s)-1]
	var parts []string
	start := 0
	depth := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<':
			depth++
		case '>':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, inner[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, inner[start:])
	var names []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		// Strip any leading type-use annotations on type param.
		for strings.HasPrefix(p, "@") {
			if sp := strings.IndexAny(p, " \t"); sp > 0 {
				p = strings.TrimSpace(p[sp+1:])
			} else {
				break
			}
		}
		fields := strings.Fields(p)
		if len(fields) > 0 && fields[0] != "" {
			names = append(names, fields[0])
		}
	}
	return names
}

func arrayKind(javaType string) string {
	if !strings.HasSuffix(javaType, "[]") {
		return "none"
	}
	base := strings.TrimSuffix(javaType, "[]")
	if isPrimitiveType(base) {
		return "primitive1d"
	}
	return "object_or_multid"
}

func zeroValueForType(javaType string) string {
	switch javaType {
	case "boolean":
		return "false"
	case "byte", "short", "int", "long", "char":
		return "0"
	case "float":
		return "0.0f"
	case "double":
		return "0.0d"
	default:
		return "null"
	}
}

func generateNoArgsConstructor(cls *model.ClassDecl, ann *model.Annotation, indent, unit, eol string, addGen bool) string {
	vis := "public"
	staticName := ""
	force := false
	if ann != nil {
		v, _ := javaparse.ParseAccessLevel(*ann, "access")
		vis = v
		staticName, _ = javaparse.ParseStringArg(*ann, "staticName")
		force, _ = javaparse.ParseBoolArg(*ann, "force", false)
	}
	ctorVis := vis
	if staticName != "" {
		ctorVis = "private"
	}

	var sb strings.Builder
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	sb.WriteString(fmt.Sprintf("%s%s%s() {%s", indent, formatModifiers(ctorVis, false, false), cls.Name, eol))
	if force {
		for _, f := range cls.Fields {
			if !f.IsStatic() && f.IsFinal() && !f.HasInit {
				sb.WriteString(fmt.Sprintf("%s%sthis.%s = %s;%s", indent, unit, f.Name, zeroValueForType(f.Type), eol))
			}
		}
	}
	sb.WriteString(indent + "}" + eol)

	if staticName != "" {
		sb.WriteString(eol)
		if addGen {
			sb.WriteString(indent + "@Generated" + eol)
		}
		tp := ""
		if cls.TypeParams != "" {
			tp = cls.TypeParams + " "
		}
		typeArgs := stripTypeParamBounds(cls.TypeParams)
		sb.WriteString(fmt.Sprintf("%s%sstatic %s%s%s %s() {%s", indent, formatModifiers(vis, false, false), tp, cls.Name, typeArgs, staticName, eol))
		diamond := ""
		if cls.TypeParams != "" {
			diamond = "<>"
		}
		sb.WriteString(fmt.Sprintf("%s%sreturn new %s%s();%s", indent, unit, cls.Name, diamond, eol))
		sb.WriteString(indent + "}" + eol)
	}
	return sb.String()
}

func generateFieldsConstructor(cls *model.ClassDecl, fields []model.FieldDecl, ann *model.Annotation, nonNullExc, indent, unit, eol string, addGen bool) string {
	vis := "public"
	staticName := ""
	if ann != nil {
		if ann.SimpleName == "Data" || ann.SimpleName == "Value" {
			staticName, _ = javaparse.ParseStringArg(*ann, "staticConstructor")
		} else {
			v, _ := javaparse.ParseAccessLevel(*ann, "access")
			vis = v
			staticName, _ = javaparse.ParseStringArg(*ann, "staticName")
		}
	}
	ctorVis := vis
	if staticName != "" {
		ctorVis = "private"
	}

	params := make([]string, len(fields))
	argNames := make([]string, len(fields))
	for i, f := range fields {
		params[i] = fmt.Sprintf("%s %s", f.Type, f.Name)
		argNames[i] = f.Name
	}

	var sb strings.Builder
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	sb.WriteString(fmt.Sprintf("%s%s%s(%s) {%s", indent, formatModifiers(ctorVis, false, false), cls.Name, strings.Join(params, ", "), eol))
	for _, f := range fields {
		if javaparse.HasNonNullAnnotation(f) {
			sb.WriteString(generateNonNullCheck(f.Name, nonNullExc, indent+unit, unit, eol))
		}
		sb.WriteString(fmt.Sprintf("%s%sthis.%s = %s;%s", indent, unit, f.Name, f.Name, eol))
	}
	sb.WriteString(indent + "}" + eol)

	if staticName != "" {
		sb.WriteString(eol)
		if addGen {
			sb.WriteString(indent + "@Generated" + eol)
		}
		tp := ""
		if cls.TypeParams != "" {
			tp = cls.TypeParams + " "
		}
		diamond := ""
		if cls.TypeParams != "" {
			diamond = "<>"
		}
		typeArgs := stripTypeParamBounds(cls.TypeParams)
		sb.WriteString(fmt.Sprintf("%s%sstatic %s%s%s %s(%s) {%s", indent, formatModifiers(vis, false, false), tp, cls.Name, typeArgs, staticName, strings.Join(params, ", "), eol))
		sb.WriteString(fmt.Sprintf("%s%sreturn new %s%s(%s);%s", indent, unit, cls.Name, diamond, strings.Join(argNames, ", "), eol))
		sb.WriteString(indent + "}" + eol)
	}
	return sb.String()
}

func selectFieldsForAspect(cls *model.ClassDecl, ann *model.Annotation, aspect string, cfgOnlyExplicit bool, skipTransient bool) []model.FieldDecl {
	onlyExplicit := cfgOnlyExplicit
	var ofList, excludeList []string
	if ann != nil {
		if v, ok := javaparse.ParseBoolArg(*ann, "onlyExplicitlyIncluded", onlyExplicit); ok {
			onlyExplicit = v
		}
		ofList = javaparse.ParseStringListArg(*ann, "of")
		excludeList = javaparse.ParseStringListArg(*ann, "exclude")
	}
	incAnnoName := aspect + ".Include"
	excAnnoName := aspect + ".Exclude"

	var selected []model.FieldDecl
	for _, f := range cls.Fields {
		hasInc := javaparse.FindLombokAnnotation(f.Annotations, incAnnoName) != nil
		hasExc := javaparse.FindLombokAnnotation(f.Annotations, excAnnoName) != nil

		if len(ofList) > 0 {
			if slices.Contains(ofList, f.Name) {
				selected = append(selected, f)
			}
			continue
		}
		if onlyExplicit {
			if hasInc {
				selected = append(selected, f)
			}
			continue
		}
		if hasExc || slices.Contains(excludeList, f.Name) {
			continue
		}
		if f.IsStatic() || strings.HasPrefix(f.Name, "$") {
			if hasInc {
				selected = append(selected, f)
			}
			continue
		}
		if skipTransient && f.IsTransient() && !hasInc {
			continue
		}
		selected = append(selected, f)
	}
	return selected
}

func fieldHasGetter(cls *model.ClassDecl, f model.FieldDecl, acc accessorOpts) bool {
	if hasMethodWithSig(cls, getterName(f, acc), 0) {
		return true
	}
	if fg := javaparse.FindLombokAnnotation(f.Annotations, "Getter"); fg != nil {
		_, isNone := javaparse.ParseAccessLevel(*fg, "value")
		return !isNone
	}
	if f.IsStatic() {
		return false
	}
	if javaparse.FindLombokAnnotation(cls.Annotations, "Data") != nil ||
		javaparse.FindLombokAnnotation(cls.Annotations, "Value") != nil {
		return true
	}
	if cg := javaparse.FindLombokAnnotation(cls.Annotations, "Getter"); cg != nil {
		_, isNone := javaparse.ParseAccessLevel(*cg, "value")
		return !isNone
	}
	return false
}

func generateToString(cls *model.ClassDecl, ann *model.Annotation, cfg config.EffectiveConfig, indent, unit, eol string, addGen bool) string {
	includeNames := cfg.ToStringIncludeFieldNames
	callSuper := cfg.ToStringCallSuper == "call" && cls.Extends != ""
	doNotUseGetters := cfg.ToStringDoNotUseGetters
	if ann != nil {
		if v, ok := javaparse.ParseBoolArg(*ann, "includeFieldNames", includeNames); ok {
			includeNames = v
		}
		if v, ok := javaparse.ParseBoolArg(*ann, "callSuper", callSuper); ok {
			callSuper = v
		}
		if v, ok := javaparse.ParseBoolArg(*ann, "doNotUseGetters", doNotUseGetters); ok {
			doNotUseGetters = v
		}
	}
	fields := selectFieldsForAspect(cls, ann, "ToString", cfg.ToStringOnlyExplicit, false)
	acc := resolveAccessors(cls, nil, cfg)

	var exprParts []string
	if callSuper {
		if includeNames {
			exprParts = append(exprParts, `"super=" + super.toString()`)
		} else {
			exprParts = append(exprParts, `super.toString()`)
		}
	}
	for _, f := range fields {
		access := "this." + f.Name
		if !doNotUseGetters && !f.IsStatic() && fieldHasGetter(cls, f, acc) {
			access = "this." + getterName(f, acc) + "()"
		}
		switch arrayKind(f.Type) {
		case "primitive1d":
			access = "java.util.Arrays.toString(" + access + ")"
		case "object_or_multid":
			access = "java.util.Arrays.deepToString(" + access + ")"
		}
		if includeNames {
			exprParts = append(exprParts, fmt.Sprintf(`"%s=" + %s`, f.Name, access))
		} else {
			exprParts = append(exprParts, access)
		}
	}

	var retExpr string
	if len(exprParts) == 0 {
		retExpr = fmt.Sprintf(`"%s()"`, cls.Name)
	} else {
		retExpr = fmt.Sprintf(`"%s(" + %s + ")"`, cls.Name, strings.Join(exprParts, ` + ", " + `))
	}

	var sb strings.Builder
	sb.WriteString(indent + "@Override" + eol)
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	sb.WriteString(indent + "public String toString() {" + eol)
	sb.WriteString(indent + unit + "return " + retExpr + ";" + eol)
	sb.WriteString(indent + "}" + eol)
	return sb.String()
}

func isPrimitiveType(t string) bool {
	switch t {
	case "boolean", "byte", "short", "int", "long", "char", "float", "double":
		return true
	}
	return false
}

func generateEqualsAndHashCode(cls *model.ClassDecl, ann *model.Annotation, isFinalClass bool, cfg config.EffectiveConfig, indent, unit, eol string, addGen bool) (string, bool) {
	callSuper := cfg.EqualsAndHashCodeCallSuper == "call" && cls.Extends != ""
	doNotUseGetters := cfg.EqualsAndHashCodeNoGetters
	if ann != nil {
		if v, ok := javaparse.ParseBoolArg(*ann, "callSuper", callSuper); ok {
			callSuper = v
		}
		if v, ok := javaparse.ParseBoolArg(*ann, "doNotUseGetters", doNotUseGetters); ok {
			doNotUseGetters = v
		}
	}
	fields := selectFieldsForAspect(cls, ann, "EqualsAndHashCode", false, true)
	acc := resolveAccessors(cls, nil, cfg)
	finalCls := isFinalClass || cls.IsFinal()
	needsObjects := len(fields) > 0

	var sb strings.Builder
	// equals(Object o)
	sb.WriteString(indent + "@Override" + eol)
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	sb.WriteString(indent + "public boolean equals(final Object o) {" + eol)
	sb.WriteString(indent + unit + "if (o == this) return true;" + eol)
	sb.WriteString(fmt.Sprintf("%s%sif (!(o instanceof %s)) return false;%s", indent, unit, cls.Name, eol))
	wildcardType := cls.Name + wildcardTypeArgs(cls.TypeParams)
	sb.WriteString(fmt.Sprintf("%s%sfinal %s other = (%s) o;%s", indent, unit, wildcardType, wildcardType, eol))
	if !finalCls {
		sb.WriteString(indent + unit + "if (!other.canEqual((Object) this)) return false;" + eol)
	}
	if callSuper {
		sb.WriteString(indent + unit + "if (!super.equals(o)) return false;" + eol)
	}
	for _, f := range fields {
		lhs := "this." + f.Name
		rhs := "other." + f.Name
		if !doNotUseGetters && !f.IsStatic() && fieldHasGetter(cls, f, acc) {
			g := getterName(f, acc)
			lhs = "this." + g + "()"
			rhs = "other." + g + "()"
		}
		switch {
		case f.Type == "float":
			sb.WriteString(fmt.Sprintf("%s%sif (Float.compare(%s, %s) != 0) return false;%s", indent, unit, lhs, rhs, eol))
		case f.Type == "double":
			sb.WriteString(fmt.Sprintf("%s%sif (Double.compare(%s, %s) != 0) return false;%s", indent, unit, lhs, rhs, eol))
		case isPrimitiveType(f.Type):
			sb.WriteString(fmt.Sprintf("%s%sif (%s != %s) return false;%s", indent, unit, lhs, rhs, eol))
		case arrayKind(f.Type) == "primitive1d":
			sb.WriteString(fmt.Sprintf("%s%sif (!java.util.Arrays.equals(%s, %s)) return false;%s", indent, unit, lhs, rhs, eol))
		case arrayKind(f.Type) == "object_or_multid":
			sb.WriteString(fmt.Sprintf("%s%sif (!java.util.Arrays.deepEquals(%s, %s)) return false;%s", indent, unit, lhs, rhs, eol))
		default:
			sb.WriteString(fmt.Sprintf("%s%sif (!Objects.equals(%s, %s)) return false;%s", indent, unit, lhs, rhs, eol))
		}
	}
	sb.WriteString(indent + unit + "return true;" + eol)
	sb.WriteString(indent + "}" + eol)

	// canEqual(Object other) for non-final classes
	if !finalCls {
		sb.WriteString(eol)
		if addGen {
			sb.WriteString(indent + "@Generated" + eol)
		}
		sb.WriteString(indent + "protected boolean canEqual(final Object other) {" + eol)
		sb.WriteString(fmt.Sprintf("%s%sreturn other instanceof %s;%s", indent, unit, cls.Name, eol))
		sb.WriteString(indent + "}" + eol)
	}

	// hashCode()
	sb.WriteString(eol)
	sb.WriteString(indent + "@Override" + eol)
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	sb.WriteString(indent + "public int hashCode() {" + eol)
	var hashArgs []string
	if callSuper {
		hashArgs = append(hashArgs, "super.hashCode()")
	}
	for _, f := range fields {
		accExpr := "this." + f.Name
		if !doNotUseGetters && !f.IsStatic() && fieldHasGetter(cls, f, acc) {
			accExpr = "this." + getterName(f, acc) + "()"
		}
		switch arrayKind(f.Type) {
		case "primitive1d":
			accExpr = "java.util.Arrays.hashCode(" + accExpr + ")"
		case "object_or_multid":
			accExpr = "java.util.Arrays.deepHashCode(" + accExpr + ")"
		}
		hashArgs = append(hashArgs, accExpr)
	}
	if len(hashArgs) == 0 {
		sb.WriteString(indent + unit + "return 1;" + eol)
	} else {
		needsObjects = true
		sb.WriteString(fmt.Sprintf("%s%sreturn Objects.hash(%s);%s", indent, unit, strings.Join(hashArgs, ", "), eol))
	}
	sb.WriteString(indent + "}" + eol)

	return sb.String(), needsObjects
}

func generateBuilder(cls *model.ClassDecl, ann *model.Annotation, cfg config.EffectiveConfig, indent, unit, eol string, addGen bool) string {
	builderClassName := strings.ReplaceAll(cfg.BuilderClassName, "*", cls.Name)
	if builderClassName == "" {
		builderClassName = cls.Name + "Builder"
	}
	builderMethodName := "builder"
	buildMethodName := "build"
	toBuilder := false
	vis := "public"

	if ann != nil {
		if s, ok := javaparse.ParseStringArg(*ann, "builderClassName"); ok && s != "" {
			builderClassName = s
		}
		if s, ok := javaparse.ParseStringArg(*ann, "builderMethodName"); ok && s != "" {
			builderMethodName = s
		}
		if s, ok := javaparse.ParseStringArg(*ann, "buildMethodName"); ok && s != "" {
			buildMethodName = s
		}
		toBuilder, _ = javaparse.ParseBoolArg(*ann, "toBuilder", false)
		v, _ := javaparse.ParseAccessLevel(*ann, "access")
		vis = v
	}

	fields := allArgsFields(cls)
	tpDecl := ""
	if cls.TypeParams != "" {
		tpDecl = cls.TypeParams + " "
	}
	typeArgs := stripTypeParamBounds(cls.TypeParams)
	builderDeclType := builderClassName + cls.TypeParams
	builderType := builderClassName + typeArgs
	targetType := cls.Name + typeArgs
	diamond := ""
	if cls.TypeParams != "" {
		diamond = "<>"
	}

	var sb strings.Builder

	// Static builder() factory method
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	sb.WriteString(fmt.Sprintf("%s%sstatic %s%s %s() {%s", indent, formatModifiers(vis, false, false), tpDecl, builderType, builderMethodName, eol))
	sb.WriteString(fmt.Sprintf("%s%sreturn new %s%s();%s", indent, unit, builderClassName, diamond, eol))
	sb.WriteString(indent + "}" + eol)

	// Optional toBuilder()
	if toBuilder {
		sb.WriteString(eol)
		if addGen {
			sb.WriteString(indent + "@Generated" + eol)
		}
		sb.WriteString(fmt.Sprintf("%s%s%s toBuilder() {%s", indent, formatModifiers(vis, false, false), builderType, eol))
		sb.WriteString(fmt.Sprintf("%s%sreturn new %s()", indent, unit, builderType))
		for _, f := range fields {
			sb.WriteString(fmt.Sprintf(".%s(this.%s)", f.Name, f.Name))
		}
		sb.WriteString(";" + eol)
		sb.WriteString(indent + "}" + eol)
	}

	// Inner static Builder class
	sb.WriteString(eol)
	if addGen {
		sb.WriteString(indent + "@Generated" + eol)
	}
	sb.WriteString(fmt.Sprintf("%s%sstatic class %s {%s", indent, formatModifiers(vis, false, false), builderDeclType, eol))
	innerIndent := indent + unit

	// Builder fields
	for _, f := range fields {
		isDefault := javaparse.FindLombokAnnotation(f.Annotations, "Builder.Default") != nil && f.HasInit
		if isDefault {
			sb.WriteString(fmt.Sprintf("%sprivate %s %s$value;%s", innerIndent, f.Type, f.Name, eol))
			sb.WriteString(fmt.Sprintf("%sprivate boolean %s$set;%s", innerIndent, f.Name, eol))
		} else {
			sb.WriteString(fmt.Sprintf("%sprivate %s %s;%s", innerIndent, f.Type, f.Name, eol))
		}
	}

	// Builder constructor
	sb.WriteString(eol)
	sb.WriteString(fmt.Sprintf("%s%s() {%s%s}%s", innerIndent, builderClassName, eol, innerIndent, eol))

	// Builder fluent setters
	for _, f := range fields {
		isDefault := javaparse.FindLombokAnnotation(f.Annotations, "Builder.Default") != nil && f.HasInit
		sb.WriteString(eol)
		sb.WriteString(fmt.Sprintf("%s%s%s %s(%s %s) {%s", innerIndent, formatModifiers(vis, false, false), builderType, f.Name, f.Type, f.Name, eol))
		if isDefault {
			sb.WriteString(fmt.Sprintf("%s%sthis.%s$value = %s;%s", innerIndent, unit, f.Name, f.Name, eol))
			sb.WriteString(fmt.Sprintf("%s%sthis.%s$set = true;%s", innerIndent, unit, f.Name, eol))
		} else {
			sb.WriteString(fmt.Sprintf("%s%sthis.%s = %s;%s", innerIndent, unit, f.Name, f.Name, eol))
		}
		sb.WriteString(fmt.Sprintf("%s%sreturn this;%s", innerIndent, unit, eol))
		sb.WriteString(innerIndent + "}" + eol)
	}

	// build() method
	sb.WriteString(eol)
	sb.WriteString(fmt.Sprintf("%s%s%s %s() {%s", innerIndent, formatModifiers(vis, false, false), targetType, buildMethodName, eol))
	var ctorArgs []string
	for _, f := range fields {
		isDefault := javaparse.FindLombokAnnotation(f.Annotations, "Builder.Default") != nil && f.HasInit
		if isDefault {
			sb.WriteString(fmt.Sprintf("%s%s%s %s$value = this.%s$value;%s", innerIndent, unit, f.Type, f.Name, f.Name, eol))
			sb.WriteString(fmt.Sprintf("%s%sif (!this.%s$set) {%s", innerIndent, unit, f.Name, eol))
			sb.WriteString(fmt.Sprintf("%s%s%s%s$value = %s;%s", innerIndent, unit, unit, f.Name, f.Initializer, eol))
			sb.WriteString(fmt.Sprintf("%s%s}%s", innerIndent, unit, eol))
			ctorArgs = append(ctorArgs, f.Name+"$value")
		} else {
			ctorArgs = append(ctorArgs, "this."+f.Name)
		}
	}
	sb.WriteString(fmt.Sprintf("%s%sreturn new %s%s(%s);%s", innerIndent, unit, cls.Name, diamond, strings.Join(ctorArgs, ", "), eol))
	sb.WriteString(innerIndent + "}" + eol)

	sb.WriteString(indent + "}" + eol)
	return sb.String()
}

func generateLoggerField(cls *model.ClassDecl, ann *model.Annotation, kind string, cfg config.EffectiveConfig, indent, eol string) string {
	fieldName := cfg.LogFieldName
	if fieldName == "" {
		fieldName = "log"
	}
	staticMod := ""
	if cfg.LogFieldIsStatic {
		staticMod = "static "
	}
	topic, hasTopic := javaparse.ParseStringArg(*ann, "topic")

	switch kind {
	case "slf4j":
		arg := cls.Name + ".class"
		if hasTopic {
			arg = fmt.Sprintf("%q", topic)
		}
		return fmt.Sprintf("%sprivate %sfinal Logger %s = LoggerFactory.getLogger(%s);", indent, staticMod, fieldName, arg)
	case "log4j2":
		arg := cls.Name + ".class"
		if hasTopic {
			arg = fmt.Sprintf("%q", topic)
		}
		return fmt.Sprintf("%sprivate %sfinal Logger %s = LogManager.getLogger(%s);", indent, staticMod, fieldName, arg)
	default: // jul (@Log)
		arg := cls.Name + ".class.getName()"
		if hasTopic {
			arg = fmt.Sprintf("%q", topic)
		}
		return fmt.Sprintf("%sprivate %sfinal Logger %s = Logger.getLogger(%s);", indent, staticMod, fieldName, arg)
	}
}
