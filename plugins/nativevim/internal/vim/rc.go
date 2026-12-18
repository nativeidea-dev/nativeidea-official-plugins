package vim

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxRCFileSize = 1 << 20

type IgnoredLine struct {
	Number int
	Text   string
	Reason string
}

type MappingMode string

const (
	MappingAll    MappingMode = "all"
	MappingNormal MappingMode = "normal"
	MappingVisual MappingMode = "visual"
	MappingInsert MappingMode = "insert"
)

type Mapping struct {
	Mode      MappingMode
	LHS       string
	RHS       []string
	Recursive bool
	Line      int
}

type ClipboardOptions struct {
	Unnamed     bool
	UnnamedPlus bool
}

func (o ClipboardOptions) UsesUnnamedRegister() bool {
	return o.Unnamed || o.UnnamedPlus
}

type RCStatus struct {
	Path         string
	MappingCount int
	Mappings     []Mapping
	Clipboard    ClipboardOptions
	Ignored      []IgnoredLine
	Loaded       bool
	Error        string
}

func EqualRCStatus(a, b RCStatus) bool {
	return a.Path == b.Path && a.MappingCount == b.MappingCount && a.Clipboard == b.Clipboard &&
		a.Loaded == b.Loaded && a.Error == b.Error && slices.Equal(a.Ignored, b.Ignored) &&
		slices.EqualFunc(a.Mappings, b.Mappings, equalMapping)
}

func equalMapping(a, b Mapping) bool {
	return a.Mode == b.Mode && a.LHS == b.LHS && a.Recursive == b.Recursive && a.Line == b.Line && slices.Equal(a.RHS, b.RHS)
}

func (m Mapping) Applies(mode string) bool {
	switch m.Mode {
	case MappingAll:
		return mode == "normal" || strings.HasPrefix(mode, "visual") || mode == "insert"
	case MappingNormal:
		return mode == "normal"
	case MappingVisual:
		return strings.HasPrefix(mode, "visual")
	case MappingInsert:
		return mode == "insert"
	default:
		return false
	}
}

func ReadRCFile() RCStatus {
	home, err := os.UserHomeDir()
	if err != nil {
		return RCStatus{Loaded: true, Error: err.Error()}
	}
	return readRCFile(home)
}

func readRCFile(home string) RCStatus {
	for _, name := range []string{".nativeideavimrc", ".ideavimrc"} {
		path := filepath.Join(home, name)
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return RCStatus{Path: path, Loaded: true, Error: err.Error()}
		}
		if !info.Mode().IsRegular() {
			return RCStatus{Path: path, Loaded: true, Error: "configuration is not a regular file"}
		}
		file, err := os.Open(path)
		if err != nil {
			return RCStatus{Path: path, Loaded: true, Error: err.Error()}
		}
		status := readRCStatus(file)
		_ = file.Close()
		status.Path = path
		status.Loaded = true
		return status
	}
	return RCStatus{Loaded: true}
}

func readRCStatus(file *os.File) RCStatus {
	info, err := file.Stat()
	if err != nil {
		return RCStatus{Error: err.Error()}
	}
	if !info.Mode().IsRegular() {
		return RCStatus{Error: "configuration is not a regular file"}
	}
	data, err := io.ReadAll(io.LimitReader(file, maxRCFileSize+1))
	if err != nil {
		return RCStatus{Error: err.Error()}
	}
	if len(data) > maxRCFileSize {
		return RCStatus{Error: "configuration exceeds the 1 MiB size limit"}
	}

	status := RCStatus{}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 4096), maxRCFileSize)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(stripRCComment(scanner.Text()))
		if text == "" || strings.HasPrefix(text, "\"") {
			continue
		}
		fields := strings.Fields(text)
		if len(fields) == 0 {
			continue
		}
		command := strings.ToLower(strings.TrimPrefix(fields[0], ":"))
		switch {
		case isMappingCommand(command):
			mapping, reason := parseMappingLine(command, fields, line)
			if reason != "" {
				status.Ignored = append(status.Ignored, IgnoredLine{Number: line, Text: text, Reason: reason})
				continue
			}
			status.Mappings = append(status.Mappings, mapping)
			status.MappingCount++
		case command == "set":
			var supported bool
			status.Clipboard, supported = parseClipboardOptions(status.Clipboard, fields[1:])
			if !supported {
				status.Ignored = append(status.Ignored, IgnoredLine{Number: line, Text: text, Reason: "unsupported"})
			}
		default:
			reason := "unsupported"
			if command == "source" || command == "so" {
				reason = "source-not-read"
			}
			status.Ignored = append(status.Ignored, IgnoredLine{Number: line, Text: text, Reason: reason})
		}
	}
	if err := scanner.Err(); err != nil {
		status.Error = fmt.Sprint(err)
	}
	return status
}

func isMappingCommand(command string) bool {
	switch command {
	case "map", "noremap", "nmap", "nnoremap", "vmap", "vnoremap", "xmap", "xnoremap", "imap", "inoremap", "omap", "onoremap":
		return true
	default:
		return false
	}
}

func parseMappingLine(command string, fields []string, line int) (Mapping, string) {
	if len(fields) < 3 {
		return Mapping{}, "mapping-syntax"
	}
	mode, recursive, supported := mappingCommandMode(command)
	if !supported {
		return Mapping{}, "mapping-unsupported"
	}
	lhsKeys, ok := parseMappingKeys(fields[1])
	if !ok || len(lhsKeys) == 0 {
		return Mapping{}, "mapping-unsupported"
	}
	rhs, ok := parseMappingKeys(strings.Join(fields[2:], " "))
	if !ok {
		return Mapping{}, "mapping-unsupported"
	}
	return Mapping{Mode: mode, LHS: strings.Join(lhsKeys, " "), RHS: rhs, Recursive: recursive, Line: line}, ""
}

func mappingCommandMode(command string) (MappingMode, bool, bool) {
	switch command {
	case "map":
		return MappingAll, true, true
	case "noremap":
		return MappingAll, false, true
	case "nmap":
		return MappingNormal, true, true
	case "nnoremap":
		return MappingNormal, false, true
	case "vmap", "xmap":
		return MappingVisual, true, true
	case "vnoremap", "xnoremap":
		return MappingVisual, false, true
	case "imap":
		return MappingInsert, true, true
	case "inoremap":
		return MappingInsert, false, true
	default:
		return "", false, false
	}
}

func normalizeMappingKey(token string) (string, bool) {
	if utf8.RuneCountInString(token) == 1 {
		char, _ := utf8.DecodeRuneInString(token)
		if char >= 0x21 && char <= 0x7e {
			return token, true
		}
	}
	if len(token) < 3 || token[0] != '<' || token[len(token)-1] != '>' {
		return "", false
	}
	return normalizeMappingNotation(token[1 : len(token)-1])
}

func parseMappingKeys(text string) ([]string, bool) {
	var keys []string
	for i := 0; i < len(text); {
		if text[i] == '<' {
			end := strings.IndexByte(text[i+1:], '>')
			if end < 0 {
				return nil, false
			}
			end += i + 1
			key, ok := normalizeMappingNotation(text[i+1 : end])
			if !ok {
				return nil, false
			}
			keys = append(keys, key)
			i = end + 1
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == utf8.RuneError && size == 1 {
			return nil, false
		}
		keys = append(keys, string(r))
		i += size
	}
	return keys, true
}

func normalizeMappingNotation(notation string) (string, bool) {
	name := strings.ToLower(notation)
	if strings.HasPrefix(name, "c-") && len(name) > 2 {
		key := name[2:]
		if isMappingKeyName(key) || utf8.RuneCountInString(key) == 1 {
			return "ctrl+" + key, true
		}
	}
	if strings.HasPrefix(name, "s-") && len(name) > 2 {
		key := name[2:]
		if utf8.RuneCountInString(key) == 1 {
			character, _ := utf8.DecodeRuneInString(key)
			if shifted, ok := vimShiftedRune(character); ok {
				return shifted, true
			}
			return strings.ToUpper(key), true
		}
		if isMappingKeyName(key) {
			return "shift+" + key, true
		}
	}
	switch name {
	case "esc", "escape":
		return "escape", true
	case "space":
		return " ", true
	case "cr", "enter", "return":
		return "enter", true
	case "tab":
		return "tab", true
	case "bs", "backspace":
		return "backspace", true
	case "del", "delete":
		return "delete", true
	case "left", "right", "up", "down":
		return name, true
	case "lt":
		return "<", true
	case "bar":
		return "|", true
	case "bslash":
		return "\\", true
	}
	return "", false
}

func isMappingKeyName(name string) bool {
	switch name {
	case "esc", "escape", "space", "cr", "enter", "return", "tab", "bs", "backspace", "del", "delete", "left", "right", "up", "down":
		return true
	default:
		return false
	}
}

func vimShiftedRune(character rune) (string, bool) {
	shifted := map[rune]rune{
		'1': '!', '2': '@', '3': '#', '4': '$', '5': '%', '6': '^', '7': '&', '8': '*', '9': '(', '0': ')',
		'-': '_', '=': '+', '[': '{', ']': '}', '\\': '|', ';': ':', '\'': '"', ',': '<', '.': '>', '/': '?', '`': '~',
	}
	value, ok := shifted[character]
	if !ok {
		return "", false
	}
	return string(value), true
}

func stripRCComment(line string) string {
	for i := 0; i < len(line); i++ {
		if line[i] != '"' || i > 0 && line[i-1] != ' ' && line[i-1] != '\t' {
			continue
		}
		if i > 0 && line[i-1] == '\\' {
			continue
		}
		return line[:i]
	}
	return line
}

func parseClipboardOptions(current ClipboardOptions, fields []string) (ClipboardOptions, bool) {
	if len(fields) == 0 {
		return current, false
	}
	options := current
	supported := true
	for _, field := range fields {
		if field == "clipboard&" {
			options = ClipboardOptions{}
			continue
		}
		operator := ""
		name, value := "", ""
		for _, candidate := range []string{"+=", "-=", "="} {
			if before, after, ok := strings.Cut(field, candidate); ok {
				name, value, operator = before, after, candidate
				break
			}
		}
		if name != "clipboard" || operator == "" {
			supported = false
			continue
		}
		values := strings.Split(value, ",")
		if operator == "=" {
			options = ClipboardOptions{}
		}
		for _, item := range values {
			var target *bool
			switch item {
			case "unnamed":
				target = &options.Unnamed
			case "unnamedplus":
				target = &options.UnnamedPlus
			default:
				supported = false
				continue
			}
			*target = operator != "-="
		}
	}
	return options, supported
}
