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
