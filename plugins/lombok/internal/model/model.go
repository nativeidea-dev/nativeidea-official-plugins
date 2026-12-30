package model

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

// Settings holds user-configurable Lombok plugin settings.
type Settings struct {
	EnableDiagnostics        bool
	WarnJPAEntityPitfalls    bool
	WarnMissingDependency    bool
	EnableConfigSupport      bool
	DelombokAddGeneratedAnno bool
	DelombokIndent           string // "auto", "2", "4", "tab"
}

// DefaultSettings returns the default settings matching nativeidea-plugin.yaml.
func DefaultSettings() Settings {
	return Settings{
		EnableDiagnostics:        true,
		WarnJPAEntityPitfalls:    true,
		WarnMissingDependency:    true,
		EnableConfigSupport:      true,
		DelombokAddGeneratedAnno: false,
		DelombokIndent:           "auto",
	}
}

// Span identifies a half-open UTF-8 byte range [Start, End) in a source string.
type Span struct {
	Start int
	End   int
}

// Valid reports whether the span represents a non-empty, well-ordered range.
func (s Span) Valid() bool {
	return s.Start >= 0 && s.End >= s.Start
}

// ContainsOffset reports whether byte offset lies within [Start, End].
func (s Span) ContainsOffset(offset int) bool {
	return s.Valid() && offset >= s.Start && offset <= s.End
}

// LineIndex maps between UTF-8 byte offsets and 0-based (line, UTF-16 column) positions.
type LineIndex struct {
	text       string
	lineStarts []int // byte offset of each 0-based line start
}

// NewLineIndex builds a fast LineIndex for text.
func NewLineIndex(text string) *LineIndex {
	starts := []int{0}
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &LineIndex{text: text, lineStarts: starts}
}

// LineCount returns the number of lines in the document.
func (li *LineIndex) LineCount() int {
	if li == nil || len(li.lineStarts) == 0 {
		return 0
	}
	return len(li.lineStarts)
}

// OffsetToPos converts a UTF-8 byte offset into a 0-based (Line, UTF-16 Column) EditorPosition.
func (li *LineIndex) OffsetToPos(offset int) pluginapi.EditorPosition {
	if li == nil || len(li.lineStarts) == 0 {
		return pluginapi.EditorPosition{}
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(li.text) {
		offset = len(li.text)
	}
	// Binary search last lineStart <= offset.
	lo, hi := 0, len(li.lineStarts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if li.lineStarts[mid] <= offset {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	lineStart := li.lineStarts[lo]
	col := utf16Len(li.text[lineStart:offset])
	return pluginapi.EditorPosition{Line: lo, Column: col}
}

// PosToOffset converts a 0-based (Line, UTF-16 Column) position into a UTF-8 byte offset.
func (li *LineIndex) PosToOffset(line, col int) int {
	if li == nil || len(li.lineStarts) == 0 {
		return 0
	}
	if line < 0 {
		return 0
	}
	if line >= len(li.lineStarts) {
		return len(li.text)
	}
	start := li.lineStarts[line]
	end := len(li.text)
	if line+1 < len(li.lineStarts) {
		end = li.lineStarts[line+1]
		if end > start && li.text[end-1] == '\n' {
			end--
		}
		if end > start && li.text[end-1] == '\r' {
			end--
		}
	}
	if col <= 0 {
		return start
	}
	curUTF16 := 0
	off := start
	for off < end {
		r, sz := utf8.DecodeRuneInString(li.text[off:end])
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
	return end
}

// SpanToRange converts a UTF-8 byte Span to a pluginapi.EditorRange.
func (li *LineIndex) SpanToRange(s Span) pluginapi.EditorRange {
	return pluginapi.EditorRange{
		Start: li.OffsetToPos(s.Start),
		End:   li.OffsetToPos(s.End),
	}
}

// SpanToTextEdit creates a LanguageTextEdit replacing Span with newText.
func (li *LineIndex) SpanToTextEdit(s Span, newText string) pluginapi.LanguageTextEdit {
	r := li.SpanToRange(s)
	return pluginapi.LanguageTextEdit{
		StartLine:   r.Start.Line,
		StartColumn: r.Start.Column,
		EndLine:     r.End.Line,
		EndColumn:   r.End.Column,
		NewText:     newText,
	}
}

// FullDocumentEdit creates a single LanguageTextEdit replacing the entire document.
func (li *LineIndex) FullDocumentEdit(newText string) pluginapi.LanguageTextEdit {
	end := li.OffsetToPos(len(li.text))
	return pluginapi.LanguageTextEdit{
		StartLine:   0,
		StartColumn: 0,
		EndLine:     end.Line,
		EndColumn:   end.Column,
		NewText:     newText,
	}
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

// DetectIndent detects the dominant indentation unit in a Java file, or honors the explicit setting.
func DetectIndent(text, pref string) string {
	switch strings.ToLower(strings.TrimSpace(pref)) {
	case "2":
		return "  "
	case "4":
		return "    "
	case "tab":
		return "\t"
	}
	twoSpaces := 0
	fourSpaces := 0
	tabs := 0
	for _, line := range strings.Split(text, "\n") {
		if len(line) == 0 {
			continue
		}
		if line[0] == '\t' {
			tabs++
			continue
		}
		spaces := 0
		for spaces < len(line) && line[spaces] == ' ' {
			spaces++
		}
		if spaces == 0 || spaces == len(line) {
			continue
		}
		if line[spaces] == '*' {
			continue // javadoc continuation line " * ..."
		}
		switch spaces {
		case 2:
			twoSpaces++
		case 4:
			fourSpaces++
		}
	}
	if tabs > fourSpaces && tabs > twoSpaces {
		return "\t"
	}
	if twoSpaces > fourSpaces {
		return "  "
	}
	return "    "
}

// DetectLineEnding returns "\r\n" if CRLF is dominant, otherwise "\n".
func DetectLineEnding(text string) string {
	if strings.Contains(text, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

// ImportDecl represents a Java import statement.
type ImportDecl struct {
	Path     string // e.g. "lombok.Data" or "lombok.*"
	IsStatic bool
	Wildcard bool
	Span     Span // includes trailing newline if on its own line
	StmtSpan Span // exact "import ...;" span
}

// Annotation represents a parsed Java annotation such as @Getter(AccessLevel.PROTECTED).
type Annotation struct {
	Name       string            // raw name after '@', e.g. "Getter", "Builder.Default", "lombok.Data"
	SimpleName string            // normalized name, e.g. "Getter", "Builder.Default", "Data"
	FQN        string            // resolved FQN if known from imports or explicit qualification
	RawArgs    string            // raw text inside (...), empty if no parens
	Args       map[string]string // parsed key -> raw value expression ("value" for positional arg)
	Span       Span              // exact '@Name(...)' span
	LineSpan   Span              // full line span including leading indent and trailing newline if alone on line
}

// ParamDecl represents a Java method or constructor parameter.
type ParamDecl struct {
	Annotations []Annotation
	IsFinal     bool
	Type        string
	Name        string
	Span        Span
}

// FieldDecl represents a Java field declaration inside a class.
type FieldDecl struct {
	Annotations  []Annotation
	Modifiers    []string // public, protected, private, static, final, transient, volatile
	Type         string
	Name         string
	Initializer  string // trimmed initializer expression after '=', empty if none
	HasInit      bool
	InitSpan     Span // span covering optional leading spaces + '=' + initializer expression
	MultiDeclar  bool // true if part of a multi-variable declaration like "int a, b;"
	Span         Span // full field declaration span (from first annotation/modifier through ';')
	DeclLineSpan Span // full lines including leading indent and trailing newline
	NameSpan     Span // span of field identifier
}

// HasModifier reports whether the field has the given Java modifier.
func (f FieldDecl) HasModifier(mod string) bool {
	for _, m := range f.Modifiers {
		if m == mod {
			return true
		}
	}
	return false
}

// IsStatic reports whether the field is static.
func (f FieldDecl) IsStatic() bool { return f.HasModifier("static") }

// IsFinal reports whether the field is final.
func (f FieldDecl) IsFinal() bool { return f.HasModifier("final") }

// IsTransient reports whether the field is transient.
func (f FieldDecl) IsTransient() bool { return f.HasModifier("transient") }

// Visibility returns "public", "protected", "private", or "" (package-private).
func (f FieldDecl) Visibility() string {
	for _, m := range f.Modifiers {
		if m == "public" || m == "protected" || m == "private" {
			return m
		}
	}
	return ""
}

// ConstructorDecl represents a Java constructor declaration.
type ConstructorDecl struct {
	Annotations []Annotation
	Modifiers   []string
	Name        string
	Params      []ParamDecl
	Body        string // raw text inside '{' ... '}'
	Span        Span   // full constructor span including annotations & closing '}'
	LineSpan    Span   // full lines including leading indent & trailing newline
	HeaderSpan  Span   // signature span up to '{'
}

// Visibility returns "public", "protected", "private", or "" (package-private).
func (c ConstructorDecl) Visibility() string {
	for _, m := range c.Modifiers {
		if m == "public" || m == "protected" || m == "private" {
			return m
		}
	}
	return ""
}

// MethodDecl represents a Java method declaration.
type MethodDecl struct {
	Annotations []Annotation
	Modifiers   []string
	TypeParams  string
	ReturnType  string
	Name        string
	Params      []ParamDecl
	Body        string // raw text inside '{' ... '}' (empty if abstract/interface method)
	HasBody     bool
	Span        Span // full method span including annotations & closing '}' or ';'
	LineSpan    Span // full lines including leading indent & trailing newline
	NameSpan    Span // span of method identifier
}

// HasModifier reports whether the method has the given Java modifier.
func (m MethodDecl) HasModifier(mod string) bool {
	for _, mm := range m.Modifiers {
		if mm == mod {
			return true
		}
	}
	return false
}

// IsStatic reports whether the method is static.
func (m MethodDecl) IsStatic() bool { return m.HasModifier("static") }

// Visibility returns "public", "protected", "private", or "" (package-private).
func (m MethodDecl) Visibility() string {
	for _, mm := range m.Modifiers {
		if mm == "public" || mm == "protected" || mm == "private" {
			return mm
		}
	}
	return ""
}

// ClassDecl represents a Java class, record, enum, or interface declaration.
type ClassDecl struct {
	Kind         string // "class", "interface", "enum", "record"
	Name         string
	TypeParams   string // e.g. "<T, U extends Comparable<T>>"
	Extends      string
	Implements   string
	Annotations  []Annotation
	Modifiers    []string
	Indent       string // leading indentation of the class declaration line
	MemberIndent string // indentation of members inside the class body
	Span         Span   // from first annotation/modifier through closing '}'
	HeaderSpan   Span   // from first annotation/modifier through '{'
	NameSpan     Span   // span of class identifier
	OpenBrace    int    // byte offset of '{'
	CloseBrace   int    // byte offset of matching '}'
	Fields       []FieldDecl
	Constructors []ConstructorDecl
	Methods      []MethodDecl
	Nested       []*ClassDecl
	Parent       *ClassDecl
}

// HasModifier reports whether the class has the given Java modifier.
func (c *ClassDecl) HasModifier(mod string) bool {
	for _, m := range c.Modifiers {
		if m == mod {
			return true
		}
	}
	return false
}

// IsFinal reports whether the class is declared final.
func (c *ClassDecl) IsFinal() bool { return c.HasModifier("final") }

// IsAbstract reports whether the class is declared abstract.
func (c *ClassDecl) IsAbstract() bool { return c.HasModifier("abstract") }

// Visibility returns "public", "protected", "private", or "" (package-private).
func (c *ClassDecl) Visibility() string {
	for _, m := range c.Modifiers {
		if m == "public" || m == "protected" || m == "private" {
			return m
		}
	}
	return ""
}

// JavaFile represents a parsed Java source file.
type JavaFile struct {
	Path        string
	Text        string
	LineIndex   *LineIndex
	Package     string
	PackageSpan Span
	Imports     []ImportDecl
	Classes     []*ClassDecl // top-level classes
	AllClasses  []*ClassDecl // flattened list including nested classes (outer before inner)
}

// FindClassAtOffset returns the innermost class whose Span contains offset.
func (jf *JavaFile) FindClassAtOffset(offset int) *ClassDecl {
	if jf == nil {
		return nil
	}
	var best *ClassDecl
	for _, cls := range jf.AllClasses {
		if cls.Span.ContainsOffset(offset) {
			if best == nil || (cls.Span.End-cls.Span.Start) <= (best.Span.End-best.Span.Start) {
				best = cls
			}
		}
	}
	return best
}

// FindAnnotationAtOffset finds a class-level or field-level annotation containing offset.
func (jf *JavaFile) FindAnnotationAtOffset(offset int) (*ClassDecl, *FieldDecl, *Annotation) {
	if jf == nil {
		return nil, nil, nil
	}
	for _, cls := range jf.AllClasses {
		for i := range cls.Annotations {
			if cls.Annotations[i].Span.ContainsOffset(offset) {
				return cls, nil, &cls.Annotations[i]
			}
		}
		for fi := range cls.Fields {
			for ai := range cls.Fields[fi].Annotations {
				if cls.Fields[fi].Annotations[ai].Span.ContainsOffset(offset) {
					return cls, &cls.Fields[fi], &cls.Fields[fi].Annotations[ai]
				}
			}
		}
	}
	return nil, nil, nil
}
