package formatter

import (
	"strings"
	"testing"
	"time"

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

func TestFormatterP0NonASCIIUTF8NoInfiniteLoop(t *testing.T) {
	done := make(chan string, 1)
	go func() {
		done <- FormatMyBatisSQL("select a as 名称, `中文列` from t_用户 where 名称 = #{name}", Config{KeywordCase: "upper", IndentWidth: 4}, "")
	}()
	var out string
	select {
	case out = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("FormatMyBatisSQL hung on non-ASCII UTF-8 input")
	}
	if !strings.Contains(out, "SELECT a AS 名称, `中文列`") || !strings.Contains(out, "FROM t_用户") {
		t.Fatalf("unexpected non-ASCII formatted SQL:\n%s", out)
	}
	// Must be idempotent.
	if again := FormatMyBatisSQL(out, Config{KeywordCase: "upper", IndentWidth: 4}, ""); again != out {
		t.Fatalf("non-ASCII formatting not idempotent:\n%s\nvs\n%s", out, again)
	}
}

func TestFormatterP0UnclosedXMLTagDoesNotCorruptMapper(t *testing.T) {
	xmlSrc := `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.UserMapper">
    <select id="unfinished">
        select * from t_user
</mapper>
`
	resp := Format(pluginapi.FormattingProviderRequest{
		Path:         "src/main/resources/mapper/UserMapper.xml",
		LanguageID:   "xml",
		Text:         xmlSrc,
		TabSize:      4,
		InsertSpaces: true,
	}, DefaultConfig(model.DefaultSettings(), 4, true), model.DefaultSettings())
	if len(resp.Edits) != 0 {
		t.Fatalf("unclosed <select> must produce 0 edits to avoid swallowing </mapper>, got %+v", resp.Edits)
	}
}

func TestFormatterP0ExtremeTabSizeClamped(t *testing.T) {
	cfg := DefaultConfig(model.DefaultSettings(), 1000000000, true)
	if cfg.IndentWidth != maxIndentWidth {
		t.Fatalf("IndentWidth = %d, want clamped %d", cfg.IndentWidth, maxIndentWidth)
	}
	if len(cfg.indentUnit()) != maxIndentWidth {
		t.Fatalf("indentUnit len = %d, want %d", len(cfg.indentUnit()), maxIndentWidth)
	}
	huge := Config{IndentWidth: 999999999}
	if len(huge.indentUnit()) != maxIndentWidth {
		t.Fatalf("huge indentUnit len = %d, want %d", len(huge.indentUnit()), maxIndentWidth)
	}
}

func TestFormatterP1CommentsOperatorsFunctionsStringsAndKotlinAnnotation(t *testing.T) {
	// 1. SQL -- comment with apostrophe & /* */ block comment do not swallow <if>/#{id} or break */.
	sqlWithComments := `select id from t_user
-- don't break next tag
<where>
/* block 'comment' with <tag> */
<if test="id != null">and id = #{id}</if>
</where>`
	out := FormatMyBatisSQL(sqlWithComments, Config{KeywordCase: "upper", IndentWidth: 4}, "")
	for _, want := range []string{"-- don't break next tag", "/* block 'comment' with <tag> */", `<if test="id != null">`, "#{id}"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in formatted SQL:\n%s", want, out)
		}
	}

	// 2. Preserve &lt;&gt;, ->, ->>, :=, 0xFF, 1e5, and arbitrary function calls without spaces before '('.
	syntaxSQL := `select date_format(created_at, '%Y-%m-%d'), data->>'name', data->'id', 0xFF, 1e5, @r := 1 from t_user where status &lt;&gt; 'deleted' and custom_fn(id) = 1`
	synOut := FormatMyBatisSQL(syntaxSQL, Config{KeywordCase: "upper", IndentWidth: 4}, "")
	for _, want := range []string{"date_format(", "data ->> 'name'", "data -> 'id'", "0xFF", "1e5", ":= 1", "&lt;&gt;", "custom_fn("} {
		if !strings.Contains(synOut, want) {
			t.Errorf("missing preserved syntax %q in:\n%s", want, synOut)
		}
	}

	// 3. collapseSingleLineSQL preserves spaces inside string literals.
	collapsed := collapseSingleLineSQL("SELECT   'a   b   c'   FROM   t_user")
	if collapsed != "SELECT 'a   b   c' FROM t_user" {
		t.Fatalf("collapseSingleLineSQL mangled string spaces: %q", collapsed)
	}

	// 4. Annotation scanner skips comments & formats Kotlin dynamic annotation without Java {...} array syntax.
	ktSrc := `package com.example.mapper
import org.apache.ibatis.annotations.Select
interface UserMapper {
    // @Select("not an annotation")
    @Select("<script>select id from t_user <if test=\"id != null\">where id = #{id}</if></script>")
    fun find(id: Long?): Any?
}
`
	ktResp := Format(pluginapi.FormattingProviderRequest{
		Path:         "src/main/kotlin/com/example/mapper/UserMapper.kt",
		LanguageID:   "kotlin",
		Text:         ktSrc,
		TabSize:      4,
		InsertSpaces: true,
	}, Config{KeywordCase: "upper", IndentWidth: 4}, model.DefaultSettings())
	if !ktResp.Handled || len(ktResp.Edits) != 1 {
		t.Fatalf("expected 1 Kotlin edit (ignoring commented @Select), got handled=%v edits=%d", ktResp.Handled, len(ktResp.Edits))
	}
	if strings.HasPrefix(strings.TrimSpace(ktResp.Edits[0].NewText), "{") {
		t.Fatalf("Kotlin annotation must not emit Java array syntax: %s", ktResp.Edits[0].NewText)
	}
	if !strings.Contains(ktResp.Edits[0].NewText, `"""`) {
		t.Fatalf("expected Kotlin triple-quoted raw string, got:\n%s", ktResp.Edits[0].NewText)
	}
}

