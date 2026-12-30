package config

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

const (
	DiagCodeSyntax          = "lombok.config.syntax"
	DiagCodeUnknownKey      = "lombok.config.unknown-key"
	DiagCodeInvalidValue    = "lombok.config.invalid-value"
	DiagCodeInvalidOperator = "lombok.config.invalid-operator"
)

// Operator represents a lombok.config directive operator.
type Operator string

const (
	OpSet    Operator = "="
	OpAppend Operator = "+="
	OpRemove Operator = "-="
	OpClear  Operator = "clear"
)

// Entry represents a single parsed directive in a lombok.config file.
type Entry struct {
	Line       int // 0-based line number
	Key        string
	Operator   Operator
	Value      string
	KeyStart   int // UTF-16 column
	KeyEnd     int
	ValueStart int
	ValueEnd   int
	LineLen    int
	Raw        string
	Malformed  bool
	ErrorMsg   string
}

// ParsedFile holds all parsed directives from a single lombok.config file.
type ParsedFile struct {
	Path         string
	Text         string
	StopBubbling bool
	Entries      []Entry
}

// EffectiveConfig holds the resolved Lombok configuration after merging the ancestor hierarchy.
type EffectiveConfig struct {
	AccessorsChain               bool
	AccessorsFluent              bool
	AccessorsPrefix              []string
	AccessorsMakeFinal           bool
	AccessorsCapitalization      string // "basic" | "beanspec"
	AddLombokGeneratedAnnotation bool
	AddLombokGeneratedSet        bool
	GetterNoIsPrefix             bool
	LogFieldName                 string
	LogFieldIsStatic             bool
	EqualsAndHashCodeCallSuper   string // "call" | "skip" | "warn"
	EqualsAndHashCodeNoGetters   bool
	ToStringCallSuper            string // "call" | "skip" | "warn"
	ToStringDoNotUseGetters      bool
	ToStringIncludeFieldNames    bool
	ToStringOnlyExplicit         bool
	BuilderClassName             string
	NonNullExceptionType         string
	FieldDefaultsPrivate         bool
	FieldDefaultsFinal           bool
	RawValues                    map[string]string
	RawLists                     map[string][]string // resolved list entries after =, +=, -=, clear
	Sources                      []string            // resolved config file paths from parent to child
}

// DefaultEffectiveConfig returns Project Lombok's built-in defaults.
func DefaultEffectiveConfig() EffectiveConfig {
	return EffectiveConfig{
		AccessorsCapitalization:    "basic",
		LogFieldName:               "log",
		LogFieldIsStatic:           true,
		EqualsAndHashCodeCallSuper: "warn",
		ToStringCallSuper:          "skip",
		ToStringIncludeFieldNames:  true,
		BuilderClassName:           "*Builder",
		NonNullExceptionType:       "NullPointerException",
		RawValues:                  make(map[string]string),
		RawLists:                   make(map[string][]string),
	}
}

// IsConfigFile reports whether p points to a lombok.config file.
func IsConfigFile(p string) bool {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
	return strings.EqualFold(base, "lombok.config")
}

// Parse parses a single lombok.config file into structured entries.
func Parse(filePath, text string) *ParsedFile {
	pf := &ParsedFile{
		Path: filePath,
		Text: text,
	}
	lines := strings.Split(text, "\n")
	for lineIdx, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		// Handle "clear <key>" directive.
		lineUTF16Len := utf16Len(line)
		if strings.HasPrefix(trimmed, "clear ") || strings.HasPrefix(trimmed, "clear\t") {
			rest := strings.TrimSpace(trimmed[len("clear"):])
			keyByteStart := strings.Index(line, rest)
			if rest == "" || strings.ContainsAny(rest, " \t=") {
				pf.Entries = append(pf.Entries, Entry{
					Line:      lineIdx,
					LineLen:   lineUTF16Len,
					Raw:       line,
					Malformed: true,
					ErrorMsg:  "malformed clear directive; expected `clear <key>`",
				})
				continue
			}
			keyStart := utf16Len(line[:max(0, keyByteStart)])
			pf.Entries = append(pf.Entries, Entry{
				Line:     lineIdx,
				Key:      rest,
				Operator: OpClear,
				KeyStart: keyStart,
				KeyEnd:   keyStart + utf16Len(rest),
				LineLen:  lineUTF16Len,
				Raw:      line,
			})
			continue
		}

		// Find first operator: +=, -=, or =
		opIdx, op := findOperator(line)
		if opIdx < 0 {
			pf.Entries = append(pf.Entries, Entry{
				Line:      lineIdx,
				LineLen:   lineUTF16Len,
				Raw:       line,
				Malformed: true,
				ErrorMsg:  "expected `key = value`, `key += value`, `key -= value`, or `clear key`",
			})
			continue
		}

		keyPart := line[:opIdx]
		keyTrim := strings.TrimSpace(keyPart)
		valPart := line[opIdx+len(op):]
		valTrim := strings.TrimSpace(valPart)

		if keyTrim == "" || strings.ContainsAny(keyTrim, " \t") {
			pf.Entries = append(pf.Entries, Entry{
				Line:      lineIdx,
				LineLen:   lineUTF16Len,
				Raw:       line,
				Malformed: true,
				ErrorMsg:  "invalid or missing configuration key before operator",
			})
			continue
		}
		if valTrim == "" {
			keyByteStart := strings.Index(line, keyTrim)
			keyStart := utf16Len(line[:max(0, keyByteStart)])
			pf.Entries = append(pf.Entries, Entry{
				Line:      lineIdx,
				Key:       keyTrim,
				Operator:  op,
				KeyStart:  keyStart,
				KeyEnd:    keyStart + utf16Len(keyTrim),
				LineLen:   lineUTF16Len,
				Raw:       line,
				Malformed: true,
				ErrorMsg:  fmt.Sprintf("missing value for `%s`", keyTrim),
			})
			continue
		}

		keyByteStart := strings.Index(line, keyTrim)
		valRel := strings.Index(valPart, valTrim)
		valByteStart := opIdx + len(op) + max(0, valRel)
		keyStart := utf16Len(line[:max(0, keyByteStart)])
		valStart := utf16Len(line[:valByteStart])

		entry := Entry{
			Line:       lineIdx,
			Key:        keyTrim,
			Operator:   op,
			Value:      valTrim,
			KeyStart:   keyStart,
			KeyEnd:     keyStart + utf16Len(keyTrim),
			ValueStart: valStart,
			ValueEnd:   valStart + utf16Len(valTrim),
			LineLen:    lineUTF16Len,
			Raw:        line,
		}
		pf.Entries = append(pf.Entries, entry)

		if strings.EqualFold(keyTrim, "config.stopBubbling") && op == OpSet && strings.EqualFold(valTrim, "true") {
			pf.StopBubbling = true
		}
	}
	return pf
}

func findOperator(line string) (int, Operator) {
	if idx := strings.Index(line, "+="); idx >= 0 {
		if eqIdx := strings.Index(line, "="); eqIdx < 0 || idx <= eqIdx {
			return idx, OpAppend
		}
	}
	if idx := strings.Index(line, "-="); idx >= 0 {
		if eqIdx := strings.Index(line, "="); eqIdx < 0 || idx <= eqIdx {
			return idx, OpRemove
		}
	}
	if idx := strings.Index(line, "="); idx >= 0 {
		return idx, OpSet
	}
	return -1, ""
}

// Validate checks a parsed lombok.config file and returns editor diagnostics.
func Validate(pf *ParsedFile) []pluginapi.EditorDiagnostic {
	if pf == nil {
		return nil
	}
	var diags []pluginapi.EditorDiagnostic
	for _, e := range pf.Entries {
		if e.Malformed {
			diags = append(diags, pluginapi.EditorDiagnostic{
				Range: pluginapi.EditorRange{
					Start: pluginapi.EditorPosition{Line: e.Line, Column: 0},
					End:   pluginapi.EditorPosition{Line: e.Line, Column: e.LineLen},
				},
				Severity: "error",
				Source:   "lombok",
				Code:     DiagCodeSyntax,
				Message:  e.ErrorMsg,
			})
			continue
		}

		spec, known := LookupKey(e.Key)
		if !known {
			msg := fmt.Sprintf("Unknown Lombok configuration key `%s`.", e.Key)
			if suggestion := closestKnownKey(e.Key); suggestion != "" {
				msg += fmt.Sprintf(" Did you mean `%s`?", suggestion)
			}
			diags = append(diags, pluginapi.EditorDiagnostic{
				Range: pluginapi.EditorRange{
					Start: pluginapi.EditorPosition{Line: e.Line, Column: e.KeyStart},
					End:   pluginapi.EditorPosition{Line: e.Line, Column: e.KeyEnd},
				},
				Severity: "warning",
				Source:   "lombok",
				Code:     DiagCodeUnknownKey,
				Message:  msg,
			})
			continue
		}

		if (e.Operator == OpAppend || e.Operator == OpRemove) && !spec.IsList {
			diags = append(diags, pluginapi.EditorDiagnostic{
				Range: pluginapi.EditorRange{
					Start: pluginapi.EditorPosition{Line: e.Line, Column: e.KeyStart},
					End:   pluginapi.EditorPosition{Line: e.Line, Column: e.ValueEnd},
				},
				Severity: "error",
				Source:   "lombok",
				Code:     DiagCodeInvalidOperator,
				Message:  fmt.Sprintf("Operator `%s` is only valid for list keys; `%s` expects `=` or `clear`.", e.Operator, spec.Key),
			})
			continue
		}

		if e.Operator == OpClear {
			continue
		}

		if errMsg := validateValue(spec, e.Value); errMsg != "" {
			diags = append(diags, pluginapi.EditorDiagnostic{
				Range: pluginapi.EditorRange{
					Start: pluginapi.EditorPosition{Line: e.Line, Column: e.ValueStart},
					End:   pluginapi.EditorPosition{Line: e.Line, Column: e.ValueEnd},
				},
				Severity: "error",
				Source:   "lombok",
				Code:     DiagCodeInvalidValue,
				Message:  errMsg,
			})
		}
	}
	return diags
}

func validateValue(spec KeySpec, val string) string {
	switch spec.Kind {
	case KindBool:
		if !strings.EqualFold(val, "true") && !strings.EqualFold(val, "false") {
			return fmt.Sprintf("Invalid boolean value `%s` for `%s`; expected `true` or `false`.", val, spec.Key)
		}
	case KindFlagUsage, KindCallSuper, KindCapitalization, KindExceptionType, KindNullness:
		for _, allowed := range spec.AllowedValues {
			if strings.EqualFold(val, allowed) {
				return ""
			}
		}
		if spec.Kind == KindNullness && strings.HasPrefix(strings.ToUpper(val), "CUSTOM:") {
			return ""
		}
		return fmt.Sprintf("Invalid value `%s` for `%s`; expected one of: %s.", val, spec.Key, strings.Join(spec.AllowedValues, ", "))
	case KindIdentifier:
		if !isValidJavaIdentifier(val) {
			return fmt.Sprintf("Invalid Java identifier `%s` for `%s`.", val, spec.Key)
		}
	}
	return ""
}

func isValidJavaIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !unicode.IsLetter(r) && r != '_' && r != '$' {
				return false
			}
		} else {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' {
				return false
			}
		}
	}
	return true
}

// ResolveHierarchy resolves the effective Lombok configuration for targetFilePath
// by walking ancestor directories inside the project root and stopping at config.stopBubbling = true.
// targetFilePath must be a clean project-relative path; absolute paths or parent traversals ("..")
// are rejected and return DefaultEffectiveConfig without inheriting workspace root config.
// loader receives normalized project-relative paths like "src/main/java/lombok.config" or "lombok.config".
func ResolveHierarchy(targetFilePath string, loader func(configPath string) (string, bool)) EffectiveConfig {
	eff := DefaultEffectiveConfig()
	if loader == nil {
		return eff
	}

	raw := strings.ReplaceAll(strings.TrimSpace(targetFilePath), "\\", "/")
	if raw == "" || strings.HasPrefix(raw, "/") || hasWindowsDrivePrefix(raw) {
		return eff
	}
	norm := path.Clean(raw)
	if norm == "." || norm == ".." || strings.HasPrefix(norm, "../") {
		return eff
	}
	dir := path.Dir(norm)
	if dir == "." {
		dir = ""
	}

	// Walk from child directory up to root, collecting configs until stopBubbling = true.
	var chain []*ParsedFile
	visited := make(map[string]bool)
	for {
		cfgPath := "lombok.config"
		if dir != "" && dir != "." {
			cfgPath = dir + "/lombok.config"
		}
		if visited[cfgPath] {
			break
		}
		visited[cfgPath] = true

		if text, ok := loader(cfgPath); ok {
			pf := Parse(cfgPath, text)
			chain = append(chain, pf)
			if pf.StopBubbling {
				break
			}
		}
		if dir == "" || dir == "." || dir == "/" {
			break
		}
		parent := path.Dir(dir)
		if parent == dir {
			break
		}
		if parent == "." {
			dir = ""
		} else {
			dir = parent
		}
	}

	// Apply from highest ancestor (root-most) down to nearest child directory.
	for i := len(chain) - 1; i >= 0; i-- {
		applyFile(&eff, chain[i])
	}
	return eff
}

func applyFile(eff *EffectiveConfig, pf *ParsedFile) {
	if pf == nil {
		return
	}
	eff.Sources = append(eff.Sources, pf.Path)
	for _, e := range pf.Entries {
		if e.Malformed {
			continue
		}
		lk := toLowerASCII(e.Key)
		if e.Operator == OpClear {
			delete(eff.RawValues, lk)
			delete(eff.RawLists, lk)
			resetKey(eff, lk)
			continue
		}
		if spec, known := LookupKey(e.Key); known && spec.IsList {
			if eff.RawLists == nil {
				eff.RawLists = make(map[string][]string)
			}
			switch e.Operator {
			case OpSet:
				eff.RawLists[lk] = []string{e.Value}
			case OpAppend:
				if !slices.Contains(eff.RawLists[lk], e.Value) {
					eff.RawLists[lk] = append(eff.RawLists[lk], e.Value)
				}
			case OpRemove:
				eff.RawLists[lk] = slices.DeleteFunc(eff.RawLists[lk], func(s string) bool { return s == e.Value })
			}
			eff.RawValues[lk] = strings.Join(eff.RawLists[lk], ", ")
		} else {
			eff.RawValues[lk] = e.Value
		}
		switch lk {
		case "lombok.accessors.chain":
			if b, ok := parseBool(e.Value); ok {
				eff.AccessorsChain = b
			}
		case "lombok.accessors.fluent":
			if b, ok := parseBool(e.Value); ok {
				eff.AccessorsFluent = b
			}
		case "lombok.accessors.makefinal":
			if b, ok := parseBool(e.Value); ok {
				eff.AccessorsMakeFinal = b
			}
		case "lombok.accessors.capitalization":
			eff.AccessorsCapitalization = toLowerASCII(e.Value)
		case "lombok.accessors.prefix":
			switch e.Operator {
			case OpSet:
				eff.AccessorsPrefix = []string{e.Value}
			case OpAppend:
				if !slices.Contains(eff.AccessorsPrefix, e.Value) {
					eff.AccessorsPrefix = append(eff.AccessorsPrefix, e.Value)
				}
			case OpRemove:
				eff.AccessorsPrefix = slices.DeleteFunc(eff.AccessorsPrefix, func(s string) bool { return s == e.Value })
			}
		case "lombok.addlombokgeneratedannotation":
			if b, ok := parseBool(e.Value); ok {
				eff.AddLombokGeneratedAnnotation = b
				eff.AddLombokGeneratedSet = true
			}
		case "lombok.getter.noisprefix":
			if b, ok := parseBool(e.Value); ok {
				eff.GetterNoIsPrefix = b
			}
		case "lombok.log.fieldname":
			if isValidJavaIdentifier(e.Value) {
				eff.LogFieldName = e.Value
			}
		case "lombok.log.fieldisstatic":
			if b, ok := parseBool(e.Value); ok {
				eff.LogFieldIsStatic = b
			}
		case "lombok.equalsandhashcode.callsuper":
			eff.EqualsAndHashCodeCallSuper = toLowerASCII(e.Value)
		case "lombok.equalsandhashcode.donotusegetters":
			if b, ok := parseBool(e.Value); ok {
				eff.EqualsAndHashCodeNoGetters = b
			}
		case "lombok.tostring.callsuper":
			eff.ToStringCallSuper = toLowerASCII(e.Value)
		case "lombok.tostring.donotusegetters":
			if b, ok := parseBool(e.Value); ok {
				eff.ToStringDoNotUseGetters = b
			}
		case "lombok.tostring.includefieldnames":
			if b, ok := parseBool(e.Value); ok {
				eff.ToStringIncludeFieldNames = b
			}
		case "lombok.tostring.onlyexplicitlyincluded":
			if b, ok := parseBool(e.Value); ok {
				eff.ToStringOnlyExplicit = b
			}
		case "lombok.builder.classname":
			if e.Value != "" {
				eff.BuilderClassName = e.Value
			}
		case "lombok.nonnull.exceptiontype":
			if e.Value != "" {
				eff.NonNullExceptionType = e.Value
			}
		case "lombok.fielddefaults.defaultprivate":
			if b, ok := parseBool(e.Value); ok {
				eff.FieldDefaultsPrivate = b
			}
		case "lombok.fielddefaults.defaultfinal":
			if b, ok := parseBool(e.Value); ok {
				eff.FieldDefaultsFinal = b
			}
		}
	}
}

func resetKey(eff *EffectiveConfig, lk string) {
	def := DefaultEffectiveConfig()
	switch lk {
	case "lombok.accessors.chain":
		eff.AccessorsChain = def.AccessorsChain
	case "lombok.accessors.fluent":
		eff.AccessorsFluent = def.AccessorsFluent
	case "lombok.accessors.prefix":
		eff.AccessorsPrefix = nil
	case "lombok.accessors.makefinal":
		eff.AccessorsMakeFinal = def.AccessorsMakeFinal
	case "lombok.accessors.capitalization":
		eff.AccessorsCapitalization = def.AccessorsCapitalization
	case "lombok.addlombokgeneratedannotation":
		eff.AddLombokGeneratedAnnotation = def.AddLombokGeneratedAnnotation
		eff.AddLombokGeneratedSet = false
	case "lombok.getter.noisprefix":
		eff.GetterNoIsPrefix = def.GetterNoIsPrefix
	case "lombok.log.fieldname":
		eff.LogFieldName = def.LogFieldName
	case "lombok.log.fieldisstatic":
		eff.LogFieldIsStatic = def.LogFieldIsStatic
	case "lombok.equalsandhashcode.callsuper":
		eff.EqualsAndHashCodeCallSuper = def.EqualsAndHashCodeCallSuper
	case "lombok.equalsandhashcode.donotusegetters":
		eff.EqualsAndHashCodeNoGetters = def.EqualsAndHashCodeNoGetters
	case "lombok.tostring.callsuper":
		eff.ToStringCallSuper = def.ToStringCallSuper
	case "lombok.tostring.donotusegetters":
		eff.ToStringDoNotUseGetters = def.ToStringDoNotUseGetters
	case "lombok.tostring.includefieldnames":
		eff.ToStringIncludeFieldNames = def.ToStringIncludeFieldNames
	case "lombok.tostring.onlyexplicitlyincluded":
		eff.ToStringOnlyExplicit = def.ToStringOnlyExplicit
	case "lombok.builder.classname":
		eff.BuilderClassName = def.BuilderClassName
	case "lombok.nonnull.exceptiontype":
		eff.NonNullExceptionType = def.NonNullExceptionType
	case "lombok.fielddefaults.defaultprivate":
		eff.FieldDefaultsPrivate = def.FieldDefaultsPrivate
	case "lombok.fielddefaults.defaultfinal":
		eff.FieldDefaultsFinal = def.FieldDefaultsFinal
	}
}

func parseBool(s string) (bool, bool) {
	switch toLowerASCII(strings.TrimSpace(s)) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

// Complete provides completion suggestions for a lombok.config file at (line, col).
func Complete(req pluginapi.CompletionProviderRequest) pluginapi.CompletionProviderResponse {
	if !IsConfigFile(req.Path) {
		return pluginapi.CompletionProviderResponse{}
	}
	lines := strings.Split(req.Text, "\n")
	if req.Line < 0 || req.Line >= len(lines) {
		return pluginapi.CompletionProviderResponse{}
	}
	line := strings.TrimSuffix(lines[req.Line], "\r")
	byteCol := utf16ColToByteOffset(line, req.Column)
	prefix := line[:byteCol]
	colUTF16 := utf16Len(prefix)
	trimmedPrefix := strings.TrimLeft(prefix, " \t")
	if strings.HasPrefix(trimmedPrefix, "#") {
		return pluginapi.CompletionProviderResponse{}
	}

	// If cursor is after an operator (=, +=, -=), suggest allowed values for the key!
	if opIdx, op := findOperator(prefix); opIdx >= 0 {
		key := strings.TrimSpace(prefix[:opIdx])
		spec, ok := LookupKey(key)
		if !ok || len(spec.AllowedValues) == 0 {
			return pluginapi.CompletionProviderResponse{}
		}
		afterOp := prefix[opIdx+len(op):]
		valPrefix := strings.TrimLeft(afterOp, " \t")
		valStart := colUTF16 - utf16Len(valPrefix)
		var items []pluginapi.CompletionItem
		for _, allowed := range spec.AllowedValues {
			if valPrefix != "" && !strings.HasPrefix(toLowerASCII(allowed), toLowerASCII(valPrefix)) {
				continue
			}
			items = append(items, pluginapi.CompletionItem{
				Label:         allowed,
				Detail:        fmt.Sprintf("%s value (default: %s)", spec.Key, spec.Default),
				Documentation: spec.Description,
				Kind:          "value",
				InsertText:    allowed,
				ReplaceRange: &pluginapi.EditorRange{
					Start: pluginapi.EditorPosition{Line: req.Line, Column: valStart},
					End:   pluginapi.EditorPosition{Line: req.Line, Column: colUTF16},
				},
			})
		}
		return pluginapi.CompletionProviderResponse{Items: items}
	}

	// Key completion (also works after "clear ").
	isClear := false
	keyPrefix := trimmedPrefix
	keyStart := utf16Len(prefix[:len(prefix)-len(trimmedPrefix)])
	if strings.HasPrefix(trimmedPrefix, "clear ") {
		isClear = true
		afterClear := strings.TrimLeft(trimmedPrefix[len("clear"):], " \t")
		keyPrefix = afterClear
		keyStart = colUTF16 - utf16Len(afterClear)
	}

	lowerPrefix := toLowerASCII(keyPrefix)
	var items []pluginapi.CompletionItem
	for _, spec := range KnownKeys {
		if lowerPrefix != "" && !strings.Contains(toLowerASCII(spec.Key), lowerPrefix) {
			continue
		}
		insert := spec.Key
		if !isClear {
			if spec.IsList {
				insert = spec.Key + " += "
			} else {
				insert = spec.Key + " = "
			}
		}
		detail := fmt.Sprintf("default: %s", spec.Default)
		if len(spec.AllowedValues) > 0 {
			detail = fmt.Sprintf("[%s] (default: %s)", strings.Join(spec.AllowedValues, " | "), spec.Default)
		}
		items = append(items, pluginapi.CompletionItem{
			Label:         spec.Key,
			Detail:        detail,
			Documentation: spec.Description,
			Kind:          "property",
			InsertText:    insert,
			FilterText:    spec.Key,
			ReplaceRange: &pluginapi.EditorRange{
				Start: pluginapi.EditorPosition{Line: req.Line, Column: keyStart},
				End:   pluginapi.EditorPosition{Line: req.Line, Column: colUTF16},
			},
		})
	}
	return pluginapi.CompletionProviderResponse{Items: items}
}

// Hover returns Markdown documentation when hovering a key in lombok.config.
func Hover(req pluginapi.HoverProviderRequest, eff *EffectiveConfig) pluginapi.HoverProviderResponse {
	if !IsConfigFile(req.Path) {
		return pluginapi.HoverProviderResponse{}
	}
	pf := Parse(req.Path, req.Text)
	for _, e := range pf.Entries {
		if e.Line != req.Line || e.Malformed || e.Key == "" {
			continue
		}
		if req.Column < e.KeyStart || req.Column > e.KeyEnd {
			continue
		}
		spec, ok := LookupKey(e.Key)
		if !ok {
			md := fmt.Sprintf("### `%s`\n\nUnknown Project Lombok configuration key.", e.Key)
			if sugg := closestKnownKey(e.Key); sugg != "" {
				md += fmt.Sprintf(" Did you mean `%s`?", sugg)
			}
			return pluginapi.HoverProviderResponse{
				Handled:  true,
				Markdown: md,
				Range: &pluginapi.EditorRange{
					Start: pluginapi.EditorPosition{Line: e.Line, Column: e.KeyStart},
					End:   pluginapi.EditorPosition{Line: e.Line, Column: e.KeyEnd},
				},
			}
		}

		var sb strings.Builder
		sb.WriteString("### `")
		sb.WriteString(spec.Key)
		sb.WriteString("`\n\n")
		sb.WriteString(spec.Description)
		sb.WriteString("\n\n")
		sb.WriteString(fmt.Sprintf("- **Type**: `%s`\n", spec.Kind))
		sb.WriteString(fmt.Sprintf("- **Default**: `%s`\n", spec.Default))
		if len(spec.AllowedValues) > 0 {
			sb.WriteString(fmt.Sprintf("- **Allowed values**: `%s`\n", strings.Join(spec.AllowedValues, "`, `")))
		}
		if eff != nil {
			lk := toLowerASCII(spec.Key)
			if spec.IsList {
				if list, exists := eff.RawLists[lk]; exists {
					if len(list) == 0 {
						sb.WriteString("- **Effective value**: `(empty)`\n")
					} else {
						sb.WriteString(fmt.Sprintf("- **Effective value**: `%s`\n", strings.Join(list, "`, `")))
					}
				}
			} else if cur, exists := eff.RawValues[lk]; exists {
				sb.WriteString(fmt.Sprintf("- **Effective value**: `%s`\n", cur))
			}
		}
		return pluginapi.HoverProviderResponse{
			Handled:  true,
			Markdown: sb.String(),
			Range: &pluginapi.EditorRange{
				Start: pluginapi.EditorPosition{Line: e.Line, Column: e.KeyStart},
				End:   pluginapi.EditorPosition{Line: e.Line, Column: e.KeyEnd},
			},
		}
	}
	return pluginapi.HoverProviderResponse{}
}

// EffectiveAddGenerated returns whether @lombok.Generated should be emitted during Delombok.
func (e EffectiveConfig) EffectiveAddGenerated(settings model.Settings) bool {
	if e.AddLombokGeneratedSet {
		return e.AddLombokGeneratedAnnotation
	}
	return settings.DelombokAddGeneratedAnno
}

func closestKnownKey(input string) string {
	low := toLowerASCII(input)
	bestKey := ""
	bestDist := 999
	for _, spec := range KnownKeys {
		d := levenshtein(low, toLowerASCII(spec.Key))
		if d < bestDist {
			bestDist = d
			bestKey = spec.Key
		}
	}
	if bestDist <= 6 && bestDist <= len(input)/2+2 {
		return bestKey
	}
	return ""
}

func levenshtein(a, b string) int {
	la, lb := len(a), len(b)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, min(curr[j-1]+1, prev[j-1]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

func hasWindowsDrivePrefix(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':'
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		l := utf16.RuneLen(r)
		if l < 0 {
			l = 1
		}
		n += l
	}
	return n
}

func utf16ColToByteOffset(line string, col int) int {
	if col <= 0 {
		return 0
	}
	curUTF16 := 0
	off := 0
	for off < len(line) {
		r, sz := utf8.DecodeRuneInString(line[off:])
		rLen := utf16.RuneLen(r)
		if rLen < 0 {
			rLen = 1
		}
		if curUTF16+rLen > col {
			return off
		}
		curUTF16 += rLen
		off += sz
		if curUTF16 == col {
			return off
		}
	}
	return len(line)
}
