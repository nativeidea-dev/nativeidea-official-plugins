package vim

import (
	"slices"
	"strings"
)

type Handler string

const (
	HandlerVim Handler = "vim"
	HandlerIDE Handler = "ide"
)

type Settings struct {
	Enabled  bool               `json:"enabled"`
	Handlers map[string]Handler `json:"handlers"`
}

type Conflict struct {
	Stroke             string
	Description        string
	Default            Handler
	HiddenFromSettings bool
}

var Conflicts = []Conflict{
	{Stroke: "Escape", Description: "Exit to Normal mode", Default: HandlerIDE},
	{Stroke: "Ctrl+[", Description: "Exit to Normal mode", Default: HandlerVim},
	{Stroke: "Ctrl+A", Description: "Increment number", Default: HandlerVim},
	{Stroke: "Ctrl+B", Description: "Page up", Default: HandlerVim},
	{Stroke: "Ctrl+C", Description: "Exit to Normal mode or copy a Visual selection", Default: HandlerIDE},
	{Stroke: "Ctrl+D", Description: "Scroll half a page down or unindent", Default: HandlerVim},
	{Stroke: "Ctrl+E", Description: "Scroll one line down", Default: HandlerVim},
	{Stroke: "Ctrl+F", Description: "Page down", Default: HandlerVim},
	{Stroke: "Ctrl+I", Description: "Jump forward", Default: HandlerVim},
	{Stroke: "Ctrl+K", Description: "Enter a digraph in Insert mode", Default: HandlerVim},
	{Stroke: "Ctrl+N", Description: "Move to the next line", Default: HandlerIDE},
	{Stroke: "Ctrl+O", Description: "Jump back or run one Normal command", Default: HandlerVim},
	{Stroke: "Ctrl+P", Description: "Move to the previous line", Default: HandlerIDE},
	{Stroke: "Ctrl+Q", Description: "Enter Visual block mode", Default: HandlerIDE},
	{Stroke: "Ctrl+R", Description: "Redo or insert a register", Default: HandlerVim},
	{Stroke: "Ctrl+T", Description: "Indent", Default: HandlerIDE},
	{Stroke: "Ctrl+U", Description: "Scroll half a page up or delete to line start", Default: HandlerVim},
	{Stroke: "Ctrl+V", Description: "Enter Visual block mode or paste in Insert mode", Default: HandlerVim},
	{Stroke: "Ctrl+W", Description: "Delete the word before the caret", Default: HandlerVim},
	{Stroke: "Ctrl+X", Description: "Decrement number", Default: HandlerVim, HiddenFromSettings: true},
	{Stroke: "Ctrl+Y", Description: "Scroll one line up", Default: HandlerVim, HiddenFromSettings: true},
}

func DefaultSettings() Settings {
	return Settings{Handlers: map[string]Handler{}}
}

func NormalizeSettings(settings Settings) Settings {
	clean := Settings{Enabled: settings.Enabled, Handlers: make(map[string]Handler)}
	for key, handler := range settings.Handlers {
		stroke := NormalizeStroke(key)
		if _, ok := conflictByStroke[stroke]; !ok {
			continue
		}
		if handler != HandlerIDE && handler != HandlerVim {
			continue
		}
		clean.Handlers[stroke] = handler
	}
	return clean
}

func CloneSettings(settings Settings) Settings {
	copy := NormalizeSettings(settings)
	handlers := make(map[string]Handler, len(copy.Handlers))
	for stroke, handler := range copy.Handlers {
		handlers[stroke] = handler
	}
	copy.Handlers = handlers
	return copy
}

func EqualSettings(a, b Settings) bool {
	a, b = NormalizeSettings(a), NormalizeSettings(b)
	if a.Enabled != b.Enabled || len(a.Handlers) != len(b.Handlers) {
		return false
	}
	for stroke, handler := range a.Handlers {
		if b.Handlers[stroke] != handler {
			return false
		}
	}
	return true
}

func HandlerFor(settings Settings, stroke string) Handler {
	settings = NormalizeSettings(settings)
	stroke = NormalizeStroke(stroke)
	if handler, ok := settings.Handlers[stroke]; ok {
		return handler
	}
	if conflict, ok := conflictByStroke[stroke]; ok {
		return conflict.Default
	}
	return ""
}

func NormalizeStroke(stroke string) string {
	parts := splitStroke(stroke)
	if len(parts) < 2 {
		if len(parts) == 1 && (parts[0] == "esc" || parts[0] == "escape") {
			return "escape"
		}
		if len(parts) == 0 {
			return ""
		}
		return parts[0]
	}
	modifiers := make([]string, 0, len(parts)-1)
	key := parts[len(parts)-1]
	for _, modifier := range parts[:len(parts)-1] {
		switch modifier {
		case "control", "ctrl", "ctl":
			modifier = "ctrl"
		case "command", "cmd", "meta", "super", "mod":
			modifier = "mod"
		case "option", "alt":
			modifier = "alt"
		case "shift":
			modifier = "shift"
		}
		if !slices.Contains(modifiers, modifier) {
			modifiers = append(modifiers, modifier)
		}
	}
	slices.Sort(modifiers)
	if key == "esc" {
		key = "escape"
	}
	return strings.Join(append(modifiers, key), "+")
}

func splitStroke(stroke string) []string {
	parts := make([]string, 0, strings.Count(stroke, "+")+1)
	for _, part := range strings.Split(stroke, "+") {
		part = lowerASCII(part)
		if part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func lowerASCII(value string) string {
	data := []byte(value)
	for i, char := range data {
		if char >= 'A' && char <= 'Z' {
			data[i] = char + ('a' - 'A')
		}
	}
	return string(data)
}

var conflictByStroke = func() map[string]Conflict {
	conflicts := make(map[string]Conflict, len(Conflicts))
	for _, conflict := range Conflicts {
		conflicts[NormalizeStroke(conflict.Stroke)] = conflict
	}
	return conflicts
}()
