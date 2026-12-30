package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
	"go.yaml.in/yaml/v3"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/sqlite"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/ui"
)

type mockHost struct {
	mu sync.Mutex

	workspaceInfo      pluginapi.WorkspaceInfoResponse
	workspaceInfoErr   error
	settings           map[string]any
	secrets            map[string]string
	secretsAvail       bool
	sshProfiles        []pluginapi.SSHProfileInfo
	registeredAct      map[string]bool
	actionHandlers     map[string]pluginapi.CallbackHandler
	viewHandlers       map[string]pluginapi.CallbackHandler
	tabHandlers        map[string]pluginapi.CallbackHandler
	toolbarHandler     pluginapi.CallbackHandler
	gutterHandler      pluginapi.CallbackHandler
	workspaceSub       pluginapi.CallbackHandler
	completionCB       pluginapi.CallbackHandler
	hoverCB            pluginapi.CallbackHandler
	formattingCB       pluginapi.CallbackHandler
	definitionCB       pluginapi.CallbackHandler
	schemaProviderReq  *pluginapi.RegisterDatabaseSchemaProviderRequest
	schemaProviderCB   pluginapi.CallbackHandler
	schemaChanges      []pluginapi.NotifyDatabaseSchemaChangedRequest
	modalCallbacks     map[string]pluginapi.CallbackHandler
	modalRequests      []pluginapi.ShowModalDialogRequest
	modalUpdates       []pluginapi.UpdateModalDialogRequest
	closedModals       []string
	registeredToolWins map[string]pluginapi.RegisterToolWindowRequest
	toolWindows        map[string]pluginapi.UpdateToolWindowRequest
	openedTabs         map[string]pluginapi.OpenEditorTabRequest
	closedTabs         []string
	dataTables         map[string]pluginapi.ViewDataTable
	virtualDocs        []pluginapi.OpenVirtualDocumentRequest
	activeDoc          *pluginapi.EditorDocumentSnapshot
	docsByID           map[string]*pluginapi.EditorDocumentSnapshot
	docsByPath         map[string]*pluginapi.EditorDocumentSnapshot
	gutterMarkers      map[string][]pluginapi.GutterMarker
	balloons           []pluginapi.ShowBalloonRequest
	clipboard          string
	executedActions    []pluginapi.ExecuteActionRequest
	statusBar          pluginapi.SetStatusBarItemRequest
	pickFilesPaths     []string
	saveDestPath       string
	appliedEdits       []pluginapi.ApplyEditRequest
	nextHandle         pluginapi.Handle
}

func newMockHost(trusted bool, projectRoot string) *mockHost {
	return &mockHost{
		workspaceInfo: pluginapi.WorkspaceInfoResponse{
			HasProject:  true,
			ProjectRoot: projectRoot,
			Trusted:     trusted,
		},
		settings:           make(map[string]any),
		secrets:            make(map[string]string),
		secretsAvail:       true,
		registeredAct:      map[string]bool{actionMybatisXGenerateFromDDL: true},
		actionHandlers:     make(map[string]pluginapi.CallbackHandler),
		viewHandlers:       make(map[string]pluginapi.CallbackHandler),
		tabHandlers:        make(map[string]pluginapi.CallbackHandler),
		modalCallbacks:     make(map[string]pluginapi.CallbackHandler),
		registeredToolWins: make(map[string]pluginapi.RegisterToolWindowRequest),
		toolWindows:        make(map[string]pluginapi.UpdateToolWindowRequest),
		openedTabs:         make(map[string]pluginapi.OpenEditorTabRequest),
		dataTables:         make(map[string]pluginapi.ViewDataTable),
		docsByID:           make(map[string]*pluginapi.EditorDocumentSnapshot),
		docsByPath:         make(map[string]*pluginapi.EditorDocumentSnapshot),
		gutterMarkers:      make(map[string][]pluginapi.GutterMarker),
		nextHandle:         100,
	}
}

func (h *mockHost) allocHandle() pluginapi.Handle {
	h.nextHandle++
	return h.nextHandle
}

func (h *mockHost) InvokeHost(service, method string, payload []byte, cb pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	switch service {
	case pluginapi.ServiceSettings:
		switch method {
		case pluginapi.MethodSettingsRegisterPage:
			return h.allocHandle(), nil, nil
		case pluginapi.MethodSettingsGet:
			var req pluginapi.GetSettingRequest
			_ = json.Unmarshal(payload, &req)
			val, found := h.settings[req.Key]
			raw, _ := json.Marshal(pluginapi.GetSettingResponse{Found: found, Value: val})
			return 0, raw, nil
		case pluginapi.MethodSettingsSet:
			var req pluginapi.SetSettingRequest
			_ = json.Unmarshal(payload, &req)
			h.settings[req.Key] = req.Value
			return 0, nil, nil
		}

	case pluginapi.ServiceWorkspace:
		switch method {
		case pluginapi.MethodWorkspaceInfo:
			if h.workspaceInfoErr != nil {
				return 0, nil, h.workspaceInfoErr
			}
			raw, _ := json.Marshal(h.workspaceInfo)
			return 0, raw, nil
		case pluginapi.MethodWorkspaceSubscribeEvents:
			h.workspaceSub = cb
			return h.allocHandle(), nil, nil
		}

	case pluginapi.ServiceActions:
		switch method {
		case pluginapi.MethodActionRegister:
			var req pluginapi.RegisterActionRequest
			_ = json.Unmarshal(payload, &req)
			h.registeredAct[req.ID] = true
			h.actionHandlers[req.ID] = cb
			return h.allocHandle(), nil, nil
		case pluginapi.MethodActionHas:
			var req pluginapi.HasActionRequest
			_ = json.Unmarshal(payload, &req)
			raw, _ := json.Marshal(pluginapi.HasActionResponse{Exists: h.registeredAct[req.ID]})
			return 0, raw, nil
		}

	case pluginapi.ServiceViews:
		switch method {
		case pluginapi.MethodViewRegisterToolWindow:
			var req pluginapi.RegisterToolWindowRequest
			_ = json.Unmarshal(payload, &req)
			h.viewHandlers[req.ID] = cb
			h.registeredToolWins[req.ID] = req
			h.toolWindows[req.ID] = pluginapi.UpdateToolWindowRequest{
				ID:      req.ID,
				Title:   req.Title,
				Toolbar: req.Toolbar,
				Root:    req.Root,
			}
			return h.allocHandle(), nil, nil
		case pluginapi.MethodViewUpdateToolWindow:
			var req pluginapi.UpdateToolWindowRequest
			_ = json.Unmarshal(payload, &req)
			prev := h.toolWindows[req.ID]
			if !req.UpdateToolbar && len(req.Toolbar) == 0 {
				req.Toolbar = prev.Toolbar
			}
			h.toolWindows[req.ID] = req
			return 0, nil, nil
		case pluginapi.MethodViewShowToolWindow:
			return 0, nil, nil
		case pluginapi.MethodViewSetStatusBarItem:
			var req pluginapi.SetStatusBarItemRequest
			_ = json.Unmarshal(payload, &req)
			h.statusBar = req
			return h.allocHandle(), nil, nil
		case pluginapi.MethodViewOpenEditorTab:
			var req pluginapi.OpenEditorTabRequest
			_ = json.Unmarshal(payload, &req)
			h.openedTabs[req.ID] = req
			h.tabHandlers[req.ID] = cb
			handle := h.allocHandle()
			raw, _ := json.Marshal(pluginapi.OpenEditorTabResponse{ID: req.ID, Handle: handle})
			return handle, raw, nil
		case pluginapi.MethodViewUpdateEditorTab:
			var req pluginapi.UpdateEditorTabRequest
			_ = json.Unmarshal(payload, &req)
			cur := h.openedTabs[req.ID]
			if req.Dirty != nil {
				cur.Dirty = *req.Dirty
			}
			if req.UpdateToolbar || len(req.Toolbar) > 0 {
				cur.Toolbar = req.Toolbar
			}
			if req.Root != nil {
				cur.Root = *req.Root
			}
			h.openedTabs[req.ID] = cur
			return 0, nil, nil
		case pluginapi.MethodViewCloseEditorTab:
			var req pluginapi.CloseEditorTabRequest
			_ = json.Unmarshal(payload, &req)
			h.closedTabs = append(h.closedTabs, req.ID)
			delete(h.openedTabs, req.ID)
			return 0, nil, nil
		case pluginapi.MethodViewUpdateDataTable:
			var req pluginapi.UpdateDataTableRequest
			_ = json.Unmarshal(payload, &req)
			h.dataTables[req.SurfaceID+":"+req.NodeID] = req.Table
			return 0, nil, nil
		}

	case pluginapi.ServiceEditor:
		switch method {
		case pluginapi.MethodEditorSetToolbar:
			h.toolbarHandler = cb
			return h.allocHandle(), nil, nil
		case pluginapi.MethodEditorOpenVirtualDocument:
			var req pluginapi.OpenVirtualDocumentRequest
			_ = json.Unmarshal(payload, &req)
			h.virtualDocs = append(h.virtualDocs, req)
			snap := &pluginapi.EditorDocumentSnapshot{
				ID:         req.ID,
				Path:       req.PersistPath,
				LanguageID: req.LanguageID,
				Version:    1,
				Text:       req.Content,
				ReadOnly:   req.ReadOnly,
			}
			if snap.Path == "" {
				snap.Path = "virtual://" + req.ID
			}
			h.docsByID[req.ID] = snap
			h.docsByPath[snap.Path] = snap
			h.activeDoc = snap
			raw, _ := json.Marshal(pluginapi.OpenVirtualDocumentResponse{
				DocumentID: req.ID,
				Path:       snap.Path,
			})
			return 0, raw, nil
		case pluginapi.MethodEditorActiveDocument:
			if h.activeDoc == nil {
				raw, _ := json.Marshal(pluginapi.ActiveDocumentResponse{HasDocument: false})
				return 0, raw, nil
			}
			cp := *h.activeDoc
			raw, _ := json.Marshal(pluginapi.ActiveDocumentResponse{HasDocument: true, Document: &cp})
			return 0, raw, nil
		case pluginapi.MethodEditorGetDocument:
			var req pluginapi.GetDocumentRequest
			_ = json.Unmarshal(payload, &req)
			var doc *pluginapi.EditorDocumentSnapshot
			if req.DocumentID != "" {
				doc = h.docsByID[req.DocumentID]
			}
			if doc == nil && req.Path != "" {
				doc = h.docsByPath[req.Path]
			}
			if doc == nil {
				raw, _ := json.Marshal(pluginapi.GetDocumentResponse{HasDocument: false})
				return 0, raw, nil
			}
			cp := *doc
			raw, _ := json.Marshal(pluginapi.GetDocumentResponse{HasDocument: true, Document: &cp})
			return 0, raw, nil
		case pluginapi.MethodEditorSetGutterMarkers:
			var req pluginapi.SetGutterMarkersRequest
			_ = json.Unmarshal(payload, &req)
			h.gutterMarkers[req.Path] = req.Markers
			h.gutterHandler = cb
			return h.allocHandle(), nil, nil
		case pluginapi.MethodEditorClipboard:
			var req pluginapi.ClipboardRequest
			_ = json.Unmarshal(payload, &req)
			if req.Op == pluginapi.ClipboardOpWrite {
				h.clipboard = req.Text
				return 0, nil, nil
			}
			raw, _ := json.Marshal(pluginapi.ClipboardResponse{Text: h.clipboard})
			return 0, raw, nil
		case pluginapi.MethodEditorExecuteAction:
			var req pluginapi.ExecuteActionRequest
			_ = json.Unmarshal(payload, &req)
			h.executedActions = append(h.executedActions, req)
			raw, _ := json.Marshal(pluginapi.ExecuteActionResponse{Executed: true, ActionID: req.ActionID})
			return 0, raw, nil
		case pluginapi.MethodEditorApplyEdit:
			var req pluginapi.ApplyEditRequest
			_ = json.Unmarshal(payload, &req)
			h.appliedEdits = append(h.appliedEdits, req)
			raw, _ := json.Marshal(pluginapi.ApplyEditResponse{Applied: true, Version: req.ExpectedVersion + 1})
			return 0, raw, nil
		}

	case pluginapi.ServiceLanguages:
		switch method {
		case pluginapi.MethodLanguagesRegisterCompletionProvider:
			h.completionCB = cb
			return h.allocHandle(), nil, nil
		case pluginapi.MethodLanguagesRegisterHoverProvider:
			h.hoverCB = cb
			return h.allocHandle(), nil, nil
		case pluginapi.MethodLanguagesRegisterFormattingProvider:
			h.formattingCB = cb
			return h.allocHandle(), nil, nil
		case pluginapi.MethodLanguagesRegisterDefinitionProvider:
			h.definitionCB = cb
			return h.allocHandle(), nil, nil
		}

	case pluginapi.ServiceUI:
		switch method {
		case pluginapi.MethodUIShowModalDialog:
			var req pluginapi.ShowModalDialogRequest
			_ = json.Unmarshal(payload, &req)
			h.modalRequests = append(h.modalRequests, req)
			h.modalCallbacks[req.ID] = cb
			return h.allocHandle(), nil, nil
		case pluginapi.MethodUIUpdateModalDialog:
			var req pluginapi.UpdateModalDialogRequest
			_ = json.Unmarshal(payload, &req)
			h.modalUpdates = append(h.modalUpdates, req)
			return 0, nil, nil
		case pluginapi.MethodUICloseModalDialog:
			var req pluginapi.CloseModalDialogRequest
			_ = json.Unmarshal(payload, &req)
			h.closedModals = append(h.closedModals, req.ID)
			return 0, nil, nil
		case pluginapi.MethodUIPickFiles:
			paths := append([]string(nil), h.pickFilesPaths...)
			if cb != nil {
				h.mu.Unlock()
				resBytes, _ := json.Marshal(pluginapi.PickFilesResult{Paths: paths, Cancelled: len(paths) == 0})
				_, _ = cb(resBytes)
				h.mu.Lock()
			}
			return h.allocHandle(), nil, nil
		case pluginapi.MethodUIChooseSaveDestination:
			dest := h.saveDestPath
			if cb != nil {
				h.mu.Unlock()
				resBytes, _ := json.Marshal(pluginapi.ChooseSaveDestinationResult{Path: dest, Cancelled: dest == ""})
				_, _ = cb(resBytes)
				h.mu.Lock()
			}
			return h.allocHandle(), nil, nil
		}

	case pluginapi.ServiceSecrets:
		switch method {
		case pluginapi.MethodSecretsAvailable:
			raw, _ := json.Marshal(pluginapi.SecretsAvailableResponse{Available: h.secretsAvail})
			return 0, raw, nil
		case pluginapi.MethodSecretsGet:
			var req pluginapi.SecretsGetRequest
			_ = json.Unmarshal(payload, &req)
			v, ok := h.secrets[req.Key]
			raw, _ := json.Marshal(pluginapi.SecretsGetResponse{Value: v, Found: ok})
			return 0, raw, nil
		case pluginapi.MethodSecretsSet:
			var req pluginapi.SecretsSetRequest
			_ = json.Unmarshal(payload, &req)
			h.secrets[req.Key] = req.Value
			return 0, nil, nil
		case pluginapi.MethodSecretsDelete:
			var req pluginapi.SecretsDeleteRequest
			_ = json.Unmarshal(payload, &req)
			delete(h.secrets, req.Key)
			return 0, nil, nil
		}

	case pluginapi.ServiceSSH:
		switch method {
		case pluginapi.MethodSSHListProfiles:
			raw, _ := json.Marshal(pluginapi.SSHListProfilesResponse{Profiles: h.sshProfiles})
			return 0, raw, nil
		}

	case pluginapi.ServiceNotifications:
		if method == pluginapi.MethodNotificationShowBalloon {
			var req pluginapi.ShowBalloonRequest
			_ = json.Unmarshal(payload, &req)
			h.balloons = append(h.balloons, req)
			return 0, nil, nil
		}

	case pluginapi.ServiceDatabase:
		switch method {
		case pluginapi.MethodDatabaseRegisterSchemaProvider:
			var req pluginapi.RegisterDatabaseSchemaProviderRequest
			_ = json.Unmarshal(payload, &req)
			h.schemaProviderReq = &req
			h.schemaProviderCB = cb
			return h.allocHandle(), nil, nil
		case pluginapi.MethodDatabaseNotifySchemaChanged:
			var req pluginapi.NotifyDatabaseSchemaChangedRequest
			_ = json.Unmarshal(payload, &req)
			h.schemaChanges = append(h.schemaChanges, req)
			return 0, nil, nil
		}
	}

	return 0, nil, nil
}

func (h *mockHost) invokeAction(t *testing.T, id string, args any) pluginapi.ActionInvokeResult {
	t.Helper()
	h.mu.Lock()
	cb := h.actionHandlers[id]
	h.mu.Unlock()
	if cb == nil {
		t.Fatalf("action %q not registered", id)
	}
	ev := pluginapi.ActionInvokeEvent{ActionID: id}
	if args != nil {
		ev.Args, _ = json.Marshal(args)
	}
	in, _ := json.Marshal(ev)
	out, err := cb(in)
	if err != nil {
		t.Fatalf("action %q error: %v", id, err)
	}
	var res pluginapi.ActionInvokeResult
	_ = json.Unmarshal(out, &res)
	return res
}

func (h *mockHost) invokeModal(t *testing.T, dialogID string, res pluginapi.ModalDialogResult) {
	t.Helper()
	h.mu.Lock()
	cb := h.modalCallbacks[dialogID]
	h.mu.Unlock()
	if cb == nil {
		t.Fatalf("modal %q callback not registered", dialogID)
	}
	res.DialogID = dialogID
	in, _ := json.Marshal(res)
	if _, err := cb(in); err != nil {
		t.Fatalf("modal %q error: %v", dialogID, err)
	}
}

func (h *mockHost) sendViewEvent(t *testing.T, viewID string, ev pluginapi.ViewEvent) {
	t.Helper()
	h.mu.Lock()
	cb := h.viewHandlers[viewID]
	h.mu.Unlock()
	if cb == nil {
		t.Fatalf("tool window %q callback not registered", viewID)
	}
	in, _ := json.Marshal(ev)
	if _, err := cb(in); err != nil {
		t.Fatalf("view %q event error: %v", viewID, err)
	}
}

func (h *mockHost) sendTabEvent(t *testing.T, tabID string, ev pluginapi.ViewEvent) {
	t.Helper()
	h.mu.Lock()
	cb := h.tabHandlers[tabID]
	h.mu.Unlock()
	if cb == nil {
		t.Fatalf("tab %q callback not registered", tabID)
	}
	in, _ := json.Marshal(ev)
	if _, err := cb(in); err != nil {
		t.Fatalf("tab %q event error: %v", tabID, err)
	}
}

func createTestSQLiteDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.sqlite")
	drv := sqlite.NewDriver()
	sess, err := drv.Open(context.Background(), driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:       "seed",
			Name:     "Seed",
			Engine:   model.EngineSQLite,
			FilePath: dbPath,
		},
	})
	if err != nil {
		t.Fatalf("seed open sqlite: %v", err)
	}
	defer sess.Close()

	stmts := []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, email TEXT, meta TEXT)`,
		`INSERT INTO users (id, name, email, meta) VALUES (1, 'Alice', 'alice@example.com', '{"role":"admin"}')`,
		`INSERT INTO users (id, name, email, meta) VALUES (2, 'Bob', 'bob@example.com', '{"role":"dev"}')`,
		`INSERT INTO users (id, name, email, meta) VALUES (3, 'Charlie', 'charlie@example.com', NULL)`,
	}
	for _, s := range stmts {
		if _, err := sess.Query(context.Background(), s, driver.QueryOptions{}); err != nil {
			t.Fatalf("seed sql %q: %v", s, err)
		}
	}
	return dbPath
}

func intPtr(v int) *int { return &v }

func TestControllerEndToEndSQLiteLifecycle(t *testing.T) {
	tmp := t.TempDir()
	dbPath := createTestSQLiteDB(t)

	host := newMockHost(true, tmp)
	host.sshProfiles = []pluginapi.SSHProfileInfo{
		{ID: "dev-bastion", Name: "Dev Bastion", Host: "bastion.dev", Port: 22, User: "dev"},
	}

	ctrl := newDatabaseController(pluginapi.NewClient(host), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  filepath.Join(tmp, "data"),
		CacheDir: filepath.Join(tmp, "cache"),
	})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// 1. Open Data Source modal dialog, test KeepOpen "Test Connection" + live StatusBanner, then Save.
	host.invokeAction(t, actionNewDataSource, nil)
	if len(host.modalRequests) == 0 || host.modalRequests[0].ID != ui.DialogIDDataSource {
		t.Fatalf("expected Data Source modal opened, got %+v", host.modalRequests)
	}

	// PickFiles KeepOpen button updates field_path via UpdateModalDialog.
	host.pickFilesPaths = []string{dbPath}
	host.invokeModal(t, ui.DialogIDDataSource, pluginapi.ModalDialogResult{
		ButtonID: ui.DialogBtnPickFile,
		Values:   map[string]any{"engine": "sqlite"},
	})

	dsValues := map[string]any{
		"name":              "Local App DB",
		"engine":            "sqlite",
		"file_path":         dbPath,
		"scope":             "project",
		"color_tag":         "local",
		"default_page_size": float64(2),
	}
	host.invokeModal(t, ui.DialogIDDataSource, pluginapi.ModalDialogResult{
		ButtonID: ui.DialogBtnTestConn,
		Values:   dsValues,
	})
	ctrl.waitAsync()

	// Verify live StatusBanner transitioned loading -> success without closing dialog.
	var sawLoading, sawSuccess bool
	for _, upd := range host.modalUpdates {
		if upd.ID == ui.DialogIDDataSource && upd.StatusBanner != nil {
			if upd.StatusBanner.Loading {
				sawLoading = true
			}
			if upd.StatusBanner.Severity == pluginapi.SeveritySuccess && strings.Contains(upd.StatusBanner.Text, "SQLite") {
				sawSuccess = true
			}
		}
	}
	if !sawLoading || !sawSuccess {
		t.Fatalf("expected loading and success StatusBanner updates, got %+v", host.modalUpdates)
	}

	// Save the data source.
	host.invokeModal(t, ui.DialogIDDataSource, pluginapi.ModalDialogResult{
		ButtonID: ui.DialogBtnSave,
		Values:   dsValues,
	})
	ctrl.waitAsync()

	dsID := ctrl.resolveDefaultDataSourceID()
	if dsID == "" {
		t.Fatal("expected saved data source ID")
	}

	// 2. Lazy Explorer tree expand -> introspects SQLite & persists schema cache under cache_dir.
	dsNodeID := ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{Kind: ui.NodeKindDataSource, DataSourceID: dsID})
	host.sendViewEvent(t, ui.ToolWindowExplorerID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventExpand,
		NodeID:    ui.ExplorerTreeNodeID,
		ItemID:    dsNodeID,
	})
	ctrl.waitAsync()

	cached, err := ctrl.store.LoadSchemaCache(dsID)
	if err != nil || cached == nil || len(cached.Schemas) == 0 {
		t.Fatalf("expected cached schema catalog after expand, got %v, %+v", err, cached)
	}

	// Expand table node to lazy-load columns.
	tblNodeID := ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{Kind: ui.NodeKindTable, DataSourceID: dsID, Schema: "main", Object: "users"})
	host.sendViewEvent(t, ui.ToolWindowExplorerID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventExpand,
		NodeID:    ui.ExplorerTreeNodeID,
		ItemID:    tblNodeID,
	})
	ctrl.waitAsync()

	// 3. Double-click (activate) table -> opens full-width Table Data Editor custom Editor Tab!
	host.sendViewEvent(t, ui.ToolWindowExplorerID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventActivate,
		NodeID:    ui.ExplorerTreeNodeID,
		ItemID:    tblNodeID,
	})
	ctrl.waitAsync()

	tabID := tableEditorTabID(dsID, "main", "users")
	if _, opened := host.openedTabs[tabID]; !opened {
		t.Fatalf("expected Table Data Editor tab %q opened", tabID)
	}
	dt := host.dataTables[tabID+":table_grid"]
	if len(dt.Rows) != 2 || dt.TotalRows != 3 {
		t.Fatalf("expected page size 2 with total 3 rows, got rows=%d total=%d", len(dt.Rows), dt.TotalRows)
	}

	// Pagination: Next page -> row 3 (Charlie).
	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventToolbar,
		ActionID:  ui.GridActNextPage,
	})
	ctrl.waitAsync()
	dtPage2 := host.dataTables[tabID+":table_grid"]
	if len(dtPage2.Rows) != 1 || dtPage2.Rows[0][1].Value != "Charlie" {
		t.Fatalf("expected page 2 to contain Charlie, got %+v", dtPage2.Rows)
	}

	// Sort DESC by name -> Charlie first.
	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType:  pluginapi.ViewEventSort,
		ColumnKey:  "name",
		Descending: true,
	})
	ctrl.waitAsync()
	dtSorted := host.dataTables[tabID+":table_grid"]
	if len(dtSorted.Rows) != 2 || dtSorted.Rows[0][1].Value != "Charlie" {
		t.Fatalf("expected descending sort Charlie first, got %+v", dtSorted.Rows)
	}

	// WHERE filter -> only Alice.
	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventSubmit,
		NodeID:    ui.GridActWhereFilter,
		Value:     "id = 1",
	})
	ctrl.waitAsync()
	dtFiltered := host.dataTables[tabID+":table_grid"]
	if len(dtFiltered.Rows) != 1 || dtFiltered.Rows[0][1].Value != "Alice" {
		t.Fatalf("expected WHERE filter to return Alice, got %+v", dtFiltered.Rows)
	}

	// Inline cell edit + Preview DML + Submit -> verify persisted in SQLite!
	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventEditCell,
		Row:       intPtr(0),
		Column:    intPtr(1),
		Value:     "Alice Updated",
	})
	dtEdited := host.dataTables[tabID+":table_grid"]
	if dtEdited.Rows[0][1].State != pluginapi.TableCellStateModified || dtEdited.Rows[0][1].Value != "Alice Updated" {
		t.Fatalf("expected modified cell highlight, got %+v", dtEdited.Rows[0][1])
	}

	// Preview DML modal has read-only SQL code body.
	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventToolbar,
		ActionID:  ui.GridActPreviewSQL,
	})
	var previewReq *pluginapi.ShowModalDialogRequest
	for i := range host.modalRequests {
		if host.modalRequests[i].ID == ui.DialogIDDMLPreview {
			previewReq = &host.modalRequests[i]
		}
	}
	if previewReq == nil || previewReq.Body == nil || previewReq.Body.Language != "sql" || !strings.Contains(previewReq.Body.Value, "UPDATE") {
		t.Fatalf("expected DML preview modal with SQL body, got %+v", previewReq)
	}

	// Confirm Submit from DML preview modal.
	host.invokeModal(t, ui.DialogIDDMLPreview, pluginapi.ModalDialogResult{ButtonID: "submit"})
	ctrl.waitAsync()

	dtAfterSubmit := host.dataTables[tabID+":table_grid"]
	if len(dtAfterSubmit.Rows) != 1 || dtAfterSubmit.Rows[0][1].Value != "Alice Updated" || dtAfterSubmit.Rows[0][1].State != "" {
		t.Fatalf("expected persisted Alice Updated after submit, got %+v", dtAfterSubmit.Rows)
	}

	// 4. Query Console, Gutter Markers, Multi-Statement Execution, Explain Plan & Export CSV/JSON/SQL.
	res := host.invokeAction(t, actionOpenConsoleWithSQL, map[string]string{
		"sql":            "SELECT id, name FROM users ORDER BY id;\nSELECT COUNT(*) AS cnt FROM users;",
		"data_source_id": dsID,
	})
	if !res.OK {
		t.Fatalf("openConsoleWithSql failed: %+v", res)
	}
	if len(host.virtualDocs) == 0 || filepath.IsAbs(host.virtualDocs[len(host.virtualDocs)-1].PersistPath) || !strings.HasPrefix(host.virtualDocs[len(host.virtualDocs)-1].PersistPath, "consoles/") {
		t.Fatalf("expected relative persistent console virtual document path, got %+v", host.virtualDocs)
	}
	consolePath := host.virtualDocs[len(host.virtualDocs)-1].PersistPath
	if len(host.gutterMarkers[consolePath]) != 2 {
		t.Fatalf("expected 2 gutter run markers, got %d", len(host.gutterMarkers[consolePath]))
	}

	// Execute all statements -> 2 Result Set tabs in Database Output + persisted history.
	host.invokeAction(t, actionExecuteAll, nil)
	ctrl.waitAsync()

	outSnap := ctrl.snapshotOutputState()
	if len(outSnap.ResultTabs) != 2 {
		t.Fatalf("expected 2 multi-result tabs, got %d", len(outSnap.ResultTabs))
	}
	if outSnap.ResultTabs[0].Grid.Result.Rows[0][1].Display != "Alice Updated" {
		t.Fatalf("expected query to observe persisted update, got %+v", outSnap.ResultTabs[0].Grid.Result.Rows[0])
	}

	// Explain statement -> populates Explain Plan tab.
	host.invokeAction(t, actionExplainStatement, nil)
	ctrl.waitAsync()
	outSnap = ctrl.snapshotOutputState()
	if outSnap.ExplainPlan == nil || len(outSnap.ExplainPlan.Nodes) == 0 {
		t.Fatalf("expected populated SQLite explain plan, got %+v", outSnap.ExplainPlan)
	}

	// Export CSV, JSON, SQL from active result tab.
	for _, tc := range []struct {
		fmtLabel string
		filename string
		want     string
	}{
		{"CSV", "out.csv", "Alice Updated"},
		{"JSON", "out.json", `"name": "Alice Updated"`},
		{"SQL INSERT", "out.sql", `INSERT INTO`},
	} {
		outFile := filepath.Join(tmp, tc.filename)
		host.saveDestPath = outFile
		host.sendViewEvent(t, ui.ToolWindowOutputID, pluginapi.ViewEvent{
			EventType: pluginapi.ViewEventTabSelect,
			TabID:     outSnap.ResultTabs[0].ID,
		})
		host.sendViewEvent(t, ui.ToolWindowOutputID, pluginapi.ViewEvent{
			EventType: pluginapi.ViewEventToolbar,
			ActionID:  ui.GridActExportFormat,
			Value:     tc.fmtLabel,
		})
		host.sendViewEvent(t, ui.ToolWindowOutputID, pluginapi.ViewEvent{
			EventType: pluginapi.ViewEventToolbar,
			ActionID:  ui.GridActExport,
		})
		ctrl.waitAsync()

		raw, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatalf("read export %s: %v", tc.filename, err)
		}
		if !strings.Contains(string(raw), tc.want) {
			t.Fatalf("export %s missing %q: %s", tc.filename, tc.want, string(raw))
		}
	}

	// 5. Explorer context_menu: View DDL, Copy Qualified Name, MybatisX handoff.
	host.sendViewEvent(t, ui.ToolWindowExplorerID, pluginapi.ViewEvent{
		EventType:  pluginapi.ViewEventContextMenu,
		NodeID:     ui.ExplorerTreeNodeID,
		ItemID:     tblNodeID,
		MenuItemID: ui.ExplorerActCopyQualified,
	})
	if host.clipboard != `"main"."users"` {
		t.Fatalf("clipboard = %q, want %q", host.clipboard, `"main"."users"`)
	}

	host.sendViewEvent(t, ui.ToolWindowExplorerID, pluginapi.ViewEvent{
		EventType:  pluginapi.ViewEventContextMenu,
		NodeID:     ui.ExplorerTreeNodeID,
		ItemID:     tblNodeID,
		MenuItemID: ui.ExplorerActViewDDL,
	})
	ctrl.waitAsync()
	lastDoc := host.virtualDocs[len(host.virtualDocs)-1]
	if !lastDoc.ReadOnly || !strings.Contains(lastDoc.Content, "CREATE TABLE users") {
		t.Fatalf("expected read-only DDL virtual doc, got %+v", lastDoc)
	}

	host.sendViewEvent(t, ui.ToolWindowExplorerID, pluginapi.ViewEvent{
		EventType:  pluginapi.ViewEventContextMenu,
		NodeID:     ui.ExplorerTreeNodeID,
		ItemID:     tblNodeID,
		MenuItemID: ui.ExplorerActMybatisXGen,
	})
	ctrl.waitAsync()
	if len(host.executedActions) == 0 || host.executedActions[0].ActionID != actionMybatisXGenerateFromDDL || !strings.Contains(string(host.executedActions[0].Args), "CREATE TABLE users") {
		t.Fatalf("expected MybatisX generateFromDdl invocation with DDL args, got %+v", host.executedActions)
	}

	// 6. Schema-Aware SQL Language Intelligence (Completion, Hover, Formatting, Go-To-Definition).
	compIn, _ := json.Marshal(pluginapi.CompletionProviderRequest{
		Path: consolePath, LanguageID: "sql", Text: "SELECT u. FROM users u", Line: 0, Column: 9,
	})
	compOut, err := host.completionCB(compIn)
	if err != nil {
		t.Fatalf("completion: %v", err)
	}
	var compResp pluginapi.CompletionProviderResponse
	_ = json.Unmarshal(compOut, &compResp)
	foundEmail := false
	for _, it := range compResp.Items {
		if it.Label == "email" {
			foundEmail = true
		}
	}
	if !foundEmail {
		t.Fatalf("expected alias completion to include column 'email', got %+v", compResp.Items)
	}

	hoverIn, _ := json.Marshal(pluginapi.HoverProviderRequest{
		Path: consolePath, LanguageID: "sql", Text: "SELECT u.email FROM users u", Line: 0, Column: 11,
	})
	hoverOut, err := host.hoverCB(hoverIn)
	if err != nil {
		t.Fatalf("hover: %v", err)
	}
	var hoverResp pluginapi.HoverProviderResponse
	_ = json.Unmarshal(hoverOut, &hoverResp)
	if !hoverResp.Handled || !strings.Contains(hoverResp.Markdown, "users.email") {
		t.Fatalf("expected hover markdown for users.email, got %+v", hoverResp)
	}

	fmtIn, _ := json.Marshal(pluginapi.FormattingProviderRequest{
		Path: consolePath, LanguageID: "sql", Text: "select id,name from users where id=1",
	})
	fmtOut, err := host.formattingCB(fmtIn)
	if err != nil {
		t.Fatalf("formatting: %v", err)
	}
	var fmtResp pluginapi.FormattingProviderResponse
	_ = json.Unmarshal(fmtOut, &fmtResp)
	if !fmtResp.Handled || len(fmtResp.Edits) == 0 || !strings.Contains(fmtResp.Edits[0].NewText, "SELECT") {
		t.Fatalf("expected formatted SQL edit, got %+v", fmtResp)
	}

	defIn, _ := json.Marshal(pluginapi.DefinitionProviderRequest{
		Path: consolePath, LanguageID: "sql", Text: "SELECT * FROM users", Line: 0, Column: 15,
	})
	defOut, err := host.definitionCB(defIn)
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	ctrl.waitAsync()
	var defResp pluginapi.DefinitionProviderResponse
	_ = json.Unmarshal(defOut, &defResp)
	if !defResp.Handled {
		t.Fatalf("expected definition handled for table users")
	}

	// 7. Clean Deactivate closes editor tabs and active DB sessions.
	ctrl.deactivate()
	if len(host.closedTabs) == 0 || host.closedTabs[0] != tabID {
		t.Fatalf("expected table editor tab %q closed on deactivate, got %+v", tabID, host.closedTabs)
	}
}

func TestRestrictedModeAndReadOnlyAndDestructiveGuards(t *testing.T) {
	tmp := t.TempDir()
	dbPath := createTestSQLiteDB(t)

	// Start in Restricted Mode (Trusted: false) with auto_connect_on_open: true.
	host := newMockHost(false, tmp)
	host.settings["auto_connect_on_open"] = true

	ctrl := newDatabaseController(pluginapi.NewClient(host), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  filepath.Join(tmp, "data"),
		CacheDir: filepath.Join(tmp, "cache"),
	})

	// Pre-seed a read-only SQLite data source and a read-write SQLite data source.
	if err := ctrl.store.SaveDataSources([]model.DataSourceConfig{
		{ID: "ro-db", Name: "RO DB", Engine: model.EngineSQLite, FilePath: dbPath, ReadOnly: true},
		{ID: "rw-db", Name: "RW DB", Engine: model.EngineSQLite, FilePath: dbPath, ReadOnly: false, ColorTag: model.ColorTagProd},
	}); err != nil {
		t.Fatal(err)
	}

	if err := ctrl.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrl.deactivate()
	ctrl.waitAsync()

	// Auto-connect must NOT have connected in Restricted Mode.
	ctrl.mu.RLock()
	connCount := len(ctrl.conns)
	ctrl.mu.RUnlock()
	if connCount != 0 {
		t.Fatalf("expected 0 connections in Restricted Mode auto-connect, got %d", connCount)
	}

	// 1. Read-only guard blocks DELETE on ro-db immediately without connecting or prompting.
	host.activeDoc = &pluginapi.EditorDocumentSnapshot{
		ID:         "doc-ro",
		Path:       "ro.sql",
		LanguageID: "sql",
		Text:       "DELETE FROM users WHERE id = 1",
	}
	ctrl.mu.Lock()
	ctrl.activeDSID = "ro-db"
	ctrl.mu.Unlock()
	host.invokeAction(t, actionExecuteStatement, nil)
	ctrl.waitAsync()

	foundROBalloon := false
	for _, b := range host.balloons {
		if b.Severity == pluginapi.SeverityWarning && strings.Contains(strings.ToLower(b.Body), "read-only") {
			foundROBalloon = true
		}
	}
	if !foundROBalloon {
		t.Fatalf("expected read-only warning balloon, got %+v", host.balloons)
	}

	// 2. Executing on rw-db in Restricted Mode prompts for trust confirmation first.
	host.activeDoc = &pluginapi.EditorDocumentSnapshot{
		ID:         "doc-rw",
		Path:       "rw.sql",
		LanguageID: "sql",
		Text:       "DELETE FROM users",
	}
	ctrl.mu.Lock()
	ctrl.activeDSID = "rw-db"
	ctrl.mu.Unlock()
	host.invokeAction(t, actionExecuteStatement, nil)
	ctrl.waitAsync()

	if _, hasTrustPrompt := host.modalCallbacks[ui.DialogIDConfirmTrust]; !hasTrustPrompt {
		t.Fatalf("expected Restricted Mode trust confirmation modal")
	}

	// Confirm Restricted Mode -> next, Destructive SQL confirmation modal must appear (DELETE without WHERE on PROD)!
	host.invokeModal(t, ui.DialogIDConfirmTrust, pluginapi.ModalDialogResult{ButtonID: "trust_connect"})
	if _, hasDestrPrompt := host.modalCallbacks[ui.DialogIDConfirmDestr]; !hasDestrPrompt {
		t.Fatalf("expected destructive SQL confirmation modal for DELETE without WHERE")
	}

	// Cancel destructive modal -> rows remain intact in SQLite!
	host.invokeModal(t, ui.DialogIDConfirmDestr, pluginapi.ModalDialogResult{Cancelled: true})
	ctrl.waitAsync()

	// Verify 3 users still exist by running SELECT.
	host.activeDoc.Text = "SELECT COUNT(*) FROM users"
	host.invokeAction(t, actionExecuteStatement, nil)
	ctrl.waitAsync()

	out := ctrl.snapshotOutputState()
	if len(out.ResultTabs) == 0 || out.ResultTabs[0].Grid.Result.Rows[0][0].Display != "3" {
		t.Fatalf("expected 3 rows preserved after cancelled destructive query, got %+v", out.ResultTabs)
	}
}

// --- Regression Tests for P0-1, P1-1..P1-7, and P2-2..P2-5 ---

type slowMockSession struct {
	opMu    sync.Mutex
	inTx    atomic.Bool
	started chan struct{}
	closed  atomic.Bool
}

func (s *slowMockSession) Engine() model.Engine { return model.EnginePostgres }
func (s *slowMockSession) TestConnection(context.Context) (*driver.ServerInfo, error) {
	return &driver.ServerInfo{Engine: model.EnginePostgres, Version: "16"}, nil
}
func (s *slowMockSession) IntrospectSchemas(context.Context) ([]model.SchemaInfo, error) {
	return nil, nil
}
func (s *slowMockSession) IntrospectTables(context.Context, string) ([]model.TableInfo, error) {
	return nil, nil
}
func (s *slowMockSession) IntrospectTableDetails(context.Context, string, string) (*model.TableInfo, error) {
	return nil, nil
}
func (s *slowMockSession) TableDDL(context.Context, string, string) (string, error) { return "", nil }
func (s *slowMockSession) Query(ctx context.Context, _ string, _ driver.QueryOptions) (*model.QueryResult, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	select {
	case s.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (s *slowMockSession) QueryTablePage(context.Context, driver.TablePageRequest) (*model.QueryResult, error) {
	return &model.QueryResult{}, nil
}
func (s *slowMockSession) Explain(context.Context, string) (*driver.ExplainPlan, error) {
	return &driver.ExplainPlan{}, nil
}
func (s *slowMockSession) ExecDMLBatch(context.Context, []driver.ParameterizedStmt) (int64, error) {
	return 0, nil
}
func (s *slowMockSession) Begin(context.Context) error    { s.inTx.Store(true); return nil }
func (s *slowMockSession) Commit(context.Context) error   { s.inTx.Store(false); return nil }
func (s *slowMockSession) Rollback(context.Context) error { s.inTx.Store(false); return nil }
func (s *slowMockSession) InTransaction() bool            { return s.inTx.Load() }
func (s *slowMockSession) Cancel(context.Context) error   { return nil }
func (s *slowMockSession) Close() error                   { s.closed.Store(true); return nil }

func TestP0SlowQueryToolbarRefreshAndDeactivateNoDeadlock(t *testing.T) {
	tmp := t.TempDir()
	host := newMockHost(true, tmp)
	ctrl := newDatabaseController(pluginapi.NewClient(host), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  filepath.Join(tmp, "data"),
		CacheDir: filepath.Join(tmp, "cache"),
	})
	if err := ctrl.activate(); err != nil {
		t.Fatal(err)
	}

	ds := model.DataSourceConfig{ID: "slow-ds", Name: "Slow PG", Engine: model.EnginePostgres, Host: "127.0.0.1", Port: 5432}
	sess := &slowMockSession{started: make(chan struct{}, 1)}
	ctrl.mu.Lock()
	ctrl.dataSources = []model.DataSourceConfig{ds}
	ctrl.activeDSID = ds.ID
	ctrl.conns[ds.ID] = &activeConnection{session: sess}
	ctrl.statuses[ds.ID] = ui.DataSourceStatus{Connected: true}
	ctrl.mu.Unlock()

	// Start a slow query holding sess.opMu.
	ctrl.dispatchSQLAsync(ds, "doc-1", "q.sql", []string{"SELECT pg_sleep(60)"}, false)
	select {
	case <-sess.started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow query did not start")
	}

	// Hammer refreshSQLToolbar + refreshStatusBar concurrently while slow query runs,
	// then call deactivate() under a strict 3s deadline.
	stopHammer := make(chan struct{})
	var hammerWG sync.WaitGroup
	hammerWG.Add(1)
	go func() {
		defer hammerWG.Done()
		for {
			select {
			case <-stopHammer:
				return
			default:
				ctrl.refreshSQLToolbar("doc-1")
				ctrl.refreshStatusBar()
			}
		}
	}()

	deactDone := make(chan struct{})
	go func() {
		ctrl.deactivate()
		close(deactDone)
	}()

	select {
	case <-deactDone:
	case <-time.After(3 * time.Second):
		close(stopHammer)
		t.Fatal("P0-1 regression: deactivate() deadlocked during slow query + toolbar refresh")
	}
	close(stopHammer)
	hammerWG.Wait()

	if !sess.closed.Load() {
		t.Fatal("expected slow session to be closed on deactivate")
	}
}

func TestP1P2EditSaveKeepsSessionPasswordAndKeepOpenValidationAndConsoleRestartSeq(t *testing.T) {
	tmp := t.TempDir()
	dbPath := createTestSQLiteDB(t)
	host := newMockHost(true, tmp)
	dataDir := filepath.Join(tmp, "data")

	ctrl := newDatabaseController(pluginapi.NewClient(host), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  dataDir,
		CacheDir: filepath.Join(tmp, "cache"),
	})
	if err := ctrl.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrl.deactivate()

	// P2-4: Save button has KeepOpen: true; invalid config shows inline error banner without closing modal.
	host.invokeAction(t, actionNewDataSource, nil)
	host.invokeModal(t, ui.DialogIDDataSource, pluginapi.ModalDialogResult{
		ButtonID: ui.DialogBtnSave,
		Values:   map[string]any{"name": "", "engine": "sqlite"},
	})
	if len(host.closedModals) != 0 {
		t.Fatalf("expected invalid save to keep dialog open, got closedModals=%+v", host.closedModals)
	}
	lastUpd := host.modalUpdates[len(host.modalUpdates)-1]
	if lastUpd.StatusBanner == nil || lastUpd.StatusBanner.Severity != pluginapi.SeverityError {
		t.Fatalf("expected error StatusBanner on invalid save, got %+v", lastUpd)
	}

	// Valid save closes dialog via CloseModalDialog.
	host.invokeModal(t, ui.DialogIDDataSource, pluginapi.ModalDialogResult{
		ButtonID: ui.DialogBtnSave,
		Values: map[string]any{
			"name":          "AppDB",
			"engine":        "sqlite",
			"file_path":     dbPath,
			"save_password": false,
			"password":      "initial-ephem-pw",
		},
	})
	ctrl.waitAsync()
	if len(host.closedModals) != 1 || host.closedModals[0] != ui.DialogIDDataSource {
		t.Fatalf("expected CloseModalDialog after valid save, got %+v", host.closedModals)
	}

	dsID := ctrl.resolveDefaultDataSourceID()
	// Open a live connection, then edit the existing DS with SavePassword == false and a new password (P1-3).
	if _, _, err := ctrl.ensureSession(context.Background(), dsID); err != nil {
		t.Fatal(err)
	}
	ctrl.openDataSourceDialog(dsID)
	host.invokeModal(t, ui.DialogIDDataSource, pluginapi.ModalDialogResult{
		ButtonID: ui.DialogBtnSave,
		Values: map[string]any{
			"name":          "AppDB Renamed",
			"engine":        "sqlite",
			"file_path":     dbPath,
			"save_password": false,
			"password":      "updated-ephem-pw",
		},
	})
	ctrl.waitAsync()

	// Newly saved ephemeral password MUST NOT be cleared by closing the old connection!
	creds, err := ctrl.secrets.LoadCredentials(dsID, false)
	if err != nil || creds.Password != "updated-ephem-pw" {
		t.Fatalf("P1-3 regression: expected updated ephemeral password retained, got %+v err=%v", creds, err)
	}

	// P1-1 & P2-2: openQueryConsole uses relative PersistPath and skips existing console_N.sql across restarts.
	if err := ctrl.openQueryConsole(dsID, "SELECT 1;"); err != nil {
		t.Fatal(err)
	}
	firstRel := host.virtualDocs[len(host.virtualDocs)-1].PersistPath
	if filepath.IsAbs(firstRel) || firstRel != "consoles/"+dsID+"/console_1.sql" {
		t.Fatalf("P1-1 regression: PersistPath = %q, want relative consoles/%s/console_1.sql", firstRel, dsID)
	}

	// Simulate plugin restart with a fresh controller pointing at the same dataDir.
	ctrl2 := newDatabaseController(pluginapi.NewClient(host), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  dataDir,
		CacheDir: filepath.Join(tmp, "cache"),
	})
	if err := ctrl2.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrl2.deactivate()

	if err := ctrl2.openQueryConsole(dsID, "SELECT 2;"); err != nil {
		t.Fatal(err)
	}
	secondRel := host.virtualDocs[len(host.virtualDocs)-1].PersistPath
	if secondRel != "consoles/"+dsID+"/console_2.sql" {
		t.Fatalf("P2-2 regression: expected restart to advance to console_2.sql, got %q", secondRel)
	}

	// P2-5: malformed JSON Args to openConsoleWithSql returns OK: false.
	hCB := host.actionHandlers[actionOpenConsoleWithSQL]
	rawEv := []byte(`{"action_id":"nativeidea.database.openConsoleWithSql","args":"not-an-object"}`)
	outRaw, err := hCB(rawEv)
	if err != nil {
		t.Fatal(err)
	}
	var parsedRes pluginapi.ActionInvokeResult
	_ = json.Unmarshal(outRaw, &parsedRes)
	if parsedRes.OK {
		t.Fatalf("P2-5 regression: expected malformed JSON args to return OK=false")
	}
}

func TestP1DirtyEditGuardAtomicExportAndRestrictedExportGuard(t *testing.T) {
	tmp := t.TempDir()
	dbPath := createTestSQLiteDB(t)
	host := newMockHost(true, tmp)

	ctrl := newDatabaseController(pluginapi.NewClient(host), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  filepath.Join(tmp, "data"),
		CacheDir: filepath.Join(tmp, "cache"),
	})
	if err := ctrl.store.SaveDataSources([]model.DataSourceConfig{
		{ID: "app-db", Name: "App DB", Engine: model.EngineSQLite, FilePath: dbPath, DefaultPageSize: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrl.deactivate()

	// Open table editor tab and make an uncommitted inline edit.
	ctrl.openTableEditorTab("app-db", "main", "users")
	ctrl.waitAsync()
	tabID := tableEditorTabID("app-db", "main", "users")

	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventEditCell,
		Row:       intPtr(0),
		Column:    intPtr(1),
		Value:     "Unsaved Name",
	})

	// P1-4: Clicking Next Page while dirty MUST prompt DialogIDConfirmDiscard; cancelling preserves edits.
	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventToolbar,
		ActionID:  ui.GridActNextPage,
	})
	if _, prompted := host.modalCallbacks[ui.DialogIDConfirmDiscard]; !prompted {
		t.Fatal("P1-4 regression: expected dirty-edit confirmation modal before paging")
	}
	host.invokeModal(t, ui.DialogIDConfirmDiscard, pluginapi.ModalDialogResult{Cancelled: true})
	ctrl.waitAsync()

	ctrl.mu.RLock()
	stillDirty := !ctrl.tableTabs[tabID].Grid.Delta.IsEmpty()
	pageOff := ctrl.tableTabs[tabID].PageOffset
	ctrl.mu.RUnlock()
	if !stillDirty || pageOff != 0 {
		t.Fatalf("expected cancelled discard to preserve dirty edits and page 0, dirty=%v offset=%d", stillDirty, pageOff)
	}

	// Confirm discard -> advances to page 2 and clears Delta.
	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventToolbar,
		ActionID:  ui.GridActNextPage,
	})
	host.invokeModal(t, ui.DialogIDConfirmDiscard, pluginapi.ModalDialogResult{ButtonID: "discard"})
	ctrl.waitAsync()

	ctrl.mu.RLock()
	afterDirty := !ctrl.tableTabs[tabID].Grid.Delta.IsEmpty()
	afterOff := ctrl.tableTabs[tabID].PageOffset
	ctrl.mu.RUnlock()
	if afterDirty || afterOff != 2 {
		t.Fatalf("expected confirmed discard to clear edits and move to offset 2, dirty=%v offset=%d", afterDirty, afterOff)
	}

	// P2-5: Next page on last page is clamped and does not advance past total rows.
	host.sendTabEvent(t, tabID, pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventToolbar,
		ActionID:  ui.GridActNextPage,
	})
	ctrl.waitAsync()
	ctrl.mu.RLock()
	clampedOff := ctrl.tableTabs[tabID].PageOffset
	ctrl.mu.RUnlock()
	if clampedOff != 2 {
		t.Fatalf("P2-5 regression: expected page offset clamped at 2, got %d", clampedOff)
	}

	// P1-5: Atomic export leaves target intact on write error and cleans temp files.
	destFile := filepath.Join(tmp, "existing.csv")
	if err := os.WriteFile(destFile, []byte("original-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctrl.writeExportFile(destFile, model.EngineSQLite, "main", "users", &model.QueryResult{}, "unsupported_fmt", false)
	gotRaw, err := os.ReadFile(destFile)
	if err != nil || string(gotRaw) != "original-content" {
		t.Fatalf("P1-5 regression: failed export corrupted existing file: %q", string(gotRaw))
	}
	entries, _ := os.ReadDir(tmp)
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".export-") {
			t.Fatalf("P1-5 regression: leaked temp export file %q", ent.Name())
		}
	}

	// P1-6: Explorer Export Table in Restricted Mode must prompt trust confirmation before connecting!
	hostUntrusted := newMockHost(false, tmp)
	ctrlUntrusted := newDatabaseController(pluginapi.NewClient(hostUntrusted), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  filepath.Join(tmp, "data-untrusted"),
		CacheDir: filepath.Join(tmp, "cache-untrusted"),
	})
	if err := ctrlUntrusted.store.SaveDataSources([]model.DataSourceConfig{
		{ID: "app-db", Name: "App DB", Engine: model.EngineSQLite, FilePath: dbPath},
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrlUntrusted.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrlUntrusted.deactivate()

	exportTarget := filepath.Join(tmp, "should_not_exist.csv")
	hostUntrusted.saveDestPath = exportTarget
	tblNodeID := ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{Kind: ui.NodeKindTable, DataSourceID: "app-db", Schema: "main", Object: "users"})
	hostUntrusted.sendViewEvent(t, ui.ToolWindowExplorerID, pluginapi.ViewEvent{
		EventType:  pluginapi.ViewEventContextMenu,
		NodeID:     ui.ExplorerTreeNodeID,
		ItemID:     tblNodeID,
		MenuItemID: ui.ExplorerActExportTable,
	})
	ctrlUntrusted.waitAsync()

	if _, prompted := hostUntrusted.modalCallbacks[ui.DialogIDConfirmTrust]; !prompted {
		t.Fatal("P1-6 regression: Explorer Export Table bypassed Restricted Mode trust confirmation")
	}
	if _, err := os.Stat(exportTarget); !os.IsNotExist(err) {
		t.Fatal("P1-6 regression: export file was written before Restricted Mode trust confirmation")
	}
}

func TestP1ActiveQueryMonotonicIDAndConsoleSwitchResetsSchema(t *testing.T) {
	tmp := t.TempDir()
	host := newMockHost(true, tmp)
	ctrl := newDatabaseController(pluginapi.NewClient(host), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  filepath.Join(tmp, "data"),
		CacheDir: filepath.Join(tmp, "cache"),
	})
	if err := ctrl.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrl.deactivate()

	ds1 := model.DataSourceConfig{ID: "ds-1", Name: "DS One", Engine: model.EnginePostgres, Host: "127.0.0.1", Port: 5432}
	ds2 := model.DataSourceConfig{ID: "ds-2", Name: "DS Two", Engine: model.EngineSQLite, FilePath: ":memory:"}
	ctrl.mu.Lock()
	ctrl.dataSources = []model.DataSourceConfig{ds1, ds2}
	ctrl.catalogs["ds-1"] = &model.SchemaCatalog{DataSourceID: "ds-1", Schemas: []model.SchemaInfo{{Name: "analytics", IsDefault: true}}}
	ctrl.catalogs["ds-2"] = &model.SchemaCatalog{DataSourceID: "ds-2", Schemas: []model.SchemaInfo{{Name: "main", IsDefault: true}}}
	ctrl.consoles["doc-a"] = &consoleBinding{DocumentID: "doc-a", DataSourceID: "ds-1", Schema: "analytics"}
	ctrl.mu.Unlock()

	// P2-5: Switching console DS resets schema to new DS default schema.
	if err := ctrl.handleConsoleToolbarEvent(pluginapi.ViewEvent{
		EventType:  pluginapi.ViewEventToolbar,
		DocumentID: "doc-a",
		ActionID:   ui.ConsoleActDataSource,
		Value:      "DS Two",
	}); err != nil {
		t.Fatal(err)
	}
	b := ctrl.resolveConsoleBinding("doc-a", "")
	if b == nil || b.DataSourceID != "ds-2" || b.Schema != "main" {
		t.Fatalf("P2-5 regression: expected schema reset to 'main' on DS switch, got %+v", b)
	}

	// P1-7: Overlapping query 1 exit must NOT remove newer query 2 entry from activeQuery.
	sess1 := &slowMockSession{started: make(chan struct{}, 2)}
	ctrl.mu.Lock()
	ctrl.conns["ds-1"] = &activeConnection{session: sess1}
	ctrl.mu.Unlock()

	ctrl.dispatchSQLAsync(ds1, "doc-q", "q.sql", []string{"SELECT 1"}, false)
	<-sess1.started
	// Launch query 2 which cancels query 1 and registers a newer monotonic queryID.
	ctrl.dispatchSQLAsync(ds1, "doc-q", "q.sql", []string{"SELECT 2"}, false)
	<-sess1.started

	// Give query 1's defer time to run; query 2 must still be tracked as running.
	time.Sleep(50 * time.Millisecond)
	if !ctrl.isQueryRunning("ds-1") {
		t.Fatal("P1-7 regression: old query cleanup erased newer activeQuery entry")
	}
	ctrl.cancelRunningQuerySilent("ds-1")
	ctrl.waitAsync()
}

func TestToolWindowIconAndManifestMetadata(t *testing.T) {
	tmp := t.TempDir()
	host := newMockHost(true, tmp)
	ctrl := newDatabaseController(pluginapi.NewClient(host), pluginapi.InitConfig{
		PluginID: databasePluginID,
		Version:  databasePluginVersion,
		DataDir:  filepath.Join(tmp, "data"),
		CacheDir: filepath.Join(tmp, "cache"),
	})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	for _, id := range []string{ui.ToolWindowExplorerID, ui.ToolWindowOutputID} {
		req, ok := host.registeredToolWins[id]
		if !ok {
			t.Fatalf("tool window %q not registered", id)
		}
		if req.Icon != "database" {
			t.Fatalf("tool window %q Icon = %q, want %q", id, req.Icon, "database")
		}
		if req.IconSVG != "" {
			t.Fatalf("tool window %q IconSVG should be empty when using named icon, got len=%d", id, len(req.IconSVG))
		}
	}

	raw, err := os.ReadFile("nativeidea-plugin.yaml")
	if err != nil {
		t.Fatalf("read nativeidea-plugin.yaml: %v", err)
	}

	// Strict v0.1.4/v0.1.5-compatible manifest schema with KnownFields(true)
	// matching NativeIDEA host ParsePluginManifest to prevent accidentally
	// introducing fields unsupported by min_ide_version (e.g. on_use).
	type actionContribution struct {
		ID              string   `yaml:"id"`
		Title           string   `yaml:"title"`
		Menu            string   `yaml:"menu,omitempty"`
		Shortcut        string   `yaml:"shortcut,omitempty"`
		Keywords        []string `yaml:"keywords,omitempty"`
		Description     string   `yaml:"description,omitempty"`
		RequiresProject bool     `yaml:"requires_project,omitempty"`
		EditorOnly      bool     `yaml:"editor_only,omitempty"`
	}
	type toolWindowContribution struct {
		ID    string `yaml:"id"`
		Title string `yaml:"title"`
		Slot  string `yaml:"slot,omitempty"`
		Icon  string `yaml:"icon,omitempty"`
	}
	type statusBarContribution struct {
		ID       string `yaml:"id"`
		Text     string `yaml:"text"`
		Tooltip  string `yaml:"tooltip,omitempty"`
		ActionID string `yaml:"action_id,omitempty"`
	}
	type uiThemeContribution struct {
		ID   string `yaml:"id"`
		Name string `yaml:"name"`
		Path string `yaml:"path"`
		Dark bool   `yaml:"dark,omitempty"`
	}
	type fileIconThemeContribution struct {
		ID   string `yaml:"id"`
		Name string `yaml:"name"`
		Path string `yaml:"path"`
	}
	type colorSchemeContribution struct {
		ID   string `yaml:"id"`
		Name string `yaml:"name"`
		Path string `yaml:"path"`
	}
	type settingsPageContribution struct {
		ID          string                    `yaml:"id"`
		Title       string                    `yaml:"title"`
		Description string                    `yaml:"description,omitempty"`
		Fields      []pluginapi.SettingsField `yaml:"fields,omitempty"`
	}
	type staticContributes struct {
		Actions        []actionContribution        `yaml:"actions,omitempty"`
		ToolWindows    []toolWindowContribution    `yaml:"tool_windows,omitempty"`
		StatusBar      []statusBarContribution     `yaml:"status_bar,omitempty"`
		UIThemes       []uiThemeContribution       `yaml:"ui_themes,omitempty"`
		FileIconThemes []fileIconThemeContribution `yaml:"file_icon_themes,omitempty"`
		ColorSchemes   []colorSchemeContribution   `yaml:"color_schemes,omitempty"`
		SettingsSchema []settingsPageContribution  `yaml:"settings_schema,omitempty"`
	}
	type pluginManifestV014 struct {
		SchemaVersion    int               `yaml:"schema_version,omitempty"`
		ID               string            `yaml:"id"`
		Name             string            `yaml:"name"`
		Publisher        string            `yaml:"publisher"`
		Version          string            `yaml:"version"`
		MinIDEVersion    string            `yaml:"min_ide_version,omitempty"`
		Description      string            `yaml:"description,omitempty"`
		Category         string            `yaml:"category,omitempty"`
		Icon             string            `yaml:"icon,omitempty"`
		Homepage         string            `yaml:"homepage,omitempty"`
		Repository       string            `yaml:"repository,omitempty"`
		ReleaseNotes     string            `yaml:"release_notes,omitempty"`
		Permissions      []string          `yaml:"permissions,omitempty"`
		ActivationEvents []string          `yaml:"activation_events,omitempty"`
		Contributes      staticContributes `yaml:"contributes,omitempty"`
	}

	var manifest pluginManifestV014
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&manifest); err != nil {
		t.Fatalf("strict v0.1.4 KnownFields(true) decode of nativeidea-plugin.yaml failed: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("unexpected trailing YAML document in nativeidea-plugin.yaml: %v", err)
	}

	byID := make(map[string]toolWindowContribution)
	for _, tw := range manifest.Contributes.ToolWindows {
		byID[tw.ID] = tw
	}

	exp, ok := byID[ui.ToolWindowExplorerID]
	if !ok || exp.Icon != "database" || exp.Slot != pluginapi.SlotRightTop {
		t.Fatalf("unexpected explorer manifest entry: %+v", exp)
	}
	out, ok := byID[ui.ToolWindowOutputID]
	if !ok || out.Icon != "database" || out.Slot != pluginapi.SlotBottomLeft {
		t.Fatalf("unexpected output manifest entry: %+v", out)
	}

	if manifest.ID != databasePluginID {
		t.Fatalf("nativeidea-plugin.yaml id = %q, want %q", manifest.ID, databasePluginID)
	}
	if manifest.Version != databasePluginVersion {
		t.Fatalf("nativeidea-plugin.yaml version = %q, want %q", manifest.Version, databasePluginVersion)
	}
	if manifest.MinIDEVersion != "0.1.7" {
		t.Fatalf("nativeidea-plugin.yaml min_ide_version = %q, want %q", manifest.MinIDEVersion, "0.1.7")
	}

	extRaw, err := os.ReadFile("nativeext.yaml")
	if err != nil {
		t.Fatalf("read nativeext.yaml: %v", err)
	}
	var extManifest struct {
		ID      string `yaml:"id"`
		Version string `yaml:"version"`
	}
	if err := yaml.Unmarshal(extRaw, &extManifest); err != nil {
		t.Fatalf("unmarshal nativeext.yaml: %v", err)
	}
	if extManifest.ID != databasePluginID || extManifest.Version != databasePluginVersion {
		t.Fatalf("nativeext.yaml mismatch: id=%q version=%q, want id=%q version=%q", extManifest.ID, extManifest.Version, databasePluginID, databasePluginVersion)
	}
}
