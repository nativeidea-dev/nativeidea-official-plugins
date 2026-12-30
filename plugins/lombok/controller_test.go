package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/diagnostics"
)

type mockHost struct {
	mu sync.Mutex

	actions            map[string]pluginapi.CallbackHandler
	codeActionProvider pluginapi.CallbackHandler
	completionProvider pluginapi.CallbackHandler
	hoverProvider      pluginapi.CallbackHandler
	workspaceSub       pluginapi.CallbackHandler
	settingsPage       *pluginapi.RegisterSettingsPageRequest
	toolWindowCalls    int

	settings         map[string]any
	workspaceInfo    pluginapi.WorkspaceInfoResponse
	workspaceInfoErr error
	workspaceFiles   map[string]string
	activeDoc        pluginapi.ActiveDocumentResponse
	applyEditApplied bool

	diagnosticsByPath map[string][]pluginapi.EditorDiagnostic
	balloons          []pluginapi.ShowBalloonRequest
	appliedEdits      []pluginapi.ApplyEditRequest
	nextHandle        pluginapi.Handle
}

func newMockHost() *mockHost {
	return &mockHost{
		actions:           make(map[string]pluginapi.CallbackHandler),
		settings:          make(map[string]any),
		workspaceFiles:    make(map[string]string),
		diagnosticsByPath: make(map[string][]pluginapi.EditorDiagnostic),
		workspaceInfo: pluginapi.WorkspaceInfoResponse{
			HasProject:  true,
			ProjectRoot: "/workspace/demo",
			Trusted:     true,
		},
		applyEditApplied: true,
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

	case pluginapi.ServiceViews:
		if method == pluginapi.MethodViewRegisterToolWindow {
			m.toolWindowCalls++
			return h, nil, nil
		}

	case pluginapi.ServiceLanguages:
		switch method {
		case pluginapi.MethodLanguagesRegisterCodeActionProvider:
			m.codeActionProvider = cb
			return h, nil, nil
		case pluginapi.MethodLanguagesRegisterCompletionProvider:
			m.completionProvider = cb
			return h, nil, nil
		case pluginapi.MethodLanguagesRegisterHoverProvider:
			m.hoverProvider = cb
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

	case pluginapi.ServiceNotifications:
		if method == pluginapi.MethodNotificationShowBalloon {
			var req pluginapi.ShowBalloonRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.balloons = append(m.balloons, req)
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
			out, _ := json.Marshal(pluginapi.ApplyEditResponse{
				Applied: m.applyEditApplied,
				Version: req.ExpectedVersion + 1,
			})
			return h, out, nil
		case pluginapi.MethodEditorSetDiagnostics:
			var req pluginapi.SetDiagnosticsRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			m.diagnosticsByPath[req.Path] = req.Diagnostics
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
		case pluginapi.MethodWorkspaceFindFiles:
			var req pluginapi.WorkspaceFindFilesRequest
			_ = json.Unmarshal(payload, &req)
			var files []string
			for p := range m.workspaceFiles {
				for _, g := range req.IncludeGlobs {
					base := filepath.Base(p)
					if base == filepath.Base(g) || p == g {
						files = append(files, p)
						break
					}
				}
			}
			out, _ := json.Marshal(pluginapi.WorkspaceFindFilesResponse{Files: files})
			return h, out, nil
		case pluginapi.MethodWorkspaceReadFile:
			var req pluginapi.WorkspaceReadFileRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return 0, nil, err
			}
			txt, ok := m.workspaceFiles[req.Path]
			if !ok {
				return 0, nil, os.ErrNotExist
			}
			out, _ := json.Marshal(pluginapi.WorkspaceReadFileResponse{Path: req.Path, Text: txt})
			return h, out, nil
		case pluginapi.MethodWorkspaceSubscribeEvents:
			m.workspaceSub = cb
			return h, nil, nil
		}
	}

	return h, nil, nil
}

func (m *mockHost) invokeAction(t *testing.T, id string) pluginapi.ActionInvokeResult {
	t.Helper()
	m.mu.Lock()
	cb := m.actions[id]
	m.mu.Unlock()
	if cb == nil {
		t.Fatalf("action %q not registered", id)
	}
	raw, _ := json.Marshal(pluginapi.ActionInvokeEvent{ActionID: id})
	out, err := cb(raw)
	if err != nil {
		t.Fatalf("action %q error: %v", id, err)
	}
	var res pluginapi.ActionInvokeResult
	_ = json.Unmarshal(out, &res)
	return res
}

func (m *mockHost) sendWorkspaceEvent(t *testing.T, ev pluginapi.WorkspaceEvent) {
	t.Helper()
	m.mu.Lock()
	cb := m.workspaceSub
	m.mu.Unlock()
	if cb == nil {
		t.Fatal("workspace subscription not registered")
	}
	raw, _ := json.Marshal(ev)
	if _, err := cb(raw); err != nil {
		t.Fatalf("workspace event error: %v", err)
	}
}

func TestManifestConsistencyAndNoSidebarToolWindow(t *testing.T) {
	pluginRaw, err := os.ReadFile("nativeidea-plugin.yaml")
	if err != nil {
		t.Fatalf("read nativeidea-plugin.yaml: %v", err)
	}
	extRaw, err := os.ReadFile("nativeext.yaml")
	if err != nil {
		t.Fatalf("read nativeext.yaml: %v", err)
	}

	var pManifest struct {
		ID          string `yaml:"id"`
		Name        string `yaml:"name"`
		Version     string `yaml:"version"`
		Icon        string `yaml:"icon"`
		Contributes struct {
			Actions []struct {
				ID string `yaml:"id"`
			} `yaml:"actions"`
			ToolWindows    []any `yaml:"tool_windows"`
			SettingsSchema []struct {
				ID     string `yaml:"id"`
				Fields []struct {
					Key string `yaml:"key"`
				} `yaml:"fields"`
			} `yaml:"settings_schema"`
		} `yaml:"contributes"`
	}
	if err := yaml.Unmarshal(pluginRaw, &pManifest); err != nil {
		t.Fatalf("unmarshal nativeidea-plugin.yaml: %v", err)
	}
	var eManifest struct {
		ID      string `yaml:"id"`
		Name    string `yaml:"name"`
		Version string `yaml:"version"`
		Targets map[string]struct {
			Path string `yaml:"path"`
		} `yaml:"targets"`
	}
	if err := yaml.Unmarshal(extRaw, &eManifest); err != nil {
		t.Fatalf("unmarshal nativeext.yaml: %v", err)
	}

	if pManifest.ID != pluginID || eManifest.ID != pluginID {
		t.Fatalf("ID mismatch: plugin=%q ext=%q const=%q", pManifest.ID, eManifest.ID, pluginID)
	}
	if pManifest.Version != pluginVersion || eManifest.Version != pluginVersion {
		t.Fatalf("Version mismatch: plugin=%q ext=%q const=%q", pManifest.Version, eManifest.Version, pluginVersion)
	}
	if len(pManifest.Contributes.ToolWindows) != 0 {
		t.Fatalf("Lombok plugin must NOT declare sidebar tool_windows, found %d", len(pManifest.Contributes.ToolWindows))
	}
	if len(eManifest.Targets) != 6 {
		t.Fatalf("expected 6 targets in nativeext.yaml, got %d", len(eManifest.Targets))
	}
	if _, err := os.Stat(pManifest.Icon); err != nil {
		t.Fatalf("manifest icon %q missing: %v", pManifest.Icon, err)
	}

	host := newMockHost()
	ctrl := newLombokController(pluginapi.NewClient(host), pluginapi.InitConfig{PluginID: pluginID, Version: pluginVersion})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	if host.toolWindowCalls != 0 {
		t.Fatalf("expected 0 RegisterToolWindow calls, got %d", host.toolWindowCalls)
	}
	for _, a := range pManifest.Contributes.Actions {
		if _, ok := host.actions[a.ID]; !ok {
			t.Errorf("manifest action %q not registered by controller", a.ID)
		}
	}
	if host.settingsPage == nil || host.settingsPage.ID != settingsPageID {
		t.Fatalf("settings page not registered")
	}
	if len(pManifest.Contributes.SettingsSchema) != 1 || len(pManifest.Contributes.SettingsSchema[0].Fields) != len(host.settingsPage.Fields) {
		t.Fatalf("settings schema field count mismatch")
	}
}

func TestControllerEndToEndWorkflowAndReactivity(t *testing.T) {
	host := newMockHost()
	javaPath := "src/main/java/com/acme/User.java"
	javaSrc := `package com.acme;

import jakarta.persistence.Entity;
import lombok.Data;
import lombok.extern.slf4j.Slf4j;

@Entity
@Data
@Slf4j
public class User {
    private String name;
}
`
	host.workspaceFiles["pom.xml"] = `<project><dependencies></dependencies></project>`
	host.workspaceFiles["lombok.config"] = "lombok.log.fieldName = auditLog\nlombok.accessors.chain = true\n"
	host.workspaceFiles[javaPath] = javaSrc
	host.workspaceInfo.OpenDocuments = []pluginapi.WorkspaceDocumentInfo{
		{ID: "doc1", Path: javaPath, LanguageID: "java", Version: 1},
	}

	ctrl := newLombokController(pluginapi.NewClient(host), pluginapi.InitConfig{PluginID: pluginID, Version: pluginVersion})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// Cold-start should have published diagnostics for missing dependency + JPA @Data.
	diags := host.diagnosticsByPath[javaPath]
	var foundJPA, foundMissingDep bool
	for _, d := range diags {
		if d.Code == diagnostics.CodeJPAData {
			foundJPA = true
		}
		if d.Code == diagnostics.CodeMissingDependency {
			foundMissingDep = true
		}
	}
	if !foundJPA || !foundMissingDep {
		t.Fatalf("expected JPA @Data and missing dependency diagnostics, got %+v", diags)
	}

	// Updating pom.xml with Lombok should immediately clear missing-dependency warning on open Java files.
	newPom := `<project><dependencies><dependency><groupId>org.projectlombok</groupId><artifactId>lombok</artifactId></dependency></dependencies></project>`
	host.workspaceFiles["pom.xml"] = newPom
	host.sendWorkspaceEvent(t, pluginapi.WorkspaceEvent{
		Event: pluginapi.WorkspaceEventDocumentSaved,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:   "pom",
			Path: "pom.xml",
			Text: newPom,
		},
	})
	for _, d := range host.diagnosticsByPath[javaPath] {
		if d.Code == diagnostics.CodeMissingDependency {
			t.Fatalf("expected missing dependency diagnostic cleared after updating pom.xml")
		}
	}

	// Trigger Delombok Class action and verify lombok.config settings (auditLog + chain=true) were respected!
	host.activeDoc = pluginapi.ActiveDocumentResponse{
		HasDocument: true,
		Document: &pluginapi.EditorDocumentSnapshot{
			ID:              "doc1",
			Path:            javaPath,
			LanguageID:      "java",
			Version:         2,
			Text:            javaSrc,
			CaretOffsetUTF8: strings.Index(javaSrc, "class User"),
		},
	}
	res := host.invokeAction(t, actionDelombokClass)
	if !res.OK {
		t.Fatalf("Delombok class action failed: %+v", res)
	}
	if len(host.appliedEdits) != 1 {
		t.Fatalf("expected 1 applied edit, got %d", len(host.appliedEdits))
	}
	newJava := host.appliedEdits[0].Edits[0].Text
	if !strings.Contains(newJava, "Logger auditLog = LoggerFactory.getLogger(User.class);") {
		t.Fatalf("expected lombok.config log.fieldName=auditLog honored:\n%s", newJava)
	}
	if !strings.Contains(newJava, "public User setName(String name)") || !strings.Contains(newJava, "return this;") {
		t.Fatalf("expected lombok.config accessors.chain=true honored:\n%s", newJava)
	}

	// Verify lombok.config completion & hover providers work over host callback JSON.
	compIn, _ := json.Marshal(pluginapi.CompletionProviderRequest{
		Path:   "lombok.config",
		Line:   0,
		Column: 16,
		Text:   "lombok.accessors",
	})
	compOut, err := host.completionProvider(compIn)
	if err != nil {
		t.Fatalf("completion provider error: %v", err)
	}
	var compResp pluginapi.CompletionProviderResponse
	_ = json.Unmarshal(compOut, &compResp)
	if len(compResp.Items) == 0 {
		t.Fatal("expected lombok.config completions")
	}

	hovIn, _ := json.Marshal(pluginapi.HoverProviderRequest{
		Path:       javaPath,
		LanguageID: "java",
		Line:       8, // @Slf4j line
		Column:     2,
		Text:       javaSrc,
	})
	hovOut, err := host.hoverProvider(hovIn)
	if err != nil {
		t.Fatalf("hover provider error: %v", err)
	}
	var hovResp pluginapi.HoverProviderResponse
	_ = json.Unmarshal(hovOut, &hovResp)
	if !hovResp.Handled || !strings.Contains(hovResp.Markdown, "auditLog") {
		t.Fatalf("expected Java @Slf4j hover mentioning auditLog, got %+v", hovResp)
	}
}

func TestControllerRestrictedModeAndReadOnlyAndRace(t *testing.T) {
	host := newMockHost()
	host.workspaceInfo.Trusted = false
	javaSrc := "import lombok.Getter;\n@Getter\npublic class A { private int x; }\n"
	host.activeDoc = pluginapi.ActiveDocumentResponse{
		HasDocument: true,
		Document: &pluginapi.EditorDocumentSnapshot{
			ID:         "d1",
			Path:       "A.java",
			LanguageID: "java",
			Version:    1,
			Text:       javaSrc,
		},
	}

	ctrl := newLombokController(pluginapi.NewClient(host), pluginapi.InitConfig{PluginID: pluginID, Version: pluginVersion})
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	res := host.invokeAction(t, actionDelombokFile)
	if res.OK || !strings.Contains(res.Message, "Restricted Mode") {
		t.Fatalf("expected Restricted Mode rejection, got %+v", res)
	}
	if len(host.appliedEdits) != 0 {
		t.Fatalf("expected 0 edits in Restricted Mode")
	}

	// Fail closed when WorkspaceInfo() returns an IPC error (both actions and code actions!).
	host.workspaceInfo.Trusted = true
	host.workspaceInfoErr = os.ErrPermission
	resErr := host.invokeAction(t, actionDelombokFile)
	if resErr.OK || !strings.Contains(resErr.Message, "Restricted Mode") {
		t.Fatalf("expected fail-closed Restricted Mode on WorkspaceInfo error, got %+v", resErr)
	}
	caResp, err := ctrl.handleCodeAction(pluginapi.CodeActionProviderRequest{
		Path:       "A.java",
		LanguageID: "java",
		Range:      pluginapi.EditorRange{Start: pluginapi.EditorPosition{Line: 1, Column: 1}, End: pluginapi.EditorPosition{Line: 1, Column: 3}},
		Text:       javaSrc,
	})
	if err != nil {
		t.Fatalf("handleCodeAction error: %v", err)
	}
	for _, a := range caResp.Actions {
		if a.Edit != nil {
			t.Fatalf("code action %s must fail-closed (no Edit) when WorkspaceInfo fails", a.ID)
		}
	}
	host.workspaceInfoErr = nil

	// Out-of-workspace absolute path and '..' traversal must NOT inherit workspace lombok.config.
	host.workspaceFiles["lombok.config"] = "lombok.accessors.chain = true\nlombok.log.fieldName = rootSecretLog\n"
	host.sendWorkspaceEvent(t, pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventProjectOpened,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
	})
	outsideCfg := ctrl.effectiveConfigForPath("/other/project/Foo.java")
	if outsideCfg.AccessorsChain || outsideCfg.LogFieldName != "log" {
		t.Fatalf("out-of-workspace path inherited workspace lombok.config: %+v", outsideCfg)
	}
	travCfg := ctrl.effectiveConfigForPath("../other/Foo.java")
	if travCfg.AccessorsChain || travCfg.LogFieldName != "log" {
		t.Fatalf("parent traversal path inherited workspace lombok.config: %+v", travCfg)
	}
	insideCfg := ctrl.effectiveConfigForPath("/workspace/demo/src/Foo.java")
	if !insideCfg.AccessorsChain || insideCfg.LogFieldName != "rootSecretLog" {
		t.Fatalf("in-workspace path failed to inherit workspace lombok.config: %+v", insideCfg)
	}

	// Mark doc read-only, ensure refusal.
	host.activeDoc.Document.ReadOnly = true
	resRO := host.invokeAction(t, actionLombokifyFile)
	if resRO.OK || !strings.Contains(resRO.Message, "read-only") {
		t.Fatalf("expected read-only rejection, got %+v", resRO)
	}

	// Concurrent workspace events + hover/completion/codeaction calls under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = ctrl.handleHover(pluginapi.HoverProviderRequest{
				Path:       "A.java",
				LanguageID: "java",
				Line:       1,
				Column:     2,
				Text:       javaSrc,
			})
			_, _ = ctrl.handleCompletion(pluginapi.CompletionProviderRequest{
				Path:   "lombok.config",
				Line:   0,
				Column: 6,
				Text:   "lombok",
			})
			_, _ = ctrl.handleCodeAction(pluginapi.CodeActionProviderRequest{
				Path:       "A.java",
				LanguageID: "java",
				Range:      pluginapi.EditorRange{Start: pluginapi.EditorPosition{Line: 1, Column: 1}, End: pluginapi.EditorPosition{Line: 1, Column: 3}},
				Text:       javaSrc,
			})
		}()
	}
	wg.Wait()
}
