package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/ui"
)

func (h *mockHost) invokeSchemaProvider(t *testing.T, req pluginapi.DatabaseSchemaProviderRequest) pluginapi.DatabaseSchemaProviderResponse {
	t.Helper()
	h.mu.Lock()
	cb := h.schemaProviderCB
	h.mu.Unlock()
	if cb == nil {
		t.Fatalf("database schema provider not registered")
	}
	in, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal provider request: %v", err)
	}
	out, err := cb(in)
	if err != nil {
		t.Fatalf("schema provider callback error: %v", err)
	}
	var resp pluginapi.DatabaseSchemaProviderResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("unmarshal provider response: %v", err)
	}
	return resp
}

func (h *mockHost) snapshotSchemaChanges() []pluginapi.NotifyDatabaseSchemaChangedRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]pluginapi.NotifyDatabaseSchemaChangedRequest(nil), h.schemaChanges...)
}

func TestSchemaProviderRegistrationAndSanitization(t *testing.T) {
	dir := t.TempDir()
	dbFile := createTestSQLiteDB(t)
	h := newMockHost(true, dir)
	c := newDatabaseController(pluginapi.NewClient(h), pluginapi.InitConfig{
		DataDir:  filepath.Join(dir, "data"),
		CacheDir: filepath.Join(dir, "cache"),
	})
	if err := c.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer c.deactivate()

	h.mu.Lock()
	reg := h.schemaProviderReq
	h.mu.Unlock()
	if reg == nil {
		t.Fatal("expected RegisterDatabaseSchemaProvider call on activate")
	}
	if reg.ID != schemaProviderID {
		t.Fatalf("provider ID = %q, want %q", reg.ID, schemaProviderID)
	}

	c.mu.Lock()
	c.dataSources = []model.DataSourceConfig{
		{
			ID:         "ds-sqlite",
			Name:       "Local SQLite",
			Engine:     model.EngineSQLite,
			FilePath:   dbFile,
			ColorTag:   model.ColorTagLocal,
			ReadOnly:   false,
			StartupSQL: "PRAGMA foreign_keys = ON;",
		},
		{
			ID:       "ds-pg",
			Name:     "Prod PG",
			Engine:   model.EnginePostgres,
			Host:     "prod-db.internal.secret",
			Port:     5432,
			Database: "appdb",
			Username: "superadmin",
			ColorTag: model.ColorTagProd,
			ReadOnly: true,
		},
		{
			ID:     "ds-redis",
			Name:   "Cache Redis",
			Engine: model.EngineRedis,
			Host:   "redis.internal",
			Port:   6379,
		},
	}
	c.activeDSID = "ds-sqlite"
	c.statuses["ds-sqlite"] = ui.DataSourceStatus{Connected: true}
	c.mu.Unlock()

	// All data sources: check SQLite basename redaction and zero credential/host/path leakage.
	allResp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op: pluginapi.DatabaseProviderOpListDataSources,
	})
	if len(allResp.DataSources) != 3 {
		t.Fatalf("got %d data sources, want 3", len(allResp.DataSources))
	}

	rawJSON, _ := json.Marshal(allResp)
	sJSON := string(rawJSON)
	for _, forbidden := range []string{filepath.Dir(dbFile), "prod-db.internal.secret", "superadmin", "redis.internal", "PRAGMA foreign_keys"} {
		if strings.Contains(sJSON, forbidden) {
			t.Fatalf("provider response leaked forbidden string %q: %s", forbidden, sJSON)
		}
	}

	if allResp.DataSources[0].Database != filepath.Base(dbFile) {
		t.Fatalf("sqlite Database = %q, want basename %q", allResp.DataSources[0].Database, filepath.Base(dbFile))
	}
	if !allResp.DataSources[0].IsActive || !allResp.DataSources[0].Connected || !allResp.DataSources[0].IsSQL {
		t.Fatalf("unexpected sqlite ds flags: %+v", allResp.DataSources[0])
	}
	if allResp.DataSources[2].IsSQL {
		t.Fatalf("redis should have IsSQL=false")
	}

	// Filtered: ConnectedOnly + SQLOnly
	filtered := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op:            pluginapi.DatabaseProviderOpListDataSources,
		ConnectedOnly: true,
		SQLOnly:       true,
	})
	if len(filtered.DataSources) != 1 || filtered.DataSources[0].ID != "ds-sqlite" {
		t.Fatalf("unexpected filtered data sources: %+v", filtered.DataSources)
	}
}

func TestSchemaProviderFetchIfMissingCoalescingAndRestrictedMode(t *testing.T) {
	dir := t.TempDir()
	dbFile := createTestSQLiteDB(t)
	h := newMockHost(true, dir)
	c := newDatabaseController(pluginapi.NewClient(h), pluginapi.InitConfig{
		DataDir:  filepath.Join(dir, "data"),
		CacheDir: filepath.Join(dir, "cache"),
	})
	if err := c.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer c.deactivate()

	c.mu.Lock()
	c.dataSources = []model.DataSourceConfig{{
		ID:       "ds1",
		Name:     "SQLite",
		Engine:   model.EngineSQLite,
		FilePath: dbFile,
	}}
	c.activeDSID = "ds1"
	c.mu.Unlock()

	// Connect and introspect schemas/tables (DetailsLoaded is initially false).
	c.introspectDataSource(context.Background(), "ds1", true)

	// Verify list_tables returns users table without columns when details aren't loaded.
	listResp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op:             pluginapi.DatabaseProviderOpListTables,
		IncludeViews:   true,
		IncludeColumns: true,
	})
	if listResp.DataSourceID != "ds1" || listResp.Engine != "sqlite" {
		t.Fatalf("unexpected list_tables meta: %+v", listResp)
	}
	if len(listResp.Tables) == 0 {
		t.Fatalf("expected tables in catalog")
	}

	// Verify Restricted Mode fails closed on describe_table (never exposes table or queues FetchIfMissing).
	c.mu.Lock()
	c.workspaceTrusted = false
	c.mu.Unlock()

	untrustedResp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op:             pluginapi.DatabaseProviderOpDescribeTable,
		Table:          "users",
		FetchIfMissing: true,
	})
	if untrustedResp.Found || untrustedResp.DetailsLoaded || untrustedResp.Loading || untrustedResp.Table != nil {
		t.Fatalf("untrusted workspace must fail closed on describe_table: %+v", untrustedResp)
	}

	// Re-enable trust and fire multiple concurrent DescribeTable(FetchIfMissing: true) calls to verify coalescing.
	c.mu.Lock()
	c.workspaceTrusted = true
	c.mu.Unlock()

	var wg sync.WaitGroup
	responses := make([]pluginapi.DatabaseSchemaProviderResponse, 4)
	for i := range responses {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			responses[idx] = h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
				Op:             pluginapi.DatabaseProviderOpDescribeTable,
				Table:          "users",
				FetchIfMissing: true,
			})
		}(i)
	}
	wg.Wait()
	for i, r := range responses {
		if !r.Found {
			t.Fatalf("call %d: expected Found=true", i)
		}
		if !r.DetailsLoaded && !r.Loading {
			t.Fatalf("call %d: expected either DetailsLoaded=true or Loading=true, got %+v", i, r)
		}
	}

	// Wait for background introspection to finish.
	c.waitAsync()

	// Subsequent describe_table should return loaded columns synchronously.
	loaded := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op:             pluginapi.DatabaseProviderOpDescribeTable,
		Table:          "users",
		FetchIfMissing: false,
	})
	if !loaded.Found || !loaded.DetailsLoaded || loaded.Loading || loaded.Table == nil || len(loaded.Table.Columns) == 0 {
		t.Fatalf("expected loaded table details after async fetch, got %+v", loaded)
	}

	// Verify schema change events were emitted: connected, schema_updated, table_details_loaded.
	events := h.snapshotSchemaChanges()
	hasKind := func(kind string) bool {
		for _, ev := range events {
			if ev.Kind == kind && ev.ProviderID == schemaProviderID && ev.DataSourceID == "ds1" {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		pluginapi.DatabaseEventDataSourceConnected,
		pluginapi.DatabaseEventSchemaUpdated,
		pluginapi.DatabaseEventTableDetailsLoaded,
	} {
		if !hasKind(want) {
			t.Fatalf("expected schema change event %q, got %+v", want, events)
		}
	}

	// Disconnect must emit datasource_disconnected and clear connection so FetchIfMissing will not auto-connect.
	c.disconnectDataSource("ds1")
	events = h.snapshotSchemaChanges()
	if !hasKind(pluginapi.DatabaseEventDataSourceDisconnected) {
		t.Fatalf("expected datasource_disconnected event, got %+v", events)
	}

	// Clear DetailsLoaded on catalog while disconnected and verify FetchIfMissing does NOT reconnect or touch Keychain.
	c.mu.Lock()
	if cat := c.catalogs["ds1"]; cat != nil {
		for si := range cat.Schemas {
			for ti := range cat.Schemas[si].Tables {
				cat.Schemas[si].Tables[ti].DetailsLoaded = false
			}
		}
	}
	c.mu.Unlock()

	disconnResp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op:             pluginapi.DatabaseProviderOpDescribeTable,
		DataSourceID:   "ds1",
		Table:          "users",
		FetchIfMissing: true,
	})
	if !disconnResp.Found || disconnResp.DetailsLoaded || disconnResp.Loading {
		t.Fatalf("disconnected DS must not trigger FetchIfMissing: %+v", disconnResp)
	}
}

func TestTriggerMybatisXGenerateFromTablePrefersGenerateFromDatabase(t *testing.T) {
	dir := t.TempDir()
	dbFile := createTestSQLiteDB(t)
	h := newMockHost(true, dir)
	h.registeredAct[actionMybatisXGenerateFromDatabase] = true
	c := newDatabaseController(pluginapi.NewClient(h), pluginapi.InitConfig{
		DataDir:  filepath.Join(dir, "data"),
		CacheDir: filepath.Join(dir, "cache"),
	})
	if err := c.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer c.deactivate()

	c.mu.Lock()
	c.dataSources = []model.DataSourceConfig{{
		ID:       "ds1",
		Name:     "SQLite",
		Engine:   model.EngineSQLite,
		FilePath: dbFile,
	}}
	c.activeDSID = "ds1"
	c.mu.Unlock()

	c.triggerMybatisXGenerateFromTable(context.Background(), "ds1", "main", "users")

	h.mu.Lock()
	execs := append([]pluginapi.ExecuteActionRequest(nil), h.executedActions...)
	h.mu.Unlock()
	if len(execs) != 1 {
		t.Fatalf("expected 1 executed action, got %d", len(execs))
	}
	if execs[0].ActionID != actionMybatisXGenerateFromDatabase {
		t.Fatalf("ActionID = %q, want %q", execs[0].ActionID, actionMybatisXGenerateFromDatabase)
	}
	var args map[string]string
	if err := json.Unmarshal(execs[0].Args, &args); err != nil {
		t.Fatalf("unmarshal args: %v", err)
	}
	if args["data_source_id"] != "ds1" || args["schema"] != "main" || args["table"] != "users" {
		t.Fatalf("unexpected args: %+v", args)
	}

	// Verify table details were eagerly loaded before invoking generateFromDatabase.
	desc := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op:           pluginapi.DatabaseProviderOpDescribeTable,
		DataSourceID: "ds1",
		Schema:       "main",
		Table:        "users",
	})
	if !desc.Found || !desc.DetailsLoaded || desc.Table == nil || len(desc.Table.Columns) == 0 {
		t.Fatalf("expected table details loaded prior to generateFromDatabase handoff, got %+v", desc)
	}

	// Fallback test: when generateFromDatabase is NOT registered, fall back to generateFromDdl.
	h.mu.Lock()
	delete(h.registeredAct, actionMybatisXGenerateFromDatabase)
	h.executedActions = nil
	h.mu.Unlock()

	c.triggerMybatisXGenerateFromTable(context.Background(), "ds1", "main", "users")

	h.mu.Lock()
	execs = append([]pluginapi.ExecuteActionRequest(nil), h.executedActions...)
	h.mu.Unlock()
	if len(execs) != 1 || execs[0].ActionID != actionMybatisXGenerateFromDDL {
		t.Fatalf("expected fallback to %q, got %+v", actionMybatisXGenerateFromDDL, execs)
	}
}

func TestSchemaProviderActiveChangeAndDeleteEvents(t *testing.T) {
	dir := t.TempDir()
	h := newMockHost(true, dir)
	c := newDatabaseController(pluginapi.NewClient(h), pluginapi.InitConfig{
		DataDir:  filepath.Join(dir, "data"),
		CacheDir: filepath.Join(dir, "cache"),
	})
	if err := c.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer c.deactivate()

	c.mu.Lock()
	c.dataSources = []model.DataSourceConfig{
		{ID: "ds1", Name: "One", Engine: model.EngineSQLite, FilePath: filepath.Join(dir, "one.db")},
		{ID: "ds2", Name: "Two", Engine: model.EngineSQLite, FilePath: filepath.Join(dir, "two.db")},
	}
	c.activeDSID = "ds1"
	c.mu.Unlock()

	// Select ds2 in explorer -> emits active_datasource_changed.
	_ = c.handleExplorerEvent(pluginapi.ViewEvent{
		EventType: pluginapi.ViewEventSelect,
		ItemID:    ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{Kind: ui.NodeKindDataSource, DataSourceID: "ds2"}),
	})

	events := h.snapshotSchemaChanges()
	foundActive := false
	for _, ev := range events {
		if ev.Kind == pluginapi.DatabaseEventActiveDataSourceChanged && ev.DataSourceID == "ds2" {
			foundActive = true
		}
	}
	if !foundActive {
		t.Fatalf("expected active_datasource_changed for ds2, got %+v", events)
	}

	// Delete ds2 -> emits datasource_removed.
	c.confirmDeleteDataSource("ds2")
	h.invokeModal(t, ui.DialogIDConfirmDelDS, pluginapi.ModalDialogResult{ButtonID: "delete"})
	c.waitAsync()

	events = h.snapshotSchemaChanges()
	foundRemoved := false
	for _, ev := range events {
		if ev.Kind == pluginapi.DatabaseEventDataSourceRemoved && ev.DataSourceID == "ds2" {
			foundRemoved = true
		}
	}
	if !foundRemoved {
		t.Fatalf("expected datasource_removed for ds2, got %+v", events)
	}
}

func TestSchemaProviderFailClosedRestrictedModeAndWorkspaceInfoError(t *testing.T) {
	dir := t.TempDir()
	dbFile := createTestSQLiteDB(t)
	h := newMockHost(true, dir)
	c := newDatabaseController(pluginapi.NewClient(h), pluginapi.InitConfig{
		DataDir:  filepath.Join(dir, "data"),
		CacheDir: filepath.Join(dir, "cache"),
	})
	if err := c.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer c.deactivate()

	c.mu.Lock()
	c.dataSources = []model.DataSourceConfig{{
		ID:       "ds1",
		Name:     "SQLite",
		Engine:   model.EngineSQLite,
		FilePath: dbFile,
	}}
	c.activeDSID = "ds1"
	c.mu.Unlock()

	// Connect and eagerly load table details while trusted.
	c.introspectDataSource(context.Background(), "ds1", true)
	c.introspectTableDetails(context.Background(), "ds1", "main", "users")

	// 1. Switch to Restricted Mode (Trusted == false): all 3 read ops and emitSchemaChange must fail closed.
	h.mu.Lock()
	h.workspaceInfo.Trusted = false
	h.schemaChanges = nil
	h.mu.Unlock()
	c.mu.Lock()
	c.workspaceTrusted = false
	c.mu.Unlock()

	if resp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{Op: pluginapi.DatabaseProviderOpListDataSources}); len(resp.DataSources) != 0 {
		t.Fatalf("untrusted list_data_sources must return 0 data sources, got %+v", resp.DataSources)
	}
	if resp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{Op: pluginapi.DatabaseProviderOpListTables, DataSourceID: "ds1", IncludeColumns: true}); len(resp.Tables) != 0 || len(resp.Schemas) != 0 {
		t.Fatalf("untrusted list_tables must return 0 tables/schemas, got %+v", resp)
	}
	if resp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{Op: pluginapi.DatabaseProviderOpDescribeTable, DataSourceID: "ds1", Table: "users", FetchIfMissing: true}); resp.Found || resp.DetailsLoaded || resp.Loading || resp.Table != nil {
		t.Fatalf("untrusted describe_table must fail closed even for cached tables, got %+v", resp)
	}
	c.emitSchemaChange(pluginapi.DatabaseEventSchemaUpdated, "ds1", "", "")
	if evs := h.snapshotSchemaChanges(); len(evs) != 0 {
		t.Fatalf("untrusted emitSchemaChange must emit 0 events, got %+v", evs)
	}

	// 2. Restore trust, then simulate WorkspaceInfo() returning an error during emitSchemaChange.
	h.mu.Lock()
	h.workspaceInfo.Trusted = true
	h.workspaceInfoErr = errors.New("host workspace ipc error")
	h.schemaChanges = nil
	h.mu.Unlock()
	c.mu.Lock()
	c.workspaceTrusted = true
	c.mu.Unlock()

	c.emitSchemaChange(pluginapi.DatabaseEventSchemaUpdated, "ds1", "", "")
	if evs := h.snapshotSchemaChanges(); len(evs) != 0 {
		t.Fatalf("emitSchemaChange on WorkspaceInfo error must emit 0 events, got %+v", evs)
	}
	// Trust must have been cleared to false so subsequent provider reads also fail closed.
	if resp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{Op: pluginapi.DatabaseProviderOpListDataSources}); len(resp.DataSources) != 0 {
		t.Fatalf("expected fail-closed list_data_sources after WorkspaceInfo error, got %+v", resp.DataSources)
	}
	if resp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{Op: pluginapi.DatabaseProviderOpDescribeTable, DataSourceID: "ds1", Table: "users"}); resp.Found || resp.Table != nil {
		t.Fatalf("expected fail-closed describe_table after WorkspaceInfo error, got %+v", resp)
	}
}

func TestSchemaProviderSQLiteURIQueryStrippingAndColumnBudget(t *testing.T) {
	dir := t.TempDir()
	h := newMockHost(true, dir)
	c := newDatabaseController(pluginapi.NewClient(h), pluginapi.InitConfig{
		DataDir:  filepath.Join(dir, "data"),
		CacheDir: filepath.Join(dir, "cache"),
	})
	if err := c.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer c.deactivate()

	// Verify URI query parameters and file: scheme are stripped from SQLite Database basename.
	if got := sqliteBaseName("file:/secret/folder/prod.sqlite?mode=ro&cache=shared"); got != "prod.sqlite" {
		t.Fatalf("sqliteBaseName URI = %q, want %q", got, "prod.sqlite")
	}
	if got := sqliteBaseName(`C:\Private\db\local.db?mode=rw#frag`); got != "local.db" {
		t.Fatalf("sqliteBaseName Windows URI = %q, want %q", got, "local.db")
	}

	// Build a large schema exceeding maxProviderTotalColumns to verify total-columns budget cap.
	cols := make([]model.ColumnInfo, 100)
	for i := range cols {
		cols[i] = model.ColumnInfo{Name: fmt.Sprintf("col_%d", i), DataType: "VARCHAR(64)", Ordinal: i + 1}
	}
	tables := make([]model.TableInfo, 250) // 250 * 100 = 25,000 > 20,000 budget
	for i := range tables {
		tables[i] = model.TableInfo{
			Schema:        "public",
			Name:          fmt.Sprintf("tbl_%d", i),
			Kind:          model.TableKindTable,
			DetailsLoaded: true,
			Columns:       cols,
		}
	}

	c.mu.Lock()
	c.dataSources = []model.DataSourceConfig{{
		ID:       "ds-big",
		Name:     "Big SQLite",
		Engine:   model.EngineSQLite,
		FilePath: "file:/secret/dir/big.sqlite?mode=ro",
	}}
	c.activeDSID = "ds-big"
	c.statuses["ds-big"] = ui.DataSourceStatus{Connected: true}
	c.catalogs["ds-big"] = &model.SchemaCatalog{
		DataSourceID: "ds-big",
		Engine:       model.EngineSQLite,
		Schemas:      []model.SchemaInfo{{Name: "public", IsDefault: true, Tables: tables}},
	}
	c.mu.Unlock()

	dsResp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op: pluginapi.DatabaseProviderOpListDataSources,
	})
	if len(dsResp.DataSources) != 1 || dsResp.DataSources[0].Database != "big.sqlite" {
		t.Fatalf("unexpected sanitized SQLite URI database name: %+v", dsResp.DataSources)
	}

	tblResp := h.invokeSchemaProvider(t, pluginapi.DatabaseSchemaProviderRequest{
		Op:             pluginapi.DatabaseProviderOpListTables,
		DataSourceID:   "ds-big",
		IncludeColumns: true,
	})
	if !tblResp.Truncated {
		t.Fatal("expected Truncated=true when total columns exceed budget")
	}
	totalReturnedCols := 0
	for _, tbl := range tblResp.Tables {
		totalReturnedCols += len(tbl.Columns)
	}
	if totalReturnedCols > maxProviderTotalColumns {
		t.Fatalf("returned %d columns, exceeding cap %d", totalReturnedCols, maxProviderTotalColumns)
	}
	if totalReturnedCols == 0 {
		t.Fatal("expected columns up to budget cap to still be included")
	}
}

// Compile-time check that driver.Session import stays used if needed in future expansions.
var _ driver.Session
var _ time.Duration
