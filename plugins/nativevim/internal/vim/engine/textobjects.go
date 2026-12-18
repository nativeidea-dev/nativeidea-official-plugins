package engine

import (
	"strings"
	"unicode/utf8"
)

// TextObjectSpec describes an inner/around text object like iw, a", i{, ip, it.
type TextObjectSpec struct {
	Inner bool // true for 'i', false for 'a'
	Kind  rune // 'w', 'W', '"', '\'', '`', '(', ')', 'b', '{', '}', 'B', '[', ']', '<', '>', 'p', 't'
	Count int
}

// EvalTextObject resolves spec around caret in text.
func EvalTextObject(text string, caret int, spec TextObjectSpec) TextRange {
	if len(text) == 0 {
		return TextRange{}
	}
	count := spec.Count
	if count <= 0 {
		count = 1
	}
	caret = ClampUTF8(text, caret)

	switch spec.Kind {
	case 'w', 'W':
		return evalWordTextObject(text, caret, spec.Kind == 'W', spec.Inner, count)
	case '"', '\'', '`':
		return evalQuoteTextObject(text, caret, spec.Kind, spec.Inner)
	case '(', ')', 'b':
		return evalPairTextObject(text, caret, '(', ')', spec.Inner, count)
	case '{', '}', 'B':
		return evalPairTextObject(text, caret, '{', '}', spec.Inner, count)
	case '[', ']':
		return evalPairTextObject(text, caret, '[', ']', spec.Inner, count)
	case '<', '>':
		return evalPairTextObject(text, caret, '<', '>', spec.Inner, count)
	case 'p':
		return evalParagraphTextObject(text, caret, spec.Inner, count)
	case 't':
		return evalTagTextObject(text, caret, spec.Inner, count)
	}
	return TextRange{}
}

func evalWordTextObject(text string, caret int, big, inner bool, count int) TextRange {
	n := len(text)
	if caret >= n {
		return TextRange{}
	}
	cls := classifyRune(RuneAt(text, caret), big)
	if cls == classNewline {
		return TextRange{Start: caret, End: NextRune(text, caret), Valid: true}
	}
	start := caret
	for start > 0 {
		prev := PrevRune(text, start)
		if classifyRune(RuneAt(text, prev), big) != cls {
			break
		}
		start = prev
	}
	end := caret
	for end < n && classifyRune(RuneAt(text, end), big) == cls {
		end = NextRune(text, end)
	}

	if inner {
		// Repeat count > 1 alternates spanning adjacent word/blank chunks like Vim `2iw`.
		for c := 1; c < count && end < n; c++ {
			nextCls := classifyRune(RuneAt(text, end), big)
			if nextCls == classNewline {
				break
			}
			for end < n && classifyRune(RuneAt(text, end), big) == nextCls {
				end = NextRune(text, end)
			}
		}
		return TextRange{Start: start, End: end, Valid: end > start}
	}

	// Around word (`aw`/`aW`): include trailing whitespace if present, else leading whitespace.
	for c := 0; c < count; c++ {
		if c > 0 {
			if end >= n || classifyRune(RuneAt(text, end), big) == classNewline {
				break
			}
			nextCls := classifyRune(RuneAt(text, end), big)
			for end < n && classifyRune(RuneAt(text, end), big) == nextCls {
				end = NextRune(text, end)
			}
		}
		if cls == classBlank {
			if end < n && classifyRune(RuneAt(text, end), big) != classNewline {
				nextCls := classifyRune(RuneAt(text, end), big)
				for end < n && classifyRune(RuneAt(text, end), big) == nextCls {
					end = NextRune(text, end)
				}
			}
		} else {
			trail := end
			for trail < n && classifyRune(RuneAt(text, trail), big) == classBlank {
				trail = NextRune(text, trail)
			}
			if trail > end {
				end = trail
			} else if c == 0 {
				lead := start
				for lead > 0 {
					prev := PrevRune(text, lead)
					if classifyRune(RuneAt(text, prev), big) != classBlank {
						break
					}
					lead = prev
				}
				start = lead
			}
		}
	}
	return TextRange{Start: start, End: end, Valid: end > start}
}

func evalQuoteTextObject(text string, caret int, quote rune, inner bool) TextRange {
	idx := BuildLineIndex(text)
	line := idx.LineOf(caret)
	lineStart, lineEnd := idx.LineBounds(line)

	// Find unescaped quote byte offsets on the current line.
	var positions []int
	escaped := false
	for i := lineStart; i < lineEnd; {
		r, sz := utf8.DecodeRuneInString(text[i:lineEnd])
		if escaped {
			escaped = false
			i += sz
			continue
		}
		if r == '\\' && quote != '`' {
			escaped = true
			i += sz
			continue
		}
		if r == quote {
			positions = append(positions, i)
		}
		i += sz
	}
	if len(positions) < 2 {
		return TextRange{}
	}

	// Pair quotes sequentially on the line: (0,1), (2,3), ...
	openPos, closePos := -1, -1
	for i := 0; i+1 < len(positions); i += 2 {
		a, b := positions[i], positions[i+1]
		if caret >= a && caret <= b {
			openPos, closePos = a, b
			break
		}
	}
	// If caret is not inside a pair, look forward on the line for the next pair (Vim behavior!).
	if openPos < 0 {
		for i := 0; i+1 < len(positions); i += 2 {
			if positions[i] > caret {
				openPos, closePos = positions[i], positions[i+1]
				break
			}
		}
	}
	if openPos < 0 {
		return TextRange{}
	}
	if inner {
		return TextRange{Start: NextRune(text, openPos), End: closePos, Valid: true}
	}
	start := openPos
	end := NextRune(text, closePos)
	// For `a"`, Vim includes trailing spaces if any, otherwise leading spaces.
	trail := end
	for trail < lineEnd && (text[trail] == ' ' || text[trail] == '\t') {
		trail++
	}
	if trail > end {
		end = trail
	} else {
		lead := start
		for lead > lineStart && (text[lead-1] == ' ' || text[lead-1] == '\t') {
			lead--
		}
		start = lead
	}
	return TextRange{Start: start, End: end, Valid: true}
}

func evalPairTextObject(text string, caret int, openCh, closeCh rune, inner bool, count int) TextRange {
	// Find enclosing pair (or forward pair on same line if caret is before an opening delimiter).
	openPos, closePos := findEnclosingPair(text, caret, openCh, closeCh, count)
	if openPos < 0 || closePos < 0 {
		return TextRange{}
	}
	if inner {
		start := NextRune(text, openPos)
		end := closePos
		return TextRange{Start: start, End: end, Valid: true}
	}
	return TextRange{Start: openPos, End: NextRune(text, closePos), Valid: true}
}

func findEnclosingPair(text string, caret int, openCh, closeCh rune, count int) (int, int) {
	// If caret is directly on openCh and count == 1, match its closing delimiter.
	// Otherwise scan backward for count-th unmatched openCh, then forward for matching closeCh.
	n := len(text)
	if caret >= n {
		return -1, -1
	}

	// Find candidate open positions enclosing caret.
	searchFrom := caret
	if RuneAt(text, caret) == openCh {
		// Treat caret on openCh as inside level 1.
		count--
		if count == 0 {
			closePos := matchForward(text, caret, openCh, closeCh)
			if closePos >= 0 {
				return caret, closePos
			}
			return -1, -1
		}
	}
	if RuneAt(text, caret) == closeCh {
		// Find matching open for this closeCh first.
		openPos := matchBackward(text, caret, openCh, closeCh)
		if openPos >= 0 {
			if count == 1 {
				return openPos, caret
			}
			searchFrom = openPos
			count--
		}
	}

	depth := 0
	foundOpen := -1
	for i := searchFrom; i > 0; {
		i = PrevRune(text, i)
		r := RuneAt(text, i)
		if r == closeCh {
			depth++
		} else if r == openCh {
			if depth == 0 {
				count--
				if count == 0 {
					foundOpen = i
					break
				}
			} else {
				depth--
			}
		}
	}

	if foundOpen >= 0 {
		closePos := matchForward(text, foundOpen, openCh, closeCh)
		if closePos >= 0 {
			return foundOpen, closePos
		}
	}

	// Fallback: search forward on the same line for an opening delimiter (like Vim `ci(` before `foo(bar)`).
	idx := BuildLineIndex(text)
	_, lineEnd := idx.LineBounds(idx.LineOf(caret))
	for i := caret; i < lineEnd; i = NextRune(text, i) {
		if RuneAt(text, i) == openCh {
			closePos := matchForward(text, i, openCh, closeCh)
			if closePos >= 0 {
				return i, closePos
			}
		}
	}
	return -1, -1
}

func matchForward(text string, openPos int, openCh, closeCh rune) int {
	depth := 1
	for i := NextRune(text, openPos); i < len(text); i = NextRune(text, i) {
		r := RuneAt(text, i)
		if r == openCh {
			depth++
		} else if r == closeCh {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func matchBackward(text string, closePos int, openCh, closeCh rune) int {
	depth := 1
	for i := closePos; i > 0; {
		i = PrevRune(text, i)
		r := RuneAt(text, i)
		if r == closeCh {
			depth++
		} else if r == openCh {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func evalParagraphTextObject(text string, caret int, inner bool, count int) TextRange {
	idx := BuildLineIndex(text)
	line := idx.LineOf(caret)
	last := idx.LineCount() - 1
	blank := isBlankLine(idx, line)

	startLine := line
	for startLine > 0 && isBlankLine(idx, startLine-1) == blank {
		startLine--
	}
	endLine := line
	for endLine < last && isBlankLine(idx, endLine+1) == blank {
		endLine++
	}

	if !inner {
		// Around paragraph: include trailing blank lines (or leading blank lines if at end of file).
		for c := 0; c < count; c++ {
			if c > 0 && endLine < last {
				endLine++
				b := isBlankLine(idx, endLine)
				for endLine < last && isBlankLine(idx, endLine+1) == b {
					endLine++
				}
			}
			if !blank && endLine < last && isBlankLine(idx, endLine+1) {
				for endLine < last && isBlankLine(idx, endLine+1) {
					endLine++
				}
			} else if !blank && c == 0 && startLine > 0 && isBlankLine(idx, startLine-1) {
				for startLine > 0 && isBlankLine(idx, startLine-1) {
					startLine--
				}
			}
		}
	} else if count > 1 {
		for c := 1; c < count && endLine < last; c++ {
			endLine++
			b := isBlankLine(idx, endLine)
			for endLine < last && isBlankLine(idx, endLine+1) == b {
				endLine++
			}
		}
	}

	startOff, _ := idx.LineBounds(startLine)
	_, endOff := idx.LineBounds(endLine)
	if endOff < len(text) && text[endOff] == '\n' {
		endOff++
	}
	return TextRange{Start: startOff, End: endOff, Linewise: true, Valid: true}
}

type xmlTag struct {
	name      string
	start     int
	end       int // byte offset right after '>'
	closing   bool
	selfClose bool
}

func scanXMLTags(text string) []xmlTag {
	var tags []xmlTag
	n := len(text)
	for i := 0; i < n; i++ {
		if text[i] != '<' {
			continue
		}
		j := i + 1
		if j >= n {
			break
		}
		closing := false
		if text[j] == '/' {
			closing = true
			j++
		}
		if j >= n || !isTagNameStart(text[j]) {
			continue
		}
		nameStart := j
		for j < n && isTagNameChar(text[j]) {
			j++
		}
		name := text[nameStart:j]
		inQuote := byte(0)
		closeIdx := -1
		for k := j; k < n; k++ {
			ch := text[k]
			if inQuote != 0 {
				if ch == inQuote {
					inQuote = 0
				}
				continue
			}
			if ch == '"' || ch == '\'' {
				inQuote = ch
				continue
			}
			if ch == '>' {
				closeIdx = k
				break
			}
			if ch == '<' {
				break
			}
		}
		if closeIdx < 0 {
			continue
		}
		selfClose := !closing && closeIdx > i+1 && text[closeIdx-1] == '/'
		tags = append(tags, xmlTag{
			name:      strings.ToLower(name),
			start:     i,
			end:       closeIdx + 1,
			closing:   closing,
			selfClose: selfClose,
		})
		i = closeIdx
	}
	return tags
}

func isTagNameStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isTagNameChar(b byte) bool {
	return isTagNameStart(b) || (b >= '0' && b <= '9') || b == '-' || b == ':' || b == '.'
}

func evalTagTextObject(text string, caret int, inner bool, count int) TextRange {
	tags := scanXMLTags(text)
	if len(tags) < 2 {
		return TextRange{}
	}
	type pair struct {
		open  xmlTag
		close xmlTag
	}
	var stack []xmlTag
	var pairs []pair
	for _, t := range tags {
		if t.selfClose {
			continue
		}
		if !t.closing {
			stack = append(stack, t)
			continue
		}
		for s := len(stack) - 1; s >= 0; s-- {
			if stack[s].name == t.name {
				pairs = append(pairs, pair{open: stack[s], close: t})
				stack = stack[:s]
				break
			}
		}
	}
	// Collect pairs enclosing caret, innermost first (smallest span first).
	var enclosing []pair
	for _, p := range pairs {
		if caret >= p.open.start && caret < p.close.end {
			enclosing = append(enclosing, p)
		}
	}
	if len(enclosing) == 0 {
		return TextRange{}
	}
	// Sort innermost (smallest span) first.
	for i := 0; i < len(enclosing); i++ {
		for j := i + 1; j < len(enclosing); j++ {
			spanI := enclosing[i].close.end - enclosing[i].open.start
			spanJ := enclosing[j].close.end - enclosing[j].open.start
			if spanJ < spanI {
				enclosing[i], enclosing[j] = enclosing[j], enclosing[i]
			}
		}
	}
	pick := min(count-1, len(enclosing)-1)
	chosen := enclosing[pick]
	if inner {
		return TextRange{Start: chosen.open.end, End: chosen.close.start, Valid: true}
	}
	return TextRange{Start: chosen.open.start, End: chosen.close.end, Valid: true}
}
