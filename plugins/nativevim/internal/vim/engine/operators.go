package engine

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/nativevim/internal/vim"
)

// OperatorKind identifies a Vim operator in the orthogonal grammar.
type OperatorKind string

const (
	OpDelete    OperatorKind = "d"
	OpChange    OperatorKind = "c"
	OpYank      OperatorKind = "y"
	OpIndent    OperatorKind = ">"
	OpOutdent   OperatorKind = "<"
	OpLowercase OperatorKind = "gu"
	OpUppercase OperatorKind = "gU"
	OpSwapCase  OperatorKind = "g~"
)

// RangeFromMotion converts a (caret, MotionResult) into a normalized TextRange for an operator.
func RangeFromMotion(text string, caret int, m MotionResult) TextRange {
	if !m.Valid {
		return TextRange{}
	}
	caret = ClampUTF8(text, caret)
	target := ClampUTF8(text, m.Target)
	idx := BuildLineIndex(text)

	if m.Linewise {
		l1 := idx.LineOf(caret)
		l2 := idx.LineOf(target)
		if l2 < l1 {
			l1, l2 = l2, l1
		}
		start, _ := idx.LineBounds(l1)
		_, end := idx.LineBounds(l2)
		if end < len(text) && text[end] == '\n' {
			end++
		}
		return TextRange{Start: start, End: end, Linewise: true, Valid: true}
	}

	start, end := caret, target
	if end < start {
		start, end = end, start
	} else if m.Inclusive && end < len(text) && text[end] != '\n' {
		end = NextRune(text, end)
	}
	return TextRange{Start: start, End: end, Linewise: false, Valid: end >= start}
}

// LinewiseRangeForCount returns the linewise TextRange covering count lines starting at caret's line.
func LinewiseRangeForCount(text string, caret int, count int) TextRange {
	if count <= 0 {
		count = 1
	}
	idx := BuildLineIndex(text)
	l1 := idx.LineOf(caret)
	l2 := min(l1+count-1, idx.LineCount()-1)
	start, _ := idx.LineBounds(l1)
	_, end := idx.LineBounds(l2)
	if end < len(text) && text[end] == '\n' {
		end++
	}
	return TextRange{Start: start, End: end, Linewise: true, Valid: true}
}

type operatorOutput struct {
	edits       []Edit
	newText     string
	caret       int
	enterInsert bool
	yanked      *vim.Register
	yankOp      vim.RegisterOperation
}

// ApplyOperator applies op to rng on text.
func ApplyOperator(text string, op OperatorKind, rng TextRange, tabWidth int, hardTabs bool) operatorOutput {
	if !rng.Valid {
		return operatorOutput{newText: text, caret: ClampNormalCaret(text, rng.Start)}
	}
	start := ClampUTF8(text, rng.Start)
	end := ClampUTF8(text, rng.End)
	if end < start {
		start, end = end, start
	}

	switch op {
	case OpYank:
		yankText := text[start:end]
		return operatorOutput{
			newText: text,
			caret:   ClampNormalCaret(text, start),
			yanked:  &vim.Register{Text: yankText, Linewise: rng.Linewise},
			yankOp:  vim.Yank,
		}

	case OpDelete:
		yankText := text[start:end]
		delStart, delEnd := start, end
		// When deleting the last line(s) linewise (no trailing '\n'), remove the preceding '\n' so no blank line remains.
		if rng.Linewise && delEnd == len(text) && delStart > 0 && text[delStart-1] == '\n' {
			delStart--
		}
		if delStart == delEnd {
			return operatorOutput{newText: text, caret: ClampNormalCaret(text, delStart)}
		}
		edits := []Edit{{Start: delStart, End: delEnd, Text: ""}}
		after := ApplyEditsToText(text, edits)
		caret := delStart
		if rng.Linewise {
			afterIdx := BuildLineIndex(after)
			caret = firstNonBlankOnLine(afterIdx, afterIdx.LineOf(min(delStart, len(after))))
		} else {
			caret = ClampNormalCaret(after, delStart)
		}
		return operatorOutput{
			edits:   edits,
			newText: after,
			caret:   caret,
			yanked:  &vim.Register{Text: yankText, Linewise: rng.Linewise},
			yankOp:  vim.Delete,
		}

	case OpChange:
		yankText := text[start:end]
		delStart, delEnd := start, end
		// For linewise change (`cc`, `cj`, `cip`), keep the trailing '\n' so we replace inside the line.
		if rng.Linewise && delEnd > delStart && text[delEnd-1] == '\n' {
			delEnd--
		}
		edits := []Edit{{Start: delStart, End: delEnd, Text: ""}}
		after := ApplyEditsToText(text, edits)
		return operatorOutput{
			edits:       edits,
			newText:     after,
			caret:       delStart,
			enterInsert: true,
			yanked:      &vim.Register{Text: yankText, Linewise: rng.Linewise},
			yankOp:      vim.Change,
		}

	case OpIndent, OpOutdent:
		idx := BuildLineIndex(text)
		l1 := idx.LineOf(start)
		endForLine := end
		if endForLine > start && endForLine <= len(text) && text[endForLine-1] == '\n' {
			endForLine--
		}
		l2 := idx.LineOf(endForLine)
		indentStr := "\t"
		if !hardTabs {
			if tabWidth <= 0 {
				tabWidth = 4
			}
			indentStr = strings.Repeat(" ", tabWidth)
		}
		var edits []Edit
		for line := l1; line <= l2; line++ {
			ls, le := idx.LineBounds(line)
			if op == OpIndent {
				if ls == le {
					continue
				}
				edits = append(edits, Edit{Start: ls, End: ls, Text: indentStr})
			} else {
				if ls == le {
					continue
				}
				if text[ls] == '\t' {
					edits = append(edits, Edit{Start: ls, End: ls + 1, Text: ""})
				} else {
					n := 0
					tw := tabWidth
					if tw <= 0 {
						tw = 4
					}
					for ls+n < le && n < tw && text[ls+n] == ' ' {
						n++
					}
					if n > 0 {
						edits = append(edits, Edit{Start: ls, End: ls + n, Text: ""})
					}
				}
			}
		}
		after := ApplyEditsToText(text, edits)
		afterIdx := BuildLineIndex(after)
		caret := firstNonBlankOnLine(afterIdx, l1)
		return operatorOutput{edits: edits, newText: after, caret: caret}

	case OpLowercase, OpUppercase, OpSwapCase:
		if start == end {
			return operatorOutput{newText: text, caret: ClampNormalCaret(text, start)}
		}
		transformed := transformCase(text[start:end], op)
		edits := []Edit{{Start: start, End: end, Text: transformed}}
		after := ApplyEditsToText(text, edits)
		return operatorOutput{
			edits:   edits,
			newText: after,
			caret:   ClampNormalCaret(after, start),
		}
	}

	return operatorOutput{newText: text, caret: ClampNormalCaret(text, start)}
}

func transformCase(s string, op OperatorKind) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch op {
		case OpLowercase:
			b.WriteRune(unicode.ToLower(r))
		case OpUppercase:
			b.WriteRune(unicode.ToUpper(r))
		case OpSwapCase:
			if unicode.IsUpper(r) {
				b.WriteRune(unicode.ToLower(r))
			} else if unicode.IsLower(r) {
				b.WriteRune(unicode.ToUpper(r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// ComputeVisualBlockRanges builds per-line SelectionRanges between anchor and head UTF-16 positions.
func ComputeVisualBlockRanges(text string, anchor, head Position) []SelectionRange {
	idx := BuildLineIndex(text)
	firstLine, lastLine := min(anchor.Line, head.Line), max(anchor.Line, head.Line)
	firstCol, lastCol := min(anchor.Column, head.Column), max(anchor.Column, head.Column)
	sels := make([]SelectionRange, 0, lastLine-firstLine+1)
	for line := firstLine; line <= lastLine; line++ {
		_, lineEnd := idx.LineBounds(line)
		start := idx.OffsetOf(Position{Line: line, Column: firstCol})
		end := idx.OffsetOf(Position{Line: line, Column: lastCol})
		if end < lineEnd {
			end = NextRune(text, end)
		}
		if end < start {
			end = start
		}
		sel := SelectionRange{Anchor: start, Head: end}
		if head.Column < anchor.Column {
			sel.Anchor, sel.Head = end, start
		}
		sels = append(sels, sel)
	}
	return sels
}

// ApplyBlockOperator runs an operator (d, c, y, gu, gU, g~) across a Visual Block selection.
func ApplyBlockOperator(text string, op OperatorKind, anchor, head Position) operatorOutput {
	sels := ComputeVisualBlockRanges(text, anchor, head)
	if len(sels) == 0 {
		return operatorOutput{newText: text}
	}
	idx := BuildLineIndex(text)
	parts := make([]string, len(sels))
	var edits []Edit
	for i, sel := range sels {
		s, e := sel.Anchor, sel.Head
		if e < s {
			s, e = e, s
		}
		parts[i] = text[s:e]
		if s == e {
			continue
		}
		switch op {
		case OpDelete, OpChange:
			edits = append(edits, Edit{Start: s, End: e, Text: ""})
		case OpLowercase, OpUppercase, OpSwapCase:
			edits = append(edits, Edit{Start: s, End: e, Text: transformCase(text[s:e], op)})
		}
	}
	topLine := min(anchor.Line, head.Line)
	leftCol := min(anchor.Column, head.Column)
	reg := &vim.Register{Text: strings.Join(parts, "\n"), Blockwise: true}
	if op == OpYank {
		caret := ClampNormalCaret(text, idx.OffsetOf(Position{Line: topLine, Column: leftCol}))
		return operatorOutput{newText: text, caret: caret, yanked: reg, yankOp: vim.Yank}
	}
	after := ApplyEditsToText(text, edits)
	afterIdx := BuildLineIndex(after)
	caret := afterIdx.OffsetOf(Position{Line: topLine, Column: leftCol})
	if op != OpChange {
		caret = ClampNormalCaret(after, caret)
	}
	out := operatorOutput{
		edits:       edits,
		newText:     after,
		caret:       caret,
		enterInsert: op == OpChange,
	}
	if op == OpDelete {
		out.yanked = reg
		out.yankOp = vim.Delete
	} else if op == OpChange {
		out.yanked = reg
		out.yankOp = vim.Change
	}
	return out
}

// PasteRegister pastes reg count times before (after=false) or after (after=true) caret.
func PasteRegister(text string, caret int, reg vim.Register, after bool, count int) ([]Edit, string, int) {
	if count <= 0 {
		count = 1
	}
	if reg.Text == "" && !reg.Linewise && !reg.Blockwise {
		return nil, text, ClampNormalCaret(text, caret)
	}
	caret = ClampUTF8(text, caret)
	idx := BuildLineIndex(text)

	if reg.Blockwise {
		pos := idx.PositionOf(caret)
		if after {
			next := NextRune(text, caret)
			_, lineEnd := idx.LineBounds(pos.Line)
			if next <= lineEnd {
				pos = idx.PositionOf(next)
			}
		}
		parts := strings.Split(reg.Text, "\n")
		var edits []Edit
		var extraLines []string
		for row, part := range parts {
			repeated := strings.Repeat(part, count)
			line := pos.Line + row
			if line >= idx.LineCount() {
				extraLines = append(extraLines, repeated)
				continue
			}
			if repeated == "" {
				continue
			}
			at := idx.OffsetOf(Position{Line: line, Column: pos.Column})
			edits = append(edits, Edit{Start: at, End: at, Text: repeated})
		}
		if len(extraLines) > 0 {
			tail := "\n" + strings.Join(extraLines, "\n")
			edits = append(edits, Edit{Start: len(text), End: len(text), Text: tail})
		}
		updated := ApplyEditsToText(text, edits)
		afterIdx := BuildLineIndex(updated)
		return edits, updated, ClampNormalCaret(updated, afterIdx.OffsetOf(pos))
	}

	if reg.Linewise {
		lineText := reg.Text
		if !strings.HasSuffix(lineText, "\n") {
			lineText += "\n"
		}
		repeated := strings.Repeat(lineText, count)
		line := idx.LineOf(caret)
		start, end := idx.LineBounds(line)
		var insertAt int
		var pasteText string
		var targetLine int
		if after {
			if end < len(text) && text[end] == '\n' {
				insertAt = end + 1
				pasteText = repeated
			} else {
				insertAt = end
				pasteText = "\n" + strings.TrimSuffix(repeated, "\n")
			}
			targetLine = line + 1
		} else {
			insertAt = start
			pasteText = repeated
			targetLine = line
		}
		edits := []Edit{{Start: insertAt, End: insertAt, Text: pasteText}}
		updated := ApplyEditsToText(text, edits)
		afterIdx := BuildLineIndex(updated)
		return edits, updated, firstNonBlankOnLine(afterIdx, targetLine)
	}

	// Characterwise paste.
	repeated := strings.Repeat(reg.Text, count)
	insertAt := caret
	if after {
		line := idx.LineOf(caret)
		_, lineEnd := idx.LineBounds(line)
		if caret < lineEnd {
			insertAt = NextRune(text, caret)
		}
	}
	edits := []Edit{{Start: insertAt, End: insertAt, Text: repeated}}
	updated := ApplyEditsToText(text, edits)
	endCaret := insertAt + len(repeated)
	if len(repeated) > 0 {
		endCaret = PrevRune(updated, endCaret)
	}
	return edits, updated, ClampNormalCaret(updated, endCaret)
}

// JoinLines implements Vim's `J` command for count lines.
func JoinLines(text string, caret int, count int) ([]Edit, string, int) {
	if count <= 1 {
		count = 2
	}
	idx := BuildLineIndex(text)
	firstLine := idx.LineOf(caret)
	joins := count - 1
	lastLine := min(firstLine+joins, idx.LineCount()-1)
	if lastLine <= firstLine {
		return nil, text, ClampNormalCaret(text, caret)
	}
	var edits []Edit
	lastJoinPos := caret
	for line := firstLine; line < lastLine; line++ {
		_, end := idx.LineBounds(line)
		nextStart, nextEnd := idx.LineBounds(line + 1)
		trim := nextStart
		for trim < nextEnd && (text[trim] == ' ' || text[trim] == '\t') {
			trim++
		}
		sep := " "
		if end > 0 && text[end-1] == ' ' || trim == nextEnd {
			sep = ""
		}
		edits = append(edits, Edit{Start: end, End: trim, Text: sep})
		lastJoinPos = end
	}
	updated := ApplyEditsToText(text, edits)
	// Adjust caret to the space inserted on the final join (or end of joined line).
	shift := 0
	for i := 0; i < len(edits)-1; i++ {
		shift += len(edits[i].Text) - (edits[i].End - edits[i].Start)
	}
	finalCaret := ClampNormalCaret(updated, lastJoinPos+shift)
	return edits, updated, finalCaret
}

// IncrementNumber implements Vim's Ctrl+A / Ctrl+X on the integer at or after caret on the current line.
func IncrementNumber(text string, caret int, delta int) ([]Edit, string, int) {
	idx := BuildLineIndex(text)
	line := idx.LineOf(caret)
	lineStart, lineEnd := idx.LineBounds(line)
	lineText := text[lineStart:lineEnd]
	rel := caret - lineStart

	// Find number covering rel or first number after rel on the line.
	numStart, numEnd := -1, -1
	for i := 0; i < len(lineText); {
		s := i
		if lineText[i] == '-' && i+1 < len(lineText) && lineText[i+1] >= '0' && lineText[i+1] <= '9' {
			i++
		}
		if lineText[i] < '0' || lineText[i] > '9' {
			i++
			continue
		}
		for i < len(lineText) && lineText[i] >= '0' && lineText[i] <= '9' {
			i++
		}
		if i > rel {
			numStart, numEnd = s, i
			break
		}
	}
	if numStart < 0 {
		return nil, text, caret
	}
	val, err := strconv.ParseInt(lineText[numStart:numEnd], 10, 64)
	if err != nil {
		return nil, text, caret
	}
	nextStr := strconv.FormatInt(val+int64(delta), 10)
	absStart := lineStart + numStart
	absEnd := lineStart + numEnd
	edits := []Edit{{Start: absStart, End: absEnd, Text: nextStr}}
	updated := ApplyEditsToText(text, edits)
	finalCaret := absStart + len(nextStr) - 1
	return edits, updated, ClampNormalCaret(updated, finalCaret)
}
