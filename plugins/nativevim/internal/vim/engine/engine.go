package engine

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/nativevim/internal/vim"
)

const (
	maxMacroDepth   = 64
	maxMappingDepth = 16
	maxCount        = 100000
)

// Options configures optional Vim engine behavior.
type Options struct {
	TabWidth         int
	HardTabs         bool
	IgnoreCase       bool
	SmartCase        bool
	IncSearch        bool
	NormalCaretShape string // "block", "underline", "beam"
	UseHostPrompt    bool   // when true, :, /, ? emit OpenPrompt instead of inline CommandLine mode
}

type dotKind uint8

const (
	dotNone dotKind = iota
	dotOperator
	dotInsert
	dotSimple
	dotReplaceMode
)

// DotCommand is the structured AST recorded for Vim's `.` repeat command.
type DotCommand struct {
	Kind       dotKind
	Op         OperatorKind
	Count      int
	Register   string
	Linewise   bool
	Motion     *MotionSpec
	TextObj    *TextObjectSpec
	SimpleKey  string // x, X, J, ~, r, p, P, ctrl+a, ctrl+x
	InsertKey  string // i, I, a, A, o, O, s, S, C, cc
	Char       rune
	InsertText string
}

// Engine is a pure-Go, UI-independent composable Vim state machine.
type Engine struct {
	mode      Mode
	registers *vim.Registers
	rc        vim.RCStatus
	settings  vim.Settings
	opts      Options

	// Orthogonal grammar parser state:
	// [register][count1][operator][count2](motion | text-object)
	pendingReg    string
	waitingReg    bool
	count1        int
	pendingOp     OperatorKind
	count2        int
	pendingPrefix string // "g", "i", "a", "f", "F", "t", "T", "r", "m", "'", "`", "q", "@"

	// Visual state
	visualAnchor    int
	blockAnchor     Position
	blockHead       Position
	blockInsertKind string // "", "I", "A"
	blockInsertTop  int
	blockInsertBot  int
	blockInsertCol  int

	// Motions / marks / search
	goalCol          int
	lastFind         *CharFind
	marks            map[string]map[rune]int
	lastSearchDir    int
	highlightsActive bool

	// Command-line mode state (for :, /, ? when handled inline)
	cmdPrefix string
	cmdBuf    string

	// Dot-repeat AST & Insert span tracking
	pendingDot      *DotCommand
	lastDot         *DotCommand
	insertBaseText  string
	insertOrigin    int
	insertTracking  bool
	insertLocalUsed bool
	replaceStart    int
	replaceBuf      strings.Builder

	// Macros
	recordingReg    rune
	recordingAppend bool
	recordingBuf    []KeyInput
	macros          map[rune][]KeyInput
	lastMacroReg    rune
	macroDepth      int

	// Multi-stroke .ideavimrc mapping buffer
	mapPending   []KeyInput
	mappingDepth int
}

// New creates a new composable Vim Engine starting in Normal mode.
func New(opts Options) *Engine {
	if opts.TabWidth <= 0 {
		opts.TabWidth = 4
	}
	if opts.NormalCaretShape == "" {
		opts.NormalCaretShape = "block"
	}
	return &Engine{
		mode:          ModeNormal,
		registers:     &vim.Registers{},
		settings:      vim.DefaultSettings(),
		opts:          opts,
		goalCol:       -1,
		lastSearchDir: 1,
		marks:         make(map[string]map[rune]int),
		macros:        make(map[rune][]KeyInput),
	}
}

// Mode returns the current Vim mode.
func (e *Engine) Mode() Mode { return e.mode }

// Registers returns the shared register bank.
func (e *Engine) Registers() *vim.Registers { return e.registers }

// Options returns the current engine options.
func (e *Engine) Options() Options { return e.opts }

// SetOptions updates engine options.
func (e *Engine) SetOptions(opts Options) {
	if opts.TabWidth <= 0 {
		opts.TabWidth = 4
	}
	if opts.NormalCaretShape == "" {
		opts.NormalCaretShape = "block"
	}
	e.opts = opts
}

// SetRC loads parsed .ideavimrc / .nativeideavimrc mappings and clipboard options.
func (e *Engine) SetRC(rc vim.RCStatus) {
	e.rc = rc
}

// RC returns the active RC status.
func (e *Engine) RC() vim.RCStatus { return e.rc }

// SetSettings updates conflict handler settings.
func (e *Engine) SetSettings(s vim.Settings) {
	e.settings = vim.NormalizeSettings(s)
}

// IsRecordingMacro reports whether a macro is currently being recorded.
func (e *Engine) IsRecordingMacro() bool { return e.recordingReg != 0 }

// InsertMappingLeadKeys returns single keys that should be intercepted even in
// Insert mode because an imap/inoremap mapping starts with them.
func (e *Engine) InsertMappingLeadKeys() []string {
	keys := []string{"escape", "ctrl+[", "ctrl+c", "ctrl+r", "ctrl+v", "ctrl+w", "ctrl+t", "ctrl+o"}
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		seen[k] = struct{}{}
	}
	for _, m := range e.rc.Mappings {
		if !m.Applies("insert") {
			continue
		}
		fields := strings.Fields(m.LHS)
		if len(fields) == 0 {
			continue
		}
		lead := strings.ToLower(fields[0])
		if _, ok := seen[lead]; !ok {
			seen[lead] = struct{}{}
			keys = append(keys, lead)
		}
	}
	return keys
}

// StatusLabel returns the formatted status-bar label including mode, pending
// prefix/counts/operator, and macro recording badge.
func (e *Engine) StatusLabel() string {
	var parts []string
	parts = append(parts, e.mode.DisplayLabel())
	if p := e.PendingDisplay(); p != "" {
		parts = append(parts, p)
	}
	if e.recordingReg != 0 {
		parts = append(parts, fmt.Sprintf("rec @%c", e.recordingReg))
	}
	return strings.Join(parts, " ")
}

// PendingDisplay returns the currently buffered prefix/register/count/operator.
func (e *Engine) PendingDisplay() string {
	var b strings.Builder
	if e.waitingReg {
		b.WriteByte('"')
	} else if e.pendingReg != "" {
		b.WriteByte('"')
		b.WriteString(e.pendingReg)
	}
	if e.count1 > 0 {
		fmt.Fprintf(&b, "%d", e.count1)
	}
	if e.pendingOp != "" {
		b.WriteString(string(e.pendingOp))
	}
	if e.count2 > 0 {
		fmt.Fprintf(&b, "%d", e.count2)
	}
	if e.pendingPrefix != "" {
		b.WriteString(e.pendingPrefix)
	}
	for _, k := range e.mapPending {
		b.WriteString(k.CanonicalKey())
	}
	return b.String()
}

// ResetToNormal resets all pending state and returns to Normal mode.
func (e *Engine) ResetToNormal() {
	e.mode = ModeNormal
	e.clearPending()
	e.mapPending = nil
	e.insertTracking = false
	e.blockInsertKind = ""
}

func (e *Engine) clearPending() {
	e.pendingReg = ""
	e.waitingReg = false
	e.count1 = 0
	e.pendingOp = ""
	e.count2 = 0
	e.pendingPrefix = ""
	if e.mode == ModeOperatorPending {
		e.mode = ModeNormal
	}
}

func (e *Engine) effectiveCount() (int, bool) {
	has := e.count1 > 0 || e.count2 > 0
	c1 := e.count1
	if c1 <= 0 {
		c1 = 1
	}
	c2 := e.count2
	if c2 <= 0 {
		c2 = 1
	}
	c := c1 * c2
	if c > maxCount {
		c = maxCount
	}
	return c, has
}

func (e *Engine) baseResult(doc DocState) StepResult {
	return StepResult{
		Consumed:         true,
		NewText:          doc.Text,
		Caret:            ClampUTF8(doc.Text, doc.Caret),
		Mode:             e.mode,
		CaretShape:       e.mode.CaretShape(e.opts.NormalCaretShape),
		CapturePrintable: e.mode != ModeInsert,
		PendingDisplay:   e.PendingDisplay(),
	}
}

func (e *Engine) finalizeResult(res *StepResult) {
	res.Mode = e.mode
	res.CaretShape = e.mode.CaretShape(e.opts.NormalCaretShape)
	res.CapturePrintable = e.mode != ModeInsert
	res.PendingDisplay = e.PendingDisplay()
}

// HandleKey processes one hardware key against doc and returns the resulting edits,
// cursor/selection state, mode transition, and optional host commands.
func (e *Engine) HandleKey(doc DocState, key KeyInput) StepResult {
	return e.handleKeyInternal(doc, key, true)
}

func (e *Engine) handleKeyInternal(doc DocState, key KeyInput, allowMappings bool) StepResult {
	doc.Caret = ClampUTF8(doc.Text, doc.Caret)

	// Record into active macro (except the stopping 'q' in Normal mode and nested macro playback).
	recordKey := e.recordingReg != 0 && e.macroDepth == 0 && e.mappingDepth == 0
	stoppingMacro := recordKey && e.mode == ModeNormal && e.pendingPrefix == "" && !e.waitingReg && e.pendingOp == "" && key.CanonicalKey() == "q"
	if recordKey && !stoppingMacro {
		e.recordingBuf = append(e.recordingBuf, key)
	}

	// Check .ideavimrc mappings (including multi-stroke sequences like jk -> <Esc>, <Space>w -> :w<CR>).
	if allowMappings && e.mappingDepth < maxMappingDepth && e.mode != ModeCommandLine && e.mode != ModeReplace &&
		e.pendingPrefix == "" && !e.waitingReg {
		if res, handled := e.tryMapping(doc, key); handled {
			return res
		}
	}

	return e.dispatchKey(doc, key)
}

func (e *Engine) tryMapping(doc DocState, key KeyInput) (StepResult, bool) {
	if len(e.rc.Mappings) == 0 {
		return StepResult{}, false
	}
	modeStr := string(e.mode)
	if e.mode == ModeOperatorPending {
		modeStr = "normal"
	}
	cand := append(slices.Clone(e.mapPending), key)
	candTokens := make([]string, len(cand))
	for i, k := range cand {
		candTokens[i] = k.CanonicalKey()
	}
	candLHS := strings.Join(candTokens, " ")

	var exact *vim.Mapping
	hasLongerPrefix := false
	for i := range e.rc.Mappings {
		m := &e.rc.Mappings[i]
		if !m.Applies(modeStr) {
			continue
		}
		if m.LHS == candLHS {
			exact = m
		} else if strings.HasPrefix(m.LHS, candLHS+" ") {
			hasLongerPrefix = true
		}
	}

	if exact != nil && !hasLongerPrefix {
		e.mapPending = nil
		res := e.runMappingRHS(doc, *exact)
		return res, true
	}
	if hasLongerPrefix {
		e.mapPending = cand
		res := e.baseResult(doc)
		res.Consumed = true
		e.finalizeResult(&res)
		return res, true
	}

	// If we had buffered prefix keys that didn't complete a mapping, flush them + current key!
	if len(e.mapPending) > 0 {
		buffered := append(slices.Clone(e.mapPending), key)
		e.mapPending = nil
		res := e.runKeySlice(doc, buffered, false)
		return res, true
	}
	return StepResult{}, false
}

func (e *Engine) runMappingRHS(doc DocState, m vim.Mapping) StepResult {
	keys := make([]KeyInput, 0, len(m.RHS))
	for _, tok := range m.RHS {
		keys = append(keys, keyFromMappingToken(tok))
	}
	e.mappingDepth++
	defer func() { e.mappingDepth-- }()
	return e.runKeySlice(doc, keys, m.Recursive)
}

func keyFromMappingToken(tok string) KeyInput {
	if strings.HasPrefix(tok, "ctrl+") {
		return KeyInput{Key: tok, Ctrl: true}
	}
	switch tok {
	case "escape", "enter", "tab", "backspace", "delete", "left", "right", "up", "down":
		return KeyInput{Key: tok}
	case " ":
		return KeyInput{Key: "space", Text: " "}
	}
	return KeyInput{Key: tok, Text: tok}
}

// runKeySlice executes a sequence of keys (e.g. from mapping RHS or macro playback)
// and aggregates all text edits, caret, mode, and Ex actions into a single StepResult.
func (e *Engine) runKeySlice(doc DocState, keys []KeyInput, allowMappings bool) StepResult {
	curDoc := doc
	origText := doc.Text
	var last StepResult
	last = e.baseResult(doc)
	prevHostPrompt := e.opts.UseHostPrompt
	// Inside mappings & macros (like `:w<CR>`), process CommandLine inline so `<CR>` commits!
	e.opts.UseHostPrompt = false
	defer func() { e.opts.UseHostPrompt = prevHostPrompt }()

	for _, k := range keys {
		step := e.handleKeyInternal(curDoc, k, allowMappings)
		if step.TextChanged {
			curDoc.Text = step.NewText
		}
		curDoc.Caret = step.Caret
		if step.ExAction != nil {
			last.ExAction = step.ExAction
		}
		if step.HostCommand != "" {
			last.HostCommand = step.HostCommand
		}
		if step.IDEAction != "" {
			last.IDEAction = step.IDEAction
		}
		if step.ClipboardWrite != nil {
			last.ClipboardWrite = step.ClipboardWrite
		}
		if step.UpdateHighlights {
			last.Highlights = step.Highlights
			last.UpdateHighlights = true
		}
		last.Selections = step.Selections
		last.RevealCaret = last.RevealCaret || step.RevealCaret
		last.StatusMessage = step.StatusMessage
	}

	if curDoc.Text != origText {
		last.Edits = []Edit{{Start: 0, End: len(origText), Text: curDoc.Text}}
		last.NewText = curDoc.Text
		last.TextChanged = true
	}
	last.Caret = curDoc.Caret
	e.finalizeResult(&last)
	return last
}

func (e *Engine) dispatchKey(doc DocState, key KeyInput) StepResult {
	canon := key.CanonicalKey()

	// Command-line mode (`:`, `/`, `?`) when driven inline.
	if e.mode == ModeCommandLine {
		return e.handleCommandLineKey(doc, key, canon)
	}

	// Continuous Replace mode (`R`).
	if e.mode == ModeReplace {
		return e.handleReplaceModeKey(doc, key, canon)
	}

	// Insert mode.
	if e.mode == ModeInsert {
		return e.handleInsertModeKey(doc, key, canon)
	}

	// Escape / Ctrl+[ / Ctrl+C always exits Visual/OperatorPending/pending prefixes to Normal mode.
	if canon == "escape" || canon == "ctrl+[" || canon == "ctrl+c" {
		res := e.baseResult(doc)
		if canon == "ctrl+c" && e.mode.IsVisual() {
			// Copy visual selection to clipboard on Ctrl+C if configured.
			if rng := e.currentVisualRange(doc.Text, doc.Caret); rng.Valid {
				clip := doc.Text[rng.Start:rng.End]
				res.ClipboardWrite = &clip
			}
		}
		e.mode = ModeNormal
		e.clearPending()
		res.Caret = ClampNormalCaret(doc.Text, doc.Caret)
		res.Selections = nil
		e.finalizeResult(&res)
		return res
	}

	// Handle waiting for a single argument character (`"`, `f`, `F`, `t`, `T`, `r`, `m`, `'`, `` ` ``, `q`, `@`).
	if e.waitingReg {
		return e.handleRegisterChar(doc, canon)
	}
	if e.pendingPrefix != "" {
		return e.handlePrefixedKey(doc, key, canon)
	}

	// Register selector `"`
	if canon == "\"" {
		e.waitingReg = true
		res := e.baseResult(doc)
		e.finalizeResult(&res)
		return res
	}

	// Digit counts: `1-9` starts or continues count; `0` continues count if non-zero, else MotionLineStart!
	if len(canon) == 1 && canon[0] >= '0' && canon[0] <= '9' {
		d := int(canon[0] - '0')
		if e.pendingOp != "" {
			if d > 0 || e.count2 > 0 {
				e.count2 = min(e.count2*10+d, maxCount)
				res := e.baseResult(doc)
				e.finalizeResult(&res)
				return res
			}
		} else {
			if d > 0 || e.count1 > 0 {
				e.count1 = min(e.count1*10+d, maxCount)
				res := e.baseResult(doc)
				e.finalizeResult(&res)
				return res
			}
		}
	}

	// Operator-pending mode: check doubled operators, text objects (`i`/`a`), `g` prefix, or motions!
	if e.pendingOp != "" {
		return e.handleOperatorPendingKey(doc, key, canon)
	}

	// Visual modes: operators act directly on selection, `i`/`a` select text objects, motions extend selection.
	if e.mode.IsVisual() {
		return e.handleVisualKey(doc, key, canon)
	}

	// Normal mode commands, operators, prefixes, and motions.
	return e.handleNormalKey(doc, key, canon)
}

func (e *Engine) handleRegisterChar(doc DocState, canon string) StepResult {
	e.waitingReg = false
	if vim.ValidRegister(canon) {
		e.pendingReg = canon
	}
	res := e.baseResult(doc)
	e.finalizeResult(&res)
	return res
}

func (e *Engine) handlePrefixedKey(doc DocState, key KeyInput, canon string) StepResult {
	prefix := e.pendingPrefix
	e.pendingPrefix = ""
	res := e.baseResult(doc)

	switch prefix {
	case "f", "F", "t", "T":
		r, _ := utf8.DecodeRuneInString(canon)
		if r == 0 || len(canon) > utf8.RuneLen(r) {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		kind := MotionKind(prefix)
		e.lastFind = &CharFind{Kind: kind, Char: r}
		return e.applyMotionSpec(doc, MotionSpec{Kind: kind, Char: r})

	case "r":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		var repRune rune
		if canon == "enter" {
			repRune = '\n'
		} else if canon == "tab" {
			repRune = '\t'
		} else if utf8.RuneCountInString(canon) == 1 {
			repRune, _ = utf8.DecodeRuneInString(canon)
		} else {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		count, _ := e.effectiveCount()
		reg := e.pendingReg
		e.clearPending()

		if e.mode.IsVisual() {
			return e.replaceVisualWithChar(doc, repRune)
		}

		idx := BuildLineIndex(doc.Text)
		_, lineEnd := idx.LineBounds(idx.LineOf(doc.Caret))
		end := doc.Caret
		matched := 0
		for matched < count && end < lineEnd {
			end = NextRune(doc.Text, end)
			matched++
		}
		if matched < count {
			// Vim `3rx` aborts if fewer than count chars remain on the line.
			e.finalizeResult(&res)
			return res
		}
		replacement := strings.Repeat(string(repRune), count)
		edits := []Edit{{Start: doc.Caret, End: end, Text: replacement}}
		updated := ApplyEditsToText(doc.Text, edits)
		finalCaret := ClampNormalCaret(updated, doc.Caret+len(replacement)-len(string(repRune)))
		e.lastDot = &DotCommand{Kind: dotSimple, SimpleKey: "r", Char: repRune, Count: count, Register: reg}
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = true
		res.Caret = finalCaret
		e.finalizeResult(&res)
		return res

	case "m":
		if len(canon) == 1 && ((canon[0] >= 'a' && canon[0] <= 'z') || (canon[0] >= 'A' && canon[0] <= 'Z')) {
			docKey := doc.ID
			if e.marks[docKey] == nil {
				e.marks[docKey] = make(map[rune]int)
			}
			e.marks[docKey][rune(canon[0])] = doc.Caret
		}
		e.clearPending()
		e.finalizeResult(&res)
		return res

	case "'", "`":
		if len(canon) == 1 && ((canon[0] >= 'a' && canon[0] <= 'z') || (canon[0] >= 'A' && canon[0] <= 'Z')) {
			kind := MotionMarkLine
			if prefix == "`" {
				kind = MotionMarkExact
			}
			return e.applyMotionSpec(doc, MotionSpec{Kind: kind, Char: rune(canon[0])})
		}
		e.clearPending()
		e.finalizeResult(&res)
		return res

	case "q":
		if len(canon) == 1 && ((canon[0] >= 'a' && canon[0] <= 'z') || (canon[0] >= 'A' && canon[0] <= 'Z')) {
			r := rune(canon[0])
			e.recordingAppend = r >= 'A' && r <= 'Z'
			e.recordingReg = unicode.ToLower(r)
			e.recordingBuf = nil
			// Remove the `q` and `<reg>` that started recording from recordingBuf.
		}
		e.clearPending()
		e.finalizeResult(&res)
		return res

	case "@":
		count, _ := e.effectiveCount()
		e.clearPending()
		if canon == ":" {
			cmd := e.registers.Get(":").Text
			if cmd != "" {
				return e.executeExCommand(doc, cmd)
			}
			e.finalizeResult(&res)
			return res
		}
		if canon == "." {
			if txt := e.registers.Get(".").Text; txt != "" && !doc.ReadOnly {
				edits := []Edit{{Start: doc.Caret, End: doc.Caret, Text: txt}}
				updated := ApplyEditsToText(doc.Text, edits)
				res.Edits = edits
				res.NewText = updated
				res.TextChanged = true
				res.Caret = ClampNormalCaret(updated, doc.Caret+len(txt)-1)
			}
			e.finalizeResult(&res)
			return res
		}
		var targetReg rune
		if canon == "@" {
			targetReg = e.lastMacroReg
		} else if len(canon) == 1 && ((canon[0] >= 'a' && canon[0] <= 'z') || (canon[0] >= 'A' && canon[0] <= 'Z')) {
			targetReg = unicode.ToLower(rune(canon[0]))
		}
		if targetReg == 0 || e.macroDepth >= maxMacroDepth {
			e.finalizeResult(&res)
			return res
		}
		seq := slices.Clone(e.macros[targetReg])
		if len(seq) == 0 {
			e.finalizeResult(&res)
			return res
		}
		e.lastMacroReg = targetReg
		var expanded []KeyInput
		for i := 0; i < count; i++ {
			expanded = append(expanded, seq...)
		}
		e.macroDepth++
		defer func() { e.macroDepth-- }()
		return e.runKeySlice(doc, expanded, true)

	case "i", "a":
		r, _ := utf8.DecodeRuneInString(canon)
		if r == 0 || len(canon) > utf8.RuneLen(r) {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		count, _ := e.effectiveCount()
		spec := TextObjectSpec{Inner: prefix == "i", Kind: r, Count: count}
		rng := EvalTextObject(doc.Text, doc.Caret, spec)
		if !rng.Valid {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		if e.pendingOp != "" {
			op := e.pendingOp
			reg := e.pendingReg
			e.clearPending()
			return e.runOperatorOnRange(doc, op, rng, reg, &DotCommand{
				Kind:     dotOperator,
				Op:       op,
				Count:    count,
				Register: reg,
				TextObj:  &spec,
			})
		}
		if e.mode.IsVisual() {
			e.visualAnchor = rng.Start
			head := rng.End
			if head > rng.Start {
				head = PrevRune(doc.Text, head)
			}
			res.Caret = head
			res.Selections = e.visualSelectionRanges(doc.Text, head)
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		e.finalizeResult(&res)
		return res

	case "g":
		switch canon {
		case "g":
			return e.applyMotionSpec(doc, MotionSpec{Kind: MotionDocStart})
		case "e":
			return e.applyMotionSpec(doc, MotionSpec{Kind: MotionPrevWordEnd})
		case "E":
			return e.applyMotionSpec(doc, MotionSpec{Kind: MotionPrevWORDEnd})
		case "u":
			if e.pendingOp == OpLowercase {
				return e.runDoubledOperator(doc, OpLowercase)
			}
			if e.mode.IsVisual() {
				return e.applyOperatorToVisual(doc, OpLowercase)
			}
			e.pendingOp = OpLowercase
			e.mode = ModeOperatorPending
			e.finalizeResult(&res)
			return res
		case "U":
			if e.pendingOp == OpUppercase {
				return e.runDoubledOperator(doc, OpUppercase)
			}
			if e.mode.IsVisual() {
				return e.applyOperatorToVisual(doc, OpUppercase)
			}
			e.pendingOp = OpUppercase
			e.mode = ModeOperatorPending
			e.finalizeResult(&res)
			return res
		case "~":
			if e.pendingOp == OpSwapCase {
				return e.runDoubledOperator(doc, OpSwapCase)
			}
			if e.mode.IsVisual() {
				return e.applyOperatorToVisual(doc, OpSwapCase)
			}
			e.pendingOp = OpSwapCase
			e.mode = ModeOperatorPending
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		e.finalizeResult(&res)
		return res
	}

	e.clearPending()
	e.finalizeResult(&res)
	return res
}

func (e *Engine) handleOperatorPendingKey(doc DocState, key KeyInput, canon string) StepResult {
	res := e.baseResult(doc)
	op := e.pendingOp

	// Doubled linewise operators: dd, cc, yy, >>, <<, guu, gUU, g~~
	if (op == OpDelete && canon == "d") ||
		(op == OpChange && canon == "c") ||
		(op == OpYank && canon == "y") ||
		(op == OpIndent && canon == ">") ||
		(op == OpOutdent && canon == "<") ||
		(op == OpLowercase && canon == "u") ||
		(op == OpUppercase && canon == "U") ||
		(op == OpSwapCase && canon == "~") {
		return e.runDoubledOperator(doc, op)
	}

	// Text objects (`i`/`a`), `g` prefix, char-find (`f`/`F`/`t`/`T`), marks (`'`/`` ` ``)
	switch canon {
	case "i", "a", "g", "f", "F", "t", "T", "'", "`":
		e.pendingPrefix = canon
		e.finalizeResult(&res)
		return res
	}

	// Any motion target
	if mSpec, ok := motionSpecForKey(canon, e.lastFind); ok {
		return e.applyMotionSpec(doc, mSpec)
	}

	// Unknown target cancels operator-pending cleanly.
	e.clearPending()
	e.finalizeResult(&res)
	return res
}

func (e *Engine) handleVisualKey(doc DocState, key KeyInput, canon string) StepResult {
	res := e.baseResult(doc)

	// Toggle/switch visual modes
	switch canon {
	case "v":
		if e.mode == ModeVisual {
			e.mode = ModeNormal
			e.clearPending()
			res.Selections = nil
		} else {
			e.mode = ModeVisual
			res.Selections = e.visualSelectionRanges(doc.Text, doc.Caret)
		}
		e.finalizeResult(&res)
		return res
	case "V":
		if e.mode == ModeVisualLine {
			e.mode = ModeNormal
			e.clearPending()
			res.Selections = nil
		} else {
			e.mode = ModeVisualLine
			res.Selections = e.visualSelectionRanges(doc.Text, doc.Caret)
		}
		e.finalizeResult(&res)
		return res
	case "ctrl+v", "ctrl+q":
		if e.mode == ModeVisualBlock {
			e.mode = ModeNormal
			e.clearPending()
			res.Selections = nil
		} else {
			idx := BuildLineIndex(doc.Text)
			pos := idx.PositionOf(doc.Caret)
			e.blockAnchor = pos
			e.blockHead = pos
			e.mode = ModeVisualBlock
			res.Selections = ComputeVisualBlockRanges(doc.Text, e.blockAnchor, e.blockHead)
		}
		e.finalizeResult(&res)
		return res
	case "o":
		if e.mode == ModeVisualBlock {
			e.blockAnchor, e.blockHead = e.blockHead, e.blockAnchor
			idx := BuildLineIndex(doc.Text)
			res.Caret = idx.OffsetOf(e.blockHead)
			res.Selections = ComputeVisualBlockRanges(doc.Text, e.blockAnchor, e.blockHead)
		} else {
			oldAnchor := e.visualAnchor
			e.visualAnchor = doc.Caret
			res.Caret = ClampNormalCaret(doc.Text, oldAnchor)
			res.Selections = e.visualSelectionRanges(doc.Text, res.Caret)
		}
		e.finalizeResult(&res)
		return res
	}

	// Visual Block `I` / `A` multi-line insert!
	if e.mode == ModeVisualBlock && (canon == "I" || canon == "A") && !doc.ReadOnly {
		idx := BuildLineIndex(doc.Text)
		top := min(e.blockAnchor.Line, e.blockHead.Line)
		bot := max(e.blockAnchor.Line, e.blockHead.Line)
		col := min(e.blockAnchor.Column, e.blockHead.Column)
		if canon == "A" {
			col = max(e.blockAnchor.Column, e.blockHead.Column) + 1
		}
		caret := idx.OffsetOf(Position{Line: top, Column: col})
		e.blockInsertKind = canon
		e.blockInsertTop = top
		e.blockInsertBot = bot
		e.blockInsertCol = col
		e.clearPending()
		e.beginInsert(doc.Text, caret, nil)
		res.Caret = caret
		res.Selections = nil
		e.finalizeResult(&res)
		return res
	}

	// Operators on Visual selection
	switch canon {
	case "d", "x":
		return e.applyOperatorToVisual(doc, OpDelete)
	case "c", "s":
		return e.applyOperatorToVisual(doc, OpChange)
	case "y":
		return e.applyOperatorToVisual(doc, OpYank)
	case ">":
		return e.applyOperatorToVisual(doc, OpIndent)
	case "<":
		return e.applyOperatorToVisual(doc, OpOutdent)
	case "~":
		return e.applyOperatorToVisual(doc, OpSwapCase)
	case "u":
		return e.applyOperatorToVisual(doc, OpLowercase)
	case "U":
		return e.applyOperatorToVisual(doc, OpUppercase)
	case "p", "P":
		if doc.ReadOnly {
			e.mode = ModeNormal
			e.clearPending()
			res.Selections = nil
			e.finalizeResult(&res)
			return res
		}
		regName := e.pendingReg
		val := e.registers.Get(regName)
		rng := e.currentVisualRange(doc.Text, doc.Caret)
		if rng.Valid {
			replaced := doc.Text[rng.Start:rng.End]
			e.storeRegister(regName, vim.Delete, vim.Register{Text: replaced, Linewise: rng.Linewise}, &res)
			edits := []Edit{{Start: rng.Start, End: rng.End, Text: val.Text}}
			updated := ApplyEditsToText(doc.Text, edits)
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = ClampNormalCaret(updated, rng.Start+max(0, len(val.Text)-1))
		}
		e.mode = ModeNormal
		e.clearPending()
		res.Selections = nil
		e.finalizeResult(&res)
		return res
	}

	// Prefixes valid in Visual mode
	switch canon {
	case "i", "a", "g", "f", "F", "t", "T", "r", "'", "`":
		e.pendingPrefix = canon
		e.finalizeResult(&res)
		return res
	}

	// Motions extend Visual selection
	if mSpec, ok := motionSpecForKey(canon, e.lastFind); ok {
		return e.applyMotionSpec(doc, mSpec)
	}

	e.finalizeResult(&res)
	return res
}

func (e *Engine) handleNormalKey(doc DocState, key KeyInput, canon string) StepResult {
	res := e.baseResult(doc)

	// Check conflict overrides (e.g., if user configured Ctrl+F to IDE instead of Vim).
	if key.Ctrl {
		stroke := "Ctrl+" + strings.ToUpper(strings.TrimPrefix(canon, "ctrl+"))
		if vim.HandlerFor(e.settings, stroke) == vim.HandlerIDE {
			res.IDEAction = stroke
			res.Consumed = true
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
	}

	// Stop macro recording on `q`
	if canon == "q" && e.recordingReg != 0 {
		if e.recordingAppend {
			e.macros[e.recordingReg] = append(e.macros[e.recordingReg], e.recordingBuf...)
		} else {
			e.macros[e.recordingReg] = slices.Clone(e.recordingBuf)
		}
		// Mirror macro text into the named register as well.
		var sb strings.Builder
		for _, k := range e.macros[e.recordingReg] {
			sb.WriteString(k.CanonicalKey())
		}
		e.registers.Set(string(e.recordingReg), vim.Register{Text: sb.String()})
		e.recordingReg = 0
		e.recordingAppend = false
		e.recordingBuf = nil
		e.clearPending()
		e.finalizeResult(&res)
		return res
	}

	// Prefixes that take a following key
	switch canon {
	case "g", "f", "F", "t", "T", "r", "m", "'", "`", "q", "@":
		e.pendingPrefix = canon
		e.finalizeResult(&res)
		return res
	}

	// Operators entering OperatorPending mode
	switch canon {
	case "d":
		e.pendingOp = OpDelete
		e.mode = ModeOperatorPending
		e.finalizeResult(&res)
		return res
	case "c":
		e.pendingOp = OpChange
		e.mode = ModeOperatorPending
		e.finalizeResult(&res)
		return res
	case "y":
		e.pendingOp = OpYank
		e.mode = ModeOperatorPending
		e.finalizeResult(&res)
		return res
	case ">":
		e.pendingOp = OpIndent
		e.mode = ModeOperatorPending
		e.finalizeResult(&res)
		return res
	case "<":
		e.pendingOp = OpOutdent
		e.mode = ModeOperatorPending
		e.finalizeResult(&res)
		return res
	}

	// Motions
	if mSpec, ok := motionSpecForKey(canon, e.lastFind); ok {
		return e.applyMotionSpec(doc, mSpec)
	}

	// Mode entries & core Normal commands
	count, hasCount := e.effectiveCount()
	reg := e.pendingReg

	switch canon {
	case "v":
		e.clearPending()
		e.visualAnchor = doc.Caret
		e.mode = ModeVisual
		res.Selections = e.visualSelectionRanges(doc.Text, doc.Caret)
		e.finalizeResult(&res)
		return res

	case "V":
		e.clearPending()
		e.visualAnchor = doc.Caret
		e.mode = ModeVisualLine
		res.Selections = e.visualSelectionRanges(doc.Text, doc.Caret)
		e.finalizeResult(&res)
		return res

	case "ctrl+v", "ctrl+q":
		e.clearPending()
		idx := BuildLineIndex(doc.Text)
		pos := idx.PositionOf(doc.Caret)
		e.blockAnchor = pos
		e.blockHead = pos
		e.mode = ModeVisualBlock
		res.Selections = ComputeVisualBlockRanges(doc.Text, e.blockAnchor, e.blockHead)
		e.finalizeResult(&res)
		return res

	case "i", "I", "a", "A", "o", "O":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		return e.enterInsertCommand(doc, canon, count)

	case "R":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		e.mode = ModeReplace
		e.replaceStart = doc.Caret
		e.replaceBuf.Reset()
		e.finalizeResult(&res)
		return res

	case "x":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		idx := BuildLineIndex(doc.Text)
		_, lineEnd := idx.LineBounds(idx.LineOf(doc.Caret))
		end := doc.Caret
		for i := 0; i < count && end < lineEnd; i++ {
			end = NextRune(doc.Text, end)
		}
		if end > doc.Caret {
			rng := TextRange{Start: doc.Caret, End: end, Valid: true}
			return e.runOperatorOnRange(doc, OpDelete, rng, reg, &DotCommand{
				Kind: dotSimple, SimpleKey: "x", Count: count, Register: reg,
			})
		}
		e.finalizeResult(&res)
		return res

	case "X":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		idx := BuildLineIndex(doc.Text)
		lineStart, _ := idx.LineBounds(idx.LineOf(doc.Caret))
		start := doc.Caret
		for i := 0; i < count && start > lineStart; i++ {
			start = PrevRune(doc.Text, start)
		}
		if start < doc.Caret {
			rng := TextRange{Start: start, End: doc.Caret, Valid: true}
			return e.runOperatorOnRange(doc, OpDelete, rng, reg, &DotCommand{
				Kind: dotSimple, SimpleKey: "X", Count: count, Register: reg,
			})
		}
		e.finalizeResult(&res)
		return res

	case "s":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		idx := BuildLineIndex(doc.Text)
		_, lineEnd := idx.LineBounds(idx.LineOf(doc.Caret))
		end := doc.Caret
		for i := 0; i < count && end < lineEnd; i++ {
			end = NextRune(doc.Text, end)
		}
		rng := TextRange{Start: doc.Caret, End: end, Valid: true}
		return e.runOperatorOnRange(doc, OpChange, rng, reg, &DotCommand{
			Kind: dotInsert, InsertKey: "s", Count: count, Register: reg,
		})

	case "S":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		rng := LinewiseRangeForCount(doc.Text, doc.Caret, count)
		return e.runOperatorOnRange(doc, OpChange, rng, reg, &DotCommand{
			Kind: dotOperator, Op: OpChange, Linewise: true, Count: count, Register: reg,
		})

	case "D":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		m := EvalMotion(doc.Text, doc.Caret, MotionSpec{Kind: MotionLineEnd, Count: count, ForOp: OpDelete}, nil)
		rng := RangeFromMotion(doc.Text, doc.Caret, m)
		return e.runOperatorOnRange(doc, OpDelete, rng, reg, &DotCommand{
			Kind: dotOperator, Op: OpDelete, Count: count, Register: reg,
			Motion: &MotionSpec{Kind: MotionLineEnd, Count: count, ForOp: OpDelete},
		})

	case "C":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		m := EvalMotion(doc.Text, doc.Caret, MotionSpec{Kind: MotionLineEnd, Count: count, ForOp: OpChange}, nil)
		rng := RangeFromMotion(doc.Text, doc.Caret, m)
		return e.runOperatorOnRange(doc, OpChange, rng, reg, &DotCommand{
			Kind: dotOperator, Op: OpChange, Count: count, Register: reg,
			Motion: &MotionSpec{Kind: MotionLineEnd, Count: count, ForOp: OpChange},
		})

	case "Y":
		e.clearPending()
		rng := LinewiseRangeForCount(doc.Text, doc.Caret, count)
		return e.runOperatorOnRange(doc, OpYank, rng, reg, nil)

	case "p", "P":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		after := canon == "p"
		if e.usesSystemClipboard(reg) {
			res.NeedClipboardRead = true
			res.ClipboardReadReg = reg
			res.ClipboardPasteAfter = after
		}
		val := e.registers.Get(reg)
		edits, updated, caret := PasteRegister(doc.Text, doc.Caret, val, after, count)
		e.lastDot = &DotCommand{Kind: dotSimple, SimpleKey: canon, Count: count, Register: reg}
		if len(edits) > 0 {
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = caret
		}
		e.finalizeResult(&res)
		return res

	case "J":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		edits, updated, caret := JoinLines(doc.Text, doc.Caret, count)
		e.lastDot = &DotCommand{Kind: dotSimple, SimpleKey: "J", Count: count}
		if len(edits) > 0 {
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = caret
		}
		e.finalizeResult(&res)
		return res

	case "~":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		idx := BuildLineIndex(doc.Text)
		_, lineEnd := idx.LineBounds(idx.LineOf(doc.Caret))
		end := doc.Caret
		for i := 0; i < count && end < lineEnd; i++ {
			end = NextRune(doc.Text, end)
		}
		if end > doc.Caret {
			transformed := transformCase(doc.Text[doc.Caret:end], OpSwapCase)
			edits := []Edit{{Start: doc.Caret, End: end, Text: transformed}}
			updated := ApplyEditsToText(doc.Text, edits)
			e.lastDot = &DotCommand{Kind: dotSimple, SimpleKey: "~", Count: count}
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = ClampNormalCaret(updated, end)
		}
		e.finalizeResult(&res)
		return res

	case ".":
		e.clearPending()
		if doc.ReadOnly || e.lastDot == nil {
			e.finalizeResult(&res)
			return res
		}
		return e.replayDot(doc, count, hasCount)

	case "u":
		e.clearPending()
		res.HostCommand = "undo"
		e.finalizeResult(&res)
		return res

	case "ctrl+r":
		e.clearPending()
		res.HostCommand = "redo"
		e.finalizeResult(&res)
		return res

	case "ctrl+a", "ctrl+x":
		if doc.ReadOnly {
			e.clearPending()
			e.finalizeResult(&res)
			return res
		}
		e.clearPending()
		delta := count
		if canon == "ctrl+x" {
			delta = -count
		}
		edits, updated, caret := IncrementNumber(doc.Text, doc.Caret, delta)
		if len(edits) > 0 {
			e.lastDot = &DotCommand{Kind: dotSimple, SimpleKey: canon, Count: count}
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = caret
		}
		e.finalizeResult(&res)
		return res

	case "ctrl+d":
		e.clearPending()
		return e.applyMotionSpec(doc, MotionSpec{Kind: MotionDown, Count: 10 * count})
	case "ctrl+u":
		e.clearPending()
		return e.applyMotionSpec(doc, MotionSpec{Kind: MotionUp, Count: 10 * count})
	case "ctrl+e":
		e.clearPending()
		return e.applyMotionSpec(doc, MotionSpec{Kind: MotionDown, Count: count})
	case "ctrl+y":
		e.clearPending()
		return e.applyMotionSpec(doc, MotionSpec{Kind: MotionUp, Count: count})
	case "ctrl+f":
		e.clearPending()
		res.HostCommand = "pageDown"
		e.finalizeResult(&res)
		return res
	case "ctrl+b":
		e.clearPending()
		res.HostCommand = "pageUp"
		e.finalizeResult(&res)
		return res
	case "ctrl+n":
		e.clearPending()
		return e.applyMotionSpec(doc, MotionSpec{Kind: MotionDown, Count: count})
	case "ctrl+p":
		e.clearPending()
		return e.applyMotionSpec(doc, MotionSpec{Kind: MotionUp, Count: count})

	case "*", "#":
		e.clearPending()
		word, _, _, ok := WordUnderCursor(doc.Text, doc.Caret)
		if !ok {
			e.finalizeResult(&res)
			return res
		}
		query := `\<` + escapeVimVeryNoMagic(word) + `\>`
		forward := canon == "*"
		if forward {
			e.lastSearchDir = 1
		} else {
			e.lastSearchDir = -1
		}
		return e.runSearchQuery(doc, query, forward, count)

	case "n", "N":
		e.clearPending()
		query := e.registers.Get("/").Text
		if query == "" {
			e.finalizeResult(&res)
			return res
		}
		forward := e.lastSearchDir >= 0
		if canon == "N" {
			forward = !forward
		}
		return e.runSearchQuery(doc, query, forward, count)

	case ":", "/", "?":
		e.clearPending()
		initial := ""
		if canon != ":" {
			if canon == "/" {
				e.lastSearchDir = 1
			} else {
				e.lastSearchDir = -1
			}
		}
		if e.opts.UseHostPrompt {
			res.OpenPrompt = &PromptSpec{
				ID:           "nativevim.prompt",
				Prefix:       canon,
				InitialValue: initial,
			}
			e.finalizeResult(&res)
			return res
		}
		e.mode = ModeCommandLine
		e.cmdPrefix = canon
		e.cmdBuf = ""
		e.finalizeResult(&res)
		return res
	}

	e.clearPending()
	e.finalizeResult(&res)
	return res
}

func (e *Engine) enterInsertCommand(doc DocState, cmd string, count int) StepResult {
	res := e.baseResult(doc)
	idx := BuildLineIndex(doc.Text)
	line := idx.LineOf(doc.Caret)
	lineStart, lineEnd := idx.LineBounds(line)
	dot := &DotCommand{Kind: dotInsert, InsertKey: cmd, Count: count}

	switch cmd {
	case "i":
		e.beginInsert(doc.Text, doc.Caret, dot)
		res.Caret = doc.Caret
	case "I":
		caret := firstNonBlankOnLine(idx, line)
		e.beginInsert(doc.Text, caret, dot)
		res.Caret = caret
	case "a":
		caret := doc.Caret
		if caret < lineEnd {
			caret = NextRune(doc.Text, caret)
		}
		e.beginInsert(doc.Text, caret, dot)
		res.Caret = caret
	case "A":
		e.beginInsert(doc.Text, lineEnd, dot)
		res.Caret = lineEnd
	case "o":
		edits := []Edit{{Start: lineEnd, End: lineEnd, Text: "\n"}}
		updated := ApplyEditsToText(doc.Text, edits)
		caret := lineEnd + 1
		e.beginInsert(updated, caret, dot)
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = true
		res.Caret = caret
	case "O":
		edits := []Edit{{Start: lineStart, End: lineStart, Text: "\n"}}
		updated := ApplyEditsToText(doc.Text, edits)
		caret := lineStart
		e.beginInsert(updated, caret, dot)
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = true
		res.Caret = caret
	}
	e.finalizeResult(&res)
	return res
}

func (e *Engine) beginInsert(baseText string, origin int, dot *DotCommand) {
	e.mode = ModeInsert
	e.insertTracking = true
	e.insertBaseText = baseText
	e.insertOrigin = ClampUTF8(baseText, origin)
	e.insertLocalUsed = false
	e.pendingDot = dot
}

func (e *Engine) handleInsertModeKey(doc DocState, key KeyInput, canon string) StepResult {
	res := e.baseResult(doc)
	switch canon {
	case "escape", "ctrl+[", "ctrl+c":
		return e.finishInsertMode(doc)
	case "ctrl+w":
		res.HostCommand = "deleteWordLeft"
		e.finalizeResult(&res)
		return res
	case "ctrl+t":
		res.HostCommand = "indent"
		e.finalizeResult(&res)
		return res
	case "ctrl+v":
		res.NeedClipboardRead = true
		res.ClipboardInsertMode = true
		e.finalizeResult(&res)
		return res
	case "backspace":
		e.insertLocalUsed = true
		if doc.Caret > 0 && !doc.ReadOnly {
			prev := PrevRune(doc.Text, doc.Caret)
			edits := []Edit{{Start: prev, End: doc.Caret, Text: ""}}
			updated := ApplyEditsToText(doc.Text, edits)
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = prev
		}
		e.finalizeResult(&res)
		return res
	case "enter":
		e.insertLocalUsed = true
		if !doc.ReadOnly {
			edits := []Edit{{Start: doc.Caret, End: doc.Caret, Text: "\n"}}
			updated := ApplyEditsToText(doc.Text, edits)
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = doc.Caret + 1
		}
		e.finalizeResult(&res)
		return res
	case "tab":
		e.insertLocalUsed = true
		if !doc.ReadOnly {
			edits := []Edit{{Start: doc.Caret, End: doc.Caret, Text: "\t"}}
			updated := ApplyEditsToText(doc.Text, edits)
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = doc.Caret + 1
		}
		e.finalizeResult(&res)
		return res
	}

	// Printable text fed directly (pure-Go tests, mappings, macros).
	if !key.Ctrl && !key.Alt && !key.Meta && key.Text != "" && !doc.ReadOnly {
		e.insertLocalUsed = true
		edits := []Edit{{Start: doc.Caret, End: doc.Caret, Text: key.Text}}
		updated := ApplyEditsToText(doc.Text, edits)
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = true
		res.Caret = doc.Caret + len(key.Text)
		e.finalizeResult(&res)
		return res
	}

	// Unhandled key in Insert mode passes through natively.
	res.Consumed = false
	e.finalizeResult(&res)
	return res
}

func (e *Engine) finishInsertMode(doc DocState) StepResult {
	res := e.baseResult(doc)
	inserted := ""
	if e.insertTracking {
		inserted = extractInsertedSpan(e.insertBaseText, e.insertOrigin, doc.Text, doc.Caret)
		e.insertTracking = false
		if inserted != "" {
			e.registers.Set(".", vim.Register{Text: inserted})
		}
		// If recording a macro and insert typing bypassed HandleKey (native host typing/IME),
		// synthesize those runes into the macro buffer before the trailing <Esc>.
		if e.recordingReg != 0 && e.macroDepth == 0 && !e.insertLocalUsed && inserted != "" && len(e.recordingBuf) > 0 {
			escKey := e.recordingBuf[len(e.recordingBuf)-1]
			e.recordingBuf = e.recordingBuf[:len(e.recordingBuf)-1]
			for _, r := range inserted {
				if r == '\n' {
					e.recordingBuf = append(e.recordingBuf, KeyInput{Key: "enter"})
				} else {
					s := string(r)
					e.recordingBuf = append(e.recordingBuf, KeyInput{Key: s, Text: s})
				}
			}
			e.recordingBuf = append(e.recordingBuf, escKey)
		}
		if e.pendingDot != nil {
			dot := *e.pendingDot
			dot.InsertText = inserted
			e.lastDot = &dot
			e.pendingDot = nil
		}
	}

	// Complete Visual Block multi-line `I`/`A` replication across remaining block lines!
	curText := doc.Text
	curCaret := doc.Caret
	if e.blockInsertKind != "" && inserted != "" && e.blockInsertBot > e.blockInsertTop {
		idx := BuildLineIndex(curText)
		var edits []Edit
		for line := e.blockInsertTop + 1; line <= e.blockInsertBot && line < idx.LineCount(); line++ {
			at := idx.OffsetOf(Position{Line: line, Column: e.blockInsertCol})
			edits = append(edits, Edit{Start: at, End: at, Text: inserted})
		}
		if len(edits) > 0 {
			curText = ApplyEditsToText(curText, edits)
			res.Edits = edits
			res.NewText = curText
			res.TextChanged = true
		}
	}
	e.blockInsertKind = ""

	// Exiting Insert mode steps caret back one character on the line (classic Vim behavior).
	idx := BuildLineIndex(curText)
	lineStart, _ := idx.LineBounds(idx.LineOf(curCaret))
	if curCaret > lineStart {
		curCaret = PrevRune(curText, curCaret)
	}
	e.mode = ModeNormal
	e.clearPending()
	res.Caret = ClampNormalCaret(curText, curCaret)
	res.Selections = nil
	e.finalizeResult(&res)
	return res
}

func extractInsertedSpan(base string, origin int, after string, caret int) string {
	origin = ClampUTF8(base, origin)
	caret = ClampUTF8(after, caret)
	// Common prefix/suffix diff anchored around origin -> caret.
	if caret >= origin && len(after) >= len(base) {
		suffixLen := len(base) - origin
		if origin <= len(after) && after[:origin] == base[:origin] &&
			suffixLen <= len(after)-caret && after[len(after)-suffixLen:] == base[origin:] {
			return after[origin:caret]
		}
	}
	// General prefix/suffix diff fallback (handles backspaces during Insert).
	p := 0
	for p < len(base) && p < len(after) && base[p] == after[p] {
		p++
	}
	p = ClampUTF8(after, p)
	sb, sa := len(base), len(after)
	for sb > p && sa > p && base[sb-1] == after[sa-1] {
		sb--
		sa--
	}
	if sa > p {
		return after[p:sa]
	}
	return ""
}

func (e *Engine) handleReplaceModeKey(doc DocState, key KeyInput, canon string) StepResult {
	res := e.baseResult(doc)
	if canon == "escape" || canon == "ctrl+[" || canon == "ctrl+c" {
		if e.replaceBuf.Len() > 0 {
			e.lastDot = &DotCommand{Kind: dotReplaceMode, InsertText: e.replaceBuf.String(), Count: 1}
		}
		e.mode = ModeNormal
		idx := BuildLineIndex(doc.Text)
		lineStart, _ := idx.LineBounds(idx.LineOf(doc.Caret))
		caret := doc.Caret
		if caret > lineStart {
			caret = PrevRune(doc.Text, caret)
		}
		res.Caret = ClampNormalCaret(doc.Text, caret)
		e.finalizeResult(&res)
		return res
	}
	if canon == "backspace" {
		if doc.Caret > e.replaceStart {
			res.Caret = PrevRune(doc.Text, doc.Caret)
		}
		e.finalizeResult(&res)
		return res
	}
	if !key.Ctrl && !key.Alt && !key.Meta && key.Text != "" && !doc.ReadOnly {
		idx := BuildLineIndex(doc.Text)
		_, lineEnd := idx.LineBounds(idx.LineOf(doc.Caret))
		end := doc.Caret
		if end < lineEnd {
			end = NextRune(doc.Text, end)
		}
		edits := []Edit{{Start: doc.Caret, End: end, Text: key.Text}}
		updated := ApplyEditsToText(doc.Text, edits)
		e.replaceBuf.WriteString(key.Text)
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = true
		res.Caret = doc.Caret + len(key.Text)
		e.finalizeResult(&res)
		return res
	}
	e.finalizeResult(&res)
	return res
}

func (e *Engine) handleCommandLineKey(doc DocState, key KeyInput, canon string) StepResult {
	res := e.baseResult(doc)
	switch canon {
	case "escape", "ctrl+[", "ctrl+c":
		e.mode = ModeNormal
		e.cmdPrefix = ""
		e.cmdBuf = ""
		e.finalizeResult(&res)
		return res
	case "backspace":
		if len(e.cmdBuf) == 0 {
			e.mode = ModeNormal
			e.cmdPrefix = ""
		} else {
			_, sz := utf8.DecodeLastRuneInString(e.cmdBuf)
			e.cmdBuf = e.cmdBuf[:len(e.cmdBuf)-sz]
		}
		e.finalizeResult(&res)
		return res
	case "enter":
		prefix := e.cmdPrefix
		val := e.cmdBuf
		e.mode = ModeNormal
		e.cmdPrefix = ""
		e.cmdBuf = ""
		return e.SubmitPrompt(doc, prefix, val)
	}
	if !key.Ctrl && !key.Alt && !key.Meta && key.Text != "" {
		e.cmdBuf += key.Text
	}
	e.finalizeResult(&res)
	return res
}

// SubmitPrompt executes a submitted host or inline prompt (`:`, `/`, `?`).
func (e *Engine) SubmitPrompt(doc DocState, prefix, value string) StepResult {
	switch prefix {
	case ":":
		e.registers.Set(":", vim.Register{Text: strings.TrimSpace(value)})
		return e.executeExCommand(doc, value)
	case "/", "?":
		forward := prefix == "/"
		if forward {
			e.lastSearchDir = 1
		} else {
			e.lastSearchDir = -1
		}
		if value == "" {
			value = e.registers.Get("/").Text
		}
		return e.runSearchQuery(doc, value, forward, 1)
	}
	res := e.baseResult(doc)
	e.finalizeResult(&res)
	return res
}

// PreviewSearch computes incremental search highlights while typing in `/` or `?`.
func (e *Engine) PreviewSearch(doc DocState, query string) ([]Highlight, error) {
	if query == "" {
		return nil, nil
	}
	cs, err := CompileSearch(query, e.opts.IgnoreCase, e.opts.SmartCase)
	if err != nil {
		return nil, err
	}
	matches, err := cs.FindMatches(doc.Text)
	if err != nil {
		return nil, err
	}
	_, curIdx, _ := NextSearchMatch(matches, doc.Caret, e.lastSearchDir >= 0)
	out := make([]Highlight, 0, len(matches))
	for i, m := range matches {
		out = append(out, Highlight{Start: m.Start, End: m.End, Current: i == curIdx})
	}
	return out, nil
}

// CompleteClipboardPaste finishes an asynchronous clipboard read for pasting.
func (e *Engine) CompleteClipboardPaste(doc DocState, text string, regName string, after, insertMode bool) StepResult {
	res := e.baseResult(doc)
	if doc.ReadOnly {
		e.finalizeResult(&res)
		return res
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if insertMode {
		edits := []Edit{{Start: doc.Caret, End: doc.Caret, Text: norm}}
		updated := ApplyEditsToText(doc.Text, edits)
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = true
		res.Caret = doc.Caret + len(norm)
		e.finalizeResult(&res)
		return res
	}
	val := vim.Register{Text: norm, Linewise: strings.HasSuffix(norm, "\n")}
	if regName == "+" || regName == "*" {
		e.registers.Set(regName, val)
	} else {
		e.registers.Set("\"", val)
	}
	edits, updated, caret := PasteRegister(doc.Text, doc.Caret, val, after, 1)
	if len(edits) > 0 {
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = true
		res.Caret = caret
	}
	e.finalizeResult(&res)
	return res
}

func (e *Engine) executeExCommand(doc DocState, raw string) StepResult {
	res := e.baseResult(doc)
	act := ParseExCommand(raw)
	switch act.Kind {
	case "":
		e.finalizeResult(&res)
		return res
	case ExGotoLine:
		idx := BuildLineIndex(doc.Text)
		targetLine := min(max(act.Line-1, 0), idx.LineCount()-1)
		res.Caret = firstNonBlankOnLine(idx, targetLine)
		res.RevealCaret = true
		res.ExAction = &act
		e.finalizeResult(&res)
		return res
	case ExNoHLSearch:
		e.highlightsActive = false
		res.UpdateHighlights = true
		res.Highlights = nil
		res.ExAction = &act
		e.finalizeResult(&res)
		return res
	case ExSetOption:
		e.applySetOption(act.ActionID)
		res.ExAction = &act
		e.finalizeResult(&res)
		return res
	default:
		res.ExAction = &act
		e.finalizeResult(&res)
		return res
	}
}

func (e *Engine) applySetOption(args string) {
	for _, field := range strings.Fields(args) {
		switch field {
		case "ignorecase", "ic":
			e.opts.IgnoreCase = true
		case "noignorecase", "noic":
			e.opts.IgnoreCase = false
		case "smartcase", "scs":
			e.opts.SmartCase = true
		case "nosmartcase", "noscs":
			e.opts.SmartCase = false
		case "clipboard=unnamed":
			e.rc.Clipboard = vim.ClipboardOptions{Unnamed: true}
		case "clipboard=unnamedplus":
			e.rc.Clipboard = vim.ClipboardOptions{UnnamedPlus: true}
		case "clipboard=unnamed,unnamedplus", "clipboard=unnamedplus,unnamed":
			e.rc.Clipboard = vim.ClipboardOptions{Unnamed: true, UnnamedPlus: true}
		case "clipboard=", "clipboard&":
			e.rc.Clipboard = vim.ClipboardOptions{}
		}
	}
}

func (e *Engine) runSearchQuery(doc DocState, query string, forward bool, count int) StepResult {
	res := e.baseResult(doc)
	if query == "" {
		e.finalizeResult(&res)
		return res
	}
	cs, err := CompileSearch(query, e.opts.IgnoreCase, e.opts.SmartCase)
	if err != nil {
		res.ExAction = &ExAction{Kind: ExError, Error: err.Error()}
		e.finalizeResult(&res)
		return res
	}
	e.registers.Set("/", vim.Register{Text: query})
	matches, err := cs.FindMatches(doc.Text)
	if err != nil {
		res.ExAction = &ExAction{Kind: ExError, Error: err.Error()}
		e.finalizeResult(&res)
		return res
	}
	e.highlightsActive = true
	res.UpdateHighlights = true
	caret := doc.Caret
	curIdx := -1
	for i := 0; i < max(count, 1); i++ {
		m, idx, ok := NextSearchMatch(matches, caret, forward)
		if !ok {
			break
		}
		caret = m.Start
		curIdx = idx
	}
	for i, m := range matches {
		res.Highlights = append(res.Highlights, Highlight{Start: m.Start, End: m.End, Current: i == curIdx})
	}
	if curIdx >= 0 {
		res.Caret = caret
		res.RevealCaret = true
	} else {
		res.StatusMessage = "Pattern not found: " + query
	}
	e.finalizeResult(&res)
	return res
}

func motionSpecForKey(canon string, lastFind *CharFind) (MotionSpec, bool) {
	switch canon {
	case "h", "left":
		return MotionSpec{Kind: MotionLeft}, true
	case "l", "right", " ":
		return MotionSpec{Kind: MotionRight}, true
	case "j", "down":
		return MotionSpec{Kind: MotionDown}, true
	case "k", "up":
		return MotionSpec{Kind: MotionUp}, true
	case "w":
		return MotionSpec{Kind: MotionWordForward}, true
	case "W":
		return MotionSpec{Kind: MotionWORDForward}, true
	case "b":
		return MotionSpec{Kind: MotionWordBackward}, true
	case "B":
		return MotionSpec{Kind: MotionWORDBackward}, true
	case "e":
		return MotionSpec{Kind: MotionWordEnd}, true
	case "E":
		return MotionSpec{Kind: MotionWORDEnd}, true
	case "0", "home":
		return MotionSpec{Kind: MotionLineStart}, true
	case "^":
		return MotionSpec{Kind: MotionFirstNonBlank}, true
	case "$", "end":
		return MotionSpec{Kind: MotionLineEnd}, true
	case "G":
		return MotionSpec{Kind: MotionDocEnd}, true
	case "%":
		return MotionSpec{Kind: MotionMatchBracket}, true
	case "{":
		return MotionSpec{Kind: MotionParaBack}, true
	case "}":
		return MotionSpec{Kind: MotionParaForward}, true
	case ";":
		if lastFind != nil {
			return MotionSpec{Kind: lastFind.Kind, Char: lastFind.Char, RepeatFind: true}, true
		}
	case ",":
		if lastFind != nil {
			return MotionSpec{Kind: reverseCharFind(lastFind.Kind), Char: lastFind.Char, RepeatFind: true}, true
		}
	}
	return MotionSpec{}, false
}

func reverseCharFind(k MotionKind) MotionKind {
	switch k {
	case MotionFindForward:
		return MotionFindBackward
	case MotionFindBackward:
		return MotionFindForward
	case MotionTillForward:
		return MotionTillBackward
	case MotionTillBackward:
		return MotionTillForward
	default:
		return k
	}
}

func (e *Engine) applyMotionSpec(doc DocState, spec MotionSpec) StepResult {
	res := e.baseResult(doc)
	count, hasCount := e.effectiveCount()
	spec.Count = count
	spec.HasCount = hasCount
	spec.ForOp = e.pendingOp
	spec.GoalColumn = e.goalCol

	// For `;` or `,` repeat of `t`/`T`, if caret is already adjacent to target char, step past it first.
	evalCaret := doc.Caret
	if e.mode == ModeVisualBlock {
		evalCaret = BuildLineIndex(doc.Text).OffsetOf(e.blockHead)
	}
	mr := EvalMotion(doc.Text, evalCaret, spec, e.marks[doc.ID])
	if !mr.Valid {
		e.clearPending()
		e.finalizeResult(&res)
		return res
	}
	if mr.KeepGoal {
		e.goalCol = mr.NewGoalCol
	} else {
		e.goalCol = -1
	}

	if e.pendingOp != "" {
		op := e.pendingOp
		reg := e.pendingReg
		e.clearPending()
		rng := RangeFromMotion(doc.Text, doc.Caret, mr)
		specCopy := spec
		return e.runOperatorOnRange(doc, op, rng, reg, &DotCommand{
			Kind:     dotOperator,
			Op:       op,
			Count:    count,
			Register: reg,
			Motion:   &specCopy,
		})
	}

	e.clearPending()
	if e.mode == ModeVisualBlock {
		idx := BuildLineIndex(doc.Text)
		e.blockHead = idx.PositionOf(mr.Target)
		res.Caret = ClampNormalCaret(doc.Text, mr.Target)
		res.Selections = ComputeVisualBlockRanges(doc.Text, e.blockAnchor, e.blockHead)
		res.RevealCaret = true
		e.finalizeResult(&res)
		return res
	}
	if e.mode == ModeVisual || e.mode == ModeVisualLine {
		res.Caret = ClampNormalCaret(doc.Text, mr.Target)
		res.Selections = e.visualSelectionRanges(doc.Text, res.Caret)
		res.RevealCaret = true
		e.finalizeResult(&res)
		return res
	}

	res.Caret = ClampNormalCaret(doc.Text, mr.Target)
	res.RevealCaret = true
	e.finalizeResult(&res)
	return res
}

func (e *Engine) runDoubledOperator(doc DocState, op OperatorKind) StepResult {
	count, _ := e.effectiveCount()
	reg := e.pendingReg
	e.clearPending()
	rng := LinewiseRangeForCount(doc.Text, doc.Caret, count)
	return e.runOperatorOnRange(doc, op, rng, reg, &DotCommand{
		Kind:     dotOperator,
		Op:       op,
		Count:    count,
		Register: reg,
		Linewise: true,
	})
}

func (e *Engine) applyOperatorToVisual(doc DocState, op OperatorKind) StepResult {
	reg := e.pendingReg
	if e.mode == ModeVisualBlock {
		e.mode = ModeNormal
		e.clearPending()
		res := e.baseResult(doc)
		if doc.ReadOnly && op != OpYank {
			res.Selections = nil
			e.finalizeResult(&res)
			return res
		}
		out := ApplyBlockOperator(doc.Text, op, e.blockAnchor, e.blockHead)
		if out.yanked != nil {
			e.storeRegister(reg, out.yankOp, *out.yanked, &res)
		}
		if len(out.edits) > 0 {
			res.Edits = out.edits
			res.NewText = out.newText
			res.TextChanged = true
		}
		res.Caret = out.caret
		res.Selections = nil
		if out.enterInsert {
			e.beginInsert(out.newText, out.caret, nil)
		}
		e.finalizeResult(&res)
		return res
	}

	rng := e.currentVisualRange(doc.Text, doc.Caret)
	e.mode = ModeNormal
	e.clearPending()
	return e.runOperatorOnRange(doc, op, rng, reg, nil)
}

func (e *Engine) replaceVisualWithChar(doc DocState, rep rune) StepResult {
	res := e.baseResult(doc)
	if e.mode == ModeVisualBlock {
		sels := ComputeVisualBlockRanges(doc.Text, e.blockAnchor, e.blockHead)
		var edits []Edit
		for _, sel := range sels {
			s, end := sel.Anchor, sel.Head
			if end < s {
				s, end = end, s
			}
			if end > s {
				n := utf8.RuneCountInString(doc.Text[s:end])
				edits = append(edits, Edit{Start: s, End: end, Text: strings.Repeat(string(rep), n)})
			}
		}
		updated := ApplyEditsToText(doc.Text, edits)
		idx := BuildLineIndex(updated)
		top := min(e.blockAnchor.Line, e.blockHead.Line)
		col := min(e.blockAnchor.Column, e.blockHead.Column)
		e.mode = ModeNormal
		e.clearPending()
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = len(edits) > 0
		res.Caret = ClampNormalCaret(updated, idx.OffsetOf(Position{Line: top, Column: col}))
		res.Selections = nil
		e.finalizeResult(&res)
		return res
	}
	rng := e.currentVisualRange(doc.Text, doc.Caret)
	e.mode = ModeNormal
	e.clearPending()
	if rng.Valid && rng.End > rng.Start {
		var sb strings.Builder
		for _, r := range doc.Text[rng.Start:rng.End] {
			if r == '\n' {
				sb.WriteRune('\n')
			} else {
				sb.WriteRune(rep)
			}
		}
		edits := []Edit{{Start: rng.Start, End: rng.End, Text: sb.String()}}
		updated := ApplyEditsToText(doc.Text, edits)
		res.Edits = edits
		res.NewText = updated
		res.TextChanged = true
		res.Caret = ClampNormalCaret(updated, rng.Start)
	}
	res.Selections = nil
	e.finalizeResult(&res)
	return res
}

func (e *Engine) runOperatorOnRange(doc DocState, op OperatorKind, rng TextRange, reg string, dot *DotCommand) StepResult {
	res := e.baseResult(doc)
	if doc.ReadOnly && op != OpYank {
		e.finalizeResult(&res)
		return res
	}
	out := ApplyOperator(doc.Text, op, rng, e.opts.TabWidth, e.opts.HardTabs)
	if out.yanked != nil {
		e.storeRegister(reg, out.yankOp, *out.yanked, &res)
	}
	if len(out.edits) > 0 {
		res.Edits = out.edits
		res.NewText = out.newText
		res.TextChanged = true
	}
	res.Caret = out.caret
	res.Selections = nil
	if out.enterInsert {
		e.beginInsert(out.newText, out.caret, dot)
	} else if dot != nil && op != OpYank {
		e.lastDot = dot
	}
	e.finalizeResult(&res)
	return res
}

func (e *Engine) replayDot(doc DocState, count int, hasCount bool) StepResult {
	dot := *e.lastDot
	if hasCount {
		dot.Count = count
	}
	if dot.Count <= 0 {
		dot.Count = 1
	}
	res := e.baseResult(doc)

	switch dot.Kind {
	case dotOperator:
		var rng TextRange
		switch {
		case dot.Linewise:
			rng = LinewiseRangeForCount(doc.Text, doc.Caret, dot.Count)
		case dot.TextObj != nil:
			spec := *dot.TextObj
			if hasCount {
				spec.Count = dot.Count
			}
			rng = EvalTextObject(doc.Text, doc.Caret, spec)
		case dot.Motion != nil:
			ms := *dot.Motion
			ms.Count = dot.Count
			ms.ForOp = dot.Op
			mr := EvalMotion(doc.Text, doc.Caret, ms, e.marks[doc.ID])
			rng = RangeFromMotion(doc.Text, doc.Caret, mr)
		}
		if !rng.Valid {
			e.finalizeResult(&res)
			return res
		}
		out := ApplyOperator(doc.Text, dot.Op, rng, e.opts.TabWidth, e.opts.HardTabs)
		if out.yanked != nil {
			e.storeRegister(dot.Register, out.yankOp, *out.yanked, &res)
		}
		curText := out.newText
		curCaret := out.caret
		if dot.Op == OpChange && dot.InsertText != "" {
			ins := []Edit{{Start: curCaret, End: curCaret, Text: dot.InsertText}}
			curText = ApplyEditsToText(curText, ins)
			curCaret = ClampNormalCaret(curText, curCaret+len(dot.InsertText)-1)
		} else if dot.Op == OpChange {
			curCaret = ClampNormalCaret(curText, curCaret)
		}
		if curText != doc.Text {
			res.Edits = []Edit{{Start: 0, End: len(doc.Text), Text: curText}}
			res.NewText = curText
			res.TextChanged = true
		}
		res.Caret = curCaret
		e.finalizeResult(&res)
		return res

	case dotInsert:
		step := e.enterInsertCommand(doc, dot.InsertKey, dot.Count)
		if dot.InsertKey == "s" {
			idx := BuildLineIndex(doc.Text)
			_, lineEnd := idx.LineBounds(idx.LineOf(doc.Caret))
			end := doc.Caret
			for i := 0; i < dot.Count && end < lineEnd; i++ {
				end = NextRune(doc.Text, end)
			}
			rng := TextRange{Start: doc.Caret, End: end, Valid: true}
			step = e.runOperatorOnRange(doc, OpChange, rng, dot.Register, nil)
		}
		curText := step.NewText
		curCaret := step.Caret
		if dot.InsertText != "" {
			ins := []Edit{{Start: curCaret, End: curCaret, Text: dot.InsertText}}
			curText = ApplyEditsToText(curText, ins)
			curCaret = curCaret + len(dot.InsertText)
		}
		idx := BuildLineIndex(curText)
		lineStart, _ := idx.LineBounds(idx.LineOf(curCaret))
		if curCaret > lineStart {
			curCaret = PrevRune(curText, curCaret)
		}
		e.mode = ModeNormal
		e.insertTracking = false
		e.pendingDot = nil
		if curText != doc.Text {
			res.Edits = []Edit{{Start: 0, End: len(doc.Text), Text: curText}}
			res.NewText = curText
			res.TextChanged = true
		}
		res.Caret = ClampNormalCaret(curText, curCaret)
		e.finalizeResult(&res)
		return res

	case dotSimple:
		switch dot.SimpleKey {
		case "r":
			e.count1 = dot.Count
			e.pendingReg = dot.Register
			e.pendingPrefix = "r"
			return e.handlePrefixedKey(doc, KeyInput{Key: string(dot.Char), Text: string(dot.Char)}, string(dot.Char))
		case "x", "X", "J", "~", "p", "P", "ctrl+a", "ctrl+x":
			e.count1 = dot.Count
			e.pendingReg = dot.Register
			return e.handleNormalKey(doc, KeyInput{Key: dot.SimpleKey, Ctrl: strings.HasPrefix(dot.SimpleKey, "ctrl+")}, dot.SimpleKey)
		}

	case dotReplaceMode:
		if dot.InsertText != "" {
			idx := BuildLineIndex(doc.Text)
			_, lineEnd := idx.LineBounds(idx.LineOf(doc.Caret))
			end := doc.Caret
			for range dot.InsertText {
				if end < lineEnd {
					end = NextRune(doc.Text, end)
				}
			}
			edits := []Edit{{Start: doc.Caret, End: end, Text: dot.InsertText}}
			updated := ApplyEditsToText(doc.Text, edits)
			res.Edits = edits
			res.NewText = updated
			res.TextChanged = true
			res.Caret = ClampNormalCaret(updated, doc.Caret+len(dot.InsertText)-1)
		}
		e.finalizeResult(&res)
		return res
	}

	e.finalizeResult(&res)
	return res
}

func (e *Engine) currentVisualRange(text string, caret int) TextRange {
	anchor := ClampUTF8(text, e.visualAnchor)
	head := ClampUTF8(text, caret)
	if e.mode == ModeVisualLine {
		idx := BuildLineIndex(text)
		l1, l2 := idx.LineOf(anchor), idx.LineOf(head)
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
	start, end := anchor, head
	if end < start {
		start, end = end, start
	}
	if end < len(text) && text[end] != '\n' {
		end = NextRune(text, end)
	}
	return TextRange{Start: start, End: end, Linewise: false, Valid: true}
}

func (e *Engine) visualSelectionRanges(text string, caret int) []SelectionRange {
	if e.mode == ModeVisualBlock {
		return ComputeVisualBlockRanges(text, e.blockAnchor, e.blockHead)
	}
	if e.mode == ModeVisualLine {
		rng := e.currentVisualRange(text, caret)
		return []SelectionRange{{Anchor: rng.Start, Head: rng.End}}
	}
	anchor := ClampUTF8(text, e.visualAnchor)
	head := ClampUTF8(text, caret)
	if head >= anchor {
		end := head
		if end < len(text) && text[end] != '\n' {
			end = NextRune(text, end)
		}
		return []SelectionRange{{Anchor: anchor, Head: end}}
	}
	aEnd := anchor
	if aEnd < len(text) && text[aEnd] != '\n' {
		aEnd = NextRune(text, aEnd)
	}
	return []SelectionRange{{Anchor: aEnd, Head: head}}
}

func (e *Engine) usesSystemClipboard(reg string) bool {
	if reg == "+" || reg == "*" {
		return true
	}
	return (reg == "" || reg == "\"") && e.rc.Clipboard.UsesUnnamedRegister()
}

func (e *Engine) storeRegister(name string, op vim.RegisterOperation, val vim.Register, res *StepResult) {
	e.registers.Push(name, op, val)
	if e.usesSystemClipboard(name) {
		stored := e.registers.Get(name)
		txt := stored.Text
		res.ClipboardWrite = &txt
		if name == "" || name == "\"" {
			if e.rc.Clipboard.Unnamed {
				e.registers.Set("*", stored)
			}
			if e.rc.Clipboard.UnnamedPlus {
				e.registers.Set("+", stored)
			}
		}
	}
}

func escapeVimVeryNoMagic(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.[]*^$~/`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
