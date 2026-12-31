package xmlparser

import (
	"testing"
	"time"
)

func TestParseCompleteMapperXML(t *testing.T) {
	src := `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <resultMap id="BaseResultMap" type="user">
        <id column="id" property="id"/>
        <result column="user_name" property="userName"/>
    </resultMap>

    <sql id="BaseColumns">id, user_name</sql>

    <select id="findByQuery" resultMap="BaseResultMap">
        SELECT <include refid="BaseColumns"/>
        FROM t_user
        <where>
            <if test="query.name != null and query.name != ''">
                AND user_name = #{query.name, jdbcType=VARCHAR}
            </if>
            <foreach collection="ids" item="uid" open="(" close=")" separator=",">
                #{uid}
            </foreach>
            <![CDATA[ AND age >= #{minAge} ]]>
        </where>
    </select>
</mapper>
`
	xm := Parse("src/main/resources/mapper/UserMapper.xml", src)
	if !xm.IsMapper || xm.Namespace != "com.example.mapper.UserMapper" {
		t.Fatalf("unexpected mapper header: %+v", xm)
	}
	if len(xm.ResultMaps) != 1 || xm.ResultMaps[0].ID != "BaseResultMap" || len(xm.ResultMaps[0].Properties) != 2 {
		t.Fatalf("unexpected resultMaps: %+v", xm.ResultMaps)
	}
	if len(xm.SQLFragments) != 1 || xm.SQLFragments[0].ID != "BaseColumns" {
		t.Fatalf("unexpected sql fragments: %+v", xm.SQLFragments)
	}
	if len(xm.Statements) != 1 || xm.Statements[0].ID != "findByQuery" || xm.Statements[0].ResultMap != "BaseResultMap" {
		t.Fatalf("unexpected statements: %+v", xm.Statements)
	}
	st := xm.Statements[0]
	if len(st.Includes) != 1 || st.Includes[0].RefID != "BaseColumns" {
		t.Fatalf("unexpected includes: %+v", st.Includes)
	}
	if len(st.OgnlTests) != 1 || st.OgnlTests[0].Expr != "query.name != null and query.name != ''" {
		t.Fatalf("unexpected ognl tests: %+v", st.OgnlTests)
	}
	if len(st.ForeachBlocks) != 1 || st.ForeachBlocks[0].Collection != "ids" || st.ForeachBlocks[0].Item != "uid" {
		t.Fatalf("unexpected foreach blocks: %+v", st.ForeachBlocks)
	}
	if len(st.Placeholders) != 3 {
		t.Fatalf("expected 3 placeholders (including CDATA), got %d: %+v", len(st.Placeholders), st.Placeholders)
	}
	if st.Placeholders[0].Root != "query" || len(st.Placeholders[0].Props) != 1 || st.Placeholders[0].Props[0] != "name" || st.Placeholders[0].Attrs["jdbcType"] != "VARCHAR" {
		t.Fatalf("unexpected first placeholder: %+v", st.Placeholders[0])
	}
	if st.Placeholders[2].Root != "minAge" {
		t.Fatalf("expected CDATA placeholder minAge, got %+v", st.Placeholders[2])
	}
}

func TestParseBrokenAndPartialXMLNeverPanics(t *testing.T) {
	partials := []string{
		`<mapper namespace="com.example.UserMapper"><select id="find" resultType="Us`,
		`<mapper namespace="com.example.UserMapper"><select id="find">SELECT * FROM t WHERE a = #{user.`,
		`<mapper namespace="com.example.UserMapper"><select id="find"><if test="q.na`,
		`<mapper namespace="com.example.UserMapper"><select id="find">SELECT * FROM t WHERE a = #{id, jdbcType=VA`,
		`<!-- unclosed comment`,
		`<![CDATA[ unclosed cdata #{foo}`,
		`<<<>>>="`,
	}
	for _, src := range partials {
		xm := Parse("broken.xml", src)
		if xm == nil {
			t.Fatalf("Parse returned nil for %q", src)
		}
		// Cursor at very end of partial document must not panic.
		_ = ContextAt(xm, src, 0, len(src))
	}

	// Verify ContextAt classifies partial placeholder expression accurately.
	partialPH := `<mapper namespace="com.example.UserMapper">
<select id="find">
  SELECT * FROM t WHERE name = #{user.
`
	xm := Parse("partial.xml", partialPH)
	ctx := ContextAt(xm, partialPH, 2, len("  SELECT * FROM t WHERE name = #{user."))
	if ctx.Kind != CursorPlaceholderExpr || ctx.Prefix != "user." || ctx.StatementID != "find" {
		t.Fatalf("unexpected cursor context: %+v", ctx)
	}
}

func TestContextAtNoInfiniteLoopCDATAAndMultilineAttrs(t *testing.T) {
	// P0: CDATA containing "< (" and unclosed CDATA must never infinite-loop or panic.
	cases := []struct {
		name string
		src  string
		line int
		col  int
		want CursorContextKind
	}{
		{
			name: "CDATA with less-than paren",
			src:  "<mapper namespace=\"a.B\"><select id=\"q\"><![CDATA[ SELECT * FROM t WHERE a < (b + 1) ]]></select></mapper>",
			line: 0,
			col:  len("<mapper namespace=\"a.B\"><select id=\"q\"><![CDATA[ SELECT * FROM t WHERE a < (b"),
			want: CursorNone,
		},
		{
			name: "Unclosed CDATA with less-than paren",
			src:  "<mapper namespace=\"a.B\"><select id=\"q\"><![CDATA[ a < (b",
			line: 0,
			col:  len("<mapper namespace=\"a.B\"><select id=\"q\"><![CDATA[ a < (b"),
			want: CursorNone,
		},
		{
			name: "Invalid tag syntax with non-ident chars",
			src:  "<mapper namespace=\"a.B\"><select id=\"q\" (???) == >",
			line: 0,
			col:  len("<mapper namespace=\"a.B\"><select id=\"q\" (???) == "),
			want: CursorAttrName,
		},
		{
			name: "XML comment containing fake tag",
			src:  "<mapper namespace=\"a.B\"><!-- <if test=\"a\" --><select id=\"q\"></select></mapper>",
			line: 0,
			col:  len("<mapper namespace=\"a.B\"><!-- <if test=\"a"),
			want: CursorNone,
		},
		{
			name: "CDATA placeholder completion",
			src:  "<mapper namespace=\"a.B\"><select id=\"q\"><![CDATA[ AND a < #{user. ]]></select></mapper>",
			line: 0,
			col:  len("<mapper namespace=\"a.B\"><select id=\"q\"><![CDATA[ AND a < #{user."),
			want: CursorPlaceholderExpr,
		},
		{
			name: "Quoted greater-than inside <if test>",
			src:  "<mapper namespace=\"a.B\"><select id=\"q\"><if test=\"list.size() > 0 and q.\"></if></select></mapper>",
			line: 0,
			col:  len("<mapper namespace=\"a.B\"><select id=\"q\"><if test=\"list.size() > 0 and q."),
			want: CursorOgnlTest,
		},
		{
			name: "Multiline <if test> attribute",
			src:  "<mapper namespace=\"a.B\">\n<select id=\"q\">\n<if test=\"a != null\n and b != null\">\n</if>\n</select>\n</mapper>",
			line: 3,
			col:  len(" and b"),
			want: CursorOgnlTest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan CursorContext, 1)
			go func() {
				xm := Parse("test.xml", tc.src)
				done <- ContextAt(xm, tc.src, tc.line, tc.col)
			}()
			select {
			case got := <-done:
				if got.Kind != tc.want {
					t.Fatalf("ContextAt(%s) kind = %v, want %v (ctx=%+v)", tc.name, got.Kind, tc.want, got)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("ContextAt(%s) timed out (possible infinite loop)", tc.name)
			}
		})
	}
}
