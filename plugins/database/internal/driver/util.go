package driver

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// NormalizePageLimit clamps a requested page size to [1, model.MaxPageSize].
func NormalizePageLimit(limit int) int {
	if limit <= 0 {
		return DefaultPageSize
	}
	if limit > model.MaxPageSize {
		return model.MaxPageSize
	}
	return limit
}

// NormalizeMaxCellBytes ensures a positive inline cell preview byte cap.
func NormalizeMaxCellBytes(maxBytes int) int {
	if maxBytes <= 0 {
		return DefaultMaxCellBytes
	}
	return maxBytes
}

// FormatCellValue converts a scanned database value into a bounded model.CellValue.
func FormatCellValue(v any, maxBytes int) model.CellValue {
	maxBytes = NormalizeMaxCellBytes(maxBytes)
	if v == nil {
		return model.NullCell()
	}

	switch val := v.(type) {
	case bool:
		return model.CellValue{Display: strconv.FormatBool(val), RawKind: model.KindBool}
	case int:
		return model.CellValue{Display: strconv.Itoa(val), RawKind: model.KindInt}
	case int8:
		return model.CellValue{Display: strconv.FormatInt(int64(val), 10), RawKind: model.KindInt}
	case int16:
		return model.CellValue{Display: strconv.FormatInt(int64(val), 10), RawKind: model.KindInt}
	case int32:
		return model.CellValue{Display: strconv.FormatInt(int64(val), 10), RawKind: model.KindInt}
	case int64:
		return model.CellValue{Display: strconv.FormatInt(val, 10), RawKind: model.KindInt}
	case uint:
		return model.CellValue{Display: strconv.FormatUint(uint64(val), 10), RawKind: model.KindInt}
	case uint8:
		return model.CellValue{Display: strconv.FormatUint(uint64(val), 10), RawKind: model.KindInt}
	case uint16:
		return model.CellValue{Display: strconv.FormatUint(uint64(val), 10), RawKind: model.KindInt}
	case uint32:
		return model.CellValue{Display: strconv.FormatUint(uint64(val), 10), RawKind: model.KindInt}
	case uint64:
		return model.CellValue{Display: strconv.FormatUint(val, 10), RawKind: model.KindInt}
	case float32:
		return model.CellValue{Display: strconv.FormatFloat(float64(val), 'g', -1, 32), RawKind: model.KindFloat}
	case float64:
		return model.CellValue{Display: strconv.FormatFloat(val, 'g', -1, 64), RawKind: model.KindFloat}
	case time.Time:
		return model.CellValue{Display: val.Format(time.RFC3339Nano), RawKind: model.KindTime}
	case [16]byte:
		return model.CellValue{Display: formatUUIDBytes(val), RawKind: model.KindUUID}
	case *[16]byte:
		if val == nil {
			return model.NullCell()
		}
		return model.CellValue{Display: formatUUIDBytes(*val), RawKind: model.KindUUID}
	case pgtype.UUID:
		if !val.Valid {
			return model.NullCell()
		}
		return model.CellValue{Display: formatUUIDBytes(val.Bytes), RawKind: model.KindUUID}
	case *pgtype.UUID:
		if val == nil || !val.Valid {
			return model.NullCell()
		}
		return model.CellValue{Display: formatUUIDBytes(val.Bytes), RawKind: model.KindUUID}
	case pgtype.Numeric:
		return formatPGNumericCell(val, maxBytes)
	case *pgtype.Numeric:
		if val == nil {
			return model.NullCell()
		}
		return formatPGNumericCell(*val, maxBytes)
	case []byte:
		return formatBytesCell(val, maxBytes)
	case string:
		return formatStringCell(val, maxBytes)
	default:
		s := fmt.Sprint(val)
		c := formatStringCell(s, maxBytes)
		c.RawKind = model.KindOther
		return c
	}
}

func formatUUIDBytes(b [16]byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func formatPGNumericCell(n pgtype.Numeric, maxBytes int) model.CellValue {
	if !n.Valid {
		return model.NullCell()
	}
	if n.NaN {
		return model.CellValue{Display: "NaN", RawKind: model.KindFloat}
	}
	if n.InfinityModifier == pgtype.Infinity {
		return model.CellValue{Display: "Infinity", RawKind: model.KindFloat}
	}
	if n.InfinityModifier == pgtype.NegativeInfinity {
		return model.CellValue{Display: "-Infinity", RawKind: model.KindFloat}
	}
	val, err := n.Value()
	if err != nil || val == nil {
		return model.NullCell()
	}
	s := fmt.Sprint(val)
	kind := model.KindFloat
	if !strings.ContainsAny(s, ".eE") {
		if _, err := strconv.ParseInt(s, 10, 64); err == nil {
			kind = model.KindInt
		}
	}
	if len(s) > maxBytes {
		return model.CellValue{
			Display:       truncateUTF8(s, maxBytes),
			RawKind:       kind,
			Truncated:     true,
			OriginalBytes: len(s),
		}
	}
	return model.CellValue{Display: s, RawKind: kind}
}

func formatStringCell(s string, maxBytes int) model.CellValue {
	kind := model.KindString
	trimmed := strings.TrimSpace(s)
	if len(trimmed) >= 2 && ((trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}') || (trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']')) {
		if json.Valid([]byte(trimmed)) {
			kind = model.KindJSON
		}
	}
	if len(s) <= maxBytes {
		return model.CellValue{Display: s, RawKind: kind}
	}
	return model.CellValue{
		Display:       truncateUTF8(s, maxBytes),
		RawKind:       kind,
		Truncated:     true,
		OriginalBytes: len(s),
	}
}

func formatBytesCell(b []byte, maxBytes int) model.CellValue {
	if isPrintableUTF8(b) {
		return formatStringCell(string(b), maxBytes)
	}
	origLen := len(b)
	// Hex representation uses 2 chars per byte plus "0x" prefix.
	maxRawBytes := (maxBytes - 2) / 2
	if maxRawBytes < 1 {
		maxRawBytes = 1
	}
	truncated := origLen > maxRawBytes
	slice := b
	if truncated {
		slice = b[:maxRawBytes]
	}
	return model.CellValue{
		Display:       "0x" + hex.EncodeToString(slice),
		RawKind:       model.KindBytes,
		Truncated:     truncated,
		OriginalBytes: origLen,
	}
}

func isPrintableUTF8(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for i := 0; i < len(b); {
		r, sz := utf8.DecodeRune(b[i:])
		if r == 0 || (r < 0x20 && r != '\t' && r != '\n' && r != '\r') {
			return false
		}
		i += sz
	}
	return true
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// disallowedFilterKeywords blocks subqueries and dangerous SQL statements/clauses inside grid WHERE filters.
var disallowedFilterKeywords = map[string]struct{}{
	"SELECT":   {},
	"WITH":     {},
	"UNION":    {},
	"INSERT":   {},
	"UPDATE":   {},
	"DELETE":   {},
	"DROP":     {},
	"ALTER":    {},
	"TRUNCATE": {},
	"CREATE":   {},
	"REPLACE":  {},
	"GRANT":    {},
	"REVOKE":   {},
	"ATTACH":   {},
	"DETACH":   {},
	"PRAGMA":   {},
	"EXEC":     {},
	"EXECUTE":  {},
	"CALL":     {},
	"COPY":     {},
	"INTO":     {},
	"VACUUM":   {},
	"COMMIT":   {},
	"ROLLBACK": {},
	"SET":      {},
	"RESET":    {},
}

// ValidateWhereFilter performs dialect-aware validation on a user-entered WHERE filter expression
// so it cannot break out of the WHERE clause via string escape mismatches, dollar-quoting,
// subqueries, statement terminators, or comments.
func ValidateWhereFilter(engine model.Engine, filter string) error {
	f := strings.TrimSpace(filter)
	if f == "" {
		return nil
	}
	if strings.ContainsRune(f, '\x00') {
		return fmt.Errorf("%w: null byte not allowed", ErrUnsafeFilter)
	}

	parenDepth := 0
	i := 0
	n := len(f)
	for i < n {
		ch := f[i]

		// PostgreSQL E'...' / e'...' escape string literal: backslash escape is active here.
		if engine == model.EnginePostgres && (ch == 'E' || ch == 'e') && i+1 < n && f[i+1] == '\'' {
			prevOK := i == 0 || !(unicode.IsLetter(rune(f[i-1])) || unicode.IsDigit(rune(f[i-1])) || f[i-1] == '_')
			if prevOK {
				nextIdx, closed := scanFilterSingleQuoted(f, i+1, true)
				if !closed {
					return fmt.Errorf("%w: unterminated escape string literal", ErrUnsafeFilter)
				}
				i = nextIdx
				continue
			}
		}

		// Single-quoted SQL string literal.
		// Standard SQL '' escaping is used uniformly across all engines.
		// On MySQL, backslash-quote (\') is rejected outright so client validation
		// never diverges from server NO_BACKSLASH_ESCAPES mode.
		if ch == '\'' {
			if engine == model.EngineMySQL {
				nextIdx, closed, hasBackslashQuote := scanMySQLFilterSingleQuoted(f, i)
				if hasBackslashQuote {
					return fmt.Errorf("%w: backslash-quote escape is not allowed in MySQL filter; use '' instead", ErrUnsafeFilter)
				}
				if !closed {
					return fmt.Errorf("%w: unterminated string literal", ErrUnsafeFilter)
				}
				i = nextIdx
				continue
			}
			nextIdx, closed := scanFilterSingleQuoted(f, i, false)
			if !closed {
				return fmt.Errorf("%w: unterminated string literal", ErrUnsafeFilter)
			}
			i = nextIdx
			continue
		}

		// Double-quoted or backtick-quoted identifiers.
		if ch == '"' || ch == '`' {
			quote := ch
			if quote == '"' && engine == model.EngineMySQL {
				return fmt.Errorf("%w: double quotes are not allowed in MySQL filter; use single quotes for strings and backticks for identifiers", ErrUnsafeFilter)
			}
			if quote == '`' && engine == model.EnginePostgres {
				return fmt.Errorf("%w: backtick quoting is not allowed in PostgreSQL filter", ErrUnsafeFilter)
			}
			i++
			closed := false
			for i < n {
				if f[i] == quote {
					if i+1 < n && f[i+1] == quote {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return fmt.Errorf("%w: unterminated quoted identifier", ErrUnsafeFilter)
			}
			continue
		}

		// Explicitly reject PostgreSQL dollar-quoting ($$...$$ or $tag$...$tag$).
		if ch == '$' && isDollarQuoteStart(f, i) {
			return fmt.Errorf("%w: dollar-quoted strings are not allowed in filter", ErrUnsafeFilter)
		}

		// Reject statement separators and comments outside literals.
		if ch == ';' {
			return fmt.Errorf("%w: statement separator ';' is not allowed", ErrUnsafeFilter)
		}
		if ch == '-' && i+1 < n && f[i+1] == '-' {
			return fmt.Errorf("%w: SQL line comments are not allowed", ErrUnsafeFilter)
		}
		if ch == '/' && i+1 < n && f[i+1] == '*' {
			return fmt.Errorf("%w: SQL block comments are not allowed", ErrUnsafeFilter)
		}
		if ch == '*' && i+1 < n && f[i+1] == '/' {
			return fmt.Errorf("%w: SQL block comments are not allowed", ErrUnsafeFilter)
		}
		if ch == '#' {
			return fmt.Errorf("%w: '#' comments are not allowed", ErrUnsafeFilter)
		}
		if ch == '(' {
			parenDepth++
			i++
			continue
		}
		if ch == ')' {
			parenDepth--
			if parenDepth < 0 {
				return fmt.Errorf("%w: unbalanced closing parenthesis", ErrUnsafeFilter)
			}
			i++
			continue
		}

		if unicode.IsLetter(rune(ch)) || ch == '_' {
			start := i
			for i < n && (unicode.IsLetter(rune(f[i])) || unicode.IsDigit(rune(f[i])) || f[i] == '_') {
				i++
			}
			word := strings.ToUpper(f[start:i])
			if _, blocked := disallowedFilterKeywords[word]; blocked {
				return fmt.Errorf("%w: keyword %q is not allowed in filter", ErrUnsafeFilter, word)
			}
			continue
		}
		i++
	}
	if parenDepth != 0 {
		return fmt.Errorf("%w: unbalanced parentheses", ErrUnsafeFilter)
	}
	return nil
}

func scanFilterSingleQuoted(f string, start int, allowBackslash bool) (nextIdx int, closed bool) {
	n := len(f)
	i := start + 1
	for i < n {
		if allowBackslash && f[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if f[i] == '\'' {
			if i+1 < n && f[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1, true
		}
		i++
	}
	return n, false
}

// scanMySQLFilterSingleQuoted scans a MySQL single-quoted literal with standard ” escaping
// while explicitly rejecting any backslash-quote sequence (\') to prevent divergence under
// ANSI/NO_BACKSLASH_ESCAPES vs default MySQL sql_mode.
func scanMySQLFilterSingleQuoted(f string, start int) (nextIdx int, closed bool, hasBackslashQuote bool) {
	n := len(f)
	i := start + 1
	for i < n {
		if f[i] == '\\' && i+1 < n && f[i+1] == '\'' {
			return n, false, true
		}
		if f[i] == '\'' {
			if i+1 < n && f[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1, true, false
		}
		i++
	}
	return n, false, false
}

func isDollarQuoteStart(s string, pos int) bool {
	n := len(s)
	if pos >= n || s[pos] != '$' {
		return false
	}
	if pos+1 < n && s[pos+1] == '$' {
		return true
	}
	i := pos + 1
	if i >= n {
		return false
	}
	if !((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') || s[i] == '_' || s[i] >= 0x80) {
		return false
	}
	i++
	for i < n && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= '0' && s[i] <= '9') || s[i] == '_' || s[i] >= 0x80) {
		i++
	}
	return i < n && s[i] == '$'
}

// BuildTablePageSQL builds a safe paginated SELECT query and matching COUNT(*) query.
// When allowedCols is non-nil, every SortSpec column must exist in allowedCols.
func BuildTablePageSQL(engine model.Engine, req TablePageRequest, selectCols string, allowedCols map[string]bool) (dataSQL string, countSQL string, limit int, err error) {
	target, err := engine.SafeQuoteTable(req.Schema, req.Table)
	if err != nil {
		return "", "", 0, err
	}
	if err := ValidateWhereFilter(engine, req.WhereFilter); err != nil {
		return "", "", 0, err
	}
	limit = NormalizePageLimit(req.Limit)
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	if strings.TrimSpace(selectCols) == "" {
		selectCols = "*"
	}

	var whereClause string
	if trimmed := strings.TrimSpace(req.WhereFilter); trimmed != "" {
		whereClause = " WHERE (" + trimmed + ")"
	}

	var orderClause string
	if len(req.Sort) > 0 {
		parts := make([]string, 0, len(req.Sort))
		for _, s := range req.Sort {
			if strings.ContainsRune(s.Column, '\x00') {
				return "", "", 0, fmt.Errorf("sort column contains null byte")
			}
			col := strings.TrimSpace(s.Column)
			if col == "" {
				continue
			}
			if allowedCols != nil && !allowedCols[col] {
				return "", "", 0, fmt.Errorf("unknown sort column %q", col)
			}
			qCol, err := engine.SafeQuoteIdent(col)
			if err != nil {
				return "", "", 0, err
			}
			dir := "ASC"
			if s.Desc {
				dir = "DESC"
			}
			parts = append(parts, qCol+" "+dir)
		}
		if len(parts) > 0 {
			orderClause = " ORDER BY " + strings.Join(parts, ", ")
		}
	}

	// Fetch limit+1 rows so callers can accurately compute HasMore.
	dataSQL = fmt.Sprintf("SELECT %s FROM %s%s%s LIMIT %d OFFSET %d", selectCols, target, whereClause, orderClause, limit+1, offset)
	countSQL = fmt.Sprintf("SELECT COUNT(*) FROM %s%s", target, whereClause)
	return dataSQL, countSQL, limit, nil
}
