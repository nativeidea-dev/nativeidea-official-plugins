package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
	"go.yaml.in/yaml/v3"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/codeaction"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/diagnostics"
)

type mockHost struct {
	mu sync.Mutex

	projectRoot      string
	trusted          bool
	workspaceInfoErr error
	files            map[string]string
	settings         map[string]any
	openDocs         []pluginapi.WorkspaceDocumentInfo
	activeDoc        *pluginapi.EditorDocumentSnapshot

	nextHandle pluginapi.Handle
	actions    map[string]pluginapi.CallbackHandler
	defCB      pluginapi.CallbackHandler
	compCB     pluginapi.CallbackHandler
	codeActCB  pluginapi.CallbackHandler
	renameCB   pluginapi.CallbackHandler
	hoverCB    pluginapi.CallbackHandler
	formatCB   pluginapi.CallbackHandler
	wsEventCB  pluginapi.CallbackHandler
	runOutCB   pluginapi.CallbackHandler
	dbSubCB    pluginapi.CallbackHandler
	toolWinCB  map[string]pluginapi.CallbackHandler
	dialogCB   map[string]pluginapi.CallbackHandler

	gutters            map[string][]pluginapi.GutterMarker
	diagnostics        map[string][]pluginapi.EditorDiagnostic
	openedLocs         []pluginapi.OpenLocationRequest
	shownLocs          []pluginapi.ShowLocationsRequest
	appliedEdit        []pluginapi.ApplyWorkspaceEditRequest
	balloons           []pluginapi.ShowBalloonRequest
	fileIconCalls      []pluginapi.FileIconOverridesRequest
	registeredToolWins map[string]pluginapi.RegisterToolWindowRequest
	toolWindowRoots    map[string]pluginapi.ViewNode
	shownToolWindows   []string
	modalDialogs       []pluginapi.ShowModalDialogRequest
	modalUpdates       []pluginapi.UpdateModalDialogRequest
	clipboard          string
	externalActions    map[string]bool
	executedActions    []pluginapi.ExecuteActionRequest

	// Mock nativeidea.database.v1 broker state.
	dbAvailable     bool
	dbDataSources   []pluginapi.DatabaseDataSourceInfo
	dbTablesByDS    map[string]pluginapi.ListDatabaseTablesResponse
	dbDetailsByKey  map[string]*pluginapi.DatabaseTableSchema // key: dsID + ":" + lower(table)
	dbDescribeCalls []pluginapi.DescribeDatabaseTableRequest
	dbAutoLoad      bool // if true & FetchIfMissing, mark Loading=true
}

func newMockHost(projectRoot string, trusted bool, files map[string]string) *mockHost {
	return &mockHost{
		projectRoot:        projectRoot,
		trusted:            trusted,
		files:              files,
		settings:           make(map[string]any),
		actions:            make(map[string]pluginapi.CallbackHandler),
		toolWinCB:          make(map[string]pluginapi.CallbackHandler),
		dialogCB:           make(map[string]pluginapi.CallbackHandler),
		gutters:            make(map[string][]pluginapi.GutterMarker),
		diagnostics:        make(map[string][]pluginapi.EditorDiagnostic),
		registeredToolWins: make(map[string]pluginapi.RegisterToolWindowRequest),
		toolWindowRoots:    make(map[string]pluginapi.ViewNode),
		externalActions:    make(map[string]bool),
		dbTablesByDS:       make(map[string]pluginapi.ListDatabaseTablesResponse),
		dbDetailsByKey:     make(map[string]*pluginapi.DatabaseTableSchema),
	}
}

func (h *mockHost) InvokeHost(service, method string, payload []byte, cb pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextHandle++
	handle := h.nextHandle

	switch service {
	case pluginapi.ServiceSettings:
		switch method {
		case pluginapi.MethodSettingsRegisterPage:
			return handle, nil, nil
		case pluginapi.MethodSettingsGet:
			var req pluginapi.GetSettingRequest
			_ = json.Unmarshal(payload, &req)
			v, ok := h.settings[req.Key]
			out, _ := json.Marshal(pluginapi.GetSettingResponse{Found: ok, Value: v})
			return handle, out, nil
		}

	case pluginapi.ServiceActions:
		switch method {
		case pluginapi.MethodActionRegister:
			var req pluginapi.RegisterActionRequest
			_ = json.Unmarshal(payload, &req)
			h.actions[req.ID] = cb
			return handle, nil, nil
		case pluginapi.MethodActionHas:
			var req pluginapi.HasActionRequest
			_ = json.Unmarshal(payload, &req)
			_, registered := h.actions[req.ID]
			out, _ := json.Marshal(pluginapi.HasActionResponse{Exists: registered || h.externalActions[req.ID]})
			return handle, out, nil
		}

	case pluginapi.ServiceNotifications:
		if method == pluginapi.MethodNotificationShowBalloon {
			var req pluginapi.ShowBalloonRequest
			_ = json.Unmarshal(payload, &req)
			h.balloons = append(h.balloons, req)
			return handle, nil, nil
		}

	case pluginapi.ServiceLanguages:
		switch method {
		case pluginapi.MethodLanguagesRegisterDefinitionProvider:
			h.defCB = cb
		case pluginapi.MethodLanguagesRegisterCompletionProvider:
			h.compCB = cb
		case pluginapi.MethodLanguagesRegisterCodeActionProvider:
			h.codeActCB = cb
		case pluginapi.MethodLanguagesRegisterRenameProvider:
			h.renameCB = cb
		case pluginapi.MethodLanguagesRegisterHoverProvider:
			h.hoverCB = cb
		case pluginapi.MethodLanguagesRegisterFormattingProvider:
			h.formatCB = cb
		}
		return handle, nil, nil

	case pluginapi.ServiceViews:
		switch method {
		case pluginapi.MethodViewRegisterToolWindow:
			var req pluginapi.RegisterToolWindowRequest
			_ = json.Unmarshal(payload, &req)
			h.registeredToolWins[req.ID] = req
			h.toolWindowRoots[req.ID] = req.Root
			h.toolWinCB[req.ID] = cb
			return handle, nil, nil
		case pluginapi.MethodViewUpdateToolWindow:
			var req pluginapi.UpdateToolWindowRequest
			_ = json.Unmarshal(payload, &req)
			h.toolWindowRoots[req.ID] = req.Root
			return handle, nil, nil
		case pluginapi.MethodViewShowToolWindow:
			var req pluginapi.ShowToolWindowRequest
			_ = json.Unmarshal(payload, &req)
			h.shownToolWindows = append(h.shownToolWindows, req.ID)
			return handle, nil, nil
		}

	case pluginapi.ServiceTasks:
		if method == pluginapi.MethodTasksSubscribeRunOutput {
			h.runOutCB = cb
			return handle, nil, nil
		}

	case pluginapi.ServiceProjectView:
		if method == pluginapi.MethodProjectViewSetFileIconOverrides {
			var req pluginapi.FileIconOverridesRequest
			_ = json.Unmarshal(payload, &req)
			h.fileIconCalls = append(h.fileIconCalls, req)
			return handle, nil, nil
		}

	case pluginapi.ServiceUI:
		switch method {
		case pluginapi.MethodUIShowModalDialog:
			var req pluginapi.ShowModalDialogRequest
			_ = json.Unmarshal(payload, &req)
			h.modalDialogs = append(h.modalDialogs, req)
			h.dialogCB[req.ID] = cb
			return handle, nil, nil
		case pluginapi.MethodUIUpdateModalDialog:
			var req pluginapi.UpdateModalDialogRequest
			_ = json.Unmarshal(payload, &req)
			h.modalUpdates = append(h.modalUpdates, req)
			return handle, nil, nil
		}

	case pluginapi.ServiceDatabase:
		switch method {
		case pluginapi.MethodDatabaseSubscribeSchemaChanges:
			h.dbSubCB = cb
			return handle, nil, nil
		case pluginapi.MethodDatabaseListDataSources:
			if !h.trusted || !h.dbAvailable {
				out, _ := json.Marshal(pluginapi.ListDatabaseDataSourcesResponse{Available: false})
				return handle, out, nil
			}
			var req pluginapi.ListDatabaseDataSourcesRequest
			_ = json.Unmarshal(payload, &req)
			var list []pluginapi.DatabaseDataSourceInfo
			for _, ds := range h.dbDataSources {
				if req.ConnectedOnly && !ds.Connected {
					continue
				}
				if req.SQLOnly && !ds.IsSQL {
					continue
				}
				list = append(list, ds)
			}
			out, _ := json.Marshal(pluginapi.ListDatabaseDataSourcesResponse{Available: true, DataSources: list})
			return handle, out, nil
		case pluginapi.MethodDatabaseListTables:
			if !h.trusted || !h.dbAvailable {
				out, _ := json.Marshal(pluginapi.ListDatabaseTablesResponse{Available: false})
				return handle, out, nil
			}
			var req pluginapi.ListDatabaseTablesRequest
			_ = json.Unmarshal(payload, &req)
			dsID := req.DataSourceID
			if dsID == "" && len(h.dbDataSources) > 0 {
				dsID = h.dbDataSources[0].ID
			}
			resp := h.dbTablesByDS[dsID]
			resp.Available = true
			if resp.DataSourceID == "" {
				resp.DataSourceID = dsID
			}
			out, _ := json.Marshal(resp)
			return handle, out, nil
		case pluginapi.MethodDatabaseDescribeTable:
			if !h.trusted || !h.dbAvailable {
				out, _ := json.Marshal(pluginapi.DescribeDatabaseTableResponse{Available: false})
				return handle, out, nil
			}
			var req pluginapi.DescribeDatabaseTableRequest
			_ = json.Unmarshal(payload, &req)
			h.dbDescribeCalls = append(h.dbDescribeCalls, req)
			dsID := req.DataSourceID
			if dsID == "" && len(h.dbDataSources) > 0 {
				dsID = h.dbDataSources[0].ID
			}
			key := dsID + ":" + strings.ToLower(req.Table)
			tbl, found := h.dbDetailsByKey[key]
			if !found {
				out, _ := json.Marshal(pluginapi.DescribeDatabaseTableResponse{Available: true, Found: false, DataSourceID: dsID})
				return handle, out, nil
			}
			engine := "mysql"
			for _, ds := range h.dbDataSources {
				if ds.ID == dsID {
					engine = ds.Engine
					break
				}
			}
			loading := !tbl.DetailsLoaded && req.FetchIfMissing && h.dbAutoLoad
			out, _ := json.Marshal(pluginapi.DescribeDatabaseTableResponse{
				Available:     true,
				Found:         true,
				DetailsLoaded: tbl.DetailsLoaded,
				Loading:       loading,
				DataSourceID:  dsID,
				Engine:        engine,
				Table:         tbl,
			})
			return handle, out, nil
		}

	case pluginapi.ServiceWorkspace:
		switch method {
		case pluginapi.MethodWorkspaceSubscribeEvents:
			h.wsEventCB = cb
			return handle, nil, nil
		case pluginapi.MethodWorkspaceInfo:
			if h.workspaceInfoErr != nil {
				return handle, nil, h.workspaceInfoErr
			}
			out, _ := json.Marshal(pluginapi.WorkspaceInfoResponse{
				HasProject:    h.projectRoot != "",
				ProjectRoot:   h.projectRoot,
				Trusted:       h.trusted,
				OpenDocuments: h.openDocs,
			})
			return handle, out, nil
		case pluginapi.MethodWorkspaceFindFiles:
			list := make([]string, 0, len(h.files))
			for p := range h.files {
				list = append(list, p)
			}
			slices.Sort(list)
			out, _ := json.Marshal(pluginapi.WorkspaceFindFilesResponse{Files: list})
			return handle, out, nil
		case pluginapi.MethodWorkspaceReadFile:
			var req pluginapi.WorkspaceReadFileRequest
			_ = json.Unmarshal(payload, &req)
			text := h.files[req.Path]
			out, _ := json.Marshal(pluginapi.WorkspaceReadFileResponse{
				Path:       req.Path,
				Text:       text,
				FromBuffer: true,
			})
			return handle, out, nil
		case pluginapi.MethodWorkspaceApplyWorkspaceEdit:
			var req pluginapi.ApplyWorkspaceEditRequest
			_ = json.Unmarshal(payload, &req)
			h.appliedEdit = append(h.appliedEdit, req)
			out, _ := json.Marshal(pluginapi.ApplyWorkspaceEditResponse{Applied: true})
			return handle, out, nil
		}

	case pluginapi.ServiceEditor:
		switch method {
		case pluginapi.MethodEditorSetGutterMarkers:
			var req pluginapi.SetGutterMarkersRequest
			_ = json.Unmarshal(payload, &req)
			h.gutters[req.Path] = req.Markers
			return handle, nil, nil
		case pluginapi.MethodEditorSetDiagnostics:
			var req pluginapi.SetDiagnosticsRequest
			_ = json.Unmarshal(payload, &req)
			h.diagnostics[req.Path] = req.Diagnostics
			return handle, nil, nil
		case pluginapi.MethodEditorActiveDocument:
			resp := pluginapi.ActiveDocumentResponse{
				HasDocument: h.activeDoc != nil,
				Document:    h.activeDoc,
			}
			out, _ := json.Marshal(resp)
			return handle, out, nil
		case pluginapi.MethodEditorOpenLocation:
			var req pluginapi.OpenLocationRequest
			_ = json.Unmarshal(payload, &req)
			h.openedLocs = append(h.openedLocs, req)
			out, _ := json.Marshal(pluginapi.OpenLocationResponse{Opened: true})
			return handle, out, nil
		case pluginapi.MethodEditorShowLocations:
			var req pluginapi.ShowLocationsRequest
			_ = json.Unmarshal(payload, &req)
			h.shownLocs = append(h.shownLocs, req)
			out, _ := json.Marshal(pluginapi.ShowLocationsResponse{Shown: true})
			return handle, out, nil
		case pluginapi.MethodEditorExecuteAction:
			var req pluginapi.ExecuteActionRequest
			_ = json.Unmarshal(payload, &req)
			h.executedActions = append(h.executedActions, req)
			out, _ := json.Marshal(pluginapi.ExecuteActionResponse{Executed: true})
			return handle, out, nil
		case pluginapi.MethodEditorClipboard:
			var req pluginapi.ClipboardRequest
			_ = json.Unmarshal(payload, &req)
			if req.Op == pluginapi.ClipboardOpWrite {
				h.clipboard = req.Text
				return handle, nil, nil
			}
			out, _ := json.Marshal(pluginapi.ClipboardResponse{Text: h.clipboard})
			return handle, out, nil
		}
	}
	return handle, nil, nil
}

func sampleSpringMyBatisProject() map[string]string {
	return map[string]string{
		"module-a/src/main/resources/application.yml": `mybatis-plus:
  mapper-locations: classpath*:mapper/**/*.xml
  type-aliases-package: com.example.entity
  configuration:
    map-underscore-to-camel-case: true
`,
		"module-a/src/main/java/com/example/entity/User.java": `package com.example.entity;

import com.baomidou.mybatisplus.annotation.TableField;
import com.baomidou.mybatisplus.annotation.TableId;
import com.baomidou.mybatisplus.annotation.TableName;
import lombok.Data;

@Data
@TableName("t_user")
public class User {
    @TableId("id")
    private Long id;
    @TableField("user_name")
    private String userName;
    private UserQuery query;
}
`,
		"module-a/src/main/java/com/example/entity/UserQuery.java": `package com.example.entity;

import lombok.Data;

@Data
public class UserQuery {
    private String keyword;
    private Boolean active;
}
`,
		"module-a/src/main/java/com/example/mapper/UserMapper.java": `package com.example.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.entity.User;
import com.example.entity.UserQuery;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;
import org.apache.ibatis.annotations.SelectProvider;
import java.util.List;

@Mapper
public interface UserMapper extends BaseMapper<User> {
    List<User> findByQuery(@Param("q") UserQuery query, String role);

    User selectMissingXml(Long id);

    @Select("SELECT * FROM t_user WHERE id = #{id}")
    User findInline(@Param("id") Long id);

    @SelectProvider(type = Object.class, method = "sql")
    User findProvider();

    default int defaultMethod() { return 1; }

    static int staticMethod() { return 2; }
}
`,
		"module-a/src/main/java/com/example/service/UserService.java": `package com.example.service;

import com.example.mapper.UserMapper;
import org.springframework.beans.factory.annotation.Autowired;

public class UserService {
    @Autowired
    private UserMapper userMapper;
}
`,
		"module-a/src/main/resources/mapper/UserMapper.xml": `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <resultMap id="UserMap" type="user">
        <id column="id" property="id"/>
        <result column="user_name" property="userName"/>
    </resultMap>

    <sql id="Cols">id, user_name</sql>

    <select id="findByQuery" resultType="user">
        SELECT <include refid="Cols"/>
        FROM t_user
        <where>
            <if test="q.keyword != null">
                AND user_name = #{q.keyword, jdbcType=VARCHAR}
            </if>
        </where>
    </select>
</mapper>
`,
		"module-a/src/main/resources/mapper/UserExtMapper.xml": `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <select id="findByQuery" resultMap="UserMap">
        SELECT * FROM t_user_ext WHERE user_name = #{q.keyword}
    </select>
</mapper>
`,
		"module-a/src/main/java/com/example/mapper/OrderMapper.java": `package com.example.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.entity.User;
import org.apache.ibatis.annotations.Mapper;

@Mapper
public interface OrderMapper extends BaseMapper<User> {
    int deleteExpired(Long cutoff);
}
`,
	}
}

func TestEndToEndNavigationDiagnosticsCompletionCodeActionRename(t *testing.T) {
	files := sampleSpringMyBatisProject()
	host := newMockHost("/workspace/demo", true, files)
	host.openDocs = []pluginapi.WorkspaceDocumentInfo{
		{ID: "d1", Path: "module-a/src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java", Version: 1},
		{ID: "d2", Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml", Version: 1},
		{ID: "d3", Path: "module-a/src/main/java/com/example/service/UserService.java", LanguageID: "java", Version: 1},
	}

	ctrl := newMybatisXController(pluginapi.NewClient(host))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// 1. Gutter markers: UserMapper.java has interface + findByQuery (1-to-many XML targets!).
	javaMarkers := host.gutters["module-a/src/main/java/com/example/mapper/UserMapper.java"]
	if len(javaMarkers) != 2 {
		t.Fatalf("expected 2 gutter markers on UserMapper.java (interface + findByQuery), got %d: %+v", len(javaMarkers), javaMarkers)
	}
	if len(javaMarkers[0].Targets) != 2 || len(javaMarkers[1].Targets) != 2 {
		t.Fatalf("expected 1-to-many (2) XML targets, got iface=%d method=%d", len(javaMarkers[0].Targets), len(javaMarkers[1].Targets))
	}

	// Service @Autowired -> UserMapper gutter marker.
	svcMarkers := host.gutters["module-a/src/main/java/com/example/service/UserService.java"]
	if len(svcMarkers) != 1 || svcMarkers[0].Targets[0].Path != "module-a/src/main/java/com/example/mapper/UserMapper.java" {
		t.Fatalf("unexpected service gutter markers: %+v", svcMarkers)
	}

	// XML gutter markers -> UserMapper.java.
	xmlMarkers := host.gutters["module-a/src/main/resources/mapper/UserMapper.xml"]
	if len(xmlMarkers) != 2 {
		t.Fatalf("expected 2 gutter markers on UserMapper.xml, got %d", len(xmlMarkers))
	}

	// 2. Diagnostics on UserMapper.java: ONLY selectMissingXml should fail (BaseMapper, @Select, @SelectProvider, default, static exempt).
	javaDiags := host.diagnostics["module-a/src/main/java/com/example/mapper/UserMapper.java"]
	if len(javaDiags) != 1 || javaDiags[0].Code != diagnostics.CodeMissingStatement || !strings.Contains(javaDiags[0].Message, "selectMissingXml") {
		t.Fatalf("unexpected Java diagnostics: %+v", javaDiags)
	}

	// UserMapper.xml should have ZERO diagnostics because alias "user" resolves via application.yml type-aliases-package!
	xmlDiags := host.diagnostics["module-a/src/main/resources/mapper/UserMapper.xml"]
	if len(xmlDiags) != 0 {
		t.Fatalf("expected 0 diagnostics on valid UserMapper.xml, got %+v", xmlDiags)
	}

	// 3. Bidirectional Definition Provider tests.
	callDef := func(req pluginapi.DefinitionProviderRequest) pluginapi.DefinitionProviderResponse {
		raw, _ := json.Marshal(req)
		out, err := host.defCB(raw)
		if err != nil {
			t.Fatalf("defCB: %v", err)
		}
		var resp pluginapi.DefinitionProviderResponse
		_ = json.Unmarshal(out, &resp)
		return resp
	}

	// XML resultType="user" -> User.java
	xmlText := files["module-a/src/main/resources/mapper/UserMapper.xml"]
	resAlias := callDef(pluginapi.DefinitionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 9, Column: 42, Text: xmlText,
	})
	if !resAlias.Handled || len(resAlias.Locations) != 1 || !strings.HasSuffix(resAlias.Locations[0].Path, "User.java") {
		t.Fatalf("expected resultType alias to jump to User.java, got %+v", resAlias)
	}

	// XML #{q.keyword} -> UserQuery.keyword field
	resField := callDef(pluginapi.DefinitionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 14, Column: 38, Text: xmlText,
	})
	if !resField.Handled || len(resField.Locations) != 1 || !strings.HasSuffix(resField.Locations[0].Path, "UserQuery.java") {
		t.Fatalf("expected #{q.keyword} to jump to UserQuery.java field, got %+v", resField)
	}

	// XML <if test="q.keyword != null"> -> UserQuery.keyword field
	resOgnl := callDef(pluginapi.DefinitionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 13, Column: 26, Text: xmlText,
	})
	if !resOgnl.Handled || len(resOgnl.Locations) != 1 || !strings.HasSuffix(resOgnl.Locations[0].Path, "UserQuery.java") {
		t.Fatalf("expected <if test> q.keyword to jump to UserQuery.java, got %+v", resOgnl)
	}

	// XML <include refid="Cols"/> -> <sql id="Cols">
	resInc := callDef(pluginapi.DefinitionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 10, Column: 32, Text: xmlText,
	})
	if !resInc.Handled || len(resInc.Locations) != 1 || resInc.Locations[0].Line != 7 {
		t.Fatalf("expected <include refid=Cols> to jump to line 7, got %+v", resInc)
	}

	// 4. Completion Provider tests (nested POJO props, jdbcType, TypeAlias, <if test>).
	callComp := func(req pluginapi.CompletionProviderRequest) pluginapi.CompletionProviderResponse {
		raw, _ := json.Marshal(req)
		out, err := host.compCB(raw)
		if err != nil {
			t.Fatalf("compCB: %v", err)
		}
		var resp pluginapi.CompletionProviderResponse
		_ = json.Unmarshal(out, &resp)
		return resp
	}

	partialPOJO := `<mapper namespace="com.example.mapper.UserMapper">
<select id="findByQuery">
  SELECT * FROM t_user WHERE name = #{q.
`
	compPOJO := callComp(pluginapi.CompletionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 2, Column: len("  SELECT * FROM t_user WHERE name = #{q."), Text: partialPOJO,
	})
	if !hasCompletionLabel(compPOJO.Items, "keyword") || !hasCompletionLabel(compPOJO.Items, "active") {
		t.Fatalf("expected nested POJO fields keyword & active, got %+v", compPOJO.Items)
	}

	partialJDBC := `<mapper namespace="com.example.mapper.UserMapper">
<select id="findByQuery">
  SELECT * FROM t_user WHERE name = #{q.keyword, jdbcType=VAR
`
	compJDBC := callComp(pluginapi.CompletionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 2, Column: len("  SELECT * FROM t_user WHERE name = #{q.keyword, jdbcType=VAR"), Text: partialJDBC,
	})
	if !hasCompletionLabel(compJDBC.Items, "VARCHAR") {
		t.Fatalf("expected VARCHAR jdbcType completion, got %+v", compJDBC.Items)
	}

	// 5. CodeAction Quick Fixes: Generate Statement, Create *Mapper.xml, Add @Param.
	callCodeAction := func(req pluginapi.CodeActionProviderRequest) pluginapi.CodeActionProviderResponse {
		raw, _ := json.Marshal(req)
		out, err := host.codeActCB(raw)
		if err != nil {
			t.Fatalf("codeActCB: %v", err)
		}
		var resp pluginapi.CodeActionProviderResponse
		_ = json.Unmarshal(out, &resp)
		return resp
	}

	// On selectMissingXml -> Generate <select> + Add @Param("id")
	caMissing := callCodeAction(pluginapi.CodeActionProviderRequest{
		Path: "module-a/src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java",
		Range: pluginapi.EditorRange{
			Start: pluginapi.EditorPosition{Line: 15, Column: 12},
			End:   pluginapi.EditorPosition{Line: 15, Column: 12},
		},
		Text: files["module-a/src/main/java/com/example/mapper/UserMapper.java"],
	})
	var genStmt *pluginapi.CodeAction
	var addParam *pluginapi.CodeAction
	for i := range caMissing.Actions {
		switch caMissing.Actions[i].ID {
		case codeaction.ActionIDGenerateStatement:
			genStmt = &caMissing.Actions[i]
		case codeaction.ActionIDAddAllParams, codeaction.ActionIDAddParam:
			addParam = &caMissing.Actions[i]
		}
	}
	if genStmt == nil || genStmt.Edit == nil || len(genStmt.Edit.Edits) == 0 {
		t.Fatalf("expected Generate XML Statement quick fix with edit, got %+v", caMissing.Actions)
	}
	if addParam == nil || addParam.Edit == nil {
		t.Fatalf("expected Add @Param refactor action, got %+v", caMissing.Actions)
	}

	// On OrderMapper.deleteExpired (no XML yet) -> Create OrderMapper.xml under module-a/src/main/resources/mapper/OrderMapper.xml with <delete>!
	caCreateXML := callCodeAction(pluginapi.CodeActionProviderRequest{
		Path: "module-a/src/main/java/com/example/mapper/OrderMapper.java", LanguageID: "java",
		Range: pluginapi.EditorRange{
			Start: pluginapi.EditorPosition{Line: 8, Column: 10},
			End:   pluginapi.EditorPosition{Line: 8, Column: 10},
		},
		Text: files["module-a/src/main/java/com/example/mapper/OrderMapper.java"],
	})
	var createAct *pluginapi.CodeAction
	for i := range caCreateXML.Actions {
		if caCreateXML.Actions[i].ID == codeaction.ActionIDCreateMapperXML {
			createAct = &caCreateXML.Actions[i]
		}
	}
	if createAct == nil || createAct.Edit == nil || len(createAct.Edit.CreateFiles) != 1 {
		t.Fatalf("expected Create OrderMapper.xml action, got %+v", caCreateXML.Actions)
	}
	cf := createAct.Edit.CreateFiles[0]
	if cf.Path != "module-a/src/main/resources/mapper/OrderMapper.xml" || !strings.Contains(cf.Text, `<delete id="deleteExpired">`) {
		t.Fatalf("unexpected generated OrderMapper.xml: path=%q text=%q", cf.Path, cf.Text)
	}

	// 6. Rename Provider (Mode: "augment"): renaming findByQuery updates BOTH UserMapper.xml and UserExtMapper.xml!
	renReq, _ := json.Marshal(pluginapi.RenameProviderRequest{
		Path: "module-a/src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java",
		Line: 13, Column: 18, NewName: "searchByQuery",
		Text: files["module-a/src/main/java/com/example/mapper/UserMapper.java"],
	})
	renRaw, err := host.renameCB(renReq)
	if err != nil {
		t.Fatalf("renameCB: %v", err)
	}
	var renResp pluginapi.RenameProviderResponse
	_ = json.Unmarshal(renRaw, &renResp)
	if !renResp.Handled || renResp.Mode != pluginapi.RenameModeAugment || len(renResp.Edits) != 2 {
		t.Fatalf("expected augment rename across 2 XML files, got %+v", renResp)
	}

	// 7. Jump Between Mapper and XML action on UserMapper.findByQuery -> calls ShowLocations (2 targets).
	host.activeDoc = &pluginapi.EditorDocumentSnapshot{
		ID: "d1", Path: "module-a/src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java", Text: files["module-a/src/main/java/com/example/mapper/UserMapper.java"],
		Caret: pluginapi.EditorPosition{Line: 13, Column: 18},
	}
	_, err = host.actions[actionJumpBetweenMapperAndXML](nil)
	if err != nil {
		t.Fatalf("jump action: %v", err)
	}
	if len(host.shownLocs) != 1 || len(host.shownLocs[0].Locations) != 2 {
		t.Fatalf("expected ShowLocations with 2 XML targets, got %+v", host.shownLocs)
	}

	// 8. Incremental document_changed on XML clears missing_statement diagnostic on Java Mapper!
	updatedXML := strings.Replace(xmlText, "</mapper>", `    <select id="selectMissingXml" resultType="user">SELECT * FROM t_user WHERE id = #{id}</select>`+"\n</mapper>", 1)
	evBytes, _ := json.Marshal(pluginapi.WorkspaceEvent{
		Event: pluginapi.WorkspaceEventDocumentChanged,
		Document: &pluginapi.WorkspaceEventDocument{
			ID: "d2", Path: "module-a/src/main/resources/mapper/UserMapper.xml",
			LanguageID: "xml", Version: 2, Text: updatedXML,
		},
	})
	if _, err := host.wsEventCB(evBytes); err != nil {
		t.Fatalf("wsEventCB: %v", err)
	}
	if got := host.diagnostics["module-a/src/main/java/com/example/mapper/UserMapper.java"]; len(got) != 0 {
		t.Fatalf("expected missing_statement diagnostic to clear after incremental XML edit, got %+v", got)
	}
}

func TestXMLDiagnosticsAndOGNLValidation(t *testing.T) {
	files := map[string]string{
		"src/main/resources/mapper/BrokenMapper.xml": `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.NoSuchMapper">
    <select id="ghost" resultMap="MissingMap" resultType="UnknownType">
        SELECT <include refid="MissingSql"/> FROM t
        <if test="status === 1">AND a = 1</if>
        <if test="status = 2">AND b = 2</if>
        <if test="">AND c = 3</if>
        <if test="(a == 1">AND d = 4</if>
    </select>
</mapper>
`,
	}
	host := newMockHost("/workspace/broken", true, files)
	host.openDocs = []pluginapi.WorkspaceDocumentInfo{
		{ID: "x1", Path: "src/main/resources/mapper/BrokenMapper.xml", LanguageID: "xml", Version: 1},
	}
	ctrl := newMybatisXController(pluginapi.NewClient(host))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	diags := host.diagnostics["src/main/resources/mapper/BrokenMapper.xml"]
	codes := make(map[string]bool)
	for _, d := range diags {
		codes[d.Code] = true
	}
	for _, want := range []string{
		diagnostics.CodeInvalidNamespace,
		diagnostics.CodeInvalidResultMap,
		diagnostics.CodeInvalidTypeAlias,
		diagnostics.CodeInvalidRefID,
		diagnostics.CodeOgnlTripleEquals,
		diagnostics.CodeOgnlAssignment,
		diagnostics.CodeOgnlEmpty,
		diagnostics.CodeOgnlUnbalanced,
	} {
		if !codes[want] {
			t.Fatalf("expected diagnostic code %q in %+v", want, diags)
		}
	}
}

func TestRestrictedModeProtectionAndChineseLocale(t *testing.T) {
	files := sampleSpringMyBatisProject()
	host := newMockHost("/workspace/untrusted", false, files)
	host.settings["locale"] = "zh-Hans"
	host.openDocs = []pluginapi.WorkspaceDocumentInfo{
		{ID: "d1", Path: "module-a/src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java", Version: 1},
	}
	ctrl := newMybatisXController(pluginapi.NewClient(host))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	// Read-only diagnostics still work and use Simplified Chinese.
	diags := host.diagnostics["module-a/src/main/java/com/example/mapper/UserMapper.java"]
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "未找到方法") {
		t.Fatalf("expected zh-Hans diagnostic in Restricted Mode, got %+v", diags)
	}

	// CodeAction must NOT attach file-modifying Edit in Restricted Mode, and execute must return Restricted Mode notice.
	raw, _ := json.Marshal(pluginapi.CodeActionProviderRequest{
		Path: "module-a/src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java",
		Range: pluginapi.EditorRange{
			Start: pluginapi.EditorPosition{Line: 15, Column: 12},
			End:   pluginapi.EditorPosition{Line: 15, Column: 12},
		},
		Text: files["module-a/src/main/java/com/example/mapper/UserMapper.java"],
	})
	out, _ := host.codeActCB(raw)
	var caResp pluginapi.CodeActionProviderResponse
	_ = json.Unmarshal(out, &caResp)
	for _, act := range caResp.Actions {
		if act.Edit != nil {
			t.Fatalf("Restricted Mode must not emit direct WorkspaceEdit: %+v", act)
		}
	}

	// Invoking Generate Statement action in Restricted Mode must NOT call ApplyWorkspaceEdit.
	host.activeDoc = &pluginapi.EditorDocumentSnapshot{
		ID: "d1", Path: "module-a/src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java", Text: files["module-a/src/main/java/com/example/mapper/UserMapper.java"],
		Caret: pluginapi.EditorPosition{Line: 15, Column: 12},
	}
	_, _ = host.actions[actionGenerateStatement](nil)
	if len(host.appliedEdit) != 0 {
		t.Fatalf("Restricted Mode must block ApplyWorkspaceEdit, got %+v", host.appliedEdit)
	}
	if len(host.balloons) == 0 || !strings.Contains(host.balloons[0].Body, "受限模式") {
		t.Fatalf("expected Restricted Mode balloon warning, got %+v", host.balloons)
	}

	// Rename must also refuse in Restricted Mode.
	renReq, _ := json.Marshal(pluginapi.RenameProviderRequest{
		Path: "module-a/src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java",
		Line: 13, Column: 18, NewName: "renamed",
		Text: files["module-a/src/main/java/com/example/mapper/UserMapper.java"],
	})
	renOut, _ := host.renameCB(renReq)
	var renResp pluginapi.RenameProviderResponse
	_ = json.Unmarshal(renOut, &renResp)
	if renResp.Handled {
		t.Fatalf("expected Rename to be blocked in Restricted Mode, got %+v", renResp)
	}
}

func hasCompletionLabel(items []pluginapi.CompletionItem, label string) bool {
	for _, it := range items {
		if it.Label == label {
			return true
		}
	}
	return false
}

func TestReviewRegressionSuite(t *testing.T) {
	files := sampleSpringMyBatisProject()
	// Add a second resultMap + nested property + XML entity OGNL expressions + non-mapper interface.
	files["module-a/src/main/resources/mapper/UserMapper.xml"] = `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <resultMap id="UserMap" type="user">
        <id column="id" property="id"/>
        <result column="kw" property="query.keyword"/>
    </resultMap>
    <resultMap id="QueryMap" type="com.example.entity.UserQuery">
        <result column="kw" property="keyword"/>
    </resultMap>

    <sql id="Cols">id, user_name</sql>

    <select id="findByQuery" resultType="user">
        SELECT <include refid="Cols"/>
        FROM t_user
        <where>
            <if test="q.keyword != null and q.keyword != &apos;&apos; and age &gt;= 18 and age &lt;= 60 and tag != &quot;x&quot;">
                AND user_name = #{q.keyword, jdbcType=VARCHAR}
            </if>
        </where>
    </select>
</mapper>
`
	files["module-a/src/main/java/com/example/service/PlainInterface.java"] = `package com.example.service;

public interface PlainInterface {
    void doWork(String input);
}
`
	files["module-a/src/main/java/com/example/mapper/ImportBodyMapper.java"] = `package com.example.mapper;

import org.apache.ibatis.annotations.Mapper;

@Mapper
public interface ImportBodyMapper {
    default String demo() {
        String s = "\nimport fake.ShouldNotMatter;\n";
        return s;
    }
    int countByName(String name);
}
`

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

	// 1. OGNL XML entities (&gt;=, &lt;=, &apos;, &quot;) must produce ZERO diagnostics.
	if diags := host.diagnostics["module-a/src/main/resources/mapper/UserMapper.xml"]; len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics for XML-escaped OGNL entities, got %+v", diags)
	}

	// 2. Nested <result property="query.keyword"/> jumps directly to UserQuery.java (owner of keyword).
	xmlText := files["module-a/src/main/resources/mapper/UserMapper.xml"]
	defReq, _ := json.Marshal(pluginapi.DefinitionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 4, Column: 42, Text: xmlText,
	})
	defOut, _ := host.defCB(defReq)
	var defResp pluginapi.DefinitionProviderResponse
	_ = json.Unmarshal(defOut, &defResp)
	if !defResp.Handled || len(defResp.Locations) != 1 || !strings.HasSuffix(defResp.Locations[0].Path, "UserQuery.java") {
		t.Fatalf("expected nested resultMap property query.keyword to jump to UserQuery.java, got %+v", defResp)
	}

	// 3. Completion for <result property="..."/> in SECOND <resultMap> uses UserQuery fields (not User fields).
	compSecondRM := `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <resultMap id="UserMap" type="user">
        <id column="id" property="id"/>
    </resultMap>
    <resultMap id="QueryMap" type="com.example.entity.UserQuery">
        <result column="kw" property=""/>
    </resultMap>
</mapper>
`
	compReq, _ := json.Marshal(pluginapi.CompletionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 6, Column: len(`        <result column="kw" property="`), Text: compSecondRM,
	})
	compOut, _ := host.compCB(compReq)
	var compResp pluginapi.CompletionProviderResponse
	_ = json.Unmarshal(compOut, &compResp)
	if !hasCompletionLabel(compResp.Items, "keyword") || hasCompletionLabel(compResp.Items, "userName") {
		t.Fatalf("expected second resultMap property completion to offer UserQuery fields only, got %+v", compResp.Items)
	}

	// 4. Placeholder attribute completion with non-ASCII prefix computes exact UTF-16 ReplaceRange.
	utf16XML := "<mapper namespace=\"com.example.mapper.UserMapper\">\n<select id=\"findByQuery\">\n  -- 中文注释 #{q.keyword, jdbcType=VAR\n"
	utf16Req, _ := json.Marshal(pluginapi.CompletionProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 2, Column: len([]rune("  -- 中文注释 #{q.keyword, jdbcType=VAR")), Text: utf16XML,
	})
	utf16Out, _ := host.compCB(utf16Req)
	var utf16Resp pluginapi.CompletionProviderResponse
	_ = json.Unmarshal(utf16Out, &utf16Resp)
	if len(utf16Resp.Items) == 0 || utf16Resp.Items[0].Label != "VARCHAR" {
		t.Fatalf("expected VARCHAR completion, got %+v", utf16Resp.Items)
	}
	wantCol := len([]rune("  -- 中文注释 #{q.keyword, jdbcType="))
	if utf16Resp.Items[0].ReplaceRange.Start.Column != wantCol {
		t.Fatalf("UTF-16 placeholder attr replace start col = %d, want %d", utf16Resp.Items[0].ReplaceRange.Start.Column, wantCol)
	}

	// 5. renameFromXML uses live req.Text and avoids duplicating active normPath's own st.IDRange,
	// while updating sibling UserExtMapper.xml and UserMapper.java. Also rejects invalid NewName.
	shiftedXML := "\n\n" + xmlText // shifted by 2 lines compared to cached store!
	renXMLReq, _ := json.Marshal(pluginapi.RenameProviderRequest{
		Path: "module-a/src/main/resources/mapper/UserMapper.xml", LanguageID: "xml",
		Line: 14, Column: 20, NewName: "searchUsers", Text: shiftedXML,
	})
	renXMLOut, _ := host.renameCB(renXMLReq)
	var renXMLResp pluginapi.RenameProviderResponse
	_ = json.Unmarshal(renXMLOut, &renXMLResp)
	if !renXMLResp.Handled || renXMLResp.Mode != pluginapi.RenameModeAugment {
		t.Fatalf("expected handled augment rename from XML, got %+v", renXMLResp)
	}
	if _, dupSelf := renXMLResp.Edits["module-a/src/main/resources/mapper/UserMapper.xml"]; dupSelf {
		t.Fatalf("renameFromXML in augment mode must not duplicate/overlap active XML st.IDRange: %+v", renXMLResp.Edits)
	}
	if _, ok := renXMLResp.Edits["module-a/src/main/resources/mapper/UserExtMapper.xml"]; !ok {
		t.Fatalf("expected sibling UserExtMapper.xml edit, got %+v", renXMLResp.Edits)
	}
	if _, ok := renXMLResp.Edits["module-a/src/main/java/com/example/mapper/UserMapper.java"]; !ok {
		t.Fatalf("expected UserMapper.java edit, got %+v", renXMLResp.Edits)
	}

	// Reject illegal identifier in Rename.
	badRenReq, _ := json.Marshal(pluginapi.RenameProviderRequest{
		Path: "module-a/src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java",
		Line: 13, Column: 18, NewName: `bad"id<script>`, Text: files["module-a/src/main/java/com/example/mapper/UserMapper.java"],
	})
	badRenOut, _ := host.renameCB(badRenReq)
	var badRenResp pluginapi.RenameProviderResponse
	_ = json.Unmarshal(badRenOut, &badRenResp)
	if badRenResp.Handled {
		t.Fatalf("expected invalid rename identifier to be rejected, got %+v", badRenResp)
	}

	// 6. Add @Param is NOT offered on PlainInterface or default/static methods; and findImportInsertLine stops before interface.
	plainCA, _ := json.Marshal(pluginapi.CodeActionProviderRequest{
		Path: "module-a/src/main/java/com/example/service/PlainInterface.java", LanguageID: "java",
		Range: pluginapi.EditorRange{Start: pluginapi.EditorPosition{Line: 3, Column: 20}, End: pluginapi.EditorPosition{Line: 3, Column: 20}},
		Text:  files["module-a/src/main/java/com/example/service/PlainInterface.java"],
	})
	plainOut, _ := host.codeActCB(plainCA)
	var plainResp pluginapi.CodeActionProviderResponse
	_ = json.Unmarshal(plainOut, &plainResp)
	if len(plainResp.Actions) != 0 {
		t.Fatalf("non-mapper interface must not receive MybatisX code actions, got %+v", plainResp.Actions)
	}

	impBodyCA, _ := json.Marshal(pluginapi.CodeActionProviderRequest{
		Path: "module-a/src/main/java/com/example/mapper/ImportBodyMapper.java", LanguageID: "java",
		Range: pluginapi.EditorRange{Start: pluginapi.EditorPosition{Line: 10, Column: 25}, End: pluginapi.EditorPosition{Line: 10, Column: 25}},
		Text:  files["module-a/src/main/java/com/example/mapper/ImportBodyMapper.java"],
	})
	impBodyOut, _ := host.codeActCB(impBodyCA)
	var impBodyResp pluginapi.CodeActionProviderResponse
	_ = json.Unmarshal(impBodyOut, &impBodyResp)
	var paramAct *pluginapi.CodeAction
	for i := range impBodyResp.Actions {
		if impBodyResp.Actions[i].ID == codeaction.ActionIDAddParam {
			paramAct = &impBodyResp.Actions[i]
		}
	}
	if paramAct == nil || paramAct.Edit == nil {
		t.Fatalf("expected Add @Param action, got %+v", impBodyResp.Actions)
	}
	impEdits := paramAct.Edit.Edits["module-a/src/main/java/com/example/mapper/ImportBodyMapper.java"]
	if len(impEdits) < 2 || impEdits[0].StartLine != 3 {
		t.Fatalf("import must be inserted at line 3 (before @Mapper), not inside method body: %+v", impEdits)
	}

	// 7. Closing an unsaved dirty XML buffer reverts index from disk and restores Java missing-statement diagnostic.
	dirtyXML := strings.Replace(xmlText, "</mapper>", `    <select id="selectMissingXml" resultType="user">SELECT 1</select>`+"\n</mapper>", 1)
	chgEv, _ := json.Marshal(pluginapi.WorkspaceEvent{
		Event: pluginapi.WorkspaceEventDocumentChanged,
		Document: &pluginapi.WorkspaceEventDocument{
			ID: "d2", Path: "module-a/src/main/resources/mapper/UserMapper.xml",
			LanguageID: "xml", Version: 2, Text: dirtyXML,
		},
	})
	_, _ = host.wsEventCB(chgEv)
	if len(host.diagnostics["module-a/src/main/java/com/example/mapper/UserMapper.java"]) != 0 {
		t.Fatalf("expected 0 diagnostics while unsaved XML adds selectMissingXml")
	}
	closeEv, _ := json.Marshal(pluginapi.WorkspaceEvent{
		Event: pluginapi.WorkspaceEventDocumentClosed,
		Document: &pluginapi.WorkspaceEventDocument{
			ID: "d2", Path: "module-a/src/main/resources/mapper/UserMapper.xml",
		},
	})
	_, _ = host.wsEventCB(closeEv)
	if got := host.diagnostics["module-a/src/main/java/com/example/mapper/UserMapper.java"]; len(got) != 1 || got[0].Code != diagnostics.CodeMissingStatement {
		t.Fatalf("expected missing_statement diagnostic to return after closing unsaved XML, got %+v", got)
	}

	// 8. Settings change (bird -> classic) refreshes open gutter markers on active_changed.
	beforeSVG := host.gutters["module-a/src/main/java/com/example/mapper/UserMapper.java"][0].IconSVG
	host.settings["icon_style"] = "classic"
	actEv, _ := json.Marshal(pluginapi.WorkspaceEvent{
		Event: pluginapi.WorkspaceEventActiveChanged,
		Document: &pluginapi.WorkspaceEventDocument{
			ID: "d1", Path: "module-a/src/main/java/com/example/mapper/UserMapper.java",
		},
	})
	_, _ = host.wsEventCB(actEv)
	afterSVG := host.gutters["module-a/src/main/java/com/example/mapper/UserMapper.java"][0].IconSVG
	if afterSVG == beforeSVG {
		t.Fatalf("expected gutter icon SVG to refresh after icon_style changed to classic")
	}
}

func TestManifestMetadataAndNoStandaloneToolWindow(t *testing.T) {
	host := newMockHost("/workspace/demo", true, nil)
	ctrl := newMybatisXController(pluginapi.NewClient(host))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer ctrl.deactivate()

	if len(host.registeredToolWins) != 0 {
		t.Fatalf("expected no standalone tool windows registered, got %+v", host.registeredToolWins)
	}
	if host.runOutCB != nil {
		t.Fatal("expected no run output subscription without standalone SQL Log tool window")
	}
	if _, exists := host.actions["nativeidea.mybatisx.openSqlLog"]; exists {
		t.Fatal("unexpected legacy nativeidea.mybatisx.openSqlLog action registered")
	}

	raw, err := os.ReadFile("nativeidea-plugin.yaml")
	if err != nil {
		t.Fatalf("read nativeidea-plugin.yaml: %v", err)
	}

	// Strict v0.1.4/v0.1.5-compatible manifest schema with KnownFields(true)
	// matching NativeIDEA host ParsePluginManifest to prevent accidentally
	// introducing fields unsupported by min_ide_version (e.g. on_use).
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
		t.Fatalf("strict v0.1.4 KnownFields(true) decode of nativeidea-plugin.yaml failed: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("unexpected trailing YAML document in nativeidea-plugin.yaml: %v", err)
	}

	if len(manifest.Contributes.ToolWindows) != 0 {
		t.Fatalf("expected 0 tool windows in manifest, got %+v", manifest.Contributes.ToolWindows)
	}
	for _, ev := range manifest.ActivationEvents {
		if ev == "onView:nativeidea.mybatisx.sqlLog" || ev == "onCommand:nativeidea.mybatisx.openSqlLog" {
			t.Fatalf("unexpected removed SQL Log tool window activation event %q in manifest", ev)
		}
	}
	for _, act := range manifest.Contributes.Actions {
		if act.ID == "nativeidea.mybatisx.openSqlLog" {
			t.Fatalf("unexpected removed SQL Log tool window action %q in manifest", act.ID)
		}
	}

	if manifest.ID != mybatisxPluginID {
		t.Fatalf("nativeidea-plugin.yaml id = %q, want %q", manifest.ID, mybatisxPluginID)
	}
	if manifest.Version != mybatisxPluginVersion {
		t.Fatalf("nativeidea-plugin.yaml version = %q, want %q", manifest.Version, mybatisxPluginVersion)
	}
	if manifest.MinIDEVersion != "0.1.7" {
		t.Fatalf("nativeidea-plugin.yaml min_ide_version = %q, want %q", manifest.MinIDEVersion, "0.1.7")
	}

	hasGenFromDBAction := false
	for _, act := range manifest.Contributes.Actions {
		if act.ID == actionGenerateFromDatabase {
			hasGenFromDBAction = true
			break
		}
	}
	if !hasGenFromDBAction {
		t.Fatalf("expected action %q in nativeidea-plugin.yaml", actionGenerateFromDatabase)
	}

	extRaw, err := os.ReadFile("nativeext.yaml")
	if err != nil {
		t.Fatalf("read nativeext.yaml: %v", err)
	}
	var extManifest struct {
		ID      string `yaml:"id"`
		Version string `yaml:"version"`
	}
	if err := yaml.Unmarshal(extRaw, &extManifest); err != nil {
		t.Fatalf("unmarshal nativeext.yaml: %v", err)
	}
	if extManifest.ID != mybatisxPluginID || extManifest.Version != mybatisxPluginVersion {
		t.Fatalf("nativeext.yaml mismatch: id=%q version=%q, want id=%q version=%q", extManifest.ID, extManifest.Version, mybatisxPluginID, mybatisxPluginVersion)
	}
}
