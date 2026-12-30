package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/assets"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	redisdrv "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/redis"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/sqlengine"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/store"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/ui"
)

type openConsoleWithSQLArgs struct {
	SQL          string `json:"sql"`
	DataSourceID string `json:"data_source_id,omitempty"`
}

func (c *databaseController) handleOpenConsoleWithSQL(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	var args openConsoleWithSQLArgs
	if len(ev.Args) > 0 {
		if err := json.Unmarshal(ev.Args, &args); err != nil {
			return pluginapi.ActionInvokeResult{OK: false, Message: fmt.Sprintf("invalid openConsoleWithSql args: %v", err)}, nil
		}
	}
	dsID := strings.TrimSpace(args.DataSourceID)
	if dsID == "" {
		dsID = c.resolveDefaultSQLDataSourceID()
	}
	if dsID == "" {
		return pluginapi.ActionInvokeResult{OK: false, Message: errNoDataSource.Error()}, nil
	}
	if err := c.openQueryConsole(dsID, args.SQL); err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, nil
	}
	return pluginapi.ActionInvokeResult{OK: true}, nil
}

// resolveDefaultSQLDataSourceID prefers a SQL data source (active, selected, or first SQL DS)
// before falling back to any configured data source. Used by SQL handoffs such as MybatisX.
func (c *databaseController) resolveDefaultSQLDataSourceID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	findSQLByID := func(id string) string {
		if id == "" {
			return ""
		}
		for _, ds := range c.dataSources {
			if ds.ID == id && ds.Engine.IsSQL() {
				return ds.ID
			}
		}
		return ""
	}

	if id := findSQLByID(c.activeDSID); id != "" {
		return id
	}
	if ref := ui.ParseExplorerNodeID(c.explorerSelected); ref.DataSourceID != "" {
		if id := findSQLByID(ref.DataSourceID); id != "" {
			return id
		}
	}
	for _, ds := range c.dataSources {
		if ds.Engine.IsSQL() {
			return ds.ID
		}
	}
	if c.activeDSID != "" {
		return c.activeDSID
	}
	if len(c.dataSources) > 0 {
		return c.dataSources[0].ID
	}
	return ""
}

func (c *databaseController) nextConsoleSeq(dsID string) int64 {
	var maxExisting int64
	if c.store != nil {
		consoleDir := filepath.Join(c.store.DataDir(), "consoles", dsID)
		if entries, err := os.ReadDir(consoleDir); err == nil {
			for _, ent := range entries {
				name := ent.Name()
				if strings.HasPrefix(name, "console_") && (strings.HasSuffix(name, ".sql") || strings.HasSuffix(name, ".redis")) {
					numStr := strings.TrimPrefix(name, "console_")
					numStr = strings.TrimSuffix(strings.TrimSuffix(numStr, ".sql"), ".redis")
					if n, err := strconv.ParseInt(numStr, 10, 64); err == nil && n > maxExisting {
						maxExisting = n
					}
				}
			}
		}
	}
	for {
		cur := c.consoleSeq.Load()
		next := cur + 1
		if maxExisting >= next {
			next = maxExisting + 1
		}
		if c.consoleSeq.CompareAndSwap(cur, next) {
			return next
		}
	}
}

func (c *databaseController) openQueryConsole(dsID, initialSQL string) error {
	ds, ok := c.getDataSource(dsID)
	if !ok {
		return fmt.Errorf("data source %q not found", dsID)
	}
	if err := model.ValidateDataSourceID(ds.ID); err != nil {
		return fmt.Errorf("unsafe data source id: %w", err)
	}

	seq := c.nextConsoleSeq(ds.ID)
	ext := ".sql"
	langID := "sql"
	if ds.Engine == model.EngineRedis {
		ext = ".redis"
		langID = "redis"
	}
	relPersistPath := filepath.ToSlash(filepath.Join("consoles", ds.ID, fmt.Sprintf("console_%d%s", seq, ext)))
	if c.store != nil {
		absPath := filepath.Join(c.store.DataDir(), filepath.FromSlash(relPersistPath))
		if err := os.MkdirAll(filepath.Dir(absPath), store.DirPerm); err == nil && initialSQL != "" {
			_ = os.WriteFile(absPath, []byte(initialSQL), store.FilePerm)
		}
	}

	docID := fmt.Sprintf("console:%s:%d", ds.ID, seq)
	title := fmt.Sprintf("console_%d%s (%s)", seq, ext, ds.Name)

	resp, err := c.client.OpenVirtualDocument(pluginapi.OpenVirtualDocumentRequest{
		ID:          docID,
		Title:       title,
		LanguageID:  langID,
		Content:     initialSQL,
		ReadOnly:    false,
		PersistPath: relPersistPath,
		Focus:       true,
	})
	if err != nil {
		return err
	}

	resolvedDocID := resp.DocumentID
	if resolvedDocID == "" {
		resolvedDocID = docID
	}
	resolvedPath := resp.Path
	if resolvedPath == "" {
		resolvedPath = relPersistPath
	}

	defaultSchema := c.defaultSchemaForDS(ds.ID)
	pageLimit := ds.DefaultPageSize
	if pageLimit <= 0 {
		c.mu.RLock()
		pageLimit = c.settings.DefaultPageSize
		c.mu.RUnlock()
	}
	binding := &consoleBinding{
		DocumentID:   resolvedDocID,
		Path:         resolvedPath,
		DataSourceID: ds.ID,
		Schema:       defaultSchema,
		TxMode:       ds.TxMode,
		PageLimit:    pageLimit,
	}

	c.mu.Lock()
	c.consoles[resolvedDocID] = binding
	if resolvedPath != "" {
		c.consoles[resolvedPath] = binding
	}
	prevActive := c.activeDSID
	c.activeDSID = ds.ID
	c.mu.Unlock()

	c.refreshSQLToolbar(resolvedDocID)
	if prevActive != ds.ID {
		c.emitSchemaChange(pluginapi.DatabaseEventActiveDataSourceChanged, ds.ID, "", "")
	}
	if initialSQL != "" {
		c.refreshGutterMarkers(resolvedPath, resolvedDocID, initialSQL)
	}
	return nil
}

func (c *databaseController) defaultSchemaForDS(dsID string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if cat := c.catalogs[dsID]; cat != nil {
		for _, sc := range cat.Schemas {
			if sc.IsDefault {
				return sc.Name
			}
		}
		if len(cat.Schemas) > 0 {
			return cat.Schemas[0].Name
		}
	}
	return ""
}

func (c *databaseController) resolveConsoleBinding(docID, path string) *consoleBinding {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if docID != "" {
		if b, ok := c.consoles[docID]; ok {
			cp := *b
			return &cp
		}
	}
	if path != "" {
		if b, ok := c.consoles[path]; ok {
			cp := *b
			return &cp
		}
	}
	return nil
}

func (c *databaseController) buildSQLToolbarItems(docID string) []pluginapi.ViewToolbarItem {
	msg := c.messages()
	c.mu.RLock()
	dsList := make([]model.DataSourceConfig, len(c.dataSources))
	copy(dsList, c.dataSources)

	dsID := c.activeDSID
	var schema string
	txMode := model.TxModeAuto
	pageLimit := c.settings.DefaultPageSize

	if b, ok := c.consoles[docID]; ok {
		dsID = b.DataSourceID
		schema = b.Schema
		if b.TxMode != "" {
			txMode = b.TxMode
		}
		if b.PageLimit > 0 {
			pageLimit = b.PageLimit
		}
	}
	if dsID == "" && len(dsList) > 0 {
		dsID = dsList[0].ID
	}

	var activeDS *model.DataSourceConfig
	for i := range dsList {
		if dsList[i].ID == dsID {
			activeDS = &dsList[i]
			break
		}
	}

	var schemaOpts []string
	if cat := c.catalogs[dsID]; cat != nil {
		for _, sc := range cat.Schemas {
			schemaOpts = append(schemaOpts, sc.Name)
			if schema == "" && sc.IsDefault {
				schema = sc.Name
			}
		}
	}

	var sess driver.Session
	if ac := c.conns[dsID]; ac != nil {
		sess = ac.session
	}
	c.mu.RUnlock()

	// Never call driver.Session methods or acquire queryMu while holding c.mu.
	inTx := false
	if sess != nil {
		inTx = sess.InTransaction()
	}
	running := dsID != "" && c.isQueryRunning(dsID)

	activeName := ""
	readOnly := false
	var engine model.Engine
	var colorTag string
	if activeDS != nil {
		activeName = activeDS.Name
		readOnly = activeDS.ReadOnly
		engine = activeDS.Engine
		colorTag = activeDS.ColorTag
		if txMode == "" {
			txMode = activeDS.TxMode
		}
	}

	return ui.BuildConsoleToolbar(ui.ConsoleToolbarState{
		DataSourceOptions: sortedDataSourceNames(dsList),
		ActiveDataSource:  activeName,
		Engine:            engine,
		ColorTag:          colorTag,
		SchemaOptions:     schemaOpts,
		ActiveSchema:      schema,
		TxMode:            txMode,
		InTransaction:     inTx,
		PageLimit:         pageLimit,
		Running:           running,
		ReadOnly:          readOnly,
	}, msg)
}

func (c *databaseController) refreshSQLToolbar(docID string) {
	if c.client == nil {
		return
	}
	items := c.buildSQLToolbarItems(docID)
	_, _ = c.client.SetEditorToolbar(pluginapi.SetEditorToolbarRequest{
		ID:         ui.EditorToolbarSQLID,
		LanguageID: "sql",
		Items:      items,
	}, c.handleConsoleToolbarEvent)
	_, _ = c.client.SetEditorToolbar(pluginapi.SetEditorToolbarRequest{
		ID:         ui.EditorToolbarRedisID,
		LanguageID: "redis",
		Items:      items,
	}, c.handleConsoleToolbarEvent)
}

func (c *databaseController) handleConsoleToolbarEvent(ev pluginapi.ViewEvent) error {
	act := ev.ActionID
	if act == "" {
		act = ev.NodeID
	}
	docID := ev.DocumentID

	switch act {
	case ui.ConsoleActRun:
		c.triggerExecuteDocument(docID, false, false)
	case ui.ConsoleActStop:
		dsID := c.resolveDataSourceForDoc(docID, "")
		c.cancelRunningQuery(dsID)
	case ui.ConsoleActExplain:
		c.triggerExecuteDocument(docID, false, true)
	case ui.ConsoleActDataSource:
		var activeChanged string
		c.mu.Lock()
		for _, ds := range c.dataSources {
			if ds.Name == ev.Value || ds.ID == ev.Value {
				if c.activeDSID != ds.ID {
					c.activeDSID = ds.ID
					activeChanged = ds.ID
				}
				defSchema := ""
				if cat := c.catalogs[ds.ID]; cat != nil {
					for _, sc := range cat.Schemas {
						if sc.IsDefault {
							defSchema = sc.Name
							break
						}
					}
					if defSchema == "" && len(cat.Schemas) > 0 {
						defSchema = cat.Schemas[0].Name
					}
				}
				if b, ok := c.consoles[docID]; ok {
					b.DataSourceID = ds.ID
					b.Schema = defSchema
					b.TxMode = ds.TxMode
				}
				break
			}
		}
		c.mu.Unlock()
		c.refreshSQLToolbar(docID)
		c.refreshStatusBar()
		if activeChanged != "" {
			c.emitSchemaChange(pluginapi.DatabaseEventActiveDataSourceChanged, activeChanged, "", "")
		}
	case ui.ConsoleActSchema:
		c.mu.Lock()
		if b, ok := c.consoles[docID]; ok {
			b.Schema = ev.Value
		} else if docID != "" {
			c.consoles[docID] = &consoleBinding{
				DocumentID:   docID,
				DataSourceID: c.activeDSID,
				Schema:       ev.Value,
			}
		}
		c.mu.Unlock()
		c.refreshSQLToolbar(docID)
	case ui.ConsoleActTxMode:
		mode := model.TxModeAuto
		if strings.EqualFold(ev.Value, "manual") {
			mode = model.TxModeManual
		}
		c.mu.Lock()
		if b, ok := c.consoles[docID]; ok {
			b.TxMode = mode
		} else if docID != "" {
			c.consoles[docID] = &consoleBinding{
				DocumentID:   docID,
				DataSourceID: c.activeDSID,
				TxMode:       mode,
			}
		}
		c.mu.Unlock()
		c.refreshSQLToolbar(docID)
	case ui.ConsoleActCommit:
		dsID := c.resolveDataSourceForDoc(docID, "")
		c.goAsync(func(ctx context.Context) {
			c.commitOrRollbackTx(ctx, dsID, true)
		})
	case ui.ConsoleActRollback:
		dsID := c.resolveDataSourceForDoc(docID, "")
		c.goAsync(func(ctx context.Context) {
			c.commitOrRollbackTx(ctx, dsID, false)
		})
	case ui.ConsoleActPageLimit:
		if n, err := strconv.Atoi(strings.TrimSpace(ev.Value)); err == nil && n > 0 {
			c.mu.Lock()
			if b, ok := c.consoles[docID]; ok {
				b.PageLimit = n
			} else if docID != "" {
				c.consoles[docID] = &consoleBinding{
					DocumentID:   docID,
					DataSourceID: c.activeDSID,
					PageLimit:    n,
				}
			}
			c.mu.Unlock()
			c.refreshSQLToolbar(docID)
		}
	case ui.ConsoleActFormat:
		c.formatDocument(docID)
	case ui.ConsoleActHistory:
		c.mu.Lock()
		c.outputState.ActiveTab = ui.OutputTabHistoryID
		c.mu.Unlock()
		c.refreshOutput()
		_ = c.client.ShowToolWindow(ui.ToolWindowOutputID, true)
	}
	return nil
}

func (c *databaseController) commitOrRollbackTx(ctx context.Context, dsID string, commit bool) {
	c.mu.RLock()
	ac := c.conns[dsID]
	c.mu.RUnlock()
	if ac == nil || ac.session == nil {
		return
	}
	var err error
	if commit {
		err = ac.session.Commit(ctx)
	} else {
		err = ac.session.Rollback(ctx)
	}
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	msg := c.messages()
	if commit {
		c.showInfoBalloon(msg.T(i18n.KeyNotifyCommitted), pluginapi.SeveritySuccess)
	} else {
		c.showInfoBalloon(msg.T(i18n.KeyNotifyRolledBack), pluginapi.SeverityInfo)
	}
	c.refreshSQLToolbar("")
}

func (c *databaseController) refreshGutterMarkers(path, docID, text string) {
	if c.client == nil || strings.TrimSpace(path) == "" {
		return
	}
	dsID := c.resolveDataSourceForDoc(docID, path)
	engine := model.EnginePostgres
	if ds, ok := c.getDataSource(dsID); ok {
		engine = ds.Engine
	}
	if !engine.IsSQL() && engine != model.EngineRedis {
		return
	}

	msg := c.messages()
	var markers []pluginapi.GutterMarker
	if engine == model.EngineRedis {
		if spans, err := redisdrv.SplitCommandSpans(text); err == nil {
			markers = make([]pluginapi.GutterMarker, 0, len(spans))
			for i, sp := range spans {
				markers = append(markers, pluginapi.GutterMarker{
					ID:      fmt.Sprintf("redis_cmd_%d_%d", sp.StartLine, i),
					Line:    sp.StartLine,
					IconSVG: assets.GutterRunSVG,
					Tooltip: msg.T(i18n.KeyRedisGutterRun),
					Group:   "database_run",
					Payload: strconv.Itoa(sp.StartByte),
				})
			}
		}
	} else {
		spans := sqlengine.SplitStatements(text, engine)
		markers = make([]pluginapi.GutterMarker, 0, len(spans))
		for i, sp := range spans {
			markers = append(markers, pluginapi.GutterMarker{
				ID:      fmt.Sprintf("sql_stmt_%d_%d", sp.StartLine, i),
				Line:    sp.StartLine,
				IconSVG: assets.GutterRunSVG,
				Tooltip: msg.T(i18n.KeyConsoleGutterRun),
				Group:   "database_run",
				Payload: strconv.Itoa(sp.StartByte),
			})
		}
	}

	_, _ = c.client.SetGutterMarkers(pluginapi.SetGutterMarkersRequest{
		Namespace: gutterNamespace,
		Path:      path,
		Markers:   markers,
	}, c.handleGutterClick)
}

func (c *databaseController) handleGutterClick(ev pluginapi.GutterMarkerClickEvent) error {
	startByte, err := strconv.Atoi(strings.TrimSpace(ev.Payload))
	if err != nil {
		startByte = 0
	}
	resp, err := c.client.GetDocument(pluginapi.GetDocumentRequest{Path: ev.Path})
	if err != nil || !resp.HasDocument || resp.Document == nil {
		return nil
	}
	doc := resp.Document
	dsID := c.resolveDataSourceForDoc(doc.ID, doc.Path)
	ds, ok := c.getDataSource(dsID)
	if !ok {
		c.showErrorBalloon(errNoDataSource.Error())
		return nil
	}
	if ds.Engine == model.EngineRedis {
		sp, found, cerr := redisdrv.CommandAtOffset(doc.Text, startByte)
		if cerr != nil {
			c.showErrorBalloon(cerr.Error())
			return nil
		}
		if !found || strings.TrimSpace(sp.Raw) == "" {
			return nil
		}
		c.executeStatementsGuarded(ds, doc.ID, doc.Path, []string{sp.Raw}, false)
		return nil
	}
	span, ok := sqlengine.StatementAtOffset(doc.Text, ds.Engine, startByte)
	if !ok || strings.TrimSpace(span.SQL) == "" {
		return nil
	}
	c.executeStatementsGuarded(ds, doc.ID, doc.Path, []string{span.SQL}, false)
	return nil
}

func (c *databaseController) resolveDataSourceForDoc(docID, path string) string {
	if b := c.resolveConsoleBinding(docID, path); b != nil && b.DataSourceID != "" {
		return b.DataSourceID
	}
	return c.resolveDefaultDataSourceID()
}

func (c *databaseController) triggerExecuteActiveEditor(runAll, explainOnly bool) {
	resp, err := c.client.ActiveDocument()
	if err != nil || !resp.HasDocument || resp.Document == nil {
		return
	}
	c.executeDocSnapshot(resp.Document, runAll, explainOnly)
}

func (c *databaseController) triggerExecuteDocument(docID string, runAll, explainOnly bool) {
	var resp pluginapi.ActiveDocumentResponse
	var err error
	if docID != "" {
		resp, err = c.client.GetDocument(pluginapi.GetDocumentRequest{DocumentID: docID})
	}
	if err != nil || !resp.HasDocument || resp.Document == nil {
		resp, err = c.client.ActiveDocument()
	}
	if err != nil || !resp.HasDocument || resp.Document == nil {
		return
	}
	c.executeDocSnapshot(resp.Document, runAll, explainOnly)
}

func (c *databaseController) executeDocSnapshot(doc *pluginapi.EditorDocumentSnapshot, runAll, explainOnly bool) {
	dsID := c.resolveDataSourceForDoc(doc.ID, doc.Path)
	ds, ok := c.getDataSource(dsID)
	if !ok {
		c.showErrorBalloon(errNoDataSource.Error())
		return
	}

	var stmts []string
	if ds.Engine == model.EngineRedis {
		var spans []redisdrv.CommandSpan
		var perr error
		if selText := extractSelectedText(doc); strings.TrimSpace(selText) != "" {
			spans, perr = redisdrv.SplitCommandSpans(selText)
		} else if runAll {
			spans, perr = redisdrv.SplitCommandSpans(doc.Text)
		} else {
			offset := doc.CaretOffsetUTF8
			if offset == 0 && (doc.Caret.Line > 0 || doc.Caret.Column > 0) {
				offset = lineColToByteOffset(doc.Text, doc.Caret.Line, doc.Caret.Column)
			}
			var sp redisdrv.CommandSpan
			var found bool
			sp, found, perr = redisdrv.CommandAtOffset(doc.Text, offset)
			if found {
				spans = []redisdrv.CommandSpan{sp}
			}
		}
		if perr != nil {
			c.showErrorBalloon(perr.Error())
			return
		}
		for _, sp := range spans {
			stmts = append(stmts, sp.Raw)
		}
		if len(stmts) == 0 {
			c.showInfoBalloon(c.messages().T(i18n.KeyRedisNoCommand), pluginapi.SeverityWarning)
			return
		}
		c.executeStatementsGuarded(ds, doc.ID, doc.Path, stmts, false)
		return
	}

	if selText := extractSelectedText(doc); strings.TrimSpace(selText) != "" {
		for _, sp := range sqlengine.SplitStatements(selText, ds.Engine) {
			stmts = append(stmts, sp.SQL)
		}
	} else if runAll {
		for _, sp := range sqlengine.SplitStatements(doc.Text, ds.Engine) {
			stmts = append(stmts, sp.SQL)
		}
	} else {
		offset := doc.CaretOffsetUTF8
		if offset == 0 && (doc.Caret.Line > 0 || doc.Caret.Column > 0) {
			offset = lineColToByteOffset(doc.Text, doc.Caret.Line, doc.Caret.Column)
		}
		if sp, found := sqlengine.StatementAtOffset(doc.Text, ds.Engine, offset); found {
			stmts = []string{sp.SQL}
		}
	}

	if len(stmts) == 0 {
		c.showInfoBalloon(c.messages().T(i18n.KeyConsoleNoStatement), pluginapi.SeverityWarning)
		return
	}

	c.executeStatementsGuarded(ds, doc.ID, doc.Path, stmts, explainOnly)
}

func (c *databaseController) executeStatementsGuarded(ds model.DataSourceConfig, docID, docPath string, stmts []string, explainOnly bool) {
	msg := c.messages()
	var combinedText string
	var displayText string
	var isReadOnly bool
	var isDestructive bool
	var destructiveReason string
	var requiresProdConfirm bool
	var prodWarnReason string
	var roMsg string
	var destrTitle string
	var codeLang string

	if ds.Engine == model.EngineRedis {
		combinedText = strings.Join(stmts, "\n")
		displayText = redisdrv.RedactSensitiveScript(combinedText)
		rcls, rerr := redisdrv.ClassifyScript(combinedText)
		if rerr != nil {
			c.showErrorBalloon(rerr.Error())
			return
		}
		isReadOnly = rcls.IsReadOnly
		isDestructive = rcls.IsDestructive
		destructiveReason = rcls.DestructiveReason
		requiresProdConfirm = rcls.RequiresProdConfirmation
		prodWarnReason = rcls.ProdWarningReason
		roMsg = msg.T(i18n.KeyRedisReadOnlyBlocked, ds.Name)
		destrTitle = msg.T(i18n.KeyRedisDestructiveTitle)
		codeLang = "text"
		explainOnly = false
	} else {
		combinedText = strings.Join(stmts, ";\n")
		displayText = combinedText
		cls := sqlengine.Classify(combinedText, ds.Engine)
		isReadOnly = cls.IsReadOnly
		isDestructive = cls.IsDestructive
		destructiveReason = cls.DestructiveReason
		roMsg = msg.T(i18n.KeySafetyReadOnlyBlocked, ds.Name)
		destrTitle = msg.T(i18n.KeySafetyDestructiveTitle)
		codeLang = "sql"
	}

	// 1. Read-Only enforcement guard (unless strictly EXPLAIN without ANALYZE).
	if ds.ReadOnly && !explainOnly && !isReadOnly {
		c.appendExecutionLog(ui.ExecutionLogEntry{
			Timestamp:    time.Now().Format("15:04:05"),
			DataSource:   ds.Name,
			SQL:          displayText,
			ErrorMessage: roMsg,
		})
		c.refreshOutput()
		c.showInfoBalloon(roMsg, pluginapi.SeverityWarning)
		return
	}

	// 2. Restricted Mode guard before opening/using DB connections.
	proceed := func() {
		c.mu.RLock()
		confirmDestr := c.settings.ConfirmDestructiveSQL
		c.mu.RUnlock()

		// 3. Destructive statement/command or production-hazardous command (e.g. KEYS on prod) confirmation guard.
		needConfirm := !explainOnly && confirmDestr && (isDestructive || (ds.ColorTag == model.ColorTagProd && requiresProdConfirm))
		if needConfirm {
			reason := destructiveReason
			if reason == "" {
				reason = prodWarnReason
			}
			body := msg.T(i18n.KeySafetyDestructiveBody, reason, ds.Name)
			if ds.ColorTag == model.ColorTagProd {
				body = msg.T(i18n.KeySafetyDestructiveProd, ds.Name) + "\n\n" + body
			}
			_, _ = c.client.ShowModalDialog(pluginapi.ShowModalDialogRequest{
				ID:      ui.DialogIDConfirmDestr,
				Title:   destrTitle,
				Message: body,
				Width:   520,
				Body: &pluginapi.ViewNode{
					ID:       "destructive_sql_preview",
					Type:     pluginapi.NodeCode,
					Language: codeLang,
					Value:    displayText,
					ReadOnly: true,
					MaxLines: 10,
				},
				Buttons: []pluginapi.ModalDialogButton{
					{ID: ui.DialogBtnCancel, Label: msg.T(i18n.KeyDialogBtnCancel)},
					{ID: "execute", Label: msg.T(i18n.KeyConsoleRun), Danger: true},
				},
			}, func(res pluginapi.ModalDialogResult) error {
				if !res.Cancelled && res.ButtonID == "execute" {
					c.dispatchSQLAsync(ds, docID, docPath, stmts, explainOnly)
				}
				return nil
			})
			return
		}

		c.dispatchSQLAsync(ds, docID, docPath, stmts, explainOnly)
	}

	c.runWithTrustCheck(ds.ID, proceed)
}

func (c *databaseController) dispatchSQLAsync(ds model.DataSourceConfig, docID, docPath string, stmts []string, explainOnly bool) {
	binding := c.resolveConsoleBinding(docID, docPath)
	c.mu.RLock()
	pageSize := c.settings.DefaultPageSize
	maxCell := c.settings.MaxCellPreviewBytes
	timeoutSec := ds.QueryTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = c.settings.QueryTimeoutSec
	}
	c.mu.RUnlock()

	schema := ""
	txMode := ds.TxMode
	if binding != nil {
		if binding.PageLimit > 0 {
			pageSize = binding.PageLimit
		}
		schema = binding.Schema
		if binding.TxMode != "" {
			txMode = binding.TxMode
		}
	} else if ds.DefaultPageSize > 0 {
		pageSize = ds.DefaultPageSize
	}

	c.goAsync(func(rootCtx context.Context) {
		queryCtx, cancel := context.WithTimeout(rootCtx, time.Duration(timeoutSec)*time.Second)
		defer cancel()

		queryID := c.querySeq.Add(1)
		c.queryMu.Lock()
		prev := c.activeQuery[ds.ID]
		c.activeQuery[ds.ID] = activeQueryEntry{id: queryID, cancel: cancel}
		c.queryMu.Unlock()
		if prev.cancel != nil {
			prev.cancel()
		}

		c.refreshStatusBar()
		c.refreshSQLToolbar(docID)

		defer func() {
			c.queryMu.Lock()
			if cur, ok := c.activeQuery[ds.ID]; ok && cur.id == queryID {
				delete(c.activeQuery, ds.ID)
			}
			c.queryMu.Unlock()
			c.refreshStatusBar()
			c.refreshSQLToolbar(docID)
		}()

		sess, _, err := c.ensureSession(queryCtx, ds.ID)
		if err != nil {
			loggedAll := strings.Join(stmts, ";\n")
			if ds.Engine == model.EngineRedis {
				loggedAll = redisdrv.RedactSensitiveScript(strings.Join(stmts, "\n"))
			}
			c.appendExecutionLog(ui.ExecutionLogEntry{
				Timestamp:    time.Now().Format("15:04:05"),
				DataSource:   ds.Name,
				SQL:          loggedAll,
				ErrorMessage: err.Error(),
			})
			c.refreshOutput()
			c.showErrorBalloon(err.Error())
			return
		}

		if explainOnly {
			plan, err := sess.Explain(queryCtx, stmts[0])
			if err != nil {
				c.appendExecutionLog(ui.ExecutionLogEntry{
					Timestamp:    time.Now().Format("15:04:05"),
					DataSource:   ds.Name,
					SQL:          stmts[0],
					ErrorMessage: err.Error(),
				})
				c.refreshOutput()
				c.showErrorBalloon(err.Error())
				return
			}
			c.mu.Lock()
			c.outputState.ExplainPlan = plan
			c.outputState.ActiveTab = ui.OutputTabExplainID
			c.mu.Unlock()
			c.refreshOutput()
			_ = c.client.ShowToolWindow(ui.ToolWindowOutputID, false)
			return
		}

		if ds.Engine.IsSQL() && txMode == model.TxModeManual && !sess.InTransaction() {
			_ = sess.Begin(queryCtx)
		}

		msg := c.messages()
		var newResultTabs []ui.OutputResultTab

		for i, stmt := range stmts {
			loggedStmt := stmt
			if ds.Engine == model.EngineRedis {
				loggedStmt = redisdrv.RedactSensitiveCommand(stmt)
			}

			start := time.Now()
			res, qerr := sess.Query(queryCtx, stmt, driver.QueryOptions{
				PageSize:     pageSize,
				MaxCellBytes: maxCell,
				Schema:       schema,
			})
			elapsedMs := time.Since(start).Milliseconds()

			histEntry := model.HistoryEntry{
				Timestamp:    time.Now().UTC(),
				DataSourceID: ds.ID,
				Schema:       schema,
				SQL:          loggedStmt,
				ElapsedMs:    elapsedMs,
			}
			if qerr != nil {
				histEntry.ErrText = qerr.Error()
				if c.store != nil {
					_ = c.store.AppendHistory(histEntry)
				}
				c.appendExecutionLog(ui.ExecutionLogEntry{
					Timestamp:    time.Now().Format("15:04:05"),
					DataSource:   ds.Name,
					SQL:          loggedStmt,
					ErrorMessage: qerr.Error(),
				})
				c.reloadHistoryIntoState()
				c.refreshOutput()
				_ = c.client.ShowToolWindow(ui.ToolWindowOutputID, false)
				c.showErrorBalloon(msg.T(i18n.KeyErrQueryFailed, qerr.Error()))
				return
			}

			// When a Redis console executes SELECT <db>, update only this console's active DB
			// target (the underlying driver runs SELECT on an isolated conn without polluting pools).
			if ds.Engine == model.EngineRedis {
				if tokArgs, terr := redisdrv.TokenizeCommand(stmt); terr == nil && len(tokArgs) >= 2 && strings.EqualFold(tokArgs[0], "SELECT") {
					if dbIdx, perr := redisdrv.ParseDBIndex(tokArgs[1]); perr == nil {
						schema = redisdrv.FormatDBName(dbIdx)
						c.mu.Lock()
						if b, ok := c.consoles[docID]; ok {
							b.Schema = schema
						} else if docPath != "" {
							if b, ok := c.consoles[docPath]; ok {
								b.Schema = schema
							}
						}
						c.mu.Unlock()
					}
				}
			}

			rowsAffected := res.AffectedRows
			if len(res.Columns) > 0 {
				rowsAffected = int64(len(res.Rows))
			}
			histEntry.RowsAffected = rowsAffected
			if c.store != nil {
				_ = c.store.AppendHistory(histEntry)
			}

			var summary string
			if len(res.Columns) > 0 {
				summary = msg.T(i18n.KeyConsoleCompletedRows, len(res.Rows), res.ElapsedMs)
				tabSeq := c.resultSeq.Add(1)
				title := fmt.Sprintf("Result %d", i+1)
				newResultTabs = append(newResultTabs, ui.OutputResultTab{
					ID:    fmt.Sprintf("result_%d", tabSeq),
					Title: title,
					Grid: ui.GridState{
						TableNodeID:          fmt.Sprintf("result_table_%d", tabSeq),
						Result:               res,
						PageSize:             pageSize,
						ReadOnly:             ds.ReadOnly,
						ExportFormat:         "CSV",
						ShowInspector:        true,
						IncludeInlineToolbar: true,
					},
				})
			} else {
				summary = msg.T(i18n.KeyConsoleCompletedDML, res.AffectedRows, res.ElapsedMs)
			}

			c.appendExecutionLog(ui.ExecutionLogEntry{
				Timestamp:  time.Now().Format("15:04:05"),
				DataSource: ds.Name,
				SQL:        loggedStmt,
				Summary:    summary,
			})
		}

		c.reloadHistoryIntoState()
		c.mu.Lock()
		if len(newResultTabs) > 0 {
			c.outputState.ResultTabs = newResultTabs
			c.outputState.ActiveTab = newResultTabs[0].ID
		} else {
			c.outputState.ActiveTab = ui.OutputTabLogID
		}
		c.mu.Unlock()

		c.refreshOutput()
		_ = c.client.ShowToolWindow(ui.ToolWindowOutputID, false)
	})
}

func (c *databaseController) cancelRunningQuerySilent(dsID string) {
	c.queryMu.Lock()
	entry, ok := c.activeQuery[dsID]
	if ok {
		delete(c.activeQuery, dsID)
	}
	c.queryMu.Unlock()

	if entry.cancel != nil {
		entry.cancel()
	}

	c.mu.RLock()
	ac := c.conns[dsID]
	c.mu.RUnlock()
	if ac != nil && ac.session != nil {
		sess := ac.session
		c.goAsync(func(_ context.Context) {
			ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_ = sess.Cancel(ctx)
		})
	}
}

func (c *databaseController) cancelRunningQuery(dsID string) {
	c.cancelRunningQuerySilent(dsID)
	c.showInfoBalloon(c.messages().T(i18n.KeyConsoleCancelled), pluginapi.SeverityInfo)
}

func (c *databaseController) appendExecutionLog(entry ui.ExecutionLogEntry) {
	c.mu.Lock()
	c.outputState.Logs = append(c.outputState.Logs, entry)
	if len(c.outputState.Logs) > 200 {
		c.outputState.Logs = c.outputState.Logs[len(c.outputState.Logs)-200:]
	}
	c.mu.Unlock()
}

func (c *databaseController) reloadHistoryIntoState() {
	if c.store == nil {
		return
	}
	if hist, err := c.store.LoadHistory("", 100); err == nil {
		c.mu.Lock()
		c.outputState.History = hist
		c.mu.Unlock()
	}
}

func (c *databaseController) handleOutputEvent(ev pluginapi.ViewEvent) error {
	switch ev.EventType {
	case pluginapi.ViewEventTabSelect:
		if ev.TabID != "" {
			c.mu.Lock()
			c.outputState.ActiveTab = ev.TabID
			c.mu.Unlock()
			c.refreshOutput()
		}
		return nil

	case pluginapi.ViewEventTabClose:
		if ev.TabID != "" {
			c.mu.Lock()
			kept := make([]ui.OutputResultTab, 0, len(c.outputState.ResultTabs))
			for _, t := range c.outputState.ResultTabs {
				if t.ID != ev.TabID {
					kept = append(kept, t)
				}
			}
			c.outputState.ResultTabs = kept
			if c.outputState.ActiveTab == ev.TabID {
				if len(kept) > 0 {
					c.outputState.ActiveTab = kept[0].ID
				} else {
					c.outputState.ActiveTab = ui.OutputTabLogID
				}
			}
			c.mu.Unlock()
			c.refreshOutput()
		}
		return nil

	case pluginapi.ViewEventActivate:
		if ev.NodeID == ui.OutputHistoryTableID && strings.TrimSpace(ev.Payload) != "" {
			dsID := c.resolveDefaultDataSourceID()
			if dsID != "" {
				_ = c.openQueryConsole(dsID, ev.Payload)
			}
		}
		return nil

	case pluginapi.ViewEventSelect:
		if ev.Row != nil {
			c.mu.Lock()
			for i := range c.outputState.ResultTabs {
				if c.outputState.ResultTabs[i].ID == c.outputState.ActiveTab || c.outputState.ResultTabs[i].Grid.TableNodeID == ev.NodeID {
					c.outputState.ResultTabs[i].Grid.SelectedRow = *ev.Row
					c.outputState.ResultTabs[i].Grid.HasSelection = true
					if ev.Column != nil {
						c.outputState.ResultTabs[i].Grid.SelectedCol = *ev.Column
					}
					break
				}
			}
			c.mu.Unlock()
			c.refreshOutput()
		}
		return nil

	case pluginapi.ViewEventToolbar, pluginapi.ViewEventClick:
		act := ev.ActionID
		if act == "" {
			act = ev.NodeID
		}
		c.handleOutputToolbarAction(act, ev.Value)
		return nil

	case pluginapi.ViewEventContextMenu:
		c.mu.RLock()
		var activeTab *ui.OutputResultTab
		for i := range c.outputState.ResultTabs {
			if c.outputState.ResultTabs[i].ID == c.outputState.ActiveTab {
				cp := c.outputState.ResultTabs[i]
				activeTab = &cp
				break
			}
		}
		dsID := c.activeDSID
		c.mu.RUnlock()
		if activeTab == nil || activeTab.Grid.Result == nil {
			return nil
		}
		switch ev.MenuItemID {
		case ui.GridMenuCopyCell:
			row, col := activeTab.Grid.SelectedRow, activeTab.Grid.SelectedCol
			if ev.Row != nil {
				row = *ev.Row
			}
			if ev.Column != nil {
				col = *ev.Column
			}
			if row >= 0 && row < len(activeTab.Grid.Result.Rows) && col >= 0 && col < len(activeTab.Grid.Result.Rows[row]) {
				cell := activeTab.Grid.Result.Rows[row][col]
				if cell.IsNull {
					_ = c.client.WriteClipboard("NULL")
				} else {
					_ = c.client.WriteClipboard(cell.Display)
				}
			}
		case ui.GridMenuExportCSV:
			c.triggerExportResult(dsID, "", "query_result", activeTab.Grid.Result, parseExportFormat("CSV"))
		case ui.GridMenuExportJSON:
			c.triggerExportResult(dsID, "", "query_result", activeTab.Grid.Result, parseExportFormat("JSON"))
		case ui.GridMenuExportSQL:
			c.triggerExportResult(dsID, "", "query_result", activeTab.Grid.Result, parseExportFormat("SQL"))
		}
		return nil
	}
	return nil
}

func (c *databaseController) handleOutputToolbarAction(act, value string) {
	c.mu.Lock()
	idx := -1
	for i := range c.outputState.ResultTabs {
		if c.outputState.ResultTabs[i].ID == c.outputState.ActiveTab {
			idx = i
			break
		}
	}
	if idx < 0 {
		c.mu.Unlock()
		return
	}
	switch act {
	case ui.GridActExportFormat:
		if value != "" {
			c.outputState.ResultTabs[idx].Grid.ExportFormat = value
		}
		c.mu.Unlock()
	case ui.GridActExport:
		res := c.outputState.ResultTabs[idx].Grid.Result
		fmtLabel := c.outputState.ResultTabs[idx].Grid.ExportFormat
		dsID := c.activeDSID
		c.mu.Unlock()
		c.triggerExportResult(dsID, "", "query_result", res, parseExportFormat(fmtLabel))
	case ui.GridActToggleInsp:
		c.outputState.ResultTabs[idx].Grid.ShowInspector = !c.outputState.ResultTabs[idx].Grid.ShowInspector
		c.mu.Unlock()
		c.refreshOutput()
	default:
		c.mu.Unlock()
	}
}

func (c *databaseController) formatActiveEditor() {
	c.formatDocument("")
}

func (c *databaseController) formatDocument(docID string) {
	var resp pluginapi.ActiveDocumentResponse
	var err error
	if docID != "" {
		resp, err = c.client.GetDocument(pluginapi.GetDocumentRequest{DocumentID: docID})
	}
	if err != nil || !resp.HasDocument || resp.Document == nil {
		resp, err = c.client.ActiveDocument()
	}
	if err != nil || !resp.HasDocument || resp.Document == nil {
		return
	}
	doc := resp.Document
	dsID := c.resolveDataSourceForDoc(doc.ID, doc.Path)
	engine := model.EnginePostgres
	if ds, ok := c.getDataSource(dsID); ok {
		engine = ds.Engine
	}
	if !engine.IsSQL() && engine != model.EngineRedis {
		return
	}
	formatted := sqlengine.FormatSQL(doc.Text, engine)
	if formatted == doc.Text {
		return
	}
	start := 0
	end := len(doc.Text)
	_, _ = c.client.ApplyEdit(pluginapi.ApplyEditRequest{
		DocumentID:      doc.ID,
		ExpectedVersion: doc.Version,
		Edits: []pluginapi.EditorTextEdit{
			{
				StartOffsetUTF8: &start,
				EndOffsetUTF8:   &end,
				Text:            formatted,
			},
		},
	})
}

func extractSelectedText(doc *pluginapi.EditorDocumentSnapshot) string {
	if doc == nil || len(doc.Selections) == 0 {
		return ""
	}
	sel := doc.Selections[0]
	a := lineColToByteOffset(doc.Text, sel.Anchor.Line, sel.Anchor.Column)
	b := lineColToByteOffset(doc.Text, sel.Head.Line, sel.Head.Column)
	if a == b {
		return ""
	}
	if a > b {
		a, b = b, a
	}
	if a < 0 {
		a = 0
	}
	if b > len(doc.Text) {
		b = len(doc.Text)
	}
	return doc.Text[a:b]
}
