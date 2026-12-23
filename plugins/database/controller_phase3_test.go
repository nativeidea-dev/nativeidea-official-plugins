package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	redisdrv "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/redis"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/ui"
)

// testRedisServer is a compact in-process RESP2 server for Phase 3 controller integration tests.
type testRedisServer struct {
	ln     net.Listener
	mu     sync.Mutex
	kv     map[string]string
	hashes map[string]map[string]string
	ttls   map[string]int64
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

func startTestRedisServer(t *testing.T) (*testRedisServer, string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen test redis: %v", err)
	}
	s := &testRedisServer{
		ln:     ln,
		kv:     map[string]string{"app:cfg:mode": `{"env":"prod"}`, "plain": "hello"},
		hashes: map[string]map[string]string{"user:session:1": {"name": "Alice", "role": "admin"}},
		ttls:   map[string]int64{"app:cfg:mode": 300},
		conns:  make(map[net.Conn]struct{}),
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			if s.closed {
				s.mu.Unlock()
				_ = c.Close()
				return
			}
			s.conns[c] = struct{}{}
			s.mu.Unlock()

			s.wg.Add(1)
			go func(conn net.Conn) {
				defer s.wg.Done()
				defer func() {
					s.mu.Lock()
					delete(s.conns, conn)
					s.mu.Unlock()
					_ = conn.Close()
				}()
				s.serve(conn)
			}(c)
		}
	}()
	t.Cleanup(func() {
		s.mu.Lock()
		s.closed = true
		_ = s.ln.Close()
		for c := range s.conns {
			_ = c.Close()
		}
		s.mu.Unlock()
		s.wg.Wait()
	})
	h, pStr, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(pStr)
	return s, h, p
}

func (s *testRedisServer) serve(c net.Conn) {
	r := bufio.NewReader(c)
	w := bufio.NewWriter(c)
	for {
		args, err := readTestRESP(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])
		s.mu.Lock()
		switch cmd {
		case "HELLO":
			fmt.Fprint(w, "-ERR unknown command 'HELLO'\r\n")
		case "AUTH", "SELECT":
			fmt.Fprint(w, "+OK\r\n")
		case "PING":
			if len(args) >= 2 {
				writeBulk(w, args[1])
			} else {
				fmt.Fprint(w, "+PONG\r\n")
			}
		case "INFO":
			var b strings.Builder
			b.WriteString("# Server\r\nredis_version:7.2.5\r\n# Keyspace\r\n")
			fmt.Fprintf(&b, "db0:keys=%d,expires=%d,avg_ttl=0\r\n", len(s.kv)+len(s.hashes), len(s.ttls))
			writeBulk(w, b.String())
		case "DBSIZE":
			fmt.Fprintf(w, ":%d\r\n", len(s.kv)+len(s.hashes))
		case "SCAN":
			keys := s.sortedKeysLocked()
			fmt.Fprintf(w, "*2\r\n$1\r\n0\r\n*%d\r\n", len(keys))
			for _, k := range keys {
				writeBulk(w, k)
			}
		case "TYPE":
			k := args[1]
			if _, ok := s.kv[k]; ok {
				fmt.Fprint(w, "+string\r\n")
			} else if _, ok := s.hashes[k]; ok {
				fmt.Fprint(w, "+hash\r\n")
			} else {
				fmt.Fprint(w, "+none\r\n")
			}
		case "TTL":
			if ttl, ok := s.ttls[args[1]]; ok {
				fmt.Fprintf(w, ":%d\r\n", ttl)
			} else {
				fmt.Fprint(w, ":-1\r\n")
			}
		case "PTTL":
			if ttl, ok := s.ttls[args[1]]; ok {
				fmt.Fprintf(w, ":%d\r\n", ttl*1000)
			} else {
				fmt.Fprint(w, ":-1\r\n")
			}
		case "MEMORY":
			fmt.Fprint(w, ":128\r\n")
		case "GET":
			if v, ok := s.kv[args[1]]; ok {
				writeBulk(w, v)
			} else {
				fmt.Fprint(w, "$-1\r\n")
			}
		case "SET":
			s.kv[args[1]] = args[2]
			fmt.Fprint(w, "+OK\r\n")
		case "HGETALL":
			h := s.hashes[args[1]]
			fks := make([]string, 0, len(h))
			for fk := range h {
				fks = append(fks, fk)
			}
			sort.Strings(fks)
			fmt.Fprintf(w, "*%d\r\n", len(fks)*2)
			for _, fk := range fks {
				writeBulk(w, fk)
				writeBulk(w, h[fk])
			}
		case "HSET":
			h := s.hashes[args[1]]
			if h == nil {
				h = make(map[string]string)
				s.hashes[args[1]] = h
			}
			h[args[2]] = args[3]
			fmt.Fprint(w, ":1\r\n")
		case "EXPIRE":
			sec, _ := strconv.ParseInt(args[2], 10, 64)
			s.ttls[args[1]] = sec
			fmt.Fprint(w, ":1\r\n")
		case "PERSIST":
			delete(s.ttls, args[1])
			fmt.Fprint(w, ":1\r\n")
		case "DEL":
			var n int64
			for _, k := range args[1:] {
				if _, ok := s.kv[k]; ok {
					delete(s.kv, k)
					n++
				}
				if _, ok := s.hashes[k]; ok {
					delete(s.hashes, k)
					n++
				}
				delete(s.ttls, k)
			}
			fmt.Fprintf(w, ":%d\r\n", n)
		case "FLUSHDB":
			clear(s.kv)
			clear(s.hashes)
			clear(s.ttls)
			fmt.Fprint(w, "+OK\r\n")
		case "CONFIG":
			fmt.Fprint(w, "+OK\r\n")
		case "KEYS":
			keys := s.sortedKeysLocked()
			fmt.Fprintf(w, "*%d\r\n", len(keys))
			for _, k := range keys {
				writeBulk(w, k)
			}
		default:
			fmt.Fprintf(w, "-ERR unknown command '%s'\r\n", cmd)
		}
		s.mu.Unlock()
		_ = w.Flush()
	}
}

func (s *testRedisServer) sortedKeysLocked() []string {
	out := make([]string, 0, len(s.kv)+len(s.hashes))
	for k := range s.kv {
		out = append(out, k)
	}
	for k := range s.hashes {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func readTestRESP(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if line == "" {
		return nil, nil
	}
	if line[0] != '*' {
		return strings.Fields(line), nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimSuffix(strings.TrimSuffix(hdr, "\n"), "\r")
		sz, err := strconv.Atoi(strings.TrimPrefix(hdr, "$"))
		if err != nil {
			return nil, err
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:sz]))
	}
	return args, nil
}

func writeBulk(w *bufio.Writer, s string) {
	fmt.Fprintf(w, "$%d\r\n%s\r\n", len(s), s)
}

func TestPhase3URLImportAndRedisExplorerInspectorConsole(t *testing.T) {
	srv, host, port := startTestRedisServer(t)

	tmpDir := t.TempDir()
	mh := newMockHost(true, tmpDir)
	ctrl := newDatabaseController(pluginapi.NewClient(mh), pluginapi.InitConfig{
		DataDir:  filepath.Join(tmpDir, "data"),
		CacheDir: filepath.Join(tmpDir, "cache"),
	})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// 1. Open Data Sources dialog and trigger Quick URL Import for Redis.
	ctrl.openDataSourceDialog("")
	mh.mu.Lock()
	dlgCB := mh.modalCallbacks[ui.DialogIDDataSource]
	mh.mu.Unlock()
	if dlgCB == nil {
		t.Fatal("expected DataSource modal callback")
	}

	importEv, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: ui.DialogIDDataSource,
		ButtonID: ui.DialogBtnImportURL,
		Values: map[string]any{
			"connection_url": fmt.Sprintf("REDIS_URL=redis://acluser:mysecret@%s:%d/0", host, port),
		},
	})
	if _, err := dlgCB(importEv); err != nil {
		t.Fatalf("import url callback: %v", err)
	}

	mh.mu.Lock()
	if len(mh.modalUpdates) == 0 {
		mh.mu.Unlock()
		t.Fatal("expected UpdateModalDialog after URL import")
	}
	upd := mh.modalUpdates[len(mh.modalUpdates)-1]
	mh.mu.Unlock()

	if upd.FieldValues["engine"] != string(model.EngineRedis) {
		t.Fatalf("expected engine=redis, got %v", upd.FieldValues["engine"])
	}
	if upd.FieldValues["host"] != host || anyToInt(upd.FieldValues["port"]) != port {
		t.Fatalf("unexpected host/port in FieldValues: %+v", upd.FieldValues)
	}
	if upd.FieldValues["username"] != "acluser" || upd.FieldValues["password"] != "mysecret" {
		t.Fatalf("expected username/password populated from URL")
	}
	if upd.FieldValues["connection_url"] != "" {
		t.Fatalf("expected connection_url cleared after import, got %v", upd.FieldValues["connection_url"])
	}

	// 2. Save the imported Redis data source tagged as PROD.
	saveEv, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: ui.DialogIDDataSource,
		ButtonID: ui.DialogBtnSave,
		Values: map[string]any{
			"name":          "Prod Redis",
			"engine":        "redis",
			"color_tag":     model.ColorTagProd,
			"host":          host,
			"port":          port,
			"database":      "0",
			"username":      "acluser",
			"password":      "mysecret",
			"save_password": true,
		},
	})
	if _, err := dlgCB(saveEv); err != nil {
		t.Fatalf("save redis ds: %v", err)
	}

	// Verify password was NOT written to datasources.json and WAS stored in secrets.
	rawDS, err := os.ReadFile(filepath.Join(tmpDir, "data", "datasources.json"))
	if err != nil {
		t.Fatalf("read datasources.json: %v", err)
	}
	if strings.Contains(string(rawDS), "mysecret") {
		t.Fatalf("password leaked into datasources.json!")
	}
	ctrl.mu.RLock()
	dsID := ctrl.dataSources[0].ID
	ctrl.mu.RUnlock()

	// Verify Status Bar surfaces [PROD] tag.
	mh.mu.Lock()
	sbText := mh.statusBar.Text
	mh.mu.Unlock()
	if !strings.Contains(sbText, "[PROD]") {
		t.Fatalf("expected [PROD] environment tag in status bar, got %q", sbText)
	}

	// 3. Expand Redis DS in Explorer -> introspects db0 + namespace-grouped keys.
	dsNodeID := ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{Kind: ui.NodeKindDataSource, DataSourceID: dsID})
	expCB := mh.viewHandlers[ui.ToolWindowExplorerID]
	evExp, _ := json.Marshal(pluginapi.ViewEvent{EventType: pluginapi.ViewEventExpand, ItemID: dsNodeID})
	_, _ = expCB(evExp)
	ctrl.waitAsync()

	mh.mu.Lock()
	expRoot := mh.toolWindows[ui.ToolWindowExplorerID].Root
	mh.mu.Unlock()
	dsItem := expRoot.Children[1].Items[0]
	if !strings.Contains(dsItem.Badge, "PROD") {
		t.Fatalf("expected PROD badge on explorer DS, got %q", dsItem.Badge)
	}
	if len(dsItem.Children) == 0 || dsItem.Children[0].Title != "db0" {
		t.Fatalf("expected db0 child under Redis DS, got %+v", dsItem.Children)
	}
	// Verify namespace grouping ("app:", "user:", "plain").
	db0Children := dsItem.Children[0].Children
	if len(db0Children) != 3 || db0Children[0].Title != "app:" || db0Children[1].Title != "user:" || db0Children[2].Title != "plain" {
		t.Fatalf("unexpected namespace-grouped children: %+v", db0Children)
	}

	// 4. Activate Redis hash key -> opens Key Inspector Table Editor Tab with [PROD] subtitle & InfoBadge.
	keyNodeID := ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{
		Kind:         ui.NodeKindRedisKey,
		DataSourceID: dsID,
		Schema:       "db0",
		Object:       "user:session:1",
	})
	evAct, _ := json.Marshal(pluginapi.ViewEvent{EventType: pluginapi.ViewEventActivate, ItemID: keyNodeID})
	_, _ = expCB(evAct)
	ctrl.waitAsync()

	tabID := tableEditorTabID(dsID, "db0", "user:session:1")
	mh.mu.Lock()
	tabReq := mh.openedTabs[tabID]
	dt := mh.dataTables[tabID+":table_grid"]
	tabCB := mh.tabHandlers[tabID]
	mh.mu.Unlock()

	if !strings.Contains(tabReq.Subtitle, "[PROD]") {
		t.Fatalf("expected [PROD] in Key Inspector tab subtitle, got %q", tabReq.Subtitle)
	}
	if len(dt.Rows) != 2 || dt.Columns[0].Key != "field" || dt.Columns[1].Key != "value" {
		t.Fatalf("expected 2 hash rows (field/value), got cols=%+v rows=%d", dt.Columns, len(dt.Rows))
	}

	// Inline edit hash field value and submit.
	row0, col1 := 0, 1
	editEv, _ := json.Marshal(pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventEditCell,
		Row:       &row0,
		Column:    &col1,
		Value:     "Alice Updated",
	})
	_, _ = tabCB(editEv)
	subEv, _ := json.Marshal(pluginapi.ViewEvent{EventType: pluginapi.ViewEventToolbar, ActionID: ui.GridActSubmit})
	_, _ = tabCB(subEv)
	ctrl.waitAsync()

	srv.mu.Lock()
	gotVal := srv.hashes["user:session:1"]["name"]
	srv.mu.Unlock()
	if gotVal != "Alice Updated" {
		t.Fatalf("expected hash field updated in Redis, got %q", gotVal)
	}

	// 5. Edit TTL via toolbar action + modal dialog.
	ttlToolbarEv, _ := json.Marshal(pluginapi.ViewEvent{EventType: pluginapi.ViewEventToolbar, ActionID: ui.GridActRedisEditTTL})
	_, _ = tabCB(ttlToolbarEv)
	mh.mu.Lock()
	ttlCB := mh.modalCallbacks[ui.DialogIDRedisTTL]
	mh.mu.Unlock()
	if ttlCB == nil {
		t.Fatal("expected Redis TTL modal callback")
	}
	ttlSaveEv, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: ui.DialogIDRedisTTL,
		ButtonID: ui.DialogBtnSave,
		Values:   map[string]any{"ttl_seconds": float64(600)},
	})
	_, _ = ttlCB(ttlSaveEv)
	ctrl.waitAsync()

	srv.mu.Lock()
	gotTTL := srv.ttls["user:session:1"]
	srv.mu.Unlock()
	if gotTTL != 600 {
		t.Fatalf("expected TTL 600 on user:session:1, got %d", gotTTL)
	}

	// 6. Redis Command Console: open .redis console, run batch commands skipping comments, verify results & history.
	if err := ctrl.openQueryConsole(dsID, "# comment\n-- another comment\nGET plain\nPING \"ok\"\n"); err != nil {
		t.Fatalf("openQueryConsole redis: %v", err)
	}
	mh.mu.Lock()
	vdoc := mh.virtualDocs[len(mh.virtualDocs)-1]
	mh.activeDoc = &pluginapi.EditorDocumentSnapshot{
		ID:         vdoc.ID,
		Path:       vdoc.PersistPath,
		LanguageID: vdoc.LanguageID,
		Text:       vdoc.Content,
	}
	mh.mu.Unlock()
	if vdoc.LanguageID != "redis" || !strings.HasSuffix(vdoc.PersistPath, ".redis") {
		t.Fatalf("expected .redis virtual document, got lang=%q path=%q", vdoc.LanguageID, vdoc.PersistPath)
	}
	// P1-3: Verify .redis console registered redis_cmd_* gutter markers.
	mh.mu.Lock()
	redisMarkers := mh.gutterMarkers[vdoc.PersistPath]
	mh.mu.Unlock()
	if len(redisMarkers) != 2 || !strings.HasPrefix(redisMarkers[0].ID, "redis_cmd_") {
		t.Fatalf("expected 2 redis_cmd_* gutter markers on .redis console, got %+v", redisMarkers)
	}

	ctrl.triggerExecuteActiveEditor(true, false)
	ctrl.waitAsync()

	ctrl.mu.RLock()
	resultCount := len(ctrl.outputState.ResultTabs)
	histCount := len(ctrl.outputState.History)
	ctrl.mu.RUnlock()
	if resultCount != 2 {
		t.Fatalf("expected 2 result tabs from 2 Redis commands, got %d", resultCount)
	}
	if histCount < 2 {
		t.Fatalf("expected Redis commands recorded in Query History, got %d", histCount)
	}

	// P1-1: Execute sensitive AUTH command and verify history.jsonl and Execution Log redact password.
	mh.mu.Lock()
	mh.activeDoc.Text = "AUTH super_secret_console_pw"
	mh.mu.Unlock()
	ctrl.triggerExecuteActiveEditor(true, false)
	ctrl.waitAsync()

	rawHist, err := os.ReadFile(filepath.Join(tmpDir, "data", "history.jsonl"))
	if err != nil {
		t.Fatalf("read history.jsonl: %v", err)
	}
	if strings.Contains(string(rawHist), "super_secret_console_pw") {
		t.Fatalf("plaintext password leaked into history.jsonl: %s", rawHist)
	}
	if !strings.Contains(string(rawHist), redisdrv.RedactedPlaceholder) {
		t.Fatalf("expected [REDACTED] in history.jsonl, got: %s", rawHist)
	}
	ctrl.mu.RLock()
	for _, entry := range ctrl.outputState.Logs {
		if strings.Contains(entry.SQL, "super_secret_console_pw") {
			ctrl.mu.RUnlock()
			t.Fatalf("plaintext password leaked into execution log: %+v", entry)
		}
	}
	ctrl.mu.RUnlock()

	// P2-6: KEYS * on a prod Redis DS triggers confirmation modal recommending SCAN.
	mh.mu.Lock()
	delete(mh.modalCallbacks, ui.DialogIDConfirmDestr)
	mh.modalRequests = nil
	mh.activeDoc.Text = "KEYS *"
	mh.mu.Unlock()
	ctrl.triggerExecuteActiveEditor(true, false)
	mh.mu.Lock()
	var keysReq pluginapi.ShowModalDialogRequest
	for _, mr := range mh.modalRequests {
		if mr.ID == ui.DialogIDConfirmDestr {
			keysReq = mr
		}
	}
	mh.mu.Unlock()
	if !strings.Contains(keysReq.Message, "SCAN") || !strings.Contains(keysReq.Message, "Production") {
		t.Fatalf("expected KEYS confirmation recommending SCAN on prod, got %+v", keysReq)
	}

	// 7. Destructive Redis command (FLUSHDB) on PROD triggers confirmation dialog with PROD warning!
	mh.mu.Lock()
	mh.activeDoc.Text = "FLUSHDB"
	mh.mu.Unlock()
	ctrl.triggerExecuteActiveEditor(true, false)

	mh.mu.Lock()
	destrCB := mh.modalCallbacks[ui.DialogIDConfirmDestr]
	var destrReq pluginapi.ShowModalDialogRequest
	for _, mr := range mh.modalRequests {
		if mr.ID == ui.DialogIDConfirmDestr {
			destrReq = mr
		}
	}
	mh.mu.Unlock()
	if destrCB == nil || !strings.Contains(destrReq.Message, "Production") {
		t.Fatalf("expected destructive confirmation with Production warning, got req=%+v", destrReq)
	}

	// 8. Delete Key context action confirms and deletes key from Redis + Explorer cache.
	evDel, _ := json.Marshal(pluginapi.ViewEvent{
		EventType:  pluginapi.ViewEventContextMenu,
		ItemID:     keyNodeID,
		MenuItemID: ui.ExplorerActRedisDeleteKey,
	})
	_, _ = expCB(evDel)
	mh.mu.Lock()
	delCB := mh.modalCallbacks[ui.DialogIDConfirmDelKey]
	mh.mu.Unlock()
	if delCB == nil {
		t.Fatal("expected Delete Key confirmation modal")
	}
	confirmDelEv, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: ui.DialogIDConfirmDelKey,
		ButtonID: "delete_key",
	})
	_, _ = delCB(confirmDelEv)
	ctrl.waitAsync()

	srv.mu.Lock()
	_, stillExists := srv.hashes["user:session:1"]
	srv.mu.Unlock()
	if stillExists {
		t.Fatal("expected user:session:1 to be deleted from Redis")
	}
}

func TestCallbackRegistryReplacementEvictionAndBounds(t *testing.T) {
	reg := newCallbackRegistry()
	noop := func([]byte) ([]byte, error) { return nil, nil }

	// 1. Repeated MethodEditorSetToolbar for same toolbar ID must stay O(1).
	tbPayload, _ := json.Marshal(pluginapi.SetEditorToolbarRequest{
		ID:         ui.EditorToolbarSQLID,
		LanguageID: "sql",
	})
	var lastTBID uintptr
	for i := 0; i < 100; i++ {
		id, prev, _ := reg.register(pluginapi.ServiceEditor, pluginapi.MethodEditorSetToolbar, tbPayload, noop)
		reg.commitReplace(prev)
		lastTBID = id
	}
	if reg.len() != 1 {
		t.Fatalf("expected 1 active callback after 100 toolbar replacements, got %d", reg.len())
	}
	if _, ok := reg.lookupAndEvict(lastTBID, nil); !ok {
		t.Fatal("expected latest toolbar callback to remain registered")
	}

	// 2. Repeated MethodEditorSetGutterMarkers for same (namespace, path) must stay O(1),
	// while distinct paths each retain their own active callback.
	g1Payload, _ := json.Marshal(pluginapi.SetGutterMarkersRequest{Namespace: gutterNamespace, Path: "a.sql"})
	g2Payload, _ := json.Marshal(pluginapi.SetGutterMarkersRequest{Namespace: gutterNamespace, Path: "b.sql"})
	var lastG1 uintptr
	for i := 0; i < 50; i++ {
		id, prev, _ := reg.register(pluginapi.ServiceEditor, pluginapi.MethodEditorSetGutterMarkers, g1Payload, noop)
		reg.commitReplace(prev)
		lastG1 = id
	}
	id2, prev2, _ := reg.register(pluginapi.ServiceEditor, pluginapi.MethodEditorSetGutterMarkers, g2Payload, noop)
	reg.commitReplace(prev2)
	_ = id2

	if reg.len() != 3 { // 1 toolbar + 2 gutter paths
		t.Fatalf("expected 3 active callbacks (1 toolbar + 2 gutter paths), got %d", reg.len())
	}

	// Failed replacement rollback preserves previous callback.
	badID, prevBad, keyBad := reg.register(pluginapi.ServiceEditor, pluginapi.MethodEditorSetGutterMarkers, g1Payload, noop)
	reg.rollback(badID, prevBad, keyBad)
	if _, ok := reg.lookupAndEvict(lastG1, nil); !ok {
		t.Fatal("expected previous gutter callback to survive failed replacement rollback")
	}
	if reg.len() != 3 {
		t.Fatalf("expected 3 active callbacks after rollback, got %d", reg.len())
	}

	// Clearing gutter markers with nil callback evicts the path's entry.
	reg.evictForHostCall(pluginapi.ServiceEditor, pluginapi.MethodEditorSetGutterMarkers, g1Payload, false)
	if reg.len() != 2 {
		t.Fatalf("expected 2 active callbacks after clearing a.sql gutter, got %d", reg.len())
	}

	// 3. Editor tab close event & CloseEditorTab evict tab callback.
	tabPayload, _ := json.Marshal(pluginapi.OpenEditorTabRequest{ID: "tab-1"})
	tabID, prevTab, _ := reg.register(pluginapi.ServiceViews, pluginapi.MethodViewOpenEditorTab, tabPayload, noop)
	reg.commitReplace(prevTab)
	if reg.len() != 3 {
		t.Fatalf("expected 3 callbacks with tab-1, got %d", reg.len())
	}
	closedEv, _ := json.Marshal(pluginapi.ViewEvent{EventType: pluginapi.ViewEventClosed})
	if _, ok := reg.lookupAndEvict(tabID, closedEv); !ok {
		t.Fatal("expected tab handler to fire on ViewEventClosed")
	}
	if reg.len() != 2 {
		t.Fatalf("expected tab callback evicted after ViewEventClosed, got %d", reg.len())
	}

	// 4. Verify concurrent same-key replacement serialization under -race (P2-4).
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := reg.lockReplaceKey(pluginapi.ServiceEditor, pluginapi.MethodEditorSetToolbar, tbPayload)
			defer unlock()
			id, prev, _ := reg.register(pluginapi.ServiceEditor, pluginapi.MethodEditorSetToolbar, tbPayload, noop)
			reg.commitReplace(prev)
			_ = id
		}()
	}
	wg.Wait()
	if reg.len() != 2 { // 1 toolbar + 1 remaining gutter path (b.sql)
		t.Fatalf("expected exactly 2 active callbacks after 20 concurrent toolbar replacements, got %d", reg.len())
	}

	// Verify redis driver helper types compile & link cleanly.
	_ = redisdrv.DefaultScanLimit
}

func TestPhase3ReviewRegressions(t *testing.T) {
	tmpDir := t.TempDir()
	mh := newMockHost(true, tmpDir)
	ctrl := newDatabaseController(pluginapi.NewClient(mh), pluginapi.InitConfig{
		DataDir:  filepath.Join(tmpDir, "data"),
		CacheDir: filepath.Join(tmpDir, "cache"),
	})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// P1-4: Second URL import in KeepOpen modal must clear stale password, SSL paths, and read_only.
	ctrl.openDataSourceDialog("")
	mh.mu.Lock()
	dlgCB := mh.modalCallbacks[ui.DialogIDDataSource]
	mh.mu.Unlock()

	firstImport, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: ui.DialogIDDataSource,
		ButtonID: ui.DialogBtnImportURL,
		Values: map[string]any{
			"connection_url": "postgres://alice:oldsecret@pg.prod:5432/app?sslmode=verify-full&sslrootcert=/ca.pem&sslcert=/c.pem&sslkey=/k.pem",
		},
	})
	_, _ = dlgCB(firstImport)

	secondImport, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: ui.DialogIDDataSource,
		ButtonID: ui.DialogBtnImportURL,
		Values: map[string]any{
			"connection_url": "redis://127.0.0.1:6379/0",
		},
	})
	_, _ = dlgCB(secondImport)

	mh.mu.Lock()
	upd := mh.modalUpdates[len(mh.modalUpdates)-1]
	mh.mu.Unlock()
	if upd.FieldValues["password"] != "" {
		t.Fatalf("expected stale password cleared on second URL import, got %q", upd.FieldValues["password"])
	}
	if upd.FieldValues["read_only"] != false {
		t.Fatalf("expected read_only reset to false, got %v", upd.FieldValues["read_only"])
	}
	if upd.FieldValues["ssl_ca_path"] != "" || upd.FieldValues["ssl_cert_path"] != "" || upd.FieldValues["ssl_key_path"] != "" {
		t.Fatalf("expected SSL cert paths cleared on second import, got %+v", upd.FieldValues)
	}

	// P2-5: handleOpenConsoleWithSQL prefers a SQL data source even when activeDSID is Redis.
	ctrl.mu.Lock()
	ctrl.dataSources = []model.DataSourceConfig{
		{ID: "ds-redis", Name: "Cache", Engine: model.EngineRedis, Host: "127.0.0.1", Port: 6379},
		{ID: "ds-sqlite", Name: "LocalDB", Engine: model.EngineSQLite, FilePath: ":memory:"},
	}
	ctrl.activeDSID = "ds-redis"
	ctrl.mu.Unlock()

	argsRaw, _ := json.Marshal(map[string]string{"sql": "SELECT 1;"})
	res, err := ctrl.handleOpenConsoleWithSQL(pluginapi.ActionInvokeEvent{Args: argsRaw})
	if err != nil || !res.OK {
		t.Fatalf("handleOpenConsoleWithSQL: res=%+v err=%v", res, err)
	}
	mh.mu.Lock()
	lastDoc := mh.virtualDocs[len(mh.virtualDocs)-1]
	mh.mu.Unlock()
	if lastDoc.LanguageID != "sql" || !strings.Contains(lastDoc.Title, "LocalDB") {
		t.Fatalf("expected SQL console on LocalDB instead of Redis, got lang=%q title=%q", lastDoc.LanguageID, lastDoc.Title)
	}

	// P2-1: Verify formatRedisDeltaPreview covers hash rename, list delete, set edit, and zset rename.
	hashPrev := formatRedisDeltaPreview("user:1", "hash", model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{RowIndex: 0, Column: "field", Value: "full_name", KeyValues: map[string]model.CellValue{"field": {Display: "name"}}}},
	})
	if !strings.Contains(hashPrev, `HSET "user:1" "full_name"`) || !strings.Contains(hashPrev, `HDEL "user:1" "name"`) {
		t.Fatalf("unexpected hash rename preview: %q", hashPrev)
	}
	listPrev := formatRedisDeltaPreview("jobs", "list", model.GridEditDelta{
		DeletedRows: []model.RowDelete{{RowIndex: 2, KeyValues: map[string]model.CellValue{"index": {Display: "2"}}}},
	})
	if !strings.Contains(listPrev, "LREM") {
		t.Fatalf("unexpected list delete preview: %q", listPrev)
	}
	setPrev := formatRedisDeltaPreview("tags", "set", model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{RowIndex: 0, Column: "member", Value: "newtag", KeyValues: map[string]model.CellValue{"member": {Display: "oldtag"}}}},
	})
	if !strings.Contains(setPrev, `SREM "tags" "oldtag"`) || !strings.Contains(setPrev, `SADD "tags" "newtag"`) {
		t.Fatalf("unexpected set edit preview: %q", setPrev)
	}
	zsetPrev := formatRedisDeltaPreview("scores", "zset", model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{RowIndex: 0, Column: "member", Value: "bob", KeyValues: map[string]model.CellValue{"member": {Display: "alice"}}}},
	})
	if !strings.Contains(zsetPrev, `ZREM "scores" "alice"`) || !strings.Contains(zsetPrev, `ZADD "scores"`) {
		t.Fatalf("unexpected zset rename preview: %q", zsetPrev)
	}
}
