package sqlengine

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// GeneratedDML contains strictly parameterized DML statements ready for transactional
// execution alongside a human-readable SQL preview for user review.
type GeneratedDML struct {
	Statements []driver.ParameterizedStmt
	PreviewSQL string
}

// GenerateDML builds dialect-aware parameterized UPDATE, INSERT, and DELETE statements
// from a GridEditDelta and EditableTableMeta. Refuses edits when meta has no primary key / rowid.
func GenerateDML(engine model.Engine, meta *model.EditableTableMeta, delta model.GridEditDelta) (*GeneratedDML, error) {
	if meta == nil || strings.TrimSpace(meta.Table) == "" || len(meta.KeyColumns) == 0 {
		return nil, driver.ErrNotEditable
	}
	if delta.IsEmpty() {
		return &GeneratedDML{}, nil
	}

	knownCols := make(map[string]bool, len(meta.Columns))
	for _, c := range meta.Columns {
		knownCols[c.Name] = true
	}
	validateCol := func(col string) error {
		if strings.TrimSpace(col) == "" {
			return errors.New("column name must not be empty")
		}
		if len(knownCols) > 0 && !knownCols[col] {
			return fmt.Errorf("unknown column %q on table %s", col, meta.Table)
		}
		return nil
	}

	qTable := engine.QuoteTable(meta.Schema, meta.Table)
	var stmts []driver.ParameterizedStmt
	var previews []string

	// 1. Group modified cells by RowIndex to emit one UPDATE per modified row.
	if len(delta.ModifiedCells) > 0 {
		type rowUpdate struct {
			rowIdx int
			keys   map[string]model.CellValue
			edits  map[string]model.CellEdit
		}
		byRow := make(map[int]*rowUpdate)
		var rowOrder []int
		for _, ce := range delta.ModifiedCells {
			if err := validateCol(ce.Column); err != nil {
				return nil, err
			}
			ru, ok := byRow[ce.RowIndex]
			if !ok {
				ru = &rowUpdate{
					rowIdx: ce.RowIndex,
					keys:   ce.KeyValues,
					edits:  make(map[string]model.CellEdit),
				}
				byRow[ce.RowIndex] = ru
				rowOrder = append(rowOrder, ce.RowIndex)
			}
			if len(ru.keys) == 0 && len(ce.KeyValues) > 0 {
				ru.keys = ce.KeyValues
			}
			ru.edits[ce.Column] = ce
		}
		sort.Ints(rowOrder)

		for _, rIdx := range rowOrder {
			ru := byRow[rIdx]
			cols := make([]string, 0, len(ru.edits))
			for c := range ru.edits {
				cols = append(cols, c)
			}
			sort.Strings(cols)

			var setParts []string
			var previewSetParts []string
			var args []any
			paramIdx := 1

			for _, col := range cols {
				ce := ru.edits[col]
				qCol := engine.QuoteIdent(col)
				if ce.SetNull {
					setParts = append(setParts, qCol+" = NULL")
					previewSetParts = append(previewSetParts, qCol+" = NULL")
				} else {
					setParts = append(setParts, fmt.Sprintf("%s = %s", qCol, engine.Placeholder(paramIdx)))
					previewSetParts = append(previewSetParts, fmt.Sprintf("%s = %s", qCol, formatSQLPreviewLiteral(ce.Value, model.KindString)))
					args = append(args, ce.Value)
					paramIdx++
				}
			}

			whereSQL, previewWhereSQL, whereArgs, err := buildKeyWhere(engine, meta.KeyColumns, ru.keys, paramIdx)
			if err != nil {
				return nil, fmt.Errorf("row %d update key: %w", rIdx, err)
			}
			args = append(args, whereArgs...)

			sqlStmt := fmt.Sprintf("UPDATE %s SET %s WHERE %s", qTable, strings.Join(setParts, ", "), whereSQL)
			previewStmt := fmt.Sprintf("UPDATE %s SET %s WHERE %s;", qTable, strings.Join(previewSetParts, ", "), previewWhereSQL)
			stmts = append(stmts, driver.ParameterizedStmt{SQL: sqlStmt, Args: args})
			previews = append(previews, previewStmt)
		}
	}

	// 2. Emit INSERT statements for staged rows.
	for i, ins := range delta.InsertedRows {
		colSet := make(map[string]struct{}, len(ins.Values)+len(ins.NullColumns))
		for c := range ins.Values {
			colSet[c] = struct{}{}
		}
		for c, isNull := range ins.NullColumns {
			if isNull {
				colSet[c] = struct{}{}
			}
		}
		if len(colSet) == 0 {
			return nil, fmt.Errorf("inserted row %d has no columns", i)
		}
		cols := make([]string, 0, len(colSet))
		for c := range colSet {
			if err := validateCol(c); err != nil {
				return nil, err
			}
			cols = append(cols, c)
		}
		sort.Strings(cols)

		qCols := make([]string, len(cols))
		placeholders := make([]string, len(cols))
		previewVals := make([]string, len(cols))
		var args []any
		paramIdx := 1

		for idx, c := range cols {
			qCols[idx] = engine.QuoteIdent(c)
			if ins.NullColumns[c] {
				placeholders[idx] = "NULL"
				previewVals[idx] = "NULL"
			} else {
				val := ins.Values[c]
				placeholders[idx] = engine.Placeholder(paramIdx)
				previewVals[idx] = formatSQLPreviewLiteral(val, model.KindString)
				args = append(args, val)
				paramIdx++
			}
		}

		sqlStmt := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", qTable, strings.Join(qCols, ", "), strings.Join(placeholders, ", "))
		previewStmt := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s);", qTable, strings.Join(qCols, ", "), strings.Join(previewVals, ", "))
		stmts = append(stmts, driver.ParameterizedStmt{SQL: sqlStmt, Args: args})
		previews = append(previews, previewStmt)
	}

	// 3. Emit DELETE statements for staged deletions.
	for _, del := range delta.DeletedRows {
		whereSQL, previewWhereSQL, whereArgs, err := buildKeyWhere(engine, meta.KeyColumns, del.KeyValues, 1)
		if err != nil {
			return nil, fmt.Errorf("row %d delete key: %w", del.RowIndex, err)
		}
		sqlStmt := fmt.Sprintf("DELETE FROM %s WHERE %s", qTable, whereSQL)
		previewStmt := fmt.Sprintf("DELETE FROM %s WHERE %s;", qTable, previewWhereSQL)
		stmts = append(stmts, driver.ParameterizedStmt{SQL: sqlStmt, Args: whereArgs})
		previews = append(previews, previewStmt)
	}

	return &GeneratedDML{
		Statements: stmts,
		PreviewSQL: strings.Join(previews, "\n"),
	}, nil
}

func buildKeyWhere(engine model.Engine, keyColumns []string, keyValues map[string]model.CellValue, startParam int) (sqlClause string, previewClause string, args []any, err error) {
	if len(keyValues) == 0 {
		return "", "", nil, errors.New("missing key values for row")
	}
	parts := make([]string, 0, len(keyColumns))
	previewParts := make([]string, 0, len(keyColumns))
	paramIdx := startParam

	for _, kc := range keyColumns {
		kv, ok := keyValues[kc]
		if !ok {
			return "", "", nil, fmt.Errorf("missing key value for column %q", kc)
		}
		qCol := engine.QuoteIdent(kc)
		if kv.IsNull {
			parts = append(parts, qCol+" IS NULL")
			previewParts = append(previewParts, qCol+" IS NULL")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s = %s", qCol, engine.Placeholder(paramIdx)))
		previewParts = append(previewParts, fmt.Sprintf("%s = %s", qCol, formatSQLPreviewLiteral(kv.Display, kv.RawKind)))
		args = append(args, typedKeyArg(kv))
		paramIdx++
	}
	return strings.Join(parts, " AND "), strings.Join(previewParts, " AND "), args, nil
}

func typedKeyArg(cv model.CellValue) any {
	switch cv.RawKind {
	case model.KindInt:
		if n, err := strconv.ParseInt(cv.Display, 10, 64); err == nil {
			return n
		}
	case model.KindFloat:
		if f, err := strconv.ParseFloat(cv.Display, 64); err == nil {
			return f
		}
	case model.KindBool:
		if b, err := strconv.ParseBool(cv.Display); err == nil {
			return b
		}
	}
	return cv.Display
}

func formatSQLPreviewLiteral(val string, kind model.RawKind) string {
	switch kind {
	case model.KindInt, model.KindFloat:
		if _, err := strconv.ParseFloat(val, 64); err == nil {
			return val
		}
	case model.KindBool:
		if strings.EqualFold(val, "true") {
			return "TRUE"
		}
		if strings.EqualFold(val, "false") {
			return "FALSE"
		}
	}
	return "'" + strings.ReplaceAll(val, "'", "''") + "'"
}
