package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/google-java-format/internal/gjf"
)

type mockHost struct {
	mu sync.Mutex

	actions            map[string]pluginapi.CallbackHandler
	formattingProvider pluginapi.CallbackHandler
	workspaceSub       pluginapi.CallbackHandler
	settingsPage       *pluginapi.RegisterSettingsPageRequest

	settings         map[string]any
	workspaceInfo    pluginapi.WorkspaceInfoResponse
	workspaceInfoErr error
	activeDoc        pluginapi.ActiveDocumentResponse
	applyEditApplied bool
	applyEditHook    func(req pluginapi.ApplyEditRequest)
	docCmdErr        error
	docCmdOK         bool

	statusUpdates []pluginapi.SetStatusBarItemRequest
	balloons      []pluginapi.ShowBalloonRequest
	appliedEdits  []pluginapi.ApplyEditRequest
	docCommands   []string
	nextHandle    pluginapi.Handle
}

func newMockHost() *mockHost {
	return &mockHost{
		actions:  make(map[string]pluginapi.CallbackHandler),
		settings: make(map[string]any),
		workspaceInfo: pluginapi.WorkspaceInfoResponse{
			HasProject:  true,
			ProjectRoot: "/workspace/demo",
			Trusted:     true,
		},
		applyEditApplied: true,
		docCmdOK:         true,
		nextHandle:       1,
	}
}

func (m *mockHost) InvokeHost(service, method string, payload []byte, cb pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	h := m.nextHandle
	m.nextHandle++

	switch service {
	case pluginapi.ServiceActions:
		if method == pluginapi.MethodActionRegister {
			var req pluginapi.RegisterActionRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.actions[req.ID] = cb
			return h, nil, nil
		}

	case pluginapi.ServiceLanguages:
		if method == pluginapi.MethodLanguagesRegisterFormattingProvider {
			m.formattingProvider = cb
			return h, nil, nil
		}

	case pluginapi.ServiceSettings:
		switch method {
		case pluginapi.MethodSettingsRegisterPage:
			var req pluginapi.RegisterSettingsPageRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.settingsPage = &req
			return h, nil, nil
		case pluginapi.MethodSettingsGet:
			var req pluginapi.GetSettingRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			val, ok := m.settings[req.Key]
			out, _ := json.Marshal(pluginapi.GetSettingResponse{Found: ok, Value: val})
			return h, out, nil
		case pluginapi.MethodSettingsSet:
			var req pluginapi.SetSettingRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.settings[req.Key] = req.Value
			return h, nil, nil
		}

	case pluginapi.ServiceViews:
		if method == pluginapi.MethodViewSetStatusBarItem {
			var req pluginapi.SetStatusBarItemRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.statusUpdates = append(m.statusUpdates, req)
			return h, nil, nil
		}

	case pluginapi.ServiceNotifications:
		if method == pluginapi.MethodNotificationShowBalloon {
			var req pluginapi.ShowBalloonRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.balloons = append(m.balloons, req)
			return h, nil, nil
		}

	case pluginapi.ServiceWorkspace:
		switch method {
		case pluginapi.MethodWorkspaceInfo:
			if m.workspaceInfoErr != nil {
				return 0, nil, m.workspaceInfoErr
			}
			out, _ := json.Marshal(m.workspaceInfo)
			return h, out, nil
		case pluginapi.MethodWorkspaceSubscribeEvents:
			m.workspaceSub = cb
			return h, nil, nil
		}

	case pluginapi.ServiceEditor:
		switch method {
		case pluginapi.MethodEditorActiveDocument:
			out, _ := json.Marshal(m.activeDoc)
			return h, out, nil
		case pluginapi.MethodEditorApplyEdit:
			var req pluginapi.ApplyEditRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.appliedEdits = append(m.appliedEdits, req)
			if m.applyEditHook != nil {
				m.applyEditHook(req)
			}
			out, _ := json.Marshal(pluginapi.ApplyEditResponse{Applied: m.applyEditApplied, Version: req.ExpectedVersion + 1})
			return h, out, nil
		case pluginapi.MethodEditorDocumentCommand:
			var req pluginapi.DocumentCommandRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.docCommands = append(m.docCommands, req.Command)
			if m.docCmdErr != nil {
				return 0, nil, m.docCmdErr
			}
			out, _ := json.Marshal(pluginapi.DocumentCommandResponse{OK: m.docCmdOK})
			return h, out, nil
		}
	}

	return 0, nil, fmt.Errorf("unexpected host call %s.%s", service, method)
}

func (m *mockHost) invokeAction(t *testing.T, id string) pluginapi.ActionInvokeResult {
	t.Helper()
	m.mu.Lock()
	cb := m.actions[id]
	m.mu.Unlock()
	if cb == nil {
		t.Fatalf("action %q not registered", id)
	}
	in, _ := json.Marshal(pluginapi.ActionInvokeEvent{ActionID: id})
	out, err := cb(in)
	if err != nil {
		t.Fatalf("action %q returned error: %v", id, err)
	}
	var res pluginapi.ActionInvokeResult
	if len(out) > 0 {
		if err := json.Unmarshal(out, &res); err != nil {
			t.Fatalf("decode action %q result: %v", id, err)
		}
	}
	return res
}

func (m *mockHost) emitWorkspace(t *testing.T, ev pluginapi.WorkspaceEvent) {
	t.Helper()
	m.mu.Lock()
	cb := m.workspaceSub
	m.mu.Unlock()
	if cb == nil {
		t.Fatal("workspace event subscriber not registered")
	}
	in, _ := json.Marshal(ev)
	if _, err := cb(in); err != nil {
		t.Fatalf("workspace event %q failed: %v", ev.Event, err)
	}
}

func TestManifestStrictKnownFields(t *testing.T) {
	raw, err := os.ReadFile("nativeidea-plugin.yaml")
	if err != nil {
		t.Fatalf("read nativeidea-plugin.yaml: %v", err)
	}

	// Strict v0.1.4+ manifest schema with KnownFields(true) matching NativeIDEA host ParsePluginManifest.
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
		t.Fatalf("strict KnownFields(true) decode of nativeidea-plugin.yaml failed: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("unexpected trailing YAML document in nativeidea-plugin.yaml: %v", err)
	}

	if manifest.ID != pluginID || manifest.Version != pluginVersion {
		t.Fatalf("manifest id/version = (%q, %q), want (%q, %q)", manifest.ID, manifest.Version, pluginID, pluginVersion)
	}
	if len(manifest.Contributes.Actions) != 5 {
		t.Fatalf("expected 5 actions in manifest, got %d", len(manifest.Contributes.Actions))
	}
	if len(manifest.Contributes.StatusBar) != 1 || manifest.Contributes.StatusBar[0].ID != statusBarID {
		t.Fatalf("unexpected status_bar in manifest: %+v", manifest.Contributes.StatusBar)
	}
	if len(manifest.Contributes.SettingsSchema) != 1 || len(manifest.Contributes.SettingsSchema[0].Fields) != 10 {
		t.Fatalf("expected 1 settings page with 10 fields, got %+v", manifest.Contributes.SettingsSchema)
	}

	extRaw, err := os.ReadFile("nativeext.yaml")
	if err != nil {
		t.Fatalf("read nativeext.yaml: %v", err)
	}
	var extDoc struct {
		ID      string         `yaml:"id"`
		Version string         `yaml:"version"`
		Targets map[string]any `yaml:"targets"`
	}
	if err := yaml.Unmarshal(extRaw, &extDoc); err != nil {
		t.Fatalf("decode nativeext.yaml: %v", err)
	}
	if extDoc.ID != manifest.ID || extDoc.Version != manifest.Version {
		t.Fatalf("nativeext.yaml (%q, %q) != nativeidea-plugin.yaml (%q, %q)", extDoc.ID, extDoc.Version, manifest.ID, manifest.Version)
	}
	for _, tgt := range []string{"macos_arm64", "macos_x64", "linux_x64", "linux_arm64", "windows_x64", "windows_arm64"} {
		if _, ok := extDoc.Targets[tgt]; !ok {
			t.Fatalf("nativeext.yaml missing target %q", tgt)
		}
	}
}

func TestControllerActivateStatusBarAndToggleStyle(t *testing.T) {
	mh := newMockHost()
	mh.activeDoc = pluginapi.ActiveDocumentResponse{
		HasDocument: true,
		Document: &pluginapi.EditorDocumentSnapshot{
			ID:         "doc-1",
			Path:       "src/Main.java",
			LanguageID: "java",
			Version:    1,
			Text:       "class Main {}\n",
		},
	}

	ctrl := newGJFController(pluginapi.NewClient(mh), pluginapi.InitConfig{DataDir: t.TempDir()})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate failed: %v", err)
	}
	defer ctrl.deactivate()

	if len(mh.actions) != 5 {
		t.Fatalf("expected 5 registered actions, got %d", len(mh.actions))
	}
	if mh.formattingProvider == nil {
		t.Fatal("expected formatting provider to be registered")
	}
	if mh.settingsPage == nil || len(mh.settingsPage.Fields) != 10 {
		t.Fatalf("expected 10 settings fields registered, got %+v", mh.settingsPage)
	}

	if len(mh.statusUpdates) == 0 || mh.statusUpdates[len(mh.statusUpdates)-1].Text != "GJF · Google" {
		t.Fatalf("expected status bar 'GJF · Google', got %+v", mh.statusUpdates)
	}

	res := mh.invokeAction(t, actionToggleStyle)
	if !res.OK {
		t.Fatalf("toggleStyle failed: %+v", res)
	}
	if mh.settings["style"] != gjf.StyleAOSP {
		t.Fatalf("style setting = %v, want aosp", mh.settings["style"])
	}
	if mh.statusUpdates[len(mh.statusUpdates)-1].Text != "GJF · AOSP" {
		t.Fatalf("expected status bar 'GJF · AOSP', got %+v", mh.statusUpdates[len(mh.statusUpdates)-1])
	}

	// ActiveChanged syncs ev.Trusted and hides status bar on non-Java files.
	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventActiveChanged,
		ProjectRoot: "/workspace/demo",
		Trusted:     false,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-1",
			Path:       "src/Main.java",
			LanguageID: "java",
		},
	})
	if last := mh.statusUpdates[len(mh.statusUpdates)-1]; last.Text != "GJF · Restricted" {
		t.Fatalf("expected ActiveChanged to sync Trusted=false -> 'GJF · Restricted', got %+v", last)
	}

	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event: pluginapi.WorkspaceEventActiveChanged,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-2",
			Path:       "main.go",
			LanguageID: "go",
		},
	})
	if last := mh.statusUpdates[len(mh.statusUpdates)-1]; last.Text != "" || last.ActionID != "" {
		t.Fatalf("expected hidden status bar for non-Java file, got %+v", last)
	}
}

func TestControllerRestrictedModeAndFailClosedIPC(t *testing.T) {
	mh := newMockHost()
	mh.workspaceInfo = pluginapi.WorkspaceInfoResponse{
		HasProject:  true,
		ProjectRoot: "/workspace/untrusted",
		Trusted:     false,
	}
	mh.activeDoc = pluginapi.ActiveDocumentResponse{
		HasDocument: true,
		Document: &pluginapi.EditorDocumentSnapshot{
			ID:         "doc-1",
			Path:       "src/App.java",
			LanguageID: "java",
			Version:    1,
			Text:       "class App { int x=1; }\n",
		},
	}

	ctrl := newGJFController(pluginapi.NewClient(mh), pluginapi.InitConfig{DataDir: t.TempDir()})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate failed: %v", err)
	}
	defer ctrl.deactivate()

	if last := mh.statusUpdates[len(mh.statusUpdates)-1]; last.Text != "GJF · Restricted" {
		t.Fatalf("expected 'GJF · Restricted' in untrusted workspace, got %+v", last)
	}

	for _, act := range []string{actionFormatFile, actionFormatSelection, actionFixImports, actionInstallManaged} {
		res := mh.invokeAction(t, act)
		if res.OK {
			t.Fatalf("action %q succeeded in Restricted Mode, want blocked", act)
		}
		if !strings.Contains(strings.ToLower(res.Message), "restricted mode") {
			t.Fatalf("action %q message = %q, want Restricted Mode warning", act, res.Message)
		}
	}

	// FormattingProvider returns Handled=false in Restricted Mode.
	in, _ := json.Marshal(pluginapi.FormattingProviderRequest{
		Path:       "src/App.java",
		LanguageID: "java",
		Text:       "class App { int x=1; }\n",
	})
	out, err := mh.formattingProvider(in)
	if err != nil {
		t.Fatalf("formattingProvider returned unexpected error: %v", err)
	}
	var fmtResp pluginapi.FormattingProviderResponse
	if err := json.Unmarshal(out, &fmtResp); err != nil {
		t.Fatalf("decode formattingProvider response: %v", err)
	}
	if fmtResp.Handled {
		t.Fatal("formattingProvider must return Handled=false in Restricted Mode")
	}

	// P1-1: WorkspaceInfo IPC error MUST fail closed even on a fresh controller with hasProject==false!
	mhErr := newMockHost()
	mhErr.workspaceInfoErr = errors.New("host IPC unavailable")
	mhErr.activeDoc = mh.activeDoc
	ctrlErr := newGJFController(pluginapi.NewClient(mhErr), pluginapi.InitConfig{DataDir: t.TempDir()})
	if err := ctrlErr.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrlErr.deactivate()

	if trusted, restricted := ctrlErr.checkTrusted(); trusted || !restricted {
		t.Fatalf("checkTrusted() on IPC error = (trusted=%v, restricted=%v), want (false, true)", trusted, restricted)
	}
	res := mhErr.invokeAction(t, actionFormatFile)
	if res.OK {
		t.Fatalf("formatFile must fail closed on WorkspaceInfo IPC error, got %+v", res)
	}
}

func TestControllerAsyncActionsAndFormattingProviderErrorPreservesHandled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script helper test; covered by cross-platform unit tests")
	}

	tmpDir := t.TempDir()
	fakeGJF := filepath.Join(tmpDir, "fake-gjf")
	script := `#!/bin/sh
case "$*" in
  *--fix-imports-only*)
    cat | sed '/unused/d'
    ;;
  *)
    cat | sed 's/int   x=1;/int x = 1;/g'
    ;;
esac
`
	if err := os.WriteFile(fakeGJF, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	mh := newMockHost()
	mh.settings["executable_path"] = fakeGJF
	mh.activeDoc = pluginapi.ActiveDocumentResponse{
		HasDocument: true,
		Document: &pluginapi.EditorDocumentSnapshot{
			ID:              "doc-java",
			Path:            "src/Demo.java",
			LanguageID:      "java",
			Version:         3,
			Text:            "import java.util.List; // unused\nclass Demo { int   x=1; }\n",
			CaretOffsetUTF8: 45,
			Selections: []pluginapi.EditorSelection{
				{
					Anchor: pluginapi.EditorPosition{Line: 1, Column: 13},
					Head:   pluginapi.EditorPosition{Line: 1, Column: 23},
				},
			},
		},
	}

	ctrl := newGJFController(pluginapi.NewClient(mh), pluginapi.InitConfig{DataDir: tmpDir})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate failed: %v", err)
	}
	defer ctrl.deactivate()

	// 1. Async formatFile action returns promptly and applies edit with ExpectedVersion=3.
	res := mh.invokeAction(t, actionFormatFile)
	if !res.OK {
		t.Fatalf("formatFile failed: %+v", res)
	}
	ctrl.wg.Wait()
	mh.mu.Lock()
	if len(mh.appliedEdits) != 1 || mh.appliedEdits[0].ExpectedVersion != 3 {
		mh.mu.Unlock()
		t.Fatalf("unexpected appliedEdits: %+v", mh.appliedEdits)
	}
	mh.mu.Unlock()

	// 2. Async formatSelection and fixImports succeed cleanly.
	if res := mh.invokeAction(t, actionFormatSelection); !res.OK {
		t.Fatalf("formatSelection failed: %+v", res)
	}
	ctrl.wg.Wait()

	if res := mh.invokeAction(t, actionFixImports); !res.OK {
		t.Fatalf("fixImports failed: %+v", res)
	}
	ctrl.wg.Wait()

	// 3. Stale version (Applied: false) surfaces clear info notification without error.
	mh.mu.Lock()
	mh.applyEditApplied = false
	beforeBalloons := len(mh.balloons)
	mh.mu.Unlock()
	if res := mh.invokeAction(t, actionFormatFile); !res.OK {
		t.Fatalf("formatFile stale test failed: %+v", res)
	}
	ctrl.wg.Wait()
	mh.mu.Lock()
	mh.applyEditApplied = true
	if len(mh.balloons) <= beforeBalloons || mh.balloons[len(mh.balloons)-1].Title != "Format Skipped" {
		mh.mu.Unlock()
		t.Fatalf("expected 'Format Skipped' balloon on stale ExpectedVersion, got %+v", mh.balloons)
	}
	mh.mu.Unlock()

	// 4. P1-3: handleFormattingProvider returns Handled=true AND nil error when google-java-format fails,
	// so the C-ABI boundary preserves Handled=true and prevents host fallback to another formatter.
	fakeErrBin := filepath.Join(tmpDir, "fake-gjf-err")
	if err := os.WriteFile(fakeErrBin, []byte("#!/bin/sh\necho '<stdin>:1:1: error: syntax error' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mh.mu.Lock()
	mh.settings["executable_path"] = fakeErrBin
	beforeBalloons = len(mh.balloons)
	mh.mu.Unlock()

	reqBytes, _ := json.Marshal(pluginapi.FormattingProviderRequest{
		Path:       "src/Broken.java",
		LanguageID: "java",
		Version:    1,
		Text:       "broken java",
	})
	respBytes, err := mh.formattingProvider(reqBytes)
	if err != nil {
		t.Fatalf("formattingProvider must return nil error so C-ABI preserves Handled=true, got err=%v", err)
	}
	var fmtResp pluginapi.FormattingProviderResponse
	if err := json.Unmarshal(respBytes, &fmtResp); err != nil {
		t.Fatalf("decode formattingProvider resp: %v", err)
	}
	if !fmtResp.Handled || len(fmtResp.Edits) != 0 {
		t.Fatalf("expected Handled=true with 0 edits on error, got %+v", fmtResp)
	}
	mh.mu.Lock()
	if len(mh.balloons) <= beforeBalloons || mh.balloons[len(mh.balloons)-1].Severity != pluginapi.SeverityError {
		mh.mu.Unlock()
		t.Fatalf("expected error balloon notification on syntax error, got %+v", mh.balloons)
	}
	mh.mu.Unlock()
}

func TestControllerFormatOnSaveHardening(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script helper test; covered by cross-platform unit tests")
	}

	tmpDir := t.TempDir()
	counterFile := filepath.Join(tmpDir, "runs.log")
	fakeGJF := filepath.Join(tmpDir, "fake-gjf")
	script := fmt.Sprintf(`#!/bin/sh
echo x >> %q
cat | sed 's/int   x=1;/int x = 1;/g'
`, counterFile)
	if err := os.WriteFile(fakeGJF, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	runCount := func() int {
		raw, err := os.ReadFile(counterFile)
		if err != nil {
			return 0
		}
		return len(strings.Split(strings.TrimSpace(string(raw)), "\n"))
	}

	mh := newMockHost()
	mh.settings["executable_path"] = fakeGJF
	mh.settings["format_on_save"] = true
	mh.activeDoc = pluginapi.ActiveDocumentResponse{
		HasDocument: true,
		Document: &pluginapi.EditorDocumentSnapshot{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
			Version:    7,
			Text:       "class Saved { int   x=1; }\n",
		},
	}

	var nowMu sync.Mutex
	curTime := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}
	advanceNow := func(d time.Duration) {
		nowMu.Lock()
		curTime = curTime.Add(d)
		nowMu.Unlock()
	}

	ctrl := newGJFController(pluginapi.NewClient(mh), pluginapi.InitConfig{DataDir: tmpDir})
	ctrl.nowFn = getNow
	if err := ctrl.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrl.deactivate()

	// 1. Deduplication right after handleFormattingProvider (host Actions on Save -> Reformat Code):
	// handleDocumentSaved must NOT spawn a second JVM!
	reqBytes, _ := json.Marshal(pluginapi.FormattingProviderRequest{
		Path:       "src/Saved.java",
		LanguageID: "java",
		Version:    7,
		Text:       "class Saved { int   x=1; }\n",
	})
	if _, err := mh.formattingProvider(reqBytes); err != nil {
		t.Fatal(err)
	}
	runsAfterProvider := runCount()
	if runsAfterProvider != 1 {
		t.Fatalf("expected 1 run from formattingProvider, got %d", runsAfterProvider)
	}
	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventDocumentSaved,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
			Version:    8,
			Text:       "class Saved { int x = 1; }\n",
		},
	})
	ctrl.wg.Wait()
	if got := runCount(); got != runsAfterProvider {
		t.Fatalf("handleDocumentSaved ran duplicate JVM after formattingProvider: runs=%d, want %d", got, runsAfterProvider)
	}

	// 2. Cross-tab switch mid-format: active tab switches to doc-other before DocCmdSave ->
	// must NOT call DocCmdSave and must NOT leave stale lastSavedHashByID["doc-save"].
	mh.mu.Lock()
	mh.applyEditHook = func(_ pluginapi.ApplyEditRequest) {
		// Simulate user switching tabs right after ApplyEdit, before DocCmdSave.
		mh.activeDoc = pluginapi.ActiveDocumentResponse{
			HasDocument: true,
			Document: &pluginapi.EditorDocumentSnapshot{
				ID:         "doc-other",
				Path:       "src/Other.java",
				LanguageID: "java",
			},
		}
	}
	mh.mu.Unlock()

	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventDocumentSaved,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
			Version:    9,
			Text:       "class Saved { int   x=1; }\n",
		},
	})
	ctrl.wg.Wait()

	mh.mu.Lock()
	mh.applyEditHook = nil
	if len(mh.docCommands) != 0 {
		mh.mu.Unlock()
		t.Fatalf("cross-tab switch must NOT invoke DocCmdSave on wrong tab, got %v", mh.docCommands)
	}
	mh.mu.Unlock()
	ctrl.mu.RLock()
	if _, stale := ctrl.lastSavedHashByID["doc-save"]; stale {
		ctrl.mu.RUnlock()
		t.Fatal("stale lastSavedHashByID left behind after skipped cross-tab save")
	}
	ctrl.mu.RUnlock()

	// 3. DocCmdSave error clears lastSavedHashByID["doc-save"] cleanly.
	mh.mu.Lock()
	mh.activeDoc = pluginapi.ActiveDocumentResponse{
		HasDocument: true,
		Document: &pluginapi.EditorDocumentSnapshot{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
		},
	}
	mh.docCmdErr = errors.New("save failed")
	mh.mu.Unlock()

	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventDocumentSaved,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
			Version:    10,
			Text:       "class Saved { int   x=1; }\n",
		},
	})
	ctrl.wg.Wait()

	ctrl.mu.RLock()
	if _, stale := ctrl.lastSavedHashByID["doc-save"]; stale {
		ctrl.mu.RUnlock()
		t.Fatal("lastSavedHashByID must be cleared when DocCmdSave fails")
	}
	ctrl.mu.RUnlock()

	// 4. Auto-save circuit breaker: after an auto-save succeeds, a conflicting save with
	// different text within the 2s cooldown window is skipped (zero infinite loop), and
	// resumes once clock advances past 2s.
	advanceNow(5 * time.Second)
	mh.mu.Lock()
	mh.docCmdErr = nil
	mh.docCommands = nil
	mh.mu.Unlock()

	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventDocumentSaved,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
			Version:    11,
			Text:       "class Saved { int   x=1; }\n",
		},
	})
	ctrl.wg.Wait()

	mh.mu.Lock()
	if len(mh.docCommands) != 1 {
		mh.mu.Unlock()
		t.Fatalf("expected 1 DocCmdSave, got %v", mh.docCommands)
	}
	mh.mu.Unlock()

	// Simulate conflicting host save action modifying text again 200ms later -> blocked by 2s circuit breaker!
	advanceNow(200 * time.Millisecond)
	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventDocumentSaved,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
			Version:    12,
			Text:       "class Saved { /* rearranged */ int   x=1; }\n",
		},
	})
	ctrl.wg.Wait()

	mh.mu.Lock()
	if len(mh.docCommands) != 1 {
		mh.mu.Unlock()
		t.Fatalf("circuit breaker failed: expected still 1 DocCmdSave within cooldown, got %v", mh.docCommands)
	}
	mh.mu.Unlock()

	// Once cooldown elapses (>2s), formatting on save resumes normally.
	advanceNow(3 * time.Second)
	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventDocumentSaved,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
			Version:    13,
			Text:       "class Saved { /* later */ int   x=1; }\n",
		},
	})
	ctrl.wg.Wait()

	mh.mu.Lock()
	if len(mh.docCommands) != 2 {
		mh.mu.Unlock()
		t.Fatalf("expected 2nd DocCmdSave after cooldown elapsed, got %v", mh.docCommands)
	}
	mh.mu.Unlock()
}

func TestControllerInstallManagedActionAndEmptyDataDir(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("META-INF/MANIFEST.MF")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, "Manifest-Version: 1.0\r\nMain-Class: "+gjf.ExpectedJARMainClass+"\r\n")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	jarBytes := buf.Bytes()
	jarSum := sha256.Sum256(jarBytes)
	jarSHA := hex.EncodeToString(jarSum[:])

	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v2.0.0",
				"assets": []map[string]any{
					{
						"name":                 "google-java-format-2.0.0-all-deps.jar",
						"browser_download_url": srv.URL + "/jar",
						"size":                 len(jarBytes),
					},
				},
			})
			return
		}
		_, _ = w.Write(jarBytes)
	}))
	defer srv.Close()
	srvURL, _ := url.Parse(srv.URL)
	testHost := srvURL.Hostname()

	dataDir := t.TempDir()
	mh := newMockHost()
	ctrl := newGJFController(pluginapi.NewClient(mh), pluginapi.InitConfig{DataDir: dataDir})
	ctrl.installer = &gjf.Installer{
		ManagedDir:    dataDir,
		ReleaseURL:    srv.URL + "/latest",
		HTTPClient:    gjf.NewSecureHTTPClient(10*time.Second, srv.Client().Transport, testHost),
		AllowedHosts:  []string{testHost},
		TrustedSHA256: map[string]string{"2.0.0": jarSHA},
	}
	if err := ctrl.activate(); err != nil {
		t.Fatal(err)
	}

	res := mh.invokeAction(t, actionInstallManaged)
	if !res.OK {
		t.Fatalf("installManaged failed: %+v", res)
	}
	ctrl.wg.Wait()
	ctrl.deactivate()

	latest, ok := gjf.FindLatestManagedJAR(dataDir)
	if !ok || latest.Version != "2.0.0" {
		t.Fatalf("expected managed JAR 2.0.0 installed, got (%+v, %v)", latest, ok)
	}

	// P2-1: When dataDir is empty (no /tmp fallback), installManaged refuses cleanly.
	mhNoDir := newMockHost()
	ctrlNoDir := newGJFController(pluginapi.NewClient(mhNoDir), pluginapi.InitConfig{})
	ctrlNoDir.dataDir = ""
	if err := ctrlNoDir.activate(); err != nil {
		t.Fatal(err)
	}
	defer ctrlNoDir.deactivate()
	resNoDir := mhNoDir.invokeAction(t, actionInstallManaged)
	if resNoDir.OK {
		t.Fatalf("expected installManaged to fail cleanly when dataDir is empty, got %+v", resNoDir)
	}
}
