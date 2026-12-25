package gjf

import (
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

// NormalizeEditorRange ensures Start <= End.
func NormalizeEditorRange(rng pluginapi.EditorRange) pluginapi.EditorRange {
	if comparePos(rng.Start, rng.End) > 0 {
		return pluginapi.EditorRange{Start: rng.End, End: rng.Start}
	}
	return rng
}

func comparePos(a, b pluginapi.EditorPosition) int {
	if a.Line != b.Line {
		if a.Line < b.Line {
			return -1
		}
		return 1
	}
	if a.Column != b.Column {
		if a.Column < b.Column {
			return -1
		}
		return 1
	}
	return 0
}

// SelectionToRange extracts the first non-empty selection from an editor snapshot
// and returns it normalized so Start <= End.
func SelectionToRange(selections []pluginapi.EditorSelection) (pluginapi.EditorRange, bool) {
	for _, sel := range selections {
		if sel.Anchor != sel.Head {
			return NormalizeEditorRange(pluginapi.EditorRange{
				Start: sel.Anchor,
				End:   sel.Head,
			}), true
		}
	}
	return pluginapi.EditorRange{}, false
}

// PositionToUTF8Offset converts a 0-based line and UTF-16 column position to a
// clamped UTF-8 byte offset within text.
func PositionToUTF8Offset(text string, pos pluginapi.EditorPosition) int {
	if pos.Line < 0 {
		return 0
	}
	line := 0
	i := 0
	for i < len(text) && line < pos.Line {
		if text[i] == '\n' {
			line++
		}
		i++
	}
	if line < pos.Line {
		return len(text)
	}
	if pos.Column <= 0 {
		return i
	}
	col := 0
	for i < len(text) {
		if text[i] == '\n' {
			break
		}
		if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			break
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		u16Len := utf16.RuneLen(r)
		if u16Len < 1 {
			u16Len = 1
		}
		if col+u16Len > pos.Column {
			break
		}
		col += u16Len
		i += size
	}
	return i
}

// UTF8OffsetToPosition converts a UTF-8 byte offset to a 0-based line and UTF-16 column.
// CRLF ("\r\n") terminators are treated symmetrically with PositionToUTF8Offset so the
// trailing "\r" before "\n" does not inflate the line's column count.
func UTF8OffsetToPosition(text string, byteOffset int) pluginapi.EditorPosition {
	if byteOffset < 0 {
		byteOffset = 0
	}
	if byteOffset > len(text) {
		byteOffset = len(text)
	}
	line := 0
	col := 0
	for i := 0; i < byteOffset; {
		if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		if i+size > byteOffset {
			break
		}
		if r == '\n' {
			line++
			col = 0
		} else {
			u16Len := utf16.RuneLen(r)
			if u16Len < 1 {
				u16Len = 1
			}
			col += u16Len
		}
		i += size
	}
	return pluginapi.EditorPosition{Line: line, Column: col}
}

// UTF8OffsetToUTF16Offset converts a UTF-8 byte offset to a 0-based UTF-16 code unit offset.
// google-java-format's --offset and --length flags operate in Java char (UTF-16 code unit) indices.
func UTF8OffsetToUTF16Offset(text string, byteOffset int) int {
	if byteOffset <= 0 {
		return 0
	}
	if byteOffset > len(text) {
		byteOffset = len(text)
	}
	units := 0
	for i := 0; i < byteOffset; {
		r, size := utf8.DecodeRuneInString(text[i:])
		if i+size > byteOffset {
			break
		}
		u16Len := utf16.RuneLen(r)
		if u16Len < 1 {
			u16Len = 1
		}
		units += u16Len
		i += size
	}
	return units
}

// SelectionToUTF16Span converts an EditorRange (0-based line + UTF-16 column)
// into exact 0-based UTF-16 code unit (offset, length) suitable for
// google-java-format's --offset and --length flags.
func SelectionToUTF16Span(text string, rng pluginapi.EditorRange) (offset int, length int, ok bool) {
	norm := NormalizeEditorRange(rng)
	startByte := PositionToUTF8Offset(text, norm.Start)
	endByte := PositionToUTF8Offset(text, norm.End)
	if endByte <= startByte {
		return 0, 0, false
	}
	startU16 := UTF8OffsetToUTF16Offset(text, startByte)
	endU16 := UTF8OffsetToUTF16Offset(text, endByte)
	if endU16 <= startU16 {
		return 0, 0, false
	}
	return startU16, endU16 - startU16, true
}

// SelectionToLineRange converts an EditorRange (0-based line + UTF-16 column)
// into a 1-based inclusive line range [startLine, endLine] suitable for
// google-java-format's --lines start:end flag.
func SelectionToLineRange(text string, rng pluginapi.EditorRange) (startLine int, endLine int, ok bool) {
	norm := NormalizeEditorRange(rng)
	if norm.Start == norm.End {
		return 0, 0, false
	}
	totalLines := countLines(text)
	if totalLines == 0 {
		return 0, 0, false
	}
	s := norm.Start.Line
	e := norm.End.Line
	// If selection ends at column 0 on a subsequent line, exclude that trailing line.
	if norm.End.Column == 0 && e > s {
		e--
	}
	if s < 0 {
		s = 0
	}
	if e < s {
		e = s
	}
	if s >= totalLines {
		s = totalLines - 1
	}
	if e >= totalLines {
		e = totalLines - 1
	}
	return s + 1, e + 1, true
}

func countLines(text string) int {
	if len(text) == 0 {
		return 0
	}
	n := 1
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			n++
		}
	}
	return n
}

// ComputeMinimalDiff computes the smallest UTF-8 rune-aligned replacement span
// transforming before into after. It returns changed=false when before == after.
func ComputeMinimalDiff(before, after string) (startByte, endByte int, replacement string, changed bool) {
	if before == after {
		return 0, 0, "", false
	}

	// Longest common prefix aligned to rune boundaries.
	prefix := 0
	for prefix < len(before) && prefix < len(after) {
		r1, s1 := utf8.DecodeRuneInString(before[prefix:])
		r2, s2 := utf8.DecodeRuneInString(after[prefix:])
		if r1 != r2 || s1 != s2 {
			break
		}
		prefix += s1
	}

	// Longest common suffix aligned to rune boundaries, without overlapping prefix.
	endBefore := len(before)
	endAfter := len(after)
	for endBefore > prefix && endAfter > prefix {
		r1, s1 := utf8.DecodeLastRuneInString(before[prefix:endBefore])
		r2, s2 := utf8.DecodeLastRuneInString(after[prefix:endAfter])
		if r1 != r2 || s1 != s2 {
			break
		}
		endBefore -= s1
		endAfter -= s2
	}

	// Never split a CRLF ("\r\n") terminator at either boundary of the diff span.
	if prefix > 0 && prefix < len(before) && before[prefix-1] == '\r' && before[prefix] == '\n' {
		prefix--
	}
	if endBefore > prefix && endBefore < len(before) && before[endBefore-1] == '\r' && before[endBefore] == '\n' {
		endBefore++
		if endAfter < len(after) {
			endAfter++
		}
	}

	return prefix, endBefore, after[prefix:endAfter], true
}

// ComputeLanguageTextEdits produces a minimal LanguageTextEdit slice for
// nativeidea.languages.v1 FormattingProviderResponse.
func ComputeLanguageTextEdits(before, after string) []pluginapi.LanguageTextEdit {
	startByte, endByte, replacement, changed := ComputeMinimalDiff(before, after)
	if !changed {
		return nil
	}
	startPos := UTF8OffsetToPosition(before, startByte)
	endPos := UTF8OffsetToPosition(before, endByte)
	return []pluginapi.LanguageTextEdit{
		{
			StartLine:   startPos.Line,
			StartColumn: startPos.Column,
			EndLine:     endPos.Line,
			EndColumn:   endPos.Column,
			NewText:     replacement,
		},
	}
}

// ComputeEditorTextEdit produces a minimal UTF-8 byte-range EditorTextEdit for
// nativeidea.editor.v1 ApplyEditRequest.
func ComputeEditorTextEdit(before, after string) (pluginapi.EditorTextEdit, bool) {
	startByte, endByte, replacement, changed := ComputeMinimalDiff(before, after)
	if !changed {
		return pluginapi.EditorTextEdit{}, false
	}
	return pluginapi.EditorTextEdit{
		StartOffsetUTF8: &startByte,
		EndOffsetUTF8:   &endByte,
		Text:            replacement,
	}, true
}

// AdjustCaretOffset maps a previous UTF-8 caret offset across a minimal edit
// so the caret stays near the user's original context.
func AdjustCaretOffset(prevCaret, editStart, editEnd, replacementLen, newTextLen int) int {
	if prevCaret < 0 {
		prevCaret = 0
	}
	var next int
	switch {
	case prevCaret <= editStart:
		next = prevCaret
	case prevCaret >= editEnd:
		next = prevCaret + (replacementLen - (editEnd - editStart))
	default:
		// Caret was inside the replaced region: keep proportional position clamped inside replacement.
		delta := prevCaret - editStart
		if delta > replacementLen {
			delta = replacementLen
		}
		next = editStart + delta
	}
	if next < 0 {
		next = 0
	}
	if next > newTextLen {
		next = newTextLen
	}
	return next
}
