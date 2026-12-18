package engine

import (
	"unicode/utf8"
)

// MotionKind identifies a Vim motion in the orthogonal grammar.
type MotionKind string

const (
	MotionLeft          MotionKind = "h"
	MotionRight         MotionKind = "l"
	MotionDown          MotionKind = "j"
	MotionUp            MotionKind = "k"
	MotionWordForward   MotionKind = "w"
	MotionWORDForward   MotionKind = "W"
	MotionWordBackward  MotionKind = "b"
	MotionWORDBackward  MotionKind = "B"
	MotionWordEnd       MotionKind = "e"
	MotionWORDEnd       MotionKind = "E"
	MotionPrevWordEnd   MotionKind = "ge"
	MotionPrevWORDEnd   MotionKind = "gE"
	MotionLineStart     MotionKind = "0"
	MotionFirstNonBlank MotionKind = "^"
	MotionLineEnd       MotionKind = "$"
	MotionDocStart      MotionKind = "gg"
	MotionDocEnd        MotionKind = "G"
	MotionMatchBracket  MotionKind = "%"
	MotionParaBack      MotionKind = "{"
	MotionParaForward   MotionKind = "}"
	MotionFindForward   MotionKind = "f"
	MotionFindBackward  MotionKind = "F"
	MotionTillForward   MotionKind = "t"
	MotionTillBackward  MotionKind = "T"
	MotionMarkExact     MotionKind = "`"
	MotionMarkLine      MotionKind = "'"
)

// MotionSpec describes a motion plus optional target character (for f/F/t/T/marks).
type MotionSpec struct {
	Kind       MotionKind
	Char       rune
	HasCount   bool
	Count      int
	ForOp      OperatorKind // non-empty when evaluated as an operator's target
	GoalColumn int          // >= 0 preferred rune column for j/k
	RepeatFind bool         // true when invoked via ';' or ','
}

// MotionResult is the resolved outcome of evaluating a MotionSpec.
type MotionResult struct {
	Target     int
	Linewise   bool
	Inclusive  bool
	Valid      bool
	KeepGoal   bool
	NewGoalCol int
}

// CharFind remembers the last f/F/t/T search for ; and , repetition.
type CharFind struct {
	Kind MotionKind // f, F, t, T
	Char rune
}

// EvalMotion evaluates spec against text starting from caret.
func EvalMotion(text string, caret int, spec MotionSpec, marks map[rune]int) MotionResult {
	count := spec.Count
	if count <= 0 {
		count = 1
	}
	caret = ClampUTF8(text, caret)
	idx := BuildLineIndex(text)

	switch spec.Kind {
	case MotionLeft:
		line := idx.LineOf(caret)
		start, _ := idx.LineBounds(line)
		off := caret
		for i := 0; i < count && off > start; i++ {
			off = PrevRune(text, off)
		}
		return MotionResult{Target: off, Valid: true}

	case MotionRight:
		line := idx.LineOf(caret)
		_, end := idx.LineBounds(line)
		off := caret
		for i := 0; i < count; i++ {
			if off >= end {
				break
			}
			next := NextRune(text, off)
			if spec.ForOp == "" && next >= end {
				break
			}
			off = next
		}
		return MotionResult{Target: off, Valid: true}

	case MotionDown, MotionUp:
		curLine := idx.LineOf(caret)
		goal := spec.GoalColumn
		if goal < 0 {
			goal = idx.RuneColumnOf(caret)
		}
		delta := count
		if spec.Kind == MotionUp {
			delta = -count
		}
		targetLine := min(max(curLine+delta, 0), idx.LineCount()-1)
		target := idx.OffsetAtRuneColumn(targetLine, goal, spec.ForOp == "")
		return MotionResult{
			Target:     target,
			Linewise:   true,
			Inclusive:  true,
			Valid:      true,
			KeepGoal:   true,
			NewGoalCol: goal,
		}

	case MotionLineStart:
		start, _ := idx.LineBounds(idx.LineOf(caret))
		return MotionResult{Target: start, Valid: true}

	case MotionFirstNonBlank:
		off := firstNonBlankOnLine(idx, idx.LineOf(caret))
		return MotionResult{Target: off, Valid: true}

	case MotionLineEnd:
		line := idx.LineOf(caret)
		if count > 1 {
			line = min(line+count-1, idx.LineCount()-1)
		}
		start, end := idx.LineBounds(line)
		if spec.ForOp != "" {
			return MotionResult{Target: end, Inclusive: false, Valid: true}
		}
		if end > start {
			return MotionResult{Target: PrevRune(text, end), Inclusive: true, Valid: true}
		}
		return MotionResult{Target: start, Inclusive: true, Valid: true}

	case MotionDocStart:
		targetLine := 0
		if spec.HasCount {
			targetLine = min(max(spec.Count-1, 0), idx.LineCount()-1)
		}
		return MotionResult{
			Target:    firstNonBlankOnLine(idx, targetLine),
			Linewise:  true,
			Inclusive: true,
			Valid:     true,
		}

	case MotionDocEnd:
		targetLine := idx.LineCount() - 1
		if spec.HasCount {
			targetLine = min(max(spec.Count-1, 0), idx.LineCount()-1)
		}
		return MotionResult{
			Target:    firstNonBlankOnLine(idx, targetLine),
			Linewise:  true,
			Inclusive: true,
			Valid:     true,
		}

	case MotionWordForward, MotionWORDForward:
		big := spec.Kind == MotionWORDForward
		off := caret
		for i := 0; i < count; i++ {
			// In Vim, `cw`/`cW` acts like `ce`/`cE` on the final step when starting on a non-blank char!
			if i == count-1 && spec.ForOp == OpChange && off < len(text) {
				cls := classifyRune(RuneAt(text, off), big)
				if cls != classBlank && cls != classNewline {
					endOff := moveWordEnd(text, off, big)
					return MotionResult{Target: endOff, Inclusive: true, Valid: true}
				}
			}
			// For `dw`/`dW` at end of line, don't cross newline into next line if we started on a word.
			next := moveWordForward(text, off, big, spec.ForOp != "")
			if next == off {
				break
			}
			off = next
		}
		return MotionResult{Target: off, Valid: true}

	case MotionWordBackward, MotionWORDBackward:
		big := spec.Kind == MotionWORDBackward
		off := caret
		for i := 0; i < count; i++ {
			prev := moveWordBackward(text, off, big)
			if prev == off {
				break
			}
			off = prev
		}
		return MotionResult{Target: off, Valid: true}

	case MotionWordEnd, MotionWORDEnd:
		big := spec.Kind == MotionWORDEnd
		off := caret
		for i := 0; i < count; i++ {
			next := moveWordEnd(text, off, big)
			if next == off {
				break
			}
			off = next
		}
		return MotionResult{Target: off, Inclusive: true, Valid: true}

	case MotionPrevWordEnd, MotionPrevWORDEnd:
		big := spec.Kind == MotionPrevWORDEnd
		off := caret
		for i := 0; i < count; i++ {
			prev := movePrevWordEnd(text, off, big)
			if prev == off {
				break
			}
			off = prev
		}
		return MotionResult{Target: off, Inclusive: true, Valid: true}

	case MotionFindForward, MotionTillForward:
		line := idx.LineOf(caret)
		_, end := idx.LineBounds(line)
		off := caret
		found := false
		for i := 0; i < count; i++ {
			scan := NextRune(text, off)
			if i == 0 && spec.RepeatFind && spec.Kind == MotionTillForward && scan < end && RuneAt(text, scan) == spec.Char {
				scan = NextRune(text, scan)
			}
			hit := -1
			for scan < end {
				r, sz := utf8.DecodeRuneInString(text[scan:end])
				if r == spec.Char {
					hit = scan
					break
				}
				scan += sz
			}
			if hit < 0 {
				return MotionResult{Valid: false}
			}
			off = hit
			found = true
		}
		if !found {
			return MotionResult{Valid: false}
		}
		if spec.Kind == MotionTillForward {
			off = PrevRune(text, off)
		}
		return MotionResult{Target: off, Inclusive: true, Valid: true}

	case MotionFindBackward, MotionTillBackward:
		line := idx.LineOf(caret)
		start, _ := idx.LineBounds(line)
		off := caret
		found := false
		for i := 0; i < count; i++ {
			scan := off
			if i == 0 && spec.RepeatFind && spec.Kind == MotionTillBackward && scan > start && RuneAt(text, PrevRune(text, scan)) == spec.Char {
				scan = PrevRune(text, scan)
			}
			hit := -1
			for scan > start {
				prev := PrevRune(text, scan)
				if RuneAt(text, prev) == spec.Char {
					hit = prev
					break
				}
				scan = prev
			}
			if hit < 0 {
				return MotionResult{Valid: false}
			}
			off = hit
			found = true
		}
		if !found {
			return MotionResult{Valid: false}
		}
		if spec.Kind == MotionTillBackward {
			off = NextRune(text, off)
		}
		return MotionResult{Target: off, Inclusive: false, Valid: true}

	case MotionMatchBracket:
		if spec.HasCount {
			// <count>% jumps to percentage of file lines.
			pct := min(max(spec.Count, 1), 100)
			line := ((pct*idx.LineCount())+99)/100 - 1
			line = min(max(line, 0), idx.LineCount()-1)
			return MotionResult{Target: firstNonBlankOnLine(idx, line), Linewise: true, Inclusive: true, Valid: true}
		}
		target, ok := findMatchingBracket(text, idx, caret)
		if !ok {
			return MotionResult{Valid: false}
		}
		return MotionResult{Target: target, Inclusive: true, Valid: true}

	case MotionParaForward:
		off := caret
		for i := 0; i < count; i++ {
			off = moveParagraphForward(idx, off)
		}
		return MotionResult{Target: off, Valid: true}

	case MotionParaBack:
		off := caret
		for i := 0; i < count; i++ {
			off = moveParagraphBackward(idx, off)
		}
		return MotionResult{Target: off, Valid: true}

	case MotionMarkExact:
		if marks == nil {
			return MotionResult{Valid: false}
		}
		pos, ok := marks[spec.Char]
		if !ok {
			return MotionResult{Valid: false}
		}
		return MotionResult{Target: ClampNormalCaret(text, pos), Valid: true}

	case MotionMarkLine:
		if marks == nil {
			return MotionResult{Valid: false}
		}
		pos, ok := marks[spec.Char]
		if !ok {
			return MotionResult{Valid: false}
		}
		line := idx.LineOf(ClampUTF8(text, pos))
		return MotionResult{Target: firstNonBlankOnLine(idx, line), Linewise: true, Inclusive: true, Valid: true}
	}

	return MotionResult{Valid: false}
}

func moveWordForward(text string, off int, big bool, forOp bool) int {
	n := len(text)
	if off >= n {
		return n
	}
	startClass := classifyRune(RuneAt(text, off), big)
	i := off
	if startClass == classNewline {
		i = NextRune(text, i)
		for i < n && classifyRune(RuneAt(text, i), big) == classBlank {
			i = NextRune(text, i)
		}
		return i
	}
	if startClass != classBlank {
		for i < n && classifyRune(RuneAt(text, i), big) == startClass {
			i = NextRune(text, i)
		}
	}
	for i < n {
		c := classifyRune(RuneAt(text, i), big)
		if c == classBlank {
			i = NextRune(text, i)
			continue
		}
		if c == classNewline {
			if forOp {
				// `dw` on last word of a line stops at end-of-line instead of eating the newline!
				return i
			}
			i = NextRune(text, i)
			// Stop on an empty line.
			if i < n && text[i] == '\n' {
				return i
			}
			continue
		}
		break
	}
	return i
}

func moveWordBackward(text string, off int, big bool) int {
	if off <= 0 {
		return 0
	}
	i := PrevRune(text, off)
	for i > 0 {
		c := classifyRune(RuneAt(text, i), big)
		if c == classBlank || c == classNewline {
			i = PrevRune(text, i)
			continue
		}
		break
	}
	targetClass := classifyRune(RuneAt(text, i), big)
	if targetClass == classBlank || targetClass == classNewline {
		return 0
	}
	for i > 0 {
		prev := PrevRune(text, i)
		if classifyRune(RuneAt(text, prev), big) != targetClass {
			break
		}
		i = prev
	}
	return i
}

func moveWordEnd(text string, off int, big bool) int {
	n := len(text)
	if n == 0 {
		return 0
	}
	i := NextRune(text, off)
	for i < n {
		c := classifyRune(RuneAt(text, i), big)
		if c == classBlank || c == classNewline {
			i = NextRune(text, i)
			continue
		}
		break
	}
	if i >= n {
		return PrevRune(text, n)
	}
	targetClass := classifyRune(RuneAt(text, i), big)
	for {
		next := NextRune(text, i)
		if next >= n || classifyRune(RuneAt(text, next), big) != targetClass {
			return i
		}
		i = next
	}
}

func movePrevWordEnd(text string, off int, big bool) int {
	if off <= 0 {
		return 0
	}
	i := off
	curClass := classifyRune(RuneAt(text, i), big)
	if curClass != classBlank && curClass != classNewline {
		for i > 0 {
			prev := PrevRune(text, i)
			if classifyRune(RuneAt(text, prev), big) != curClass {
				i = prev
				break
			}
			i = prev
			if i == 0 {
				return 0
			}
		}
	} else {
		i = PrevRune(text, i)
	}
	for i > 0 {
		c := classifyRune(RuneAt(text, i), big)
		if c == classBlank || c == classNewline {
			i = PrevRune(text, i)
			continue
		}
		break
	}
	return i
}

func findMatchingBracket(text string, idx LineIndex, caret int) (int, bool) {
	line := idx.LineOf(caret)
	_, lineEnd := idx.LineBounds(line)
	pairs := map[rune]rune{
		'(': ')', '[': ']', '{': '}',
		')': '(', ']': '[', '}': '{',
	}
	openSet := map[rune]bool{'(': true, '[': true, '{': true}

	pos := caret
	var ch rune
	found := false
	for pos < lineEnd {
		r := RuneAt(text, pos)
		if _, ok := pairs[r]; ok {
			ch = r
			found = true
			break
		}
		pos = NextRune(text, pos)
	}
	if !found {
		return 0, false
	}
	partner := pairs[ch]
	depth := 1
	if openSet[ch] {
		i := NextRune(text, pos)
		for i < len(text) {
			r := RuneAt(text, i)
			if r == ch {
				depth++
			} else if r == partner {
				depth--
				if depth == 0 {
					return i, true
				}
			}
			i = NextRune(text, i)
		}
	} else {
		i := pos
		for i > 0 {
			i = PrevRune(text, i)
			r := RuneAt(text, i)
			if r == ch {
				depth++
			} else if r == partner {
				depth--
				if depth == 0 {
					return i, true
				}
			}
		}
	}
	return 0, false
}

func isBlankLine(idx LineIndex, line int) bool {
	s, e := idx.LineBounds(line)
	for i := s; i < e; {
		r, sz := utf8.DecodeRuneInString(idx.Text[i:e])
		if r != ' ' && r != '\t' {
			return false
		}
		i += sz
	}
	return true
}

func moveParagraphForward(idx LineIndex, off int) int {
	line := idx.LineOf(off)
	last := idx.LineCount() - 1
	for line <= last && isBlankLine(idx, line) {
		line++
	}
	for line <= last && !isBlankLine(idx, line) {
		line++
	}
	if line > last {
		s, e := idx.LineBounds(last)
		if e > s {
			return PrevRune(idx.Text, e)
		}
		return s
	}
	s, _ := idx.LineBounds(line)
	return s
}

func moveParagraphBackward(idx LineIndex, off int) int {
	line := idx.LineOf(off)
	if line == 0 {
		return 0
	}
	line--
	for line > 0 && isBlankLine(idx, line) {
		line--
	}
	for line > 0 && !isBlankLine(idx, line-1) {
		line--
	}
	if line > 0 && isBlankLine(idx, line-1) {
		s, _ := idx.LineBounds(line - 1)
		return s
	}
	return 0
}

// WordUnderCursor returns the word text and byte range under caret for `*` and `#`.
func WordUnderCursor(text string, caret int) (string, int, int, bool) {
	if len(text) == 0 {
		return "", 0, 0, false
	}
	idx := BuildLineIndex(text)
	line := idx.LineOf(caret)
	_, lineEnd := idx.LineBounds(line)
	pos := ClampUTF8(text, caret)
	for pos < lineEnd && !isWordRune(RuneAt(text, pos)) {
		pos = NextRune(text, pos)
	}
	if pos >= lineEnd || !isWordRune(RuneAt(text, pos)) {
		return "", 0, 0, false
	}
	start := pos
	for start > 0 {
		prev := PrevRune(text, start)
		if !isWordRune(RuneAt(text, prev)) {
			break
		}
		start = prev
	}
	end := pos
	for end < len(text) && isWordRune(RuneAt(text, end)) {
		end = NextRune(text, end)
	}
	return text[start:end], start, end, end > start
}
