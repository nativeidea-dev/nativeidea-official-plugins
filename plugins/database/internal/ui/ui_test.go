package ui

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	redisdrv "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/redis"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

func TestExplorerNodeIDRoundTrip(t *testing.T) {
	refs := []ExplorerNodeRef{
		{Kind: NodeKindDataSource, DataSourceID: "ds-1"},
		{Kind: NodeKindSchema, DataSourceID: "ds-1", Schema: "public"},
		{Kind: NodeKindFolder, DataSourceID: "ds-1", Schema: "public", Folder: "tables"},
		{Kind: NodeKindTable, DataSourceID: "ds-1", Schema: "public", Object: "users"},
		{Kind: NodeKindColumn, DataSourceID: "ds-1", Schema: "public", Object: "users", SubObject: "id"},
	}
	for _, want := range refs {
		got := ParseExplorerNodeID(EncodeExplorerNodeID(want))
		if got != want {
			t.Fatalf("roundtrip mismatch: got %+v, want %+v", got, want)
		}
	}
}

func TestBuildExplorerTreeAndFilterAndMybatisXMenu(t *testing.T) {
	msg := i18n.New("en")
	ds := model.DataSourceConfig{
		ID:       "ds-prod",
		Name:     "Prod DB",
		Engine:   model.EnginePostgres,
		Host:     "db.internal",
		Port:     5432,
		Database: "app",
		ColorTag: model.ColorTagProd,
		ReadOnly: true,
	}
	dsNodeID := EncodeExplorerNodeID(ExplorerNodeRef{Kind: NodeKindDataSource, DataSourceID: ds.ID})
	scNodeID := EncodeExplorerNodeID(ExplorerNodeRef{Kind: NodeKindSchema, DataSourceID: ds.ID, Schema: "public"})
	tblNodeID := EncodeExplorerNodeID(ExplorerNodeRef{Kind: NodeKindTable, DataSourceID: ds.ID, Schema: "public", Object: "users"})

	state := ExplorerState{
		DataSources: []model.DataSourceConfig{ds},
		Statuses:    map[string]DataSourceStatus{ds.ID: {Connected: true}},
		Catalogs: map[string]*model.SchemaCatalog{
			ds.ID: {
				DataSourceID: ds.ID,
				Engine:       model.EnginePostgres,
				Schemas: []model.SchemaInfo{
					{
						Name:      "public",
						IsDefault: true,
						Tables: []model.TableInfo{
							{
								Schema: "public",
								Name:   "users",
								Kind:   model.TableKindTable,
								Columns: []model.ColumnInfo{
									{Name: "id", DataType: "bigint", PrimaryKey: true},
									{Name: "email", DataType: "text"},
								},
							},
						},
					},
				},
			},
		},
		Expanded:    map[string]bool{dsNodeID: true, scNodeID: true, tblNodeID: true},
		SelectedID:  dsNodeID,
		ShowFilter:  true,
		HasMybatisX: true,
	}

	tb := BuildExplorerToolbar(state, msg)
	if len(tb) < 6 {
		t.Fatalf("expected explorer toolbar items, got %d", len(tb))
	}

	root := BuildExplorerRoot(state, msg)
	if len(root.Children) != 2 || root.Children[0].ID != ExplorerFilterNodeID || root.Children[1].Type != pluginapi.NodeTree {
		t.Fatalf("unexpected explorer root layout: %+v", root.Children)
	}
	dsItem := root.Children[1].Items[0]
	if dsItem.StatusDot != pluginapi.StatusDotReadOnly {
		t.Fatalf("expected readonly status dot, got %q", dsItem.StatusDot)
	}
	if !strings.Contains(dsItem.Badge, "PROD") || !strings.Contains(dsItem.Badge, "RO") {
		t.Fatalf("expected PROD RO badge, got %q", dsItem.Badge)
	}

	// Verify table context menu includes MybatisX action when HasMybatisX is true.
	tblItem := dsItem.Children[0].Children[0].Children[0]
	foundMybatis := false
	for _, m := range tblItem.ContextMenu {
		if m.ID == ExplorerActMybatisXGen {
			foundMybatis = true
		}
	}
	if !foundMybatis {
		t.Fatalf("expected MybatisX menu item on table node")
	}

	// Verify filter narrows to matching column/table.
	state.Filter = "email"
	filtered := BuildExplorerRoot(state, msg)
	if len(filtered.Children[1].Items) != 1 {
		t.Fatalf("expected filtered data source to remain visible")
	}
	state.Filter = "nonexistent_xyz"
	emptyFiltered := BuildExplorerRoot(state, msg)
	if len(emptyFiltered.Children[1].Items) != 0 {
		t.Fatalf("expected non-matching filter to yield 0 items")
	}
}

func TestDataSourceDialogBuildAndParse(t *testing.T) {
	msg := i18n.New("en")
	dlg := BuildDataSourceDialog(model.DataSourceConfig{
		ID:     "ds-1",
		Engine: model.EngineSQLite,
	}, []pluginapi.SSHProfileInfo{
		{ID: "bastion-1", Name: "Bastion"},
	}, true, msg)

	if dlg.ID != DialogIDDataSource {
		t.Fatalf("dialog ID = %q, want %q", dlg.ID, DialogIDDataSource)
	}
	if len(dlg.Tabs) != 3 {
		t.Fatalf("expected 3 tabs, got %d", len(dlg.Tabs))
	}
	hasKeepOpenTest := false
	for _, b := range dlg.Buttons {
		if b.ID == DialogBtnTestConn && b.KeepOpen {
			hasKeepOpenTest = true
		}
	}
	if !hasKeepOpenTest {
		t.Fatal("expected Test Connection button with KeepOpen == true")
	}

	cfg, creds, sslPass, err := ParseDataSourceDialogValues("ds-new", map[string]any{
		"name":               "App SQLite",
		"engine":             "sqlite",
		"file_path":          "/tmp/test.sqlite",
		"read_only":          true,
		"save_password":      true,
		"password":           "pw123",
		"ssl_key_passphrase": "sslpw",
		"ssh_enabled":        true,
		"ssh_mode":           "ide_profile",
		"ssh_profile_id":     "bastion-1 (Bastion)",
		"default_page_size":  float64(250),
	})
	if err != nil {
		t.Fatalf("ParseDataSourceDialogValues: %v", err)
	}
	if cfg.Engine != model.EngineSQLite || cfg.FilePath != "/tmp/test.sqlite" || !cfg.ReadOnly || cfg.DefaultPageSize != 250 {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	if cfg.SSH.ProfileID != "bastion-1" {
		t.Fatalf("expected parsed profile ID bastion-1, got %q", cfg.SSH.ProfileID)
	}
	if creds.Password != "pw123" || sslPass != "sslpw" {
		t.Fatalf("unexpected credentials")
	}
}

func TestResultGridEditingStatesAndValueInspector(t *testing.T) {
	msg := i18n.New("en")
	res := &model.QueryResult{
		Columns: []model.ColumnMeta{
			{Name: "id", DataType: "INTEGER", PrimaryKey: true, Editable: false},
			{Name: "payload", DataType: "TEXT", Editable: true},
		},
		Rows: [][]model.CellValue{
			{
				{Display: "1", RawKind: model.KindInt},
				{Display: `{"ok":true}`, RawKind: model.KindJSON},
			},
		},
		TotalRows: 1,
		EditableTable: &model.EditableTableMeta{
			Schema:     "main",
			Table:      "items",
			KeyColumns: []string{"id"},
			Columns: []model.ColumnMeta{
				{Name: "id", Editable: false},
				{Name: "payload", Editable: true},
			},
		},
	}

	state := GridState{
		TableNodeID: "tbl",
		Result:      res,
		Delta: model.GridEditDelta{
			ModifiedCells: []model.CellEdit{{RowIndex: 0, Column: "payload", Value: `{"ok":false}`}},
			InsertedRows:  []model.RowInsert{{Values: map[string]string{"payload": "new"}}},
		},
		ShowInspector:        true,
		HasSelection:         true,
		SelectedRow:          0,
		SelectedCol:          1,
		IncludeInlineToolbar: true,
	}

	dt := BuildDataTable(state, msg)
	if !dt.Editable || len(dt.Rows) != 2 {
		t.Fatalf("expected editable table with 2 rows (1 existing + 1 inserted), got editable=%v rows=%d", dt.Editable, len(dt.Rows))
	}
	if dt.Rows[0][1].State != pluginapi.TableCellStateModified {
		t.Fatalf("expected modified cell state, got %q", dt.Rows[0][1].State)
	}
	if dt.Rows[1][1].State != pluginapi.TableCellStateInserted {
		t.Fatalf("expected inserted row state, got %q", dt.Rows[1][1].State)
	}

	view := BuildGridView(state, msg)
	split := view.Children[1]
	if split.Type != pluginapi.NodeSplit || split.Second == nil {
		t.Fatalf("expected NodeSplit with Value Inspector")
	}
	codeNode := split.Second.Children[1]
	if codeNode.Language != "json" || !strings.Contains(codeNode.Value, `"ok": false`) {
		t.Fatalf("expected pretty-printed JSON in Value Inspector, got lang=%q val=%q", codeNode.Language, codeNode.Value)
	}

	// Read-only disables inline editing controls with tooltip.
	state.ReadOnly = true
	tb := BuildGridToolbar(state, msg)
	for _, item := range tb {
		if item.ID == GridActAddRow {
			if !item.Disabled || !strings.Contains(strings.ToLower(item.Tooltip), "read-only") {
				t.Fatalf("expected disabled add row with read-only tooltip, got %+v", item)
			}
		}
	}
}

func TestOutputAndExplainViewAndConsoleToolbar(t *testing.T) {
	msg := i18n.New("en")
	out := BuildOutputRoot(OutputState{
		ExplainPlan: &driver.ExplainPlan{
			Engine: model.EngineSQLite,
			Format: "text",
			Raw:    "SCAN users",
			Nodes:  []driver.ExplainNode{{ID: 1, Operation: "SCAN", Target: "users", Detail: "SCAN users"}},
		},
		Logs: []ExecutionLogEntry{{Timestamp: "12:00:00", DataSource: "Local", SQL: "SELECT 1", Summary: "1 row"}},
	}, msg)
	if out.Type != pluginapi.NodeTabs || len(out.Tabs) != 3 {
		t.Fatalf("expected 3 base output tabs, got %d", len(out.Tabs))
	}

	ctb := BuildConsoleToolbar(ConsoleToolbarState{
		DataSourceOptions: []string{"Local"},
		ActiveDataSource:  "Local",
		TxMode:            model.TxModeManual,
		InTransaction:     true,
		ReadOnly:          true,
	}, msg)
	if len(ctb) < 10 {
		t.Fatalf("expected console toolbar controls, got %d", len(ctb))
	}
}

func TestPhase3RedisExplorerEnvTagsAndURLImportDialog(t *testing.T) {
	msgEN := i18n.New("en")
	msgZH := i18n.New("zh-Hans")

	// 1. Redis Explorer namespace grouping + Load More pagination node + Read-Only menus.
	ds := model.DataSourceConfig{
		ID:       "ds-redis-prod",
		Name:     "Prod Cache",
		Engine:   model.EngineRedis,
		Host:     "redis.prod",
		Port:     6379,
		Database: "0",
		ColorTag: model.ColorTagProd,
		ReadOnly: true,
	}
	dsNodeID := EncodeExplorerNodeID(ExplorerNodeRef{Kind: NodeKindDataSource, DataSourceID: ds.ID})
	dbNodeID := EncodeExplorerNodeID(ExplorerNodeRef{Kind: NodeKindSchema, DataSourceID: ds.ID, Schema: "db0"})
	state := ExplorerState{
		DataSources: []model.DataSourceConfig{ds},
		Statuses:    map[string]DataSourceStatus{ds.ID: {Connected: true}},
		Catalogs: map[string]*model.SchemaCatalog{
			ds.ID: {
				DataSourceID: ds.ID,
				Engine:       model.EngineRedis,
				Schemas:      []model.SchemaInfo{{Name: "db0", IsDefault: true}},
			},
		},
		RedisKeyPages: map[string]*redisdrv.KeyScanPage{
			ds.ID + ":db0": {
				DB: 0,
				Keys: []redisdrv.KeyMeta{
					{Key: "user:profile:1", Type: "hash"},
					{Key: "user:profile:2", Type: "hash"},
					{Key: "ping", Type: "string"},
				},
				NextCursor: 42,
				HasMore:    true,
			},
		},
		Expanded: map[string]bool{dsNodeID: true, dbNodeID: true},
	}

	root := BuildExplorerRoot(state, msgZH)
	dsItem := root.Children[0].Items[0]
	if !strings.Contains(dsItem.Badge, "PROD 生产") || !strings.Contains(dsItem.Badge, "RO") {
		t.Fatalf("expected localized zh-Hans PROD + RO badge, got %q", dsItem.Badge)
	}
	dbItem := dsItem.Children[0]
	if dbItem.Badge != "3+" || len(dbItem.Children) != 3 { // user: folder, ping leaf, Load more keys...
		t.Fatalf("unexpected Redis DB children: badge=%q children=%+v", dbItem.Badge, dbItem.Children)
	}
	if dbItem.Children[2].ActionID != ExplorerActRedisLoadMore {
		t.Fatalf("expected Load more keys node at end, got %+v", dbItem.Children[2])
	}
	// Verify Read-Only disables Edit TTL and Delete Key on leaf key menu.
	pingLeaf := dbItem.Children[1]
	for _, m := range pingLeaf.ContextMenu {
		if (m.ID == ExplorerActRedisEditTTL || m.ID == ExplorerActRedisDeleteKey) && !m.Disabled {
			t.Fatalf("expected %s disabled on read-only Redis key", m.ID)
		}
	}

	// 2. Environment color tag badges across Console Toolbar, Grid Toolbar, and Tab Subtitle.
	if sub := FormatEnvTagSubtitle(ds, msgEN); sub != "[PROD] Prod Cache" {
		t.Fatalf("unexpected env subtitle: %q", sub)
	}
	redisToolbar := BuildConsoleToolbar(ConsoleToolbarState{
		DataSourceOptions: []string{"Prod Cache"},
		ActiveDataSource:  "Prod Cache",
		Engine:            model.EngineRedis,
		ColorTag:          model.ColorTagProd,
		SchemaOptions:     []string{"db0"},
		ActiveSchema:      "db0",
		ReadOnly:          true,
	}, msgEN)
	foundEnvBadge := false
	foundDBSelect := false
	for _, it := range redisToolbar {
		if it.ID == EnvTagBadgeID && it.Label == "PROD" && it.Danger {
			foundEnvBadge = true
		}
		if it.ID == ConsoleActSchema && it.Label == "DB" {
			foundDBSelect = true
		}
		if it.ID == ConsoleActExplain && !it.Disabled {
			t.Fatal("expected Explain disabled for Redis console")
		}
	}
	if !foundEnvBadge || !foundDBSelect {
		t.Fatalf("expected Danger PROD badge and DB selector on Redis toolbar, got %+v", redisToolbar)
	}

	gridTB := BuildGridToolbar(GridState{
		ColorTag:   model.ColorTagProd,
		IsRedisKey: true,
		InfoBadge:  "HASH · TTL: 60s · 128 B",
	}, msgEN)
	hasGridEnv, hasGridInfo, hasTTLBtn := false, false, false
	for _, it := range gridTB {
		switch it.ID {
		case EnvTagBadgeID:
			hasGridEnv = it.Danger && it.Label == "PROD"
		case "grid_info_badge":
			hasGridInfo = strings.Contains(it.Label, "TTL: 60s")
		case GridActRedisEditTTL:
			hasTTLBtn = true
		}
	}
	if !hasGridEnv || !hasGridInfo || !hasTTLBtn {
		t.Fatalf("expected env badge, info badge, and Edit TTL button on Redis grid toolbar: env=%v info=%v ttl=%v", hasGridEnv, hasGridInfo, hasTTLBtn)
	}

	// 3. Data Source dialog includes Redis engine, connection_url field, and KeepOpen Import URL button.
	dlg := BuildDataSourceDialog(model.DataSourceConfig{Engine: model.EngineRedis}, nil, true, msgEN)
	hasURLField, hasRedisOpt, hasImportBtn := false, false, false
	for _, f := range dlg.Tabs[0].Fields {
		if f.Key == "connection_url" {
			hasURLField = true
		}
		if f.Key == "engine" {
			for _, o := range f.Options {
				if o == string(model.EngineRedis) {
					hasRedisOpt = true
				}
			}
		}
	}
	for _, b := range dlg.Buttons {
		if b.ID == DialogBtnImportURL && b.KeepOpen {
			hasImportBtn = true
		}
	}
	if !hasURLField || !hasRedisOpt || !hasImportBtn {
		t.Fatalf("dialog missing Phase 3 controls: url=%v redis=%v importBtn=%v", hasURLField, hasRedisOpt, hasImportBtn)
	}
}
