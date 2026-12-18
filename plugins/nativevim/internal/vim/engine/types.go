// Package engine implements a pure-Go, UI-independent composable Vim state
// machine supporting orthogonal [register][count][operator][count2](motion|text-object)
// grammar, Visual/VisualLine/VisualBlock/Replace/CommandLine modes, command-AST
// dot-repeat, registers, macros, Ex commands, .ideavimrc mappings, and bounded
// pure-Go Vim regex search.
package engine

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Mode identifies the current Vim editing mode.
type Mode string

const (
	ModeNormal          Mode = "normal"
	ModeInsert          Mode = "insert"
	ModeVisual          Mode = "visual"
	ModeVisualLine      Mode = "visual-line"
	ModeVisualBlock     Mode = "visual-block"
	ModeOperatorPending Mode = "operator-pending"
	ModeReplace         Mode = "replace"
	ModeCommandLine     Mode = "command-line"
)

// DisplayLabel returns the uppercase status-bar label for m.
func (m Mode) DisplayLabel() string {
	switch m {
	case ModeInsert:
		return "INSERT"
	case ModeVisual:
		return "VISUAL"
	case ModeVisualLine:
		return "V-LINE"
	case ModeVisualBlock:
		return "V-BLOCK"
	case ModeReplace:
		return "REPLACE"
	case ModeCommandLine:
		return "COMMAND"
	case ModeOperatorPending:
		return "NORMAL"
	default:
		return "NORMAL"
	}
}

// IsVisual reports whether m is any Visual selection mode.
func (m Mode) IsVisual() bool {
	return m == ModeVisual || m == ModeVisualLine || m == ModeVisualBlock
}

// CaretShape returns the preferred caret presentation for m.
func (m Mode) CaretShape(normalShape string) string {
	switch m {
	case ModeInsert:
		return "beam"
	case ModeReplace, ModeOperatorPending:
		return "underline"
	default:
		if normalShape == "beam" || normalShape == "underline" || normalShape == "block" {
			return normalShape
		}
		return "block"
	}
}

// KeyInput represents one normalized hardware key press fed to the engine.
type KeyInput struct {
	Key   string // e.g. "a", "A", "3", "escape", "enter", "backspace", "space", "ctrl+r", "ctrl+v"
	Text  string // printable text if any
	Ctrl  bool
	Shift bool
	Alt   bool
	Meta  bool
}

// CanonicalKey returns the normalized key token used across the engine and mappings.
func (k KeyInput) CanonicalKey() string {
	if k.Ctrl {
		base := strings.ToLower(strings.TrimPrefix(k.Key, "ctrl+"))
		return "ctrl+" + base
	}
	if k.Key == "space" || k.Text == " " {
		return " "
	}
	if len(k.Text) > 0 && !k.Alt && !k.Meta && k.Key != "enter" && k.Key != "tab" && k.Key != "escape" && k.Key != "backspace" && k.Key != "delete" {
		return k.Text
	}
	return k.Key
}

// DocState is the snapshot of the active document before processing a key.
type DocState struct {
	ID       string
	Text     string
	Caret    int // UTF-8 byte offset
	ReadOnly bool
}

// Edit represents an atomic UTF-8 byte range replacement [Start, End) -> Text.
type Edit struct {
	Start int
	End   int
	Text  string
}

// SelectionRange represents a selection in UTF-8 byte offsets from Anchor to Head.
type SelectionRange struct {
	Anchor int
	Head   int
}

// Highlight represents a search match highlight range in UTF-8 byte offsets.
type Highlight struct {
	Start   int
	End     int
	Current bool
}

// PromptSpec asks the host UI to open an inline Ex or Search prompt.
type PromptSpec struct {
	ID           string
	Prefix       string // ":", "/", "?"
	InitialValue string
}

// ExActionKind classifies structured Ex commands returned to the host.
type ExActionKind string

const (
	ExSave         ExActionKind = "save"
	ExSaveAll      ExActionKind = "saveAll"
	ExClose        ExActionKind = "close"
	ExCloseAll     ExActionKind = "closeAll"
	ExSaveAndClose ExActionKind = "saveAndClose"
	ExIDEAction    ExActionKind = "action"
	ExGotoLine     ExActionKind = "gotoLine"
	ExNoHLSearch   ExActionKind = "noh"
	ExSetOption    ExActionKind = "set"
	ExError        ExActionKind = "error"
)

// ExAction describes a parsed Ex command to execute on the host or buffer.
type ExAction struct {
	Kind     ExActionKind
	ActionID string
	Line     int // 1-based line number for ExGotoLine
	Error    string
}

// StepResult is the complete, deterministic output of handling one key or prompt.
type StepResult struct {
	Consumed            bool
	Edits               []Edit
	NewText             string
	TextChanged         bool
	Caret               int
	Selections          []SelectionRange
	RevealCaret         bool
	Mode                Mode
	CaretShape          string
	CapturePrintable    bool
	PendingDisplay      string
	StatusMessage       string
	Highlights          []Highlight
	UpdateHighlights    bool
	OpenPrompt          *PromptSpec
	ExAction            *ExAction
	HostCommand         string // undo, redo, pageUp, pageDown, indent, outdent, deleteWordLeft, moveWordLeft
	IDEAction           string
	ClipboardWrite      *string
	NeedClipboardRead   bool
	ClipboardReadReg    string
	ClipboardPasteAfter bool
	ClipboardInsertMode bool
}

// TextRange is a byte range [Start, End) produced by a text object or motion.
type TextRange struct {
	Start    int
	End      int
	Linewise bool
	Valid    bool
}

// Position is a 0-based line and UTF-16 column, matching NSGo's editor.Position.
type Position struct {
	Line   int
	Column int
}

// LineIndex maps between UTF-8 byte offsets and 0-based lines / UTF-16 columns.
type LineIndex struct {
	Text  string
	lines []int
}

// BuildLineIndex builds a LineIndex over text.
func BuildLineIndex(text string) LineIndex {
	lines := []int{0}
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			lines = append(lines, i+1)
		}
	}
	return LineIndex{Text: text, lines: lines}
}

// LineCount returns the number of lines (at least 1).
func (idx LineIndex) LineCount() int {
	return len(idx.lines)
}

// LineBounds returns the byte [start, end) of line (excluding trailing '\n').
func (idx LineIndex) LineBounds(line int) (int, int) {
	if len(idx.lines) == 0 {
		return 0, 0
	}
	line = min(max(line, 0), len(idx.lines)-1)
	start := idx.lines[line]
	end := len(idx.Text)
	if line+1 < len(idx.lines) {
		end = idx.lines[line+1] - 1
	}
	return start, end
}

// LineOf returns the 0-based line index containing byte offset off.
func (idx LineIndex) LineOf(off int) int {
	off = ClampUTF8(idx.Text, off)
	line, exact := slices.BinarySearch(idx.lines, off)
	if !exact {
		line--
	}
	return min(max(line, 0), len(idx.lines)-1)
}

// PositionOf converts a UTF-8 byte offset to a 0-based line and UTF-16 column.
func (idx LineIndex) PositionOf(off int) Position {
	off = ClampUTF8(idx.Text, off)
	line := idx.LineOf(off)
	start := idx.lines[line]
	return Position{Line: line, Column: UTF16Len(idx.Text[start:off])}
}

// OffsetOf converts a 0-based line and UTF-16 column to a valid UTF-8 byte offset.
func (idx LineIndex) OffsetOf(p Position) int {
	start, end := idx.LineBounds(p.Line)
	if p.Column <= 0 {
		return start
	}
	units := 0
	for i, r := range idx.Text[start:end] {
		if units >= p.Column {
			return start + i
		}
		units += utf16.RuneLen(r)
	}
	return end
}

// RuneColumnOf returns the 0-based rune column of off on its line.
func (idx LineIndex) RuneColumnOf(off int) int {
	off = ClampUTF8(idx.Text, off)
	line := idx.LineOf(off)
	start := idx.lines[line]
	return utf8.RuneCountInString(idx.Text[start:off])
}

// OffsetAtRuneColumn returns the byte offset at runeCol on line (clamped to line end, or last rune if normalClamp).
func (idx LineIndex) OffsetAtRuneColumn(line, runeCol int, normalClamp bool) int {
	start, end := idx.LineBounds(line)
	if start == end || runeCol <= 0 {
		return start
	}
	col := 0
	off := start
	for off < end {
		if col == runeCol {
			return off
		}
		_, sz := utf8.DecodeRuneInString(idx.Text[off:end])
		next := off + sz
		if normalClamp && next >= end {
			return off
		}
		off = next
		col++
	}
	if normalClamp && end > start {
		return PrevRune(idx.Text, end)
	}
	return end
}

// ClampUTF8 clamps off to [0, len(text)] and steps back to a valid UTF-8 rune start.
func ClampUTF8(text string, off int) int {
	if off <= 0 {
		return 0
	}
	if off >= len(text) {
		return len(text)
	}
	for off > 0 && !utf8.RuneStart(text[off]) {
		off--
	}
	return off
}

// ClampNormalCaret clamps caret so it sits on a valid character of its line (not on '\n' unless line is empty).
func ClampNormalCaret(text string, off int) int {
	off = ClampUTF8(text, off)
	idx := BuildLineIndex(text)
	line := idx.LineOf(off)
	start, end := idx.LineBounds(line)
	if start == end {
		return start
	}
	if off >= end {
		return PrevRune(text, end)
	}
	return off
}

// PrevRune returns the byte offset of the rune preceding off.
func PrevRune(text string, off int) int {
	off = ClampUTF8(text, off)
	if off <= 0 {
		return 0
	}
	_, sz := utf8.DecodeLastRuneInString(text[:off])
	return off - sz
}

// NextRune returns the byte offset after the rune at off.
func NextRune(text string, off int) int {
	off = ClampUTF8(text, off)
	if off >= len(text) {
		return len(text)
	}
	_, sz := utf8.DecodeRuneInString(text[off:])
	return off + sz
}

// RuneAt returns the rune at byte offset off (or 0 at EOF).
func RuneAt(text string, off int) rune {
	if off < 0 || off >= len(text) {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(text[off:])
	return r
}

// UTF16Len returns the number of UTF-16 code units in s.
func UTF16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// ApplyEditsToText applies non-overlapping edits (in any order) to text and returns the result.
func ApplyEditsToText(text string, edits []Edit) string {
	if len(edits) == 0 {
		return text
	}
	sorted := slices.Clone(edits)
	slices.SortFunc(sorted, func(a, b Edit) int {
		if a.Start != b.Start {
			return a.Start - b.Start
		}
		return a.End - b.End
	})
	var b strings.Builder
	cur := 0
	for _, ed := range sorted {
		s := ClampUTF8(text, ed.Start)
		e := ClampUTF8(text, ed.End)
		if e < s {
			s, e = e, s
		}
		if s < cur {
			continue
		}
		b.WriteString(text[cur:s])
		b.WriteString(ed.Text)
		cur = e
	}
	b.WriteString(text[cur:])
	return b.String()
}

type charClass uint8

const (
	classBlank charClass = iota
	classWord
	classPunct
	classNewline
)

func classifyRune(r rune, bigWord bool) charClass {
	if r == '\n' {
		return classNewline
	}
	if unicode.IsSpace(r) {
		return classBlank
	}
	if bigWord {
		return classWord
	}
	if r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) {
		return classWord
	}
	return classPunct
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func firstNonBlankOnLine(idx LineIndex, line int) int {
	start, end := idx.LineBounds(line)
	off := start
	for off < end {
		r, sz := utf8.DecodeRuneInString(idx.Text[off:end])
		if r != ' ' && r != '\t' {
			return off
		}
		off += sz
	}
	return start
}
