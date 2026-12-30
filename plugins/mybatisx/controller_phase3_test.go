package main

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/diagnostics"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/generator"
)

func (h *mockHost) emitDatabaseEvent(t *testing.T, ev pluginapi.DatabaseSchemaChangeEvent) {
	t.Helper()
	h.mu.Lock()
	cb := h.dbSubCB
	h.mu.Unlock()
	if cb == nil {
		t.Fatal("database schema change subscription not registered")
	}
	raw, _ := json.Marshal(ev)
	if _, err := cb(raw); err != nil {
		t.Fatalf("database event callback error: %v", err)
	}
}

func (h *mockHost) seedConnectedSQLCatalog(detailsLoaded bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dbAvailable = true
	h.dbAutoLoad = true
	h.dbDataSources = []pluginapi.DatabaseDataSourceInfo{
		{
			ID:            "ds-mysql",
			Name:          "Local MySQL",
			Engine:        "mysql",
			IsSQL:         true,
			Database:      "appdb",
			DefaultSchema: "appdb",
			Connected:     true,
			IsActive:      true,
			ColorTag:      "dev",
		},
	}
	cols := []pluginapi.DatabaseColumnInfo{
		{Name: "id", DataType: "BIGINT(20)", Nullable: false, PrimaryKey: true, AutoIncrement: true, Comment: "Primary key", Ordinal: 1},
		{Name: "user_name", DataType: "VARCHAR(64)", Nullable: false, Comment: "Login name", Ordinal: 2},
		{Name: "email", DataType: "VARCHAR(128)", Nullable: true, Comment: "Email address", Ordinal: 3},
		{Name: "status", DataType: "TINYINT(1)", Nullable: false, DefaultExpr: "1", HasDefault: true, Comment: "Active flag", Ordinal: 4},
		{Name: "created_at", DataType: "DATETIME", Nullable: false, Ordinal: 5},
	}
	tblSummary := pluginapi.DatabaseTableSummary{
		Schema:        "appdb",
		Name:          "t_user",
		Kind:          pluginapi.DatabaseTableKindTable,
		Comment:       "Users table",
		DetailsLoaded: detailsLoaded,
	}
	if detailsLoaded {
		tblSummary.Columns = cols
	}
	h.dbTablesByDS["ds-mysql"] = pluginapi.ListDatabaseTablesResponse{
		Available:     true,
		DataSourceID:  "ds-mysql",
		Engine:        "mysql",
		DefaultSchema: "appdb",
		Schemas:       []pluginapi.DatabaseSchemaSummary{{Name: "appdb", IsDefault: true, TableCount: 1}},
		Tables:        []pluginapi.DatabaseTableSummary{tblSummary},
	}
	tblSchema := &pluginapi.DatabaseTableSchema{
		Schema:        "appdb",
		Name:          "t_user",
		Kind:          pluginapi.DatabaseTableKindTable,
		Comment:       "Users table",
		DetailsLoaded: detailsLoaded,
	}
	if detailsLoaded {
		tblSchema.Columns = cols
	}
	h.dbDetailsByKey["ds-mysql:t_user"] = tblSchema
}

func TestPhase3LiveSchemaLifecycleAndSQLValidation(t *testing.T) {
	files := map[string]string{
		"src/main/java/com/example/mapper/UserMapper.java": `package com.example.mapper;

import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;

@Mapper
public interface UserMapper {
    Object findGood(@Param("id") Long id);
    Object findBadTable(@Param("id") Long id);
    Object findBadCol(@Param("id") Long id);
    Object findDynamicSafe(@Param("name") String name);
    Object findWithCTE(@Param("id") Long id);

    @Select("SELECT u.user_name, u.no_such_anno_col FROM t_user u WHERE u.id = #{id}")
    Object findByAnnotation(@Param("id") Long id);
}
`,
		"src/main/resources/mapper/UserMapper.xml": `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <sql id="BaseCols">id, user_name</sql>

    <select id="findGood" resultType="map">
        SELECT u.id, u.user_name AS uname, COUNT(*) AS cnt
        FROM t_user u
        <where>
            <if test="id != null">
                AND u.id = #{id}
            </if>
        </where>
        GROUP BY u.id, u.user_name
        ORDER BY uname DESC
    </select>

    <select id="findBadTable" resultType="map">
        SELECT id FROM ghost_table WHERE id = #{id}
    </select>

    <select id="findBadCol" resultType="map">
        SELECT u.id, u.bogus_col FROM t_user u WHERE missing_unqual_col = #{id}
    </select>

    <select id="findDynamicSafe" resultType="map">
        SELECT <include refid="BaseCols"/>, extra_from_include
        FROM t_user
        WHERE user_name = #{name}
    </select>

    <select id="findWithCTE" resultType="map">
        WITH active_users AS (
            SELECT id, user_name FROM t_user WHERE status = 1
        )
        SELECT a.id, a.user_name FROM active_users a WHERE a.id = #{id}
    </select>
</mapper>
`,
	}

	h := newMockHost("/workspace/demo", true, files)
	h.openDocs = []pluginapi.WorkspaceDocumentInfo{
		{Path: "src/main/resources/mapper/UserMapper.xml", LanguageID: "xml"},
		{Path: "src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java"},
	}
	// Start with details NOT loaded yet to test lazy FetchIfMissing deduplication!
	h.seedConnectedSQLCatalog(false)

	ctrl := newMybatisXController(pluginapi.NewClient(h))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// Zero sidebar tool windows must be registered!
	if len(h.registeredToolWins) != 0 {
		t.Fatalf("expected 0 sidebar tool windows, got %d", len(h.registeredToolWins))
	}

	// Step 1: Before details load, ghost_table must be reported as unknown_table,
	// while columns on t_user must NOT false-positive, and FetchIfMissing is requested once.
	xmlDiags := h.diagnostics["src/main/resources/mapper/UserMapper.xml"]
	var unknownTables, unknownCols []pluginapi.EditorDiagnostic
	for _, d := range xmlDiags {
		if d.Code == diagnostics.CodeUnknownTable {
			unknownTables = append(unknownTables, d)
		}
		if d.Code == diagnostics.CodeUnknownColumn {
			unknownCols = append(unknownCols, d)
		}
	}
	if len(unknownTables) != 1 || !strings.Contains(unknownTables[0].Message, "ghost_table") {
		t.Fatalf("expected 1 unknown_table diagnostic for ghost_table, got %+v", unknownTables)
	}
	if len(unknownCols) != 0 {
		t.Fatalf("expected 0 unknown_column diagnostics while table details unloaded, got %+v", unknownCols)
	}
	if len(h.dbDescribeCalls) != 1 || !h.dbDescribeCalls[0].FetchIfMissing || h.dbDescribeCalls[0].Table != "t_user" {
		t.Fatalf("expected exactly 1 deduplicated FetchIfMissing call for t_user, got %+v", h.dbDescribeCalls)
	}

	// Step 2: Simulate provider finishing lazy table introspection and emitting table_details_loaded.
	h.seedConnectedSQLCatalog(true)
	h.emitDatabaseEvent(t, pluginapi.DatabaseSchemaChangeEvent{
		ProviderID:   "nativeidea.database.schema",
		Kind:         pluginapi.DatabaseEventTableDetailsLoaded,
		DataSourceID: "ds-mysql",
		Schema:       "appdb",
		Table:        "t_user",
		Revision:     2,
	})

	// XML diagnostics should now flag bogus_col and missing_unqual_col, and ZERO false positives on
	// findGood (functions/aliases/ORDER BY/dynamic tags), findDynamicSafe (<include>), or findWithCTE (CTE).
	xmlDiags = h.diagnostics["src/main/resources/mapper/UserMapper.xml"]
	unknownCols = nil
	unknownTables = nil
	for _, d := range xmlDiags {
		switch d.Code {
		case diagnostics.CodeUnknownTable:
			unknownTables = append(unknownTables, d)
		case diagnostics.CodeUnknownColumn:
			unknownCols = append(unknownCols, d)
		}
	}
	if len(unknownTables) != 1 {
		t.Fatalf("expected 1 unknown_table (ghost_table), got %+v", unknownTables)
	}
	if len(unknownCols) != 2 {
		t.Fatalf("expected 2 unknown_column diagnostics (bogus_col, missing_unqual_col), got %+v", unknownCols)
	}
	foundBogus, foundMissing := false, false
	for _, d := range unknownCols {
		if strings.Contains(d.Message, "bogus_col") {
			foundBogus = true
		}
		if strings.Contains(d.Message, "missing_unqual_col") {
			foundMissing = true
		}
	}
	if !foundBogus || !foundMissing {
		t.Fatalf("missing expected unknown_column diagnostics: %+v", unknownCols)
	}

	// Java @Select annotation should flag no_such_anno_col (and NOT user_name or id).
	javaDiags := h.diagnostics["src/main/java/com/example/mapper/UserMapper.java"]
	var annoUnknownCols []pluginapi.EditorDiagnostic
	for _, d := range javaDiags {
		if d.Code == diagnostics.CodeUnknownColumn {
			annoUnknownCols = append(annoUnknownCols, d)
		}
	}
	if len(annoUnknownCols) != 1 || !strings.Contains(annoUnknownCols[0].Message, "no_such_anno_col") {
		t.Fatalf("expected 1 annotation unknown_column for no_such_anno_col, got %+v", annoUnknownCols)
	}

	// Step 3: Disconnect -> cache clears and schema diagnostics vanish seamlessly (offline mode).
	h.mu.Lock()
	h.dbDataSources[0].Connected = false
	h.mu.Unlock()
	h.emitDatabaseEvent(t, pluginapi.DatabaseSchemaChangeEvent{
		ProviderID:   "nativeidea.database.schema",
		Kind:         pluginapi.DatabaseEventDataSourceDisconnected,
		DataSourceID: "ds-mysql",
		Revision:     3,
	})

	if ctrl.schemaCache.HasLiveSchema() {
		t.Fatal("expected live schema cache to clear on disconnect")
	}
	for _, d := range h.diagnostics["src/main/resources/mapper/UserMapper.xml"] {
		if d.Code == diagnostics.CodeUnknownTable || d.Code == diagnostics.CodeUnknownColumn {
			t.Fatalf("expected 0 live DB SQL diagnostics after disconnect, got %+v", d)
		}
	}
}

func TestPhase3LiveSQLCompletionAndOfflineFallback(t *testing.T) {
	files := sampleSpringMyBatisProject()
	h := newMockHost("/workspace/demo", true, files)
	h.seedConnectedSQLCatalog(true)

	ctrl := newMybatisXController(pluginapi.NewClient(h))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// 1. XML table completion after FROM
	xmlText := `<mapper namespace="com.example.mapper.UserMapper">
  <select id="q">
    SELECT u.email FROM t_
  </select>
</mapper>`
	resp, err := ctrl.handleCompletion(pluginapi.CompletionProviderRequest{
		Path:       "module-a/src/main/resources/mapper/UserMapper.xml",
		LanguageID: "xml",
		Text:       xmlText,
		Line:       2,
		Column:     26, // right after "FROM t_"
	})
	if err != nil {
		t.Fatalf("xml table completion error: %v", err)
	}
	if !hasCompletionLabel(resp.Items, "t_user") {
		t.Fatalf("expected live table completion 't_user', got %+v", resp.Items)
	}

	// 2. XML qualified column completion after "u."
	xmlColText := `<mapper namespace="com.example.mapper.UserMapper">
  <select id="q">
    SELECT u.em FROM t_user u
  </select>
</mapper>`
	resp, err = ctrl.handleCompletion(pluginapi.CompletionProviderRequest{
		Path:       "module-a/src/main/resources/mapper/UserMapper.xml",
		LanguageID: "xml",
		Text:       xmlColText,
		Line:       2,
		Column:     15, // right after "u.em"
	})
	if err != nil {
		t.Fatalf("xml column completion error: %v", err)
	}
	if !hasCompletionLabel(resp.Items, "email") {
		t.Fatalf("expected live column completion 'email', got %+v", resp.Items)
	}

	// 3. Java @Select annotation column completion
	javaText := `package com.example.mapper;
import org.apache.ibatis.annotations.Select;
public interface UserMapper {
    @Select("SELECT u.us FROM t_user u")
    Object find();
}`
	resp, err = ctrl.handleCompletion(pluginapi.CompletionProviderRequest{
		Path:       "module-a/src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java",
		Text:       javaText,
		Line:       3,
		Column:     24, // right after "u.us"
	})
	if err != nil {
		t.Fatalf("annotation sql completion error: %v", err)
	}
	if !hasCompletionLabel(resp.Items, "user_name") {
		t.Fatalf("expected annotation live column completion 'user_name', got %+v", resp.Items)
	}

	// 4. Disconnect and verify offline fallback to indexed Entity User (@TableName("t_user"), @TableField("user_name")).
	ctrl.schemaCache.Clear()
	resp, err = ctrl.handleCompletion(pluginapi.CompletionProviderRequest{
		Path:       "module-a/src/main/resources/mapper/UserMapper.xml",
		LanguageID: "xml",
		Text:       xmlText,
		Line:       2,
		Column:     26,
	})
	if err != nil {
		t.Fatalf("offline xml table completion error: %v", err)
	}
	if !hasCompletionLabel(resp.Items, "t_user") {
		t.Fatalf("expected offline entity fallback table 't_user', got %+v", resp.Items)
	}
}

func TestPhase3GenerateFromDatabaseLiveCodeGenAndRestrictedMode(t *testing.T) {
	files := sampleSpringMyBatisProject()
	h := newMockHost("/workspace/demo", true, files)
	h.seedConnectedSQLCatalog(true)

	ctrl := newMybatisXController(pluginapi.NewClient(h))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// Invoke generateFromDatabase prefilled from Database Explorer args.
	argsRaw, _ := json.Marshal(map[string]string{
		"data_source_id": "ds-mysql",
		"schema":         "appdb",
		"table":          "t_user",
	})
	res, err := ctrl.handleGenerateFromDatabaseAction(pluginapi.ActionInvokeEvent{
		ActionID: actionGenerateFromDatabase,
		Args:     argsRaw,
	})
	if err != nil || !res.OK {
		t.Fatalf("handleGenerateFromDatabaseAction failed: res=%+v err=%v", res, err)
	}
	if len(h.modalDialogs) == 0 {
		t.Fatal("expected ShowModalDialog for generateFromDatabase")
	}
	dlg := h.modalDialogs[len(h.modalDialogs)-1]
	if dlg.ID != generator.DialogIDFromDatabase {
		t.Fatalf("dialog ID = %q, want %q", dlg.ID, generator.DialogIDFromDatabase)
	}
	if dlg.Body == nil || len(dlg.Body.Children) == 0 || !strings.Contains(dlg.Body.Children[0].Text, "user_name") {
		t.Fatalf("expected live column preview in modal body, got %+v", dlg.Body)
	}

	// Submit dialog with generate_service=false -> should create 3 files (Entity, Mapper, XML) and skip Service/ServiceImpl.
	cb := h.dialogCB[generator.DialogIDFromDatabase]
	if cb == nil {
		t.Fatal("missing modal callback")
	}
	submitPayload, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: generator.DialogIDFromDatabase,
		ButtonID: generator.DialogBtnGenerate,
		Values: map[string]any{
			"data_source":      "ds-mysql",
			"table":            "appdb.t_user",
			"template":         generator.TemplateMyBatisPlus3,
			"base_package":     "com.example.gen",
			"author":           "Tester",
			"table_prefix":     "t_",
			"use_lombok":       true,
			"swagger_mode":     generator.SwaggerOpenAPI3,
			"generate_service": false,
			"java_output_dir":  "src/main/java",
			"xml_output_dir":   "src/main/resources/mapper",
		},
	})
	if _, err := cb(submitPayload); err != nil {
		t.Fatalf("modal generate submit error: %v", err)
	}
	if len(h.appliedEdit) != 1 {
		t.Fatalf("expected 1 ApplyWorkspaceEdit call, got %d", len(h.appliedEdit))
	}
	creates := h.appliedEdit[0].CreateFiles
	if len(creates) != 3 {
		t.Fatalf("expected 3 created files (Entity, Mapper, XML) when generate_service=false, got %d", len(creates))
	}
	var entityText string
	for _, cf := range creates {
		if strings.HasSuffix(cf.Path, "User.java") {
			entityText = cf.Text
		}
	}
	if !strings.Contains(entityText, `@TableId(value = "id", type = IdType.AUTO)`) || !strings.Contains(entityText, `private String userName;`) {
		t.Fatalf("unexpected generated entity:\n%s", entityText)
	}

	// Restricted Mode fail-closed check.
	h.mu.Lock()
	h.trusted = false
	h.appliedEdit = nil
	h.mu.Unlock()
	ctrl.store.SetTrusted(false)

	res, err = ctrl.handleGenerateFromDatabaseAction(pluginapi.ActionInvokeEvent{
		ActionID: actionGenerateFromDatabase,
		Args:     argsRaw,
	})
	if err != nil || res.OK {
		t.Fatalf("expected Restricted Mode rejection, got res=%+v err=%v", res, err)
	}
	if len(h.appliedEdit) != 0 {
		t.Fatalf("Restricted Mode must not write files")
	}
}

func TestPhase3GenerateFromDatabaseLoadTableAndAsyncModalUpdate(t *testing.T) {
	files := sampleSpringMyBatisProject()
	h := newMockHost("/workspace/demo", true, files)
	h.seedConnectedSQLCatalog(false) // initially unloaded

	ctrl := newMybatisXController(pluginapi.NewClient(h))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	res, err := ctrl.handleGenerateFromDatabaseAction(pluginapi.ActionInvokeEvent{
		ActionID: actionGenerateFromDatabase,
	})
	if err != nil || !res.OK {
		t.Fatalf("open dialog failed: res=%+v err=%v", res, err)
	}
	dlg := h.modalDialogs[len(h.modalDialogs)-1]
	if dlg.StatusBanner == nil || !dlg.StatusBanner.Loading {
		t.Fatalf("expected loading banner when details unloaded, got %+v", dlg.StatusBanner)
	}

	// Click "Load / Refresh Table" (KeepOpen).
	cb := h.dialogCB[generator.DialogIDFromDatabase]
	loadPayload, _ := json.Marshal(pluginapi.ModalDialogResult{
		DialogID: generator.DialogIDFromDatabase,
		ButtonID: generator.DialogBtnLoadTable,
		Values: map[string]any{
			"data_source": "ds-mysql",
			"table":       "appdb.t_user",
		},
	})
	if _, err := cb(loadPayload); err != nil {
		t.Fatalf("load_table click error: %v", err)
	}
	if len(h.modalUpdates) == 0 {
		t.Fatal("expected UpdateModalDialog on load_table click")
	}

	// Provider finishes loading details and fires table_details_loaded -> modal preview updates in place!
	h.seedConnectedSQLCatalog(true)
	h.emitDatabaseEvent(t, pluginapi.DatabaseSchemaChangeEvent{
		ProviderID:   "nativeidea.database.schema",
		Kind:         pluginapi.DatabaseEventTableDetailsLoaded,
		DataSourceID: "ds-mysql",
		Schema:       "appdb",
		Table:        "t_user",
		Revision:     10,
	})

	lastUpd := h.modalUpdates[len(h.modalUpdates)-1]
	if lastUpd.Body == nil || len(lastUpd.Body.Children) == 0 || !strings.Contains(lastUpd.Body.Children[0].Text, "email") {
		t.Fatalf("expected modal preview updated with live columns after table_details_loaded, got %+v", lastUpd)
	}
}

func TestPhase3GenerateFromDDLPrefillsArgs(t *testing.T) {
	files := sampleSpringMyBatisProject()
	h := newMockHost("/workspace/demo", true, files)

	ctrl := newMybatisXController(pluginapi.NewClient(h))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	ddl := "CREATE TABLE t_order (id BIGINT PRIMARY KEY AUTO_INCREMENT, total DECIMAL(10,2));"
	rawArgs, _ := json.Marshal(map[string]string{"ddl": ddl})
	res, err := ctrl.handleGenerateFromDDLAction(pluginapi.ActionInvokeEvent{
		ActionID: actionGenerateFromDDL,
		Args:     rawArgs,
	})
	if err != nil || !res.OK {
		t.Fatalf("handleGenerateFromDDLAction failed: %+v err=%v", res, err)
	}
	dlg := h.modalDialogs[len(h.modalDialogs)-1]
	prefilled := ""
	for _, f := range dlg.Fields {
		if f.Key == "ddl_sql" {
			prefilled, _ = f.Default.(string)
		}
	}
	if prefilled != ddl {
		t.Fatalf("expected ddl_sql prefill %q, got %q", ddl, prefilled)
	}
}

func TestPhase3ResultMapColumnCompletionKotlinAndSettingToggle(t *testing.T) {
	files := map[string]string{
		"src/main/kotlin/com/example/mapper/KtUserMapper.kt": `package com.example.mapper

import org.apache.ibatis.annotations.Mapper
import org.apache.ibatis.annotations.Select

@Mapper
interface KtUserMapper {
    @Select("""
        SELECT u.user_name, u.kt_bad_col
        FROM t_user u
        WHERE u.id = #{id}
    """)
    fun findOne(id: Long): Map<String, Any>?
}
`,
		"src/main/resources/mapper/UserMapper.xml": `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.KtUserMapper">
    <resultMap id="UserRM" type="map">
        <result column="em" property="email"/>
    </resultMap>
</mapper>
`,
	}

	h := newMockHost("/workspace/demo", true, files)
	h.openDocs = []pluginapi.WorkspaceDocumentInfo{
		{Path: "src/main/kotlin/com/example/mapper/KtUserMapper.kt", LanguageID: "kotlin"},
	}
	h.seedConnectedSQLCatalog(true)

	ctrl := newMybatisXController(pluginapi.NewClient(h))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// 1. Kotlin triple-quoted @Select flags kt_bad_col.
	ktDiags := h.diagnostics["src/main/kotlin/com/example/mapper/KtUserMapper.kt"]
	foundKtBad := false
	for _, d := range ktDiags {
		if d.Code == diagnostics.CodeUnknownColumn && strings.Contains(d.Message, "kt_bad_col") {
			foundKtBad = true
		}
	}
	if !foundKtBad {
		t.Fatalf("expected unknown_column for kt_bad_col in Kotlin @Select text block, got %+v", ktDiags)
	}

	// 2. <resultMap><result column="em|"/> live column completion.
	resp, err := ctrl.handleCompletion(pluginapi.CompletionProviderRequest{
		Path:       "src/main/resources/mapper/UserMapper.xml",
		LanguageID: "xml",
		Text:       files["src/main/resources/mapper/UserMapper.xml"],
		Line:       3,
		Column:     26, // right after column="em
	})
	if err != nil {
		t.Fatalf("resultMap column completion error: %v", err)
	}
	if !hasCompletionLabel(resp.Items, "email") {
		t.Fatalf("expected live column 'email' in <result column>, got %+v", resp.Items)
	}

	// 3. Setting enable_live_db_sql_validation=false disables live SQL diagnostics.
	h.mu.Lock()
	h.settings["enable_live_db_sql_validation"] = false
	h.mu.Unlock()
	ctrl.loadSettings()
	ctrl.refreshAllOpenFiles()
	for _, d := range h.diagnostics["src/main/kotlin/com/example/mapper/KtUserMapper.kt"] {
		if d.Code == diagnostics.CodeUnknownColumn || d.Code == diagnostics.CodeUnknownTable {
			t.Fatalf("expected 0 live SQL diagnostics when disabled via setting, got %+v", d)
		}
	}

	// 4. provider_removed clears live schema cache cleanly.
	h.mu.Lock()
	h.dbAvailable = false
	h.mu.Unlock()
	h.emitDatabaseEvent(t, pluginapi.DatabaseSchemaChangeEvent{
		ProviderID: "nativeidea.database.schema",
		Kind:       pluginapi.DatabaseEventProviderRemoved,
	})
	if ctrl.schemaCache.HasLiveSchema() {
		t.Fatal("expected live schema cache cleared on provider_removed")
	}
}

func TestPhase3XMLEntitiesUnionScopeCaseEndForUpdateAndAnnotationQuoteBoundary(t *testing.T) {
	files := map[string]string{
		"src/main/java/com/example/mapper/OrderUserMapper.java": `package com.example.mapper;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Select;

@Mapper
public interface OrderUserMapper {
    Object findComplex();
    Object findUnion();

    @Select("SELECT t_user.")
    Object dotBeforeQuote();

    @Select("SELECT * FROM t_")
    Object tableBeforeQuote();
}
`,
		"src/main/resources/mapper/OrderUserMapper.xml": `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.OrderUserMapper">
    <select id="findComplex" resultType="map">
        SELECT
            CASE WHEN u.status &gt;= 1 THEN 'ok' ELSE 'off' END status_label,
            EXTRACT(YEAR FROM u.created_at) AS yr,
            u.after_extract_bad
        FROM t_user u
        WHERE u.status &gt;= 1 AND u.id &lt; 100 AND u.id &amp; 1 = 1 AND u.id &#60; 200 AND u.id &#62; 0 AND u.bogus_after_entity = 1
        ORDER BY status_label
        FOR UPDATE OF t_user NOWAIT
    </select>

    <select id="findUnion" resultType="map">
        SELECT t.user_name FROM t_user t
        UNION ALL
        SELECT t.order_no FROM t_order t
    </select>
</mapper>
`,
	}

	h := newMockHost("/workspace/demo", true, files)
	h.openDocs = []pluginapi.WorkspaceDocumentInfo{
		{Path: "src/main/resources/mapper/OrderUserMapper.xml", LanguageID: "xml"},
	}
	h.seedConnectedSQLCatalog(true)
	// Add t_order table with order_no column so UNION ALL alias reuse can be validated.
	orderCols := []pluginapi.DatabaseColumnInfo{
		{Name: "id", DataType: "BIGINT", PrimaryKey: true},
		{Name: "order_no", DataType: "VARCHAR(64)"},
	}
	h.mu.Lock()
	tblResp := h.dbTablesByDS["ds-mysql"]
	tblResp.Tables = append(tblResp.Tables, pluginapi.DatabaseTableSummary{
		Schema:        "appdb",
		Name:          "t_order",
		Kind:          pluginapi.DatabaseTableKindTable,
		DetailsLoaded: true,
		Columns:       orderCols,
	})
	h.dbTablesByDS["ds-mysql"] = tblResp
	h.dbDetailsByKey["ds-mysql:t_order"] = &pluginapi.DatabaseTableSchema{
		Schema:        "appdb",
		Name:          "t_order",
		Kind:          pluginapi.DatabaseTableKindTable,
		DetailsLoaded: true,
		Columns:       orderCols,
	}
	h.mu.Unlock()

	ctrl := newMybatisXController(pluginapi.NewClient(h))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// 1. Validate XML diagnostics: ONLY after_extract_bad and bogus_after_entity should be flagged!
	// Zero false positives on &gt;, &lt;, &amp;, &#60;, &#62;, CASE...END status_label, FOR UPDATE OF t_user NOWAIT, or UNION ALL alias reuse!
	xmlDiags := h.diagnostics["src/main/resources/mapper/OrderUserMapper.xml"]
	var badCols []pluginapi.EditorDiagnostic
	for _, d := range xmlDiags {
		if d.Code == diagnostics.CodeUnknownTable {
			t.Fatalf("unexpected unknown_table diagnostic: %+v", d)
		}
		if d.Code == diagnostics.CodeUnknownColumn {
			badCols = append(badCols, d)
		}
	}
	if len(badCols) != 2 {
		t.Fatalf("expected exactly 2 unknown_column diagnostics (after_extract_bad, bogus_after_entity), got %+v", badCols)
	}

	// Verify exact column range on bogus_after_entity on line 8 (after multiple XML entities).
	xmlLines := strings.Split(files["src/main/resources/mapper/OrderUserMapper.xml"], "\n")
	for _, d := range badCols {
		if strings.Contains(d.Message, "bogus_after_entity") {
			ln := xmlLines[d.Range.Start.Line]
			gotSpan := ln[d.Range.Start.Column:d.Range.End.Column]
			if gotSpan != "bogus_after_entity" {
				t.Fatalf("exact diagnostic range drift after XML entities: got %q, want %q", gotSpan, "bogus_after_entity")
			}
		}
	}

	// 2. Annotation completion right before closing quote: @Select("SELECT t_user.|")
	javaSrc := files["src/main/java/com/example/mapper/OrderUserMapper.java"]
	dotLine := 9
	dotCol := strings.Index(strings.Split(javaSrc, "\n")[dotLine], `")`)
	resp, err := ctrl.handleCompletion(pluginapi.CompletionProviderRequest{
		Path:       "src/main/java/com/example/mapper/OrderUserMapper.java",
		LanguageID: "java",
		Text:       javaSrc,
		Line:       dotLine,
		Column:     dotCol,
	})
	if err != nil {
		t.Fatalf("dot before quote completion error: %v", err)
	}
	if !hasCompletionLabel(resp.Items, "user_name") || !hasCompletionLabel(resp.Items, "email") {
		t.Fatalf("expected live columns for @Select(\"SELECT t_user.|\"), got %+v", resp.Items)
	}

	// 3. Annotation table completion right before closing quote: @Select("SELECT * FROM t_|")
	tblLine := 12
	tblLineText := strings.Split(javaSrc, "\n")[tblLine]
	tblCol := strings.Index(tblLineText, `")`)
	resp2, err := ctrl.handleCompletion(pluginapi.CompletionProviderRequest{
		Path:       "src/main/java/com/example/mapper/OrderUserMapper.java",
		LanguageID: "java",
		Text:       javaSrc,
		Line:       tblLine,
		Column:     tblCol,
	})
	if err != nil {
		t.Fatalf("table before quote completion error: %v", err)
	}
	foundUserTbl := false
	for _, it := range resp2.Items {
		if it.Label == "t_user" {
			foundUserTbl = true
			if it.ReplaceRange == nil {
				t.Fatal("expected ReplaceRange on t_user completion")
			}
			replaced := tblLineText[it.ReplaceRange.Start.Column:it.ReplaceRange.End.Column]
			if replaced != "t_" {
				t.Fatalf("ReplaceRange covered %q, want %q", replaced, "t_")
			}
		}
	}
	if !foundUserTbl {
		t.Fatalf("expected t_user completion before closing quote, got %+v", resp2.Items)
	}
}

func TestPhase3ConcurrentDBDialogResultAndRefreshRaceFree(t *testing.T) {
	files := sampleSpringMyBatisProject()
	h := newMockHost("/workspace/demo", true, files)
	h.seedConnectedSQLCatalog(true)

	ctrl := newMybatisXController(pluginapi.NewClient(h))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	res, err := ctrl.handleGenerateFromDatabaseAction(pluginapi.ActionInvokeEvent{
		ActionID: actionGenerateFromDatabase,
	})
	if err != nil || !res.OK {
		t.Fatalf("open dialog failed: %+v err=%v", res, err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = ctrl.handleGenerateFromDatabaseDialogResult(pluginapi.ModalDialogResult{
				DialogID: generator.DialogIDFromDatabase,
				ButtonID: generator.DialogBtnLoadTable,
				Values: map[string]any{
					"data_source": "ds-mysql",
					"table":       "appdb.t_user",
				},
			})
		}()
		go func() {
			defer wg.Done()
			ctrl.refreshOpenDBGenDialogIfMatching("ds-mysql", "appdb", "t_user")
		}()
	}
	wg.Wait()
}

func TestPhase3GenerateFromDatabaseWriteTimeTrustRevocationAndError(t *testing.T) {
	for _, tc := range []struct {
		name        string
		revokeTrust bool
		wsInfoErr   error
	}{
		{name: "trust_revoked_before_write", revokeTrust: true},
		{name: "workspace_info_error_before_write", wsInfoErr: errors.New("ipc disconnected")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := sampleSpringMyBatisProject()
			h := newMockHost("/workspace/demo", true, files)
			h.seedConnectedSQLCatalog(true)

			ctrl := newMybatisXController(pluginapi.NewClient(h))
			if err := ctrl.activate(); err != nil {
				t.Fatalf("activate: %v", err)
			}
			defer ctrl.deactivate()

			res, err := ctrl.handleGenerateFromDatabaseAction(pluginapi.ActionInvokeEvent{
				ActionID: actionGenerateFromDatabase,
			})
			if err != nil || !res.OK {
				t.Fatalf("open dialog failed: %+v err=%v", res, err)
			}

			// Mutate host trust / inject WorkspaceInfo error AFTER dialog opened but BEFORE clicking Generate!
			h.mu.Lock()
			if tc.revokeTrust {
				h.trusted = false
			}
			h.workspaceInfoErr = tc.wsInfoErr
			h.appliedEdit = nil
			h.mu.Unlock()

			cb := h.dialogCB[generator.DialogIDFromDatabase]
			submitPayload, _ := json.Marshal(pluginapi.ModalDialogResult{
				DialogID: generator.DialogIDFromDatabase,
				ButtonID: generator.DialogBtnGenerate,
				Values: map[string]any{
					"data_source":  "ds-mysql",
					"table":        "appdb.t_user",
					"template":     generator.TemplateMyBatisPlus3,
					"base_package": "com.example.gen",
				},
			})
			if _, err := cb(submitPayload); err != nil {
				t.Fatalf("modal submit error: %v", err)
			}
			if len(h.appliedEdit) != 0 {
				t.Fatalf("expected 0 ApplyWorkspaceEdit calls when write-time trust check fails, got %d", len(h.appliedEdit))
			}
		})
	}
}
