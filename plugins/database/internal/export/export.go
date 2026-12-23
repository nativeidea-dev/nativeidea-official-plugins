package export

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// Format identifies a supported result-set export format.
type Format string

const (
	FormatCSV      Format = "csv"
	FormatTSV      Format = "tsv"
	FormatJSON     Format = "json"
	FormatSQL      Format = "sql"
	FormatMarkdown Format = "markdown"
)

// Options configures result-set streaming export.
type Options struct {
	Format        Format
	Engine        model.Engine
	Schema        string
	Table         string
	NullText      string
	IncludeHeader *bool // nil defaults to true
	PrettyJSON    bool
}

func (o Options) includeHeader() bool {
	if o.IncludeHeader == nil {
		return true
	}
	return *o.IncludeHeader
}

// Export streams res to w in the requested format.
func Export(w io.Writer, res *model.QueryResult, opts Options) error {
	if w == nil {
		return errors.New("writer is required")
	}
	if res == nil {
		return errors.New("query result is required")
	}
	switch opts.Format {
	case FormatCSV:
		return WriteCSV(w, res, opts)
	case FormatTSV:
		return WriteTSV(w, res, opts)
	case FormatJSON:
		return WriteJSON(w, res, opts)
	case FormatSQL:
		return WriteSQLInsert(w, res, opts)
	case FormatMarkdown:
		return WriteMarkdown(w, res, opts)
	default:
		return fmt.Errorf("unsupported export format %q", opts.Format)
	}
}

// WriteCSV streams res as RFC 4180 CSV.
func WriteCSV(w io.Writer, res *model.QueryResult, opts Options) error {
	cw := csv.NewWriter(w)
	if opts.includeHeader() && len(res.Columns) > 0 {
		header := make([]string, len(res.Columns))
		for i, c := range res.Columns {
			header[i] = c.Name
		}
		if err := cw.Write(header); err != nil {
			return err
		}
	}
	record := make([]string, len(res.Columns))
	for _, row := range res.Rows {
		for i := range res.Columns {
			if i >= len(row) || row[i].IsNull {
				record[i] = opts.NullText
			} else {
				record[i] = row[i].Display
			}
		}
		if err := cw.Write(record); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WriteTSV streams res as tab-separated values with control-character escaping.
func WriteTSV(w io.Writer, res *model.QueryResult, opts Options) error {
	if opts.includeHeader() && len(res.Columns) > 0 {
		header := make([]string, len(res.Columns))
		for i, c := range res.Columns {
			header[i] = escapeTSVField(c.Name)
		}
		if _, err := io.WriteString(w, strings.Join(header, "\t")+"\n"); err != nil {
			return err
		}
	}
	fields := make([]string, len(res.Columns))
	for _, row := range res.Rows {
		for i := range res.Columns {
			if i >= len(row) || row[i].IsNull {
				fields[i] = escapeTSVField(opts.NullText)
			} else {
				fields[i] = escapeTSVField(row[i].Display)
			}
		}
		if _, err := io.WriteString(w, strings.Join(fields, "\t")+"\n"); err != nil {
			return err
		}
	}
	return nil
}

func escapeTSVField(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		"\t", `\t`,
		"\r", `\r`,
		"\n", `\n`,
	)
	return r.Replace(s)
}

// WriteJSON streams res as a JSON array of objects with typed JSON primitives and real null values.
func WriteJSON(w io.Writer, res *model.QueryResult, opts Options) error {
	if len(res.Rows) == 0 {
		_, err := io.WriteString(w, "[]\n")
		return err
	}
	if _, err := io.WriteString(w, "["); err != nil {
		return err
	}
	if opts.PrettyJSON {
		if _, err := io.WriteString(w, "\n"); err != nil {
			return err
		}
	}

	for rIdx, row := range res.Rows {
		if rIdx > 0 {
			if opts.PrettyJSON {
				if _, err := io.WriteString(w, ",\n"); err != nil {
					return err
				}
			} else {
				if _, err := io.WriteString(w, ","); err != nil {
					return err
				}
			}
		}

		var obj strings.Builder
		if opts.PrettyJSON {
			obj.WriteString("  {")
		} else {
			obj.WriteByte('{')
		}
		for cIdx, col := range res.Columns {
			if cIdx > 0 {
				if opts.PrettyJSON {
					obj.WriteString(", ")
				} else {
					obj.WriteByte(',')
				}
			}
			keyBytes, err := json.Marshal(col.Name)
			if err != nil {
				return err
			}
			obj.Write(keyBytes)
			if opts.PrettyJSON {
				obj.WriteString(": ")
			} else {
				obj.WriteByte(':')
			}

			var cell model.CellValue
			if cIdx < len(row) {
				cell = row[cIdx]
			} else {
				cell = model.NullCell()
			}
			valBytes, err := marshalJSONCell(cell)
			if err != nil {
				return err
			}
			obj.Write(valBytes)
		}
		obj.WriteByte('}')
		if _, err := io.WriteString(w, obj.String()); err != nil {
			return err
		}
	}

	if opts.PrettyJSON {
		_, err := io.WriteString(w, "\n]\n")
		return err
	}
	_, err := io.WriteString(w, "]\n")
	return err
}

func marshalJSONCell(c model.CellValue) ([]byte, error) {
	if c.IsNull {
		return []byte("null"), nil
	}
	switch c.RawKind {
	case model.KindBool:
		if strings.EqualFold(c.Display, "true") {
			return []byte("true"), nil
		}
		if strings.EqualFold(c.Display, "false") {
			return []byte("false"), nil
		}
	case model.KindInt:
		if _, err := strconv.ParseInt(c.Display, 10, 64); err == nil && json.Valid([]byte(c.Display)) {
			return []byte(c.Display), nil
		}
		if _, err := strconv.ParseUint(c.Display, 10, 64); err == nil && json.Valid([]byte(c.Display)) {
			return []byte(c.Display), nil
		}
	case model.KindFloat:
		if f, err := strconv.ParseFloat(c.Display, 64); err == nil && isFiniteJSONNumber(f, c.Display) && json.Valid([]byte(c.Display)) {
			return []byte(c.Display), nil
		}
	case model.KindJSON:
		if !c.Truncated && json.Valid([]byte(c.Display)) {
			return []byte(strings.TrimSpace(c.Display)), nil
		}
	}
	return json.Marshal(c.Display)
}

func isFiniteJSONNumber(f float64, raw string) bool {
	if f != f { // NaN
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(raw))
	if strings.Contains(lower, "inf") || strings.Contains(lower, "nan") {
		return false
	}
	return true
}

// WriteSQLInsert streams dialect-escaped INSERT INTO statements for each row.
func WriteSQLInsert(w io.Writer, res *model.QueryResult, opts Options) error {
	tableName := strings.TrimSpace(opts.Table)
	schemaName := strings.TrimSpace(opts.Schema)
	if tableName == "" && res.EditableTable != nil {
		tableName = res.EditableTable.Table
		if schemaName == "" {
			schemaName = res.EditableTable.Schema
		}
	}
	if tableName == "" {
		tableName = "table_name"
	}
	engine := opts.Engine
	if !engine.Valid() {
		engine = model.EnginePostgres
	}

	qTable := engine.QuoteTable(schemaName, tableName)
	qCols := make([]string, len(res.Columns))
	for i, c := range res.Columns {
		qCols[i] = engine.QuoteIdent(c.Name)
	}
	prefix := fmt.Sprintf("INSERT INTO %s (%s) VALUES (", qTable, strings.Join(qCols, ", "))

	vals := make([]string, len(res.Columns))
	for _, row := range res.Rows {
		for i := range res.Columns {
			if i >= len(row) {
				vals[i] = "NULL"
			} else {
				vals[i] = formatSQLLiteral(row[i], engine)
			}
		}
		if _, err := io.WriteString(w, prefix+strings.Join(vals, ", ")+");\n"); err != nil {
			return err
		}
	}
	return nil
}

func formatSQLLiteral(c model.CellValue, engine model.Engine) string {
	if c.IsNull {
		return "NULL"
	}
	switch c.RawKind {
	case model.KindInt:
		if _, err := strconv.ParseInt(c.Display, 10, 64); err == nil {
			return c.Display
		}
		if _, err := strconv.ParseUint(c.Display, 10, 64); err == nil {
			return c.Display
		}
	case model.KindFloat:
		if f, err := strconv.ParseFloat(c.Display, 64); err == nil && isFiniteJSONNumber(f, c.Display) {
			return c.Display
		}
	case model.KindBool:
		if strings.EqualFold(c.Display, "true") {
			if engine == model.EngineSQLite {
				return "1"
			}
			return "TRUE"
		}
		if strings.EqualFold(c.Display, "false") {
			if engine == model.EngineSQLite {
				return "0"
			}
			return "FALSE"
		}
	case model.KindBytes:
		if strings.HasPrefix(c.Display, "0x") || strings.HasPrefix(c.Display, "0X") {
			hexPart := c.Display[2:]
			if isValidEvenHex(hexPart) {
				switch engine {
				case model.EnginePostgres:
					return `'\x` + hexPart + `'`
				default:
					return "X'" + hexPart + "'"
				}
			}
		}
	}
	return formatSQLStringLiteral(c.Display, engine)
}

func isValidEvenHex(s string) bool {
	if len(s) == 0 || len(s)%2 != 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isHex := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func formatSQLStringLiteral(s string, engine model.Engine) string {
	if !strings.ContainsRune(s, '\x00') {
		escaped := strings.ReplaceAll(s, "'", "''")
		if engine == model.EngineMySQL {
			escaped = strings.ReplaceAll(escaped, `\`, `\\`)
		}
		return "'" + escaped + "'"
	}
	switch engine {
	case model.EngineMySQL:
		escaped := strings.ReplaceAll(s, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, "'", "''")
		escaped = strings.ReplaceAll(escaped, "\x00", `\0`)
		return "'" + escaped + "'"
	case model.EngineSQLite:
		return joinNullParts(s, "char(0)")
	default:
		return joinNullParts(s, "chr(0)")
	}
}

func joinNullParts(s, zeroExpr string) string {
	parts := strings.Split(s, "\x00")
	var out []string
	for i, p := range parts {
		if p != "" {
			out = append(out, "'"+strings.ReplaceAll(p, "'", "''")+"'")
		}
		if i < len(parts)-1 {
			out = append(out, zeroExpr)
		}
	}
	if len(out) == 0 {
		return "''"
	}
	return strings.Join(out, " || ")
}

// WriteMarkdown streams res as a GitHub-flavored Markdown table.
func WriteMarkdown(w io.Writer, res *model.QueryResult, opts Options) error {
	if len(res.Columns) == 0 {
		return nil
	}
	nullText := opts.NullText
	if nullText == "" {
		nullText = "NULL"
	}

	headers := make([]string, len(res.Columns))
	seps := make([]string, len(res.Columns))
	for i, c := range res.Columns {
		headers[i] = escapeMarkdownCell(c.Name)
		seps[i] = "---"
	}
	if _, err := io.WriteString(w, "| "+strings.Join(headers, " | ")+" |\n"); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "| "+strings.Join(seps, " | ")+" |\n"); err != nil {
		return err
	}

	cells := make([]string, len(res.Columns))
	for _, row := range res.Rows {
		for i := range res.Columns {
			if i >= len(row) || row[i].IsNull {
				cells[i] = escapeMarkdownCell(nullText)
			} else {
				cells[i] = escapeMarkdownCell(row[i].Display)
			}
		}
		if _, err := io.WriteString(w, "| "+strings.Join(cells, " | ")+" |\n"); err != nil {
			return err
		}
	}
	return nil
}

func escapeMarkdownCell(s string) string {
	r := strings.NewReplacer(
		"|", `\|`,
		"\r\n", "<br>",
		"\n", "<br>",
		"\r", "<br>",
	)
	return r.Replace(s)
}
