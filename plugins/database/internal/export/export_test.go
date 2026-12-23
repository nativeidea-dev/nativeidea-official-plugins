package export

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

func sampleResult() *model.QueryResult {
	return &model.QueryResult{
		Columns: []model.ColumnMeta{
			{Name: "id", DataType: "bigint"},
			{Name: "name", DataType: "text"},
			{Name: "active", DataType: "boolean"},
			{Name: "meta", DataType: "jsonb"},
			{Name: "note", DataType: "text"},
			{Name: "raw", DataType: "bytea"},
		},
		Rows: [][]model.CellValue{
			{
				{Display: "1", RawKind: model.KindInt},
				{Display: `Alice "A", Smith`, RawKind: model.KindString},
				{Display: "true", RawKind: model.KindBool},
				{Display: `{"role":"admin"}`, RawKind: model.KindJSON},
				{Display: "line1\nline2|pipe", RawKind: model.KindString},
				{Display: "0xdeadbeef", RawKind: model.KindBytes},
			},
			{
				{Display: "2", RawKind: model.KindInt},
				{Display: "O'Connor", RawKind: model.KindString},
				{Display: "false", RawKind: model.KindBool},
				model.NullCell(),
				model.NullCell(),
				model.NullCell(),
			},
		},
	}
}

func TestExportCSV(t *testing.T) {
	var buf bytes.Buffer
	if err := Export(&buf, sampleResult(), Options{Format: FormatCSV, NullText: ""}); err != nil {
		t.Fatalf("Export CSV: %v", err)
	}
	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("parse RFC4180 CSV: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("CSV rows = %d, want 3", len(records))
	}
	if records[1][1] != `Alice "A", Smith` || records[1][4] != "line1\nline2|pipe" || records[2][3] != "" {
		t.Fatalf("unexpected CSV records: %#v", records)
	}
}

func TestExportTSV(t *testing.T) {
	var buf bytes.Buffer
	if err := Export(&buf, sampleResult(), Options{Format: FormatTSV, NullText: `\N`}); err != nil {
		t.Fatalf("Export TSV: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("TSV lines = %d, want 3:\n%s", len(lines), buf.String())
	}
	if !strings.Contains(lines[1], `line1\nline2|pipe`) {
		t.Fatalf("expected escaped newline in TSV: %s", lines[1])
	}
	if !strings.Contains(lines[2], `\\N`) {
		t.Fatalf("expected null marker in TSV: %s", lines[2])
	}
}

func TestExportJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := Export(&buf, sampleResult(), Options{Format: FormatJSON, PrettyJSON: true}); err != nil {
		t.Fatalf("Export JSON: %v", err)
	}

	var decoded []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("exported JSON invalid: %v\n%s", err, buf.String())
	}
	if len(decoded) != 2 {
		t.Fatalf("JSON rows = %d, want 2", len(decoded))
	}
	if decoded[0]["id"] != float64(1) || decoded[0]["active"] != true {
		t.Fatalf("expected typed JSON primitives, got %#v", decoded[0])
	}
	metaObj, ok := decoded[0]["meta"].(map[string]any)
	if !ok || metaObj["role"] != "admin" {
		t.Fatalf("expected embedded JSON object, got %#v", decoded[0]["meta"])
	}
	if decoded[1]["meta"] != nil || decoded[1]["note"] != nil {
		t.Fatalf("expected real JSON null, got %#v", decoded[1])
	}
}

func TestExportSQLInsert(t *testing.T) {
	var pgBuf bytes.Buffer
	if err := Export(&pgBuf, sampleResult(), Options{
		Format: FormatSQL,
		Engine: model.EnginePostgres,
		Schema: "public",
		Table:  "users",
	}); err != nil {
		t.Fatalf("Export SQL postgres: %v", err)
	}
	pgOut := pgBuf.String()
	for _, want := range []string{
		`INSERT INTO "public"."users" ("id", "name", "active", "meta", "note", "raw") VALUES (`,
		`1, 'Alice "A", Smith', TRUE, '{"role":"admin"}',`,
		`'\xdeadbeef'`,
		`2, 'O''Connor', FALSE, NULL, NULL, NULL);`,
	} {
		if !strings.Contains(pgOut, want) {
			t.Errorf("PG SQL export missing %q:\n%s", want, pgOut)
		}
	}

	var myBuf bytes.Buffer
	if err := Export(&myBuf, sampleResult(), Options{
		Format: FormatSQL,
		Engine: model.EngineMySQL,
		Table:  "users",
	}); err != nil {
		t.Fatalf("Export SQL mysql: %v", err)
	}
	if !strings.Contains(myBuf.String(), "INSERT INTO `users` (`id`, `name`") || !strings.Contains(myBuf.String(), "X'deadbeef'") {
		t.Fatalf("unexpected MySQL SQL export:\n%s", myBuf.String())
	}
}

func TestExportMarkdown(t *testing.T) {
	var buf bytes.Buffer
	if err := Export(&buf, sampleResult(), Options{Format: FormatMarkdown}); err != nil {
		t.Fatalf("Export Markdown: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"| id | name | active | meta | note | raw |",
		"| --- | --- | --- | --- | --- | --- |",
		`line1<br>line2\|pipe`,
		"| NULL | NULL | NULL |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown export missing %q:\n%s", want, out)
		}
	}
}
