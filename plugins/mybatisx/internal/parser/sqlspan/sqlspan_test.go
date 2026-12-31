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
	spans := ExtractXMLSpans(xm, xmlText)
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

func TestXMLCharacterEntitiesPreserveExactOffsets(t *testing.T) {
	xmlText := `<mapper namespace="com.example.UserMapper">
  <select id="findRange">
    SELECT id, user_name FROM t_user WHERE status &gt;= 1 AND id &lt; 100 AND id &amp; 1 = 1 AND id &#60; 200 AND id &#x3E; 0 AND real_bad_col = #{id}
  </select>
</mapper>`

	xm := xmlparser.Parse("UserMapper.xml", xmlText)
	spans := ExtractXMLSpans(xm, xmlText)
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	sp := spans[0]
	if len(sp.Cleaned) != sp.DocEnd-sp.DocStart {
		t.Fatalf("cleaned length %d != raw span length %d", len(sp.Cleaned), sp.DocEnd-sp.DocStart)
	}

	a := AnalyzeSQL(sp)
	foundRealBad := false
	for _, col := range a.Columns {
		switch col.Column {
		case "gt", "lt", "amp", "quot", "apos", "x3E":
			t.Fatalf("XML entity leaked as column identifier: %+v", col)
		}
		orig := xmlText[sp.OrigOffset(col.Start):sp.OrigOffset(col.End)]
		if orig != col.Column {
			t.Fatalf("exact offset drift after XML entities for %q: got %q", col.Column, orig)
		}
		if col.Column == "real_bad_col" {
			foundRealBad = true
		}
	}
	if !foundRealBad {
		t.Fatalf("expected real_bad_col extracted with exact offset, got %+v", a.Columns)
	}
}

func TestAnnotationCleanOffsetForDocBeforeClosingQuote(t *testing.T) {
	javaDot := `@Select("SELECT t_user.")`
	spans := ExtractAnnotationSpans(javaDot, false)
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	closeQuoteIdx := len(javaDot) - 2 // index of closing '"'
	cleanOff, ok := spans[0].CleanOffsetForDoc(closeQuoteIdx)
	if !ok || cleanOff != len(spans[0].Cleaned) {
		t.Fatalf("expected CleanOffsetForDoc(%d) = (%d, true), got (%d, %v)", closeQuoteIdx, len(spans[0].Cleaned), cleanOff, ok)
	}

	javaPrefix := `@Select("SELECT * FROM t_")`
	spans2 := ExtractAnnotationSpans(javaPrefix, false)
	if len(spans2) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans2))
	}
	closeQuoteIdx2 := len(javaPrefix) - 2
	cleanOff2, ok2 := spans2[0].CleanOffsetForDoc(closeQuoteIdx2)
	if !ok2 || cleanOff2 != len(spans2[0].Cleaned) {
		t.Fatalf("expected CleanOffsetForDoc(%d) = (%d, true), got (%d, %v)", closeQuoteIdx2, len(spans2[0].Cleaned), cleanOff2, ok2)
	}
	if got := javaPrefix[spans2[0].OrigOffset(cleanOff2-2):spans2[0].OrigOffset(cleanOff2)]; got != "t_" {
		t.Fatalf("token span before closing quote = %q, want %q", got, "t_")
	}
}

func TestScopedAliasesAcrossUnionAndSubqueries(t *testing.T) {
	xmlText := `<mapper namespace="com.example.M">
  <select id="q">
    SELECT t.user_name FROM t_user t
    UNION ALL
    SELECT t.order_no FROM t_order t
  </select>
</mapper>`
	xm := xmlparser.Parse("M.xml", xmlText)
	spans := ExtractXMLSpans(xm, xmlText)
	a := AnalyzeSQL(spans[0])

	if len(a.Scopes) < 2 {
		t.Fatalf("expected at least 2 scopes for UNION ALL, got %d", len(a.Scopes))
	}
	var userColScope, orderColScope int = -1, -1
	for _, col := range a.Columns {
		if col.Column == "user_name" {
			userColScope = col.ScopeID
		}
		if col.Column == "order_no" {
			orderColScope = col.ScopeID
		}
	}
	if userColScope < 0 || orderColScope < 0 || userColScope == orderColScope {
		t.Fatalf("expected distinct scopes for UNION branches: user=%d order=%d", userColScope, orderColScope)
	}
	ref1, ok1 := a.ResolveAliasInScope(userColScope, "t")
	ref2, ok2 := a.ResolveAliasInScope(orderColScope, "t")
	if !ok1 || ref1.Table != "t_user" {
		t.Fatalf("branch 1 alias t = %+v (ok=%v), want t_user", ref1, ok1)
	}
	if !ok2 || ref2.Table != "t_order" {
		t.Fatalf("branch 2 alias t = %+v (ok=%v), want t_order", ref2, ok2)
	}
}

func TestCaseEndAliasForUpdateOfAndExtractFrom(t *testing.T) {
	xmlText := `<mapper namespace="com.example.M">
  <select id="q">
    SELECT
      CASE WHEN u.status = 1 THEN 'ok' ELSE 'off' END status_label,
      EXTRACT(YEAR FROM u.created_at) AS yr,
      u.after_extract_col
    FROM t_user u
    WHERE u.id = #{id}
    ORDER BY status_label
    FOR UPDATE OF t_user NOWAIT
  </select>
</mapper>`
	xm := xmlparser.Parse("M.xml", xmlText)
	spans := ExtractXMLSpans(xm, xmlText)
	a := AnalyzeSQL(spans[0])

	foundAfterExtract := false
	foundCreatedAt := false
	for _, col := range a.Columns {
		if col.Column == "status_label" && col.Clause == "SELECT" {
			t.Fatalf("CASE ... END status_label should be treated as SELECT alias, not column: %+v", col)
		}
		if col.Column == "t_user" || col.Column == "NOWAIT" || col.Column == "OF" {
			t.Fatalf("FOR UPDATE OF t_user NOWAIT leaked as column: %+v", col)
		}
		if col.Column == "after_extract_col" {
			foundAfterExtract = true
		}
		if col.Column == "created_at" {
			foundCreatedAt = true
		}
	}
	if !foundCreatedAt || !foundAfterExtract {
		t.Fatalf("EXTRACT(YEAR FROM ...) must not suppress column extraction: created_at=%v after_extract_col=%v (cols=%+v)", foundCreatedAt, foundAfterExtract, a.Columns)
	}
	if !a.Scopes[0].SelectAliases["status_label"] {
		t.Fatalf("expected status_label recorded in SelectAliases, got %+v", a.Scopes[0].SelectAliases)
	}
}
