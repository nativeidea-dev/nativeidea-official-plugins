package main

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/buildcheck"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/codeaction"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/delombok"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/diagnostics"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/hover"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/javaparse"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/lombokify"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

const (
	pluginID      = "nativeidea.lombok"
	pluginName    = "Lombok"
	pluginVersion = "0.1.0"

	// Workbench action IDs contributed in nativeidea-plugin.yaml.
	actionDelombokAnnotation = "nativeidea.lombok.delombokAnnotation"
	actionDelombokClass      = "nativeidea.lombok.delombokClass"
	actionDelombokFile       = "nativeidea.lombok.delombokFile"
	actionLombokifyClass     = "nativeidea.lombok.lombokifyClass"
	actionLombokifyFile      = "nativeidea.lombok.lombokifyFile"

	codeActionProviderID = "nativeidea.lombok.codeaction"
	completionProviderID = "nativeidea.lombok.completion"
	hoverProviderID      = "nativeidea.lombok.hover"
	settingsPageID       = "lombok"

	maxWorkspaceReadBytes = 2 << 20 // 2 MiB safety cap
)

var configLanguages = []string{"lombok-config", "properties", "plaintext", "ini", "config"}
var hoverLanguages = []string{"java", "lombok-config", "properties", "plaintext", "ini", "config"}

type lombokController struct {
	client  *pluginapi.Client
	initCfg pluginapi.InitConfig

	// mu guards all in-memory controller state.
	// INVARIANT: NEVER hold mu across any c.client.* (invoke_host) call.
	mu          sync.RWMutex
	active      bool
	settings    model.Settings
	hasProject  bool
	projectRoot string
	trusted     bool
	openFiles   map[string]bool
	configFiles map[string]string // normalized project-relative path -> content
	buildFiles  map[string]string // normalized project-relative path -> content
	buildStatus buildcheck.Status
}

func newLombokController(client *pluginapi.Client, initCfg pluginapi.InitConfig) *lombokController {
	return &lombokController{
		client:      client,
		initCfg:     initCfg,
		settings:    model.DefaultSettings(),
		openFiles:   make(map[string]bool),
		configFiles: make(map[string]string),
		buildFiles:  make(map[string]string),
	}
}

func (c *lombokController) activate() error {
	c.loadSettings()

	if _, err := c.client.RegisterSettingsPage(buildSettingsPage()); err != nil {
		return err
	}

	// Register editor refactor actions (no standalone sidebar tool window).
	actions := []struct {
		req     pluginapi.RegisterActionRequest
		handler func(pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error)
	}{
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionDelombokAnnotation,
				Title:       "Lombok: Delombok Annotation at Cursor",
				Menu:        "Refactor",
				EditorOnly:  true,
				Description: "Expand the Lombok annotation under the cursor into explicit Java code",
				Keywords:    []string{"lombok", "delombok", "annotation", "java", "refactor"},
			},
			handler: c.handleDelombokAnnotation,
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionDelombokClass,
				Title:       "Lombok: Delombok Class at Cursor",
				Menu:        "Refactor",
				EditorOnly:  true,
				Description: "Expand all supported Lombok annotations on the Java class at the cursor",
				Keywords:    []string{"lombok", "delombok", "class", "java", "refactor"},
			},
			handler: c.handleDelombokClass,
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionDelombokFile,
				Title:       "Lombok: Delombok Entire File",
				Menu:        "Refactor",
				EditorOnly:  true,
				Description: "Expand all supported Lombok annotations across all classes in the active Java file",
				Keywords:    []string{"lombok", "delombok", "file", "java", "refactor"},
			},
			handler: c.handleDelombokFile,
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionLombokifyClass,
				Title:       "Lombok: Refactor Class to Lombok",
				Menu:        "Refactor",
				EditorOnly:  true,
				Description: "Replace standard getters, setters, constructors, toString, equals/hashCode, and logger fields in the current class with Lombok annotations",
				Keywords:    []string{"lombok", "lombokify", "refactor", "boilerplate", "java"},
			},
			handler: c.handleLombokifyClass,
		},
		{
			req: pluginapi.RegisterActionRequest{
				ID:          actionLombokifyFile,
				Title:       "Lombok: Refactor File to Lombok",
				Menu:        "Refactor",
				EditorOnly:  true,
				Description: "Replace standard Java boilerplate across all classes in the active file with Lombok annotations",
				Keywords:    []string{"lombok", "lombokify", "refactor", "file", "java"},
			},
			handler: c.handleLombokifyFile,
		},
	}

	for _, a := range actions {
		if _, err := c.client.RegisterAction(a.req, a.handler); err != nil {
			return err
		}
	}

	// Register language providers: Code Actions (quick fixes + intentions), Completions, and Hover.
	if _, err := c.client.RegisterCodeActionProvider(pluginapi.RegisterCodeActionProviderRequest{
		ID:        codeActionProviderID,
		Languages: []string{"java"},
		Kinds:     []string{pluginapi.CodeActionKindQuickFix, pluginapi.CodeActionKindRefactor},
	}, c.handleCodeAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterCompletionProvider(pluginapi.RegisterCompletionProviderRequest{
		ID:                completionProviderID,
		Languages:         configLanguages,
		TriggerCharacters: []string{".", "=", " "},
	}, c.handleCompletion); err != nil {
		return err
	}

	if _, err := c.client.RegisterHoverProvider(pluginapi.RegisterHoverProviderRequest{
		ID:        hoverProviderID,
		Languages: hoverLanguages,
		Priority:  10,
	}, c.handleHover); err != nil {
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

	// Cold-start scan if a project is already open.
	if info, err := c.client.WorkspaceInfo(); err == nil && info.HasProject {
		c.resetWorkspace(info.ProjectRoot, info.Trusted, info.OpenDocuments)
		c.scanWorkspaceMetadata()
		c.refreshAllOpenFiles()
	}

	return nil
}

func (c *lombokController) deactivate() {
	c.mu.Lock()
	c.active = false
	c.hasProject = false
	c.projectRoot = ""
	c.trusted = false
	clear(c.openFiles)
	clear(c.configFiles)
	clear(c.buildFiles)
	c.buildStatus = buildcheck.Status{}
	c.mu.Unlock()
}

func (c *lombokController) currentSettings() model.Settings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.settings
}

// checkTrusted queries current host workspace trust state live.
// It fails closed whenever WorkspaceInfo() IPC fails or when an open workspace
// is untrusted (Restricted Mode).
func (c *lombokController) checkTrusted() bool {
	info, err := c.client.WorkspaceInfo()
	if err != nil {
		// Fail closed on IPC error: never assume trust when host state is unknown.
		return false
	}
	c.mu.Lock()
	c.hasProject = info.HasProject
	if info.HasProject {
		c.projectRoot = info.ProjectRoot
	} else {
		c.projectRoot = ""
	}
	c.trusted = info.Trusted
	c.mu.Unlock()
	if info.HasProject && !info.Trusted {
		return false
	}
	return true
}

func (c *lombokController) loadSettings() bool {
	s := model.DefaultSettings()
	if resp, err := c.client.GetSetting("enable_diagnostics"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.EnableDiagnostics = v
		}
	}
	if resp, err := c.client.GetSetting("warn_jpa_entity_pitfalls"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.WarnJPAEntityPitfalls = v
		}
	}
	if resp, err := c.client.GetSetting("warn_missing_dependency"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.WarnMissingDependency = v
		}
	}
	if resp, err := c.client.GetSetting("enable_config_support"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.EnableConfigSupport = v
		}
	}
	if resp, err := c.client.GetSetting("delombok_add_generated_annotation"); err == nil && resp.Found {
		if v, ok := resp.Value.(bool); ok {
			s.DelombokAddGeneratedAnno = v
		}
	}
	if resp, err := c.client.GetSetting("delombok_indent"); err == nil && resp.Found {
		if v, ok := resp.Value.(string); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "auto", "2", "4", "tab":
				s.DelombokIndent = strings.ToLower(strings.TrimSpace(v))
			}
		}
	}

	c.mu.Lock()
	changed := c.settings != s
	c.settings = s
	c.mu.Unlock()
	return changed
}

func (c *lombokController) resetWorkspace(projectRoot string, trusted bool, docs []pluginapi.WorkspaceDocumentInfo) {
	c.mu.Lock()
	c.hasProject = strings.TrimSpace(projectRoot) != ""
	c.projectRoot = projectRoot
	c.trusted = trusted
	clear(c.openFiles)
	clear(c.configFiles)
	clear(c.buildFiles)
	c.buildStatus = buildcheck.Status{}
	for _, d := range docs {
		if norm, inside := normalizeRelPath(projectRoot, d.Path); inside && norm != "" {
			c.openFiles[norm] = true
		}
	}
	c.mu.Unlock()
}

func (c *lombokController) scanWorkspaceMetadata() {
	// Discover lombok.config files and Maven/Gradle build files.
	if found, err := c.client.FindWorkspaceFiles(pluginapi.WorkspaceFindFilesRequest{
		IncludeGlobs: []string{"**/lombok.config", "lombok.config"},
		MaxResults:   128,
	}); err == nil {
		loaded := make(map[string]string, len(found.Files))
		for _, p := range found.Files {
			norm := normalizePath(p)
			if norm == "" || !config.IsConfigFile(norm) {
				continue
			}
			if rf, rerr := c.client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
				Path:         norm,
				PreferBuffer: true,
				MaxBytes:     maxWorkspaceReadBytes,
			}); rerr == nil {
				loaded[norm] = rf.Text
			}
		}
		c.mu.Lock()
		c.configFiles = loaded
		c.mu.Unlock()
	}

	if found, err := c.client.FindWorkspaceFiles(pluginapi.WorkspaceFindFilesRequest{
		IncludeGlobs: []string{
			"pom.xml", "**/pom.xml",
			"build.gradle", "**/build.gradle",
			"build.gradle.kts", "**/build.gradle.kts",
			"gradle/libs.versions.toml", "**/libs.versions.toml",
		},
		MaxResults: 128,
	}); err == nil {
		loaded := make(map[string]string, len(found.Files))
		for _, p := range found.Files {
			norm := normalizePath(p)
			if norm == "" || !buildcheck.IsBuildFile(norm) {
				continue
			}
			if rf, rerr := c.client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
				Path:         norm,
				PreferBuffer: true,
				MaxBytes:     maxWorkspaceReadBytes,
			}); rerr == nil {
				loaded[norm] = rf.Text
			}
		}
		status := buildcheck.Inspect(loaded)
		c.mu.Lock()
		c.buildFiles = loaded
		c.buildStatus = status
		c.mu.Unlock()
	}
}

func (c *lombokController) effectiveConfigForPath(targetPath string) config.EffectiveConfig {
	settings := c.currentSettings()
	if !settings.EnableConfigSupport {
		return config.DefaultEffectiveConfig()
	}
	c.mu.RLock()
	root := c.projectRoot
	cfgs := make(map[string]string, len(c.configFiles))
	for k, v := range c.configFiles {
		cfgs[k] = v
	}
	c.mu.RUnlock()

	rel, inside := normalizeRelPath(root, targetPath)
	if !inside {
		return config.DefaultEffectiveConfig()
	}
	return config.ResolveHierarchy(rel, func(cfgPath string) (string, bool) {
		txt, ok := cfgs[cfgPath]
		return txt, ok
	})
}

func (c *lombokController) currentBuildStatus() buildcheck.Status {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.buildStatus
}

// --- Workspace Events & Diagnostics ---

func (c *lombokController) handleWorkspaceEvent(ev pluginapi.WorkspaceEvent) error {
	switch ev.Event {
	case pluginapi.WorkspaceEventProjectOpened:
		c.loadSettings()
		var docs []pluginapi.WorkspaceDocumentInfo
		if info, err := c.client.WorkspaceInfo(); err == nil {
			docs = info.OpenDocuments
		}
		c.resetWorkspace(ev.ProjectRoot, ev.Trusted, docs)
		c.scanWorkspaceMetadata()
		c.refreshAllOpenFiles()

	case pluginapi.WorkspaceEventProjectClosed:
		c.resetWorkspace("", false, nil)

	case pluginapi.WorkspaceEventDocumentOpened,
		pluginapi.WorkspaceEventDocumentChanged,
		pluginapi.WorkspaceEventDocumentSaved:
		if ev.Document == nil || strings.TrimSpace(ev.Document.Path) == "" {
			return nil
		}
		c.mu.RLock()
		root := c.projectRoot
		c.mu.RUnlock()
		norm, inside := normalizeRelPath(root, ev.Document.Path)
		if !inside {
			// Out-of-workspace file: do not pollute workspace caches or inherit project lombok.config.
			if isJavaPath(ev.Document.Path, ev.Document.LanguageID) && ev.Document.Text != "" {
				c.refreshJavaFile(ev.Document.Path, ev.Document.Text)
			}
			return nil
		}
		c.mu.Lock()
		c.openFiles[norm] = true
		c.mu.Unlock()

		text := ev.Document.Text
		if ev.Document.TextOmitted || text == "" {
			if rf, err := c.client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
				Path:         norm,
				PreferBuffer: true,
				MaxBytes:     maxWorkspaceReadBytes,
			}); err == nil {
				text = rf.Text
			}
		}

		if config.IsConfigFile(norm) {
			c.mu.Lock()
			c.configFiles[norm] = text
			c.mu.Unlock()
			c.refreshConfigFile(norm, text)
			c.refreshAllOpenJavaFiles()
			return nil
		}
		if buildcheck.IsBuildFile(norm) {
			c.mu.Lock()
			c.buildFiles[norm] = text
			c.buildStatus = buildcheck.Inspect(c.buildFiles)
			c.mu.Unlock()
			c.refreshAllOpenJavaFiles()
			return nil
		}
		if isJavaPath(norm, ev.Document.LanguageID) {
			c.refreshJavaFile(norm, text)
		}

	case pluginapi.WorkspaceEventActiveChanged:
		settingsChanged := c.loadSettings()
		if ev.Document != nil && strings.TrimSpace(ev.Document.Path) != "" {
			c.mu.RLock()
			root := c.projectRoot
			c.mu.RUnlock()
			norm, inside := normalizeRelPath(root, ev.Document.Path)
			if !inside {
				if settingsChanged {
					c.refreshAllOpenFiles()
				}
				return nil
			}
			c.mu.Lock()
			c.openFiles[norm] = true
			c.mu.Unlock()
			if settingsChanged {
				c.refreshAllOpenFiles()
			} else {
				c.refreshFileFromWorkspace(norm)
			}
		} else if settingsChanged {
			c.refreshAllOpenFiles()
		}

	case pluginapi.WorkspaceEventDocumentClosed:
		if ev.Document == nil || strings.TrimSpace(ev.Document.Path) == "" {
			return nil
		}
		c.mu.RLock()
		root := c.projectRoot
		c.mu.RUnlock()
		norm, inside := normalizeRelPath(root, ev.Document.Path)
		if !inside {
			return nil
		}
		c.mu.Lock()
		delete(c.openFiles, norm)
		c.mu.Unlock()

		// Reload config or build file from disk in case unsaved edits were discarded.
		if config.IsConfigFile(norm) {
			if rf, err := c.client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
				Path:         norm,
				PreferBuffer: false,
				MaxBytes:     maxWorkspaceReadBytes,
			}); err == nil {
				c.mu.Lock()
				c.configFiles[norm] = rf.Text
				c.mu.Unlock()
			} else {
				c.mu.Lock()
				delete(c.configFiles, norm)
				c.mu.Unlock()
			}
			c.refreshAllOpenJavaFiles()
		} else if buildcheck.IsBuildFile(norm) {
			if rf, err := c.client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
				Path:         norm,
				PreferBuffer: false,
				MaxBytes:     maxWorkspaceReadBytes,
			}); err == nil {
				c.mu.Lock()
				c.buildFiles[norm] = rf.Text
				c.buildStatus = buildcheck.Inspect(c.buildFiles)
				c.mu.Unlock()
			} else {
				c.mu.Lock()
				delete(c.buildFiles, norm)
				c.buildStatus = buildcheck.Inspect(c.buildFiles)
				c.mu.Unlock()
			}
			c.refreshAllOpenJavaFiles()
		}
	}
	return nil
}

func (c *lombokController) refreshAllOpenFiles() {
	c.mu.RLock()
	paths := make([]string, 0, len(c.openFiles))
	for p := range c.openFiles {
		paths = append(paths, p)
	}
	c.mu.RUnlock()
	for _, p := range paths {
		c.refreshFileFromWorkspace(p)
	}
}

func (c *lombokController) refreshAllOpenJavaFiles() {
	c.mu.RLock()
	paths := make([]string, 0, len(c.openFiles))
	for p := range c.openFiles {
		if isJavaPath(p, "") {
			paths = append(paths, p)
		}
	}
	c.mu.RUnlock()
	for _, p := range paths {
		c.refreshFileFromWorkspace(p)
	}
}

func (c *lombokController) refreshFileFromWorkspace(relPath string) {
	if !config.IsConfigFile(relPath) && !isJavaPath(relPath, "") {
		return
	}
	rf, err := c.client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
		Path:         relPath,
		PreferBuffer: true,
		MaxBytes:     maxWorkspaceReadBytes,
	})
	if err != nil {
		return
	}
	if config.IsConfigFile(relPath) {
		c.refreshConfigFile(relPath, rf.Text)
	} else {
		c.refreshJavaFile(relPath, rf.Text)
	}
}

func (c *lombokController) refreshConfigFile(relPath, text string) {
	settings := c.currentSettings()
	var diags []pluginapi.EditorDiagnostic
	if settings.EnableDiagnostics && settings.EnableConfigSupport {
		pf := config.Parse(relPath, text)
		diags = config.Validate(pf)
	}
	_, _ = c.client.SetDiagnostics(pluginapi.SetDiagnosticsRequest{
		Path:        relPath,
		Diagnostics: diags,
	})
}

func (c *lombokController) refreshJavaFile(relPath, text string) {
	settings := c.currentSettings()
	var diags []pluginapi.EditorDiagnostic
	if settings.EnableDiagnostics {
		jf := javaparse.Parse(relPath, text)
		diags = diagnostics.AnalyzeJava(jf, diagnostics.Options{
			Settings:    settings,
			Config:      c.effectiveConfigForPath(relPath),
			BuildStatus: c.currentBuildStatus(),
		})
	}
	_, _ = c.client.SetDiagnostics(pluginapi.SetDiagnosticsRequest{
		Path:        relPath,
		Diagnostics: diags,
	})
}

// --- Language Provider Handlers ---

func (c *lombokController) handleCodeAction(req pluginapi.CodeActionProviderRequest) (pluginapi.CodeActionProviderResponse, error) {
	return codeaction.Handle(req, codeaction.Context{
		Trusted:     c.checkTrusted(),
		Settings:    c.currentSettings(),
		Config:      c.effectiveConfigForPath(req.Path),
		BuildStatus: c.currentBuildStatus(),
	}), nil
}

func (c *lombokController) handleCompletion(req pluginapi.CompletionProviderRequest) (pluginapi.CompletionProviderResponse, error) {
	if !c.currentSettings().EnableConfigSupport {
		return pluginapi.CompletionProviderResponse{}, nil
	}
	return config.Complete(req), nil
}

func (c *lombokController) handleHover(req pluginapi.HoverProviderRequest) (pluginapi.HoverProviderResponse, error) {
	settings := c.currentSettings()
	eff := c.effectiveConfigForPath(req.Path)
	return hover.Provide(req, eff, settings.EnableConfigSupport), nil
}

// --- Refactor Actions ---

func (c *lombokController) handleDelombokAnnotation(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	return c.runEditorTransform("Delombok Annotation", func(doc *pluginapi.EditorDocumentSnapshot, eff config.EffectiveConfig, settings model.Settings) (string, string, bool) {
		opts := delombok.Options{Config: eff, Settings: settings}
		res := delombok.DelombokAnnotationAtOffset(doc.Text, doc.CaretOffsetUTF8, opts)
		if !res.Changed {
			// Fallback to Delombok class at cursor if caret is on the class header rather than directly on an annotation.
			res = delombok.DelombokClassAtOffset(doc.Text, doc.CaretOffsetUTF8, opts)
		}
		return res.NewText, res.Summary, res.Changed
	})
}

func (c *lombokController) handleDelombokClass(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	return c.runEditorTransform("Delombok Class", func(doc *pluginapi.EditorDocumentSnapshot, eff config.EffectiveConfig, settings model.Settings) (string, string, bool) {
		res := delombok.DelombokClassAtOffset(doc.Text, doc.CaretOffsetUTF8, delombok.Options{Config: eff, Settings: settings})
		return res.NewText, res.Summary, res.Changed
	})
}

func (c *lombokController) handleDelombokFile(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	return c.runEditorTransform("Delombok File", func(doc *pluginapi.EditorDocumentSnapshot, eff config.EffectiveConfig, settings model.Settings) (string, string, bool) {
		res := delombok.DelombokFile(doc.Text, delombok.Options{Config: eff, Settings: settings})
		return res.NewText, res.Summary, res.Changed
	})
}

func (c *lombokController) handleLombokifyClass(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	return c.runEditorTransform("Refactor Class to Lombok", func(doc *pluginapi.EditorDocumentSnapshot, eff config.EffectiveConfig, _ model.Settings) (string, string, bool) {
		res := lombokify.LombokifyClassAtOffset(doc.Text, doc.CaretOffsetUTF8, lombokify.Options{Config: eff})
		return res.NewText, res.Summary, res.Changed
	})
}

func (c *lombokController) handleLombokifyFile(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	return c.runEditorTransform("Refactor File to Lombok", func(doc *pluginapi.EditorDocumentSnapshot, eff config.EffectiveConfig, _ model.Settings) (string, string, bool) {
		res := lombokify.LombokifyFile(doc.Text, lombokify.Options{Config: eff})
		return res.NewText, res.Summary, res.Changed
	})
}

func (c *lombokController) runEditorTransform(
	actionLabel string,
	transform func(doc *pluginapi.EditorDocumentSnapshot, eff config.EffectiveConfig, settings model.Settings) (newText, summary string, changed bool),
) (pluginapi.ActionInvokeResult, error) {
	if !c.checkTrusted() {
		msg := "Lombok refactoring is disabled in Restricted Mode."
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    "Lombok",
			Body:     msg,
			Severity: pluginapi.SeverityWarning,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}

	snap, err := c.client.ActiveDocument()
	if err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	if !snap.HasDocument || snap.Document == nil {
		msg := "No active Java editor document."
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}
	doc := snap.Document
	if !isJavaPath(doc.Path, doc.LanguageID) {
		msg := "Lombok actions apply only to Java (.java) files."
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    "Lombok",
			Body:     msg,
			Severity: pluginapi.SeverityInfo,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}
	if doc.ReadOnly {
		msg := "Cannot modify a read-only document."
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    "Lombok",
			Body:     msg,
			Severity: pluginapi.SeverityWarning,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}

	c.loadSettings()
	settings := c.currentSettings()
	eff := c.effectiveConfigForPath(doc.Path)

	newText, summary, changed := transform(doc, eff, settings)
	if !changed || newText == doc.Text {
		msg := fmt.Sprintf("%s: no applicable Lombok changes found.", actionLabel)
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    "Lombok",
			Body:     msg,
			Severity: pluginapi.SeverityInfo,
		})
		return pluginapi.ActionInvokeResult{OK: true, Message: msg}, nil
	}

	startOff := 0
	endOff := len(doc.Text)
	resp, err := c.client.ApplyEdit(pluginapi.ApplyEditRequest{
		DocumentID:      doc.ID,
		ExpectedVersion: doc.Version,
		Edits: []pluginapi.EditorTextEdit{
			{
				StartOffsetUTF8: &startOff,
				EndOffsetUTF8:   &endOff,
				Text:            newText,
			},
		},
	})
	if err != nil {
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	if !resp.Applied {
		msg := "Document changed concurrently; please retry."
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}

	if summary == "" {
		summary = actionLabel + " completed."
	}
	_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
		Title:    "Lombok",
		Body:     summary,
		Severity: pluginapi.SeveritySuccess,
	})
	return pluginapi.ActionInvokeResult{OK: true, Message: summary}, nil
}

func buildSettingsPage() pluginapi.RegisterSettingsPageRequest {
	return pluginapi.RegisterSettingsPageRequest{
		ID:          settingsPageID,
		Title:       "Tools › Lombok",
		Description: "Configure Lombok inspections, JPA/Builder pitfall diagnostics, lombok.config intelligence, and Delombok formatting.",
		Fields: []pluginapi.SettingsField{
			{
				Key:         "enable_diagnostics",
				Type:        pluginapi.FieldBool,
				Label:       "Enable Lombok Inspections",
				Description: "Analyze Java files and lombok.config files for common Lombok bugs, redundancies, and configuration errors.",
				Section:     "Inspections",
				Default:     true,
			},
			{
				Key:         "warn_jpa_entity_pitfalls",
				Type:        pluginapi.FieldBool,
				Label:       "Warn on JPA @Entity Pitfalls",
				Description: "Report warnings when @Data, @EqualsAndHashCode, or @ToString are used directly on JPA @Entity classes.",
				Section:     "Inspections",
				Default:     true,
			},
			{
				Key:         "warn_missing_dependency",
				Type:        pluginapi.FieldBool,
				Label:       "Warn When Lombok Dependency Is Missing",
				Description: "Report a warning when Lombok annotations are used in a Maven or Gradle project without org.projectlombok:lombok declared.",
				Section:     "Inspections",
				Default:     true,
			},
			{
				Key:         "enable_config_support",
				Type:        pluginapi.FieldBool,
				Label:       "Enable lombok.config Support",
				Description: "Resolve ancestor lombok.config hierarchy for Delombok, validate keys and values, and provide completions and hover documentation.",
				Section:     "Configuration",
				Default:     true,
			},
			{
				Key:         "delombok_add_generated_annotation",
				Type:        pluginapi.FieldBool,
				Label:       "Add @lombok.Generated on Delomboked Methods",
				Description: "Annotate generated methods and constructors with @lombok.Generated when not explicitly overridden by lombok.config.",
				Section:     "Delombok",
				Default:     false,
			},
			{
				Key:         "delombok_indent",
				Type:        pluginapi.FieldSelect,
				Label:       "Delombok Indentation",
				Description: "Indentation style used when generating Java code during Delombok.",
				Section:     "Delombok",
				Default:     "auto",
				Options:     []string{"auto", "2", "4", "tab"},
			},
		},
	}
}

func isJavaPath(p, langID string) bool {
	if strings.EqualFold(strings.TrimSpace(langID), "java") {
		return true
	}
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(p)), ".java")
}

func normalizePath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	slashed := strings.ReplaceAll(trimmed, "\\", "/")
	cleaned := path.Clean(slashed)
	if cleaned == "." {
		return ""
	}
	return strings.TrimPrefix(cleaned, "./")
}

func normalizeRelPath(projectRoot, p string) (string, bool) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", false
	}
	slashed := strings.ReplaceAll(trimmed, "\\", "/")
	isAbs := filepath.IsAbs(trimmed) || strings.HasPrefix(slashed, "/") || hasWindowsDrive(slashed)
	if projectRoot != "" {
		if isAbs {
			cleanRoot := filepath.Clean(projectRoot)
			cleanPath := filepath.Clean(trimmed)
			rel, err := filepath.Rel(cleanRoot, cleanPath)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				return "", false
			}
			norm := normalizePath(rel)
			if norm == "" || norm == ".." || strings.HasPrefix(norm, "../") {
				return "", false
			}
			return norm, true
		}
		norm := normalizePath(slashed)
		if norm == "" || norm == ".." || strings.HasPrefix(norm, "../") {
			return "", false
		}
		return norm, true
	}
	// No active project root: reject absolute paths and parent traversals for config inheritance.
	if isAbs {
		return "", false
	}
	norm := normalizePath(slashed)
	if norm == "" || norm == ".." || strings.HasPrefix(norm, "../") {
		return "", false
	}
	return norm, true
}

func hasWindowsDrive(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':'
}
