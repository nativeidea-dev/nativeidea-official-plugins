package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/assets"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	redisdrv "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/redis"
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
	isRedis := ds.Engine == model.EngineRedis
	tab := &tableTabState{
		TabID:        tabID,
		DataSourceID: dsID,
		Schema:       schema,
		Table:        table,
		IsRedisKey:   isRedis,
		Grid: ui.GridState{
			TableNodeID:          "table_grid",
			PageSize:             pageSize,
			ShowWhereFilter:      !isRedis,
			AllowSort:            !isRedis,
			ReadOnly:             ds.ReadOnly,
			Loading:              true,
			ExportFormat:         "CSV",
			ShowInspector:        true,
			IncludeInlineToolbar: false,
			ColorTag:             ds.ColorTag,
			IsRedisKey:           isRedis,
		},
	}
	c.tableTabs[tabID] = tab
	gridSnap := tab.Grid
	c.mu.Unlock()

	title := table
	iconSVG := assets.NodeTableSVG
	if isRedis {
		iconSVG = assets.NodeKeySVG
		if schema != "" {
			title = schema + " › " + table
		}
	} else if schema != "" {
		title = schema + "." + table
	}
	_, err := c.client.OpenEditorTab(pluginapi.OpenEditorTabRequest{
		ID:         tabID,
		Title:      title,
		Subtitle:   ui.FormatEnvTagSubtitle(ds, msg),
		IconSVG:    iconSVG,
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
	isRedis := tab.IsRedisKey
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

	var res *model.QueryResult
	var redisMeta *redisdrv.KeyMeta
	if isRedis {
		rs, ok := sess.(*redisdrv.Session)
		if !ok {
			c.setTableTabLoading(tabID, false)
			c.showErrorBalloon("active session is not a Redis session")
			return
		}
		dbIdx, perr := redisdrv.ParseDBIndex(req.Schema)
		if perr != nil {
			dbIdx = 0
		}
		insp, ierr := rs.InspectKey(ctx, dbIdx, req.Table, req.Limit, req.Offset, req.MaxCellBytes)
		if ierr != nil {
			c.setTableTabLoading(tabID, false)
			c.showErrorBalloon(ierr.Error())
			return
		}
		res = insp.Result
		m := insp.Meta
		redisMeta = &m
	} else {
		res, err = sess.QueryTablePage(ctx, req)
		if err != nil {
			c.setTableTabLoading(tabID, false)
			c.showErrorBalloon(err.Error())
			return
		}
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
	if redisMeta != nil {
		tab.RedisKeyType = redisMeta.Type
		tab.RedisKeyMeta = redisMeta
		tab.Grid.InfoBadge = formatRedisKeyInfoBadge(*redisMeta)
	}
	gridSnap := tab.Grid
	c.mu.Unlock()

	c.pushTableTabIncremental(tabID, gridSnap, false)
}

func formatRedisKeyInfoBadge(m redisdrv.KeyMeta) string {
	parts := []string{strings.ToUpper(m.Type)}
	switch {
	case m.TTLSeconds == -1:
		parts = append(parts, "TTL: persistent")
	case m.TTLSeconds >= 0:
		parts = append(parts, fmt.Sprintf("TTL: %ds", m.TTLSeconds))
	}
	if m.MemoryBytes >= 0 {
		parts = append(parts, fmt.Sprintf("%d B", m.MemoryBytes))
	}
	return strings.Join(parts, " · ")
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
		colKey, desc := ev.ColumnKey, ev.Descending
		c.confirmDiscardTableEdits(tabID, func() {
			c.mu.Lock()
			tab, ok := c.tableTabs[tabID]
			if !ok {
				c.mu.Unlock()
				return
			}
			tab.SortSpec = []driver.SortSpec{{Column: colKey, Desc: desc}}
			tab.Grid.Sort = &pluginapi.ViewTableSort{ColumnKey: colKey, Descending: desc}
			tab.PageOffset = 0
			tab.Grid.Delta = model.GridEditDelta{}
			tab.Grid.Loading = true
			gridSnap := tab.Grid
			c.mu.Unlock()

			c.pushTableTabIncremental(tabID, gridSnap, false)
			c.goAsync(func(ctx context.Context) {
				c.loadTableTabPage(ctx, tabID)
			})
		})
		return nil

	case pluginapi.ViewEventLoadMore:
		c.confirmDiscardTableEdits(tabID, func() {
			c.stepTableTabPage(tabID, 1)
		})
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
			filterVal := ev.Value
			if ev.EventType == pluginapi.ViewEventSubmit {
				c.confirmDiscardTableEdits(tabID, func() {
					c.mu.Lock()
					tab, ok := c.tableTabs[tabID]
					if !ok {
						c.mu.Unlock()
						return
					}
					tab.Grid.WhereFilter = filterVal
					tab.PageOffset = 0
					tab.Grid.Delta = model.GridEditDelta{}
					tab.Grid.Loading = true
					gridSnap := tab.Grid
					c.mu.Unlock()

					c.pushTableTabIncremental(tabID, gridSnap, false)
					c.goAsync(func(ctx context.Context) {
						c.loadTableTabPage(ctx, tabID)
					})
				})
			} else {
				c.mu.Lock()
				if tab, ok := c.tableTabs[tabID]; ok {
					tab.Grid.WhereFilter = filterVal
				}
				c.mu.Unlock()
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
		c.confirmDiscardTableEdits(tabID, func() {
			c.stepTableTabPage(tabID, -1)
		})
	case ui.GridActNextPage:
		c.confirmDiscardTableEdits(tabID, func() {
			c.stepTableTabPage(tabID, 1)
		})
	case ui.GridActPageSize:
		if sz, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && sz > 0 {
			c.confirmDiscardTableEdits(tabID, func() {
				c.mu.Lock()
				if tab, ok := c.tableTabs[tabID]; ok {
					tab.Grid.PageSize = sz
					tab.PageOffset = 0
					tab.Grid.Delta = model.GridEditDelta{}
					tab.Grid.Loading = true
				}
				c.mu.Unlock()
				c.goAsync(func(ctx context.Context) {
					c.loadTableTabPage(ctx, tabID)
				})
			})
		}
	case ui.GridActWhereFilter:
		filterVal := value
		c.confirmDiscardTableEdits(tabID, func() {
			c.mu.Lock()
			if tab, ok := c.tableTabs[tabID]; ok {
				tab.Grid.WhereFilter = filterVal
				tab.PageOffset = 0
				tab.Grid.Delta = model.GridEditDelta{}
				tab.Grid.Loading = true
			}
			c.mu.Unlock()
			c.goAsync(func(ctx context.Context) {
				c.loadTableTabPage(ctx, tabID)
			})
		})
	case ui.GridActRefresh:
		c.confirmDiscardTableEdits(tabID, func() {
			c.mu.Lock()
			if tab, ok := c.tableTabs[tabID]; ok {
				tab.Grid.Delta = model.GridEditDelta{}
			}
			c.mu.Unlock()
			c.setTableTabLoading(tabID, true)
			c.goAsync(func(ctx context.Context) {
				c.loadTableTabPage(ctx, tabID)
			})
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
	case ui.GridActRedisEditTTL:
		c.mu.RLock()
		tab, ok := c.tableTabs[tabID]
		var dsID, schema, key string
		if ok {
			dsID, schema, key = tab.DataSourceID, tab.Schema, tab.Table
		}
		c.mu.RUnlock()
		if ok {
			c.openRedisTTLDialog(dsID, schema, key)
		}
	case ui.GridActRedisDeleteKey:
		c.mu.RLock()
		tab, ok := c.tableTabs[tabID]
		var dsID, schema, key string
		if ok {
			dsID, schema, key = tab.DataSourceID, tab.Schema, tab.Table
		}
		c.mu.RUnlock()
		if ok {
			c.confirmDeleteRedisKey(dsID, schema, key)
		}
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

func (c *databaseController) confirmDiscardTableEdits(tabID string, proceed func()) {
	c.mu.RLock()
	tab, ok := c.tableTabs[tabID]
	dirty := ok && !tab.Grid.Delta.IsEmpty()
	c.mu.RUnlock()
	if !dirty {
		proceed()
		return
	}

	msg := c.messages()
	_, _ = c.client.ShowModalDialog(pluginapi.ShowModalDialogRequest{
		ID:      ui.DialogIDConfirmDiscard,
		Title:   "Unsaved Table Changes",
		Message: "You have uncommitted inline edits in this table. Discard changes and continue?",
		Width:   460,
		Buttons: []pluginapi.ModalDialogButton{
			{ID: ui.DialogBtnCancel, Label: msg.T(i18n.KeyDialogBtnCancel)},
			{ID: "discard", Label: "Discard & Continue", Danger: true},
		},
	}, func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID != "discard" {
			return nil
		}
		c.mu.Lock()
		if t, exists := c.tableTabs[tabID]; exists {
			t.Grid.Delta = model.GridEditDelta{}
		}
		c.mu.Unlock()
		proceed()
		return nil
	})
}

func (c *databaseController) stepTableTabPage(tabID string, dir int64) {
	c.mu.Lock()
	tab, ok := c.tableTabs[tabID]
	if !ok {
		c.mu.Unlock()
		return
	}
	pageSize := int64(tab.Grid.PageSize)
	if pageSize <= 0 {
		pageSize = model.DefaultPageSize
	}
	next := tab.PageOffset + dir*pageSize
	if next < 0 {
		next = 0
	}
	if dir > 0 && tab.Grid.Result != nil {
		res := tab.Grid.Result
		if !res.HasMore {
			if res.TotalRows >= 0 && next >= res.TotalRows {
				c.mu.Unlock()
				return
			}
			if res.TotalRows < 0 && next >= res.PageOffset+int64(len(res.Rows)) {
				c.mu.Unlock()
				return
			}
		}
	}
	if next == tab.PageOffset && dir < 0 {
		c.mu.Unlock()
		return
	}
	tab.PageOffset = next
	tab.Grid.Delta = model.GridEditDelta{}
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
	c.mu.RLock()
	tab, ok := c.tableTabs[tabID]
	if !ok {
		c.mu.RUnlock()
		return
	}
	isRedis := tab.IsRedisKey
	key := tab.Table
	keyType := tab.RedisKeyType
	delta := tab.Grid.Delta
	c.mu.RUnlock()

	if isRedis {
		if delta.IsEmpty() {
			return
		}
		preview := formatRedisDeltaPreview(key, keyType, delta)
		req := ui.BuildDMLPreviewDialog(preview, c.messages())
		_, _ = c.client.ShowModalDialog(req, func(res pluginapi.ModalDialogResult) error {
			if !res.Cancelled && res.ButtonID == "submit" {
				c.submitTableTabDML(tabID)
			}
			return nil
		})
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
	isRedis := tab.IsRedisKey
	schema := tab.Schema
	key := tab.Table
	keyType := tab.RedisKeyType
	delta := tab.Grid.Delta
	c.mu.RUnlock()

	if readOnly {
		c.showErrorBalloon(driver.ErrReadOnly.Error())
		return
	}

	if isRedis {
		if delta.IsEmpty() {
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
			rs, ok := sess.(*redisdrv.Session)
			if !ok {
				c.setTableTabLoading(tabID, false)
				c.showErrorBalloon("active session is not a Redis session")
				return
			}
			dbIdx, perr := redisdrv.ParseDBIndex(schema)
			if perr != nil {
				dbIdx = 0
			}
			affected, err := rs.ApplyKeyDelta(ctx, dbIdx, key, keyType, delta)
			if err != nil {
				c.setTableTabLoading(tabID, false)
				c.showErrorBalloon(err.Error())
				return
			}
			c.showInfoBalloon(c.messages().T(i18n.KeyNotifySubmittedDML, affected), pluginapi.SeveritySuccess)
			c.loadTableTabPage(ctx, tabID)
		})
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

func formatRedisDeltaPreview(key, keyType string, delta model.GridEditDelta) string {
	var lines []string
	switch keyType {
	case "string":
		for _, ce := range delta.ModifiedCells {
			if ce.Column == "value" {
				lines = append(lines, fmt.Sprintf("SET %q %q KEEPTTL", key, ce.Value))
			}
		}
	case "hash":
		for _, dr := range delta.DeletedRows {
			lines = append(lines, fmt.Sprintf("HDEL %q %q", key, dr.KeyValues["field"].Display))
		}
		for _, ce := range delta.ModifiedCells {
			oldField := ce.KeyValues["field"].Display
			switch ce.Column {
			case "field":
				if oldField != "" && ce.Value != "" && ce.Value != oldField {
					lines = append(lines, fmt.Sprintf("# Rename hash field %q -> %q", oldField, ce.Value))
					lines = append(lines, fmt.Sprintf("HSET %q %q <existing value>", key, ce.Value))
					lines = append(lines, fmt.Sprintf("HDEL %q %q", key, oldField))
				}
			case "value":
				lines = append(lines, fmt.Sprintf("HSET %q %q %q", key, oldField, ce.Value))
			}
		}
		for _, ins := range delta.InsertedRows {
			lines = append(lines, fmt.Sprintf("HSET %q %q %q", key, ins.Values["field"], ins.Values["value"]))
		}
	case "list":
		for _, ce := range delta.ModifiedCells {
			if ce.Column == "value" {
				lines = append(lines, fmt.Sprintf("LSET %q %s %q", key, ce.KeyValues["index"].Display, ce.Value))
			}
		}
		for _, dr := range delta.DeletedRows {
			idx := dr.KeyValues["index"].Display
			lines = append(lines, fmt.Sprintf("# Delete list element at index %s (LSET sentinel + LREM 1)", idx))
			lines = append(lines, fmt.Sprintf("LSET %q %s <sentinel> && LREM %q 1 <sentinel>", key, idx, key))
		}
		for _, ins := range delta.InsertedRows {
			lines = append(lines, fmt.Sprintf("RPUSH %q %q", key, ins.Values["value"]))
		}
	case "set":
		for _, dr := range delta.DeletedRows {
			lines = append(lines, fmt.Sprintf("SREM %q %q", key, dr.KeyValues["member"].Display))
		}
		for _, ce := range delta.ModifiedCells {
			oldMember := ce.KeyValues["member"].Display
			if ce.Column == "member" && ce.Value != "" && ce.Value != oldMember {
				if oldMember != "" {
					lines = append(lines, fmt.Sprintf("SREM %q %q", key, oldMember))
				}
				lines = append(lines, fmt.Sprintf("SADD %q %q", key, ce.Value))
			}
		}
		for _, ins := range delta.InsertedRows {
			lines = append(lines, fmt.Sprintf("SADD %q %q", key, ins.Values["member"]))
		}
	case "zset":
		for _, dr := range delta.DeletedRows {
			lines = append(lines, fmt.Sprintf("ZREM %q %q", key, dr.KeyValues["member"].Display))
		}
		type zsetPreviewRow struct {
			oldMember string
			newMember string
			hasMember bool
			newScore  string
			hasScore  bool
		}
		var order []int
		byRow := make(map[int]*zsetPreviewRow)
		for _, ce := range delta.ModifiedCells {
			pr, ok := byRow[ce.RowIndex]
			if !ok {
				pr = &zsetPreviewRow{oldMember: ce.KeyValues["member"].Display}
				byRow[ce.RowIndex] = pr
				order = append(order, ce.RowIndex)
			}
			if ce.Column == "member" {
				pr.newMember = ce.Value
				pr.hasMember = true
			} else if ce.Column == "score" {
				pr.newScore = ce.Value
				pr.hasScore = true
			}
		}
		for _, rowIdx := range order {
			pr := byRow[rowIdx]
			target := pr.oldMember
			if pr.hasMember && pr.newMember != "" {
				target = pr.newMember
			}
			scoreExpr := "<existing score>"
			if pr.hasScore {
				scoreExpr = pr.newScore
			}
			if target != pr.oldMember && pr.oldMember != "" {
				lines = append(lines, fmt.Sprintf("ZREM %q %q", key, pr.oldMember))
				lines = append(lines, fmt.Sprintf("ZADD %q %s %q", key, scoreExpr, target))
			} else if pr.hasScore {
				lines = append(lines, fmt.Sprintf("ZADD %q %s %q", key, scoreExpr, target))
			}
		}
		for _, ins := range delta.InsertedRows {
			score := ins.Values["score"]
			if strings.TrimSpace(score) == "" {
				score = "0"
			}
			lines = append(lines, fmt.Sprintf("ZADD %q %s %q", key, score, ins.Values["member"]))
		}
	}
	return strings.Join(lines, "\n")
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

const maxTableExportRows = 100000

func (c *databaseController) triggerExportTable(dsID, schema, table string, format export.Format) {
	c.runWithTrustCheck(dsID, func() {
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
				var combined *model.QueryResult
				var offset int64
				truncated := false
				for {
					limit := model.MaxPageSize
					if combined != nil {
						remaining := maxTableExportRows - len(combined.Rows)
						if remaining <= 0 {
							truncated = true
							break
						}
						if remaining < limit {
							limit = remaining
						}
					}
					page, err := sess.QueryTablePage(ctx, driver.TablePageRequest{
						Schema: schema,
						Table:  table,
						Limit:  limit,
						Offset: offset,
					})
					if err != nil {
						c.showErrorBalloon(err.Error())
						return
					}
					if combined == nil {
						combined = page
					} else {
						combined.Rows = append(combined.Rows, page.Rows...)
						combined.HasMore = page.HasMore
					}
					if !page.HasMore || len(page.Rows) == 0 {
						break
					}
					offset += int64(len(page.Rows))
					if len(combined.Rows) >= maxTableExportRows {
						truncated = true
						break
					}
				}
				if combined == nil {
					return
				}
				c.writeExportFile(dest, ds.Engine, schema, table, combined, format, truncated)
			})
			return nil
		})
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

	pendingResult := qr
	_, _ = c.client.ChooseSaveDestination(pluginapi.ChooseSaveDestinationRequest{
		Title:       c.messages().T(i18n.KeyGridExport),
		DefaultName: base + "." + ext,
		Filters: []pluginapi.FileDialogFilter{
			{Name: strings.ToUpper(ext), Extensions: []string{ext}},
		},
	}, func(res pluginapi.ChooseSaveDestinationResult) error {
		result := pendingResult
		pendingResult = nil // release reference immediately so large QueryResults are never retained
		if res.Cancelled || strings.TrimSpace(res.Path) == "" || result == nil {
			return nil
		}
		dest := res.Path
		c.goAsync(func(_ context.Context) {
			c.writeExportFile(dest, engine, schema, table, result, format, false)
		})
		return nil
	})
}

func (c *databaseController) writeExportFile(dest string, engine model.Engine, schema, table string, qr *model.QueryResult, format export.Format, truncated bool) {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.showErrorBalloon(err.Error())
		return
	}

	tmp, err := os.CreateTemp(dir, ".export-*.tmp")
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := export.Export(tmp, qr, export.Options{
		Format:     format,
		Engine:     engine,
		Schema:     schema,
		Table:      table,
		PrettyJSON: true,
	}); err != nil {
		_ = tmp.Close()
		c.showErrorBalloon(err.Error())
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		c.showErrorBalloon(err.Error())
		return
	}
	if err := tmp.Close(); err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	cleanup = false

	msg := c.messages().T(i18n.KeyGridExportSuccess, len(qr.Rows), dest)
	sev := pluginapi.SeveritySuccess
	if truncated {
		msg += fmt.Sprintf(" (capped at %d rows; table has additional rows)", maxTableExportRows)
		sev = pluginapi.SeverityWarning
	}
	c.showInfoBalloon(msg, sev)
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
