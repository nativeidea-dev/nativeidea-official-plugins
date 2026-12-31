package diagnostics

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/schema"
)

type stubDBCaller struct {
	tables []pluginapi.DatabaseTableSummary
}

func (c *stubDBCaller) InvokeHost(service, method string, _ []byte, _ pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	if service != pluginapi.ServiceDatabase {
		return 0, []byte(`{}`), nil
	}
	switch method {
	case pluginapi.MethodDatabaseListDataSources:
		out, _ := json.Marshal(pluginapi.ListDatabaseDataSourcesResponse{
			Available: true,
			DataSources: []pluginapi.DatabaseDataSourceInfo{
				{ID: "ds1", Name: "Primary", Engine: "mysql", IsSQL: true, DefaultSchema: "app", Connected: true, IsActive: true},
			},
		})
		return 0, out, nil
	case pluginapi.MethodDatabaseListTables:
		out, _ := json.Marshal(pluginapi.ListDatabaseTablesResponse{
			Available:     true,
			DataSourceID:  "ds1",
			Engine:        "mysql",
			DefaultSchema: "app",
			Schemas:       []pluginapi.DatabaseSchemaSummary{{Name: "app", IsDefault: true, TableCount: len(c.tables)}},
			Tables:        c.tables,
		})
		return 0, out, nil
	}
	return 0, []byte(`{}`), nil
}

func TestAnalyzeXMLSQLSchemaUsesLiveOffsetsDuringDebounceWindow(t *testing.T) {
	const xmlPath = "src/main/resources/mapper/UserMapper.xml"
	const mapperPath = "src/main/java/com/example/mapper/UserMapper.java"

	// Initial indexed XML (cached in Store before unsaved edits arrive).
	initialXML := `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <select id="findUser">
        SELECT id, user_name FROM t_user
    </select>
</mapper>
`

	// Unsaved live buffer during the 250ms debounce window: many lines inserted above
	// <select> (shifting InnerStart/InnerEnd far beyond initialXML offsets) plus an unknown column.
	liveXML := `<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.mapper.UserMapper">
    <!-- inserted line 1 -->
    <!-- inserted line 2 -->
    <!-- inserted line 3 -->
    <!-- inserted line 4 -->
    <!-- inserted line 5 -->
    <!-- inserted line 6 -->
    <!-- inserted line 7 -->
    <!-- inserted line 8 -->
    <select id="findUser">
        SELECT id, missing_col FROM t_user
    </select>
</mapper>
`

	store := index.NewStore()
	store.Reset("/workspace/demo", true)
	store.UpdateFile(mapperPath, `package com.example.mapper;
import org.apache.ibatis.annotations.Mapper;
@Mapper
public interface UserMapper {
    Object findUser();
}
`)
	store.UpdateFile(xmlPath, initialXML)
	store.SetFileReader(func(relPath string) (string, bool) {
		if relPath == xmlPath {
			return liveXML, true
		}
		return "", false
	})

	cache := schema.NewCache()
	dbClient := pluginapi.NewClient(&stubDBCaller{
		tables: []pluginapi.DatabaseTableSummary{
			{
				Schema:        "app",
				Name:          "t_user",
				Kind:          pluginapi.DatabaseTableKindTable,
				DetailsLoaded: true,
				Columns: []pluginapi.DatabaseColumnInfo{
					{Name: "id", DataType: "BIGINT", PrimaryKey: true},
					{Name: "user_name", DataType: "VARCHAR"},
				},
			},
		},
	})
	if !cache.Sync(dbClient) {
		t.Fatal("expected live schema sync to succeed")
	}

	// Compute the expected 0-based line number of "missing_col" in liveXML.
	wantLine := -1
	for i, line := range strings.Split(liveXML, "\n") {
		if strings.Contains(line, "missing_col") {
			wantLine = i
			break
		}
	}
	if wantLine < 0 {
		t.Fatal("failed to locate missing_col line in liveXML")
	}

	settings := model.DefaultSettings()
	assertUnknownColAtLiveLine := func(t *testing.T, label string, diags []pluginapi.EditorDiagnostic) {
		t.Helper()
		for _, d := range diags {
			if d.Code == CodeUnknownColumn && strings.Contains(d.Message, "missing_col") {
				if d.Range.Start.Line != wantLine {
					t.Fatalf("%s: unknown_column line = %d, want live line %d (diag=%+v)", label, d.Range.Start.Line, wantLine, d)
				}
				return
			}
		}
		t.Fatalf("%s: expected %s for missing_col at line %d, got diags=%+v", label, CodeUnknownColumn, wantLine, diags)
	}

	// 1. AnalyzeFileWithSchema (reads live buffer via Store.ReadFileText while Store still holds stale initialXML offsets).
	diagsViaReader := AnalyzeFileWithSchema(store, cache, xmlPath, settings, nil)
	assertUnknownColAtLiveLine(t, "AnalyzeFileWithSchema", diagsViaReader)

	// 2. AnalyzeFileWithSchemaAndText (receives liveXML directly while Store still holds stale initialXML offsets).
	diagsDirect := AnalyzeFileWithSchemaAndText(store, cache, xmlPath, liveXML, settings, nil)
	assertUnknownColAtLiveLine(t, "AnalyzeFileWithSchemaAndText", diagsDirect)

	// 3. Verify Store was NOT mutated by the on-the-fly re-parse.
	cachedXM := store.XMLMapper(xmlPath)
	if cachedXM == nil || len(cachedXM.Statements) != 1 || strings.Contains(cachedXM.Statements[0].PreviewSnippet, "missing_col") {
		t.Fatalf("AnalyzeFileWithSchema must not mutate cached Store entry: %+v", cachedXM)
	}
}
