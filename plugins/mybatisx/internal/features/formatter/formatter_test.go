package formatter

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

func TestFormatMyBatisSQLPreservesDynamicTagsCDATAAndPlaceholders(t *testing.T) {
	raw := `select <include refid="Base_Cols"/> from t_user <where><bind name="pat" value="'%' + q.name + '%'"/><if test="q.name != null and q.name != ''">and user_name like #{pat, jdbcType=VARCHAR}</if><choose><when test="q.minAge != null"><![CDATA[and age >= #{q.minAge} and age <= #{q.maxAge}]]></when><otherwise>and status = 'ACTIVE'</otherwise></choose><if test="ids != null">and id in <foreach collection="ids" item="id" open="(" separator="," close=")">#{id}</foreach></if></where> order by ${sortCol} desc`

	cfg := Config{KeywordCase: "upper", IndentWidth: 4, Dialect: "mysql"}
	formatted := FormatMyBatisSQL(raw, cfg, "        ")

	// 1. All dynamic tags, OGNL tests, CDATA, and placeholders must remain intact byte-for-byte.
	preserved := []string{
		`<include refid="Base_Cols"/>`,
		`<bind name="pat" value="'%' + q.name + '%'"/>`,
		`<if test="q.name != null and q.name != ''">`,
		`#{pat, jdbcType=VARCHAR}`,
		`<choose>`,
		`<when test="q.minAge != null">`,
		`<![CDATA[and age >= #{q.minAge} and age <= #{q.maxAge}]]>`,
		`<otherwise>`,
		`</otherwise>`,
		`</choose>`,
		`<foreach collection="ids" item="id" open="(" separator="," close=")">`,
		`#{id}`,
		`</foreach>`,
		`${sortCol}`,
		`SELECT <include refid="Base_Cols"/>`,
		`FROM t_user`,
		`ORDER BY ${sortCol} DESC`,
	}
	for _, want := range preserved {
		if !strings.Contains(formatted, want) {
			t.Errorf("formatted SQL missing preserved token %q:\n%s", want, formatted)
		}
	}

	// 2. Strict idempotency: formatting again must produce identical output.
	second := FormatMyBatisSQL(formatted, cfg, "        ")
	if second != formatted {
		t.Fatalf("formatter is not idempotent!\n--- FIRST ---\n%s\n--- SECOND ---\n%s", formatted, second)
	}
}

func TestFormatMapperXMLAndAnnotationSQL(t *testing.T) {
	settings := model.DefaultSettings()
	cfg := Config{KeywordCase: "upper", IndentWidth: 4, Dialect: "mysql"}

	// 1. Mapper XML document formatting.
	xmlSrc := `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.UserMapper">
    <select id="findUsers" resultType="user">select id, user_name from t_user <where><if test="name != null">and user_name = #{name}</if></where></select>
</mapper>
`
	resp := Format(pluginapi.FormattingProviderRequest{
		Path:         "src/main/resources/mapper/UserMapper.xml",
		LanguageID:   "xml",
		Text:         xmlSrc,
		TabSize:      4,
		InsertSpaces: true,
	}, cfg, settings)
	if !resp.Handled || len(resp.Edits) != 1 {
		t.Fatalf("expected 1 XML format edit, got handled=%v edits=%d", resp.Handled, len(resp.Edits))
	}
	if !strings.Contains(resp.Edits[0].NewText, "SELECT id, user_name") ||
		!strings.Contains(resp.Edits[0].NewText, `<if test="name != null">`) {
		t.Fatalf("unexpected formatted XML body:\n%s", resp.Edits[0].NewText)
	}

	// 2. Java annotation SQL with <script> and JDK 17 text block.
	javaSrc := `package com.example.mapper;
import org.apache.ibatis.annotations.Select;
public interface UserMapper {
    @Select("""
        <script>select id, user_name from t_user <where><if test="id != null">and id = #{id}</if></where></script>
        """)
    Object findById(Long id);
}
`
	javaResp := Format(pluginapi.FormattingProviderRequest{
		Path:         "src/main/java/com/example/mapper/UserMapper.java",
		LanguageID:   "java",
		Text:         javaSrc,
		TabSize:      4,
		InsertSpaces: true,
	}, cfg, settings)
	if !javaResp.Handled || len(javaResp.Edits) != 1 {
		t.Fatalf("expected 1 Java annotation format edit, got handled=%v edits=%d", javaResp.Handled, len(javaResp.Edits))
	}
	gotJava := javaResp.Edits[0].NewText
	if !strings.Contains(gotJava, "<script>") || !strings.Contains(gotJava, "SELECT id, user_name") || !strings.Contains(gotJava, "#{id}") {
		t.Fatalf("unexpected formatted Java annotation:\n%s", gotJava)
	}

	// 3. Disabled formatter setting returns Handled=false.
	disabled := settings
	disabled.EnableSQLFormatter = false
	offResp := Format(pluginapi.FormattingProviderRequest{
		Path:       "src/main/resources/mapper/UserMapper.xml",
		LanguageID: "xml",
		Text:       xmlSrc,
	}, cfg, disabled)
	if offResp.Handled {
		t.Fatal("expected Handled=false when EnableSQLFormatter is false")
	}
}

func TestMergeConfigFiles(t *testing.T) {
	base := DefaultConfig(model.DefaultSettings(), 4, true)
	c1 := MergeConfigText(base, ".sqlformat", "keyword_case=lower\nindent_width=2\n")
	if c1.KeywordCase != "lower" || c1.IndentWidth != 2 {
		t.Fatalf("merge .sqlformat failed: %+v", c1)
	}
	c2 := MergeConfigText(c1, ".sqlformat.yml", "dialect: postgresql\nuse_tabs: true\n")
	if c2.Dialect != "postgresql" || !c2.UseTabs || c2.KeywordCase != "lower" {
		t.Fatalf("merge .sqlformat.yml failed: %+v", c2)
	}
	c3 := MergeConfigText(c2, ".sqlformat.json", `{"keywordCase":"upper","indentWidth":4}`)
	if c3.KeywordCase != "upper" || c3.IndentWidth != 4 || c3.Dialect != "postgresql" {
		t.Fatalf("merge .sqlformat.json failed: %+v", c3)
	}

	// Verify lowercase keyword formatting works.
	low := FormatMyBatisSQL("SELECT id FROM t_user WHERE id = #{id}", Config{KeywordCase: "lower", IndentWidth: 2}, "")
	if !strings.Contains(low, "select id\nfrom t_user\nwhere id = #{id}") {
		t.Fatalf("expected lowercase keywords, got:\n%s", low)
	}
}
