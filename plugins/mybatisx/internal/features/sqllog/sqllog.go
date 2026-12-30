package sqllog

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxEntries    = 500
	defaultMaxParams     = 1000
	defaultMaxParamRunes = 2048
	maxPendingMapEntries = 256
	maxLastKeyEntries    = 512
)

// ParamToken represents one parsed MyBatis log parameter value and its declared Java type.
type ParamToken struct {
	Value  string
	Type   string
	IsNull bool
}

// Entry represents a single restored executable SQL statement captured from MyBatis logs.
type Entry struct {
	ID            string
	Seq           int
	SessionID     string
	ConfigName    string
	Thread        string
	Logger        string
	StatementKind string // SELECT, INSERT, UPDATE, DELETE, SQL
	PreparingSQL  string
	RawParameters string
	RestoredSQL   string
	RowCount      *int // from "<==      Total: N"
	UpdateCount   *int // from "<==    Updates: N"
	Truncated     bool
	Timestamp     time.Time
}

type pendingSQL struct {
	sessionID  string
	configName string
	thread     string
	logger     string
	preparing  string
	ts         time.Time
}

type logParser struct {
	maxEntries   int
	maxParams    int
	nextSeq      int
	entries      []Entry
	pending      map[string]*pendingSQL // key: session|thread|logger
	lastEntryKey map[string]string      // key: session|thread|logger -> entry ID (for Total/Updates)
}

func newLogParser() *logParser {
	return &logParser{
		maxEntries:   defaultMaxEntries,
		maxParams:    defaultMaxParams,
		pending:      make(map[string]*pendingSQL),
		lastEntryKey: make(map[string]string),
	}
}

// RestoreText parses a pasted or clipboard MyBatis log block and returns all restored SQL entries.
func RestoreText(sourceName, text string) []Entry {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	p := newLogParser()
	return p.ingestText(sourceName, text)
}

func (m *logParser) ingestText(sourceName, text string) []Entry {
	sessionID := "manual-1"
	ts := time.Now()
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(raw, "\r")
		m.processLine(sessionID, sourceName, line, ts)
	}
	// Flush any unmatched Preparing without Parameters only if it has zero '?' placeholders.
	for k, p := range m.pending {
		if p.sessionID == sessionID && !containsSQLPlaceholder(p.preparing) {
			m.commitPending(k, p, "", ts)
		}
	}
	return m.entries
}

func (m *logParser) processLine(sessionID, configName, line string, ts time.Time) bool {
	kind, payload, thread, logger, ok := parseLogLine(line)
	if !ok {
		return false
	}
	key := makePairKey(sessionID, thread, logger)

	switch kind {
	case "preparing":
		if _, exists := m.pending[key]; !exists && len(m.pending) >= maxPendingMapEntries {
			// Evict oldest pending entry to prevent unbounded growth in large log blocks.
			oldestKey := ""
			var oldestTS time.Time
			for pk, pv := range m.pending {
				if oldestKey == "" || pv.ts.Before(oldestTS) {
					oldestKey = pk
					oldestTS = pv.ts
				}
			}
			if oldestKey != "" {
				delete(m.pending, oldestKey)
			}
		}
		m.pending[key] = &pendingSQL{
			sessionID:  sessionID,
			configName: configName,
			thread:     thread,
			logger:     logger,
			preparing:  strings.TrimSpace(payload),
			ts:         ts,
		}
		return false

	case "parameters":
		p, foundKey := m.findPending(sessionID, thread, logger)
		if p == nil {
			return false
		}
		delete(m.pending, foundKey)
		m.commitPending(foundKey, p, strings.TrimSpace(payload), ts)
		return true

	case "total":
		n, err := strconv.Atoi(strings.TrimSpace(payload))
		if err != nil {
			return false
		}
		return m.attachCount(sessionID, thread, logger, &n, nil)

	case "updates":
		n, err := strconv.Atoi(strings.TrimSpace(payload))
		if err != nil {
			return false
		}
		return m.attachCount(sessionID, thread, logger, nil, &n)
	}
	return false
}

func (m *logParser) findPending(sessionID, thread, logger string) (*pendingSQL, string) {
	exact := makePairKey(sessionID, thread, logger)
	if p, ok := m.pending[exact]; ok {
		return p, exact
	}
	// Fallback: match same session + thread if logger text varied slightly.
	prefix := sessionID + "|" + thread + "|"
	var best *pendingSQL
	var bestKey string
	for k, p := range m.pending {
		if strings.HasPrefix(k, prefix) {
			if best == nil || p.ts.After(best.ts) {
				best = p
				bestKey = k
			}
		}
	}
	return best, bestKey
}

func (m *logParser) commitPending(key string, p *pendingSQL, paramsLine string, ts time.Time) {
	restored, truncated := RestoreSQLWithLimit(p.preparing, paramsLine, m.maxParams)
	m.nextSeq++
	id := fmt.Sprintf("sql-%d", m.nextSeq)
	entry := Entry{
		ID:            id,
		Seq:           m.nextSeq,
		SessionID:     p.sessionID,
		ConfigName:    p.configName,
		Thread:        p.thread,
		Logger:        p.logger,
		StatementKind: detectStatementKind(restored),
		PreparingSQL:  p.preparing,
		RawParameters: paramsLine,
		RestoredSQL:   restored,
		Truncated:     truncated,
		Timestamp:     ts,
	}
	m.entries = append(m.entries, entry)
	if len(m.entries) > m.maxEntries {
		m.entries = m.entries[len(m.entries)-m.maxEntries:]
	}
	if len(m.lastEntryKey) >= maxLastKeyEntries {
		validIDs := make(map[string]bool, len(m.entries))
		for _, e := range m.entries {
			validIDs[e.ID] = true
		}
		for k, eid := range m.lastEntryKey {
			if !validIDs[eid] {
				delete(m.lastEntryKey, k)
			}
		}
		if len(m.lastEntryKey) >= maxLastKeyEntries {
			for k := range m.lastEntryKey {
				delete(m.lastEntryKey, k)
				if len(m.lastEntryKey) < maxLastKeyEntries/2 {
					break
				}
			}
		}
	}
	m.lastEntryKey[key] = id
	m.lastEntryKey[p.sessionID+"|"+p.thread] = id
}

func (m *logParser) attachCount(sessionID, thread, logger string, total, updates *int) bool {
	exact := makePairKey(sessionID, thread, logger)
	id := m.lastEntryKey[exact]
	if id == "" {
		id = m.lastEntryKey[sessionID+"|"+thread]
	}
	if id == "" {
		return false
	}
	for i := len(m.entries) - 1; i >= 0; i-- {
		if m.entries[i].ID == id {
			if total != nil {
				v := *total
				m.entries[i].RowCount = &v
			}
			if updates != nil {
				v := *updates
				m.entries[i].UpdateCount = &v
			}
			return true
		}
	}
	return false
}

// --- Pure Log & SQL Restoration Functions ---

var (
	reThreadBracket = regexp.MustCompile(`\[([^\[\]]+)\]`)
	reNumericLit    = regexp.MustCompile(`^[+-]?\d+(\.\d+)?([eE][+-]?\d+)?$`)
	reTypeIdent     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$.]*(?:\[\])*$`)
)

func isPlausibleParamType(t string) bool {
	if !reTypeIdent.MatchString(t) {
		return false
	}
	base := strings.TrimSuffix(t, "[]")
	for strings.HasSuffix(base, "[]") {
		base = strings.TrimSuffix(base, "[]")
	}
	// Primitive / primitive-array types (e.g. byte[], int[], long, boolean)
	switch base {
	case "byte", "short", "int", "long", "float", "double", "boolean", "char", "null":
		return true
	}
	// Qualified Java type name (e.g. java.sql.Timestamp)
	if dot := strings.LastIndexByte(base, '.'); dot >= 0 && dot+1 < len(base) {
		c := base[dot+1]
		return c >= 'A' && c <= 'Z'
	}
	// Simple Java/MyBatis class name must begin with an uppercase ASCII letter (e.g. String, Long, LocalDateTime, ByteArrayInputStream).
	// This avoids falsely splitting String values containing lowercase parentheticals like "hello (world), foo(String)".
	return len(base) > 0 && base[0] >= 'A' && base[0] <= 'Z'
}

func parseLogLine(line string) (kind, payload, thread, logger string, ok bool) {
	markers := []struct {
		marker string
		kind   string
	}{
		{"==>  Preparing:", "preparing"},
		{"==> Preparing:", "preparing"},
		{"==> Parameters:", "parameters"},
		{"==>  Parameters:", "parameters"},
		{"<==      Total:", "total"},
		{"<== Total:", "total"},
		{"<==    Updates:", "updates"},
		{"<== Updates:", "updates"},
	}

	idx := -1
	matchedMarker := ""
	for _, m := range markers {
		if pos := strings.Index(line, m.marker); pos >= 0 {
			idx = pos
			kind = m.kind
			matchedMarker = m.marker
			break
		}
	}
	if idx < 0 {
		return "", "", "", "", false
	}

	prefix := strings.TrimSpace(line[:idx])
	payload = line[idx+len(matchedMarker):]
	thread = "default"
	logger = ""

	if prefix != "" {
		// Extract last [...] bracketed thread token before the marker.
		matches := reThreadBracket.FindAllStringSubmatchIndex(prefix, -1)
		afterThread := prefix
		if len(matches) > 0 {
			last := matches[len(matches)-1]
			thread = strings.TrimSpace(prefix[last[2]:last[3]])
			afterThread = strings.TrimSpace(prefix[last[1]:])
		}
		// Extract logger name (strip trailing ':' or '-', and leading level words like DEBUG/INFO/TRACE).
		afterThread = strings.TrimRight(afterThread, " :-")
		fields := strings.Fields(afterThread)
		for i := len(fields) - 1; i >= 0; i-- {
			tok := strings.Trim(fields[i], ":-")
			if tok == "" {
				continue
			}
			upper := strings.ToUpper(tok)
			if upper == "DEBUG" || upper == "INFO" || upper == "TRACE" || upper == "WARN" || upper == "ERROR" {
				continue
			}
			logger = tok
			break
		}
	}

	return kind, payload, thread, logger, true
}

// ParseParameters parses a MyBatis "Parameters:" line into typed parameter tokens.
// It safely preserves commas, parentheses, and single quotes inside String values.
func ParseParameters(raw string) ([]ParamToken, bool) {
	return parseParametersWithLimit(raw, defaultMaxParams)
}

func parseParametersWithLimit(raw string, maxParams int) ([]ParamToken, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	var out []ParamToken
	truncated := false
	i := 0
	n := len(s)

	for i < n {
		// Skip leading spaces.
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if maxParams > 0 && len(out) >= maxParams {
			truncated = true
			break
		}

		// Case 1: bare "null" followed by EOF or comma.
		if strings.HasPrefix(s[i:], "null") {
			after := i + 4
			if after == n || s[after] == ',' {
				out = append(out, ParamToken{IsNull: true})
				i = after
				if i < n && s[i] == ',' {
					i++
				}
				continue
			}
		}

		// Case 2: "<value>(<TypeName>)" ending at EOF or ", ".
		tokEnd := -1
		typeStart := -1
		typeEnd := -1
		for j := i; j < n; j++ {
			if s[j] != ')' {
				continue
			}
			// Check whether ')' is followed by EOF or comma (allowing optional space before comma).
			nextIdx := j + 1
			for nextIdx < n && s[nextIdx] == ' ' {
				nextIdx++
			}
			if nextIdx < n && s[nextIdx] != ',' {
				continue
			}
			// Walk backwards from j to find the matching '(' for a valid simple type name.
			open := strings.LastIndexByte(s[i:j], '(')
			if open < 0 {
				continue
			}
			openAbs := i + open
			candType := strings.TrimSpace(s[openAbs+1 : j])
			if candType != "" && isPlausibleParamType(candType) {
				typeStart = openAbs
				typeEnd = j
				tokEnd = nextIdx
				break
			}
		}

		if tokEnd >= 0 {
			val := s[i:typeStart]
			typ := strings.TrimSpace(s[typeStart+1 : typeEnd])
			isNull := val == "null" && strings.EqualFold(typ, "null")
			if len([]rune(val)) > defaultMaxParamRunes {
				runes := []rune(val)
				val = string(runes[:defaultMaxParamRunes]) + "...[truncated]"
				truncated = true
			}
			out = append(out, ParamToken{
				Value:  val,
				Type:   typ,
				IsNull: isNull,
			})
			i = tokEnd
			if i < n && s[i] == ',' {
				i++
			}
			continue
		}

		// Fallback: consume up to next comma or end of string as raw untyped value.
		comma := strings.IndexByte(s[i:], ',')
		var piece string
		if comma >= 0 {
			piece = strings.TrimSpace(s[i : i+comma])
			i = i + comma + 1
		} else {
			piece = strings.TrimSpace(s[i:])
			i = n
		}
		if piece == "null" {
			out = append(out, ParamToken{IsNull: true})
		} else if piece != "" {
			out = append(out, ParamToken{Value: piece, Type: "String"})
		}
	}

	return out, truncated
}

// RestoreSQL substitutes MyBatis Parameters into a Preparing SQL statement and formats it cleanly.
func RestoreSQL(preparingSQL, paramsLine string) string {
	sql, _ := RestoreSQLWithLimit(preparingSQL, paramsLine, defaultMaxParams)
	return sql
}

// RestoreSQLWithLimit substitutes parameters with a max parameter safety cap.
func RestoreSQLWithLimit(preparingSQL, paramsLine string, maxParams int) (string, bool) {
	params, truncated := parseParametersWithLimit(paramsLine, maxParams)
	sql := strings.TrimSpace(preparingSQL)
	if sql == "" {
		return "", truncated
	}

	var b strings.Builder
	b.Grow(len(sql) + len(params)*12)
	pIdx := 0
	inSingle := false
	inLineComment := false
	inBlockComment := false

	for i := 0; i < len(sql); i++ {
		ch := sql[i]
		if inLineComment {
			b.WriteByte(ch)
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			b.WriteByte(ch)
			if ch == '*' && i+1 < len(sql) && sql[i+1] == '/' {
				b.WriteByte('/')
				i++
				inBlockComment = false
			}
			continue
		}
		if inSingle {
			b.WriteByte(ch)
			if ch == '\'' {
				if i+1 < len(sql) && sql[i+1] == '\'' {
					b.WriteByte('\'')
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}

		if ch == '\'' {
			inSingle = true
			b.WriteByte(ch)
			continue
		}
		if ch == '-' && i+1 < len(sql) && sql[i+1] == '-' {
			inLineComment = true
			b.WriteString("--")
			i++
			continue
		}
		if ch == '/' && i+1 < len(sql) && sql[i+1] == '*' {
			inBlockComment = true
			b.WriteString("/*")
			i++
			continue
		}
		if ch == '?' && pIdx < len(params) {
			b.WriteString(formatParamLiteral(params[pIdx]))
			pIdx++
			continue
		}
		b.WriteByte(ch)
	}

	restored := formatRestoredSQL(b.String())
	if !strings.HasSuffix(restored, ";") {
		restored += ";"
	}
	if truncated {
		restored += "\n-- [MybatisX: parameter list truncated for safety]"
	}
	return restored, truncated
}

func formatParamLiteral(p ParamToken) string {
	if p.IsNull {
		return "NULL"
	}
	typ := strings.ToLower(strings.TrimSpace(p.Type))
	if dot := strings.LastIndexByte(typ, '.'); dot >= 0 {
		typ = typ[dot+1:]
	}
	switch typ {
	case "integer", "int", "long", "short", "byte", "double", "float", "bigdecimal", "biginteger", "number":
		v := strings.TrimSpace(p.Value)
		if reNumericLit.MatchString(v) {
			return v
		}
		return quoteSQLString(p.Value)
	case "boolean", "bool":
		v := strings.ToLower(strings.TrimSpace(p.Value))
		if v == "true" || v == "false" {
			return v
		}
		return quoteSQLString(p.Value)
	default:
		// String, Timestamp, Date, LocalDateTime, LocalDate, LocalTime, Time,
		// OffsetDateTime, ZonedDateTime, Instant, UUID, Char, Character, etc.
		return quoteSQLString(p.Value)
	}
}

func quoteSQLString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func formatRestoredSQL(sql string) string {
	s := strings.TrimSpace(sql)
	if s == "" {
		return ""
	}
	// Put major top-level SQL clauses on clean newlines without breaking string literals.
	clauses := []string{
		"LEFT OUTER JOIN", "RIGHT OUTER JOIN", "FULL OUTER JOIN",
		"LEFT JOIN", "RIGHT JOIN", "INNER JOIN", "CROSS JOIN", "JOIN",
		"ORDER BY", "GROUP BY", "UNION ALL", "UNION",
		"FROM", "WHERE", "HAVING", "LIMIT", "OFFSET", "SET", "VALUES",
	}
	var out strings.Builder
	out.Grow(len(s) + 32)
	inSingle := false
	parenDepth := 0
	n := len(s)

	for i := 0; i < n; {
		ch := s[i]
		if inSingle {
			out.WriteByte(ch)
			if ch == '\'' {
				if i+1 < n && s[i+1] == '\'' {
					out.WriteByte('\'')
					i += 2
					continue
				}
				inSingle = false
			}
			i++
			continue
		}
		if ch == '\'' {
			inSingle = true
			out.WriteByte(ch)
			i++
			continue
		}
		// Preserve SQL -- line comments (keep trailing newline so following SQL is not commented out!).
		if ch == '-' && i+1 < n && s[i+1] == '-' {
			for i < n && s[i] != '\n' {
				out.WriteByte(s[i])
				i++
			}
			if i < n && s[i] == '\n' {
				out.WriteByte('\n')
				i++
			}
			continue
		}
		// Preserve SQL /* ... */ block comments verbatim.
		if ch == '/' && i+1 < n && s[i+1] == '*' {
			out.WriteString("/*")
			i += 2
			for i+1 < n && !(s[i] == '*' && s[i+1] == '/') {
				out.WriteByte(s[i])
				i++
			}
			if i+1 < n {
				out.WriteString("*/")
				i += 2
			} else {
				for i < n {
					out.WriteByte(s[i])
					i++
				}
			}
			continue
		}
		if ch == '(' {
			parenDepth++
			out.WriteByte(ch)
			i++
			continue
		}
		if ch == ')' {
			if parenDepth > 0 {
				parenDepth--
			}
			out.WriteByte(ch)
			i++
			continue
		}
		// Collapse runs of whitespace outside literals to single space unless at clause break.
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
				i++
			}
			if parenDepth == 0 && out.Len() > 0 {
				matched := ""
				for _, cl := range clauses {
					if hasWordPrefixFold(s[i:], cl) {
						matched = cl
						break
					}
				}
				if matched != "" {
					// Keep "DELETE FROM" on a single line.
					if matched == "FROM" && strings.HasSuffix(strings.ToUpper(strings.TrimRight(out.String(), " \t")), "DELETE") {
						out.WriteByte(' ')
						out.WriteString(matched)
						i += len(matched)
						continue
					}
					out.WriteByte('\n')
					out.WriteString(matched)
					i += len(matched)
					continue
				}
				if hasWordPrefixFold(s[i:], "AND") {
					out.WriteString("\n  AND")
					i += 3
					continue
				}
				if hasWordPrefixFold(s[i:], "OR") {
					out.WriteString("\n  OR")
					i += 2
					continue
				}
			}
			if out.Len() > 0 {
				out.WriteByte(' ')
			}
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return strings.TrimSpace(out.String())
}

func hasWordPrefixFold(s, word string) bool {
	if len(s) < len(word) {
		return false
	}
	if !strings.EqualFold(s[:len(word)], word) {
		return false
	}
	if len(s) == len(word) {
		return true
	}
	next := s[len(word)]
	return next == ' ' || next == '\t' || next == '\n' || next == '\r' || next == '(' || next == ';'
}

func makePairKey(sessionID, thread, logger string) string {
	return sessionID + "|" + thread + "|" + logger
}

func detectStatementKind(sql string) string {
	fields := strings.Fields(strings.TrimSpace(sql))
	if len(fields) == 0 {
		return "SQL"
	}
	switch strings.ToUpper(fields[0]) {
	case "SELECT", "WITH":
		return "SELECT"
	case "INSERT":
		return "INSERT"
	case "UPDATE":
		return "UPDATE"
	case "DELETE":
		return "DELETE"
	default:
		return "SQL"
	}
}

func containsSQLPlaceholder(sql string) bool {
	inSingle := false
	for i := 0; i < len(sql); i++ {
		if sql[i] == '\'' {
			if inSingle && i+1 < len(sql) && sql[i+1] == '\'' {
				i++
				continue
			}
			inSingle = !inSingle
			continue
		}
		if !inSingle && sql[i] == '?' {
			return true
		}
	}
	return false
}
