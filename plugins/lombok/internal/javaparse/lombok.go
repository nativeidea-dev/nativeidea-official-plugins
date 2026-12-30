package javaparse

import (
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

var knownLombokSimpleNames = map[string]string{
	"Getter":                    "lombok.Getter",
	"Setter":                    "lombok.Setter",
	"Data":                      "lombok.Data",
	"Value":                     "lombok.Value",
	"ToString":                  "lombok.ToString",
	"ToString.Include":          "lombok.ToString.Include",
	"ToString.Exclude":          "lombok.ToString.Exclude",
	"EqualsAndHashCode":         "lombok.EqualsAndHashCode",
	"EqualsAndHashCode.Include": "lombok.EqualsAndHashCode.Include",
	"EqualsAndHashCode.Exclude": "lombok.EqualsAndHashCode.Exclude",
	"NoArgsConstructor":         "lombok.NoArgsConstructor",
	"AllArgsConstructor":        "lombok.AllArgsConstructor",
	"RequiredArgsConstructor":   "lombok.RequiredArgsConstructor",
	"Builder":                   "lombok.Builder",
	"Builder.Default":           "lombok.Builder.Default",
	"SuperBuilder":              "lombok.experimental.SuperBuilder",
	"Singular":                  "lombok.Singular",
	"NonNull":                   "lombok.NonNull",
	"With":                      "lombok.With",
	"SneakyThrows":              "lombok.SneakyThrows",
	"Cleanup":                   "lombok.Cleanup",
	"Synchronized":              "lombok.Synchronized",
	"Accessors":                 "lombok.experimental.Accessors",
	"FieldDefaults":             "lombok.experimental.FieldDefaults",
	"NonFinal":                  "lombok.experimental.NonFinal",
	"PackagePrivate":            "lombok.experimental.PackagePrivate",
	"UtilityClass":              "lombok.experimental.UtilityClass",
	"Delegate":                  "lombok.experimental.Delegate",
	"StandardException":         "lombok.experimental.StandardException",
	"Slf4j":                     "lombok.extern.slf4j.Slf4j",
	"Log4j2":                    "lombok.extern.log4j.Log4j2",
	"Log4j":                     "lombok.extern.log4j.Log4j",
	"Log":                       "lombok.extern.java.Log",
	"CommonsLog":                "lombok.extern.apachecommons.CommonsLog",
	"JBossLog":                  "lombok.extern.jbosslog.JBossLog",
	"Flogger":                   "lombok.extern.flogger.Flogger",
	"CustomLog":                 "lombok.CustomLog",
	"Jacksonized":               "lombok.extern.jackson.Jacksonized",
}

// IsKnownLombokSimpleName reports whether name is a recognized Lombok annotation simple name.
func IsKnownLombokSimpleName(name string) bool {
	_, ok := knownLombokSimpleNames[name]
	return ok
}

// LombokFQNForSimpleName returns the canonical FQN for a known Lombok simple annotation name.
func LombokFQNForSimpleName(name string) string {
	return knownLombokSimpleNames[name]
}

// IsLombokAnnotation reports whether ann refers to a Lombok annotation.
func IsLombokAnnotation(ann model.Annotation) bool {
	if strings.HasPrefix(ann.FQN, "lombok.") {
		return true
	}
	if ann.FQN != "" && !strings.HasPrefix(ann.FQN, "lombok.") {
		return false
	}
	return IsKnownLombokSimpleName(ann.SimpleName)
}

// IsDelombokableAnnotation reports whether ann is supported by the Delombok engine.
func IsDelombokableAnnotation(ann model.Annotation) bool {
	if !IsLombokAnnotation(ann) {
		return false
	}
	switch ann.SimpleName {
	case "Getter", "Setter", "Data", "Value", "ToString", "EqualsAndHashCode",
		"NoArgsConstructor", "AllArgsConstructor", "RequiredArgsConstructor",
		"Builder", "Slf4j", "Log4j2", "Log":
		return true
	}
	return false
}

// IsLoggerAnnotation reports whether ann is a Lombok logging annotation.
func IsLoggerAnnotation(ann model.Annotation) bool {
	if !IsLombokAnnotation(ann) {
		return false
	}
	switch ann.SimpleName {
	case "Slf4j", "Log4j2", "Log4j", "Log", "CommonsLog", "JBossLog", "Flogger", "CustomLog":
		return true
	}
	return false
}

// FindAnnotation returns the first annotation in list matching simpleName (and Lombok namespace if applicable).
func FindAnnotation(annos []model.Annotation, simpleName string) *model.Annotation {
	for i := range annos {
		if annos[i].SimpleName == simpleName {
			return &annos[i]
		}
	}
	return nil
}

// FindLombokAnnotation returns the first Lombok annotation in list matching simpleName.
func FindLombokAnnotation(annos []model.Annotation, simpleName string) *model.Annotation {
	for i := range annos {
		if annos[i].SimpleName == simpleName && IsLombokAnnotation(annos[i]) {
			return &annos[i]
		}
	}
	return nil
}

func isJPASimpleName(name string) bool {
	switch name {
	case "Entity", "Table", "Id", "EmbeddedId", "GeneratedValue", "Column",
		"OneToMany", "ManyToOne", "ManyToMany", "OneToOne", "MappedSuperclass", "Embeddable":
		return true
	}
	return false
}

// IsJPAEntity reports whether cls is annotated with JPA @Entity.
func IsJPAEntity(cls *model.ClassDecl) bool {
	if cls == nil {
		return false
	}
	for _, a := range cls.Annotations {
		if a.SimpleName == "Entity" {
			if a.FQN == "" || a.FQN == "jakarta.persistence.Entity" || a.FQN == "javax.persistence.Entity" {
				return true
			}
		}
	}
	return false
}

// IsJacksonAnnotated reports whether cls (or any of its fields) carries Jackson annotations.
func IsJacksonAnnotated(cls *model.ClassDecl) bool {
	if cls == nil {
		return false
	}
	check := func(a model.Annotation) bool {
		if strings.HasPrefix(a.FQN, "com.fasterxml.jackson.") {
			return true
		}
		if a.FQN == "" && strings.HasPrefix(a.SimpleName, "Json") {
			return true
		}
		return false
	}
	for _, a := range cls.Annotations {
		if check(a) {
			return true
		}
	}
	for _, f := range cls.Fields {
		for _, a := range f.Annotations {
			if check(a) {
				return true
			}
		}
	}
	return false
}

// FileUsesLombok reports whether jf imports lombok or uses any Lombok annotation.
func FileUsesLombok(jf *model.JavaFile) bool {
	if jf == nil {
		return false
	}
	for _, imp := range jf.Imports {
		if strings.HasPrefix(imp.Path, "lombok.") {
			return true
		}
	}
	for _, cls := range jf.AllClasses {
		for _, a := range cls.Annotations {
			if IsLombokAnnotation(a) {
				return true
			}
		}
		for _, f := range cls.Fields {
			for _, a := range f.Annotations {
				if IsLombokAnnotation(a) {
					return true
				}
			}
		}
	}
	return false
}

// ParseBoolArg extracts a boolean attribute value from an annotation's Args map.
func ParseBoolArg(ann model.Annotation, key string, defaultVal bool) (val bool, explicit bool) {
	raw, ok := ann.Args[key]
	if !ok {
		return defaultVal, false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return defaultVal, false
	}
}

// ParseStringArg extracts a quoted string literal attribute value from an annotation's Args map.
func ParseStringArg(ann model.Annotation, key string) (string, bool) {
	raw, ok := ann.Args[key]
	if !ok {
		return "", false
	}
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		return raw[1 : len(raw)-1], true
	}
	return "", false
}

// ParseStringListArg extracts either `"a"` or `{"a", "b"}` from an annotation attribute.
func ParseStringListArg(ann model.Annotation, key string) []string {
	raw, ok := ann.Args[key]
	if !ok {
		return nil
	}
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "{") && strings.HasSuffix(raw, "}") {
		raw = strings.TrimSpace(raw[1 : len(raw)-1])
	}
	if raw == "" {
		return nil
	}
	var out []string
	for _, item := range splitTopLevel(raw, ',') {
		item = strings.TrimSpace(item)
		if len(item) >= 2 && item[0] == '"' && item[len(item)-1] == '"' {
			out = append(out, item[1:len(item)-1])
		}
	}
	return out
}

// ParseAccessLevel extracts the Java visibility modifier for a Lombok AccessLevel argument.
// Returns (modifier, isNone). modifier is one of "public", "protected", "", "private".
func ParseAccessLevel(ann model.Annotation, argKey string) (modifier string, isNone bool) {
	raw, ok := ann.Args[argKey]
	if !ok && argKey == "value" {
		raw, ok = ann.Args["access"]
	}
	if !ok {
		return "public", false
	}
	v := strings.TrimSpace(raw)
	if idx := strings.LastIndex(v, "."); idx >= 0 {
		v = v[idx+1:]
	}
	switch strings.ToUpper(v) {
	case "NONE":
		return "", true
	case "PRIVATE":
		return "private", false
	case "PACKAGE", "MODULE":
		return "", false
	case "PROTECTED":
		return "protected", false
	default:
		return "public", false
	}
}

// HasNonNullAnnotation reports whether a field carries @NonNull (Lombok or standard).
func HasNonNullAnnotation(f model.FieldDecl) bool {
	for _, a := range f.Annotations {
		if a.SimpleName == "NonNull" {
			return true
		}
	}
	return false
}
