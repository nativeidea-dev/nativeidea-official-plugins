package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/mysql"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/postgres"
	redisdrv "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/redis"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/sqlite"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/export"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/secrets"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/store"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/tunnel"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/ui"
)

const (
	databasePluginID      = "nativeidea.database"
	databasePluginName    = "Database"
	databasePluginVersion = "0.2.0"

	// Workbench action IDs contributed in nativeidea-plugin.yaml.
	actionNewDataSource      = "nativeidea.database.newDataSource"
	actionOpenExplorer       = "nativeidea.database.openExplorer"
	actionNewConsole         = "nativeidea.database.newConsole"
	actionExecuteStatement   = "nativeidea.database.executeStatement"
	actionExecuteAll         = "nativeidea.database.executeAll"
	actionCancelQuery        = "nativeidea.database.cancelQuery"
	actionExplainStatement   = "nativeidea.database.explainStatement"
	actionFormatSQL          = "nativeidea.database.formatSql"
	actionOpenConsoleWithSQL = "nativeidea.database.openConsoleWithSql"
	actionImportYAML         = "nativeidea.database.importYaml"
	actionExportYAML         = "nativeidea.database.exportYaml"

	// Cross-plugin action IDs owned by nativeidea.mybatisx.
	actionMybatisXGenerateFromDatabase = "nativeidea.mybatisx.generateFromDatabase"
	actionMybatisXGenerateFromDDL      = "nativeidea.mybatisx.generateFromDdl"

	statusBarID     = "nativeidea.database.status"
	gutterNamespace = "nativeidea.database.gutter"
)

type pluginSettings struct {
	DefaultPageSize       int
	QueryTimeoutSec       int
	ConfirmDestructiveSQL bool
	AutoConnectOnOpen     bool
	MaxCellPreviewBytes   int
	MaxHistoryEntries     int
	Locale                string
}

func defaultPluginSettings() pluginSettings {
	return pluginSettings{
		DefaultPageSize:       model.DefaultPageSize,
		QueryTimeoutSec:       model.DefaultTimeout,
		ConfirmDestructiveSQL: true,
		AutoConnectOnOpen:     false,
		MaxCellPreviewBytes:   driver.DefaultMaxCellBytes,
		MaxHistoryEntries:     store.DefaultMaxHistoryEntries,
		Locale:                i18n.LocaleEN,
	}
}

type activeConnection struct {
	session driver.Session
	tun     *tunnel.Tunnel
}

type activeQueryEntry struct {
	id     uint64
	cancel context.CancelFunc
}

type consoleBinding struct {
	DocumentID   string
	Path         string
	DataSourceID string
	Schema       string
	TxMode       string
	PageLimit    int
}

type tableTabState struct {
	TabID        string
	DataSourceID string
	Schema       string
	Table        string
	IsRedisKey   bool
	RedisKeyType string
	RedisKeyMeta *redisdrv.KeyMeta
	SortSpec     []driver.SortSpec
	Grid         ui.GridState
	PageOffset   int64
}

type databaseController struct {
	client   *pluginapi.Client
	initCfg  pluginapi.InitConfig
	registry *driver.Registry
	store    *store.Store
	secrets  *secrets.Manager

	rootCtx     context.Context
	rootCancel  context.CancelFunc
	lifecycleMu sync.Mutex // guards deactivated flag + wg.Add(1); never held across I/O or mu
	deactivated bool
	wg          sync.WaitGroup

	queryMu     sync.Mutex // lightweight lock solely for activeQuery cancellation tracking
	querySeq    atomic.Uint64
	activeQuery map[string]activeQueryEntry

	// mu protects all in-memory controller state.
	// INVARIANT: NEVER hold mu across any c.client.* (invoke_host) call, blocking I/O, or driver.Session call.
	mu sync.RWMutex

	active             bool
	settings           pluginSettings
	projectRoot        string
	workspaceTrusted   bool
	untrustedConfirmed bool
	hasMybatisX        bool

	dataSources []model.DataSourceConfig
	statuses    map[string]ui.DataSourceStatus
	catalogs    map[string]*model.SchemaCatalog
	redisPages  map[string]*redisdrv.KeyScanPage // keyed by dsID + ":" + dbName
	conns       map[string]*activeConnection
	activeDSID  string

	explorerExpanded map[string]bool
	explorerSelected string
	explorerFilter   string
	showFilter       bool

	outputState          ui.OutputState
	tableTabs            map[string]*tableTabState
	consoles             map[string]*consoleBinding // keyed by document ID or path
	inflightTableDetails map[string]bool            // guarded by mu; coalesces FetchIfMissing introspection
	schemaRev            atomic.Uint64
	consoleSeq           atomic.Int64
	dsSeq                atomic.Int64
	resultSeq            atomic.Int64
}

func newDatabaseController(client *pluginapi.Client, initCfg pluginapi.InitConfig) *databaseController {
	reg := driver.NewRegistry()
	reg.Register(sqlite.NewDriver())
	reg.Register(postgres.NewDriver())
	reg.Register(mysql.NewDriver())
	reg.Register(redisdrv.NewDriver())

	dataDir := strings.TrimSpace(initCfg.DataDir)
	cacheDir := strings.TrimSpace(initCfg.CacheDir)
	if dataDir == "" {
		if base, err := os.UserConfigDir(); err == nil && base != "" {
			dataDir = filepath.Join(base, "nativeidea", "plugins", databasePluginID)
		} else {
			dataDir = filepath.Join(os.TempDir(), "nativeidea-database-data")
		}
	}
	if cacheDir == "" {
		cacheDir = filepath.Join(dataDir, "cache")
	}
	st, _ := store.New(dataDir, cacheDir)

	rootCtx, rootCancel := context.WithCancel(context.Background())

	return &databaseController{
		client:               client,
		initCfg:              initCfg,
		registry:             reg,
		store:                st,
		secrets:              secrets.NewManager(client),
		rootCtx:              rootCtx,
		rootCancel:           rootCancel,
		settings:             defaultPluginSettings(),
		statuses:             make(map[string]ui.DataSourceStatus),
		catalogs:             make(map[string]*model.SchemaCatalog),
		redisPages:           make(map[string]*redisdrv.KeyScanPage),
		conns:                make(map[string]*activeConnection),
		activeQuery:          make(map[string]activeQueryEntry),
		explorerExpanded:     make(map[string]bool),
		showFilter:           true,
		tableTabs:            make(map[string]*tableTabState),
		consoles:             make(map[string]*consoleBinding),
		inflightTableDetails: make(map[string]bool),
	}
}

func (c *databaseController) goAsync(fn func(ctx context.Context)) {
	c.lifecycleMu.Lock()
	if c.deactivated || c.rootCtx.Err() != nil {
		c.lifecycleMu.Unlock()
		return
	}
	ctx := c.rootCtx
	c.wg.Add(1)
	c.lifecycleMu.Unlock()

	go func() {
		defer c.wg.Done()
		fn(ctx)
	}()
}

func (c *databaseController) isDeactivated() bool {
	c.lifecycleMu.Lock()
	d := c.deactivated
	c.lifecycleMu.Unlock()
	return d
}

func (c *databaseController) isQueryRunning(dsID string) bool {
	c.queryMu.Lock()
	_, running := c.activeQuery[dsID]
	c.queryMu.Unlock()
	return running
}

// waitAsync waits for all currently dispatched background goroutines (used in tests and deactivate).
func (c *databaseController) waitAsync() {
	c.wg.Wait()
}

func (c *databaseController) messages() i18n.Messages {
	c.mu.RLock()
	loc := c.settings.Locale
	c.mu.RUnlock()
	return i18n.New(loc)
}

func (c *databaseController) activate() error {
	c.loadSettings()

	if _, err := c.client.RegisterSettingsPage(buildSettingsPage()); err != nil {
		return err
	}

	// Query workspace trust/root and detect optional MybatisX integration.
	if ws, err := c.client.WorkspaceInfo(); err == nil {
		c.mu.Lock()
		c.projectRoot = ws.ProjectRoot
		c.workspaceTrusted = ws.Trusted
		c.mu.Unlock()
	}
	if has := c.detectMybatisX(); has {
		c.mu.Lock()
		c.hasMybatisX = true
		c.mu.Unlock()
	}

	// Load persisted data sources, cached schemas, and recent history from disk.
	c.loadPersistedState()

	// Register host-brokered nativeidea.database.v1 read-only schema provider.
	if _, err := c.client.RegisterDatabaseSchemaProvider(pluginapi.RegisterDatabaseSchemaProviderRequest{
		ID:      schemaProviderID,
		Engines: []string{string(model.EnginePostgres), string(model.EngineMySQL), string(model.EngineSQLite), string(model.EngineRedis)},
	}, c.handleSchemaProviderRequest); err != nil {
		return err
	}

	// Register workbench actions.
	if err := c.registerActions(); err != nil {
		return err
	}

	// Register Database Explorer & Database Output tool windows.
	msg := c.messages()
	expState := c.snapshotExplorerState()
	if _, err := c.client.RegisterToolWindow(pluginapi.RegisterToolWindowRequest{
		ID:         ui.ToolWindowExplorerID,
		Title:      msg.T(i18n.KeyPluginTitle),
		Slot:       pluginapi.SlotRightTop,
		Icon:       "database",
		LayoutMode: pluginapi.LayoutModeFill,
		Toolbar:    ui.BuildExplorerToolbar(expState, msg),
		Root:       ui.BuildExplorerRoot(expState, msg),
	}, c.handleExplorerEvent); err != nil {
		return err
	}

	outState := c.snapshotOutputState()
	if _, err := c.client.RegisterToolWindow(pluginapi.RegisterToolWindowRequest{
		ID:         ui.ToolWindowOutputID,
		Title:      "Database Output",
		Slot:       pluginapi.SlotBottomLeft,
		Icon:       "database",
		LayoutMode: pluginapi.LayoutModeFill,
		Root:       ui.BuildOutputRoot(outState, msg),
	}, c.handleOutputEvent); err != nil {
		return err
	}

	// Register status bar item.
	if _, err := c.client.SetStatusBarItem(c.buildStatusBarItem()); err != nil {
		return err
	}

	// Attach SQL & Redis editor toolbars to .sql / .redis buffers & consoles.
	if _, err := c.client.SetEditorToolbar(pluginapi.SetEditorToolbarRequest{
		ID:         ui.EditorToolbarSQLID,
		LanguageID: "sql",
		Items:      c.buildSQLToolbarItems(""),
	}, c.handleConsoleToolbarEvent); err != nil {
		return err
	}
	if _, err := c.client.SetEditorToolbar(pluginapi.SetEditorToolbarRequest{
		ID:         ui.EditorToolbarRedisID,
		LanguageID: "redis",
		Items:      c.buildSQLToolbarItems(""),
	}, c.handleConsoleToolbarEvent); err != nil {
		return err
	}

	// Register schema-aware SQL language providers.
	if err := c.registerLanguageProviders(); err != nil {
		return err
	}

	// Subscribe to workspace & document lifecycle events.
	if _, err := c.client.SubscribeWorkspaceEvents(pluginapi.SubscribeWorkspaceEventsRequest{
		Events: []string{
			pluginapi.WorkspaceEventProjectOpened,
			pluginapi.WorkspaceEventProjectClosed,
			pluginapi.WorkspaceEventDocumentOpened,
			pluginapi.WorkspaceEventDocumentChanged,
			pluginapi.WorkspaceEventDocumentSaved,
			pluginapi.WorkspaceEventDocumentClosed,
			pluginapi.WorkspaceEventActiveChanged,
		},
		ChangeDebounceMs: 250,
	}, c.handleWorkspaceEvent); err != nil {
		return err
	}

	c.mu.Lock()
	c.active = true
	autoConnect := c.settings.AutoConnectOnOpen
	trusted := c.workspaceTrusted
	firstDS := c.activeDSID
	c.mu.Unlock()

	// Restricted Mode guard: never auto-connect when WorkspaceInfo.Trusted == false.
	if autoConnect && trusted && firstDS != "" {
		c.goAsync(func(ctx context.Context) {
			c.introspectDataSource(ctx, firstDS, false)
		})
	}

	return nil
}

func (c *databaseController) deactivate() {
	c.lifecycleMu.Lock()
	if c.deactivated {
		c.lifecycleMu.Unlock()
		return
	}
	c.deactivated = true
	cancelRoot := c.rootCancel
	c.lifecycleMu.Unlock()

	// Cancel root context and all active queries BEFORE acquiring c.mu.Lock()
	// so Go's write-preferring RWMutex can never deadlock against in-flight goroutines.
	if cancelRoot != nil {
		cancelRoot()
	}

	c.queryMu.Lock()
	queryCancels := make([]context.CancelFunc, 0, len(c.activeQuery))
	for _, entry := range c.activeQuery {
		if entry.cancel != nil {
			queryCancels = append(queryCancels, entry.cancel)
		}
	}
	clear(c.activeQuery)
	c.queryMu.Unlock()

	for _, fn := range queryCancels {
		fn()
	}

	// Wait for all in-flight background goroutines while c.mu is NOT write-locked.
	c.wg.Wait()

	c.mu.Lock()
	c.active = false
	conns := make([]*activeConnection, 0, len(c.conns))
	for _, ac := range c.conns {
		conns = append(conns, ac)
	}
	clear(c.conns)
	tabIDs := make([]string, 0, len(c.tableTabs))
	for id := range c.tableTabs {
		tabIDs = append(tabIDs, id)
	}
	clear(c.tableTabs)
	clear(c.statuses)
	clear(c.inflightTableDetails)
	c.mu.Unlock()

	for _, ac := range conns {
		if ac.session != nil {
			_ = ac.session.Close()
		}
		if ac.tun != nil {
			_ = ac.tun.Close()
		}
	}
	if c.client != nil {
		for _, id := range tabIDs {
			_ = c.client.CloseEditorTab(id)
		}
	}
	if c.secrets != nil {
		c.secrets.ClearAllSessions()
	}
}

func (c *databaseController) registerActions() error {
	actions := []struct {
		req     pluginapi.RegisterActionRequest
		handler func(pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error)
	}{
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionNewDataSource,
				Title:       "Database: New Data Source...",
				Menu:        "Tools",
				Keywords:    []string{"database", "datasource", "connection", "postgres", "mysql", "sqlite", "redis"},
				Description: "Configure a new PostgreSQL, MySQL/MariaDB, SQLite, or Redis data source",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				c.openDataSourceDialog("")
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionOpenExplorer,
				Title:       "Database: Open Database Explorer",
				Menu:        "View",
				Keywords:    []string{"database", "explorer", "tables", "schema"},
				Description: "Show and focus the Database Explorer tool window",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				_ = c.client.ShowToolWindow(ui.ToolWindowExplorerID, true)
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionNewConsole,
				Title:       "Database: New Query Console",
				Menu:        "Tools",
				Keywords:    []string{"database", "sql", "console", "query"},
				Description: "Open a persistent SQL Query Console for the active data source",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				dsID := c.resolveDefaultDataSourceID()
				if dsID == "" {
					c.openDataSourceDialog("")
					return pluginapi.ActionInvokeResult{OK: true, Message: "no data source configured"}, nil
				}
				if err := c.openQueryConsole(dsID, ""); err != nil {
					return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, nil
				}
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionExecuteStatement,
				Title:       "Database: Execute SQL Statement",
				Menu:        "Run",
				Shortcut:    "ctrl+enter",
				EditorOnly:  true,
				Keywords:    []string{"database", "sql", "run", "execute", "query"},
				Description: "Execute the selected SQL or statement at the editor caret",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				c.triggerExecuteActiveEditor(false, false)
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionExecuteAll,
				Title:       "Database: Execute All SQL Statements",
				Menu:        "Run",
				Shortcut:    "ctrl+shift+enter",
				EditorOnly:  true,
				Keywords:    []string{"database", "sql", "run", "script"},
				Description: "Execute all SQL statements in the current editor buffer",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				c.triggerExecuteActiveEditor(true, false)
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionCancelQuery,
				Title:       "Database: Cancel Running Query",
				Menu:        "Run",
				Keywords:    []string{"database", "sql", "stop", "cancel"},
				Description: "Cancel the currently executing SQL query",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				c.cancelRunningQuery(c.resolveDefaultDataSourceID())
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionExplainStatement,
				Title:       "Database: Explain SQL Statement",
				Menu:        "Run",
				EditorOnly:  true,
				Keywords:    []string{"database", "sql", "explain", "plan"},
				Description: "Display the execution plan for the SQL statement at the caret",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				c.triggerExecuteActiveEditor(false, true)
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionFormatSQL,
				Title:       "Database: Format SQL",
				Menu:        "Code",
				EditorOnly:  true,
				Keywords:    []string{"database", "sql", "format"},
				Description: "Format SQL statements in the active editor",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				c.formatActiveEditor()
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionOpenConsoleWithSQL,
				Title:       "Database: Open Query Console with SQL",
				Menu:        "Tools",
				Keywords:    []string{"database", "sql", "console", "mybatisx"},
				Description: "Open a Query Console prefilled with SQL text",
			},
			handler: c.handleOpenConsoleWithSQL,
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionImportYAML,
				Title:       "Database: Import Data Sources from YAML...",
				Menu:        "Tools",
				Keywords:    []string{"database", "import", "yaml"},
				Description: "Import credential-free data source definitions from YAML",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				c.triggerImportYAML()
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionExportYAML,
				Title:       "Database: Export Data Sources to YAML...",
				Menu:        "Tools",
				Keywords:    []string{"database", "export", "yaml"},
				Description: "Export credential-free data source definitions to YAML",
			},
			handler: func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
				c.triggerExportYAML()
				return pluginapi.ActionInvokeResult{OK: true}, nil
			},
		},
	}

	for _, a := range actions {
		if _, err := c.client.RegisterAction(a.req, a.handler); err != nil {
			return err
		}
	}
	return nil
}

func (c *databaseController) loadSettings() {
	s := defaultPluginSettings()
	if c.client != nil {
		if r, err := c.client.GetSetting("default_page_size"); err == nil && r.Found {
			if n := anyToInt(r.Value); n >= 10 && n <= model.MaxPageSize {
				s.DefaultPageSize = n
			}
		}
		if r, err := c.client.GetSetting("query_timeout_sec"); err == nil && r.Found {
			if n := anyToInt(r.Value); n >= 1 && n <= 3600 {
				s.QueryTimeoutSec = n
			}
		}
		if r, err := c.client.GetSetting("confirm_destructive_sql"); err == nil && r.Found {
			if b, ok := r.Value.(bool); ok {
				s.ConfirmDestructiveSQL = b
			}
		}
		if r, err := c.client.GetSetting("auto_connect_on_open"); err == nil && r.Found {
			if b, ok := r.Value.(bool); ok {
				s.AutoConnectOnOpen = b
			}
		}
		if r, err := c.client.GetSetting("max_cell_preview_bytes"); err == nil && r.Found {
			if n := anyToInt(r.Value); n >= 1024 && n <= 1048576 {
				s.MaxCellPreviewBytes = n
			}
		}
		if r, err := c.client.GetSetting("max_history_entries"); err == nil && r.Found {
			if n := anyToInt(r.Value); n >= 50 && n <= 50000 {
				s.MaxHistoryEntries = n
			}
		}
		if r, err := c.client.GetSetting("locale"); err == nil && r.Found {
			if loc, ok := r.Value.(string); ok && loc != "" {
				s.Locale = loc
			}
		}
	}

	if c.store != nil {
		c.store.SetMaxHistoryEntries(s.MaxHistoryEntries)
	}
	c.mu.Lock()
	c.settings = s
	c.mu.Unlock()
}

func (c *databaseController) loadPersistedState() {
	if c.store == nil {
		return
	}
	list, err := c.store.LoadDataSources()
	if err == nil {
		catalogs := make(map[string]*model.SchemaCatalog, len(list))
		for _, ds := range list {
			if cat, cerr := c.store.LoadSchemaCache(ds.ID); cerr == nil && cat != nil {
				catalogs[ds.ID] = cat
			}
		}
		c.mu.Lock()
		c.dataSources = list
		c.catalogs = catalogs
		if c.activeDSID == "" && len(list) > 0 {
			c.activeDSID = list[0].ID
		}
		c.mu.Unlock()
	}

	if hist, err := c.store.LoadHistory("", 100); err == nil {
		c.mu.Lock()
		c.outputState.History = hist
		c.mu.Unlock()
	}
}

func buildSettingsPage() pluginapi.RegisterSettingsPageRequest {
	return pluginapi.RegisterSettingsPageRequest{
		ID:          "database",
		Title:       "Tools › Database",
		Description: "Configure default query pagination, timeouts, safety prompts, cell preview limits, history retention, and language.",
		Fields: []pluginapi.SettingsField{
			{
				Key:         "default_page_size",
				Type:        pluginapi.FieldNumber,
				Label:       "Default Page Size",
				Description: "Maximum rows fetched per page in Query Consoles and Table Data Editors.",
				Default:     500,
				Min:         10,
				Max:         10000,
				Step:        50,
			},
			{
				Key:         "query_timeout_sec",
				Type:        pluginapi.FieldNumber,
				Label:       "Default Query Timeout (seconds)",
				Description: "Default execution timeout applied to data sources without an explicit override.",
				Default:     30,
				Min:         1,
				Max:         3600,
				Step:        5,
			},
			{
				Key:         "confirm_destructive_sql",
				Type:        pluginapi.FieldBool,
				Label:       "Confirm Destructive SQL Statements",
				Description: "Require explicit confirmation before executing DROP, TRUNCATE, ALTER, or UPDATE/DELETE without WHERE.",
				Default:     true,
			},
			{
				Key:         "auto_connect_on_open",
				Type:        pluginapi.FieldBool,
				Label:       "Auto-Connect on Trusted Project Open",
				Description: "Automatically connect to the default project data source in trusted workspaces (always disabled in Restricted Mode).",
				Default:     false,
			},
			{
				Key:         "max_cell_preview_bytes",
				Type:        pluginapi.FieldNumber,
				Label:       "Max Inline Cell Preview Bytes",
				Description: "Upper byte limit for inline cell values shown in data grids before truncation.",
				Default:     65536,
				Min:         1024,
				Max:         1048576,
				Step:        1024,
			},
			{
				Key:         "max_history_entries",
				Type:        pluginapi.FieldNumber,
				Label:       "Max Query History Entries",
				Description: "Maximum number of executed SQL statements retained in local query history.",
				Default:     2000,
				Min:         50,
				Max:         50000,
				Step:        100,
			},
			{
				Key:         "locale",
				Type:        pluginapi.FieldSelect,
				Label:       "Message Language",
				Description: "Language used for Database tool windows, dialogs, and notifications.",
				Default:     "en",
				Options:     []string{"en", "zh-Hans"},
			},
		},
	}
}

func (c *databaseController) snapshotExplorerState() ui.ExplorerState {
	c.mu.RLock()
	defer c.mu.RUnlock()

	dsCopy := make([]model.DataSourceConfig, len(c.dataSources))
	copy(dsCopy, c.dataSources)

	statuses := make(map[string]ui.DataSourceStatus, len(c.statuses))
	for k, v := range c.statuses {
		statuses[k] = v
	}
	catalogs := make(map[string]*model.SchemaCatalog, len(c.catalogs))
	for k, v := range c.catalogs {
		catalogs[k] = v
	}
	redisPages := make(map[string]*redisdrv.KeyScanPage, len(c.redisPages))
	for k, v := range c.redisPages {
		if v != nil {
			cp := *v
			cp.Keys = append([]redisdrv.KeyMeta(nil), v.Keys...)
			redisPages[k] = &cp
		}
	}
	expanded := make(map[string]bool, len(c.explorerExpanded))
	for k, v := range c.explorerExpanded {
		expanded[k] = v
	}

	return ui.ExplorerState{
		DataSources:   dsCopy,
		Statuses:      statuses,
		Catalogs:      catalogs,
		RedisKeyPages: redisPages,
		Expanded:      expanded,
		SelectedID:    c.explorerSelected,
		Filter:        c.explorerFilter,
		ShowFilter:    c.showFilter,
		HasMybatisX:   c.hasMybatisX,
	}
}

func (c *databaseController) snapshotOutputState() ui.OutputState {
	c.mu.RLock()
	defer c.mu.RUnlock()

	tabs := make([]ui.OutputResultTab, len(c.outputState.ResultTabs))
	copy(tabs, c.outputState.ResultTabs)
	logs := make([]ui.ExecutionLogEntry, len(c.outputState.Logs))
	copy(logs, c.outputState.Logs)
	hist := make([]model.HistoryEntry, len(c.outputState.History))
	copy(hist, c.outputState.History)

	return ui.OutputState{
		ActiveTab:   c.outputState.ActiveTab,
		ResultTabs:  tabs,
		Logs:        logs,
		ExplainPlan: c.outputState.ExplainPlan,
		History:     hist,
	}
}

func (c *databaseController) refreshExplorer() {
	if c.client == nil {
		return
	}
	msg := c.messages()
	state := c.snapshotExplorerState()
	_ = c.client.UpdateToolWindow(pluginapi.UpdateToolWindowRequest{
		ID:            ui.ToolWindowExplorerID,
		LayoutMode:    pluginapi.LayoutModeFill,
		Toolbar:       ui.BuildExplorerToolbar(state, msg),
		UpdateToolbar: true,
		Root:          ui.BuildExplorerRoot(state, msg),
	})
}

func (c *databaseController) refreshOutput() {
	if c.client == nil {
		return
	}
	msg := c.messages()
	state := c.snapshotOutputState()
	_ = c.client.UpdateToolWindow(pluginapi.UpdateToolWindowRequest{
		ID:         ui.ToolWindowOutputID,
		LayoutMode: pluginapi.LayoutModeFill,
		Root:       ui.BuildOutputRoot(state, msg),
	})
}

func (c *databaseController) buildStatusBarItem() pluginapi.SetStatusBarItemRequest {
	c.mu.RLock()
	activeID := c.activeDSID
	var ds *model.DataSourceConfig
	for i := range c.dataSources {
		if c.dataSources[i].ID == activeID {
			cp := c.dataSources[i]
			ds = &cp
			break
		}
	}
	st := c.statuses[activeID]
	c.mu.RUnlock()
	running := activeID != "" && c.isQueryRunning(activeID)

	if ds == nil {
		return pluginapi.SetStatusBarItemRequest{
			ID:       statusBarID,
			Text:     "DB: Disconnected",
			Tooltip:  "Click to open Database Explorer",
			ActionID: actionOpenExplorer,
		}
	}

	stateLabel := "Idle"
	switch {
	case running:
		stateLabel = "Running..."
	case st.ErrorText != "":
		stateLabel = "Error"
	case st.Connected && ds.ReadOnly:
		stateLabel = "RO"
	case st.Connected:
		stateLabel = "Connected"
	}

	msg := c.messages()
	prefix := ""
	if envLabel := ui.EnvTagLabel(ds.ColorTag, msg); envLabel != "" {
		prefix = "[" + envLabel + "] "
	}

	return pluginapi.SetStatusBarItemRequest{
		ID:       statusBarID,
		Text:     fmt.Sprintf("DB: %s%s (%s)", prefix, ds.Name, stateLabel),
		Tooltip:  fmt.Sprintf("%s%s [%s] — %s", prefix, ds.Name, ds.Engine.DisplayName(), stateLabel),
		ActionID: actionOpenExplorer,
	}
}

func (c *databaseController) refreshStatusBar() {
	if c.client == nil {
		return
	}
	_, _ = c.client.SetStatusBarItem(c.buildStatusBarItem())
}

func (c *databaseController) getDataSource(id string) (model.DataSourceConfig, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, ds := range c.dataSources {
		if ds.ID == id {
			return ds, true
		}
	}
	return model.DataSourceConfig{}, false
}

func (c *databaseController) resolveDefaultDataSourceID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.activeDSID != "" {
		return c.activeDSID
	}
	if ref := ui.ParseExplorerNodeID(c.explorerSelected); ref.DataSourceID != "" {
		return ref.DataSourceID
	}
	if len(c.dataSources) > 0 {
		return c.dataSources[0].ID
	}
	return ""
}

// ensureSession returns an active driver.Session for dsID, opening an SSH tunnel (if configured)
// and database connection lazily. NEVER called while holding c.mu.
func (c *databaseController) ensureSession(ctx context.Context, dsID string) (driver.Session, model.DataSourceConfig, error) {
	ds, ok := c.getDataSource(dsID)
	if !ok {
		return nil, model.DataSourceConfig{}, fmt.Errorf("data source %q not found", dsID)
	}

	c.mu.RLock()
	if ac, exists := c.conns[dsID]; exists && ac.session != nil {
		sess := ac.session
		c.mu.RUnlock()
		return sess, ds, nil
	}
	c.mu.RUnlock()

	creds, err := c.secrets.LoadCredentials(dsID, ds.SavePassword)
	if err != nil {
		return nil, ds, fmt.Errorf("load credentials: %w", err)
	}

	var tun *tunnel.Tunnel
	var dialFn driver.DialFunc
	if ds.SSH.Enabled {
		tun, err = tunnel.Open(ctx, tunnel.OpenOptions{
			Client:      c.client,
			Config:      ds.SSH,
			Credentials: creds,
			RemoteHost:  ds.Host,
			RemotePort:  ds.Port,
		})
		if err != nil {
			c.setDataSourceError(dsID, err)
			return nil, ds, err
		}
		dialFn = tun.DialContext()
	}

	sess, err := c.registry.Open(ctx, driver.ConnectOptions{
		Config:      ds,
		Credentials: creds,
		DialContext: dialFn,
	})
	if err != nil {
		if tun != nil {
			_ = tun.Close()
		}
		c.setDataSourceError(dsID, err)
		return nil, ds, err
	}

	// Store connection (if another goroutine won the race or controller deactivated, close ours cleanly).
	var discardSess driver.Session
	var discardTun *tunnel.Tunnel
	var storedNew bool
	deact := c.isDeactivated()
	c.mu.Lock()
	if deact {
		discardSess = sess
		discardTun = tun
	} else if existing, exists := c.conns[dsID]; exists && existing.session != nil {
		discardSess = sess
		discardTun = tun
		sess = existing.session
	} else {
		c.conns[dsID] = &activeConnection{session: sess, tun: tun}
		c.statuses[dsID] = ui.DataSourceStatus{Connected: true}
		storedNew = true
		if c.activeDSID == "" {
			c.activeDSID = dsID
		}
	}
	c.mu.Unlock()

	if discardSess != nil {
		_ = discardSess.Close()
	}
	if discardTun != nil {
		_ = discardTun.Close()
	}
	if deact || c.isDeactivated() {
		return nil, ds, context.Canceled
	}

	c.refreshExplorer()
	c.refreshStatusBar()
	c.refreshSQLToolbar("")
	if storedNew {
		c.emitSchemaChange(pluginapi.DatabaseEventDataSourceConnected, dsID, "", "")
	}
	return sess, ds, nil
}

func (c *databaseController) setDataSourceError(dsID string, err error) {
	c.mu.Lock()
	c.statuses[dsID] = ui.DataSourceStatus{Connected: false, ErrorText: err.Error()}
	c.mu.Unlock()
	c.refreshExplorer()
	c.refreshStatusBar()
}

// detachConnection synchronously removes the active connection for dsID from controller state
// and cancels any in-flight query without touching session secrets. The caller is responsible
// for closing the returned *activeConnection (typically asynchronously).
func (c *databaseController) detachConnection(dsID string) *activeConnection {
	c.cancelRunningQuerySilent(dsID)

	c.mu.Lock()
	ac := c.conns[dsID]
	delete(c.conns, dsID)
	delete(c.statuses, dsID)
	c.mu.Unlock()
	return ac
}

func closeActiveConnection(ac *activeConnection) {
	if ac == nil {
		return
	}
	if ac.session != nil {
		_ = ac.session.Close()
	}
	if ac.tun != nil {
		_ = ac.tun.Close()
	}
}

func (c *databaseController) disconnectDataSource(dsID string) {
	ac := c.detachConnection(dsID)
	closeActiveConnection(ac)
	c.secrets.ClearSession(dsID)
	c.refreshExplorer()
	c.refreshStatusBar()
	c.refreshSQLToolbar("")
	c.emitSchemaChange(pluginapi.DatabaseEventDataSourceDisconnected, dsID, "", "")
}

func (c *databaseController) introspectDataSource(ctx context.Context, dsID string, forceRefresh bool) {
	if !forceRefresh {
		c.mu.RLock()
		_, hasCat := c.catalogs[dsID]
		st := c.statuses[dsID]
		c.mu.RUnlock()
		if hasCat && st.Connected {
			return
		}
	}

	sess, ds, err := c.ensureSession(ctx, dsID)
	if err != nil {
		c.showErrorBalloon(c.messages().T(i18n.KeyErrConnectionFailed, ds.Name, err.Error()))
		return
	}

	schemas, err := sess.IntrospectSchemas(ctx)
	if err != nil {
		c.setDataSourceError(dsID, err)
		c.showErrorBalloon(err.Error())
		return
	}

	newRedisPages := make(map[string]*redisdrv.KeyScanPage)
	if rs, isRedis := sess.(*redisdrv.Session); isRedis {
		for i := range schemas {
			dbIdx, perr := redisdrv.ParseDBIndex(schemas[i].Name)
			if perr != nil {
				continue
			}
			// Scan the first bounded page for the default DB and up to 4 discovered DBs.
			if schemas[i].IsDefault || i < 4 {
				page, serr := rs.ScanKeys(ctx, dbIdx, "*", 0, redisdrv.DefaultScanLimit)
				if serr == nil && page != nil {
					newRedisPages[dsID+":"+schemas[i].Name] = page
					tables := make([]model.TableInfo, 0, len(page.Keys))
					for _, km := range page.Keys {
						tables = append(tables, model.TableInfo{
							Schema:  schemas[i].Name,
							Name:    km.Key,
							Kind:    model.TableKindTable,
							Comment: km.Type,
						})
					}
					schemas[i].Tables = tables
				}
			}
		}
	} else {
		for i := range schemas {
			tables, terr := sess.IntrospectTables(ctx, schemas[i].Name)
			if terr == nil {
				schemas[i].Tables = tables
			}
		}
	}

	catalog := &model.SchemaCatalog{
		DataSourceID: dsID,
		Engine:       ds.Engine,
		Schemas:      schemas,
		UpdatedAt:    time.Now().UTC(),
	}
	if c.store != nil {
		_ = c.store.SaveSchemaCache(*catalog)
	}

	c.mu.Lock()
	c.catalogs[dsID] = catalog
	if ds.Engine == model.EngineRedis {
		for k := range c.redisPages {
			if strings.HasPrefix(k, dsID+":") {
				delete(c.redisPages, k)
			}
		}
		for k, p := range newRedisPages {
			c.redisPages[k] = p
		}
	}
	c.statuses[dsID] = ui.DataSourceStatus{Connected: true}
	dsNodeID := ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{Kind: ui.NodeKindDataSource, DataSourceID: dsID})
	c.explorerExpanded[dsNodeID] = true
	for _, sc := range schemas {
		if sc.IsDefault {
			scNodeID := ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{Kind: ui.NodeKindSchema, DataSourceID: dsID, Schema: sc.Name})
			c.explorerExpanded[scNodeID] = true
			if ds.Engine != model.EngineRedis {
				tblFolder := ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{Kind: ui.NodeKindFolder, DataSourceID: dsID, Schema: sc.Name, Folder: "tables"})
				c.explorerExpanded[tblFolder] = true
			}
		}
	}
	c.mu.Unlock()

	c.refreshExplorer()
	c.refreshSQLToolbar("")
	c.emitSchemaChange(pluginapi.DatabaseEventSchemaUpdated, dsID, "", "")
}

func (c *databaseController) loadMoreRedisKeys(ctx context.Context, dsID, dbName string, reset bool) {
	sess, _, err := c.ensureSession(ctx, dsID)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	rs, ok := sess.(*redisdrv.Session)
	if !ok {
		return
	}
	dbIdx, err := redisdrv.ParseDBIndex(dbName)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}

	pageKey := dsID + ":" + dbName
	var cursor uint64
	var existing []redisdrv.KeyMeta
	if !reset {
		c.mu.RLock()
		if prev := c.redisPages[pageKey]; prev != nil {
			cursor = prev.NextCursor
			existing = append([]redisdrv.KeyMeta(nil), prev.Keys...)
		}
		c.mu.RUnlock()
	}

	nextPage, err := rs.ScanKeys(ctx, dbIdx, "*", cursor, redisdrv.DefaultScanLimit)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}

	// Merge without duplicates.
	seen := make(map[string]struct{}, len(existing)+len(nextPage.Keys))
	merged := make([]redisdrv.KeyMeta, 0, len(existing)+len(nextPage.Keys))
	for _, km := range existing {
		seen[km.Key] = struct{}{}
		merged = append(merged, km)
	}
	for _, km := range nextPage.Keys {
		if _, dup := seen[km.Key]; dup {
			continue
		}
		seen[km.Key] = struct{}{}
		merged = append(merged, km)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].Key < merged[j].Key })

	c.mu.Lock()
	c.redisPages[pageKey] = &redisdrv.KeyScanPage{
		DB:         dbIdx,
		Pattern:    nextPage.Pattern,
		Keys:       merged,
		NextCursor: nextPage.NextCursor,
		HasMore:    nextPage.HasMore,
	}
	c.mu.Unlock()

	c.refreshExplorer()
}

func (c *databaseController) introspectTableDetails(ctx context.Context, dsID, schema, table string) {
	sess, _, err := c.ensureSession(ctx, dsID)
	if err != nil {
		return
	}
	details, err := sess.IntrospectTableDetails(ctx, schema, table)
	if err != nil || details == nil {
		return
	}
	c.storeIntrospectedTableDetails(dsID, schema, table, details)
}

func (c *databaseController) handleExplorerEvent(ev pluginapi.ViewEvent) error {
	switch ev.EventType {
	case pluginapi.ViewEventChange:
		if ev.NodeID == ui.ExplorerFilterNodeID {
			c.mu.Lock()
			c.explorerFilter = ev.Value
			c.mu.Unlock()
			c.refreshExplorer()
		}
		return nil

	case pluginapi.ViewEventToolbar, pluginapi.ViewEventClick:
		act := ev.ActionID
		if act == "" {
			act = ev.NodeID
		}
		c.handleExplorerAction(act, c.selectedExplorerRef())
		return nil

	case pluginapi.ViewEventSelect:
		if ev.ItemID != "" {
			ref := ui.ParseExplorerNodeID(ev.ItemID)
			var activeChanged string
			c.mu.Lock()
			c.explorerSelected = ev.ItemID
			if ref.DataSourceID != "" && ref.DataSourceID != c.activeDSID {
				c.activeDSID = ref.DataSourceID
				activeChanged = ref.DataSourceID
			}
			c.mu.Unlock()
			c.refreshExplorer()
			c.refreshStatusBar()
			if activeChanged != "" {
				c.emitSchemaChange(pluginapi.DatabaseEventActiveDataSourceChanged, activeChanged, "", "")
			}
		}
		return nil

	case pluginapi.ViewEventExpand:
		if ev.ItemID != "" {
			c.mu.Lock()
			c.explorerExpanded[ev.ItemID] = true
			c.mu.Unlock()
			ref := ui.ParseExplorerNodeID(ev.ItemID)
			switch ref.Kind {
			case ui.NodeKindDataSource:
				c.runWithTrustCheck(ref.DataSourceID, func() {
					c.goAsync(func(ctx context.Context) {
						c.introspectDataSource(ctx, ref.DataSourceID, false)
					})
				})
			case ui.NodeKindSchema:
				if ds, ok := c.getDataSource(ref.DataSourceID); ok && ds.Engine == model.EngineRedis {
					pageKey := ref.DataSourceID + ":" + ref.Schema
					c.mu.RLock()
					_, loaded := c.redisPages[pageKey]
					c.mu.RUnlock()
					if !loaded {
						c.runWithTrustCheck(ref.DataSourceID, func() {
							c.goAsync(func(ctx context.Context) {
								c.loadMoreRedisKeys(ctx, ref.DataSourceID, ref.Schema, true)
							})
						})
					}
				}
			case ui.NodeKindTable, ui.NodeKindView:
				c.runWithTrustCheck(ref.DataSourceID, func() {
					c.goAsync(func(ctx context.Context) {
						c.introspectTableDetails(ctx, ref.DataSourceID, ref.Schema, ref.Object)
					})
				})
			}
			c.refreshExplorer()
		}
		return nil

	case pluginapi.ViewEventCollapse:
		if ev.ItemID != "" {
			c.mu.Lock()
			c.explorerExpanded[ev.ItemID] = false
			c.mu.Unlock()
			c.refreshExplorer()
		}
		return nil

	case pluginapi.ViewEventActivate:
		ref := ui.ParseExplorerNodeID(ev.ItemID)
		switch ref.Kind {
		case ui.NodeKindTable, ui.NodeKindView, ui.NodeKindRedisKey:
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.openTableEditorTab(ref.DataSourceID, ref.Schema, ref.Object)
			})
		case ui.NodeKindRedisLoadMore:
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.goAsync(func(ctx context.Context) {
					c.loadMoreRedisKeys(ctx, ref.DataSourceID, ref.Schema, false)
				})
			})
		case ui.NodeKindDataSource:
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.goAsync(func(ctx context.Context) {
					c.introspectDataSource(ctx, ref.DataSourceID, false)
				})
			})
		}
		return nil

	case pluginapi.ViewEventContextMenu:
		ref := ui.ParseExplorerNodeID(ev.ItemID)
		c.handleExplorerAction(ev.MenuItemID, ref)
		return nil
	}
	return nil
}

func (c *databaseController) selectedExplorerRef() ui.ExplorerNodeRef {
	c.mu.RLock()
	sel := c.explorerSelected
	active := c.activeDSID
	c.mu.RUnlock()
	ref := ui.ParseExplorerNodeID(sel)
	if ref.DataSourceID == "" && active != "" {
		ref.Kind = ui.NodeKindDataSource
		ref.DataSourceID = active
	}
	return ref
}

func (c *databaseController) handleExplorerAction(act string, ref ui.ExplorerNodeRef) {
	switch act {
	case ui.ExplorerActNewDataSource:
		c.openDataSourceDialog("")

	case ui.ExplorerActToggleFilter:
		c.mu.Lock()
		c.showFilter = !c.showFilter
		if !c.showFilter {
			c.explorerFilter = ""
		}
		c.mu.Unlock()
		c.refreshExplorer()

	case ui.ExplorerActRefresh:
		dsID := ref.DataSourceID
		if dsID == "" {
			dsID = c.resolveDefaultDataSourceID()
		}
		if dsID != "" {
			c.runWithTrustCheck(dsID, func() {
				c.goAsync(func(ctx context.Context) {
					c.introspectDataSource(ctx, dsID, true)
				})
			})
		}

	case ui.ExplorerActNewConsole:
		dsID := ref.DataSourceID
		if dsID == "" {
			dsID = c.resolveDefaultDataSourceID()
		}
		if dsID != "" {
			_ = c.openQueryConsole(dsID, "")
		}

	case ui.ExplorerActProperties:
		if ref.DataSourceID != "" {
			c.openDataSourceDialog(ref.DataSourceID)
		}

	case ui.ExplorerActDisconnect:
		if ref.DataSourceID != "" {
			c.goAsync(func(_ context.Context) {
				c.disconnectDataSource(ref.DataSourceID)
			})
		}

	case ui.ExplorerActDelete:
		if ref.DataSourceID != "" {
			c.confirmDeleteDataSource(ref.DataSourceID)
		}

	case ui.ExplorerActViewData:
		if ref.DataSourceID != "" && ref.Object != "" {
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.openTableEditorTab(ref.DataSourceID, ref.Schema, ref.Object)
			})
		}

	case ui.ExplorerActViewDDL:
		if ref.DataSourceID != "" && ref.Object != "" {
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.goAsync(func(ctx context.Context) {
					c.openTableDDL(ctx, ref.DataSourceID, ref.Schema, ref.Object)
				})
			})
		}

	case ui.ExplorerActCopyQualified:
		if ds, ok := c.getDataSource(ref.DataSourceID); ok && ref.Object != "" {
			if ds.Engine == model.EngineRedis {
				_ = c.client.WriteClipboard(ref.Object)
			} else {
				qualified := ds.Engine.QuoteTable(ref.Schema, ref.Object)
				_ = c.client.WriteClipboard(qualified)
			}
		}

	case ui.ExplorerActRedisInspectKey:
		if ref.DataSourceID != "" && ref.Object != "" {
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.openTableEditorTab(ref.DataSourceID, ref.Schema, ref.Object)
			})
		}

	case ui.ExplorerActRedisEditTTL:
		if ref.DataSourceID != "" && ref.Object != "" {
			c.openRedisTTLDialog(ref.DataSourceID, ref.Schema, ref.Object)
		}

	case ui.ExplorerActRedisDeleteKey:
		if ref.DataSourceID != "" && ref.Object != "" {
			c.confirmDeleteRedisKey(ref.DataSourceID, ref.Schema, ref.Object)
		}

	case ui.ExplorerActRedisLoadMore:
		if ref.DataSourceID != "" && ref.Schema != "" {
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.goAsync(func(ctx context.Context) {
					c.loadMoreRedisKeys(ctx, ref.DataSourceID, ref.Schema, false)
				})
			})
		}

	case ui.ExplorerActExportTable:
		if ref.DataSourceID != "" && ref.Object != "" {
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.triggerExportTable(ref.DataSourceID, ref.Schema, ref.Object, export.FormatCSV)
			})
		}

	case ui.ExplorerActMybatisXGen:
		if ref.DataSourceID != "" && ref.Object != "" {
			c.runWithTrustCheck(ref.DataSourceID, func() {
				c.goAsync(func(ctx context.Context) {
					c.triggerMybatisXGenerateFromTable(ctx, ref.DataSourceID, ref.Schema, ref.Object)
				})
			})
		}
	}
}

func (c *databaseController) openTableDDL(ctx context.Context, dsID, schema, table string) {
	sess, ds, err := c.ensureSession(ctx, dsID)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	ddl, err := sess.TableDDL(ctx, schema, table)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	title := table + ".ddl.sql"
	if schema != "" {
		title = schema + "." + table + ".ddl.sql"
	}
	_, _ = c.client.OpenVirtualDocument(pluginapi.OpenVirtualDocumentRequest{
		ID:         fmt.Sprintf("ddl:%s:%s:%s", ds.ID, schema, table),
		Title:      title,
		LanguageID: "sql",
		Content:    ddl,
		ReadOnly:   true,
		Focus:      true,
	})
}

func (c *databaseController) detectMybatisX() bool {
	if c.client == nil {
		return false
	}
	if has, err := c.client.HasAction(actionMybatisXGenerateFromDatabase); err == nil && has.Exists {
		return true
	}
	if has, err := c.client.HasAction(actionMybatisXGenerateFromDDL); err == nil && has.Exists {
		return true
	}
	return false
}

func (c *databaseController) triggerMybatisXGenerateFromTable(ctx context.Context, dsID, schema, table string) {
	if hasDB, err := c.client.HasAction(actionMybatisXGenerateFromDatabase); err == nil && hasDB.Exists {
		c.mu.RLock()
		hasCat := c.catalogs[dsID] != nil
		c.mu.RUnlock()
		if !hasCat {
			c.introspectDataSource(ctx, dsID, false)
		}
		c.introspectTableDetails(ctx, dsID, schema, table)
		argsBytes, _ := json.Marshal(map[string]string{
			"data_source_id": dsID,
			"schema":         schema,
			"table":          table,
		})
		_, err = c.client.ExecuteActionWithArgs(pluginapi.ExecuteActionRequest{
			ActionID: actionMybatisXGenerateFromDatabase,
			Scope:    "workbench",
			Args:     argsBytes,
		})
		if err != nil {
			c.showErrorBalloon(fmt.Sprintf("Failed to launch MybatisX generator: %v", err))
		}
		return
	}

	hasResp, err := c.client.HasAction(actionMybatisXGenerateFromDDL)
	if err != nil || !hasResp.Exists {
		c.showErrorBalloon("MybatisX plugin is not installed or does not provide generateFromDatabase/generateFromDdl")
		return
	}
	sess, ds, err := c.ensureSession(ctx, dsID)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	ddl, err := sess.TableDDL(ctx, schema, table)
	if err != nil {
		c.showErrorBalloon(err.Error())
		return
	}
	argsBytes, _ := json.Marshal(map[string]string{
		"ddl":     ddl,
		"table":   table,
		"schema":  schema,
		"dialect": string(ds.Engine),
	})
	_, err = c.client.ExecuteActionWithArgs(pluginapi.ExecuteActionRequest{
		ActionID: actionMybatisXGenerateFromDDL,
		Scope:    "workbench",
		Args:     argsBytes,
	})
	if err != nil {
		c.showErrorBalloon(fmt.Sprintf("Failed to launch MybatisX generator: %v", err))
	}
}

func (c *databaseController) triggerImportYAML() {
	_, _ = c.client.PickFiles(pluginapi.PickFilesRequest{
		Title: "Import Data Sources YAML",
		Filters: []pluginapi.FileDialogFilter{
			{Name: "YAML Files", Extensions: []string{"yaml", "yml"}},
		},
	}, func(res pluginapi.PickFilesResult) error {
		if res.Cancelled || len(res.Paths) == 0 {
			return nil
		}
		path := res.Paths[0]
		c.goAsync(func(_ context.Context) {
			c.mu.RLock()
			root := c.projectRoot
			c.mu.RUnlock()
			configs, warnings, err := store.ImportYAMLFile(path, root)
			if err != nil {
				c.showErrorBalloon(err.Error())
				return
			}
			for _, cfg := range configs {
				if c.store != nil {
					_ = c.store.UpsertDataSource(cfg)
				}
			}
			c.loadPersistedState()
			c.refreshExplorer()
			c.refreshSQLToolbar("")

			msg := c.messages()
			body := msg.T(i18n.KeyNotifyYAMLImported, len(configs))
			if len(warnings) > 0 {
				body += " (" + strings.Join(warnings, "; ") + ")"
			}
			c.showInfoBalloon(body, pluginapi.SeveritySuccess)
		})
		return nil
	})
}

func (c *databaseController) triggerExportYAML() {
	_, _ = c.client.ChooseSaveDestination(pluginapi.ChooseSaveDestinationRequest{
		Title:       "Export Credential-Free Data Sources YAML",
		DefaultName: "datasources.yaml",
		Filters: []pluginapi.FileDialogFilter{
			{Name: "YAML Files", Extensions: []string{"yaml", "yml"}},
		},
	}, func(res pluginapi.ChooseSaveDestinationResult) error {
		if res.Cancelled || strings.TrimSpace(res.Path) == "" {
			return nil
		}
		dest := res.Path
		c.goAsync(func(_ context.Context) {
			c.mu.RLock()
			configs := make([]model.DataSourceConfig, len(c.dataSources))
			copy(configs, c.dataSources)
			c.mu.RUnlock()
			if err := store.ExportYAMLFile(dest, configs); err != nil {
				c.showErrorBalloon(err.Error())
				return
			}
			c.showInfoBalloon(c.messages().T(i18n.KeyNotifyYAMLExported, len(configs)), pluginapi.SeveritySuccess)
		})
		return nil
	})
}

// runWithTrustCheck guards database connections when WorkspaceInfo.Trusted == false (Restricted Mode).
func (c *databaseController) runWithTrustCheck(dsID string, action func()) {
	c.mu.RLock()
	trusted := c.workspaceTrusted || c.untrustedConfirmed
	c.mu.RUnlock()
	if trusted {
		action()
		return
	}
	msg := c.messages()
	_, _ = c.client.ShowModalDialog(pluginapi.ShowModalDialogRequest{
		ID:      ui.DialogIDConfirmTrust,
		Title:   "Restricted Mode",
		Message: msg.T(i18n.KeySafetyRestrictedMode) + ". Connect to this data source anyway?",
		Width:   480,
		Buttons: []pluginapi.ModalDialogButton{
			{ID: ui.DialogBtnCancel, Label: msg.T(i18n.KeyDialogBtnCancel)},
			{ID: "trust_connect", Label: "Connect Anyway", Primary: true},
		},
	}, func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID != "trust_connect" {
			return nil
		}
		c.mu.Lock()
		c.untrustedConfirmed = true
		c.mu.Unlock()
		action()
		return nil
	})
}

func (c *databaseController) handleWorkspaceEvent(ev pluginapi.WorkspaceEvent) error {
	switch ev.Event {
	case pluginapi.WorkspaceEventProjectOpened:
		c.mu.Lock()
		c.projectRoot = ev.ProjectRoot
		c.workspaceTrusted = ev.Trusted
		c.untrustedConfirmed = false
		c.mu.Unlock()
		has := c.detectMybatisX()
		c.mu.Lock()
		c.hasMybatisX = has
		c.mu.Unlock()
		c.refreshExplorer()
	case pluginapi.WorkspaceEventProjectClosed:
		c.mu.Lock()
		c.projectRoot = ""
		c.workspaceTrusted = false
		c.untrustedConfirmed = false
		c.mu.Unlock()
	case pluginapi.WorkspaceEventDocumentOpened, pluginapi.WorkspaceEventDocumentChanged, pluginapi.WorkspaceEventDocumentSaved, pluginapi.WorkspaceEventActiveChanged:
		if ev.Document != nil && (isSQLDocument(ev.Document.LanguageID, ev.Document.Path) || isRedisDocument(ev.Document.LanguageID, ev.Document.Path)) {
			text := ev.Document.Text
			path := ev.Document.Path
			docID := ev.Document.ID
			if text == "" && !ev.Document.TextOmitted {
				if snap, err := c.client.GetDocument(pluginapi.GetDocumentRequest{DocumentID: docID, Path: path}); err == nil && snap.HasDocument && snap.Document != nil {
					text = snap.Document.Text
					if path == "" {
						path = snap.Document.Path
					}
				}
			}
			c.refreshGutterMarkers(path, docID, text)
			c.refreshSQLToolbar(docID)
		}
	case pluginapi.WorkspaceEventDocumentClosed:
		if ev.Document != nil {
			c.mu.Lock()
			delete(c.consoles, ev.Document.ID)
			if ev.Document.Path != "" {
				delete(c.consoles, ev.Document.Path)
			}
			c.mu.Unlock()
		}
	}
	return nil
}

func (c *databaseController) showErrorBalloon(body string) {
	if c.client == nil {
		return
	}
	_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
		Title:    c.messages().T(i18n.KeyPluginTitle),
		Body:     body,
		Severity: pluginapi.SeverityError,
	})
}

func (c *databaseController) showInfoBalloon(body, severity string) {
	if c.client == nil {
		return
	}
	if severity == "" {
		severity = pluginapi.SeverityInfo
	}
	_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
		Title:    c.messages().T(i18n.KeyPluginTitle),
		Body:     body,
		Severity: severity,
	})
}

func isSQLDocument(langID, path string) bool {
	if strings.EqualFold(strings.TrimSpace(langID), "sql") {
		return true
	}
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(path)), ".sql")
}

func isRedisDocument(langID, path string) bool {
	if strings.EqualFold(strings.TrimSpace(langID), "redis") {
		return true
	}
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(path)), ".redis")
}

func anyToInt(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	default:
		return 0
	}
}

func sortedDataSourceNames(list []model.DataSourceConfig) []string {
	names := make([]string, len(list))
	for i, ds := range list {
		names[i] = ds.Name
	}
	sort.Strings(names)
	return names
}

var errNoDataSource = errors.New("no data source selected")
