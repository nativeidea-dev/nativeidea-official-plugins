package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/assets"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/export"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/sqlengine"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/ui"
)

func tableEditorTabID(dsID, schema, table string) string {
	return fmt.Sprintf("table:%s:%s:%s", dsID, schema, table)
}

func (c *databaseController) openTableEditorTab(dsID, schema, table string) {
	ds, ok := c.getDataSource(dsID)
	if !ok {
		return
	}
	tabID := tableEditorTabID(dsID, schema, table)
	msg := c.messages()

	c.mu.Lock()
	pageSize := ds.DefaultPageSize
	if pageSize <= 0 {
		pageSize = c.settings.DefaultPageSize
	}
	tab := &tableTabState{
		TabID:        tabID,
		DataSourceID: dsID,
		Schema:       schema,
		Table:        table,
		Grid: ui.GridState{
			TableNodeID:          "table_grid",
			PageSize:             pageSize,
			ShowWhereFilter:      true,
			AllowSort:            true,
			ReadOnly:             ds.ReadOnly,
			Loading:              true,
			ExportFormat:         "CSV",
			ShowInspector:        true,
			IncludeInlineToolbar: false,
		},
	}
	c.tableTabs[tabID] = tab
	gridSnap := tab.Grid
	c.mu.Unlock()

	title := table
	if schema != "" {
		title = schema + "." + table
	}
	_, err := c.client.OpenEditorTab(pluginapi.OpenEditorTabRequest{
		ID:         tabID,
		Title:      title,
		Subtitle:   ds.Name,
		IconSVG:    assets.NodeTableSVG,
		LayoutMode: pluginapi.LayoutModeFill,
		Toolbar:    ui.BuildGridToolbar(gridSnap, msg),
		Root:       ui.BuildGridView(gridSnap, msg),
		Focus:      true,
	}, func(ev pluginapi.ViewEvent) error {
		return c.handleTableTabEvent(tabID, ev)
	})
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}

	c.goAsync(func(ctx context.Context) {
		c.loadTableTabPage(ctx, tabID)
	})
}

func (c *databaseController) loadTableTabPage(ctx context.Context, tabID string) {
	c.mu.RLock()
	tab, ok := c.tableTabs[tabID]
	if !ok {
		c.mu.RUnlock()
		return
	}
	dsID := tab.DataSourceID
	req := driver.TablePageRequest{
		Schema:       tab.Schema,
		Table:        tab.Table,
		Limit:        tab.Grid.PageSize,
		Offset:       tab.PageOffset,
		Sort:         append([]driver.SortSpec(nil), tab.SortSpec...),
		WhereFilter:  tab.Grid.WhereFilter,
		MaxCellBytes: c.settings.MaxCellPreviewBytes,
	}
	c.mu.RUnlock()

	sess, _, err := c.ensureSession(ctx, dsID)
	if err != nil {
		c.setTableTabLoading(tabID, false)
		c.showErrorBalloon(err.Error())
		return
	}

	res, err := sess.QueryTablePage(ctx, req)
	if err != nil {
		c.setTableTabLoading(tabID, false)
		c.showErrorBalloon(err.Error())
		return
	}

	c.mu.Lock()
	tab, ok = c.tableTabs[tabID]
	if !ok {
		c.mu.Unlock()
		return
	}
	tab.Grid.Result = res
	tab.Grid.Loading = false
	tab.Grid.Delta = model.GridEditDelta{}
	gridSnap := tab.Grid
	c.mu.Unlock()

	c.pushTableTabIncremental(tabID, gridSnap, false)
}

func (c *databaseController) setTableTabLoading(tabID string, loading bool) {
	c.mu.Lock()
	tab, ok := c.tableTabs[tabID]
	if !ok {
		c.mu.Unlock()
		return
	}
	tab.Grid.Loading = loading
	gridSnap := tab.Grid
	c.mu.Unlock()
	c.pushTableTabIncremental(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
}

func (c *databaseController) pushTableTabIncremental(tabID string, grid ui.GridState, dirty bool) {
	if c.client == nil {
		return
	}
	msg := c.messages()
	_ = c.client.UpdateDataTable(pluginapi.UpdateDataTableRequest{
		SurfaceKind: pluginapi.SurfaceKindEditorTab,
		SurfaceID:   tabID,
		NodeID:      grid.TableNodeID,
		Table:       ui.BuildDataTable(grid, msg),
	})
	_ = c.client.UpdateEditorTab(pluginapi.UpdateEditorTabRequest{
		ID:            tabID,
		Dirty:         &dirty,
		Toolbar:       ui.BuildGridToolbar(grid, msg),
		UpdateToolbar: true,
	})
}

func (c *databaseController) pushTableTabFull(tabID string, grid ui.GridState, dirty bool) {
	if c.client == nil {
		return
	}
	msg := c.messages()
	root := ui.BuildGridView(grid, msg)
	_ = c.client.UpdateEditorTab(pluginapi.UpdateEditorTabRequest{
		ID:            tabID,
		Dirty:         &dirty,
		Toolbar:       ui.BuildGridToolbar(grid, msg),
		UpdateToolbar: true,
		Root:          &root,
	})
}

func (c *databaseController) handleTableTabEvent(tabID string, ev pluginapi.ViewEvent) error {
	switch ev.EventType {
	case pluginapi.ViewEventClosed:
		c.mu.Lock()
		delete(c.tableTabs, tabID)
		c.mu.Unlock()
		return nil

	case pluginapi.ViewEventSort:
		if ev.ColumnKey == "" {
			return nil
		}
		c.mu.Lock()
		tab, ok := c.tableTabs[tabID]
		if !ok {
			c.mu.Unlock()
			return nil
		}
		tab.SortSpec = []driver.SortSpec{{Column: ev.ColumnKey, Desc: ev.Descending}}
		tab.Grid.Sort = &pluginapi.ViewTableSort{ColumnKey: ev.ColumnKey, Descending: ev.Descending}
		tab.PageOffset = 0
		tab.Grid.Loading = true
		gridSnap := tab.Grid
		c.mu.Unlock()

		c.pushTableTabIncremental(tabID, gridSnap, false)
		c.goAsync(func(ctx context.Context) {
			c.loadTableTabPage(ctx, tabID)
		})
		return nil

	case pluginapi.ViewEventLoadMore:
		c.stepTableTabPage(tabID, 1)
		return nil

	case pluginapi.ViewEventSelect:
		c.mu.Lock()
		tab, ok := c.tableTabs[tabID]
		if !ok {
			c.mu.Unlock()
			return nil
		}
		if ev.Row != nil {
			tab.Grid.SelectedRow = *ev.Row
			tab.Grid.HasSelection = true
		}
		if ev.Column != nil {
			tab.Grid.SelectedCol = *ev.Column
		}
		gridSnap := tab.Grid
		c.mu.Unlock()
		if gridSnap.ShowInspector {
			c.pushTableTabFull(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
		} else {
			dirty := !gridSnap.Delta.IsEmpty()
			_ = c.client.UpdateEditorTab(pluginapi.UpdateEditorTabRequest{
				ID:            tabID,
				Dirty:         &dirty,
				Toolbar:       ui.BuildGridToolbar(gridSnap, c.messages()),
				UpdateToolbar: true,
			})
		}
		return nil

	case pluginapi.ViewEventEditCell:
		if ev.Row == nil || ev.Column == nil {
			return nil
		}
		c.stageTableCellEdit(tabID, *ev.Row, *ev.Column, ev.Value, ev.SetNull)
		return nil

	case pluginapi.ViewEventChange, pluginapi.ViewEventSubmit:
		act := ev.ActionID
		if act == "" {
			act = ev.NodeID
		}
		if act == ui.GridActWhereFilter {
			c.mu.Lock()
			tab, ok := c.tableTabs[tabID]
			if !ok {
				c.mu.Unlock()
				return nil
			}
			tab.Grid.WhereFilter = ev.Value
			if ev.EventType == pluginapi.ViewEventSubmit {
				tab.PageOffset = 0
				tab.Grid.Loading = true
			}
			gridSnap := tab.Grid
			c.mu.Unlock()
			if ev.EventType == pluginapi.ViewEventSubmit {
				c.pushTableTabIncremental(tabID, gridSnap, false)
				c.goAsync(func(ctx context.Context) {
					c.loadTableTabPage(ctx, tabID)
				})
			}
		} else if act == ui.GridActPageSize || act == ui.GridActExportFormat {
			c.handleTableTabToolbarAction(tabID, act, ev.Value)
		}
		return nil

	case pluginapi.ViewEventToolbar, pluginapi.ViewEventClick:
		act := ev.ActionID
		if act == "" {
			act = ev.NodeID
		}
		c.handleTableTabToolbarAction(tabID, act, ev.Value)
		return nil

	case pluginapi.ViewEventContextMenu:
		c.handleTableTabContextMenu(tabID, ev)
		return nil
	}
	return nil
}

func (c *databaseController) handleTableTabToolbarAction(tabID, act, value string) {
	switch act {
	case ui.GridActPrevPage:
		c.stepTableTabPage(tabID, -1)
	case ui.GridActNextPage:
		c.stepTableTabPage(tabID, 1)
	case ui.GridActPageSize:
		if sz, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && sz > 0 {
			c.mu.Lock()
			if tab, ok := c.tableTabs[tabID]; ok {
				tab.Grid.PageSize = sz
				tab.PageOffset = 0
				tab.Grid.Loading = true
			}
			c.mu.Unlock()
			c.goAsync(func(ctx context.Context) {
				c.loadTableTabPage(ctx, tabID)
			})
		}
	case ui.GridActWhereFilter:
		c.mu.Lock()
		if tab, ok := c.tableTabs[tabID]; ok {
			tab.Grid.WhereFilter = value
			tab.PageOffset = 0
			tab.Grid.Loading = true
		}
		c.mu.Unlock()
		c.goAsync(func(ctx context.Context) {
			c.loadTableTabPage(ctx, tabID)
		})
	case ui.GridActRefresh:
		c.setTableTabLoading(tabID, true)
		c.goAsync(func(ctx context.Context) {
			c.loadTableTabPage(ctx, tabID)
		})
	case ui.GridActAddRow:
		c.stageTableRowInsert(tabID)
	case ui.GridActDeleteRow:
		c.mu.RLock()
		tab, ok := c.tableTabs[tabID]
		row := -1
		if ok && tab.Grid.HasSelection {
			row = tab.Grid.SelectedRow
		}
		c.mu.RUnlock()
		if row >= 0 {
			c.stageTableRowDelete(tabID, row)
		}
	case ui.GridActSetNull:
		c.mu.RLock()
		tab, ok := c.tableTabs[tabID]
		row, col := -1, -1
		if ok && tab.Grid.HasSelection {
			row, col = tab.Grid.SelectedRow, tab.Grid.SelectedCol
		}
		c.mu.RUnlock()
		if row >= 0 && col >= 0 {
			c.stageTableCellEdit(tabID, row, col, "", true)
		}
	case ui.GridActPreviewSQL:
		c.previewTableTabDML(tabID)
	case ui.GridActSubmit:
		c.submitTableTabDML(tabID)
	case ui.GridActRevert:
		c.mu.Lock()
		tab, ok := c.tableTabs[tabID]
		if !ok {
			c.mu.Unlock()
			return
		}
		tab.Grid.Delta = model.GridEditDelta{}
		gridSnap := tab.Grid
		c.mu.Unlock()
		c.pushTableTabIncremental(tabID, gridSnap, false)
	case ui.GridActExportFormat:
		c.mu.Lock()
		if tab, ok := c.tableTabs[tabID]; ok && value != "" {
			tab.Grid.ExportFormat = value
		}
		c.mu.Unlock()
	case ui.GridActExport:
		c.mu.RLock()
		tab, ok := c.tableTabs[tabID]
		var res *model.QueryResult
		var dsID, schema, table, fmtLabel string
		if ok {
			res = tab.Grid.Result
			dsID, schema, table = tab.DataSourceID, tab.Schema, tab.Table
			fmtLabel = tab.Grid.ExportFormat
		}
		c.mu.RUnlock()
		if res != nil {
			c.triggerExportResult(dsID, schema, table, res, parseExportFormat(fmtLabel))
		}
	case ui.GridActToggleInsp:
		c.mu.Lock()
		tab, ok := c.tableTabs[tabID]
		if !ok {
			c.mu.Unlock()
			return
		}
		tab.Grid.ShowInspector = !tab.Grid.ShowInspector
		gridSnap := tab.Grid
		c.mu.Unlock()
		c.pushTableTabFull(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
	}
}

func (c *databaseController) handleTableTabContextMenu(tabID string, ev pluginapi.ViewEvent) {
	c.mu.RLock()
	tab, ok := c.tableTabs[tabID]
	if !ok {
		c.mu.RUnlock()
		return
	}
	res := tab.Grid.Result
	dsID, schema, table := tab.DataSourceID, tab.Schema, tab.Table
	row := tab.Grid.SelectedRow
	col := tab.Grid.SelectedCol
	c.mu.RUnlock()

	if ev.Row != nil {
		row = *ev.Row
	}
	if ev.Column != nil {
		col = *ev.Column
	}

	switch ev.MenuItemID {
	case ui.GridMenuCopyCell:
		if res != nil && row >= 0 && row < len(res.Rows) && col >= 0 && col < len(res.Rows[row]) {
			cell := res.Rows[row][col]
			if cell.IsNull {
				_ = c.client.WriteClipboard("NULL")
			} else {
				_ = c.client.WriteClipboard(cell.Display)
			}
		}
	case ui.GridMenuSetNull:
		c.stageTableCellEdit(tabID, row, col, "", true)
	case ui.GridMenuDeleteRow:
		c.stageTableRowDelete(tabID, row)
	case ui.GridMenuExportCSV:
		if res != nil {
			c.triggerExportResult(dsID, schema, table, res, export.FormatCSV)
		}
	case ui.GridMenuExportJSON:
		if res != nil {
			c.triggerExportResult(dsID, schema, table, res, export.FormatJSON)
		}
	case ui.GridMenuExportSQL:
		if res != nil {
			c.triggerExportResult(dsID, schema, table, res, export.FormatSQL)
		}
	}
}

func (c *databaseController) stepTableTabPage(tabID string, dir int64) {
	c.mu.Lock()
	tab, ok := c.tableTabs[tabID]
	if !ok {
		c.mu.Unlock()
		return
	}
	next := tab.PageOffset + dir*int64(tab.Grid.PageSize)
	if next < 0 {
		next = 0
	}
	tab.PageOffset = next
	tab.Grid.Loading = true
	gridSnap := tab.Grid
	c.mu.Unlock()

	c.pushTableTabIncremental(tabID, gridSnap, false)
	c.goAsync(func(ctx context.Context) {
		c.loadTableTabPage(ctx, tabID)
	})
}

func (c *databaseController) stageTableCellEdit(tabID string, rowIdx, colIdx int, val string, setNull bool) {
	msg := c.messages()
	c.mu.Lock()
	tab, ok := c.tableTabs[tabID]
	if !ok || tab.Grid.Result == nil {
		c.mu.Unlock()
		return
	}
	if okEdit, reason := tab.Grid.CanEdit(msg); !okEdit {
		c.mu.Unlock()
		c.showErrorBalloon(reason)
		return
	}
	res := tab.Grid.Result
	if colIdx < 0 || colIdx >= len(res.Columns) {
		c.mu.Unlock()
		return
	}
	colName := res.Columns[colIdx].Name

	// Editing a newly inserted staged row.
	if rowIdx >= len(res.Rows) {
		insIdx := rowIdx - len(res.Rows)
		if insIdx >= 0 && insIdx < len(tab.Grid.Delta.InsertedRows) {
			ins := &tab.Grid.Delta.InsertedRows[insIdx]
			if ins.Values == nil {
				ins.Values = make(map[string]string)
			}
			if ins.NullColumns == nil {
				ins.NullColumns = make(map[string]bool)
			}
			if setNull {
				delete(ins.Values, colName)
				ins.NullColumns[colName] = true
			} else {
				delete(ins.NullColumns, colName)
				ins.Values[colName] = val
			}
		}
		gridSnap := tab.Grid
		c.mu.Unlock()
		c.pushTableTabIncremental(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
		return
	}

	if rowIdx < 0 {
		c.mu.Unlock()
		return
	}
	keyVals := extractRowKeyValues(res, rowIdx)
	updated := false
	for i := range tab.Grid.Delta.ModifiedCells {
		ce := &tab.Grid.Delta.ModifiedCells[i]
		if ce.RowIndex == rowIdx && ce.Column == colName {
			ce.Value = val
			ce.SetNull = setNull
			ce.KeyValues = keyVals
			updated = true
			break
		}
	}
	if !updated {
		tab.Grid.Delta.ModifiedCells = append(tab.Grid.Delta.ModifiedCells, model.CellEdit{
			RowIndex:  rowIdx,
			Column:    colName,
			Value:     val,
			SetNull:   setNull,
			KeyValues: keyVals,
		})
	}
	gridSnap := tab.Grid
	c.mu.Unlock()
	c.pushTableTabIncremental(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
}

func (c *databaseController) stageTableRowInsert(tabID string) {
	msg := c.messages()
	c.mu.Lock()
	tab, ok := c.tableTabs[tabID]
	if !ok || tab.Grid.Result == nil {
		c.mu.Unlock()
		return
	}
	if okEdit, reason := tab.Grid.CanEdit(msg); !okEdit {
		c.mu.Unlock()
		c.showErrorBalloon(reason)
		return
	}
	tab.Grid.Delta.InsertedRows = append(tab.Grid.Delta.InsertedRows, model.RowInsert{
		Values:      make(map[string]string),
		NullColumns: make(map[string]bool),
	})
	gridSnap := tab.Grid
	c.mu.Unlock()
	c.pushTableTabIncremental(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
}

func (c *databaseController) stageTableRowDelete(tabID string, rowIdx int) {
	msg := c.messages()
	c.mu.Lock()
	tab, ok := c.tableTabs[tabID]
	if !ok || tab.Grid.Result == nil {
		c.mu.Unlock()
		return
	}
	if okEdit, reason := tab.Grid.CanEdit(msg); !okEdit {
		c.mu.Unlock()
		c.showErrorBalloon(reason)
		return
	}
	res := tab.Grid.Result
	if rowIdx >= len(res.Rows) {
		insIdx := rowIdx - len(res.Rows)
		if insIdx >= 0 && insIdx < len(tab.Grid.Delta.InsertedRows) {
			tab.Grid.Delta.InsertedRows = append(tab.Grid.Delta.InsertedRows[:insIdx], tab.Grid.Delta.InsertedRows[insIdx+1:]...)
		}
		gridSnap := tab.Grid
		c.mu.Unlock()
		c.pushTableTabIncremental(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
		return
	}
	if rowIdx < 0 {
		c.mu.Unlock()
		return
	}
	for i, dr := range tab.Grid.Delta.DeletedRows {
		if dr.RowIndex == rowIdx {
			tab.Grid.Delta.DeletedRows = append(tab.Grid.Delta.DeletedRows[:i], tab.Grid.Delta.DeletedRows[i+1:]...)
			gridSnap := tab.Grid
			c.mu.Unlock()
			c.pushTableTabIncremental(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
			return
		}
	}
	tab.Grid.Delta.DeletedRows = append(tab.Grid.Delta.DeletedRows, model.RowDelete{
		RowIndex:  rowIdx,
		KeyValues: extractRowKeyValues(res, rowIdx),
	})
	gridSnap := tab.Grid
	c.mu.Unlock()
	c.pushTableTabIncremental(tabID, gridSnap, !gridSnap.Delta.IsEmpty())
}

func (c *databaseController) previewTableTabDML(tabID string) {
	dml, err := c.generateTabDML(tabID)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	if dml == nil || len(dml.Statements) == 0 {
		return
	}
	req := ui.BuildDMLPreviewDialog(dml.PreviewSQL, c.messages())
	_, _ = c.client.ShowModalDialog(req, func(res pluginapi.ModalDialogResult) error {
		if !res.Cancelled && res.ButtonID == "submit" {
			c.submitTableTabDML(tabID)
		}
		return nil
	})
}

func (c *databaseController) submitTableTabDML(tabID string) {
	c.mu.RLock()
	tab, ok := c.tableTabs[tabID]
	if !ok {
		c.mu.RUnlock()
		return
	}
	dsID := tab.DataSourceID
	readOnly := tab.Grid.ReadOnly
	c.mu.RUnlock()

	if readOnly {
		c.showErrorBalloon(driver.ErrReadOnly.Error())
		return
	}

	dml, err := c.generateTabDML(tabID)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	if dml == nil || len(dml.Statements) == 0 {
		return
	}

	c.setTableTabLoading(tabID, true)
	c.goAsync(func(ctx context.Context) {
		sess, _, err := c.ensureSession(ctx, dsID)
		if err != nil {
			c.setTableTabLoading(tabID, false)
			c.showErrorBalloon(err.Error())
			return
		}
		affected, err := sess.ExecDMLBatch(ctx, dml.Statements)
		if err != nil {
			c.setTableTabLoading(tabID, false)
			c.showErrorBalloon(err.Error())
			return
		}
		c.showInfoBalloon(c.messages().T(i18n.KeyNotifySubmittedDML, affected), pluginapi.SeveritySuccess)
		c.loadTableTabPage(ctx, tabID)
	})
}

func (c *databaseController) generateTabDML(tabID string) (*sqlengine.GeneratedDML, error) {
	c.mu.RLock()
	tab, ok := c.tableTabs[tabID]
	if !ok || tab.Grid.Result == nil {
		c.mu.RUnlock()
		return nil, driver.ErrNotEditable
	}
	dsID := tab.DataSourceID
	meta := tab.Grid.Result.EditableTable
	delta := tab.Grid.Delta
	c.mu.RUnlock()

	ds, ok := c.getDataSource(dsID)
	if !ok {
		return nil, errNoDataSource
	}
	return sqlengine.GenerateDML(ds.Engine, meta, delta)
}

func extractRowKeyValues(res *model.QueryResult, rowIdx int) map[string]model.CellValue {
	keys := make(map[string]model.CellValue)
	if res == nil || res.EditableTable == nil || rowIdx < 0 || rowIdx >= len(res.Rows) {
		return keys
	}
	row := res.Rows[rowIdx]
	colIdx := make(map[string]int, len(res.Columns))
	for i, c := range res.Columns {
		colIdx[c.Name] = i
	}
	for _, kc := range res.EditableTable.KeyColumns {
		if idx, ok := colIdx[kc]; ok && idx < len(row) {
			keys[kc] = row[idx]
		}
	}
	return keys
}

func (c *databaseController) triggerExportTable(dsID, schema, table string, format export.Format) {
	ext := exportExtension(format)
	defaultName := table + "." + ext
	_, _ = c.client.ChooseSaveDestination(pluginapi.ChooseSaveDestinationRequest{
		Title:       "Export Table Data",
		DefaultName: defaultName,
		Filters: []pluginapi.FileDialogFilter{
			{Name: strings.ToUpper(ext), Extensions: []string{ext}},
		},
	}, func(res pluginapi.ChooseSaveDestinationResult) error {
		if res.Cancelled || strings.TrimSpace(res.Path) == "" {
			return nil
		}
		dest := res.Path
		c.goAsync(func(ctx context.Context) {
			sess, ds, err := c.ensureSession(ctx, dsID)
			if err != nil {
				c.showErrorBalloon(err.Error())
				return
			}
			qr, err := sess.QueryTablePage(ctx, driver.TablePageRequest{
				Schema: schema,
				Table:  table,
				Limit:  model.MaxPageSize,
				Offset: 0,
			})
			if err != nil {
				c.showErrorBalloon(err.Error())
				return
			}
			c.writeExportFile(dest, ds.Engine, schema, table, qr, format)
		})
		return nil
	})
}

func (c *databaseController) triggerExportResult(dsID, schema, table string, qr *model.QueryResult, format export.Format) {
	if qr == nil {
		return
	}
	ext := exportExtension(format)
	base := table
	if base == "" {
		base = "query_result"
	}
	ds, _ := c.getDataSource(dsID)
	engine := ds.Engine
	if !engine.Valid() {
		engine = model.EnginePostgres
	}

	_, _ = c.client.ChooseSaveDestination(pluginapi.ChooseSaveDestinationRequest{
		Title:       c.messages().T(i18n.KeyGridExport),
		DefaultName: base + "." + ext,
		Filters: []pluginapi.FileDialogFilter{
			{Name: strings.ToUpper(ext), Extensions: []string{ext}},
		},
	}, func(res pluginapi.ChooseSaveDestinationResult) error {
		if res.Cancelled || strings.TrimSpace(res.Path) == "" {
			return nil
		}
		dest := res.Path
		c.goAsync(func(_ context.Context) {
			c.writeExportFile(dest, engine, schema, table, qr, format)
		})
		return nil
	})
}

func (c *databaseController) writeExportFile(dest string, engine model.Engine, schema, table string, qr *model.QueryResult, format export.Format) {
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	err = export.Export(f, qr, export.Options{
		Format:     format,
		Engine:     engine,
		Schema:     schema,
		Table:      table,
		PrettyJSON: true,
	})
	closeErr := f.Close()
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	if closeErr != nil {
		c.showErrorBalloon(closeErr.Error())
		return
	}
	c.showInfoBalloon(c.messages().T(i18n.KeyGridExportSuccess, len(qr.Rows), dest), pluginapi.SeveritySuccess)
}

func parseExportFormat(label string) export.Format {
	switch strings.ToUpper(strings.TrimSpace(label)) {
	case "TSV":
		return export.FormatTSV
	case "JSON":
		return export.FormatJSON
	case "SQL", "SQL INSERT":
		return export.FormatSQL
	case "MARKDOWN", "MD":
		return export.FormatMarkdown
	default:
		return export.FormatCSV
	}
}

func exportExtension(format export.Format) string {
	switch format {
	case export.FormatTSV:
		return "tsv"
	case export.FormatJSON:
		return "json"
	case export.FormatSQL:
		return "sql"
	case export.FormatMarkdown:
		return "md"
	default:
		return "csv"
	}
}
