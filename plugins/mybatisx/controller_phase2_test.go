package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/assets"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/generator"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/smartjpa"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/sqllog"
)

func TestPhase2EndToEndSmartJPASQLLogGeneratorFormatterHoverFileIcons(t *testing.T) {
	files := sampleSpringMyBatisProject()
	files[".sqlformat.yml"] = "keyword_case: upper\nindent_width: 4\ndialect: mysql\n"
	host := newMockHost("/workspace/demo", true, files)
	host.openDocs = []pluginapi.WorkspaceDocumentInfo{
		{ID: "d1", Path: "module-a/src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java", Version: 1},
		{ID: "d2", Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml", Version: 1},
	}

	ctrl := newMybatisXController(pluginapi.NewClient(host))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// === 1. File Icon Overrides (idempotent + style & toggle reactive) ===
	if len(host.fileIconCalls) != 1 {
		t.Fatalf("expected 1 initial file icon override call, got %d", len(host.fileIconCalls))
	}
	ic0 := host.fileIconCalls[0]
	if ic0.Namespace != fileIconsNamespace {
		t.Fatalf("namespace = %q, want %q", ic0.Namespace, fileIconsNamespace)
	}
	if ic0.PathIcons["module-a/src/main/java/com/example/mapper/UserMapper.java"] != "mapper" {
		t.Fatalf("missing mapper icon override: %+v", ic0.PathIcons)
	}
	if ic0.PathIcons["module-a/src/main/resources/mapper/UserMapper.xml"] != "xml" {
		t.Fatalf("missing xml icon override: %+v", ic0.PathIcons)
	}
	if ic0.Icons["mapper"].SVG != assets.MapperBirdSVG || ic0.Icons["xml"].SVG != assets.StatementBirdSVG {
		t.Fatalf("expected bird SVGs by default")
	}

	// Unchanged document event should NOT emit a redundant SetFileIconOverrides call.
	evBytes, _ := json.Marshal(pluginapi.WorkspaceEvent{
		Event: pluginapi.WorkspaceEventDocumentChanged,
		Document: &pluginapi.WorkspaceEventDocument{
			ID:   "d2",
			Path: "module-a/src/main/resources/mapper/UserMapper.xml",
			Text: files["module-a/src/main/resources/mapper/UserMapper.xml"],
		},
	})
	if _, err := host.wsEventCB(evBytes); err != nil {
		t.Fatalf("wsEventCB: %v", err)
	}
	if len(host.fileIconCalls) != 1 {
		t.Fatalf("expected idempotent file icon overrides (still 1 call), got %d", len(host.fileIconCalls))
	}

	// Switching icon_style to classic updates file icons.
	host.settings["icon_style"] = "classic"
	activeEv, _ := json.Marshal(pluginapi.WorkspaceEvent{Event: pluginapi.WorkspaceEventActiveChanged})
	_, _ = host.wsEventCB(activeEv)
	if len(host.fileIconCalls) != 2 || host.fileIconCalls[1].Icons["mapper"].SVG != assets.MapperClassicSVG {
		t.Fatalf("expected classic icon update, got %d calls", len(host.fileIconCalls))
	}

	// Disabling enable_file_icons clears PathIcons.
	host.settings["enable_file_icons"] = false
	_, _ = host.wsEventCB(activeEv)
	if len(host.fileIconCalls) != 3 || len(host.fileIconCalls[2].PathIcons) != 0 {
		t.Fatalf("expected cleared file icons when disabled, got %+v", host.fileIconCalls[len(host.fileIconCalls)-1])
	}
	host.settings["enable_file_icons"] = true
	host.settings["icon_style"] = "bird"
	_, _ = host.wsEventCB(activeEv)

	// === 2. SmartJPA Completion + CodeAction + Command ===
	mapperWithStub := strings.Replace(
		files["module-a/src/main/java/com/example/mapper/UserMapper.java"],
		"default int defaultMethod() { return 1; }",
		"selectByUserNameContainingOrderByIdDesc\n    default int defaultMethod() { return 1; }",
		1,
	)
	stubLine := strings.Count(mapperWithStub[:strings.Index(mapperWithStub, "selectByUserNameContainingOrderByIdDesc")], "\n")

	compReq, _ := json.Marshal(pluginapi.CompletionProviderRequest{
		Path:       "module-a/src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java",
		Line:       stubLine,
		Column:     len("    selectByUserNameContainingOrderByIdDesc"),
		Text:       mapperWithStub,
	})
	compRaw, err := host.compCB(compReq)
	if err != nil {
		t.Fatalf("compCB: %v", err)
	}
	var compResp pluginapi.CompletionProviderResponse
	_ = json.Unmarshal(compRaw, &compResp)
	if len(compResp.Items) == 0 || !strings.Contains(compResp.Items[0].InsertText, `List<User> selectByUserNameContainingOrderByIdDesc(@Param("userName") String userName);`) {
		t.Fatalf("expected SmartJPA signature completion, got %+v", compResp.Items)
	}

	// Trigger SmartJPA command action.
	host.activeDoc = &pluginapi.EditorDocumentSnapshot{
		ID:         "d1",
		Path:       "module-a/src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java",
		Text:       mapperWithStub,
		Caret:      pluginapi.EditorPosition{Line: stubLine, Column: 8},
	}
	actRaw, err := host.actions[actionSmartJPAGenerate]([]byte(`{}`))
	if err != nil {
		t.Fatalf("smartJpaGenerate action: %v", err)
	}
	var actRes pluginapi.ActionInvokeResult
	_ = json.Unmarshal(actRaw, &actRes)
	if !actRes.OK || len(host.appliedEdit) == 0 {
		t.Fatalf("smartJpaGenerate failed: %+v", actRes)
	}
	lastEdit := host.appliedEdit[len(host.appliedEdit)-1]
	xmlEdits := lastEdit.Edits["module-a/src/main/resources/mapper/UserMapper.xml"]
	if len(xmlEdits) == 0 || !strings.Contains(xmlEdits[0].NewText, "ORDER BY id DESC") {
		t.Fatalf("expected SmartJPA XML edit, got %+v", lastEdit.Edits)
	}

	// === 3. Real-time SQL Log Streaming + Tool Window Copy + Clipboard Restore ===
	if host.runOutCB == nil {
		t.Fatal("expected SubscribeRunOutput callback registered")
	}
	out1, _ := json.Marshal(pluginapi.RunOutputEvent{
		SessionID:  "s1",
		ConfigName: "SpringBoot",
		Stream:     pluginapi.RunOutputStreamStdout,
		Text:       "2026-01-01 12:00:00 DEBUG [http-1] c.e.m.UserMapper.findByQuery : ==>  Preparing: SELECT id FROM t_user WHERE user_name = ?\n2026-01-01 12:00:00 DEBUG [http-1] c.e.m.UserMapper.findByQuery : ==> Parameters: Alice(String)\n2026-01-01 12:00:00 DEBUG [http-1] c.e.m.UserMapper.findByQuery : <==      Total: 1\n",
	})
	if _, err := host.runOutCB(out1); err != nil {
		t.Fatalf("runOutCB: %v", err)
	}
	root := host.toolWindowRoots[sqllog.ToolWindowID]
	if len(root.Children) < 4 || root.Children[3].Type != pluginapi.NodeList || len(root.Children[3].Items) != 1 {
		t.Fatalf("expected 1 SQL Log entry in tool window, got %+v", root)
	}
	// Click "Copy Latest" button in tool window -> clipboard receives executable SQL.
	evCopy, _ := json.Marshal(pluginapi.ViewEvent{
		ToolWindowID: sqllog.ToolWindowID,
		ActionID:     sqllog.ViewActionCopyLatest,
	})
	if _, err := host.toolWinCB[sqllog.ToolWindowID](evCopy); err != nil {
		t.Fatalf("toolWinCB copy: %v", err)
	}
	if !strings.Contains(host.clipboard, "user_name = 'Alice'") {
		t.Fatalf("clipboard did not receive restored SQL: %q", host.clipboard)
	}

	// Restore SQL from clipboard action.
	host.clipboard = "==>  Preparing: DELETE FROM t_user WHERE id = ?\n==> Parameters: 99(Long)"
	clipResRaw, err := host.actions[actionRestoreSQLFromClipboard]([]byte(`{}`))
	if err != nil {
		t.Fatalf("restoreSqlFromClipboard: %v", err)
	}
	var clipRes pluginapi.ActionInvokeResult
	_ = json.Unmarshal(clipResRaw, &clipRes)
	if !clipRes.OK || !strings.Contains(host.clipboard, "id = 99") {
		t.Fatalf("clipboard restore failed: res=%+v clip=%q", clipRes, host.clipboard)
	}

	// === 4. Offline Code Generator (DDL Modal Wizard -> WorkspaceEdit) ===
	_, err = host.actions[actionGenerateFromDDL]([]byte(`{}`))
	if err != nil {
		t.Fatalf("generateFromDdl action: %v", err)
	}
	ddlCB := host.dialogCB[generator.DialogIDFromDDL]
	if ddlCB == nil {
		t.Fatal("expected DDL modal dialog callback")
	}
	dialogRes, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: generator.DialogIDFromDDL,
		ButtonID: "generate",
		Values: map[string]any{
			"ddl_sql":         "CREATE TABLE t_invoice (id BIGINT PRIMARY KEY AUTO_INCREMENT, code VARCHAR(32) NOT NULL);",
			"template":        generator.TemplateMyBatisPlus3,
			"base_package":    "com.example",
			"author":          "CI",
			"table_prefix":    "t_",
			"use_lombok":      true,
			"swagger_mode":    generator.SwaggerOpenAPI3,
			"java_output_dir": "src/main/java",
			"xml_output_dir":  "src/main/resources/mapper",
		},
	})
	if _, err := ddlCB(dialogRes); err != nil {
		t.Fatalf("ddlCB: %v", err)
	}
	genEdit := host.appliedEdit[len(host.appliedEdit)-1]
	if len(genEdit.CreateFiles) != 5 {
		t.Fatalf("expected 5 generated files from DDL, got %d", len(genEdit.CreateFiles))
	}

	// === 5. MyBatis Tag-Preserving SQL Formatter ===
	fmtReq, _ := json.Marshal(pluginapi.FormattingProviderRequest{
		Path:         "module-a/src/main/resources/mapper/UserMapper.xml",
		LanguageID:   "xml",
		Text:         `<?xml version="1.0"?><mapper namespace="com.example.mapper.UserMapper"><select id="findByQuery">select id from t_user <where><if test="q.keyword != null">and user_name = #{q.keyword}</if></where></select></mapper>`,
		TabSize:      4,
		InsertSpaces: true,
	})
	fmtRaw, err := host.formatCB(fmtReq)
	if err != nil {
		t.Fatalf("formatCB: %v", err)
	}
	var fmtResp pluginapi.FormattingProviderResponse
	_ = json.Unmarshal(fmtRaw, &fmtResp)
	if !fmtResp.Handled || len(fmtResp.Edits) != 1 || !strings.Contains(fmtResp.Edits[0].NewText, "SELECT id") || !strings.Contains(fmtResp.Edits[0].NewText, `<if test="q.keyword != null">`) {
		t.Fatalf("unexpected formatter response: %+v", fmtResp)
	}

	// === 6. Hover Provider (XML & Mapper) ===
	xmlText := files["module-a/src/main/resources/mapper/UserMapper.xml"]
	idx := strings.Index(xmlText, "#{q.keyword")
	line := strings.Count(xmlText[:idx], "\n")
	col := idx - (strings.LastIndexByte(xmlText[:idx], '\n') + 1) + 4
	hovReq, _ := json.Marshal(pluginapi.HoverProviderRequest{
		Path:       "module-a/src/main/resources/mapper/UserMapper.xml",
		LanguageID: "xml",
		Line:       line,
		Column:     col,
		Text:       xmlText,
	})
	hovRaw, err := host.hoverCB(hovReq)
	if err != nil {
		t.Fatalf("hoverCB: %v", err)
	}
	var hovResp pluginapi.HoverProviderResponse
	_ = json.Unmarshal(hovRaw, &hovResp)
	if !hovResp.Handled || !strings.Contains(hovResp.Markdown, "String") || !strings.Contains(hovResp.Markdown, "keyword") {
		t.Fatalf("unexpected hover response: %+v", hovResp)
	}

	// Verify SmartJPA CodeAction also appears via languages.v1 codeAction provider.
	caReq, _ := json.Marshal(pluginapi.CodeActionProviderRequest{
		Phase:      pluginapi.CodeActionPhaseProvide,
		Path:       "module-a/src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java",
		Range: pluginapi.EditorRange{
			Start: pluginapi.EditorPosition{Line: stubLine, Column: 6},
			End:   pluginapi.EditorPosition{Line: stubLine, Column: 6},
		},
		Text: mapperWithStub,
	})
	caRaw, err := host.codeActCB(caReq)
	if err != nil {
		t.Fatalf("codeActCB: %v", err)
	}
	var caResp pluginapi.CodeActionProviderResponse
	_ = json.Unmarshal(caRaw, &caResp)
	foundSmartJPA := false
	for _, a := range caResp.Actions {
		if a.ID == smartjpa.ActionIDGenerateXML {
			foundSmartJPA = true
			break
		}
	}
	if !foundSmartJPA {
		t.Fatalf("expected SmartJPA code action in response: %+v", caResp.Actions)
	}
}

func TestPhase2EntityGeneratorRestrictedModeAndSQLLogDialogs(t *testing.T) {
	files := sampleSpringMyBatisProject()
	host := newMockHost("/workspace/demo", true, files)
	ctrl := newMybatisXController(pluginapi.NewClient(host))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// 1. Generate Code from Entity modal wizard.
	entityPath := "module-a/src/main/java/com/example/entity/User.java"
	host.activeDoc = &pluginapi.EditorDocumentSnapshot{
		ID:         "e1",
		Path:       entityPath,
		LanguageID: "java",
		Text:       files[entityPath],
		Caret:      pluginapi.EditorPosition{Line: 9, Column: 4},
	}
	if _, err := host.actions[actionGenerateFromEntity]([]byte(`{}`)); err != nil {
		t.Fatalf("generateFromEntity: %v", err)
	}
	entCB := host.dialogCB[generator.DialogIDFromEntity]
	if entCB == nil {
		t.Fatal("expected entity generator modal callback")
	}
	entRes, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: generator.DialogIDFromEntity,
		ButtonID: "generate",
		Values: map[string]any{
			"template":        generator.TemplateDefaultAll,
			"base_package":    "com.example.gen",
			"author":          "Tester",
			"use_lombok":      false,
			"swagger_mode":    generator.Swagger2,
			"java_output_dir": "src/main/java",
			"xml_output_dir":  "src/main/resources/mapper",
		},
	})
	if _, err := entCB(entRes); err != nil {
		t.Fatalf("entCB: %v", err)
	}
	if len(host.appliedEdit) == 0 || len(host.appliedEdit[0].CreateFiles) != 4 {
		t.Fatalf("expected 4 generated files (skipping existing Entity), got %+v", host.appliedEdit)
	}

	// 2. SQL Log Paste dialog + Filter dialog + Clear.
	if _, err := host.actions[actionRestoreSQLFromText]([]byte(`{}`)); err != nil {
		t.Fatalf("restoreSqlFromText: %v", err)
	}
	pasteCB := host.dialogCB["nativeidea.mybatisx.sqllog.pasteDialog"]
	if pasteCB == nil {
		t.Fatal("expected paste dialog callback")
	}
	pasteRes, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: "nativeidea.mybatisx.sqllog.pasteDialog",
		ButtonID: "restore",
		Values: map[string]any{
			"log_text": "==>  Preparing: SELECT * FROM t_alpha WHERE id = ?\n==> Parameters: 1(Long)\n==>  Preparing: SELECT * FROM t_beta WHERE id = ?\n==> Parameters: 2(Long)\n",
		},
	})
	_, _ = pasteCB(pasteRes)
	if len(ctrl.sqlLog.Entries()) != 2 {
		t.Fatalf("expected 2 pasted SQL entries, got %d", len(ctrl.sqlLog.Entries()))
	}

	// Apply filter via modal dialog.
	evFilter, _ := json.Marshal(pluginapi.ViewEvent{ToolWindowID: sqllog.ToolWindowID, ActionID: sqllog.ViewActionFilter})
	_, _ = host.toolWinCB[sqllog.ToolWindowID](evFilter)
	filterCB := host.dialogCB["nativeidea.mybatisx.sqllog.filterDialog"]
	filterRes, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: "nativeidea.mybatisx.sqllog.filterDialog",
		ButtonID: "apply",
		Values:   map[string]any{"keyword": "t_beta"},
	})
	_, _ = filterCB(filterRes)
	if len(ctrl.sqlLog.Entries()) != 1 {
		t.Fatalf("expected 1 filtered entry, got %d", len(ctrl.sqlLog.Entries()))
	}

	// Clear history.
	evClear, _ := json.Marshal(pluginapi.ViewEvent{ToolWindowID: sqllog.ToolWindowID, ActionID: sqllog.ViewActionClear})
	_, _ = host.toolWinCB[sqllog.ToolWindowID](evClear)
	if len(ctrl.sqlLog.Entries()) != 0 {
		t.Fatalf("expected 0 entries after clear")
	}

	// 3. Restricted Mode blocks SmartJPA and DDL/Entity generator writes.
	rHost := newMockHost("/workspace/untrusted", false, files)
	rCtrl := newMybatisXController(pluginapi.NewClient(rHost))
	if err := rCtrl.activate(); err != nil {
		t.Fatalf("restricted activate: %v", err)
	}
	defer rCtrl.deactivate()

	for _, actID := range []string{actionSmartJPAGenerate, actionGenerateFromDDL, actionGenerateFromEntity} {
		raw, err := rHost.actions[actID]([]byte(`{}`))
		if err != nil {
			t.Fatalf("restricted %s err: %v", actID, err)
		}
		var res pluginapi.ActionInvokeResult
		_ = json.Unmarshal(raw, &res)
		if res.OK {
			t.Fatalf("expected restricted mode to block %s", actID)
		}
	}
	if len(rHost.appliedEdit) != 0 || len(rHost.modalDialogs) != 0 {
		t.Fatalf("restricted mode should not apply edits or open generator dialogs")
	}
}

func TestSQLLogOpenInDatabaseConsoleHandoff(t *testing.T) {
	files := sampleSpringMyBatisProject()
	host := newMockHost("/workspace/demo", true, files)
	host.externalActions[actionDatabaseOpenConsoleWithSQL] = true

	ctrl := newMybatisXController(pluginapi.NewClient(host))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// Feed a MyBatis log pair so an entry appears in SQL Log.
	logEv, _ := json.Marshal(pluginapi.RunOutputEvent{
		SessionID: "run-1",
		Stream:    "stdout",
		Text: "==>  Preparing: SELECT id, user_name FROM t_user WHERE id = ?\n" +
			"==> Parameters: 42(Long)\n",
	})
	if _, err := host.runOutCB(logEv); err != nil {
		t.Fatalf("runOutCB: %v", err)
	}

	root := host.toolWindowRoots[sqllog.ToolWindowID]
	foundBtn := false
	for _, ch := range root.Children[1].Children {
		if ch.ID == "btn_open_in_console" && !ch.Disabled {
			foundBtn = true
		}
	}
	if !foundBtn {
		t.Fatalf("expected enabled btn_open_in_console in SQL Log toolbar when database plugin is present")
	}

	// Verify toolbar "Open in Database Console" dispatches nativeidea.database.openConsoleWithSql.
	evOpen, _ := json.Marshal(pluginapi.ViewEvent{
		ToolWindowID: sqllog.ToolWindowID,
		ActionID:     sqllog.ViewActionOpenLatestInConsole,
	})
	if _, err := host.toolWinCB[sqllog.ToolWindowID](evOpen); err != nil {
		t.Fatalf("open latest in console: %v", err)
	}
	if len(host.executedActions) != 1 || host.executedActions[0].ActionID != actionDatabaseOpenConsoleWithSQL {
		t.Fatalf("expected ExecuteActionWithArgs for %s, got %+v", actionDatabaseOpenConsoleWithSQL, host.executedActions)
	}
	var payload map[string]string
	if err := json.Unmarshal(host.executedActions[0].Args, &payload); err != nil {
		t.Fatalf("unmarshal handoff args: %v", err)
	}
	gotSQL := strings.Join(strings.Fields(payload["sql"]), " ")
	if !strings.Contains(gotSQL, "SELECT id, user_name FROM t_user WHERE id = 42") {
		t.Fatalf("unexpected handed-off SQL: %q", payload["sql"])
	}

	// Verify per-entry context menu handoff also works.
	entries := ctrl.sqlLog.Entries()
	evMenu, _ := json.Marshal(pluginapi.ViewEvent{
		ToolWindowID: sqllog.ToolWindowID,
		EventType:    pluginapi.ViewEventContextMenu,
		ItemID:       entries[0].ID,
		MenuItemID:   sqllog.ViewActionOpenEntryInConsole,
	})
	if _, err := host.toolWinCB[sqllog.ToolWindowID](evMenu); err != nil {
		t.Fatalf("context menu open in console: %v", err)
	}
	if len(host.executedActions) != 2 {
		t.Fatalf("expected 2 handoff executions, got %d", len(host.executedActions))
	}

	// Verify per-entry context menu uses dedicated "Copy SQL" label (not "Copy Latest").
	sqlList := root.Children[3]
	if len(sqlList.Items) == 0 || len(sqlList.Items[0].ContextMenu) < 2 || sqlList.Items[0].ContextMenu[0].Label != "Copy SQL" {
		t.Fatalf("expected dedicated 'Copy SQL' context menu label, got %+v", sqlList.Items)
	}

	// P2-5: Verify late Database plugin activation is picked up on WorkspaceEventProjectOpened.
	host2 := newMockHost("/workspace/demo", true, files)
	ctrl2 := newMybatisXController(pluginapi.NewClient(host2))
	if err := ctrl2.activate(); err != nil {
		t.Fatalf("activate host2: %v", err)
	}
	defer ctrl2.deactivate()
	// Initially no database action -> button absent.
	for _, ch := range host2.toolWindowRoots[sqllog.ToolWindowID].Children[1].Children {
		if ch.ID == "btn_open_in_console" {
			t.Fatal("did not expect btn_open_in_console before database plugin registers action")
		}
	}
	// Database plugin registers action later, then ProjectOpened fires.
	host2.externalActions[actionDatabaseOpenConsoleWithSQL] = true
	openEv, _ := json.Marshal(pluginapi.WorkspaceEvent{
		Event:       pluginapi.WorkspaceEventProjectOpened,
		ProjectRoot: "/workspace/demo",
		Trusted:     true,
	})
	if _, err := host2.wsEventCB(openEv); err != nil {
		t.Fatalf("ProjectOpened wsEventCB: %v", err)
	}
	foundAfterOpen := false
	for _, ch := range host2.toolWindowRoots[sqllog.ToolWindowID].Children[1].Children {
		if ch.ID == "btn_open_in_console" {
			foundAfterOpen = true
		}
	}
	if !foundAfterOpen {
		t.Fatal("expected btn_open_in_console to appear after ProjectOpened re-probes HasAction")
	}
}
