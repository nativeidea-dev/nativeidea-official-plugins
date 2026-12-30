package sqlspan

import (
	"testing"

	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
)

func TestExtractXMLSpansPreservesExactByteOffsets(t *testing.T) {
	xmlText := `<mapper namespace="com.example.UserMapper">
  <select id="findUsers">
    SELECT u.id, u.user_name
    FROM t_user u
    <where>
      <if test="id != null">
        AND u.id = #{id}
      </if>
      <![CDATA[ AND u.age >= 18 ]]>
    </where>
    FOR UPDATE
  </select>
</mapper>`

	xm := xmlparser.Parse("UserMapper.xml", xmlText)
	spans := ExtractXMLSpans(xm)
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	sp := spans[0]
	if len(sp.Cleaned) != sp.DocEnd-sp.DocStart {
		t.Fatalf("cleaned length %d != raw span length %d", len(sp.Cleaned), sp.DocEnd-sp.DocStart)
	}

	a := AnalyzeSQL(sp)
	if len(a.Tables) != 1 || a.Tables[0].Table != "t_user" || a.Tables[0].Alias != "u" {
		t.Fatalf("unexpected tables (FOR UPDATE must not add a table): %+v", a.Tables)
	}
	origTbl := xmlText[sp.OrigOffset(a.Tables[0].Start):sp.OrigOffset(a.Tables[0].End)]
	if origTbl != "t_user" {
		t.Fatalf("exact offset mismatch for table: got %q, want %q", origTbl, "t_user")
	}

	foundAge := false
	for _, col := range a.Columns {
		origCol := xmlText[sp.OrigOffset(col.Start):sp.OrigOffset(col.End)]
		if origCol != col.Column {
			t.Fatalf("exact offset mismatch for column %q: got %q", col.Column, origCol)
		}
		if col.Column == "age" {
			foundAge = true
		}
	}
	if !foundAge {
		t.Fatalf("expected column 'age' extracted from CDATA block, got %+v", a.Columns)
	}
}

func TestExtractAnnotationSpansAndCTEs(t *testing.T) {
	javaText := `package com.example;
import org.apache.ibatis.annotations.Select;
public interface UserMapper {
    @Select({
        "WITH recent AS (SELECT id, user_name FROM t_user)",
        "SELECT r.user_name, EXTRACT(YEAR FROM u.created_at) AS yr FROM recent r JOIN t_user u ON u.id = r.id"
    })
    Object q();
}`

	spans := ExtractAnnotationSpans(javaText, false)
	if len(spans) != 1 {
		t.Fatalf("expected 1 annotation span, got %d", len(spans))
	}
	a := AnalyzeSQL(spans[0])
	if !a.CTEs["recent"] {
		t.Fatalf("expected CTE 'recent', got %+v", a.CTEs)
	}
	// Only t_user should be in concrete Tables (not 'recent' CTE and not 'u.created_at' inside EXTRACT)
	for _, tbl := range a.Tables {
		if tbl.Table != "t_user" {
			t.Fatalf("unexpected concrete table %+v (CTE or EXTRACT FROM leaked)", tbl)
		}
	}
	// Verify exact byte offsets map back into javaText!
	for _, col := range a.Columns {
		orig := javaText[spans[0].OrigOffset(col.Start):spans[0].OrigOffset(col.End)]
		if orig != col.Column {
			t.Fatalf("annotation column offset mismatch for %q: got %q", col.Column, orig)
		}
	}
}
