package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// Data grid node and action identifiers shared by Database Output and Table Data Editor tabs.
const (
	GridActPrevPage       = "grid_prev_page"
	GridActNextPage       = "grid_next_page"
	GridActPageSize       = "grid_page_size"
	GridActRefresh        = "grid_refresh"
	GridActWhereFilter    = "grid_where_filter"
	GridActAddRow         = "grid_add_row"
	GridActDeleteRow      = "grid_delete_row"
	GridActSetNull        = "grid_set_null"
	GridActPreviewSQL     = "grid_preview_sql"
	GridActSubmit         = "grid_submit"
	GridActRevert         = "grid_revert"
	GridActExportFormat   = "grid_export_format"
	GridActExport         = "grid_export"
	GridActToggleInsp     = "grid_toggle_inspector"
	GridActRedisEditTTL   = "grid_redis_edit_ttl"
	GridActRedisDeleteKey = "grid_redis_delete_key"

	// DataTable context menu IDs.
	GridMenuCopyCell   = "copy_cell"
	GridMenuSetNull    = "set_null"
	GridMenuDeleteRow  = "delete_row"
	GridMenuExportCSV  = "export_csv"
	GridMenuExportJSON = "export_json"
	GridMenuExportSQL  = "export_sql"
)

// GridState models a paginated, optionally editable data grid and its value inspector.
type GridState struct {
	TableNodeID          string
	Result               *model.QueryResult
	Delta                model.GridEditDelta
	PageSize             int
	Sort                 *pluginapi.ViewTableSort
	WhereFilter          string
	ShowWhereFilter      bool
	AllowSort            bool
	ReadOnly             bool
	Loading              bool
	ExportFormat         string // "CSV" | "TSV" | "JSON" | "SQL INSERT" | "Markdown"
	ShowInspector        bool
	SelectedRow          int
	SelectedCol          int
	HasSelection         bool
	IncludeInlineToolbar bool
	ColorTag             string
	IsRedisKey           bool
	InfoBadge            string
}

// CanEdit reports whether inline DML editing is permitted for state and, if not, why.
func (s GridState) CanEdit(msg i18n.Messages) (bool, string) {
	if s.ReadOnly {
		return false, "Disabled: connection is read-only"
	}
	if s.Result == nil || s.Result.EditableTable == nil || len(s.Result.EditableTable.KeyColumns) == 0 {
		return false, msg.T(i18n.KeyErrNotEditable)
	}
	return true, ""
}

// BuildGridToolbar constructs the pagination, filter, inline editing, and export toolbar.
func BuildGridToolbar(state GridState, msg i18n.Messages) []pluginapi.ViewToolbarItem {
	pageSize := state.PageSize
	if pageSize <= 0 {
		pageSize = model.DefaultPageSize
	}

	var offset int64
	var rowCount int
	var hasMore bool
	var totalRows int64 = -1
	if state.Result != nil {
		offset = state.Result.PageOffset
		rowCount = len(state.Result.Rows)
		hasMore = state.Result.HasMore
		totalRows = state.Result.TotalRows
	}

	pageSummary := "0 rows"
	if rowCount > 0 {
		start := offset + 1
		end := offset + int64(rowCount)
		if totalRows >= 0 {
			pageSummary = fmt.Sprintf("%d–%d / %d", start, end, totalRows)
		} else {
			pageSummary = fmt.Sprintf("%d–%d", start, end)
		}
	}

	canEdit, editDisabledReason := state.CanEdit(msg)
	hasEdits := !state.Delta.IsEmpty()

	editTip := func(normal string) string {
		if !canEdit {
			return editDisabledReason
		}
		return normal
	}

	exportFmt := state.ExportFormat
	if exportFmt == "" {
		exportFmt = "CSV"
	}

	items := []pluginapi.ViewToolbarItem{
		{
			ID:       GridActPrevPage,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    "Prev",
			Tooltip:  msg.T(i18n.KeyGridPrevPage),
			Disabled: state.Loading || offset <= 0,
		},
		{
			ID:    "grid_page_badge",
			Kind:  pluginapi.ToolbarItemBadge,
			Label: pageSummary,
		},
		{
			ID:       GridActNextPage,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    "Next",
			Tooltip:  msg.T(i18n.KeyGridNextPage),
			Disabled: state.Loading || (!hasMore && (totalRows < 0 || offset+int64(rowCount) >= totalRows)),
		},
		{
			ID:      GridActPageSize,
			Kind:    pluginapi.ToolbarItemSelect,
			Label:   "Size",
			Tooltip: msg.T(i18n.KeyDialogFieldPageSize),
			Value:   strconv.Itoa(pageSize),
			Options: []string{"100", "500", "1000"},
		},
		{
			ID:       GridActRefresh,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyExplorerRefresh),
			Tooltip:  msg.T(i18n.KeyExplorerRefresh),
			Disabled: state.Loading,
		},
	}

	if state.ShowWhereFilter {
		items = append(items,
			pluginapi.ViewToolbarItem{Kind: pluginapi.ToolbarItemSeparator},
			pluginapi.ViewToolbarItem{
				ID:          GridActWhereFilter,
				Kind:        pluginapi.ToolbarItemInput,
				Label:       "WHERE",
				Value:       state.WhereFilter,
				Placeholder: msg.T(i18n.KeyGridFilterPlaceholder),
			},
		)
	}

	items = append(items,
		pluginapi.ViewToolbarItem{Kind: pluginapi.ToolbarItemSeparator},
		pluginapi.ViewToolbarItem{
			ID:       GridActAddRow,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    "+",
			Tooltip:  editTip(msg.T(i18n.KeyGridAddRow)),
			Disabled: !canEdit || state.Loading,
		},
		pluginapi.ViewToolbarItem{
			ID:       GridActDeleteRow,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    "-",
			Tooltip:  editTip(msg.T(i18n.KeyGridDeleteRow)),
			Disabled: !canEdit || state.Loading || !state.HasSelection,
		},
		pluginapi.ViewToolbarItem{
			ID:       GridActSetNull,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyGridSetNull),
			Tooltip:  editTip(msg.T(i18n.KeyGridSetNull)),
			Disabled: !canEdit || state.Loading || !state.HasSelection,
		},
		pluginapi.ViewToolbarItem{
			ID:       GridActPreviewSQL,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyGridPreviewDML),
			Tooltip:  editTip(msg.T(i18n.KeyGridPreviewDML)),
			Disabled: !canEdit || !hasEdits,
		},
		pluginapi.ViewToolbarItem{
			ID:       GridActSubmit,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyGridSubmitEdits),
			Tooltip:  editTip(msg.T(i18n.KeyGridSubmitEdits)),
			Primary:  hasEdits,
			Disabled: !canEdit || !hasEdits || state.Loading,
		},
		pluginapi.ViewToolbarItem{
			ID:       GridActRevert,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyGridRevertEdits),
			Tooltip:  editTip(msg.T(i18n.KeyGridRevertEdits)),
			Disabled: !canEdit || !hasEdits,
		},
		pluginapi.ViewToolbarItem{Kind: pluginapi.ToolbarItemSeparator},
		pluginapi.ViewToolbarItem{
			ID:      GridActExportFormat,
			Kind:    pluginapi.ToolbarItemSelect,
			Label:   "Format",
			Value:   exportFmt,
			Options: []string{"CSV", "TSV", "JSON", "SQL INSERT", "Markdown"},
		},
		pluginapi.ViewToolbarItem{
			ID:       GridActExport,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyGridExport),
			Tooltip:  msg.T(i18n.KeyGridExport),
			Disabled: state.Result == nil || len(state.Result.Columns) == 0,
		},
		pluginapi.ViewToolbarItem{
			ID:      GridActToggleInsp,
			Kind:    pluginapi.ToolbarItemToggle,
			Label:   "Inspector",
			Tooltip: msg.T(i18n.KeyGridValueInspector),
			Active:  state.ShowInspector,
		},
	)

	if state.IsRedisKey {
		items = append(items,
			pluginapi.ViewToolbarItem{Kind: pluginapi.ToolbarItemSeparator},
			pluginapi.ViewToolbarItem{
				ID:       GridActRedisEditTTL,
				Kind:     pluginapi.ToolbarItemButton,
				Label:    msg.T(i18n.KeyRedisEditTTL),
				Tooltip:  editTip(msg.T(i18n.KeyRedisEditTTL)),
				Disabled: state.ReadOnly || state.Loading,
			},
			pluginapi.ViewToolbarItem{
				ID:       GridActRedisDeleteKey,
				Kind:     pluginapi.ToolbarItemButton,
				Label:    msg.T(i18n.KeyRedisDeleteKey),
				Tooltip:  editTip(msg.T(i18n.KeyRedisDeleteKey)),
				Danger:   true,
				Disabled: state.ReadOnly || state.Loading,
			},
		)
	}

	if state.InfoBadge != "" {
		items = append(items, pluginapi.ViewToolbarItem{
			ID:    "grid_info_badge",
			Kind:  pluginapi.ToolbarItemBadge,
			Label: state.InfoBadge,
		})
	}

	if badge, ok := EnvTagToolbarBadge(state.ColorTag, msg); ok {
		items = append(items, badge)
	}

	return items
}

// BuildDataTable converts a GridState (including pending inline edit highlights) into a ViewDataTable.
func BuildDataTable(state GridState, msg i18n.Messages) pluginapi.ViewDataTable {
	canEdit, _ := state.CanEdit(msg)

	dt := pluginapi.ViewDataTable{
		RowHeader:   true,
		CellSelect:  true,
		MultiSelect: true,
		Editable:    canEdit,
		Loading:     state.Loading,
		Sort:        state.Sort,
		EmptyText:   "No rows returned.",
		ContextMenu: []pluginapi.ViewMenuItem{
			{ID: GridMenuCopyCell, Label: "Copy Cell Value"},
			{ID: GridMenuSetNull, Label: msg.T(i18n.KeyGridSetNull), Disabled: !canEdit},
			{ID: GridMenuDeleteRow, Label: msg.T(i18n.KeyGridDeleteRow), Disabled: !canEdit, Danger: true},
			{Separator: true},
			{ID: GridMenuExportCSV, Label: msg.T(i18n.KeyGridExportCSV)},
			{ID: GridMenuExportJSON, Label: msg.T(i18n.KeyGridExportJSON)},
			{ID: GridMenuExportSQL, Label: msg.T(i18n.KeyGridExportSQL)},
		},
	}

	if state.Result == nil {
		return dt
	}

	dt.PageOffset = int(state.Result.PageOffset)
	if state.Result.TotalRows >= 0 {
		dt.TotalRows = int(state.Result.TotalRows)
	} else if state.Result.HasMore {
		dt.TotalRows = int(state.Result.PageOffset) + len(state.Result.Rows) + 1
	} else {
		dt.TotalRows = int(state.Result.PageOffset) + len(state.Result.Rows)
	}

	cols := make([]pluginapi.ViewTableColumn, len(state.Result.Columns))
	for i, c := range state.Result.Columns {
		title := c.Name
		if c.PrimaryKey {
			title = "🔑 " + c.Name
		}
		cols[i] = pluginapi.ViewTableColumn{
			Key:       c.Name,
			Title:     title,
			TypeLabel: c.DataType,
			Align:     inferColumnAlign(c.DataType),
			Sortable:  state.AllowSort,
			Editable:  canEdit && c.Editable,
		}
	}
	dt.Columns = cols

	// Index modified cells and deleted rows for O(1) overlay rendering.
	type cellCoord struct {
		row int
		col string
	}
	modMap := make(map[cellCoord]model.CellEdit, len(state.Delta.ModifiedCells))
	for _, ce := range state.Delta.ModifiedCells {
		modMap[cellCoord{row: ce.RowIndex, col: ce.Column}] = ce
	}
	delRows := make(map[int]bool, len(state.Delta.DeletedRows))
	for _, dr := range state.Delta.DeletedRows {
		delRows[dr.RowIndex] = true
	}

	rows := make([][]pluginapi.ViewTableCell, 0, len(state.Result.Rows)+len(state.Delta.InsertedRows))
	for rIdx, srcRow := range state.Result.Rows {
		outRow := make([]pluginapi.ViewTableCell, len(state.Result.Columns))
		isDeleted := delRows[rIdx]
		for cIdx, colMeta := range state.Result.Columns {
			var cell model.CellValue
			if cIdx < len(srcRow) {
				cell = srcRow[cIdx]
			} else {
				cell = model.NullCell()
			}
			vCell := pluginapi.ViewTableCell{
				Value:  cell.Display,
				IsNull: cell.IsNull,
			}
			if cell.Truncated {
				vCell.Tooltip = msg.T(i18n.KeyGridCellTruncated, cell.OriginalBytes)
			}
			if ce, modified := modMap[cellCoord{row: rIdx, col: colMeta.Name}]; modified {
				vCell.IsNull = ce.SetNull
				if ce.SetNull {
					vCell.Value = ""
				} else {
					vCell.Value = ce.Value
				}
				vCell.State = pluginapi.TableCellStateModified
			}
			if isDeleted {
				vCell.State = pluginapi.TableCellStateDeleted
			}
			outRow[cIdx] = vCell
		}
		rows = append(rows, outRow)
	}

	// Append staged newly inserted rows at the bottom.
	for _, ins := range state.Delta.InsertedRows {
		outRow := make([]pluginapi.ViewTableCell, len(state.Result.Columns))
		for cIdx, colMeta := range state.Result.Columns {
			isNull := ins.NullColumns[colMeta.Name]
			val := ins.Values[colMeta.Name]
			if !isNull && val == "" {
				if _, present := ins.Values[colMeta.Name]; !present {
					isNull = true
				}
			}
			outRow[cIdx] = pluginapi.ViewTableCell{
				Value:  val,
				IsNull: isNull,
				State:  pluginapi.TableCellStateInserted,
			}
		}
		rows = append(rows, outRow)
	}

	dt.Rows = rows
	return dt
}

// BuildGridView builds the full grid view node (optional inline toolbar + DataTable + collapsible Value Inspector).
func BuildGridView(state GridState, msg i18n.Messages) pluginapi.ViewNode {
	tableID := state.TableNodeID
	if tableID == "" {
		tableID = "result_table"
	}
	dt := BuildDataTable(state, msg)
	tableNode := pluginapi.ViewNode{
		ID:    tableID,
		Type:  pluginapi.NodeDataTable,
		Table: &dt,
	}

	var mainNode pluginapi.ViewNode
	if state.ShowInspector {
		inspNode := buildValueInspectorNode(state, msg)
		mainNode = pluginapi.ViewNode{
			ID:        tableID + "_split",
			Type:      pluginapi.NodeSplit,
			Direction: pluginapi.SplitHorizontal,
			Ratio:     0.72,
			First:     &tableNode,
			Second:    &inspNode,
		}
	} else {
		mainNode = tableNode
	}

	if !state.IncludeInlineToolbar {
		return mainNode
	}

	return pluginapi.ViewNode{
		ID:   tableID + "_container",
		Type: pluginapi.NodeColumn,
		Children: []pluginapi.ViewNode{
			{
				ID:           tableID + "_toolbar",
				Type:         pluginapi.NodeToolbar,
				ToolbarItems: BuildGridToolbar(state, msg),
			},
			mainNode,
		},
	}
}

func buildValueInspectorNode(state GridState, msg i18n.Messages) pluginapi.ViewNode {
	title := msg.T(i18n.KeyGridValueInspector)
	subtitle := "Select a cell to inspect its full value."
	lang := "text"
	content := ""

	if state.HasSelection && state.Result != nil &&
		state.SelectedCol >= 0 && state.SelectedCol < len(state.Result.Columns) {
		col := state.Result.Columns[state.SelectedCol]
		subtitle = fmt.Sprintf("%s (%s)", col.Name, col.DataType)

		var cell model.CellValue
		found := false
		if state.SelectedRow >= 0 && state.SelectedRow < len(state.Result.Rows) {
			row := state.Result.Rows[state.SelectedRow]
			if state.SelectedCol < len(row) {
				cell = row[state.SelectedCol]
				found = true
			}
		} else if insIdx := state.SelectedRow - len(state.Result.Rows); insIdx >= 0 && insIdx < len(state.Delta.InsertedRows) {
			ins := state.Delta.InsertedRows[insIdx]
			if ins.NullColumns[col.Name] {
				cell = model.NullCell()
			} else {
				cell = model.CellValue{Display: ins.Values[col.Name], RawKind: model.KindString}
			}
			found = true
		}

		// Overlay pending modified cell value if present.
		for _, ce := range state.Delta.ModifiedCells {
			if ce.RowIndex == state.SelectedRow && ce.Column == col.Name {
				if ce.SetNull {
					cell = model.NullCell()
				} else {
					cell = model.CellValue{Display: ce.Value, RawKind: model.KindString}
				}
				found = true
			}
		}

		if found {
			if cell.IsNull {
				content = "NULL"
			} else {
				content, lang = prettyFormatCellValue(cell)
				if cell.Truncated {
					subtitle += " · " + msg.T(i18n.KeyGridCellTruncated, cell.OriginalBytes)
				}
			}
		}
	}

	return pluginapi.ViewNode{
		ID:   state.TableNodeID + "_inspector",
		Type: pluginapi.NodeColumn,
		Children: []pluginapi.ViewNode{
			{
				Type:     pluginapi.NodeHeading,
				Text:     title,
				Subtitle: subtitle,
			},
			{
				ID:       state.TableNodeID + "_inspector_code",
				Type:     pluginapi.NodeCode,
				Language: lang,
				Value:    content,
				ReadOnly: true,
			},
		},
	}
}

func prettyFormatCellValue(cell model.CellValue) (string, string) {
	trimmed := strings.TrimSpace(cell.Display)
	if (cell.RawKind == model.KindJSON || strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) &&
		!cell.Truncated && json.Valid([]byte(trimmed)) {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, []byte(trimmed), "", "  "); err == nil {
			return pretty.String(), "json"
		}
	}
	return cell.Display, "text"
}

func inferColumnAlign(dataType string) string {
	upper := strings.ToUpper(strings.TrimSpace(dataType))
	for _, numHint := range []string{"INT", "FLOAT", "DOUBLE", "DECIMAL", "NUMERIC", "REAL", "SERIAL", "BIGINT", "SMALLINT"} {
		if strings.Contains(upper, numHint) {
			return pluginapi.TableAlignRight
		}
	}
	return pluginapi.TableAlignLeft
}
