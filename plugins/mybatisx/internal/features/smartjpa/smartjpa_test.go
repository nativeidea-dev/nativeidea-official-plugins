package smartjpa

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
)

func buildUserStore(t *testing.T) *index.Store {
	t.Helper()
	store := index.NewStore()
	store.Reset("/workspace/demo", true)
	store.UpdateFile("src/main/java/com/example/entity/User.java", `package com.example.entity;

import com.baomidou.mybatisplus.annotation.TableField;
import com.baomidou.mybatisplus.annotation.TableId;
import com.baomidou.mybatisplus.annotation.TableName;
import java.time.LocalDateTime;

@TableName("t_user")
public class User {
    @TableId("id")
    private Long id;
    @TableField("user_name")
    private String userName;
    private Integer age;
    private Boolean active;
    private String email;
    private LocalDateTime createdAt;
    @TableField(exist = false)
    private String tempToken;
}
`)
	store.UpdateFile("src/main/java/com/example/mapper/UserMapper.java", `package com.example.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.entity.User;
import org.apache.ibatis.annotations.Mapper;

@Mapper
public interface UserMapper extends BaseMapper<User> {
    selectByUserNameAndAgeGreaterThanEqualOrderByCreatedAtDesc
}
`)
	store.UpdateFile("src/main/resources/mapper/UserMapper.xml", `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
</mapper>
`)
	return store
}

func TestParseAndRenderAllOperatorsAndDialects(t *testing.T) {
	store := buildUserStore(t)
	mapper := store.MapperByFQN("com.example.mapper.UserMapper")
	entityType := store.ResolveEntityForMapper(mapper)
	entity := ExtractEntityMeta(entityType, store.ProjectConfig())

	if entity.TableName != "t_user" {
		t.Fatalf("table = %q, want t_user", entity.TableName)
	}
	for _, c := range entity.Columns {
		if c.FieldName == "tempToken" {
			t.Fatalf("@TableField(exist = false) field tempToken should be excluded")
		}
	}

	cases := []struct {
		method      string
		dialect     string
		wantAction  ActionKind
		wantReturn  string
		wantSubstrs []string
	}{
		{
			method:     "selectByUserNameContainingAndAgeBetweenAndEmailIsNotNullOrderByCreatedAtDesc",
			dialect:    "mysql",
			wantAction: ActionSelect,
			wantReturn: "List<User>",
			wantSubstrs: []string{
				"SELECT id, user_name, age, active, email, created_at",
				"FROM t_user",
				"user_name LIKE CONCAT('%', #{userName}, '%')",
				"AND age BETWEEN #{beginAge} AND #{endAge}",
				"AND email IS NOT NULL",
				"ORDER BY created_at DESC",
			},
		},
		{
			method:     "findById",
			dialect:    "postgresql",
			wantAction: ActionSelect,
			wantReturn: "Optional<User>",
			wantSubstrs: []string{
				"WHERE id = #{id}",
			},
		},
		{
			method:     "getByUserNameStartingWithOrEmailEndingWith",
			dialect:    "postgresql",
			wantAction: ActionSelect,
			wantReturn: "List<User>",
			wantSubstrs: []string{
				"user_name LIKE (#{userName} || '%')",
				"OR email LIKE ('%' || #{email})",
			},
		},
		{
			method:     "queryByAgeGreaterThanAndAgeLessThanEqualAndActiveTrue",
			dialect:    "oracle",
			wantAction: ActionSelect,
			wantReturn: "List<User>",
			wantSubstrs: []string{
				"age &gt; #{age}",
				"AND age &lt;= #{age2}",
				"AND active = 1",
			},
		},
		{
			method:     "countByActiveFalseAndEmailIsNull",
			dialect:    "mysql",
			wantAction: ActionCount,
			wantReturn: "long",
			wantSubstrs: []string{
				"SELECT COUNT(*)",
				"active = FALSE",
				"AND email IS NULL",
			},
		},
		{
			method:     "existsByUserNameNotLike",
			dialect:    "oracle",
			wantAction: ActionExists,
			wantReturn: "boolean",
			wantSubstrs: []string{
				"EXISTS",
				"user_name NOT LIKE #{userName}",
				"FROM DUAL",
			},
		},
		{
			method:     "deleteByIdIn",
			dialect:    "mysql",
			wantAction: ActionDelete,
			wantReturn: "int",
			wantSubstrs: []string{
				"DELETE FROM t_user",
				"id IN",
				`<foreach collection="idList" item="item"`,
			},
		},
		{
			method:     "removeByAgeNotInAndAgeGreaterThanEqualAndAgeLessThan",
			dialect:    "postgresql",
			wantAction: ActionDelete,
			wantReturn: "int",
			wantSubstrs: []string{
				"age NOT IN",
				"AND age &gt;= #{age}",
				"AND age &lt; #{age2}",
			},
		},
		{
			method:     "updateUserNameAndEmailById",
			dialect:    "mysql",
			wantAction: ActionUpdate,
			wantReturn: "int",
			wantSubstrs: []string{
				"UPDATE t_user",
				"SET user_name = #{userName}, email = #{email}",
				"WHERE id = #{id}",
			},
		},
		{
			method:     "insertBatch",
			dialect:    "mysql",
			wantAction: ActionInsertBatch,
			wantReturn: "int",
			wantSubstrs: []string{
				"INSERT INTO t_user",
				`<foreach collection="list" item="item" separator=",">`,
				"#{item.userName}",
			},
		},
		{
			method:     "insertBatch",
			dialect:    "oracle",
			wantAction: ActionInsertBatch,
			wantReturn: "int",
			wantSubstrs: []string{
				"INSERT ALL",
				"INTO t_user",
				"SELECT 1 FROM DUAL",
			},
		},
		{
			method:     "insertSelective",
			dialect:    "postgresql",
			wantAction: ActionInsertSelective,
			wantReturn: "int",
			wantSubstrs: []string{
				"INSERT INTO t_user",
				`<trim prefix="(" suffix=")" suffixOverrides=",">`,
				`<if test="user.userName != null">user_name,</if>`,
				`<if test="user.userName != null">#{user.userName},</if>`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.method+"_"+tc.dialect, func(t *testing.T) {
			q, ok := ParseMethodName(tc.method, entity)
			if !ok {
				t.Fatalf("ParseMethodName(%q) failed", tc.method)
			}
			if q.Action != tc.wantAction {
				t.Fatalf("action = %q, want %q", q.Action, tc.wantAction)
			}
			if q.ReturnJava != tc.wantReturn {
				t.Fatalf("return = %q, want %q", q.ReturnJava, tc.wantReturn)
			}
			sqlBody, _ := RenderSQL(q, tc.dialect)
			for _, sub := range tc.wantSubstrs {
				if !strings.Contains(sqlBody, sub) {
					t.Errorf("SQL missing %q:\n%s", sub, sqlBody)
				}
			}
		})
	}
}

func TestAnnotationSQLAndJDK17TextBlock(t *testing.T) {
	store := buildUserStore(t)
	mapper := store.MapperByFQN("com.example.mapper.UserMapper")
	entity := ExtractEntityMeta(store.ResolveEntityForMapper(mapper), store.ProjectConfig())

	q, ok := ParseMethodName("selectByAgeGreaterThan", entity)
	if !ok {
		t.Fatal("expected parse ok")
	}
	anno, code := RenderAnnotationSQL(q, "mysql", "java", true)
	if anno != "Select" {
		t.Fatalf("anno = %q, want Select", anno)
	}
	if !strings.Contains(code, `"""`) || !strings.Contains(code, "age > #{age}") {
		t.Fatalf("expected JDK17 text block with decoded '>', got:\n%s", code)
	}

	// Dynamic annotation SQL must be wrapped in <script>.
	qIn, ok := ParseMethodName("deleteByIdIn", entity)
	if !ok {
		t.Fatal("expected deleteByIdIn parse ok")
	}
	annoDel, codeDel := RenderAnnotationSQL(qIn, "mysql", "java", false)
	if annoDel != "Delete" {
		t.Fatalf("anno = %q, want Delete", annoDel)
	}
	if !strings.Contains(codeDel, "<script>") || !strings.Contains(codeDel, "</script>") {
		t.Fatalf("expected <script> wrapper in annotation SQL, got:\n%s", codeDel)
	}
}

func TestChainedCompletionAndCodeActions(t *testing.T) {
	store := buildUserStore(t)
	settings := model.DefaultSettings()

	// 1. Completion after "selectByUserName" -> operators + And/Or/OrderBy + full signature.
	src := `package com.example.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.entity.User;
import org.apache.ibatis.annotations.Mapper;

@Mapper
public interface UserMapper extends BaseMapper<User> {
    selectByUserName
}
`
	resp := Complete(store, pluginapi.CompletionProviderRequest{
		Path:       "src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java",
		Line:       8,
		Column:     len("    selectByUserName"),
		Text:       src,
	}, settings)

	labels := make(map[string]bool)
	for _, it := range resp.Items {
		labels[it.Label] = true
	}
	for _, want := range []string{
		"selectByUserNameLike",
		"selectByUserNameContaining",
		"selectByUserNameIn",
		"selectByUserNameAnd",
		"selectByUserNameOrderBy",
	} {
		if !labels[want] {
			t.Errorf("missing chained completion %q; got %d items", want, len(resp.Items))
		}
	}

	// 2. CodeActions on bare stub line produce both XML and Annotation actions.
	jf := javaparser.Parse("src/main/java/com/example/mapper/UserMapper.java", src)
	actions := CodeActions(store, jf, pluginapi.CodeActionProviderRequest{
		Phase:      pluginapi.CodeActionPhaseProvide,
		Path:       "src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java",
		Range: pluginapi.EditorRange{
			Start: pluginapi.EditorPosition{Line: 8, Column: 6},
			End:   pluginapi.EditorPosition{Line: 8, Column: 6},
		},
		Text: src,
	}, settings)
	if len(actions) != 2 {
		t.Fatalf("got %d SmartJPA actions, want 2", len(actions))
	}
	if actions[0].ID != ActionIDGenerateXML || actions[0].Edit == nil {
		t.Fatalf("expected XML SmartJPA action with edit, got %+v", actions[0])
	}
	xmlEdits := actions[0].Edit.Edits["src/main/resources/mapper/UserMapper.xml"]
	if len(xmlEdits) == 0 || !strings.Contains(xmlEdits[0].NewText, `id="selectByUserName"`) {
		t.Fatalf("unexpected XML edit: %+v", xmlEdits)
	}
	if actions[1].ID != ActionIDGenerateAnnotation || actions[1].Edit == nil {
		t.Fatalf("expected annotation SmartJPA action with edit, got %+v", actions[1])
	}
	javaAnnoEdits := actions[1].Edit.Edits["src/main/java/com/example/mapper/UserMapper.java"]
	joined := ""
	for _, e := range javaAnnoEdits {
		joined += e.NewText
	}
	if !strings.Contains(joined, "@Select") || !strings.Contains(joined, `List<User> selectByUserName(@Param("userName") String userName);`) {
		t.Fatalf("unexpected annotation edits: %s", joined)
	}
}

func TestSmartJPAP1IServiceContextFilterDedupAndImports(t *testing.T) {
	store := buildUserStore(t)
	settings := model.DefaultSettings()

	// 1. IService<User> must NOT trigger Mapper XML / @Select CodeActions.
	svcSrc := `package com.example.service;
import com.baomidou.mybatisplus.extension.service.IService;
import com.example.entity.User;
public interface UserService extends IService<User> {
    selectByUserName
}
`
	jfSvc := javaparser.Parse("src/main/java/com/example/service/UserService.java", svcSrc)
	svcActions := CodeActions(store, jfSvc, pluginapi.CodeActionProviderRequest{
		Phase:      pluginapi.CodeActionPhaseProvide,
		Path:       "src/main/java/com/example/service/UserService.java",
		LanguageID: "java",
		Range: pluginapi.EditorRange{
			Start: pluginapi.EditorPosition{Line: 4, Column: 6},
			End:   pluginapi.EditorPosition{Line: 4, Column: 6},
		},
		Text: svcSrc,
	}, settings)
	if len(svcActions) != 0 {
		t.Fatalf("IService must not receive Mapper SmartJPA CodeActions, got %+v", svcActions)
	}

	// 2. Completion must skip comments, annotations, parameter lists, and method bodies;
	// when return type is already typed, InsertText must not duplicate return type.
	ctxSrc := `package com.example.mapper;
import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.entity.User;
import org.apache.ibatis.annotations.Mapper;
@Mapper
public interface UserMapper extends BaseMapper<User> {
    // selectBy
    @Select("selectBy")
    default int helper(String selectBy) {
        selectBy
    }
    List<User> selectByUserName
}
`
	// Inside comment -> 0 items
	if r := Complete(store, pluginapi.CompletionProviderRequest{Path: "src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java", Line: 6, Column: 15, Text: ctxSrc}, settings); len(r.Items) != 0 {
		t.Fatalf("expected 0 completions inside comment, got %d", len(r.Items))
	}
	// Inside parameter list -> 0 items
	if r := Complete(store, pluginapi.CompletionProviderRequest{Path: "src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java", Line: 8, Column: 38, Text: ctxSrc}, settings); len(r.Items) != 0 {
		t.Fatalf("expected 0 completions inside param list, got %d", len(r.Items))
	}
	// Inside default method body -> 0 items
	if r := Complete(store, pluginapi.CompletionProviderRequest{Path: "src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java", Line: 9, Column: 16, Text: ctxSrc}, settings); len(r.Items) != 0 {
		t.Fatalf("expected 0 completions inside method body, got %d", len(r.Items))
	}
	// After existing return type "List<User> " -> InsertText should NOT duplicate "List<User> "
	rDecl := Complete(store, pluginapi.CompletionProviderRequest{
		Path:       "src/main/java/com/example/mapper/UserMapper.java",
		LanguageID: "java",
		Line:       11,
		Column:     len("    List<User> selectByUserName"),
		Text:       ctxSrc,
	}, settings)
	if len(rDecl.Items) == 0 || strings.HasPrefix(rDecl.Items[0].InsertText, "List<User>") {
		t.Fatalf("expected non-duplicated InsertText after existing return type, got %+v", rDecl.Items)
	}

	// 3. buildMissingImports includes LocalDateTime when query uses createdAt, and deduplicates existing XML statements.
	dateStub := `package com.example.mapper;
import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.entity.User;
import org.apache.ibatis.annotations.Mapper;
@Mapper
public interface UserMapper extends BaseMapper<User> {
    selectByCreatedAtGreaterThan
}
`
	jfDate := javaparser.Parse("src/main/java/com/example/mapper/UserMapper.java", dateStub)
	dateActs := CodeActions(store, jfDate, pluginapi.CodeActionProviderRequest{
		Phase: pluginapi.CodeActionPhaseProvide,
		Path:  "src/main/java/com/example/mapper/UserMapper.java",
		Range: pluginapi.EditorRange{Start: pluginapi.EditorPosition{Line: 6, Column: 6}, End: pluginapi.EditorPosition{Line: 6, Column: 6}},
		Text:  dateStub,
	}, settings)
	if len(dateActs) == 0 || dateActs[0].Edit == nil {
		t.Fatalf("expected SmartJPA action for createdAt")
	}
	javaEdits := ""
	for _, e := range dateActs[0].Edit.Edits["src/main/java/com/example/mapper/UserMapper.java"] {
		javaEdits += e.NewText
	}
	if !strings.Contains(javaEdits, "import java.time.LocalDateTime;") {
		t.Fatalf("expected LocalDateTime import in SmartJPA edit:\n%s", javaEdits)
	}

	// Deduplication: if XML already has selectByCreatedAtGreaterThan, XML edit must be skipped.
	store.UpdateFile("src/main/resources/mapper/UserMapper.xml", `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <select id="selectByCreatedAtGreaterThan" resultType="com.example.entity.User">SELECT * FROM t_user</select>
</mapper>
`)
	dedupActs := CodeActions(store, jfDate, pluginapi.CodeActionProviderRequest{
		Phase: pluginapi.CodeActionPhaseProvide,
		Path:  "src/main/java/com/example/mapper/UserMapper.java",
		Range: pluginapi.EditorRange{Start: pluginapi.EditorPosition{Line: 6, Column: 6}, End: pluginapi.EditorPosition{Line: 6, Column: 6}},
		Text:  dateStub,
	}, settings)
	if len(dedupActs) > 0 && dedupActs[0].Edit != nil && len(dedupActs[0].Edit.Edits["src/main/resources/mapper/UserMapper.xml"]) > 0 {
		t.Fatalf("expected duplicate XML statement to be skipped, got %+v", dedupActs[0].Edit.Edits)
	}
}

