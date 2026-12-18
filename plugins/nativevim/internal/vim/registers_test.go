package vim

import (
	"fmt"
	"testing"
)

func TestRegistersUnnamedYanksAndDeleteHistory(t *testing.T) {
	var registers Registers
	yank := Register{Text: "alpha", Linewise: true}
	registers.Push("", Yank, yank)
	yank.Text += "\n"
	if got := registers.Get("0"); got != yank || registers.Get("") != yank {
		t.Fatalf("yank registers = %#v, %#v, want %#v", got, registers.Get(""), yank)
	}
	registers.Push("", Delete, Register{Text: "x"})
	if got := registers.Get("-"); got.Text != "x" || registers.Get("0") != yank || registers.Get("1").Text != "" {
		t.Fatalf("small delete registers = %#v", registers)
	}
	for i := 1; i <= 11; i++ {
		registers.Push("", Delete, Register{Text: fmt.Sprint(i), Linewise: true})
	}
	for i := 1; i <= 9; i++ {
		if got, want := registers.Get(fmt.Sprint(i)), fmt.Sprintf("%d\n", 12-i); got.Text != want || !got.Linewise {
			t.Errorf("register %d = %#v, want %q linewise", i, got, want)
		}
	}
	if registers.Get("0") != yank || registers.Get("-").Text != "x" {
		t.Fatal("line deletes overwrote the yank or small-delete register")
	}
	registers.Push("", Change, Register{Text: "word"})
	if registers.Get("-").Text != "word" || registers.Get("").Text != "word" {
		t.Fatal("change did not update the unnamed and small-delete registers")
	}
}

func TestRegistersNamedAppendAndBlackHole(t *testing.T) {
	var registers Registers
	registers.Push("", Yank, Register{Text: "original"})
	registers.Push("a", Yank, Register{Text: "first"})
	registers.Push("A", Yank, Register{Text: "second"})
	if got := registers.Get("a"); got.Text != "firstsecond" || got != registers.Get("A") || got != registers.Get("") {
		t.Fatalf("named append = %#v", got)
	}
	registers.Push("A", Yank, Register{Text: "third", Linewise: true})
	if got := registers.Get("a"); got.Text != "firstsecond\nthird\n" || !got.Linewise {
		t.Fatalf("linewise append = %#v", got)
	}
	previous := registers.Get("")
	registers.Push("_", Delete, Register{Text: "discard", Linewise: true})
	if registers.Get("") != previous || registers.Get("0").Text != "original" || registers.Get("1").Text != "" || registers.Get("_") != (Register{}) {
		t.Fatalf("black-hole or named write altered automatic registers = %#v", registers)
	}
	registers.Push("\"", Yank, Register{Text: "explicit"})
	if registers.Get("").Text != "explicit" || registers.Get("0").Text != "original" {
		t.Fatal("explicit unnamed register changed the automatic yank register")
	}
}

func TestRegistersSelectionShapesAndClipboardCache(t *testing.T) {
	var registers Registers
	block := Register{Text: "bc\nfg", Blockwise: true}
	registers.Push("b", Yank, block)
	unnamed := Register{Text: block.Text}
	if registers.Get("b") != block || registers.Get("") != unnamed {
		t.Fatal("explicit block write did not retain the reference register shapes")
	}
	registers.Set("+", Register{Text: "external\n", Linewise: true})
	if registers.Get("+").Text != "external\n" || registers.Get("") != unnamed {
		t.Fatal("clipboard read changed the unnamed register")
	}
	for _, name := range []string{"", "ab", "😀", "%"} {
		if ValidRegister(name) {
			t.Errorf("invalid register %q accepted", name)
		}
		if registers.Get(name) != unnamed {
			t.Errorf("invalid register %q did not resolve to unnamed", name)
		}
	}
	registers.Set("*", Register{Text: "primary"})
	if got := registers.Get("*"); got.Text != "primary" || registers.Get("") != unnamed {
		t.Fatalf("clipboard selection register = %#v, unnamed = %#v", got, registers.Get(""))
	}
}
