package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/assets"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/codeaction"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/completion"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/diagnostics"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/formatter"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/generator"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/hover"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/navigation"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/rename"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/smartjpa"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/sqllog"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
)

const (
	mybatisxPluginID      = "nativeidea.mybatisx"
	mybatisxPluginName    = "MybatisX"
	mybatisxPluginVersion = "0.3.1"

	actionJumpBetweenMapperAndXML = "nativeidea.mybatisx.jumpBetweenMapperAndXml"
	actionGenerateStatement       = "nativeidea.mybatisx.generateStatement"
	actionSmartJPAGenerate        = "nativeidea.mybatisx.smartJpaGenerate"
	actionOpenSQLLog              = "nativeidea.mybatisx.openSqlLog"
	actionRestoreSQLFromClipboard = "nativeidea.mybatisx.restoreSqlFromClipboard"
	actionRestoreSQLFromText      = "nativeidea.mybatisx.restoreSqlFromText"
	actionGenerateFromDDL         = "nativeidea.mybatisx.generateFromDdl"
	actionGenerateFromEntity      = "nativeidea.mybatisx.generateFromEntity"
	actionReindex                 = "nativeidea.mybatisx.reindex"

	// Optional cross-plugin action owned by nativeidea.database.
	actionDatabaseOpenConsoleWithSQL = "nativeidea.database.openConsoleWithSql"

	gutterNamespace    = "nativeidea.mybatisx.gutter"
	fileIconsNamespace = "nativeidea.mybatisx.fileicons"
)

type iconOverrideState struct {
	initialized bool
	enabled     bool
	style       string
	pathIcons   map[string]string
}

type mybatisxController struct {
	client *pluginapi.Client
	store  *index.Store
	sqlLog *sqllog.Manager

	mu            sync.RWMutex
	settings      model.Settings
	openFiles     map[string]bool
	lastIconState iconOverrideState
	active        bool
}

func newMybatisXController(client *pluginapi.Client) *mybatisxController {
	return &mybatisxController{
		client:    client,
		store:     index.NewStore(),
		sqlLog:    sqllog.NewManager(),
		settings:  model.DefaultSettings(),
		openFiles: make(map[string]bool),
	}
}

func (c *mybatisxController) activate() error {
	c.loadSettings()

	if _, err := c.client.RegisterSettingsPage(buildSettingsPage()); err != nil {
		return err
	}

	// Register workbench actions (Phase 1 + Phase 2).
	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:              actionJumpBetweenMapperAndXML,
		Title:           "Jump Between Mapper and XML",
		Menu:            "Navigate",
		Shortcut:        "ctrl+alt+m",
		Keywords:        []string{"mybatis", "mybatisx", "mapper", "xml", "jump"},
		Description:     "Jump between Java/Kotlin Mapper interfaces/methods and their XML statements",
		RequiresProject: true,
		EditorOnly:      true,
	}, c.handleJumpAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:              actionGenerateStatement,
		Title:           "MybatisX: Generate XML Statement",
		Menu:            "Code",
		Keywords:        []string{"mybatis", "mybatisx", "generate", "statement", "xml"},
		Description:     "Generate an XML statement or Mapper XML file for the current Mapper method",
		RequiresProject: true,
		EditorOnly:      true,
	}, c.handleGenerateStatementAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:              actionSmartJPAGenerate,
		Title:           "MybatisX: SmartJPA Generate Method & SQL",
		Menu:            "Code",
		Keywords:        []string{"mybatis", "mybatisx", "smartjpa", "jpa", "sql", "generate"},
		Description:     "Generate Java/Kotlin Mapper method signature and XML or annotation SQL from a SmartJPA method name",
		RequiresProject: true,
		EditorOnly:      true,
	}, c.handleSmartJPAGenerateAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          actionOpenSQLLog,
		Title:       "MybatisX: Open SQL Log",
		Menu:        "Tools",
		Keywords:    []string{"mybatis", "mybatisx", "sql", "log"},
		Description: "Open the MybatisX SQL Log tool window for real-time executable SQL restoration",
	}, c.handleOpenSQLLogAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          actionRestoreSQLFromClipboard,
		Title:       "MybatisX: Restore SQL from Clipboard",
		Menu:        "Tools",
		Keywords:    []string{"mybatis", "mybatisx", "sql", "log", "clipboard"},
		Description: "Parse MyBatis Preparing/Parameters logs from the clipboard into executable SQL",
	}, c.handleRestoreSQLFromClipboardAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          actionRestoreSQLFromText,
		Title:       "MybatisX: Restore SQL from Log Text...",
		Menu:        "Tools",
		Keywords:    []string{"mybatis", "mybatisx", "sql", "log", "paste"},
		Description: "Paste MyBatis Preparing/Parameters log lines to restore executable SQL",
	}, c.handleRestoreSQLFromTextAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:              actionGenerateFromDDL,
		Title:           "MybatisX: Generate Code from DDL SQL...",
		Menu:            "Tools",
		Keywords:        []string{"mybatis", "mybatisx", "generator", "ddl", "sql"},
		Description:     "Generate Entity, Mapper, Mapper XML, Service, and ServiceImpl from CREATE TABLE DDL SQL",
		RequiresProject: true,
	}, c.handleGenerateFromDDLAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:              actionGenerateFromEntity,
		Title:           "MybatisX: Generate Code from Entity...",
		Menu:            "Tools",
		Keywords:        []string{"mybatis", "mybatisx", "generator", "entity"},
		Description:     "Generate Mapper, Mapper XML, Service, and ServiceImpl from the current Java/Kotlin Entity class",
		RequiresProject: true,
		EditorOnly:      true,
	}, c.handleGenerateFromEntityAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:              actionReindex,
		Title:           "MybatisX: Reindex Mappers",
		Menu:            "Tools",
		Keywords:        []string{"mybatis", "mybatisx", "reindex"},
		Description:     "Rebuild the in-memory MyBatis & MyBatis-Plus Mapper/XML index",
		RequiresProject: true,
	}, c.handleReindexAction); err != nil {
		return err
	}

	// Detect optional nativeidea.database plugin for SQL Log -> Query Console handoff.
	if has, err := c.client.HasAction(actionDatabaseOpenConsoleWithSQL); err == nil {
		c.sqlLog.SetHasDatabaseConsole(has.Exists)
	}

	// Register MybatisX SQL Log Tool Window & Run Output subscriber.
	settings := c.currentSettings()
	if _, err := c.client.RegisterToolWindow(pluginapi.RegisterToolWindowRequest{
		ID:    sqllog.ToolWindowID,
		Title: i18n.New(settings.Locale).SQLLogTitle(),
		Slot:  pluginapi.SlotBottomLeft,
		Icon:  "code",
		Root:  c.sqlLog.BuildToolWindowRoot(settings.Locale),
	}, c.handleSQLLogViewEvent); err != nil {
		return err
	}

	if _, err := c.client.SubscribeRunOutput(pluginapi.RunOutputSubscribeRequest{}, c.handleRunOutput); err != nil {
		return err
	}

	// Register language providers (Phase 1 + Phase 2).
	if _, err := c.client.RegisterDefinitionProvider(pluginapi.RegisterDefinitionProviderRequest{
		ID:        "nativeidea.mybatisx.definition",
		Languages: []string{"java", "kotlin", "xml"},
		Priority:  10,
	}, c.handleDefinition); err != nil {
		return err
	}

	if _, err := c.client.RegisterCompletionProvider(pluginapi.RegisterCompletionProviderRequest{
		ID:                "nativeidea.mybatisx.completion",
		Languages:         []string{"xml", "java", "kotlin"},
		TriggerCharacters: []string{"#", "$", ".", "\"", "<", ","},
	}, c.handleCompletion); err != nil {
		return err
	}

	if _, err := c.client.RegisterCodeActionProvider(pluginapi.RegisterCodeActionProviderRequest{
		ID:        "nativeidea.mybatisx.codeaction",
		Languages: []string{"java", "kotlin", "xml"},
		Kinds:     []string{pluginapi.CodeActionKindQuickFix, pluginapi.CodeActionKindRefactor},
	}, c.handleCodeAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterRenameProvider(pluginapi.RegisterRenameProviderRequest{
		ID:        "nativeidea.mybatisx.rename",
		Languages: []string{"java", "kotlin", "xml"},
	}, c.handleRename); err != nil {
		return err
	}

	if _, err := c.client.RegisterHoverProvider(pluginapi.RegisterHoverProviderRequest{
		ID:        "nativeidea.mybatisx.hover",
		Languages: []string{"xml", "java", "kotlin"},
		Priority:  10,
	}, c.handleHover); err != nil {
		return err
	}

	if _, err := c.client.RegisterFormattingProvider(pluginapi.RegisterFormattingProviderRequest{
		ID:        "nativeidea.mybatisx.formatter",
		Languages: []string{"xml", "java", "kotlin"},
		Priority:  10,
	}, c.handleFormatting); err != nil {
		return err
	}

	// Subscribe to workspace and document lifecycle events.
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
	c.mu.Unlock()

	// Cold-start index if a project is already open.
	if info, err := c.client.WorkspaceInfo(); err == nil && info.HasProject {
		c.store.Reset(info.ProjectRoot, info.Trusted)
		_ = c.store.ColdStart(c.client)
		c.mu.Lock()
		for _, d := range info.OpenDocuments {
			if norm := index.NormalizePath(d.Path); norm != "" {
				c.openFiles[norm] = true
			}
		}
		c.mu.Unlock()
		c.refreshAllOpenFiles()
		c.syncFileIconOverrides(true)
	}

	return nil
}

func (c *mybatisxController) deactivate() {
	c.mu.Lock()
	c.active = false
	clear(c.openFiles)
	c.lastIconState = iconOverrideState{}
	c.mu.Unlock()
	c.sqlLog.Clear()
	c.store.Reset("", false)
}

func (c *mybatisxController) currentSettings() model.Settings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.settings
}

func (c *mybatisxController) loadSettings() bool {
	s := model.DefaultSettings()
	if resp, err := c.client.GetSetting("icon_style"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && strings.TrimSpace(v) != "" {
			s.IconStyle = strings.TrimSpace(v)
		}
	}
	if resp, err := c.client.GetSetting("enable_file_icons"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.EnableFileIcons = v
		}
	}
	if resp, err := c.client.GetSetting("sql_dialect"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && strings.TrimSpace(v) != "" {
			s.SQLDialect = strings.TrimSpace(v)
		}
	}
	if resp, err := c.client.GetSetting("smartjpa_mode"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && strings.TrimSpace(v) != "" {
			s.SmartJPAMode = strings.TrimSpace(v)
		}
	}
	if resp, err := c.client.GetSetting("jdk17_text_block"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.JDK17TextBlock = v
		}
	}
	if resp, err := c.client.GetSetting("enable_sql_log"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.EnableSQLLog = v
		}
	}
	if resp, err := c.client.GetSetting("enable_sql_formatter"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.EnableSQLFormatter = v
		}
	}
	if resp, err := c.client.GetSetting("select_prefixes"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && len(model.ParsePrefixList(v)) > 0 {
			s.SelectPrefixes = model.ParsePrefixList(v)
		}
	}
	if resp, err := c.client.GetSetting("insert_prefixes"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && len(model.ParsePrefixList(v)) > 0 {
			s.InsertPrefixes = model.ParsePrefixList(v)
		}
	}
	if resp, err := c.client.GetSetting("update_prefixes"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && len(model.ParsePrefixList(v)) > 0 {
			s.UpdatePrefixes = model.ParsePrefixList(v)
		}
	}
	if resp, err := c.client.GetSetting("delete_prefixes"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && len(model.ParsePrefixList(v)) > 0 {
			s.DeletePrefixes = model.ParsePrefixList(v)
		}
	}
	if resp, err := c.client.GetSetting("default_xml_dir"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && strings.TrimSpace(v) != "" {
			s.DefaultXMLDir = strings.TrimSpace(v)
		}
	}
	if resp, err := c.client.GetSetting("enable_diagnostics"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.EnableDiagnostics = v
		}
	}
	if resp, err := c.client.GetSetting("locale"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok && strings.TrimSpace(v) != "" {
			s.Locale = strings.TrimSpace(v)
		}
	}
	c.mu.Lock()
	changed := !settingsEqual(c.settings, s)
	c.settings = s
	c.mu.Unlock()
	return changed
}

func settingsEqual(a, b model.Settings) bool {
	return a.IconStyle == b.IconStyle &&
		a.EnableFileIcons == b.EnableFileIcons &&
		a.SQLDialect == b.SQLDialect &&
		a.SmartJPAMode == b.SmartJPAMode &&
		a.JDK17TextBlock == b.JDK17TextBlock &&
		a.EnableSQLLog == b.EnableSQLLog &&
		a.EnableSQLFormatter == b.EnableSQLFormatter &&
		a.DefaultXMLDir == b.DefaultXMLDir &&
		a.EnableDiagnostics == b.EnableDiagnostics &&
		a.Locale == b.Locale &&
		slices.Equal(a.SelectPrefixes, b.SelectPrefixes) &&
		slices.Equal(a.InsertPrefixes, b.InsertPrefixes) &&
		slices.Equal(a.UpdatePrefixes, b.UpdatePrefixes) &&
		slices.Equal(a.DeletePrefixes, b.DeletePrefixes)
}

func (c *mybatisxController) syncFileIconOverrides(force bool) {
	settings := c.currentSettings()
	style := strings.ToLower(strings.TrimSpace(settings.IconStyle))
	if style == "" {
		style = "bird"
	}

	pathIcons := make(map[string]string)
	var icons map[string]pluginapi.FileIconSVG
	if settings.EnableFileIcons && c.store.ProjectRoot() != "" {
		for _, m := range c.store.AllMappers() {
			if m != nil && m.FilePath != "" {
				pathIcons[m.FilePath] = "mapper"
			}
		}
		for _, xm := range c.store.AllXMLMappers() {
			if xm != nil && xm.FilePath != "" {
				pathIcons[xm.FilePath] = "xml"
			}
		}
		if len(pathIcons) > 0 {
			mapperSVG, xmlSVG := assets.GutterIcons(style)
			icons = map[string]pluginapi.FileIconSVG{
				"mapper": {SVG: mapperSVG, SVGDark: mapperSVG},
				"xml":    {SVG: xmlSVG, SVGDark: xmlSVG},
			}
		}
	}

	c.mu.Lock()
	if !force && c.lastIconState.initialized &&
		c.lastIconState.enabled == settings.EnableFileIcons &&
		c.lastIconState.style == style &&
		maps.Equal(c.lastIconState.pathIcons, pathIcons) {
		c.mu.Unlock()
		return
	}
	c.lastIconState = iconOverrideState{
		initialized: true,
		enabled:     settings.EnableFileIcons,
		style:       style,
		pathIcons:   maps.Clone(pathIcons),
	}
	c.mu.Unlock()

	_, _ = c.client.SetFileIconOverrides(pluginapi.FileIconOverridesRequest{
		Namespace: fileIconsNamespace,
		Icons:     icons,
		PathIcons: pathIcons,
	})
}

func (c *mybatisxController) handleWorkspaceEvent(ev pluginapi.WorkspaceEvent) error {
	switch ev.Event {
	case pluginapi.WorkspaceEventProjectOpened:
		c.loadSettings()
		if has, err := c.client.HasAction(actionDatabaseOpenConsoleWithSQL); err == nil {
			c.sqlLog.SetHasDatabaseConsole(has.Exists)
			c.refreshSQLLogView()
		}
		c.store.Reset(ev.ProjectRoot, ev.Trusted)
		c.mu.Lock()
		clear(c.openFiles)
		c.mu.Unlock()
		if err := c.store.ColdStart(c.client); err != nil {
			return err
		}
		if info, err := c.client.WorkspaceInfo(); err == nil {
			c.mu.Lock()
			for _, d := range info.OpenDocuments {
				if norm := index.NormalizePath(d.Path); norm != "" {
					c.openFiles[norm] = true
				}
			}
			c.mu.Unlock()
		}
		c.refreshAllOpenFiles()
		c.syncFileIconOverrides(true)

	case pluginapi.WorkspaceEventProjectClosed:
		c.store.Reset("", false)
		c.mu.Lock()
		clear(c.openFiles)
		c.mu.Unlock()
		c.syncFileIconOverrides(true)

	case pluginapi.WorkspaceEventDocumentOpened,
		pluginapi.WorkspaceEventDocumentChanged,
		pluginapi.WorkspaceEventDocumentSaved:
		if ev.Document == nil || strings.TrimSpace(ev.Document.Path) == "" {
			return nil
		}
		norm := index.NormalizePath(ev.Document.Path)
		c.mu.Lock()
		c.openFiles[norm] = true
		c.mu.Unlock()

		text := ev.Document.Text
		if ev.Document.TextOmitted || text == "" {
			if rf, err := c.client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
				Path:         norm,
				PreferBuffer: true,
				MaxBytes:     2 << 20,
			}); err == nil {
				text = rf.Text
			}
		}
		c.store.UpdateFile(norm, text)
		c.refreshFileAndCounterparts(norm)
		c.syncFileIconOverrides(false)

	case pluginapi.WorkspaceEventActiveChanged:
		settingsChanged := c.loadSettings()
		if ev.Document != nil && strings.TrimSpace(ev.Document.Path) != "" {
			norm := index.NormalizePath(ev.Document.Path)
			c.mu.Lock()
			c.openFiles[norm] = true
			c.mu.Unlock()
			if settingsChanged {
				c.refreshAllOpenFiles()
				c.syncFileIconOverrides(false)
				c.refreshSQLLogView()
			} else {
				c.refreshFile(norm)
			}
		} else if settingsChanged {
			c.refreshAllOpenFiles()
			c.syncFileIconOverrides(false)
			c.refreshSQLLogView()
		}

	case pluginapi.WorkspaceEventDocumentClosed:
		if ev.Document != nil && strings.TrimSpace(ev.Document.Path) != "" {
			norm := index.NormalizePath(ev.Document.Path)
			counterparts := c.counterpartPaths(norm)
			c.mu.Lock()
			delete(c.openFiles, norm)
			c.mu.Unlock()
			// Revert any unsaved draft buffer edits in the index by reloading from disk.
			if rf, err := c.client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
				Path:         norm,
				PreferBuffer: false,
				MaxBytes:     2 << 20,
			}); err == nil {
				c.store.UpdateFile(norm, rf.Text)
			} else {
				c.store.RemoveFile(norm)
			}
			for _, cp := range counterparts {
				c.refreshFile(cp)
			}
			c.refreshCounterparts(norm)
			c.syncFileIconOverrides(false)
		}
	}
	return nil
}

func (c *mybatisxController) counterpartPaths(relPath string) []string {
	lower := strings.ToLower(relPath)
	var out []string
	if strings.HasSuffix(lower, ".xml") {
		if xm := c.store.XMLMapper(relPath); xm != nil && xm.Namespace != "" {
			if mapper := c.store.MapperByFQN(xm.Namespace); mapper != nil {
				out = append(out, mapper.FilePath)
			}
		}
	} else if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") {
		if jf := c.store.JavaFile(relPath); jf != nil {
			for _, jt := range jf.Types {
				for _, xm := range c.store.XMLsForNamespace(jt.FQN) {
					out = append(out, xm.FilePath)
				}
			}
		}
	}
	return out
}

func (c *mybatisxController) refreshAllOpenFiles() {
	c.mu.RLock()
	paths := make([]string, 0, len(c.openFiles))
	for p := range c.openFiles {
		paths = append(paths, p)
	}
	c.mu.RUnlock()
	for _, p := range paths {
		c.refreshFile(p)
	}
}

func (c *mybatisxController) refreshFileAndCounterparts(relPath string) {
	c.refreshFile(relPath)
	c.refreshCounterparts(relPath)
}

func (c *mybatisxController) refreshCounterparts(relPath string) {
	lower := strings.ToLower(relPath)
	if strings.HasSuffix(lower, ".xml") {
		if xm := c.store.XMLMapper(relPath); xm != nil && xm.Namespace != "" {
			if mapper := c.store.MapperByFQN(xm.Namespace); mapper != nil {
				c.refreshFile(mapper.FilePath)
			}
		}
	} else if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") {
		if jf := c.store.JavaFile(relPath); jf != nil {
			for _, jt := range jf.Types {
				for _, xm := range c.store.XMLsForNamespace(jt.FQN) {
					c.refreshFile(xm.FilePath)
				}
			}
		}
	}
}

func (c *mybatisxController) refreshFile(relPath string) {
	settings := c.currentSettings()
	markers := navigation.GutterMarkersForFile(c.store, relPath, settings)
	_, _ = c.client.SetGutterMarkers(pluginapi.SetGutterMarkersRequest{
		Namespace: gutterNamespace,
		Path:      relPath,
		Markers:   markers,
	}, nil)

	diags := diagnostics.AnalyzeFile(c.store, relPath, settings)
	_, _ = c.client.SetDiagnostics(pluginapi.SetDiagnosticsRequest{
		Path:        relPath,
		Diagnostics: diags,
	})
}

func (c *mybatisxController) refreshSQLLogView() {
	settings := c.currentSettings()
	_ = c.client.UpdateToolWindow(pluginapi.UpdateToolWindowRequest{
		ID:    sqllog.ToolWindowID,
		Title: i18n.New(settings.Locale).SQLLogTitle(),
		Root:  c.sqlLog.BuildToolWindowRoot(settings.Locale),
	})
}

// --- Language Provider Handlers ---

func (c *mybatisxController) handleDefinition(req pluginapi.DefinitionProviderRequest) (pluginapi.DefinitionProviderResponse, error) {
	return navigation.Definition(c.store, req), nil
}

func (c *mybatisxController) handleCompletion(req pluginapi.CompletionProviderRequest) (pluginapi.CompletionProviderResponse, error) {
	norm := strings.ToLower(index.NormalizePath(req.Path))
	if strings.HasSuffix(norm, ".xml") || req.LanguageID == "xml" {
		return completion.Complete(c.store, req), nil
	}
	return smartjpa.Complete(c.store, req, c.currentSettings()), nil
}

func (c *mybatisxController) handleCodeAction(req pluginapi.CodeActionProviderRequest) (pluginapi.CodeActionProviderResponse, error) {
	return codeaction.Handle(c.store, req, c.currentSettings()), nil
}

func (c *mybatisxController) handleRename(req pluginapi.RenameProviderRequest) (pluginapi.RenameProviderResponse, error) {
	return rename.Rename(c.store, req), nil
}

func (c *mybatisxController) handleHover(req pluginapi.HoverProviderRequest) (pluginapi.HoverProviderResponse, error) {
	return hover.Hover(c.store, req), nil
}

func (c *mybatisxController) handleFormatting(req pluginapi.FormattingProviderRequest) (pluginapi.FormattingProviderResponse, error) {
	settings := c.currentSettings()
	if !settings.EnableSQLFormatter {
		return pluginapi.FormattingProviderResponse{}, nil
	}
	baseCfg := formatter.DefaultConfig(settings, req.TabSize, req.InsertSpaces)
	cfg := formatter.LoadProjectConfig(c.client, baseCfg)
	return formatter.Format(req, cfg, settings), nil
}

// --- SQL Log Run Output & Tool Window Handlers ---

func (c *mybatisxController) handleRunOutput(ev pluginapi.RunOutputEvent) error {
	if !c.currentSettings().EnableSQLLog {
		return nil
	}
	if c.sqlLog.FeedOutput(ev) {
		c.refreshSQLLogView()
	}
	return nil
}

func (c *mybatisxController) handleSQLLogViewEvent(ev pluginapi.ViewEvent) error {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)
	act := ev.ActionID
	if ev.EventType == pluginapi.ViewEventContextMenu && ev.MenuItemID != "" {
		act = ev.MenuItemID
	}
	switch act {
	case sqllog.ViewActionClear:
		c.sqlLog.Clear()
		c.refreshSQLLogView()
	case sqllog.ViewActionClearFilter:
		c.sqlLog.SetFilter("")
		c.refreshSQLLogView()
	case sqllog.ViewActionFilter:
		_, err := c.client.ShowModalDialog(pluginapi.ShowModalDialogRequest{
			ID:    "nativeidea.mybatisx.sqllog.filterDialog",
			Title: msg.SQLLogFilterDialogTitle(),
			Width: 440,
			Fields: []pluginapi.SettingsField{
				{Key: "keyword", Type: pluginapi.FieldString, Label: "Keyword", Default: c.sqlLog.Filter(), Placeholder: "e.g. t_user, UserMapper, SELECT"},
			},
			Buttons: []pluginapi.ModalDialogButton{
				{ID: "cancel", Label: "Cancel"},
				{ID: "apply", Label: "Apply", Primary: true},
			},
		}, func(res pluginapi.ModalDialogResult) error {
			if res.Cancelled || res.ButtonID != "apply" {
				return nil
			}
			kw, _ := res.Values["keyword"].(string)
			c.sqlLog.SetFilter(kw)
			c.refreshSQLLogView()
			return nil
		})
		return err
	case sqllog.ViewActionPaste:
		return c.openPasteSQLLogDialog()
	case sqllog.ViewActionFromClipboard:
		_, err := c.restoreSQLFromClipboard()
		return err
	case sqllog.ViewActionCopyLatest:
		if entry, ok := c.sqlLog.LatestVisible(); ok {
			if err := c.client.WriteClipboard(entry.RestoredSQL); err != nil {
				return err
			}
			_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
				Title:    mybatisxPluginName,
				Body:     msg.SQLLogCopied(),
				Severity: pluginapi.SeveritySuccess,
			})
		}
	case sqllog.ViewActionCopyEntry:
		id := ev.Payload
		if id == "" {
			id = ev.ItemID
		}
		if entry, ok := c.sqlLog.EntryByID(id); ok {
			if err := c.client.WriteClipboard(entry.RestoredSQL); err != nil {
				return err
			}
			_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
				Title:    mybatisxPluginName,
				Body:     msg.SQLLogCopied(),
				Severity: pluginapi.SeveritySuccess,
			})
		}
	case sqllog.ViewActionOpenLatestInConsole:
		if entry, ok := c.sqlLog.LatestVisible(); ok {
			return c.openSQLInDatabaseConsole(entry.RestoredSQL)
		}
	case sqllog.ViewActionOpenEntryInConsole:
		id := ev.Payload
		if id == "" {
			id = ev.ItemID
		}
		if entry, ok := c.sqlLog.EntryByID(id); ok {
			return c.openSQLInDatabaseConsole(entry.RestoredSQL)
		}
	}
	return nil
}

func (c *mybatisxController) openSQLInDatabaseConsole(sqlText string) error {
	msg := i18n.New(c.currentSettings().Locale)
	has, err := c.client.HasAction(actionDatabaseOpenConsoleWithSQL)
	if err != nil || !has.Exists {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.SQLLogDatabasePluginUnavailable(),
			Severity: pluginapi.SeverityWarning,
		})
		return nil
	}
	argsBytes, err := json.Marshal(map[string]string{"sql": sqlText})
	if err != nil {
		return err
	}
	_, err = c.client.ExecuteActionWithArgs(pluginapi.ExecuteActionRequest{
		ActionID: actionDatabaseOpenConsoleWithSQL,
		Scope:    "workbench",
		Args:     argsBytes,
	})
	return err
}

func (c *mybatisxController) openPasteSQLLogDialog() error {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)
	_, err := c.client.ShowModalDialog(pluginapi.ShowModalDialogRequest{
		ID:    "nativeidea.mybatisx.sqllog.pasteDialog",
		Title: msg.SQLLogDialogTitle(),
		Width: 640,
		Fields: []pluginapi.SettingsField{
			{
				Key:         "log_text",
				Type:        pluginapi.FieldMultiline,
				Label:       "MyBatis Log Lines",
				Placeholder: "==>  Preparing: SELECT * FROM t_user WHERE id = ?\n==> Parameters: 1(Long)",
			},
		},
		Buttons: []pluginapi.ModalDialogButton{
			{ID: "cancel", Label: "Cancel"},
			{ID: "restore", Label: "Restore SQL", Primary: true},
		},
	}, func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID != "restore" {
			return nil
		}
		raw, _ := res.Values["log_text"].(string)
		c.restoreAndNotify("paste", raw)
		return nil
	})
	return err
}

func (c *mybatisxController) restoreSQLFromClipboard() (int, error) {
	text, err := c.client.ReadClipboard()
	if err != nil {
		return 0, err
	}
	return c.restoreAndNotify("clipboard", text), nil
}

func (c *mybatisxController) restoreAndNotify(source, text string) int {
	msg := i18n.New(c.currentSettings().Locale)
	added := c.sqlLog.IngestText(source, text)
	if len(added) == 0 {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.SQLLogNoMatch(),
			Severity: pluginapi.SeverityWarning,
		})
		return 0
	}
	sqls := make([]string, 0, len(added))
	for _, e := range added {
		sqls = append(sqls, e.RestoredSQL)
	}
	_ = c.client.WriteClipboard(strings.Join(sqls, "\n\n"))
	c.refreshSQLLogView()
	_ = c.client.ShowToolWindow(sqllog.ToolWindowID, false)
	_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
		Title:    mybatisxPluginName,
		Body:     msg.SQLLogRestoredCount(len(added)),
		Severity: pluginapi.SeveritySuccess,
	})
	return len(added)
}

// --- Workbench Action Handlers ---

func (c *mybatisxController) handleJumpAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)
	snap, err := c.client.ActiveDocument()
	if err != nil || !snap.HasDocument || snap.Document == nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyNoNavigationTarget()}, nil
	}
	title, locs := navigation.JumpBetweenMapperAndXML(c.store, snap.Document, settings)
	if len(locs) == 0 {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifyNoNavigationTarget(),
			Severity: pluginapi.SeverityInfo,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyNoNavigationTarget()}, nil
	}
	if len(locs) == 1 {
		resp, err := c.client.OpenLocation(pluginapi.OpenLocationRequest{
			Path:   locs[0].Path,
			Line:   locs[0].Line,
			Column: locs[0].Column,
			Focus:  true,
		})
		if err != nil {
			return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
		}
		return pluginapi.ActionInvokeResult{OK: resp.Opened}, nil
	}
	resp, err := c.client.ShowLocations(pluginapi.ShowLocationsRequest{
		Title:     title,
		Locations: locs,
	})
	if err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	return pluginapi.ActionInvokeResult{OK: resp.Shown}, nil
}

func (c *mybatisxController) handleGenerateStatementAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)
	if !c.store.Trusted() {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifyRestrictedMode(),
			Severity: pluginapi.SeverityWarning,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyRestrictedMode()}, nil
	}
	snap, err := c.client.ActiveDocument()
	if err != nil || !snap.HasDocument || snap.Document == nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyNoNavigationTarget()}, nil
	}
	editReq, title := codeaction.BuildGenerateStatementCommand(c.store, snap.Document, settings)
	if editReq == nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyNoNavigationTarget()}, nil
	}
	resp, err := c.client.ApplyWorkspaceEdit(*editReq)
	if err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	if !resp.Applied {
		return pluginapi.ActionInvokeResult{OK: false, Message: resp.Error}, nil
	}
	return pluginapi.ActionInvokeResult{OK: true, Message: title}, nil
}

func (c *mybatisxController) handleSmartJPAGenerateAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)
	if !c.store.Trusted() {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifyRestrictedMode(),
			Severity: pluginapi.SeverityWarning,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyRestrictedMode()}, nil
	}
	snap, err := c.client.ActiveDocument()
	if err != nil || !snap.HasDocument || snap.Document == nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifySmartJPANoTarget()}, nil
	}
	editReq, title := smartjpa.BuildCommand(c.store, snap.Document, settings)
	if editReq == nil {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifySmartJPANoTarget(),
			Severity: pluginapi.SeverityInfo,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifySmartJPANoTarget()}, nil
	}
	resp, err := c.client.ApplyWorkspaceEdit(*editReq)
	if err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	if !resp.Applied {
		return pluginapi.ActionInvokeResult{OK: false, Message: resp.Error}, nil
	}
	return pluginapi.ActionInvokeResult{OK: true, Message: title}, nil
}

func (c *mybatisxController) handleOpenSQLLogAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	c.refreshSQLLogView()
	if err := c.client.ShowToolWindow(sqllog.ToolWindowID, true); err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	return pluginapi.ActionInvokeResult{OK: true}, nil
}

func (c *mybatisxController) handleRestoreSQLFromClipboardAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	n, err := c.restoreSQLFromClipboard()
	if err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	return pluginapi.ActionInvokeResult{OK: n > 0, Message: fmt.Sprintf("restored %d SQL statement(s)", n)}, nil
}

func (c *mybatisxController) handleRestoreSQLFromTextAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	if err := c.openPasteSQLLogDialog(); err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	return pluginapi.ActionInvokeResult{OK: true}, nil
}

func (c *mybatisxController) handleGenerateFromDDLAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)
	if !c.store.Trusted() {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifyRestrictedMode(),
			Severity: pluginapi.SeverityWarning,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyRestrictedMode()}, nil
	}

	defaultPkg := c.inferDefaultBasePackage()
	_, err := c.client.ShowModalDialog(generator.BuildDDLDialogRequest(settings, defaultPkg), func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID != "generate" {
			return nil
		}
		ddlSQL, _ := res.Values["ddl_sql"].(string)
		tables, parseErr := generator.ParseDDL(ddlSQL)
		if parseErr != nil {
			_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
				Title:    mybatisxPluginName,
				Body:     msg.GenInvalidDDL(parseErr.Error()),
				Severity: pluginapi.SeverityError,
			})
			return nil
		}
		opts := generator.OptionsFromDialogValues(res.Values, false)
		editReq, count, buildErr := generator.BuildWorkspaceEdit(tables, opts, c.store.Trusted())
		if buildErr != nil {
			_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
				Title:    mybatisxPluginName,
				Body:     msg.GenInvalidPath(buildErr.Error()),
				Severity: pluginapi.SeverityError,
			})
			return nil
		}
		applyResp, applyErr := c.client.ApplyWorkspaceEdit(*editReq)
		if applyErr != nil {
			return applyErr
		}
		if !applyResp.Applied {
			_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
				Title:    mybatisxPluginName,
				Body:     applyResp.Error,
				Severity: pluginapi.SeverityError,
			})
			return nil
		}
		for _, cf := range editReq.CreateFiles {
			c.store.UpdateFile(cf.Path, cf.Text)
		}
		c.syncFileIconOverrides(false)
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.GenSuccess(count, tables[0].Name),
			Severity: pluginapi.SeveritySuccess,
		})
		return nil
	})
	if err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	return pluginapi.ActionInvokeResult{OK: true}, nil
}

func (c *mybatisxController) handleGenerateFromEntityAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)
	if !c.store.Trusted() {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifyRestrictedMode(),
			Severity: pluginapi.SeverityWarning,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyRestrictedMode()}, nil
	}
	snap, err := c.client.ActiveDocument()
	if err != nil || !snap.HasDocument || snap.Document == nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.GenNoEntityAtCursor()}, nil
	}
	norm := index.NormalizePath(snap.Document.Path)
	jf := javaparser.Parse(norm, snap.Document.Text)
	var entity *model.JavaType
	for _, jt := range jf.Types {
		if jt.Kind != "interface" {
			entity = jt
			if jt.DeclRange.Contains(snap.Document.Caret.Line, snap.Document.Caret.Column) {
				break
			}
		}
	}
	if entity == nil {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.GenNoEntityAtCursor(),
			Severity: pluginapi.SeverityInfo,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.GenNoEntityAtCursor()}, nil
	}

	tableMeta, convErr := generator.FromJavaType(entity, c.store.ProjectConfig())
	if convErr != nil {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     convErr.Error(),
			Severity: pluginapi.SeverityWarning,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: convErr.Error()}, nil
	}

	_, err = c.client.ShowModalDialog(generator.BuildEntityDialogRequest(entity, settings), func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID != "generate" {
			return nil
		}
		opts := generator.OptionsFromDialogValues(res.Values, true)
		editReq, count, buildErr := generator.BuildWorkspaceEdit([]generator.TableMeta{tableMeta}, opts, c.store.Trusted())
		if buildErr != nil {
			_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
				Title:    mybatisxPluginName,
				Body:     msg.GenInvalidPath(buildErr.Error()),
				Severity: pluginapi.SeverityError,
			})
			return nil
		}
		applyResp, applyErr := c.client.ApplyWorkspaceEdit(*editReq)
		if applyErr != nil {
			return applyErr
		}
		if !applyResp.Applied {
			_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
				Title:    mybatisxPluginName,
				Body:     applyResp.Error,
				Severity: pluginapi.SeverityError,
			})
			return nil
		}
		for _, cf := range editReq.CreateFiles {
			c.store.UpdateFile(cf.Path, cf.Text)
		}
		c.syncFileIconOverrides(false)
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.GenSuccess(count, tableMeta.Name),
			Severity: pluginapi.SeveritySuccess,
		})
		return nil
	})
	if err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	return pluginapi.ActionInvokeResult{OK: true}, nil
}

func (c *mybatisxController) inferDefaultBasePackage() string {
	for _, m := range c.store.AllMappers() {
		if m != nil && m.Package != "" {
			pkg := strings.TrimSuffix(m.Package, ".mapper")
			pkg = strings.TrimSuffix(pkg, ".dao")
			if pkg != "" {
				return pkg
			}
		}
	}
	return "com.example"
}

func (c *mybatisxController) handleReindexAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	c.loadSettings()
	if info, err := c.client.WorkspaceInfo(); err == nil && info.HasProject {
		c.store.Reset(info.ProjectRoot, info.Trusted)
		if err := c.store.ColdStart(c.client); err != nil {
			return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
		}
		c.refreshAllOpenFiles()
		c.syncFileIconOverrides(true)
	}
	mappers, xmls := c.store.Stats()
	msg := i18n.New(c.currentSettings().Locale).NotifyReindexed(mappers, xmls)
	_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
		Title:    mybatisxPluginName,
		Body:     msg,
		Severity: pluginapi.SeverityInfo,
	})
	return pluginapi.ActionInvokeResult{OK: true, Message: fmt.Sprintf("reindexed %d mappers, %d xmls", mappers, xmls)}, nil
}

func buildSettingsPage() pluginapi.RegisterSettingsPageRequest {
	return pluginapi.RegisterSettingsPageRequest{
		ID:          "mybatisx",
		Title:       "Tools › MybatisX",
		Description: "Configure MyBatis and MyBatis-Plus navigation, SmartJPA, SQL Log, SQL formatter, gutter/file icons, statement prefix rules, and diagnostics.",
		Fields: []pluginapi.SettingsField{
			{
				Key:         "icon_style",
				Type:        pluginapi.FieldSelect,
				Label:       "Icon Style",
				Description: "Choose between classic MyBatisX bird icons and minimal classic badges for gutter and Project View icons.",
				Default:     "bird",
				Options:     []string{"bird", "classic"},
			},
			{
				Key:         "enable_file_icons",
				Type:        pluginapi.FieldBool,
				Label:       "Enable Project View & Editor Tab Bird Icons",
				Description: "Show custom MybatisX icons on recognized Mapper interfaces and Mapper XML files in Project View and Editor Tabs.",
				Default:     true,
			},
			{
				Key:         "sql_dialect",
				Type:        pluginapi.FieldSelect,
				Label:       "Default SQL Dialect",
				Description: "SQL dialect used by SmartJPA SQL generation and the SQL formatter.",
				Default:     "mysql",
				Options:     []string{"mysql", "postgresql", "oracle"},
			},
			{
				Key:         "smartjpa_mode",
				Type:        pluginapi.FieldSelect,
				Label:       "SmartJPA Generation Target",
				Description: "Default target when generating SmartJPA SQL (Mapper XML statement or @Select/@Update/@Delete/@Insert annotation).",
				Default:     "xml",
				Options:     []string{"xml", "annotation"},
			},
			{
				Key:         "jdk17_text_block",
				Type:        pluginapi.FieldBool,
				Label:       "Use JDK 17 Text Blocks for Annotation SQL",
				Description: "Format multi-line Java @Select/@Update/@Delete/@Insert SQL using triple-quoted JDK 17 text blocks.",
				Default:     false,
			},
			{
				Key:         "enable_sql_log",
				Type:        pluginapi.FieldBool,
				Label:       "Enable Real-time SQL Log Capture",
				Description: "Listen to Run/Test console output and automatically restore MyBatis Preparing/Parameters logs into executable SQL.",
				Default:     true,
			},
			{
				Key:         "enable_sql_formatter",
				Type:        pluginapi.FieldBool,
				Label:       "Enable MyBatis SQL Formatter",
				Description: "Register the MyBatis dynamic tag-preserving SQL formatter for Mapper XML and annotation SQL.",
				Default:     true,
			},
			{
				Key:         "select_prefixes",
				Type:        pluginapi.FieldString,
				Label:       "Select Method Prefixes",
				Description: "Semicolon-separated method name prefixes inferred as <select> statements.",
				Default:     "select;get;find;list;query;count;exists",
			},
			{
				Key:         "insert_prefixes",
				Type:        pluginapi.FieldString,
				Label:       "Insert Method Prefixes",
				Description: "Semicolon-separated method name prefixes inferred as <insert> statements.",
				Default:     "insert;add;save;create;batchInsert",
			},
			{
				Key:         "update_prefixes",
				Type:        pluginapi.FieldString,
				Label:       "Update Method Prefixes",
				Description: "Semicolon-separated method name prefixes inferred as <update> statements.",
				Default:     "update;modify;edit;set",
			},
			{
				Key:         "delete_prefixes",
				Type:        pluginapi.FieldString,
				Label:       "Delete Method Prefixes",
				Description: "Semicolon-separated method name prefixes inferred as <delete> statements.",
				Default:     "delete;remove;del;drop",
			},
			{
				Key:         "default_xml_dir",
				Type:        pluginapi.FieldString,
				Label:       "Default Mapper XML Directory",
				Description: "Default project-relative directory used when creating a new *Mapper.xml file.",
				Default:     "src/main/resources/mapper",
			},
			{
				Key:         "enable_diagnostics",
				Type:        pluginapi.FieldBool,
				Label:       "Enable Mapper/XML Diagnostics",
				Description: "Report missing XML statements, broken XML references, and invalid OGNL test expressions.",
				Default:     true,
			},
			{
				Key:         "locale",
				Type:        pluginapi.FieldSelect,
				Label:       "Message Language",
				Description: "Language used for plugin diagnostics, tooltips, tool windows, and quick-fix titles.",
				Default:     "en",
				Options:     []string{"en", "zh-Hans"},
			},
		},
	}
}
