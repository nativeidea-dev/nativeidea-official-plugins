package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/codeaction"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/completion"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/diagnostics"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/navigation"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/rename"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

const (
	mybatisxPluginID      = "nativeidea.mybatisx"
	mybatisxPluginName    = "MybatisX"
	mybatisxPluginVersion = "0.1.0"

	actionJumpBetweenMapperAndXML = "nativeidea.mybatisx.jumpBetweenMapperAndXml"
	actionGenerateStatement       = "nativeidea.mybatisx.generateStatement"
	actionReindex                 = "nativeidea.mybatisx.reindex"

	gutterNamespace = "nativeidea.mybatisx.gutter"
)

type mybatisxController struct {
	client *pluginapi.Client
	store  *index.Store

	mu        sync.RWMutex
	settings  model.Settings
	openFiles map[string]bool
	active    bool
}

func newMybatisXController(client *pluginapi.Client) *mybatisxController {
	return &mybatisxController{
		client:    client,
		store:     index.NewStore(),
		settings:  model.DefaultSettings(),
		openFiles: make(map[string]bool),
	}
}

func (c *mybatisxController) activate() error {
	c.loadSettings()

	if _, err := c.client.RegisterSettingsPage(buildSettingsPage()); err != nil {
		return err
	}

	// Register workbench actions.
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
		ID:              actionReindex,
		Title:           "MybatisX: Reindex Mappers",
		Menu:            "Tools",
		Keywords:        []string{"mybatis", "mybatisx", "reindex"},
		Description:     "Rebuild the in-memory MyBatis & MyBatis-Plus Mapper/XML index",
		RequiresProject: true,
	}, c.handleReindexAction); err != nil {
		return err
	}

	// Register Phase 1 language providers.
	if _, err := c.client.RegisterDefinitionProvider(pluginapi.RegisterDefinitionProviderRequest{
		ID:        "nativeidea.mybatisx.definition",
		Languages: []string{"java", "kotlin", "xml"},
		Priority:  10,
	}, c.handleDefinition); err != nil {
		return err
	}

	if _, err := c.client.RegisterCompletionProvider(pluginapi.RegisterCompletionProviderRequest{
		ID:                "nativeidea.mybatisx.completion",
		Languages:         []string{"xml"},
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
	}

	return nil
}

func (c *mybatisxController) deactivate() {
	c.mu.Lock()
	c.active = false
	clear(c.openFiles)
	c.mu.Unlock()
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
		a.DefaultXMLDir == b.DefaultXMLDir &&
		a.EnableDiagnostics == b.EnableDiagnostics &&
		a.Locale == b.Locale &&
		slices.Equal(a.SelectPrefixes, b.SelectPrefixes) &&
		slices.Equal(a.InsertPrefixes, b.InsertPrefixes) &&
		slices.Equal(a.UpdatePrefixes, b.UpdatePrefixes) &&
		slices.Equal(a.DeletePrefixes, b.DeletePrefixes)
}

func (c *mybatisxController) handleWorkspaceEvent(ev pluginapi.WorkspaceEvent) error {
	switch ev.Event {
	case pluginapi.WorkspaceEventProjectOpened:
		c.loadSettings()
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

	case pluginapi.WorkspaceEventProjectClosed:
		c.store.Reset("", false)
		c.mu.Lock()
		clear(c.openFiles)
		c.mu.Unlock()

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

	case pluginapi.WorkspaceEventActiveChanged:
		settingsChanged := c.loadSettings()
		if ev.Document != nil && strings.TrimSpace(ev.Document.Path) != "" {
			norm := index.NormalizePath(ev.Document.Path)
			c.mu.Lock()
			c.openFiles[norm] = true
			c.mu.Unlock()
			if settingsChanged {
				c.refreshAllOpenFiles()
			} else {
				c.refreshFile(norm)
			}
		} else if settingsChanged {
			c.refreshAllOpenFiles()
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

func (c *mybatisxController) handleDefinition(req pluginapi.DefinitionProviderRequest) (pluginapi.DefinitionProviderResponse, error) {
	return navigation.Definition(c.store, req), nil
}

func (c *mybatisxController) handleCompletion(req pluginapi.CompletionProviderRequest) (pluginapi.CompletionProviderResponse, error) {
	return completion.Complete(c.store, req), nil
}

func (c *mybatisxController) handleCodeAction(req pluginapi.CodeActionProviderRequest) (pluginapi.CodeActionProviderResponse, error) {
	return codeaction.Handle(c.store, req, c.currentSettings()), nil
}

func (c *mybatisxController) handleRename(req pluginapi.RenameProviderRequest) (pluginapi.RenameProviderResponse, error) {
	return rename.Rename(c.store, req), nil
}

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

func (c *mybatisxController) handleReindexAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	c.loadSettings()
	if info, err := c.client.WorkspaceInfo(); err == nil && info.HasProject {
		c.store.Reset(info.ProjectRoot, info.Trusted)
		if err := c.store.ColdStart(c.client); err != nil {
			return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
		}
		c.refreshAllOpenFiles()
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
		Description: "Configure MyBatis and MyBatis-Plus navigation, gutter icons, statement prefix rules, and diagnostics.",
		Fields: []pluginapi.SettingsField{
			{
				Key:         "icon_style",
				Type:        pluginapi.FieldSelect,
				Label:       "Gutter Icon Style",
				Description: "Choose between classic MyBatisX bird icons and minimal arrow badges.",
				Default:     "bird",
				Options:     []string{"bird", "classic"},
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
				Description: "Language used for plugin diagnostics, tooltips, and quick-fix titles.",
				Default:     "en",
				Options:     []string{"en", "zh-Hans"},
			},
		},
	}
}
