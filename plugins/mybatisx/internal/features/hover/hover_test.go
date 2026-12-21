package hover

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
)

func TestHoverAcrossXMLAndMapper(t *testing.T) {
	store := index.NewStore()
	store.Reset("/workspace/demo", true)
	store.UpdateFile("src/main/resources/application.yml", `mybatis-plus:
  type-aliases-package: com.example.entity
`)
	store.UpdateFile("src/main/java/com/example/entity/User.java", `package com.example.entity;

import com.baomidou.mybatisplus.annotation.TableField;
import com.baomidou.mybatisplus.annotation.TableId;
import com.baomidou.mybatisplus.annotation.TableName;

@TableName("t_user")
public class User {
    @TableId("id")
    private Long id;
    @TableField("user_name")
    private String userName;
}
`)
	mapperSrc := `package com.example.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.entity.User;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import java.util.List;

@Mapper
public interface UserMapper extends BaseMapper<User> {
    List<User> findByUser(@Param("u") User user);
}
`
	xmlSrc := `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <resultMap id="UserMap" type="user">
        <id column="id" property="id" jdbcType="BIGINT"/>
        <result column="user_name" property="userName" jdbcType="VARCHAR"/>
    </resultMap>

    <sql id="BaseCols">id, user_name</sql>

    <select id="findByUser" resultType="user" resultMap="UserMap">
        SELECT <include refid="BaseCols"/>
        FROM t_user
        WHERE user_name = #{u.userName, jdbcType=VARCHAR}
    </select>
</mapper>
`
	store.UpdateFile("src/main/java/com/example/mapper/UserMapper.java", mapperSrc)
	store.UpdateFile("src/main/resources/mapper/UserMapper.xml", xmlSrc)

	findLineCol := func(text, substr string) (int, int) {
		idx := strings.Index(text, substr)
		if idx < 0 {
			t.Fatalf("substr %q not found", substr)
		}
		before := text[:idx]
		line := strings.Count(before, "\n")
		lastNL := strings.LastIndexByte(before, '\n')
		col := idx - (lastNL + 1) + 1
		return line, col
	}

	// 1. Hover XML namespace
	l, c := findLineCol(xmlSrc, "com.example.mapper.UserMapper")
	resp := Hover(store, pluginapi.HoverProviderRequest{
		Path: "src/main/resources/mapper/UserMapper.xml", LanguageID: "xml", Line: l, Column: c, Text: xmlSrc,
	})
	if !resp.Handled || !strings.Contains(resp.Markdown, "com.example.mapper.UserMapper") || !strings.Contains(resp.Markdown, "t_user") {
		t.Fatalf("namespace hover failed: %+v", resp)
	}

	// 2. Hover XML <include refid="BaseCols"/>
	l, c = findLineCol(xmlSrc, `BaseCols"/>`)
	resp = Hover(store, pluginapi.HoverProviderRequest{
		Path: "src/main/resources/mapper/UserMapper.xml", LanguageID: "xml", Line: l, Column: c, Text: xmlSrc,
	})
	if !resp.Handled || !strings.Contains(resp.Markdown, "id, user_name") {
		t.Fatalf("include refid hover failed: %+v", resp)
	}

	// 3. Hover XML resultType="user" (TypeAlias resolution)
	l, c = findLineCol(xmlSrc, `resultType="user"`)
	resp = Hover(store, pluginapi.HoverProviderRequest{
		Path: "src/main/resources/mapper/UserMapper.xml", LanguageID: "xml", Line: l, Column: c + len(`resultType="`), Text: xmlSrc,
	})
	if !resp.Handled || !strings.Contains(resp.Markdown, "com.example.entity.User") {
		t.Fatalf("resultType hover failed: %+v", resp)
	}

	// 4. Hover XML resultMap="UserMap"
	l, c = findLineCol(xmlSrc, `resultMap="UserMap"`)
	resp = Hover(store, pluginapi.HoverProviderRequest{
		Path: "src/main/resources/mapper/UserMapper.xml", LanguageID: "xml", Line: l, Column: c + len(`resultMap="`), Text: xmlSrc,
	})
	if !resp.Handled || !strings.Contains(resp.Markdown, "user_name") || !strings.Contains(resp.Markdown, "userName") {
		t.Fatalf("resultMap hover failed: %+v", resp)
	}

	// 5. Hover XML #{u.userName, jdbcType=VARCHAR}
	l, c = findLineCol(xmlSrc, `#{u.userName`)
	resp = Hover(store, pluginapi.HoverProviderRequest{
		Path: "src/main/resources/mapper/UserMapper.xml", LanguageID: "xml", Line: l, Column: c + 4, Text: xmlSrc,
	})
	if !resp.Handled || !strings.Contains(resp.Markdown, "String") || !strings.Contains(resp.Markdown, "user_name") || !strings.Contains(resp.Markdown, "@TableField") {
		t.Fatalf("placeholder hover failed: %+v", resp)
	}

	// 6. Hover Java Mapper method -> XML statement summary
	l, c = findLineCol(mapperSrc, "findByUser")
	resp = Hover(store, pluginapi.HoverProviderRequest{
		Path: "src/main/java/com/example/mapper/UserMapper.java", LanguageID: "java", Line: l, Column: c + 2, Text: mapperSrc,
	})
	if !resp.Handled || !strings.Contains(resp.Markdown, "UserMapper.xml") || !strings.Contains(resp.Markdown, "SELECT") {
		t.Fatalf("mapper method hover failed: %+v", resp)
	}
}

func TestHoverP1ForeachBindSingleUnannotatedParamAndUTF8MarkdownEscaping(t *testing.T) {
	store := index.NewStore()
	store.Reset("/workspace/demo", true)
	store.UpdateFile("src/main/java/com/example/entity/Filter.java", `package com.example.entity;
import java.util.List;
public class Filter {
    private List<Long> ids;
    private String name;
}
`)
	store.UpdateFile("src/main/java/com/example/mapper/FilterMapper.java", `package com.example.mapper;
import com.example.entity.Filter;
import org.apache.ibatis.annotations.Mapper;
@Mapper
public interface FilterMapper {
    int search(Filter filter);
}
`)
	xmlSrc := `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.FilterMapper">
    <sql id="ZhCols">` + strings.Repeat("中文列,", 120) + " ```fence```</sql>\n" +
		`    <select id="search">
        <bind name="pat" value="'%' + name + '%'"/>
        SELECT <include refid="ZhCols"/> FROM t_user
        WHERE name LIKE #{pat}
          AND id IN <foreach collection="ids" item="itemId" open="(" separator="," close=")">#{itemId}</foreach>
    </select>
</mapper>
`
	store.UpdateFile("src/main/resources/mapper/FilterMapper.xml", xmlSrc)

	findLineCol := func(text, substr string) (int, int) {
		idx := strings.Index(text, substr)
		before := text[:idx]
		line := strings.Count(before, "\n")
		lastNL := strings.LastIndexByte(before, '\n')
		return line, idx - (lastNL + 1) + 3
	}

	// 1. <bind> hover works even when Mapper has a single unannotated parameter.
	l, c := findLineCol(xmlSrc, "#{pat}")
	respBind := Hover(store, pluginapi.HoverProviderRequest{
		Path: "src/main/resources/mapper/FilterMapper.xml", LanguageID: "xml", Line: l, Column: c, Text: xmlSrc,
	})
	if !respBind.Handled || !strings.Contains(respBind.Markdown, "<bind>") {
		t.Fatalf("expected <bind> hover on single unannotated param method, got %+v", respBind)
	}

	// 2. <foreach> hover works even when Mapper has a single unannotated parameter.
	l, c = findLineCol(xmlSrc, "#{itemId}")
	respFe := Hover(store, pluginapi.HoverProviderRequest{
		Path: "src/main/resources/mapper/FilterMapper.xml", LanguageID: "xml", Line: l, Column: c, Text: xmlSrc,
	})
	if !respFe.Handled || !strings.Contains(respFe.Markdown, "<foreach>") {
		t.Fatalf("expected <foreach> hover on single unannotated param method, got %+v", respFe)
	}

	// 3. UTF-8 rune-safe snippet truncation & backtick fence escaping.
	if snip := extractInnerSnippet("   "+strings.Repeat("汉", 400)+"   ", 1, len("   "+strings.Repeat("汉", 400)), 50); len([]rune(snip)) != 50 {
		t.Fatalf("expected 50-rune UTF-8 snippet, got %d runes", len([]rune(snip)))
	}
	fenced := mdCodeFence("sql", "SELECT ``` FROM t")
	if !strings.HasPrefix(fenced, "````sql\n") {
		t.Fatalf("expected 4-backtick fence when code contains triple backticks:\n%s", fenced)
	}
}

