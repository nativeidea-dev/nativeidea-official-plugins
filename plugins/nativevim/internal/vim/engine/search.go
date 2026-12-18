package engine

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2/v2"
)

const (
	searchMatchLimit   = 2000
	searchMatchTimeout = 150 * time.Millisecond
)

// SearchMatch represents a UTF-8 byte range [Start, End) matched by a Vim search pattern.
type SearchMatch struct {
	Start int
	End   int
}

type searchMagic uint8

const (
	magicDefault searchMagic = iota
	magicOff
	veryMagic
	veryMagicOff
)

// CompiledSearch holds a compiled pure-Go Vim search pattern with bounded ReDoS protection.
type CompiledSearch struct {
	re *regexp2.Regexp
}

// CompileSearch translates a Vim search query (supporting \v/\V/\m/\M, \c/\C,
// \< \>, \d/\s/\w, \_./\_s, backreferences \1..\9, and lookarounds \@=/\@!/\@<=/\@<!)
// into a pure-Go regexp2 pattern with bounded match timeout.
func CompileSearch(query string, ignoreCase, smartCase bool) (*CompiledSearch, error) {
	if query == "" {
		return nil, nil
	}
	pat, caseOverride, caseInsensitive, err := translateVimPattern(query)
	if err != nil {
		return nil, err
	}
	opts := regexp2.Multiline | regexp2.Unicode
	ci := ignoreCase
	if smartCase && !caseOverride && hasUpperRune(query) {
		ci = false
	}
	if caseOverride {
		ci = caseInsensitive
	}
	if ci {
		opts |= regexp2.IgnoreCase
	}
	re, err := regexp2.Compile(pat, opts)
	if err != nil {
		return nil, fmt.Errorf("invalid Vim search pattern: %w", err)
	}
	re.MatchTimeout = searchMatchTimeout
	return &CompiledSearch{re: re}, nil
}

// FindMatches returns up to searchMatchLimit non-empty matches as UTF-8 byte ranges.
func (cs *CompiledSearch) FindMatches(text string) ([]SearchMatch, error) {
	if cs == nil || cs.re == nil {
		return nil, nil
	}
	var matches []SearchMatch
	m, err := cs.re.FindStringMatch(text)
	for m != nil && err == nil && len(matches) < searchMatchLimit {
		idx, length := m.ByteRange()
		if length > 0 && idx >= 0 && idx+length <= len(text) {
			matches = append(matches, SearchMatch{
				Start: idx,
				End:   idx + length,
			})
		}
		m, err = cs.re.FindNextMatch(m)
	}
	if err != nil {
		return matches, err
	}
	return matches, nil
}

// NextSearchMatch selects the next (forward=true) or previous match relative to caret, wrapping around.
func NextSearchMatch(matches []SearchMatch, caret int, forward bool) (SearchMatch, int, bool) {
	if len(matches) == 0 {
		return SearchMatch{}, -1, false
	}
	if !forward {
		for i := len(matches) - 1; i >= 0; i-- {
			if matches[i].Start < caret {
				return matches[i], i, true
			}
		}
		return matches[len(matches)-1], len(matches) - 1, true
	}
	for i, m := range matches {
		if m.Start > caret {
			return m, i, true
		}
	}
	return matches[0], 0, true
}

func hasUpperRune(s string) bool {
	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == '\\' && i+sz < len(s) {
			// Skip escape code (like \C, \V, \S).
			_, nextSz := utf8.DecodeRuneInString(s[i+sz:])
			i += sz + nextSz
			continue
		}
		if r >= 'A' && r <= 'Z' {
			return true
		}
		i += sz
	}
	return false
}

func translateVimPattern(query string) (string, bool, bool, error) {
	chars := []rune(query)
	var out strings.Builder
	mode := magicDefault
	inClass := false
	classFirst := false
	branchStart := true
	caseOverride := false
	caseInsensitive := false

	for i := 0; i < len(chars); {
		ch := chars[i]
		if ch == '\\' {
			if i+1 >= len(chars) {
				return "", false, false, fmt.Errorf("trailing escape in Vim search pattern")
			}
			next := chars[i+1]
			if inClass {
				if next == ']' && (mode == magicOff || mode == veryMagicOff) {
					out.WriteRune(']')
					inClass = false
					classFirst = false
					branchStart = false
					i += 2
					continue
				}
				if cls, ok := vimClassEscape(next, true); ok {
					out.WriteString(cls)
					classFirst = false
					i += 2
					continue
				}
				if next == 'n' || next == 'r' || next == 't' {
					out.WriteRune('\\')
					out.WriteRune(next)
				} else {
					out.WriteString(regexp.QuoteMeta(string(next)))
				}
				classFirst = false
				i += 2
				continue
			}

			switch next {
			case 'm':
				mode = magicDefault
				i += 2
				continue
			case 'M':
				mode = magicOff
				i += 2
				continue
			case 'v':
				mode = veryMagic
				i += 2
				continue
			case 'V':
				mode = veryMagicOff
				i += 2
				continue
			case 'c':
				caseOverride, caseInsensitive = true, true
				i += 2
				continue
			case 'C':
				caseOverride, caseInsensitive = true, false
				i += 2
				continue
			case '<':
				// Start of word: (?<!\w)(?=\w)
				out.WriteString(`(?<![\p{L}\p{N}_])(?=[\p{L}\p{N}_])`)
				i += 2
				continue
			case '>':
				// End of word: (?<=\w)(?!\w)
				out.WriteString(`(?<=[\p{L}\p{N}_])(?![\p{L}\p{N}_])`)
				i += 2
				continue
			case '_':
				if i+2 >= len(chars) {
					return "", false, false, fmt.Errorf("missing atom after \\_ in Vim search pattern")
				}
				atom := chars[i+2]
				if atom == '.' {
					out.WriteString(`[\s\S]`)
				} else if cls, ok := vimClassEscape(atom, false); ok {
					out.WriteString("(?:")
					out.WriteString(cls)
					out.WriteString(`|\n)`)
				} else {
					return "", false, false, fmt.Errorf("unsupported multiline atom \\_%c", atom)
				}
				i += 3
				branchStart = false
				continue
			case '@':
				// Vim lookarounds apply to the preceding atom/group in Vim, e.g. `foo\(bar\)\@=`
				// Rewrite the last atom/group emitted into (?=...), (?!...), (?<=...), (?<!...).
				kind, adv, err := parseVimLookaround(chars, i)
				if err != nil {
					return "", false, false, err
				}
				rewritten, ok := wrapLastAtomWithLookaround(out.String(), kind)
				if !ok {
					return "", false, false, fmt.Errorf("lookaround \\@ without preceding atom")
				}
				out.Reset()
				out.WriteString(rewritten)
				i += adv
				branchStart = false
				continue
			case '1', '2', '3', '4', '5', '6', '7', '8', '9':
				out.WriteRune('\\')
				out.WriteRune(next)
				i += 2
				branchStart = false
				continue
			case '[':
				if mode == magicOff || mode == veryMagicOff {
					out.WriteRune('[')
					inClass = true
					classFirst = true
					i += 2
					continue
				}
			case '{':
				if mode != veryMagic {
					rep, nextIdx, err := parseVimQuantifier(chars, i+1, mode)
					if err != nil {
						return "", false, false, err
					}
					out.WriteString(rep)
					i = nextIdx
					branchStart = false
					continue
				}
			case '%':
				if i+2 < len(chars) && chars[i+2] == '(' {
					out.WriteString("(?:")
					i += 3
					branchStart = true
					continue
				}
			}

			if op, ok := vimEscapedOperator(next, mode); ok {
				out.WriteString(op)
				branchStart = next == '(' || next == '|'
				i += 2
				continue
			}
			if cls, ok := vimClassEscape(next, false); ok {
				out.WriteString(cls)
				branchStart = false
				i += 2
				continue
			}
			if next == 'n' || next == 'r' || next == 't' {
				out.WriteRune('\\')
				out.WriteRune(next)
				branchStart = false
				i += 2
				continue
			}
			out.WriteString(regexp.QuoteMeta(string(next)))
			branchStart = false
			i += 2
			continue
		}

		if inClass {
			if ch == ']' {
				if classFirst {
					out.WriteString(`\]`)
					classFirst = false
					i++
					continue
				}
				out.WriteRune(']')
				inClass = false
				branchStart = false
				i++
				continue
			}
			out.WriteRune(ch)
			if !(classFirst && ch == '^') {
				classFirst = false
			}
			i++
			continue
		}

		if ch == '[' && (mode == magicDefault || mode == veryMagic) {
			out.WriteRune('[')
			inClass = true
			classFirst = true
			i++
			continue
		}
		if ch == '^' && mode != veryMagicOff && branchStart {
			out.WriteRune('^')
			i++
			continue
		}
		if ch == '$' && mode != veryMagicOff && isDollarAnchor(chars, i, mode) {
			out.WriteRune('$')
			branchStart = false
			i++
			continue
		}
		if ch == '{' && mode == veryMagic {
			rep, nextIdx, err := parseVimQuantifier(chars, i, mode)
			if err != nil {
				return "", false, false, err
			}
			out.WriteString(rep)
			i = nextIdx
			branchStart = false
			continue
		}
		if isRawOperator(ch, mode) {
			out.WriteRune(ch)
			branchStart = ch == '(' || ch == '|'
			i++
			continue
		}
		out.WriteString(regexp.QuoteMeta(string(ch)))
		branchStart = false
		i++
	}

	if inClass {
		return "", false, false, fmt.Errorf("unterminated character class in Vim search pattern")
	}
	return out.String(), caseOverride, caseInsensitive, nil
}

func parseVimLookaround(chars []rune, i int) (string, int, error) {
	// i points at '\', i+1 is '@'
	if i+2 >= len(chars) {
		return "", 0, fmt.Errorf("incomplete lookaround \\@")
	}
	switch chars[i+2] {
	case '=':
		return "?=", 3, nil
	case '!':
		return "?!", 3, nil
	case '<':
		if i+3 >= len(chars) {
			return "", 0, fmt.Errorf("incomplete lookbehind \\@<")
		}
		if chars[i+3] == '=' {
			return "?<=", 4, nil
		}
		if chars[i+3] == '!' {
			return "?<!", 4, nil
		}
	}
	return "", 0, fmt.Errorf("unsupported Vim lookaround \\@%c", chars[i+2])
}

func wrapLastAtomWithLookaround(built, prefix string) (string, bool) {
	if built == "" {
		return "", false
	}
	end := len(built)
	start := end - 1
	if built[end-1] == ')' {
		depth := 0
		for j := end - 1; j >= 0; j-- {
			if built[j] == ')' && (j == 0 || built[j-1] != '\\') {
				depth++
			} else if built[j] == '(' && (j == 0 || built[j-1] != '\\') {
				depth--
				if depth == 0 {
					start = j
					break
				}
			}
		}
		inner := built[start+1 : end-1]
		if strings.HasPrefix(inner, "?:") {
			inner = inner[2:]
		}
		return built[:start] + "(" + prefix + inner + ")", true
	}
	if built[end-1] == ']' {
		for j := end - 2; j >= 0; j-- {
			if built[j] == '[' && (j == 0 || built[j-1] != '\\') {
				start = j
				break
			}
		}
		return built[:start] + "(" + prefix + built[start:end] + ")", true
	}
	if end >= 2 && built[end-2] == '\\' {
		start = end - 2
	} else {
		_, sz := utf8.DecodeLastRuneInString(built)
		start = end - sz
	}
	return built[:start] + "(" + prefix + built[start:end] + ")", true
}

func isDollarAnchor(chars []rune, i int, mode searchMagic) bool {
	if i+1 == len(chars) {
		return true
	}
	next := chars[i+1]
	if next == '\\' && i+2 < len(chars) {
		after := chars[i+2]
		return after == '|' || after == ')'
	}
	if mode == veryMagic && (next == '|' || next == ')') {
		return true
	}
	return false
}

func isRawOperator(ch rune, mode searchMagic) bool {
	switch ch {
	case '.', '*':
		return mode == magicDefault || mode == veryMagic
	case '+', '?', '|', '(', ')':
		return mode == veryMagic
	default:
		return false
	}
}

func vimEscapedOperator(ch rune, mode searchMagic) (string, bool) {
	switch ch {
	case '.', '*':
		if mode == magicOff || mode == veryMagicOff {
			return string(ch), true
		}
	case '+', '?', '=', '|', '(', ')':
		if mode != veryMagic {
			if ch == '=' {
				return "?", true
			}
			return string(ch), true
		}
	case '^', '$':
		if mode == veryMagicOff {
			return string(ch), true
		}
	}
	return "", false
}

func vimClassEscape(ch rune, inClass bool) (string, bool) {
	switch ch {
	case 'd':
		if inClass {
			return `\d`, true
		}
		return `[0-9]`, true
	case 'D':
		if inClass {
			return `\D`, true
		}
		return `[^0-9]`, true
	case 's':
		return `\s`, true
	case 'S':
		return `\S`, true
	case 'w':
		if inClass {
			return `\p{L}\p{N}_`, true
		}
		return `[\p{L}\p{N}_]`, true
	case 'W':
		if inClass {
			return `^\p{L}\p{N}_`, true
		}
		return `[^\p{L}\p{N}_]`, true
	}
	return "", false
}

func parseVimQuantifier(chars []rune, start int, mode searchMagic) (string, int, error) {
	// start points at '{'
	i := start + 1
	lazy := false
	if i < len(chars) && chars[i] == '-' {
		lazy = true
		i++
	}
	var body strings.Builder
	for i < len(chars) {
		if chars[i] == '}' {
			res := "{" + body.String() + "}"
			if lazy {
				res += "?"
			}
			return res, i + 1, nil
		}
		if chars[i] == '\\' && i+1 < len(chars) && chars[i+1] == '}' && mode != veryMagic {
			res := "{" + body.String() + "}"
			if lazy {
				res += "?"
			}
			return res, i + 2, nil
		}
		body.WriteRune(chars[i])
		i++
	}
	return "", 0, fmt.Errorf("unterminated quantifier in Vim search pattern")
}
