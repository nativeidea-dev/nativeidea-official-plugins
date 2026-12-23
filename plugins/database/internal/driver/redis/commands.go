package redis

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// RedactedPlaceholder replaces sensitive credential arguments in logs, history, and statements.
const RedactedPlaceholder = "[REDACTED]"

// CommandClassification describes safety properties of a tokenized Redis command.
type CommandClassification struct {
	Command                  string
	IsReadOnly               bool
	IsDestructive            bool
	DestructiveReason        string
	RequiresProdConfirmation bool
	ProdWarningReason        string
}

// singleWordReadOnlyCommands is the strict fail-closed allowlist of single-keyword
// Redis commands that cannot mutate server state or data.
var singleWordReadOnlyCommands = map[string]struct{}{
	"GET":              {},
	"MGET":             {},
	"HGET":             {},
	"HMGET":            {},
	"HGETALL":          {},
	"HKEYS":            {},
	"HVALS":            {},
	"HEXISTS":          {},
	"HLEN":             {},
	"HSCAN":            {},
	"HSTRLEN":          {},
	"LRANGE":           {},
	"LINDEX":           {},
	"LLEN":             {},
	"LPOS":             {},
	"SMEMBERS":         {},
	"SISMEMBER":        {},
	"SMISMEMBER":       {},
	"SCARD":            {},
	"SSCAN":            {},
	"SRANDMEMBER":      {},
	"ZRANGE":           {},
	"ZREVRANGE":        {},
	"ZRANGEBYSCORE":    {},
	"ZREVRANGEBYSCORE": {},
	"ZRANGEBYLEX":      {},
	"ZSCORE":           {},
	"ZRANK":            {},
	"ZREVRANK":         {},
	"ZCARD":            {},
	"ZCOUNT":           {},
	"ZLEXCOUNT":        {},
	"ZSCAN":            {},
	"XRANGE":           {},
	"XREVRANGE":        {},
	"XLEN":             {},
	"SCAN":             {},
	"KEYS":             {},
	"TYPE":             {},
	"TTL":              {},
	"PTTL":             {},
	"EXPIRETIME":       {},
	"PEXPIRETIME":      {},
	"STRLEN":           {},
	"GETRANGE":         {},
	"GETBIT":           {},
	"BITCOUNT":         {},
	"BITPOS":           {},
	"DBSIZE":           {},
	"INFO":             {},
	"PING":             {},
	"ECHO":             {},
	"EXISTS":           {},
	"TIME":             {},
	"SELECT":           {},
	"HELLO":            {},
	"ROLE":             {},
	"LASTSAVE":         {},
}

// twoWordReadOnlyCommands is the strict fail-closed allowlist of two-keyword
// Redis subcommands that cannot mutate server state or data.
// NOTE: CONFIG GET is intentionally excluded (least privilege: prevents reading requirepass/masterauth).
var twoWordReadOnlyCommands = map[string]struct{}{
	"MEMORY USAGE":        {},
	"MEMORY STATS":        {},
	"MEMORY DOCTOR":       {},
	"MEMORY MALLOC-STATS": {},
	"OBJECT ENCODING":     {},
	"OBJECT FREQ":         {},
	"OBJECT IDLETIME":     {},
	"OBJECT REFCOUNT":     {},
	"OBJECT HELP":         {},
	"CLIENT ID":           {},
	"CLIENT INFO":         {},
	"CLIENT LIST":         {},
	"CLIENT GETNAME":      {},
	"XINFO STREAM":        {},
	"XINFO GROUPS":        {},
	"XINFO CONSUMERS":     {},
	"CLUSTER INFO":        {},
	"CLUSTER NODES":       {},
	"CLUSTER SLOTS":       {},
}

// destructiveSingleCommands lists single-keyword destructive Redis commands requiring confirmation.
var destructiveSingleCommands = map[string]string{
	"FLUSHDB":  "FLUSHDB deletes all keys in the selected database",
	"FLUSHALL": "FLUSHALL deletes all keys in every Redis database",
	"SHUTDOWN": "SHUTDOWN stops the Redis server",
	"DEL":      "DEL deletes one or more keys",
	"UNLINK":   "UNLINK asynchronously deletes one or more keys",
	"RENAME":   "RENAME overwrites the destination key if it already exists",
	"SWAPDB":   "SWAPDB swaps two Redis databases",
	"MIGRATE":  "MIGRATE moves or removes keys across Redis instances",
	"RESTORE":  "RESTORE overwrites or creates a key from serialized dump data",
}

// destructiveTwoWordCommands lists two-keyword destructive Redis commands requiring confirmation.
var destructiveTwoWordCommands = map[string]string{
	"CONFIG SET":     "CONFIG SET modifies live Redis server configuration",
	"CONFIG REWRITE": "CONFIG REWRITE persists live Redis server configuration changes to disk",
	"SCRIPT FLUSH":   "SCRIPT FLUSH clears the Redis Lua script cache",
	"FUNCTION FLUSH": "FUNCTION FLUSH deletes all loaded Redis Functions libraries",
	"ACL DELUSER":    "ACL DELUSER deletes one or more Redis ACL users",
}

// sessionMutatingSingleCommands lists commands that alter per-connection session state
// and therefore MUST NOT be executed on a shared pooled connection.
var sessionMutatingSingleCommands = map[string]struct{}{
	"SELECT":     {},
	"AUTH":       {},
	"HELLO":      {},
	"MULTI":      {},
	"EXEC":       {},
	"DISCARD":    {},
	"WATCH":      {},
	"UNWATCH":    {},
	"READONLY":   {},
	"READWRITE":  {},
	"RESET":      {},
	"QUIT":       {},
	"SUBSCRIBE":  {},
	"PSUBSCRIBE": {},
	"SSUBSCRIBE": {},
	"MONITOR":    {},
}

// IsSessionMutatingCommand reports whether args alters per-connection session state
// (e.g. SELECT, AUTH, HELLO, MULTI/EXEC/DISCARD/WATCH/UNWATCH, CLIENT SETNAME, READONLY/READWRITE)
// and must run on an isolated connection that is closed afterward rather than returned to a shared pool.
func IsSessionMutatingCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	cmd := strings.ToUpper(strings.TrimSpace(args[0]))
	if _, ok := sessionMutatingSingleCommands[cmd]; ok {
		return true
	}
	if cmd == "CLIENT" && len(args) >= 2 {
		sub := strings.ToUpper(strings.TrimSpace(args[1]))
		switch sub {
		case "SETNAME", "SETINFO", "TRACKING", "CACHING", "NO-EVICT", "NO-TOUCH", "REPLY", "PAUSE", "UNPAUSE":
			return true
		}
	}
	return false
}

// ClassifyCommand classifies a tokenized Redis command fail-closed for read-only
// protection, destructive command confirmation, and production-hazard warnings.
func ClassifyCommand(args []string) CommandClassification {
	if len(args) == 0 {
		return CommandClassification{IsReadOnly: true}
	}
	cmd := strings.ToUpper(strings.TrimSpace(args[0]))
	if cmd == "" {
		return CommandClassification{IsReadOnly: true}
	}

	sub := ""
	if len(args) >= 2 {
		sub = strings.ToUpper(strings.TrimSpace(args[1]))
	}
	twoWord := cmd
	if sub != "" {
		twoWord = cmd + " " + sub
	}

	out := CommandClassification{Command: cmd}
	if _, ok := twoWordReadOnlyCommands[twoWord]; ok {
		out.Command = twoWord
		out.IsReadOnly = true
		return out
	}

	// Special-case two-word destructive commands before checking single-word tables.
	if reason, ok := destructiveTwoWordCommands[twoWord]; ok {
		out.Command = twoWord
		out.IsDestructive = true
		out.DestructiveReason = reason
		return out
	}

	// Single-word read-only check.
	if _, ok := singleWordReadOnlyCommands[cmd]; ok {
		out.IsReadOnly = true
		if cmd == "KEYS" {
			out.RequiresProdConfirmation = true
			out.ProdWarningReason = "KEYS scans the entire keyspace and can block a production Redis server — prefer SCAN instead"
		}
		return out
	}

	if reason, ok := destructiveSingleCommands[cmd]; ok {
		out.IsDestructive = true
		out.DestructiveReason = reason
	}
	return out
}

// ClassifyScript classifies a multi-line Redis command script (as entered in Query Console).
// A script is read-only only if EVERY command in it is read-only; it is destructive if ANY
// command in it is destructive.
func ClassifyScript(script string) (CommandClassification, error) {
	cmds, err := ParseCommandLines(script)
	if err != nil {
		// Fail closed on parse errors.
		return CommandClassification{Command: "INVALID", IsReadOnly: false}, err
	}
	if len(cmds) == 0 {
		return CommandClassification{IsReadOnly: true}, nil
	}
	allRO := true
	out := CommandClassification{Command: strings.ToUpper(cmds[0][0]), IsReadOnly: true}
	for _, args := range cmds {
		cls := ClassifyCommand(args)
		if !cls.IsReadOnly {
			allRO = false
		}
		if cls.IsDestructive && !out.IsDestructive {
			out.IsDestructive = true
			out.DestructiveReason = cls.DestructiveReason
			out.Command = cls.Command
		}
		if cls.RequiresProdConfirmation && !out.RequiresProdConfirmation {
			out.RequiresProdConfirmation = true
			out.ProdWarningReason = cls.ProdWarningReason
		}
	}
	out.IsReadOnly = allRO
	return out, nil
}

// RedactSensitiveCommand masks credentials in sensitive Redis commands
// (AUTH, HELLO ... AUTH ..., CONFIG SET requirepass/masterauth/..., ACL SETUSER,
// MIGRATE ... AUTH/AUTH2 ...) before writing to history, execution logs, or result metadata.
func RedactSensitiveCommand(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw
	}
	args, err := TokenizeCommand(trimmed)
	if err != nil {
		// Best-effort fallback if tokenization fails on a malformed credential-bearing command.
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			return raw
		}
		switch strings.ToUpper(fields[0]) {
		case "AUTH", "HELLO", "CONFIG", "ACL", "MIGRATE":
			return strings.ToUpper(fields[0]) + " " + RedactedPlaceholder
		default:
			return raw
		}
	}
	redacted, changed := redactSensitiveArgs(args)
	if !changed {
		return raw
	}
	return formatRedactedArgs(redacted)
}

// RedactSensitiveScript redacts every non-comment command line in a multi-line Redis script.
func RedactSensitiveScript(script string) string {
	lines := strings.Split(script, "\n")
	for i, ln := range lines {
		clean := strings.TrimSpace(strings.TrimSuffix(ln, "\r"))
		if clean == "" || strings.HasPrefix(clean, "#") || strings.HasPrefix(clean, "--") {
			continue
		}
		lines[i] = RedactSensitiveCommand(clean)
	}
	return strings.Join(lines, "\n")
}

func redactSensitiveArgs(args []string) ([]string, bool) {
	if len(args) == 0 {
		return args, false
	}
	out := append([]string(nil), args...)
	changed := false
	cmd := strings.ToUpper(strings.TrimSpace(out[0]))

	switch cmd {
	case "AUTH":
		if len(out) == 2 {
			out[1] = RedactedPlaceholder
			changed = true
		} else if len(out) >= 3 {
			for i := 2; i < len(out); i++ {
				out[i] = RedactedPlaceholder
			}
			changed = true
		}

	case "HELLO":
		for i := 1; i < len(out); i++ {
			if strings.EqualFold(out[i], "AUTH") {
				if i+2 < len(out) {
					out[i+2] = RedactedPlaceholder
					changed = true
					i += 2
				} else if i+1 < len(out) {
					out[i+1] = RedactedPlaceholder
					changed = true
					i++
				}
			}
		}

	case "CONFIG":
		if len(out) >= 4 && strings.EqualFold(out[1], "SET") {
			for i := 2; i+1 < len(out); i += 2 {
				if isSensitiveConfigParam(out[i]) {
					out[i+1] = RedactedPlaceholder
					changed = true
				}
			}
		}

	case "ACL":
		if len(out) >= 4 && strings.EqualFold(out[1], "SETUSER") {
			for i := 3; i < len(out); i++ {
				tok := out[i]
				if len(tok) > 0 && (tok[0] == '>' || tok[0] == '<' || tok[0] == '#' || tok[0] == '!') {
					out[i] = RedactedPlaceholder
					changed = true
				}
			}
		}

	case "MIGRATE":
		for i := 1; i < len(out); i++ {
			if strings.EqualFold(out[i], "AUTH") && i+1 < len(out) {
				out[i+1] = RedactedPlaceholder
				changed = true
				i++
			} else if strings.EqualFold(out[i], "AUTH2") {
				if i+2 < len(out) {
					out[i+2] = RedactedPlaceholder
					changed = true
					i += 2
				} else if i+1 < len(out) {
					out[i+1] = RedactedPlaceholder
					changed = true
					i++
				}
			}
		}
	}

	return out, changed
}

func isSensitiveConfigParam(param string) bool {
	p := strings.ToLower(strings.TrimSpace(param))
	switch p {
	case "requirepass", "masterauth", "tls-key-file-pass", "tls-client-key-file-pass":
		return true
	}
	for _, hint := range []string{"pass", "auth", "secret", "token"} {
		if strings.Contains(p, hint) {
			return true
		}
	}
	return false
}

func formatRedactedArgs(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\r\n\"'\\") {
			parts[i] = strconv.Quote(a)
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}

// CommandSpan describes one Redis command line and its source position in a console document.
type CommandSpan struct {
	Raw       string
	Args      []string
	StartLine int // 0-based
	EndLine   int // 0-based
	StartByte int
	EndByte   int
}

// SplitCommandSpans splits a multi-line Redis command buffer into individual command spans,
// skipping blank lines and comment lines beginning with '#' or '--'.
func SplitCommandSpans(input string) ([]CommandSpan, error) {
	var spans []CommandSpan
	offset := 0
	lineNum := 0
	n := len(input)

	for offset < n {
		lineStart := offset
		lineEnd := offset
		for lineEnd < n && input[lineEnd] != '\n' {
			lineEnd++
		}
		rawLine := input[lineStart:lineEnd]
		trimmed := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))

		nextOffset := lineEnd
		if nextOffset < n && input[nextOffset] == '\n' {
			nextOffset++
		}

		if trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "--") {
			args, err := TokenizeCommand(trimmed)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNum+1, err)
			}
			if len(args) > 0 {
				spans = append(spans, CommandSpan{
					Raw:       trimmed,
					Args:      args,
					StartLine: lineNum,
					EndLine:   lineNum,
					StartByte: lineStart,
					EndByte:   lineEnd,
				})
			}
		}

		offset = nextOffset
		lineNum++
	}
	return spans, nil
}

// CommandAtOffset returns the Redis command span covering byteOffset (or the nearest
// preceding/following command if byteOffset is on whitespace).
func CommandAtOffset(input string, byteOffset int) (CommandSpan, bool, error) {
	spans, err := SplitCommandSpans(input)
	if err != nil {
		return CommandSpan{}, false, err
	}
	if len(spans) == 0 {
		return CommandSpan{}, false, nil
	}
	if byteOffset < 0 {
		byteOffset = 0
	}
	for _, sp := range spans {
		if byteOffset >= sp.StartByte && byteOffset <= sp.EndByte {
			return sp, true, nil
		}
	}
	// Fall back to the nearest command before byteOffset, else first command.
	best := spans[0]
	for _, sp := range spans {
		if sp.StartByte <= byteOffset {
			best = sp
		}
	}
	return best, true, nil
}

// ParseCommandLines splits multi-line input into tokenized Redis commands, skipping
// empty lines and '#' / '--' comments.
func ParseCommandLines(input string) ([][]string, error) {
	spans, err := SplitCommandSpans(input)
	if err != nil {
		return nil, err
	}
	out := make([][]string, 0, len(spans))
	for _, sp := range spans {
		out = append(out, sp.Args)
	}
	return out, nil
}

// TokenizeCommand parses a single Redis CLI command line into tokens, supporting
// double-quoted ("..."), single-quoted ('...'), and backslash escape sequences.
func TokenizeCommand(line string) ([]string, error) {
	var tokens []string
	i := 0
	n := len(line)

	for i < n {
		// Skip whitespace.
		for i < n && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}

		var buf strings.Builder
		switch line[i] {
		case '"':
			i++
			closed := false
			for i < n {
				ch := line[i]
				if ch == '\\' && i+1 < n {
					i++
					esc := line[i]
					switch esc {
					case 'n':
						buf.WriteByte('\n')
					case 'r':
						buf.WriteByte('\r')
					case 't':
						buf.WriteByte('\t')
					case 'b':
						buf.WriteByte('\b')
					case 'a':
						buf.WriteByte('\a')
					case '"', '\\', '\'':
						buf.WriteByte(esc)
					case 'x':
						if i+2 < n {
							if v, err := strconv.ParseUint(line[i+1:i+3], 16, 8); err == nil {
								buf.WriteByte(byte(v))
								i += 2
							} else {
								buf.WriteByte('x')
							}
						} else {
							buf.WriteByte('x')
						}
					default:
						buf.WriteByte(esc)
					}
					i++
					continue
				}
				if ch == '"' {
					closed = true
					i++
					break
				}
				buf.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, errors.New("unterminated double-quoted argument")
			}
			// Require whitespace or end-of-line immediately after closing quote.
			if i < n && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' && line[i] != '\n' {
				return nil, errors.New("unexpected character after closing double quote")
			}
			tokens = append(tokens, buf.String())

		case '\'':
			i++
			closed := false
			for i < n {
				ch := line[i]
				if ch == '\\' && i+1 < n && (line[i+1] == '\'' || line[i+1] == '\\') {
					buf.WriteByte(line[i+1])
					i += 2
					continue
				}
				if ch == '\'' {
					closed = true
					i++
					break
				}
				buf.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, errors.New("unterminated single-quoted argument")
			}
			if i < n && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' && line[i] != '\n' {
				return nil, errors.New("unexpected character after closing single quote")
			}
			tokens = append(tokens, buf.String())

		default:
			for i < n && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' && line[i] != '\n' {
				if line[i] == '\\' && i+1 < n {
					i++
					buf.WriteByte(line[i])
					i++
					continue
				}
				buf.WriteByte(line[i])
				i++
			}
			tokens = append(tokens, buf.String())
		}
	}

	return tokens, nil
}
