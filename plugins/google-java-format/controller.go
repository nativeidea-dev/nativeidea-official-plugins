package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/google-java-format/internal/gjf"
)

const (
	pluginID      = "nativeidea.google-java-format"
	pluginName    = "google-java-format"
	pluginVersion = "0.1.0"

	// Workbench action IDs contributed in nativeidea-plugin.yaml.
	actionFormatFile      = "nativeidea.google-java-format.formatFile"
	actionFormatSelection = "nativeidea.google-java-format.formatSelection"
	actionFixImports      = "nativeidea.google-java-format.fixImports"
	actionToggleStyle     = "nativeidea.google-java-format.toggleStyle"
	actionInstallManaged  = "nativeidea.google-java-format.installManaged"

	formatterProviderID = "nativeidea.google-java-format.formatter"
	statusBarID         = "nativeidea.google-java-format.status"
	settingsPageID      = "google-java-format"

	recentFormatWindow = 5 * time.Second
	autoSaveCooldown   = 2 * time.Second
)

type docCancelEntry struct {
	seq    uint64
	cancel context.CancelFunc
}

type recentFormatEntry struct {
	hash string
	at   time.Time
}

type gjfController struct {
	client    *pluginapi.Client
	initCfg   pluginapi.InitConfig
	dataDir   string
	runner    *gjf.Runner
	installer *gjf.Installer

	rootCtx     context.Context
	rootCancel  context.CancelFunc
	lifecycleMu sync.Mutex // guards deactivated flag + wg.Add(1); never held across I/O or mu
	deactivated bool
	wg          sync.WaitGroup

	installing atomic.Bool
	nowFn      func() time.Time // injectable clock for deterministic cooldown tests

	// mu protects all in-memory controller state.
	// INVARIANT: NEVER hold mu across any c.client.* (invoke_host) call or blocking I/O.
	mu                    sync.RWMutex
	active                bool
	settings              gjf.Settings
	hasProject            bool
	workspaceTrusted      bool
	activeDocPath         string
	activeDocLang         string
	lastStatusSent        bool
	lastStatusReq         pluginapi.SetStatusBarItemRequest
	lastSavedHashByID     map[string]string
	lastAutoSaveAtByID    map[string]time.Time
	recentFormattedByPath map[string]recentFormatEntry
	docFormatSeq          uint64
	docFormatCancels      map[string]docCancelEntry
}

func newGJFController(client *pluginapi.Client, initCfg pluginapi.InitConfig) *gjfController {
	dataDir := strings.TrimSpace(initCfg.DataDir)
	if dataDir == "" {
		if base, err := os.UserConfigDir(); err == nil && strings.TrimSpace(base) != "" {
			dataDir = filepath.Join(base, "nativeidea", "plugins", pluginID)
		}
	}

	rootCtx, rootCancel := context.WithCancel(context.Background())

	return &gjfController{
		client:                client,
		initCfg:               initCfg,
		dataDir:               dataDir,
		runner:                gjf.NewRunner(dataDir),
		installer:             gjf.NewInstaller(dataDir),
		rootCtx:               rootCtx,
		rootCancel:            rootCancel,
		nowFn:                 time.Now,
		settings:              gjf.DefaultSettings(),
		lastSavedHashByID:     make(map[string]string),
		lastAutoSaveAtByID:    make(map[string]time.Time),
		recentFormattedByPath: make(map[string]recentFormatEntry),
		docFormatCancels:      make(map[string]docCancelEntry),
	}
}

func (c *gjfController) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *gjfController) context() context.Context {
	c.lifecycleMu.Lock()
	ctx := c.rootCtx
	c.lifecycleMu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (c *gjfController) startAsync(fn func(ctx context.Context)) bool {
	c.lifecycleMu.Lock()
	if c.deactivated {
		c.lifecycleMu.Unlock()
		return false
	}
	ctx := c.rootCtx
	c.wg.Add(1)
	c.lifecycleMu.Unlock()

	go func() {
		defer c.wg.Done()
		fn(ctx)
	}()
	return true
}

func (c *gjfController) beginDocFormat(parent context.Context, docID string) (context.Context, context.CancelFunc, uint64) {
	ctx, cancel := context.WithCancel(parent)
	if docID == "" {
		return ctx, cancel, 0
	}
	c.mu.Lock()
	prev, hadPrev := c.docFormatCancels[docID]
	c.docFormatSeq++
	seq := c.docFormatSeq
	c.docFormatCancels[docID] = docCancelEntry{seq: seq, cancel: cancel}
	c.mu.Unlock()
	if hadPrev && prev.cancel != nil {
		prev.cancel()
	}
	return ctx, cancel, seq
}

func (c *gjfController) endDocFormat(docID string, seq uint64, cancel context.CancelFunc) {
	if cancel != nil {
		cancel()
	}
	if docID == "" || seq == 0 {
		return
	}
	c.mu.Lock()
	if cur, ok := c.docFormatCancels[docID]; ok && cur.seq == seq {
		delete(c.docFormatCancels, docID)
	}
	c.mu.Unlock()
}

func (c *gjfController) cancelDocFormat(docID string) {
	if docID == "" {
		return
	}
	c.mu.Lock()
	prev, ok := c.docFormatCancels[docID]
	if ok {
		delete(c.docFormatCancels, docID)
	}
	c.mu.Unlock()
	if ok && prev.cancel != nil {
		prev.cancel()
	}
}

func normalizeDocPathKey(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(trimmed))
}

func (c *gjfController) recordRecentFormatted(path, text string) {
	key := normalizeDocPathKey(path)
	if key == "" {
		return
	}
	now := c.now()
	h := textHash(text)
	c.mu.Lock()
	c.recentFormattedByPath[key] = recentFormatEntry{hash: h, at: now}
	// Prune stale entries to keep map bounded.
	if len(c.recentFormattedByPath) > 64 {
		for k, entry := range c.recentFormattedByPath {
			if now.Sub(entry.at) > recentFormatWindow {
				delete(c.recentFormattedByPath, k)
			}
		}
	}
	c.mu.Unlock()
}

func (c *gjfController) wasRecentlyFormatted(path, hash string) bool {
	key := normalizeDocPathKey(path)
	if key == "" || hash == "" {
		return false
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.recentFormattedByPath[key]
	if !ok {
		return false
	}
	if now.Sub(entry.at) > recentFormatWindow {
		delete(c.recentFormattedByPath, key)
		return false
	}
	if entry.hash == hash {
		delete(c.recentFormattedByPath, key)
		return true
	}
	return false
}

func (c *gjfController) activate() error {
	c.lifecycleMu.Lock()
	if c.deactivated {
		c.rootCtx, c.rootCancel = context.WithCancel(context.Background())
		c.deactivated = false
	}
	c.lifecycleMu.Unlock()

	// 1. Register declarative Settings page (mirrors nativeidea-plugin.yaml settings_schema).
	if _, err := c.client.RegisterSettingsPage(settingsPageRequest()); err != nil {
		return err
	}

	// 2. Register all workbench actions.
	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          actionFormatFile,
		Title:       "google-java-format: Format Java File",
		Menu:        "Code",
		EditorOnly:  true,
		Description: "Format the active Java file using google-java-format",
		Keywords:    []string{"google-java-format", "java", "format", "reformat", "gjf"},
	}, c.handleFormatFileAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          actionFormatSelection,
		Title:       "google-java-format: Format Selection",
		Menu:        "Code",
		EditorOnly:  true,
		Description: "Format the selected Java code range using google-java-format",
		Keywords:    []string{"google-java-format", "java", "format", "selection", "range", "gjf"},
	}, c.handleFormatSelectionAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          actionFixImports,
		Title:       "google-java-format: Optimize Java Imports",
		Menu:        "Code",
		EditorOnly:  true,
		Description: "Sort and remove unused Java imports using google-java-format (--fix-imports-only)",
		Keywords:    []string{"google-java-format", "java", "imports", "optimize", "sort", "gjf"},
	}, c.handleFixImportsAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          actionToggleStyle,
		Title:       "google-java-format: Switch Style (Google / AOSP)",
		Menu:        "Code",
		Description: "Toggle google-java-format indentation style between Google (2 spaces) and AOSP (4 spaces)",
		Keywords:    []string{"google-java-format", "java", "style", "google", "aosp", "gjf"},
	}, c.handleToggleStyleAction); err != nil {
		return err
	}

	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          actionInstallManaged,
		Title:       "google-java-format: Download / Update Managed JAR",
		Menu:        "Tools",
		Description: "Download or update the verified google-java-format all-deps JAR into the plugin data directory",
		Keywords:    []string{"google-java-format", "java", "download", "install", "update", "jar", "gjf"},
	}, c.handleInstallManagedAction); err != nil {
		return err
	}

	// 3. Register Java Formatting Provider so standard Reformat Code (Cmd/Ctrl+Alt+L)
	// and NativeIDEA Actions-on-Save Reformat automatically delegate to google-java-format.
	if _, err := c.client.RegisterFormattingProvider(pluginapi.RegisterFormattingProviderRequest{
		ID:        formatterProviderID,
		Languages: []string{"java"},
		Priority:  100,
	}, c.handleFormattingProvider); err != nil {
		return err
	}

	// 4. Subscribe to workspace/document lifecycle events for status bar updates & format_on_save.
	if _, err := c.client.SubscribeWorkspaceEvents(pluginapi.SubscribeWorkspaceEventsRequest{
		Events: []string{
			pluginapi.WorkspaceEventProjectOpened,
			pluginapi.WorkspaceEventProjectClosed,
			pluginapi.WorkspaceEventDocumentOpened,
			pluginapi.WorkspaceEventDocumentSaved,
			pluginapi.WorkspaceEventDocumentClosed,
			pluginapi.WorkspaceEventActiveChanged,
		},
	}, c.handleWorkspaceEvent); err != nil {
		return err
	}

	c.mu.Lock()
	c.active = true
	c.mu.Unlock()

	c.reloadSettings()
	c.refreshWorkspaceAndActiveDoc()
	c.updateStatusBar()
	return nil
}

func (c *gjfController) deactivate() {
	c.lifecycleMu.Lock()
	c.deactivated = true
	cancel := c.rootCancel
	c.lifecycleMu.Unlock()

	c.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(c.docFormatCancels))
	for _, entry := range c.docFormatCancels {
		if entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
		}
	}
	clear(c.docFormatCancels)
	c.mu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	if cancel != nil {
		cancel()
	}
	c.wg.Wait()

	c.mu.Lock()
	c.active = false
	c.lastStatusSent = false
	clear(c.lastSavedHashByID)
	clear(c.lastAutoSaveAtByID)
	clear(c.recentFormattedByPath)
	c.mu.Unlock()
}

func settingsPageRequest() pluginapi.RegisterSettingsPageRequest {
	return pluginapi.RegisterSettingsPageRequest{
		ID:          settingsPageID,
		Title:       "Tools › google-java-format",
		Description: "Configure Google / AOSP Java code style, import/Javadoc/string options, Format on Save, and custom google-java-format or JDK paths.",
		Fields: []pluginapi.SettingsField{
			{
				Key:         "enabled",
				Type:        pluginapi.FieldBool,
				Label:       "Enable google-java-format",
				Description: "Delegate Java formatting (including Reformat Code) to google-java-format.",
				Section:     "General",
				Default:     true,
			},
			{
				Key:         "style",
				Type:        pluginapi.FieldSelect,
				Label:       "Code Style",
				Description: "Google Java Style uses 2-space indentation; AOSP Style uses 4-space indentation (--aosp).",
				Section:     "General",
				Default:     gjf.StyleGoogle,
				Options:     []string{gjf.StyleGoogle, gjf.StyleAOSP},
			},
			{
				Key:         "format_on_save",
				Type:        pluginapi.FieldBool,
				Label:       "Format Java Files on Save (Post-Save Fallback)",
				Description: "Recommended: use NativeIDEA Settings › Tools › Actions on Save › Reformat Code, which runs google-java-format pre-save via the native formatting provider. Enable this toggle only if you want post-save Java formatting independently.",
				Section:     "General",
				Default:     false,
			},
			{
				Key:         "skip_sorting_imports",
				Type:        pluginapi.FieldBool,
				Label:       "Skip Sorting Imports (--skip-sorting-imports)",
				Description: "Do not reorder import statements when formatting or optimizing imports.",
				Section:     "Formatting Options",
				Default:     false,
			},
			{
				Key:         "skip_removing_unused_imports",
				Type:        pluginapi.FieldBool,
				Label:       "Skip Removing Unused Imports (--skip-removing-unused-imports)",
				Description: "Retain unused import statements when formatting or optimizing imports.",
				Section:     "Formatting Options",
				Default:     false,
			},
			{
				Key:         "skip_reflowing_long_strings",
				Type:        pluginapi.FieldBool,
				Label:       "Skip Reflowing Long Strings (--skip-reflowing-long-strings)",
				Description: "Do not split or reflow long string literals across lines.",
				Section:     "Formatting Options",
				Default:     false,
			},
			{
				Key:         "skip_javadoc_formatting",
				Type:        pluginapi.FieldBool,
				Label:       "Skip Formatting Javadoc (--skip-javadoc-formatting)",
				Description: "Leave Javadoc comment blocks untouched during formatting.",
				Section:     "Formatting Options",
				Default:     false,
			},
			{
				Key:         "executable_path",
				Type:        pluginapi.FieldFilePath,
				Label:       "Custom Executable or JAR Path",
				Description: "Optional path to a google-java-format binary or google-java-format-*-all-deps.jar. Leave empty to use the managed JAR or system PATH.",
				Placeholder: "Leave empty for managed JAR or PATH",
				Section:     "Runtime",
				Default:     "",
			},
			{
				Key:         "java_path",
				Type:        pluginapi.FieldFilePath,
				Label:       "Custom Java Path",
				Description: "Optional path to a java executable (JDK 17+ recommended). Defaults to JAVA_HOME or PATH.",
				Placeholder: "Defaults to JAVA_HOME/bin/java or PATH",
				Section:     "Runtime",
				Default:     "",
			},
			{
				Key:         "timeout_seconds",
				Type:        pluginapi.FieldNumber,
				Label:       "Execution Timeout (seconds)",
				Description: "Maximum time to wait for google-java-format to finish formatting a file.",
				Section:     "Runtime",
				Default:     gjf.DefaultTimeoutSeconds,
				Min:         gjf.MinTimeoutSeconds,
				Max:         gjf.MaxTimeoutSeconds,
				Step:        1,
			},
		},
	}
}

func (c *gjfController) reloadSettings() gjf.Settings {
	s := gjf.DefaultSettings()
	if v, ok := c.readBoolSetting("enabled"); ok {
		s.Enabled = v
	}
	if v, ok := c.readStringSetting("style"); ok {
		s.Style = v
	}
	if v, ok := c.readBoolSetting("skip_sorting_imports"); ok {
		s.SkipSortingImports = v
	}
	if v, ok := c.readBoolSetting("skip_removing_unused_imports"); ok {
		s.SkipRemovingUnusedImports = v
	}
	if v, ok := c.readBoolSetting("skip_reflowing_long_strings"); ok {
		s.SkipReflowingLongStrings = v
	}
	if v, ok := c.readBoolSetting("skip_javadoc_formatting"); ok {
		s.SkipJavadocFormatting = v
	}
	if v, ok := c.readBoolSetting("format_on_save"); ok {
		s.FormatOnSave = v
	}
	if v, ok := c.readStringSetting("executable_path"); ok {
		s.ExecutablePath = v
	}
	if v, ok := c.readStringSetting("java_path"); ok {
		s.JavaPath = v
	}
	if v, ok := c.readIntSetting("timeout_seconds"); ok {
		s.TimeoutSeconds = v
	}
	s = s.Normalize()
	c.mu.Lock()
	c.settings = s
	c.mu.Unlock()
	return s
}

func (c *gjfController) readBoolSetting(key string) (bool, bool) {
	resp, err := c.client.GetSetting(key)
	if err != nil || !resp.Found {
		return false, false
	}
	switch v := resp.Value.(type) {
	case bool:
		return v, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		return b, err == nil
	default:
		return false, false
	}
}

func (c *gjfController) readStringSetting(key string) (string, bool) {
	resp, err := c.client.GetSetting(key)
	if err != nil || !resp.Found {
		return "", false
	}
	v, ok := resp.Value.(string)
	return v, ok
}

func (c *gjfController) readIntSetting(key string) (int, bool) {
	resp, err := c.client.GetSetting(key)
	if err != nil || !resp.Found {
		return 0, false
	}
	switch v := resp.Value.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return int(math.Round(v)), true
	case int:
		return v, true
	case int64:
		return int(v), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	default:
		return 0, false
	}
}

func (c *gjfController) refreshWorkspaceAndActiveDoc() {
	if info, err := c.client.WorkspaceInfo(); err == nil {
		c.mu.Lock()
		c.hasProject = info.HasProject
		c.workspaceTrusted = info.Trusted
		for _, doc := range info.OpenDocuments {
			if doc.ID == info.ActiveDocumentID {
				c.activeDocPath = doc.Path
				c.activeDocLang = doc.LanguageID
				break
			}
		}
		c.mu.Unlock()
	}
	if active, err := c.client.ActiveDocument(); err == nil && active.HasDocument && active.Document != nil {
		c.mu.Lock()
		c.activeDocPath = active.Document.Path
		c.activeDocLang = active.Document.LanguageID
		c.mu.Unlock()
	}
}

// checkTrusted queries current host workspace trust state.
// It fails closed whenever WorkspaceInfo() IPC fails or when an open workspace
// is untrusted (Restricted Mode).
func (c *gjfController) checkTrusted() (trusted bool, restricted bool) {
	info, err := c.client.WorkspaceInfo()
	if err != nil {
		// Fail closed on IPC error: never assume trust when host state is unknown.
		return false, true
	}
	c.mu.Lock()
	c.hasProject = info.HasProject
	c.workspaceTrusted = info.Trusted
	c.mu.Unlock()
	if info.HasProject && !info.Trusted {
		return false, true
	}
	return true, false
}

func isJavaDocument(path, languageID string) bool {
	if strings.EqualFold(strings.TrimSpace(languageID), "java") {
		return true
	}
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(path)), ".java")
}

func (c *gjfController) updateStatusBar() {
	c.mu.RLock()
	settings := c.settings
	isJava := isJavaDocument(c.activeDocPath, c.activeDocLang)
	restricted := c.hasProject && !c.workspaceTrusted
	lastSent := c.lastStatusSent
	lastReq := c.lastStatusReq
	c.mu.RUnlock()

	var req pluginapi.SetStatusBarItemRequest
	if !isJava {
		req = pluginapi.SetStatusBarItemRequest{
			ID:       statusBarID,
			Text:     "",
			Tooltip:  "",
			ActionID: "",
		}
	} else if restricted {
		req = pluginapi.SetStatusBarItemRequest{
			ID:       statusBarID,
			Text:     "GJF · Restricted",
			Tooltip:  "google-java-format is disabled in Restricted Mode until this workspace is trusted",
			ActionID: actionToggleStyle,
		}
	} else if !settings.Enabled {
		req = pluginapi.SetStatusBarItemRequest{
			ID:       statusBarID,
			Text:     "GJF · Off",
			Tooltip:  "google-java-format is disabled in Settings",
			ActionID: actionToggleStyle,
		}
	} else {
		styleLabel := gjf.StyleLabel(settings.Style)
		req = pluginapi.SetStatusBarItemRequest{
			ID:       statusBarID,
			Text:     "GJF · " + styleLabel,
			Tooltip:  fmt.Sprintf("google-java-format (%s style) — click to switch Google / AOSP style", styleLabel),
			ActionID: actionToggleStyle,
		}
	}

	if lastSent && req == lastReq {
		return
	}
	if _, err := c.client.SetStatusBarItem(req); err == nil {
		c.mu.Lock()
		c.lastStatusSent = true
		c.lastStatusReq = req
		c.mu.Unlock()
	}
}

func (c *gjfController) notify(severity, title, body string) {
	_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
		Title:    title,
		Body:     body,
		Severity: severity,
	})
}

func (c *gjfController) notifyFormatError(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	if errors.Is(err, gjf.ErrFormatterNotFound) {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:       "google-java-format Not Found",
			Body:        err.Error(),
			Severity:    pluginapi.SeverityWarning,
			ActionLabel: "Download Managed JAR",
			ActionID:    actionInstallManaged,
		})
		return
	}
	title := "google-java-format Failed"
	switch {
	case errors.Is(err, gjf.ErrJavaNotFound):
		title = "Java Runtime Not Found"
	case errors.Is(err, gjf.ErrUnsupportedJDK):
		title = "Unsupported JDK Version"
	case errors.Is(err, gjf.ErrSyntaxError):
		title = "Java Syntax Error"
	}
	c.notify(pluginapi.SeverityError, title, err.Error())
}

// --- Native Formatting Provider (Reformat Code Cmd/Ctrl+Alt+L & Actions on Save) ---

func (c *gjfController) handleFormattingProvider(req pluginapi.FormattingProviderRequest) (pluginapi.FormattingProviderResponse, error) {
	settings := c.reloadSettings()
	if !settings.Enabled {
		return pluginapi.FormattingProviderResponse{Handled: false}, nil
	}
	if !isJavaDocument(req.Path, req.LanguageID) {
		return pluginapi.FormattingProviderResponse{Handled: false}, nil
	}
	if trusted, _ := c.checkTrusted(); !trusted {
		return pluginapi.FormattingProviderResponse{Handled: false}, nil
	}

	formatReq := gjf.FormatRequest{
		Source:   req.Text,
		Settings: settings,
		Mode:     gjf.ModeFullFile,
	}
	if req.Range != nil {
		off, length, ok := gjf.SelectionToUTF16Span(req.Text, *req.Range)
		if !ok {
			return pluginapi.FormattingProviderResponse{Handled: true}, nil
		}
		formatReq.Mode = gjf.ModeSelection
		formatReq.SelOffsetUTF16 = off
		formatReq.SelLengthUTF16 = length
	}

	res, err := c.runner.Format(c.context(), formatReq)
	if err != nil {
		// Notify the user and return Handled=true with nil error so the C-ABI boundary
		// serializes Handled=true and the host does NOT fall back to a conflicting formatter.
		c.notifyFormatError(err)
		return pluginapi.FormattingProviderResponse{Handled: true}, nil
	}
	if !res.Changed {
		c.recordRecentFormatted(req.Path, req.Text)
		return pluginapi.FormattingProviderResponse{Handled: true}, nil
	}

	c.recordRecentFormatted(req.Path, res.Formatted)
	edits := gjf.ComputeLanguageTextEdits(req.Text, res.Formatted)
	return pluginapi.FormattingProviderResponse{
		Handled: true,
		Edits:   edits,
	}, nil
}

// --- Workbench Action Handlers ---

func (c *gjfController) handleFormatFileAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	return c.runEditorFormatAction(gjf.ModeFullFile)
}

func (c *gjfController) handleFormatSelectionAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	return c.runEditorFormatAction(gjf.ModeSelection)
}

func (c *gjfController) handleFixImportsAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	return c.runEditorFormatAction(gjf.ModeFixImportsOnly)
}

func (c *gjfController) runEditorFormatAction(mode gjf.FormatMode) (pluginapi.ActionInvokeResult, error) {
	settings := c.reloadSettings()
	if !settings.Enabled {
		msg := "google-java-format is currently disabled in Settings."
		c.notify(pluginapi.SeverityInfo, "google-java-format Disabled", msg)
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}
	if trusted, _ := c.checkTrusted(); !trusted {
		msg := "google-java-format is blocked in Restricted Mode. Trust this workspace to run external formatters."
		c.notify(pluginapi.SeverityWarning, "Restricted Mode", msg)
		c.updateStatusBar()
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}

	active, err := c.client.ActiveDocument()
	if err != nil || !active.HasDocument || active.Document == nil {
		msg := "Open a Java (.java) file to run google-java-format."
		c.notify(pluginapi.SeverityInfo, "No Active Editor", msg)
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}
	doc := *active.Document
	if !isJavaDocument(doc.Path, doc.LanguageID) {
		msg := "google-java-format only applies to Java (.java) files."
		c.notify(pluginapi.SeverityInfo, "Not a Java File", msg)
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}
	if doc.ReadOnly {
		msg := "Cannot format a read-only document."
		c.notify(pluginapi.SeverityWarning, "Read-Only Document", msg)
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}

	req := gjf.FormatRequest{
		Source:   doc.Text,
		Settings: settings,
		Mode:     mode,
	}

	if mode == gjf.ModeSelection {
		rng, hasSel := gjf.SelectionToRange(doc.Selections)
		if !hasSel {
			msg := "Select a range of Java code before running Format Selection."
			c.notify(pluginapi.SeverityInfo, "No Selection", msg)
			return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
		}
		off, length, ok := gjf.SelectionToUTF16Span(doc.Text, rng)
		if !ok {
			return pluginapi.ActionInvokeResult{OK: true, Message: "Empty selection"}, nil
		}
		req.SelOffsetUTF16 = off
		req.SelLengthUTF16 = length
	}

	started := c.startAsync(func(rootCtx context.Context) {
		docCtx, cancel, seq := c.beginDocFormat(rootCtx, doc.ID)
		defer c.endDocFormat(doc.ID, seq, cancel)

		res, err := c.runner.Format(docCtx, req)
		if err != nil {
			if docCtx.Err() == nil {
				c.notifyFormatError(err)
			}
			return
		}
		if docCtx.Err() != nil {
			return
		}
		if !res.Changed {
			c.recordRecentFormatted(doc.Path, doc.Text)
			return
		}

		applied, applyErr := c.applyMinimalEditorEdit(&doc, res.Formatted)
		if applyErr != nil {
			c.notify(pluginapi.SeverityError, "Failed to Apply Format Edit", applyErr.Error())
			return
		}
		if !applied {
			c.notify(pluginapi.SeverityInfo, "Format Skipped", "Document changed while google-java-format was running; re-run to format the latest buffer.")
			return
		}

		c.recordRecentFormatted(doc.Path, res.Formatted)
		c.updateStatusBar()
	})
	if !started {
		return pluginapi.ActionInvokeResult{OK: false, Message: "Plugin is deactivating"}, nil
	}
	return pluginapi.ActionInvokeResult{OK: true, Message: "Formatting..."}, nil
}

func (c *gjfController) applyMinimalEditorEdit(doc *pluginapi.EditorDocumentSnapshot, formatted string) (bool, error) {
	startByte, endByte, replacement, changed := gjf.ComputeMinimalDiff(doc.Text, formatted)
	if !changed {
		return false, nil
	}
	nextCaret := gjf.AdjustCaretOffset(doc.CaretOffsetUTF8, startByte, endByte, len(replacement), len(formatted))
	resp, err := c.client.ApplyEdit(pluginapi.ApplyEditRequest{
		DocumentID:      doc.ID,
		ExpectedVersion: doc.Version,
		Edits: []pluginapi.EditorTextEdit{
			{
				StartOffsetUTF8: &startByte,
				EndOffsetUTF8:   &endByte,
				Text:            replacement,
			},
		},
		CaretOffsetUTF8: &nextCaret,
		RevealCaret:     false,
	})
	if err != nil {
		return false, err
	}
	return resp.Applied, nil
}

func (c *gjfController) handleToggleStyleAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	settings := c.reloadSettings()
	nextStyle := gjf.StyleAOSP
	if settings.Style == gjf.StyleAOSP {
		nextStyle = gjf.StyleGoogle
	}
	if err := c.client.SetSetting("style", nextStyle); err != nil {
		c.notify(pluginapi.SeverityError, "Failed to Switch Style", err.Error())
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, nil
	}
	c.mu.Lock()
	c.settings.Style = nextStyle
	c.mu.Unlock()
	c.updateStatusBar()

	label := gjf.StyleLabel(nextStyle)
	indent := "2-space"
	if nextStyle == gjf.StyleAOSP {
		indent = "4-space"
	}
	msg := fmt.Sprintf("Switched google-java-format style to %s (%s indentation).", label, indent)
	c.notify(pluginapi.SeverityInfo, "google-java-format Style", msg)
	return pluginapi.ActionInvokeResult{OK: true, Message: msg}, nil
}

func (c *gjfController) handleInstallManagedAction(_ pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	if trusted, _ := c.checkTrusted(); !trusted {
		msg := "Downloading managed tools is blocked in Restricted Mode. Trust this workspace first."
		c.notify(pluginapi.SeverityWarning, "Restricted Mode", msg)
		c.updateStatusBar()
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}
	if strings.TrimSpace(c.dataDir) == "" {
		msg := "Managed JAR download is unavailable because no plugin data directory is configured. Set Executable Path in Settings instead."
		c.notify(pluginapi.SeverityError, "Managed Storage Unavailable", msg)
		return pluginapi.ActionInvokeResult{OK: false, Message: msg}, nil
	}
	if !c.installing.CompareAndSwap(false, true) {
		msg := "A google-java-format JAR download is already in progress."
		c.notify(pluginapi.SeverityInfo, "Download In Progress", msg)
		return pluginapi.ActionInvokeResult{OK: true, Message: msg}, nil
	}

	c.notify(pluginapi.SeverityInfo, "google-java-format", fmt.Sprintf("Downloading verified google-java-format %s all-deps JAR from GitHub Releases...", gjf.PinnedDefaultVersion))

	started := c.startAsync(func(ctx context.Context) {
		defer c.installing.Store(false)
		installed, err := c.installer.InstallLatest(ctx, gjf.InstallOptions{})
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				c.notify(pluginapi.SeverityError, "Managed JAR Download Failed", err.Error())
			}
			return
		}
		c.notify(
			pluginapi.SeveritySuccess,
			"google-java-format Installed",
			fmt.Sprintf("Installed verified google-java-format %s into plugin managed storage.", installed.Version),
		)
	})
	if !started {
		c.installing.Store(false)
		return pluginapi.ActionInvokeResult{OK: false, Message: "Plugin is deactivating"}, nil
	}
	return pluginapi.ActionInvokeResult{OK: true, Message: "Download started"}, nil
}

// --- Workspace Events (Status Bar + Format on Save) ---

func (c *gjfController) handleWorkspaceEvent(ev pluginapi.WorkspaceEvent) error {
	switch ev.Event {
	case pluginapi.WorkspaceEventProjectOpened:
		c.mu.Lock()
		c.hasProject = strings.TrimSpace(ev.ProjectRoot) != ""
		c.workspaceTrusted = ev.Trusted
		clear(c.lastSavedHashByID)
		clear(c.lastAutoSaveAtByID)
		clear(c.recentFormattedByPath)
		c.mu.Unlock()
		c.reloadSettings()
		c.updateStatusBar()

	case pluginapi.WorkspaceEventProjectClosed:
		c.mu.Lock()
		c.hasProject = false
		c.workspaceTrusted = false
		c.activeDocPath = ""
		c.activeDocLang = ""
		clear(c.lastSavedHashByID)
		clear(c.lastAutoSaveAtByID)
		clear(c.recentFormattedByPath)
		c.mu.Unlock()
		c.updateStatusBar()

	case pluginapi.WorkspaceEventActiveChanged, pluginapi.WorkspaceEventDocumentOpened:
		c.mu.Lock()
		if strings.TrimSpace(ev.ProjectRoot) != "" {
			c.hasProject = true
			c.workspaceTrusted = ev.Trusted
		}
		if ev.Document != nil {
			c.activeDocPath = ev.Document.Path
			c.activeDocLang = ev.Document.LanguageID
		} else if ev.Event == pluginapi.WorkspaceEventActiveChanged {
			c.activeDocPath = ""
			c.activeDocLang = ""
		}
		c.mu.Unlock()
		c.reloadSettings()
		c.updateStatusBar()

	case pluginapi.WorkspaceEventDocumentClosed:
		if strings.TrimSpace(ev.ProjectRoot) != "" {
			c.mu.Lock()
			c.hasProject = true
			c.workspaceTrusted = ev.Trusted
			c.mu.Unlock()
		}
		if ev.Document != nil {
			c.cancelDocFormat(ev.Document.ID)
			c.mu.Lock()
			delete(c.lastSavedHashByID, ev.Document.ID)
			delete(c.lastAutoSaveAtByID, ev.Document.ID)
			delete(c.recentFormattedByPath, normalizeDocPathKey(ev.Document.Path))
			c.mu.Unlock()
		}

	case pluginapi.WorkspaceEventDocumentSaved:
		if strings.TrimSpace(ev.ProjectRoot) != "" {
			c.mu.Lock()
			c.hasProject = true
			c.workspaceTrusted = ev.Trusted
			c.mu.Unlock()
		}
		c.handleDocumentSaved(ev)
	}
	return nil
}

func (c *gjfController) handleDocumentSaved(ev pluginapi.WorkspaceEvent) {
	if ev.Document == nil || ev.Document.ReadOnly || ev.Document.TextOmitted {
		return
	}
	if !isJavaDocument(ev.Document.Path, ev.Document.LanguageID) {
		return
	}
	if strings.TrimSpace(ev.ProjectRoot) != "" && !ev.Trusted {
		return
	}

	settings := c.reloadSettings()
	if !settings.Enabled || !settings.FormatOnSave {
		return
	}
	if trusted, _ := c.checkTrusted(); !trusted {
		return
	}

	docID := ev.Document.ID
	docPath := ev.Document.Path
	docVersion := ev.Document.Version
	docText := ev.Document.Text
	savedHash := textHash(docText)

	// 1. Skip if native host Actions on Save -> Reformat Code already formatted this exact text
	// via handleFormattingProvider just before save.
	if c.wasRecentlyFormatted(docPath, savedHash) {
		return
	}

	now := c.now()
	c.mu.Lock()
	// 2. Skip the follow-up save triggered by our own auto-save.
	if c.lastSavedHashByID[docID] == savedHash {
		delete(c.lastSavedHashByID, docID)
		c.mu.Unlock()
		return
	}
	// 3. Per-doc auto-save circuit breaker (max 1 auto-save per autoSaveCooldown window)
	// so conflicting host save actions can never create an infinite save loop.
	if lastAt, ok := c.lastAutoSaveAtByID[docID]; ok && now.Sub(lastAt) < autoSaveCooldown {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	c.startAsync(func(rootCtx context.Context) {
		docCtx, cancel, seq := c.beginDocFormat(rootCtx, docID)
		defer c.endDocFormat(docID, seq, cancel)

		res, err := c.runner.Format(docCtx, gjf.FormatRequest{
			Source:   docText,
			Settings: settings,
			Mode:     gjf.ModeFullFile,
		})
		if err != nil {
			if docCtx.Err() == nil {
				c.notifyFormatError(err)
			}
			return
		}
		if docCtx.Err() != nil || !res.Changed {
			return
		}

		startByte, endByte, replacement, changed := gjf.ComputeMinimalDiff(docText, res.Formatted)
		if !changed {
			return
		}

		applyResp, err := c.client.ApplyEdit(pluginapi.ApplyEditRequest{
			DocumentID:      docID,
			ExpectedVersion: docVersion,
			Edits: []pluginapi.EditorTextEdit{
				{
					StartOffsetUTF8: &startByte,
					EndOffsetUTF8:   &endByte,
					Text:            replacement,
				},
			},
			RevealCaret: false,
		})
		if err != nil || !applyResp.Applied {
			return
		}

		// Verify docID is STILL the active tab before issuing DocCmdSave so we NEVER
		// accidentally save a different file if the user switched tabs mid-format.
		active, activeErr := c.client.ActiveDocument()
		if activeErr != nil || !active.HasDocument || active.Document == nil || active.Document.ID != docID {
			return
		}

		formattedHash := textHash(res.Formatted)
		saveTime := c.now()
		c.mu.Lock()
		c.lastSavedHashByID[docID] = formattedHash
		c.lastAutoSaveAtByID[docID] = saveTime
		c.mu.Unlock()

		cmdResp, cmdErr := c.client.DocumentCommand(pluginapi.DocCmdSave)
		if cmdErr != nil || !cmdResp.OK {
			c.mu.Lock()
			if c.lastSavedHashByID[docID] == formattedHash {
				delete(c.lastSavedHashByID, docID)
			}
			c.mu.Unlock()
		}
	})
}

func textHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
