package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

	settings      map[string]any
	workspaceInfo pluginapi.WorkspaceInfoResponse
	activeDoc     pluginapi.ActiveDocumentResponse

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
		nextHandle: 1,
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
			out, _ := json.Marshal(pluginapi.ApplyEditResponse{Applied: true, Version: req.ExpectedVersion + 1})
			return h, out, nil
		case pluginapi.MethodEditorDocumentCommand:
			var req pluginapi.DocumentCommandRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.docCommands = append(m.docCommands, req.Command)
			out, _ := json.Marshal(pluginapi.DocumentCommandResponse{OK: true})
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

	// Verify nativeext.yaml matches ID/version and defines all 6 desktop targets.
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

	// Toggle Google -> AOSP.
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

	// Switching to a non-Java file hides the indicator cleanly.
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

func TestControllerRestrictedModeBlocksExecutionAndDownloads(t *testing.T) {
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
}

func TestControllerFormatActionsFormattingProviderAndFormatOnSave(t *testing.T) {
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
	mh.settings["format_on_save"] = true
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

	// 1. Format File action applies minimal edit.
	res := mh.invokeAction(t, actionFormatFile)
	if !res.OK {
		t.Fatalf("formatFile failed: %+v", res)
	}
	if len(mh.appliedEdits) != 1 || mh.appliedEdits[0].ExpectedVersion != 3 {
		t.Fatalf("unexpected appliedEdits: %+v", mh.appliedEdits)
	}

	// 2. Format Selection action succeeds.
	res = mh.invokeAction(t, actionFormatSelection)
	if !res.OK {
		t.Fatalf("formatSelection failed: %+v", res)
	}

	// 3. Fix Imports Only action removes unused import line.
	res = mh.invokeAction(t, actionFixImports)
	if !res.OK {
		t.Fatalf("fixImports failed: %+v", res)
	}

	// 4. Native Reformat Code (FormattingProvider) returns minimal LanguageTextEdit.
	reqBytes, _ := json.Marshal(pluginapi.FormattingProviderRequest{
		Path:       "src/Demo.java",
		LanguageID: "java",
		Version:    4,
		Text:       "class Demo { int   x=1; }\n",
	})
	respBytes, err := mh.formattingProvider(reqBytes)
	if err != nil {
		t.Fatalf("formattingProvider failed: %v", err)
	}
	var fmtResp pluginapi.FormattingProviderResponse
	if err := json.Unmarshal(respBytes, &fmtResp); err != nil {
		t.Fatalf("decode formattingProvider resp: %v", err)
	}
	if !fmtResp.Handled || len(fmtResp.Edits) != 1 {
		t.Fatalf("expected Handled=true with 1 edit, got %+v", fmtResp)
	}

	// 5. Format on Save triggers async edit + save without infinite loop.
	beforeEdits := len(mh.appliedEdits)
	mh.emitWorkspace(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventDocumentSaved,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:         "doc-save",
			Path:       "src/Saved.java",
			LanguageID: "java",
			Version:    7,
			Text:       "class Saved { int   x=1; }\n",
		},
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mh.mu.Lock()
		nEdits := len(mh.appliedEdits)
		nCmds := len(mh.docCommands)
		mh.mu.Unlock()
		if nEdits > beforeEdits && nCmds > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mh.mu.Lock()
	afterEdits := len(mh.appliedEdits)
	docCmds := append([]string(nil), mh.docCommands...)
	mh.mu.Unlock()
	if afterEdits != beforeEdits+1 {
		t.Fatalf("format_on_save applied %d edits, want 1", afterEdits-beforeEdits)
	}
	if len(docCmds) != 1 || docCmds[0] != pluginapi.DocCmdSave {
		t.Fatalf("format_on_save docCommands = %v, want [%s]", docCmds, pluginapi.DocCmdSave)
	}

	// Re-emitting document_saved with the formatted text must NOT re-trigger save.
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
	mh.mu.Lock()
	finalCmds := len(mh.docCommands)
	mh.mu.Unlock()
	if finalCmds != 1 {
		t.Fatalf("format_on_save triggered loop: docCommands=%d, want 1", finalCmds)
	}
}

func TestControllerInstallManagedAction(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("META-INF/MANIFEST.MF")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, "Manifest-Version: 1.0\n")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	jarBytes := buf.Bytes()

	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.25.2",
				"assets": []map[string]any{
					{
						"name":                 "google-java-format-1.25.2-all-deps.jar",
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

	dataDir := t.TempDir()
	mh := newMockHost()
	ctrl := newGJFController(pluginapi.NewClient(mh), pluginapi.InitConfig{DataDir: dataDir})
	ctrl.installer = &gjf.Installer{
		ManagedDir: dataDir,
		ReleaseURL: srv.URL + "/latest",
		HTTPClient: gjf.NewSecureHTTPClient(10*time.Second, srv.Client().Transport),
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
	if !ok || latest.Version != "1.25.2" {
		t.Fatalf("expected managed JAR 1.25.2 installed, got (%+v, %v)", latest, ok)
	}
}
