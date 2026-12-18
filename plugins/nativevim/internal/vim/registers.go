package vim

import "strings"

// Register retains the selection shape independently of its text.
type Register struct {
	Text      string
	Linewise  bool
	Blockwise bool
}

type RegisterOperation string

const (
	Yank   RegisterOperation = "yank"
	Delete RegisterOperation = "delete"
	Change RegisterOperation = "change"
)

// Registers belongs to an editor window and is shared by its documents.
// Its zero value is ready to use. Contents live only for the current session.
type Registers struct {
	values map[string]Register
}

func ValidRegister(name string) bool {
	if len(name) != 1 {
		return false
	}
	c := name[0]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-\".:_/*+", rune(c))
}

func (r *Registers) Get(name string) Register {
	if name == "_" {
		return Register{}
	}
	if !ValidRegister(name) {
		name = "\""
	}
	return r.values[strings.ToLower(name)]
}

// Set refreshes a register without changing the unnamed or numbered registers.
func (r *Registers) Set(name string, value Register) {
	if !ValidRegister(name) || name == "_" {
		return
	}
	if r.values == nil {
		r.values = make(map[string]Register)
	}
	r.values[strings.ToLower(name)] = value
}

func (r *Registers) Push(name string, operation RegisterOperation, value Register) {
	if name == "_" {
		return
	}
	if value.Linewise && !strings.HasSuffix(value.Text, "\n") {
		value.Text += "\n"
	}
	if !ValidRegister(name) {
		switch operation {
		case Yank:
			r.Set("0", value)
		case Delete, Change:
			numbered := Register{Text: value.Text, Linewise: value.Linewise}
			if strings.Contains(value.Text, "\n") {
				for i := byte('9'); i >= '2'; i-- {
					r.Set(string(i), r.Get(string(i-1)))
				}
				r.Set("1", numbered)
			} else {
				r.Set("-", numbered)
			}
		}
		r.Set("\"", value)
		return
	}
	linewise := value.Linewise
	if name[0] >= 'A' && name[0] <= 'Z' {
		previous := r.Get(name)
		if value.Linewise && !previous.Linewise {
			previous.Text += "\n"
		}
		previous.Text += value.Text
		previous.Linewise = previous.Linewise || value.Linewise
		value = previous
	}
	r.Set(name, value)
	// The reference engine copies explicitly selected registers into unnamed
	// using the current operation's line shape and clears its block shape.
	r.Set("\"", Register{Text: value.Text, Linewise: linewise})
}
