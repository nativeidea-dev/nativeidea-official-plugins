package vim

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadRCFileParsesMappingsAndClipboardOptions(t *testing.T) {
	home := t.TempDir()
	nativeIdeaPath := filepath.Join(home, ".nativeideavimrc")
	ideaPath := filepath.Join(home, ".ideavimrc")
	configuration := `" comment
nnoremap x h
vmap X y
inoremap <C-j> <Esc>
nnoremap <C-[> <C-a> " ctrl chord mapping
set clipboard=unnamed
set clipboard+=unnamedplus
set number
nnoremap <leader>x :bnext<CR>
source ~/.vimrc
map x
`
	if err := os.WriteFile(nativeIdeaPath, []byte(configuration), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ideaPath, []byte("set ignorecase\n"), 0600); err != nil {
		t.Fatal(err)
	}

	status := readRCFile(home)
	if !status.Loaded || status.Path != nativeIdeaPath || status.MappingCount != 4 || len(status.Mappings) != 4 {
		t.Fatalf("configuration status = %#v", status)
	}
	if !equalMapping(status.Mappings[0], Mapping{Mode: MappingNormal, LHS: "x", RHS: []string{"h"}, Recursive: false, Line: 2}) ||
		status.Mappings[1].Mode != MappingVisual || status.Mappings[1].LHS != "X" || status.Mappings[1].RHS[0] != "y" ||
		status.Mappings[2].Mode != MappingInsert || status.Mappings[2].LHS != "ctrl+j" || status.Mappings[2].RHS[0] != "escape" ||
		status.Mappings[3].LHS != "ctrl+[" || status.Mappings[3].RHS[0] != "ctrl+a" {
		t.Fatalf("parsed mappings = %#v", status.Mappings)
	}
	if status.Clipboard != (ClipboardOptions{Unnamed: true, UnnamedPlus: true}) {
		t.Fatalf("clipboard options = %#v", status.Clipboard)
	}
	if len(status.Ignored) != 4 {
		t.Fatalf("ignored lines = %#v, want four unsupported lines", status.Ignored)
	}
	if status.Ignored[0].Number != 8 || status.Ignored[0].Reason != "unsupported" {
		t.Fatalf("unsupported option status = %#v", status.Ignored[0])
	}
	if status.Ignored[1].Number != 9 || status.Ignored[1].Reason != "mapping-unsupported" {
		t.Fatalf("unsupported mapping status = %#v", status.Ignored[1])
	}
	if status.Ignored[2].Reason != "source-not-read" || status.Ignored[3].Reason != "mapping-syntax" {
		t.Fatalf("unsupported configuration lines = %#v", status.Ignored[2:])
	}
}

func TestClipboardOptionAssignmentAndReset(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "vimrc")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString("set clipboard=unnamedplus\nset clipboard+=unnamed\nset clipboard-=unnamedplus\nset clipboard&\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	status := readRCStatus(file)
	if status.Clipboard != (ClipboardOptions{}) {
		t.Fatalf("clipboard reset = %#v, want no unnamed clipboard options", status.Clipboard)
	}
}

func TestParseMappingModesAndSpecialKeys(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "vimrc")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	configuration := "map a b\nvnoremap <S-a> <C-[>\ninoremap <C-j> <Esc>\nnnoremap <leader>x h\n"
	if _, err := file.WriteString(configuration); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	status := readRCStatus(file)
	if status.MappingCount != 3 || len(status.Mappings) != 3 {
		t.Fatalf("mappings = %#v, ignored = %#v", status.Mappings, status.Ignored)
	}
	want := []Mapping{
		{Mode: MappingAll, LHS: "a", RHS: []string{"b"}, Recursive: true, Line: 1},
		{Mode: MappingVisual, LHS: "A", RHS: []string{"ctrl+["}, Recursive: false, Line: 2},
		{Mode: MappingInsert, LHS: "ctrl+j", RHS: []string{"escape"}, Recursive: false, Line: 3},
	}
	if !slices.EqualFunc(status.Mappings, want, equalMapping) {
		t.Fatalf("parsed mappings = %#v, want %#v", status.Mappings, want)
	}
	if len(status.Ignored) != 1 || status.Ignored[0].Number != 4 || status.Ignored[0].Reason != "mapping-unsupported" {
		t.Fatalf("multi-key mapping status = %#v", status.Ignored)
	}
	if !status.Mappings[0].Applies("normal") || !status.Mappings[0].Applies("visual-block") || !status.Mappings[0].Applies("insert") ||
		status.Mappings[1].Applies("normal") || !status.Mappings[1].Applies("visual-line") || status.Mappings[2].Applies("normal") || !status.Mappings[2].Applies("insert") {
		t.Fatal("mapping modes did not match their expected editor modes")
	}
}

func TestReadRCFileMissingAndOversized(t *testing.T) {
	missing := readRCFile(t.TempDir())
	if !missing.Loaded || missing.Path != "" || missing.Error != "" {
		t.Fatalf("missing configuration status = %#v", missing)
	}

	home := t.TempDir()
	path := filepath.Join(home, ".ideavimrc")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", maxRCFileSize+1)), 0600); err != nil {
		t.Fatal(err)
	}
	status := readRCFile(home)
	if !status.Loaded || status.Path != path || !strings.Contains(status.Error, "1 MiB") {
		t.Fatalf("oversized configuration status = %#v", status)
	}
}

func TestEqualRCStatus(t *testing.T) {
	first := RCStatus{
		Path:         "/home/user/.ideavimrc",
		MappingCount: 1,
		Mappings:     []Mapping{{Mode: MappingNormal, LHS: "x", RHS: []string{"y"}, Line: 2}},
		Clipboard:    ClipboardOptions{UnnamedPlus: true},
		Ignored:      []IgnoredLine{{Number: 3, Text: "source ~/.vimrc", Reason: "source-not-read"}},
		Loaded:       true,
	}
	second := first
	second.Ignored = append([]IgnoredLine(nil), first.Ignored...)
	if !EqualRCStatus(first, second) {
		t.Fatal("equal configuration status values compared unequal")
	}
	second.Ignored[0].Text = "source ~/.other-vimrc"
	if EqualRCStatus(first, second) {
		t.Fatal("different ignored configuration lines compared equal")
	}
	second = first
	second.Mappings = slices.Clone(first.Mappings)
	second.Mappings[0].RHS = []string{"z"}
	if EqualRCStatus(first, second) {
		t.Fatal("different mappings compared equal")
	}
}
