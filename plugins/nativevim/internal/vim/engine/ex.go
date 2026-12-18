package engine

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseExCommand parses a Vim Ex command line (without leading ':').
func ParseExCommand(raw string) ExAction {
	cmd := strings.TrimSpace(raw)
	if cmd == "" {
		return ExAction{}
	}
	// Pure line number jump: :<n>
	if n, err := strconv.Atoi(cmd); err == nil && n > 0 {
		return ExAction{Kind: ExGotoLine, Line: n}
	}
	if cmd == "$" {
		return ExAction{Kind: ExGotoLine, Line: 1<<30 - 1}
	}

	fields := strings.Fields(cmd)
	name := strings.TrimSuffix(fields[0], "!")
	switch name {
	case "w", "write":
		return ExAction{Kind: ExSave}
	case "wa", "wall":
		return ExAction{Kind: ExSaveAll}
	case "q", "quit":
		return ExAction{Kind: ExClose}
	case "qa", "qall":
		return ExAction{Kind: ExCloseAll}
	case "wq", "x", "xit":
		return ExAction{Kind: ExSaveAndClose}
	case "noh", "nohlsearch":
		return ExAction{Kind: ExNoHLSearch}
	case "action":
		if len(fields) < 2 {
			return ExAction{Kind: ExError, Error: "action requires an action ID"}
		}
		return ExAction{Kind: ExIDEAction, ActionID: fields[1]}
	case "set":
		if len(fields) < 2 {
			return ExAction{Kind: ExError, Error: "set requires an option"}
		}
		return ExAction{Kind: ExSetOption, ActionID: strings.Join(fields[1:], " ")}
	default:
		return ExAction{Kind: ExError, Error: fmt.Sprintf("Not an editor command: %s", cmd)}
	}
}
