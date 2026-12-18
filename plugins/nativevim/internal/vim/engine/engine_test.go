package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/nativevim/internal/vim"
)

type harness struct {
	eng *Engine
	doc DocState
	res StepResult
}

func newHarness(text string, caret int) *harness {
	return &harness{
		eng: New(Options{TabWidth: 4, HardTabs: false}),
		doc: DocState{ID: "test.go", Text: text, Caret: caret},
	}
}

func (h *harness) feed(keys ...string) StepResult {
	for _, k := range keys {
		ki := parseTestKey(k)
		h.res = h.eng.HandleKey(h.doc, ki)
		if h.res.TextChanged {
			h.doc.Text = h.res.NewText
		}
		h.doc.Caret = h.res.Caret
	}
	return h.res
}

func (h *harness) typeSeq(seq string) StepResult {
	for _, r := range seq {
		s := string(r)
		h.feed(s)
	}
	return h.res
}

func parseTestKey(s string) KeyInput {
	if strings.HasPrefix(s, "ctrl+") {
		return KeyInput{Key: s, Ctrl: true}
	}
	switch s {
	case "escape", "esc":
		return KeyInput{Key: "escape"}
	case "enter", "cr":
		return KeyInput{Key: "enter"}
	case "backspace", "bs":
		return KeyInput{Key: "backspace"}
	case "tab":
		return KeyInput{Key: "tab"}
	case "space", " ":
		return KeyInput{Key: "space", Text: " "}
	case "left", "right", "up", "down", "home", "end":
		return KeyInput{Key: s}
	}
	return KeyInput{Key: s, Text: s}
}

func TestMotionsAndCounts(t *testing.T) {
	lines := make([]string, 20)
	for i := range lines {
		lines[i] = "  alpha beta gamma"
	}
	h := newHarness(strings.Join(lines, "\n"), 0)

	// 12j moves down 12 lines
	h.feed("1", "2", "j")
	idx := BuildLineIndex(h.doc.Text)
	if got := idx.LineOf(h.doc.Caret); got != 12 {
		t.Fatalf("12j line = %d, want 12", got)
	}

	// 3k moves up 3 lines -> line 9
	h.feed("3", "k")
	if got := idx.LineOf(h.doc.Caret); got != 9 {
		t.Fatalf("3k line = %d, want 9", got)
	}

	// 0, ^, $
	h.feed("^")
	if got := idx.PositionOf(h.doc.Caret); got != (Position{Line: 9, Column: 2}) {
		t.Fatalf("^ pos = %+v, want {9 2}", got)
	}
	h.feed("$")
	if got := idx.PositionOf(h.doc.Caret); got != (Position{Line: 9, Column: 17}) {
		t.Fatalf("$ pos = %+v, want {9 17}", got)
	}
	h.feed("0")
	if got := idx.PositionOf(h.doc.Caret); got != (Position{Line: 9, Column: 0}) {
		t.Fatalf("0 pos = %+v, want {9 0}", got)
	}

	// gg, 5G, G
	h.feed("g", "g")
	if got := idx.LineOf(h.doc.Caret); got != 0 {
		t.Fatalf("gg line = %d, want 0", got)
	}
	h.feed("5", "G")
	if got := idx.LineOf(h.doc.Caret); got != 4 {
		t.Fatalf("5G line = %d, want 4", got)
	}
	h.feed("G")
	if got := idx.LineOf(h.doc.Caret); got != 19 {
		t.Fatalf("G line = %d, want 19", got)
	}
}

func TestWordAndCharFindAndBracketAndParagraphMotions(t *testing.T) {
	h := newHarness("one-two three\nfour five\n\npara2 line1\npara2 line2", 0)

	// 2w: one -> - -> two (w moves by word/punct classes)
	h.feed("2", "w")
	if got := h.doc.Text[h.doc.Caret : h.doc.Caret+3]; got != "two" {
		t.Fatalf("2w landed on %q, want \"two\"", got)
	}
	// W skips punctuation in WORD
	h.doc.Caret = 0
	h.feed("W")
	if got := h.doc.Text[h.doc.Caret : h.doc.Caret+5]; got != "three" {
		t.Fatalf("W landed on %q, want \"three\"", got)
	}
	// b / B / e / E / ge / gE
	h.feed("B")
	if h.doc.Caret != 0 {
		t.Fatalf("B caret = %d, want 0", h.doc.Caret)
	}
	h.feed("E")
	if h.doc.Caret != 6 { // 'o' of one-two
		t.Fatalf("E caret = %d, want 6", h.doc.Caret)
	}
	h.feed("w", "g", "e")
	if h.doc.Caret != 6 {
		t.Fatalf("ge caret = %d, want 6", h.doc.Caret)
	}

	// Paragraph } and {
	h.doc.Caret = 0
	h.feed("}")
	idx := BuildLineIndex(h.doc.Text)
	if got := idx.LineOf(h.doc.Caret); got != 2 {
		t.Fatalf("} line = %d, want 2 (blank line)", got)
	}
	h.feed("{")
	if h.doc.Caret != 0 {
		t.Fatalf("{ caret = %d, want 0", h.doc.Caret)
	}

	// f, F, t, T, ;, ,
	hf := newHarness("axbxcxdxe", 0)
	hf.feed("f", "x")
	if hf.doc.Caret != 1 {
		t.Fatalf("fx caret = %d, want 1", hf.doc.Caret)
	}
	hf.feed(";")
	if hf.doc.Caret != 3 {
		t.Fatalf("; caret = %d, want 3", hf.doc.Caret)
	}
	hf.feed(";")
	if hf.doc.Caret != 5 {
		t.Fatalf("2nd ; caret = %d, want 5", hf.doc.Caret)
	}
	hf.feed(",")
	if hf.doc.Caret != 3 {
		t.Fatalf(", caret = %d, want 3", hf.doc.Caret)
	}

	// t and ; repeat should not get stuck!
	ht := newHarness("abxcxd", 0)
	ht.feed("t", "x")
	if ht.doc.Caret != 1 {
		t.Fatalf("tx caret = %d, want 1", ht.doc.Caret)
	}
	ht.feed(";")
	if ht.doc.Caret != 3 {
		t.Fatalf("tx then ; caret = %d, want 3", ht.doc.Caret)
	}

	// Bracket match %
	hb := newHarness("func f(a, (b + c)) {}", 0)
	hb.feed("%")
	if hb.doc.Caret != 17 { // matching ')' of outer '(' at 6
		t.Fatalf("%% forward caret = %d, want 17", hb.doc.Caret)
	}
	hb.feed("%")
	if hb.doc.Caret != 6 {
		t.Fatalf("%% backward caret = %d, want 6", hb.doc.Caret)
	}

	// Marks m, `, '
	hm := newHarness("  first line\n  second line", 5)
	hm.feed("m", "a", "j", "0")
	hm.feed("`", "a")
	if hm.doc.Caret != 5 {
		t.Fatalf("`a caret = %d, want 5", hm.doc.Caret)
	}
	hm.feed("j", "'", "a")
	if hm.doc.Caret != 2 { // first non-blank on line 0
		t.Fatalf("'a caret = %d, want 2", hm.doc.Caret)
	}
}

func TestOrthogonalCountsAndOperators(t *testing.T) {
	// 3dw deletes 3 words
	h := newHarness("one two three four five", 0)
	h.feed("3", "d", "w")
	if h.doc.Text != "four five" {
		t.Fatalf("3dw text = %q, want %q", h.doc.Text, "four five")
	}

	// d2w deletes 2 words
	h = newHarness("one two three four", 0)
	h.feed("d", "2", "w")
	if h.doc.Text != "three four" {
		t.Fatalf("d2w text = %q, want %q", h.doc.Text, "three four")
	}

	// 2d2w multiplies count1 * count2 = 4 words!
	h = newHarness("a b c d e", 0)
	h.feed("2", "d", "2", "w")
	if h.doc.Text != "e" {
		t.Fatalf("2d2w text = %q, want %q", h.doc.Text, "e")
	}

	// 2ciw changes 2 word chunks (word + space) -> Insert mode
	h = newHarness("alpha beta gamma", 0)
	h.feed("2", "c", "i", "w")
	if h.eng.Mode() != ModeInsert {
		t.Fatalf("2ciw mode = %s, want insert", h.eng.Mode())
	}
	h.typeSeq("X")
	h.feed("escape")
	if h.doc.Text != "Xbeta gamma" {
		t.Fatalf("2ciw X<Esc> text = %q, want %q", h.doc.Text, "Xbeta gamma")
	}

	// 4x deletes 4 characters
	h = newHarness("abcdef", 1)
	h.feed("4", "x")
	if h.doc.Text != "af" {
		t.Fatalf("4x text = %q, want %q", h.doc.Text, "af")
	}

	// gUiw / guiw / g~iw
	h = newHarness("hello World", 0)
	h.feed("g", "U", "i", "w")
	if h.doc.Text != "HELLO World" {
		t.Fatalf("gUiw text = %q, want %q", h.doc.Text, "HELLO World")
	}
	h.feed("w", "g", "~", "i", "w")
	if h.doc.Text != "HELLO wORLD" {
		t.Fatalf("g~iw text = %q, want %q", h.doc.Text, "HELLO wORLD")
	}
	h.feed("g", "u", "i", "w")
	if h.doc.Text != "HELLO world" {
		t.Fatalf("guiw text = %q, want %q", h.doc.Text, "HELLO world")
	}

	// >>, <<, J, D, C, S, ~, Ctrl+A, Ctrl+X
	h = newHarness("line1\n  line2\n  line3", 0)
	h.feed(">", ">")
	if !strings.HasPrefix(h.doc.Text, "    line1\n") {
		t.Fatalf(">> text = %q", h.doc.Text)
	}
	h.feed("<", "<")
	if !strings.HasPrefix(h.doc.Text, "line1\n") {
		t.Fatalf("<< text = %q", h.doc.Text)
	}
	h.feed("J")
	if h.doc.Text != "line1 line2\n  line3" {
		t.Fatalf("J text = %q", h.doc.Text)
	}

	hn := newHarness("count = 41", 0)
	hn.feed("ctrl+a")
	if hn.doc.Text != "count = 42" {
		t.Fatalf("Ctrl+A text = %q", hn.doc.Text)
	}
	hn.feed("2", "ctrl+x")
	if hn.doc.Text != "count = 40" {
		t.Fatalf("2Ctrl+X text = %q", hn.doc.Text)
	}
}

func TestTextObjects(t *testing.T) {
	// diw, daw
	h := newHarness("foo bar baz", 5)
	h.feed("d", "i", "w")
	if h.doc.Text != "foo  baz" {
		t.Fatalf("diw = %q", h.doc.Text)
	}
	h = newHarness("foo bar baz", 5)
	h.feed("d", "a", "w")
	if h.doc.Text != "foo baz" {
		t.Fatalf("daw = %q", h.doc.Text)
	}

	// ci" (including when caret is before quotes on same line)
	h = newHarness(`msg := "hello world"`, 0)
	h.feed("c", "i", "\"")
	h.typeSeq("hi")
	h.feed("escape")
	if h.doc.Text != `msg := "hi"` {
		t.Fatalf(`ci" = %q`, h.doc.Text)
	}

	// da' and ci`
	h = newHarness("x = 'abc' + `def`", 6)
	h.feed("d", "a", "'")
	if h.doc.Text != "x = + `def`" {
		t.Fatalf("da' = %q", h.doc.Text)
	}

	// ya{ / di( / ci[ / da<
	h = newHarness("fn({one, two})", 5)
	h.feed("y", "a", "{")
	if got := h.eng.Registers().Get("\"").Text; got != "{one, two}" {
		t.Fatalf("ya{ reg = %q, want {one, two}", got)
	}
	h.feed("d", "i", "(")
	if h.doc.Text != "fn()" {
		t.Fatalf("di( = %q, want fn()", h.doc.Text)
	}

	// >ip indents inner paragraph
	h = newHarness("p1a\np1b\n\np2a", 0)
	h.feed(">", "i", "p")
	if h.doc.Text != "    p1a\n    p1b\n\np2a" {
		t.Fatalf(">ip = %q", h.doc.Text)
	}

	// cit / dat HTML/XML tags
	h = newHarness("<div><span>hello</span></div>", 13)
	h.feed("c", "i", "t")
	h.typeSeq("world")
	h.feed("escape")
	if h.doc.Text != "<div><span>world</span></div>" {
		t.Fatalf("cit = %q", h.doc.Text)
	}
	h.feed("d", "a", "t")
	if h.doc.Text != "<div></div>" {
		t.Fatalf("dat = %q", h.doc.Text)
	}
}

func TestDotRepeatAST(t *testing.T) {
	// 1. ciwfoo<Esc> repeated on next word
	h := newHarness("alpha beta gamma", 0)
	h.feed("c", "i", "w")
	h.typeSeq("foo")
	h.feed("escape")
	if h.doc.Text != "foo beta gamma" {
		t.Fatalf("after ciwfoo<Esc>: %q", h.doc.Text)
	}
	h.feed("w", ".")
	if h.doc.Text != "foo foo gamma" {
		t.Fatalf("after w.: %q", h.doc.Text)
	}

	// 2. Host-native Insert mode simulation (Insert typing happens directly in doc.Text, then <Esc> arrives!)
	hn := newHarness("one two three", 0)
	hn.feed("c", "i", "w")
	// Simulate native NSGo editor typing "你好🚀" without sending printable keys to HandleKey
	hn.doc.Text = "你好🚀" + hn.doc.Text[hn.doc.Caret:]
	hn.doc.Caret = len("你好🚀")
	hn.feed("escape")
	if hn.eng.Registers().Get(".").Text != "你好🚀" {
		t.Fatalf(". register = %q, want 你好🚀", hn.eng.Registers().Get(".").Text)
	}
	hn.feed("w", ".")
	if hn.doc.Text != "你好🚀 你好🚀 three" {
		t.Fatalf("dot repeat of native IME insert = %q", hn.doc.Text)
	}

	// 3. 3dd then .
	h = newHarness("1\n2\n3\n4\n5\n6\n7", 0)
	h.feed("3", "d", "d")
	if h.doc.Text != "4\n5\n6\n7" {
		t.Fatalf("3dd = %q", h.doc.Text)
	}
	h.feed(".")
	if h.doc.Text != "7" {
		t.Fatalf("3dd then . = %q", h.doc.Text)
	}

	// 4. >> then .
	h = newHarness("a\nb", 0)
	h.feed(">", ">", "j", ".")
	if h.doc.Text != "    a\n    b" {
		t.Fatalf(">> then j. = %q", h.doc.Text)
	}

	// 5. rx then l.
	h = newHarness("abcd", 0)
	h.feed("r", "x", "l", ".")
	if h.doc.Text != "xxcd" {
		t.Fatalf("rx then l. = %q", h.doc.Text)
	}

	// 6. dw then .
	h = newHarness("one two three", 0)
	h.feed("d", "w", ".")
	if h.doc.Text != "three" {
		t.Fatalf("dw then . = %q", h.doc.Text)
	}
}

func TestVisualAndVisualBlockModes(t *testing.T) {
	// Charwise Visual delete
	h := newHarness("abcdef", 1)
	h.feed("v", "l", "l", "d")
	if h.doc.Text != "aef" || h.eng.Mode() != ModeNormal {
		t.Fatalf("vlld = %q mode=%s", h.doc.Text, h.eng.Mode())
	}

	// Visual Line delete
	h = newHarness("line1\nline2\nline3", 0)
	h.feed("V", "j", "d")
	if h.doc.Text != "line3" {
		t.Fatalf("Vjd = %q", h.doc.Text)
	}

	// Visual Block delete & paste
	h = newHarness("abcd\nefgh\nijkl", 1)
	h.feed("ctrl+v", "j", "j", "l", "d")
	if h.doc.Text != "ad\neh\nil" {
		t.Fatalf("Visual Block delete = %q", h.doc.Text)
	}
	h.doc.Caret = 0
	h.feed("P")
	if h.doc.Text != "bcad\nfgeh\njkil" {
		t.Fatalf("Visual Block paste = %q", h.doc.Text)
	}

	// Visual Block multi-line I insert (`// `)
	h = newHarness("alpha\nbeta\ngamma", 0)
	h.feed("ctrl+v", "2", "j", "I")
	h.typeSeq("// ")
	h.feed("escape")
	if h.doc.Text != "// alpha\n// beta\n// gamma" {
		t.Fatalf("Visual Block I = %q", h.doc.Text)
	}
}

func TestRegistersAndMacros(t *testing.T) {
	// Named register + uppercase append + black-hole register
	h := newHarness("one\ntwo\nthree", 0)
	h.feed("\"", "a", "y", "y")
	h.feed("j", "\"", "A", "y", "y")
	if got := h.eng.Registers().Get("a").Text; got != "one\ntwo\n" {
		t.Fatalf("register a = %q", got)
	}
	h.feed("\"", "_", "d", "d")
	if got := h.eng.Registers().Get("\"").Text; got != "one\ntwo\n" {
		t.Fatalf("black-hole delete should not overwrite unnamed register, got %q", got)
	}

	// Macro recording qa...q, playback @a, @@
	hm := newHarness("foo\nbar\nbaz", 0)
	hm.feed("q", "a", "A")
	hm.typeSeq(";")
	hm.feed("escape", "j", "0", "q")
	if hm.eng.IsRecordingMacro() {
		t.Fatal("expected macro recording stopped")
	}
	hm.feed("@", "a")
	hm.feed("@", "@")
	if hm.doc.Text != "foo;\nbar;\nbaz;" {
		t.Fatalf("macro playback text = %q, want %q", hm.doc.Text, "foo;\nbar;\nbaz;")
	}
}

func TestExCommandsAndSearchAndUnicode(t *testing.T) {
	h := newHarness("alpha\nbeta\nfoo bar foo\ncafé 🚀 end", 0)

	// Ex commands
	res := h.eng.SubmitPrompt(h.doc, ":", "w")
	if res.ExAction == nil || res.ExAction.Kind != ExSave {
		t.Fatalf(":w = %+v", res.ExAction)
	}
	res = h.eng.SubmitPrompt(h.doc, ":", "wq")
	if res.ExAction == nil || res.ExAction.Kind != ExSaveAndClose {
		t.Fatalf(":wq = %+v", res.ExAction)
	}
	res = h.eng.SubmitPrompt(h.doc, ":", "action GotoDeclaration")
	if res.ExAction == nil || res.ExAction.Kind != ExIDEAction || res.ExAction.ActionID != "GotoDeclaration" {
		t.Fatalf(":action = %+v", res.ExAction)
	}
	res = h.eng.SubmitPrompt(h.doc, ":", "4")
	idx := BuildLineIndex(h.doc.Text)
	if idx.LineOf(res.Caret) != 3 {
		t.Fatalf(":4 line = %d, want 3", idx.LineOf(res.Caret))
	}
	h.doc.Caret = res.Caret

	// Search with / and n/N + Unicode/emoji coordinates!
	res = h.eng.SubmitPrompt(h.doc, "/", "🚀")
	if !res.UpdateHighlights || len(res.Highlights) != 1 {
		t.Fatalf("emoji search highlights = %+v", res.Highlights)
	}
	if h.doc.Text[res.Highlights[0].Start:res.Highlights[0].End] != "🚀" {
		t.Fatalf("emoji match slice = %q", h.doc.Text[res.Highlights[0].Start:res.Highlights[0].End])
	}
	// Verify UTF-16 position of emoji (🚀 is a surrogate pair = 2 UTF-16 units)
	rocketEnd := idx.PositionOf(res.Highlights[0].End)
	rocketStart := idx.PositionOf(res.Highlights[0].Start)
	if rocketEnd.Column-rocketStart.Column != 2 {
		t.Fatalf("emoji UTF-16 width = %d, want 2", rocketEnd.Column-rocketStart.Column)
	}

	// Backreference and lookaround Vim regex search (pure Go regexp2)
	hs := newHarness("hello hello world foobar foobaz", 0)
	cs, err := CompileSearch(`\(\w\+\) \1`, false, false)
	if err != nil {
		t.Fatalf("backref compile: %v", err)
	}
	ms, err := cs.FindMatches(hs.doc.Text)
	if err != nil || len(ms) != 1 || hs.doc.Text[ms[0].Start:ms[0].End] != "hello hello" {
		t.Fatalf("backref matches = %+v, err=%v", ms, err)
	}

	cs2, err := CompileSearch(`foo\(bar\)\@=`, false, false)
	if err != nil {
		t.Fatalf("lookaround compile: %v", err)
	}
	ms2, err := cs2.FindMatches(hs.doc.Text)
	if err != nil || len(ms2) != 1 || hs.doc.Text[ms2[0].Start:ms2[0].End] != "foo" || ms2[0].Start != 18 {
		t.Fatalf("lookaround matches = %+v, err=%v", ms2, err)
	}
}

func TestIdeaVimRCMappingsAndClipboard(t *testing.T) {
	home := t.TempDir()
	rcContent := strings.Join([]string{
		"set clipboard=unnamedplus",
		"inoremap jk <Esc>",
		"nnoremap <Space>w :w<CR>",
		"nnoremap H ^",
	}, "\n")
	if err := os.WriteFile(filepath.Join(home, ".ideavimrc"), []byte(rcContent), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	rc := vim.ReadRCFile()
	if rc.Error != "" || rc.MappingCount != 3 || !rc.Clipboard.UnnamedPlus {
		t.Fatalf("ReadRCFile = %+v", rc)
	}

	h := newHarness("   hello", 7)
	h.eng.SetRC(rc)

	// nnoremap H ^
	h.feed("H")
	if h.doc.Caret != 3 {
		t.Fatalf("mapped H caret = %d, want 3", h.doc.Caret)
	}

	// nnoremap <Space>w :w<CR>
	res := h.feed("space", "w")
	if res.ExAction == nil || res.ExAction.Kind != ExSave {
		t.Fatalf("mapped <Space>w ExAction = %+v", res.ExAction)
	}

	// inoremap jk <Esc>
	h.feed("i")
	h.feed("j", "k")
	if h.eng.Mode() != ModeNormal {
		t.Fatalf("inoremap jk <Esc> mode = %s, want normal", h.eng.Mode())
	}

	// Non-matching prefix in insert mode (`ja`) flushes `ja` cleanly!
	h.feed("a")
	h.feed("j", "a")
	if !strings.Contains(h.doc.Text, "ja") {
		t.Fatalf("non-matching prefix flush text = %q", h.doc.Text)
	}
	h.feed("escape")

	// Yank writes to system clipboard because clipboard=unnamedplus
	res = h.feed("y", "y")
	if res.ClipboardWrite == nil || *res.ClipboardWrite == "" {
		t.Fatalf("expected ClipboardWrite with clipboard=unnamedplus, got %+v", res.ClipboardWrite)
	}
}

func TestReplaceModeStarHashReadOnlyAndMoreTextObjects(t *testing.T) {
	// Replace mode `R` + dot repeat
	h := newHarness("abcdef\nghijkl", 1)
	h.feed("R")
	if h.eng.Mode() != ModeReplace {
		t.Fatalf("R mode = %s, want replace", h.eng.Mode())
	}
	h.typeSeq("XY")
	h.feed("escape")
	if h.doc.Text != "aXYdef\nghijkl" || h.eng.Mode() != ModeNormal {
		t.Fatalf("R XY<Esc> text = %q mode=%s", h.doc.Text, h.eng.Mode())
	}
	h.feed("j", "0", ".")
	if h.doc.Text != "aXYdef\nXYijkl" {
		t.Fatalf("R dot repeat = %q", h.doc.Text)
	}

	// * and # word search + n/N
	hs := newHarness("foo bar foo baz foo", 0)
	hs.feed("*")
	if hs.doc.Caret != 8 {
		t.Fatalf("* caret = %d, want 8", hs.doc.Caret)
	}
	hs.feed("n")
	if hs.doc.Caret != 16 {
		t.Fatalf("n caret = %d, want 16", hs.doc.Caret)
	}
	hs.feed("N")
	if hs.doc.Caret != 8 {
		t.Fatalf("N caret = %d, want 8", hs.doc.Caret)
	}
	hs.feed("#")
	if hs.doc.Caret != 0 {
		t.Fatalf("# caret = %d, want 0", hs.doc.Caret)
	}

	// o / O + dot-repeat, D / C / S / X / ~
	ho := newHarness("first\nsecond", 0)
	ho.feed("o")
	ho.typeSeq("mid")
	ho.feed("escape")
	if ho.doc.Text != "first\nmid\nsecond" {
		t.Fatalf("o mid<Esc> = %q", ho.doc.Text)
	}
	ho.feed(".")
	if ho.doc.Text != "first\nmid\nmid\nsecond" {
		t.Fatalf("o dot-repeat = %q", ho.doc.Text)
	}

	// More text objects: iW, i[, i<, ib, iB, ap
	ht := newHarness("foo-bar [1, 2] <tag> (a) {b}", 1)
	ht.feed("d", "i", "W")
	if ht.doc.Text != " [1, 2] <tag> (a) {b}" {
		t.Fatalf("diW = %q", ht.doc.Text)
	}
	ht.doc.Caret = 3
	ht.feed("c", "i", "[")
	ht.typeSeq("9")
	ht.feed("escape")
	if ht.doc.Text != " [9] <tag> (a) {b}" {
		t.Fatalf("ci[ = %q", ht.doc.Text)
	}
	ht.doc.Caret = 7
	ht.feed("d", "i", "<")
	if ht.doc.Text != " [9] <> (a) {b}" {
		t.Fatalf("di< = %q", ht.doc.Text)
	}

	// ReadOnly guard: motions & yank work, delete is blocked
	hr := newHarness("readonly text", 0)
	hr.doc.ReadOnly = true
	hr.feed("w", "y", "i", "w")
	if got := hr.eng.Registers().Get("\"").Text; got != "text" {
		t.Fatalf("readonly yiw = %q, want text", got)
	}
	hr.feed("d", "d")
	if hr.doc.Text != "readonly text" {
		t.Fatalf("readonly dd modified text: %q", hr.doc.Text)
	}
}
