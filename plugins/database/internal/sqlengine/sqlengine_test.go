package sqlengine

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

func TestSplitStatementsEdgeCases(t *testing.T) {
	// 1. PostgreSQL dollar-quoting, nested block comments, and escaped single quotes.
	pgScript := `
-- Leading comment
CREATE FUNCTION greet(name text) RETURNS text AS $body$
BEGIN
    /* outer /* nested ; comment */ still comment */
    RETURN 'hello; ''world''; ' || name;
END;
$body$ LANGUAGE plpgsql;

SELECT $$a;b;c$$ AS literal;
SELECT E'escaped \' quote; still string';
`
	pgSpans := SplitStatements(pgScript, model.EnginePostgres)
	if len(pgSpans) != 3 {
		t.Fatalf("postgres spans = %d, want 3: %+v", len(pgSpans), pgSpans)
	}
	if !strings.HasPrefix(pgSpans[0].SQL, "CREATE FUNCTION") || !strings.HasSuffix(pgSpans[0].SQL, "LANGUAGE plpgsql") {
		t.Fatalf("unexpected span[0]: %q", pgSpans[0].SQL)
	}
	if pgSpans[0].StartLine != 2 {
		t.Fatalf("span[0].StartLine = %d, want 2", pgSpans[0].StartLine)
	}
	if pgSpans[1].SQL != `SELECT $$a;b;c$$ AS literal` {
		t.Fatalf("unexpected span[1]: %q", pgSpans[1].SQL)
	}
	if pgSpans[2].SQL != `SELECT E'escaped \' quote; still string'` {
		t.Fatalf("unexpected span[2]: %q", pgSpans[2].SQL)
	}

	// StatementAtOffset resolves exact statement under caret.
	offsetInSecond := strings.Index(pgScript, "$$a;b;c$$")
	found, ok := StatementAtOffset(pgScript, model.EnginePostgres, offsetInSecond)
	if !ok || found.SQL != pgSpans[1].SQL {
		t.Fatalf("StatementAtOffset = %+v (ok=%v), want span[1]", found, ok)
	}

	// 2. MySQL DELIMITER directive, # comments, and backtick quotes.
	mysqlScript := `
# MySQL hash comment; ignored
DELIMITER //
CREATE PROCEDURE count_users()
BEGIN
    SELECT COUNT(*) FROM ` + "`semi;table`" + `;
END//
DELIMITER ;
SELECT 1;
`
	mySpans := SplitStatements(mysqlScript, model.EngineMySQL)
	if len(mySpans) != 2 {
		t.Fatalf("mysql spans = %d, want 2: %+v", len(mySpans), mySpans)
	}
	if !strings.Contains(mySpans[0].SQL, "CREATE PROCEDURE count_users()") || !strings.Contains(mySpans[0].SQL, "END") {
		t.Fatalf("unexpected mysql proc span: %q", mySpans[0].SQL)
	}
	if mySpans[1].SQL != "SELECT 1" {
		t.Fatalf("unexpected mysql span[1]: %q", mySpans[1].SQL)
	}
}

func TestClassifyReadOnlyAndDestructive(t *testing.T) {
	cases := []struct {
		name        string
		engine      model.Engine
		sql         string
		readOnly    bool
		destructive bool
		verb        string
	}{
		{"select", model.EnginePostgres, "SELECT * FROM users WHERE id = 1", true, false, "SELECT"},
		{"cte select", model.EnginePostgres, "WITH active AS (SELECT * FROM users) SELECT * FROM active", true, false, "SELECT"},
		{"cte select with column list", model.EnginePostgres, "WITH a(id) AS (SELECT 1) SELECT * FROM a", true, false, "SELECT"},
		{"cte select materialized with column list", model.EnginePostgres, "WITH a(id, name) AS MATERIALIZED (SELECT 1, 'x') SELECT * FROM a", true, false, "SELECT"},
		{"cte delete with column list", model.EnginePostgres, "WITH a(id) AS (DELETE FROM users RETURNING id) SELECT * FROM a", false, true, "DELETE"},
		{"select into", model.EnginePostgres, "SELECT * INTO backup_users FROM users", false, false, "SELECT"},
		{"pg set_config", model.EnginePostgres, "SELECT set_config('default_transaction_read_only', 'off', false)", false, false, "SELECT"},
		{"pg schema qualified set_config", model.EnginePostgres, "SELECT pg_catalog.set_config('default_transaction_read_only', 'off', false)", false, false, "SELECT"},
		{"pragma read table_info", model.EngineSQLite, "PRAGMA table_info(users)", true, false, "PRAGMA"},
		{"pragma read database_list", model.EngineSQLite, "PRAGMA database_list", true, false, "PRAGMA"},
		{"pragma read query_only no arg", model.EngineSQLite, "PRAGMA query_only", true, false, "PRAGMA"},
		{"pragma write assignment", model.EngineSQLite, "PRAGMA query_only = OFF", false, false, "PRAGMA"},
		// P0-4: SQLite PRAGMA function-call writes & unknown PRAGMAs must fail-closed!
		{"pragma query_only(0) bypass", model.EngineSQLite, "PRAGMA query_only(0)", false, false, "PRAGMA"},
		{"pragma writable_schema(1)", model.EngineSQLite, "PRAGMA writable_schema(1)", false, false, "PRAGMA"},
		{"pragma wal_checkpoint(TRUNCATE)", model.EngineSQLite, "PRAGMA wal_checkpoint(TRUNCATE)", false, false, "PRAGMA"},
		{"pragma unknown fail closed", model.EngineSQLite, "PRAGMA some_unknown_pragma", false, false, "PRAGMA"},
		{"insert", model.EnginePostgres, "INSERT INTO users(name) VALUES ('a')", false, false, "INSERT"},
		{"update with where", model.EnginePostgres, "UPDATE users SET name = 'b' WHERE id = 1", false, false, "UPDATE"},
		{"update without where", model.EnginePostgres, "UPDATE users SET active = false", false, true, "UPDATE"},
		{"delete with where", model.EnginePostgres, "DELETE FROM users WHERE id = 1", false, false, "DELETE"},
		{"delete without where", model.EnginePostgres, "DELETE FROM users", false, true, "DELETE"},
		{"cte delete without where", model.EnginePostgres, "WITH stale AS (SELECT id FROM users WHERE old = true) DELETE FROM users", false, true, "DELETE"},
		{"cte delete with where", model.EnginePostgres, "WITH stale AS (SELECT id FROM users WHERE old = true) DELETE FROM users WHERE id IN (SELECT id FROM stale)", false, false, "DELETE"},
		// P0-4: Data-modifying CTEs inside WITH (...) SELECT ...
		{"modifying cte delete without where", model.EnginePostgres, "WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d", false, true, "DELETE"},
		{"modifying cte delete with where", model.EnginePostgres, "WITH d AS (DELETE FROM users WHERE id = 1 RETURNING *) SELECT * FROM d", false, false, "DELETE"},
		{"modifying cte update without where", model.EnginePostgres, "WITH u AS (UPDATE users SET role = 'admin' RETURNING *) SELECT * FROM u", false, true, "UPDATE"},
		{"modifying cte insert", model.EnginePostgres, "WITH i AS (INSERT INTO logs(msg) VALUES ('x') RETURNING *) SELECT * FROM i", false, false, "INSERT"},
		// P0-4: Multi-statement batching bypasses
		{"batch select then delete", model.EnginePostgres, "SELECT 1; DELETE FROM users", false, true, "DELETE"},
		{"batch select then insert", model.EngineMySQL, "SELECT 1; INSERT INTO users(name) VALUES ('x')", false, false, "INSERT"},
		{"batch select then drop", model.EngineSQLite, "SELECT 1; DROP TABLE users", false, true, "DROP"},
		{"batch two selects", model.EnginePostgres, "SELECT 1; SELECT 2", true, false, "SELECT"},
		// P0-4: Parenthesized EXPLAIN options
		{"explain plain delete", model.EnginePostgres, "EXPLAIN DELETE FROM users", true, false, "EXPLAIN"},
		{"explain format json delete", model.EnginePostgres, "EXPLAIN (FORMAT JSON) DELETE FROM users", true, false, "EXPLAIN"},
		{"explain analyze false delete", model.EnginePostgres, "EXPLAIN (ANALYZE FALSE) DELETE FROM users", true, false, "EXPLAIN"},
		{"explain analyze select", model.EnginePostgres, "EXPLAIN ANALYZE SELECT * FROM users", true, false, "EXPLAIN"},
		{"explain analyze delete", model.EnginePostgres, "EXPLAIN ANALYZE DELETE FROM users", false, true, "EXPLAIN"},
		{"explain paren analyze delete", model.EnginePostgres, "EXPLAIN (ANALYZE) DELETE FROM users", false, true, "EXPLAIN"},
		{"explain paren analyze buffers update", model.EnginePostgres, "EXPLAIN (ANALYZE TRUE, BUFFERS) UPDATE users SET x = 1", false, true, "EXPLAIN"},
		{"explain paren analyse cte delete", model.EnginePostgres, "EXPLAIN (ANALYSE) WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d", false, true, "EXPLAIN"},
		{"drop table", model.EnginePostgres, "DROP TABLE users", false, true, "DROP"},
		{"truncate table", model.EnginePostgres, "TRUNCATE TABLE logs", false, true, "TRUNCATE"},
		{"alter table", model.EngineMySQL, "ALTER TABLE users ADD COLUMN age INT", false, true, "ALTER"},
		{"reset", model.EnginePostgres, "RESET default_transaction_read_only", false, false, "RESET"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cls := Classify(tc.sql, tc.engine)
			if cls.IsReadOnly != tc.readOnly || cls.IsDestructive != tc.destructive || cls.PrimaryVerb != tc.verb {
				t.Fatalf("Classify(%q) = %+v, want ro=%v destr=%v verb=%q",
					tc.sql, cls, tc.readOnly, tc.destructive, tc.verb)
			}
		})
	}
}

func TestGenerateDMLParameterizedAndHardened(t *testing.T) {
	meta := &model.EditableTableMeta{
		Schema:     "public",
		Table:      "users",
		KeyColumns: []string{"tenant_id", "id"},
		Columns: []model.ColumnMeta{
			{Name: "tenant_id", PrimaryKey: true, Editable: true},
			{Name: "id", PrimaryKey: true, Editable: true},
			{Name: "name", Editable: true},
			{Name: "bio", Editable: true},
			{Name: "computed_ro", Editable: false},
		},
	}

	// Verify refusal without key columns.
	if _, err := GenerateDML(model.EnginePostgres, &model.EditableTableMeta{Table: "logs"}, model.GridEditDelta{
		DeletedRows: []model.RowDelete{{RowIndex: 0}},
	}); err != driver.ErrNotEditable {
		t.Fatalf("expected ErrNotEditable for keyless table, got %v", err)
	}

	// P1-4: Reject modifying non-editable column (Editable == false).
	if _, err := GenerateDML(model.EnginePostgres, meta, model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{
			RowIndex: 0,
			Column:   "computed_ro",
			Value:    "override",
			KeyValues: map[string]model.CellValue{
				"tenant_id": {Display: "1", RawKind: model.KindInt},
				"id":        {Display: "1", RawKind: model.KindInt},
			},
		}},
	}); err == nil {
		t.Fatal("expected error modifying Editable==false column")
	}

	// P1-4: Reject truncated primary key value.
	if _, err := GenerateDML(model.EnginePostgres, meta, model.GridEditDelta{
		DeletedRows: []model.RowDelete{{
			RowIndex: 0,
			KeyValues: map[string]model.CellValue{
				"tenant_id": {Display: "1", RawKind: model.KindInt},
				"id":        {Display: "1234", RawKind: model.KindString, Truncated: true},
			},
		}},
	}); err == nil {
		t.Fatal("expected error when key value is truncated")
	}

	// P1-4: Reject NUL byte in column or table identifier.
	if _, err := GenerateDML(model.EnginePostgres, &model.EditableTableMeta{
		Schema:     "public",
		Table:      "users\x00evil",
		KeyColumns: []string{"id"},
	}, model.GridEditDelta{
		DeletedRows: []model.RowDelete{{RowIndex: 0, KeyValues: map[string]model.CellValue{"id": {Display: "1", RawKind: model.KindInt}}}},
	}); err == nil {
		t.Fatal("expected error for NUL byte in table name")
	}

	// P1-4: Binary KindBytes primary key decodes "0x..." to []byte, rejects invalid hex.
	binMeta := &model.EditableTableMeta{
		Schema:     "public",
		Table:      "blobs",
		KeyColumns: []string{"hash"},
		Columns: []model.ColumnMeta{
			{Name: "hash", PrimaryKey: true, Editable: false},
			{Name: "label", Editable: true},
		},
	}
	binDML, err := GenerateDML(model.EnginePostgres, binMeta, model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{
			RowIndex:  0,
			Column:    "label",
			Value:     "updated",
			KeyValues: map[string]model.CellValue{"hash": {Display: "0xdeadbeef", RawKind: model.KindBytes}},
		}},
	})
	if err != nil {
		t.Fatalf("GenerateDML binary key: %v", err)
	}
	gotBytes, ok := binDML.Statements[0].Args[1].([]byte)
	if !ok || !bytes.Equal(gotBytes, []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Fatalf("expected decoded []byte key arg, got %#v", binDML.Statements[0].Args[1])
	}
	if _, err := GenerateDML(model.EnginePostgres, binMeta, model.GridEditDelta{
		DeletedRows: []model.RowDelete{{
			RowIndex:  0,
			KeyValues: map[string]model.CellValue{"hash": {Display: "0xabc", RawKind: model.KindBytes}},
		}},
	}); err == nil {
		t.Fatal("expected error for odd-length hex binary key")
	}

	// P2-5: Preview literal quotes NaN / Inf safely.
	if got := formatSQLPreviewLiteral("NaN", model.KindFloat); got != "'NaN'" {
		t.Fatalf("formatSQLPreviewLiteral(NaN) = %s, want 'NaN'", got)
	}
	if got := formatSQLPreviewLiteral("+Inf", model.KindFloat); got != "'+Inf'" {
		t.Fatalf("formatSQLPreviewLiteral(+Inf) = %s, want '+Inf'", got)
	}

	// Include SQL injection payload inside a modified value to confirm strict parameterization.
	injValue := "Alice'; DROP TABLE users; --"
	delta := model.GridEditDelta{
		ModifiedCells: []model.CellEdit{
			{
				RowIndex: 0,
				Column:   "name",
				Value:    injValue,
				KeyValues: map[string]model.CellValue{
					"tenant_id": {Display: "10", RawKind: model.KindInt},
					"id":        {Display: "42", RawKind: model.KindInt},
				},
			},
			{
				RowIndex: 0,
				Column:   "bio",
				SetNull:  true,
				KeyValues: map[string]model.CellValue{
					"tenant_id": {Display: "10", RawKind: model.KindInt},
					"id":        {Display: "42", RawKind: model.KindInt},
				},
			},
		},
		InsertedRows: []model.RowInsert{
			{
				Values:      map[string]string{"tenant_id": "10", "id": "43", "name": "Bob"},
				NullColumns: map[string]bool{"bio": true},
			},
		},
		DeletedRows: []model.RowDelete{
			{
				RowIndex: 2,
				KeyValues: map[string]model.CellValue{
					"tenant_id": {Display: "10", RawKind: model.KindInt},
					"id":        {Display: "99", RawKind: model.KindInt},
				},
			},
		},
	}

	// PostgreSQL placeholders $1..$N and double-quoted idents.
	pgDML, err := GenerateDML(model.EnginePostgres, meta, delta)
	if err != nil {
		t.Fatalf("GenerateDML postgres: %v", err)
	}
	if len(pgDML.Statements) != 3 {
		t.Fatalf("pg statements = %d, want 3", len(pgDML.Statements))
	}
	upd := pgDML.Statements[0]
	wantUpdSQL := `UPDATE "public"."users" SET "bio" = NULL, "name" = $1 WHERE "tenant_id" = $2 AND "id" = $3`
	if upd.SQL != wantUpdSQL {
		t.Fatalf("pg UPDATE SQL =\n  %s\nwant:\n  %s", upd.SQL, wantUpdSQL)
	}
	if strings.Contains(upd.SQL, "DROP TABLE") {
		t.Fatal("SQL injection payload must never appear inside parameterized SQL")
	}
	if len(upd.Args) != 3 || upd.Args[0] != injValue || upd.Args[1] != int64(10) || upd.Args[2] != int64(42) {
		t.Fatalf("pg UPDATE args = %#v", upd.Args)
	}

	// MySQL placeholders ? and backtick-quoted idents.
	myDML, err := GenerateDML(model.EngineMySQL, meta, delta)
	if err != nil {
		t.Fatalf("GenerateDML mysql: %v", err)
	}
	wantMyUpd := "UPDATE `public`.`users` SET `bio` = NULL, `name` = ? WHERE `tenant_id` = ? AND `id` = ?"
	if myDML.Statements[0].SQL != wantMyUpd {
		t.Fatalf("mysql UPDATE SQL = %s, want %s", myDML.Statements[0].SQL, wantMyUpd)
	}
}

func TestFormatSQLPreservesLiteralsCommentsParamsBetweenAndConflict(t *testing.T) {
	raw := `select u.id, u.name, 'keep lower select from where' as msg -- keep comment
from users u left join orders o on o.user_id = u.id where u.age between 18 and 65 and u.id = $1 and o.status = :status order by u.id desc limit 20`

	formatted := FormatSQL(raw, model.EnginePostgres)
	formatted2 := FormatSQL(formatted, model.EnginePostgres)
	if formatted != formatted2 {
		t.Fatalf("formatter is not idempotent:\n---1---\n%s\n---2---\n%s", formatted, formatted2)
	}
	for _, want := range []string{
		"SELECT u.id,",
		"'keep lower select from where'",
		"-- keep comment",
		"\nFROM users u",
		"\nLEFT JOIN orders o ON o.user_id = u.id",
		"\nWHERE u.age BETWEEN 18 AND 65",
		"\n  AND u.id = $1",
		"\n  AND o.status = :status",
		"\nORDER BY u.id DESC",
		"\nLIMIT 20",
	} {
		if !strings.Contains(formatted, want) {
			t.Errorf("formatted SQL missing %q:\n%s", want, formatted)
		}
	}

	// P2-5: ON CONFLICT DO NOTHING keywords uppercased properly.
	upsert := FormatSQL("insert into users (id) values (1) on conflict (id) do nothing", model.EnginePostgres)
	if !strings.Contains(upsert, "ON CONFLICT (id) DO NOTHING") {
		t.Fatalf("expected ON CONFLICT DO NOTHING uppercased, got:\n%s", upsert)
	}
}

func TestCompletionAndHoverAliasAwareAndEscapedIdents(t *testing.T) {
	// P2-5: unquoteIdent unescapes doubled double-quotes and backticks.
	if got := unquoteIdent(`"my""table"`); got != `my"table` {
		t.Fatalf("unquoteIdent double = %q", got)
	}
	if got := unquoteIdent("`my``table`"); got != "my`table" {
		t.Fatalf("unquoteIdent backtick = %q", got)
	}

	catalog := &model.SchemaCatalog{
		DataSourceID: "ds1",
		Engine:       model.EnginePostgres,
		Schemas: []model.SchemaInfo{
			{
				Name:      "public",
				IsDefault: true,
				Tables: []model.TableInfo{
					{
						Schema:      "public",
						Name:        "users",
						Kind:        model.TableKindTable,
						Comment:     "Registered user accounts",
						RowEstimate: 1200,
						Columns: []model.ColumnInfo{
							{Name: "id", DataType: "bigint", PrimaryKey: true, Nullable: false},
							{Name: "email", DataType: "text", Nullable: false, Comment: "Primary contact email"},
							{Name: "created_at", DataType: "timestamptz", Nullable: false},
						},
					},
					{
						Schema: "public",
						Name:   "orders",
						Kind:   model.TableKindTable,
						Columns: []model.ColumnInfo{
							{Name: "id", DataType: "bigint", PrimaryKey: true, Nullable: false},
							{Name: "user_id", DataType: "bigint", Nullable: false},
							{Name: "total_cents", DataType: "integer", Nullable: false},
						},
						ForeignKeys: []model.ForeignKeyInfo{
							{
								Name:       "fk_orders_user",
								Columns:    []string{"user_id"},
								RefSchema:  "public",
								RefTable:   "users",
								RefColumns: []string{"id"},
							},
						},
					},
				},
			},
		},
	}

	q1 := "SELECT u.em FROM users u JOIN orders AS o ON o.user_id = u.id"
	off1 := strings.Index(q1, "u.em") + len("u.em")
	items1 := Complete(catalog, model.EnginePostgres, q1, off1)
	if len(items1) != 1 || items1[0].Label != "email" || items1[0].Kind != CompletionColumn {
		t.Fatalf("alias completion u.em = %+v, want [email]", items1)
	}

	q2 := "SELECT * FROM public."
	items2 := Complete(catalog, model.EnginePostgres, q2, len(q2))
	if len(items2) < 2 {
		t.Fatalf("schema completion public. = %+v, want >=2 tables", items2)
	}

	q3 := "SELECT * FROM us"
	items3 := Complete(catalog, model.EnginePostgres, q3, len(q3))
	if len(items3) == 0 || items3[0].Label != "users" || items3[0].Kind != CompletionTable {
		t.Fatalf("FROM completion = %+v, want users first", items3)
	}

	q4 := "SELECT u.email, o.user_id FROM users u JOIN orders AS o ON o.user_id = u.id"
	offFK := strings.Index(q4, "o.user_id") + len("o.use")
	hoverFK, ok := Hover(catalog, model.EnginePostgres, q4, offFK)
	if !ok {
		t.Fatal("expected hover info for o.user_id")
	}
	if !strings.Contains(hoverFK.Markdown, "bigint") || !strings.Contains(hoverFK.Markdown, "NOT NULL") || !strings.Contains(hoverFK.Markdown, "FOREIGN KEY → `public.users(id)`") {
		t.Fatalf("unexpected FK hover markdown:\n%s", hoverFK.Markdown)
	}

	offAlias := strings.Index(q4, "u.email")
	hoverTbl, ok := Hover(catalog, model.EnginePostgres, q4, offAlias)
	if !ok || !strings.Contains(hoverTbl.Markdown, "public.users") || !strings.Contains(hoverTbl.Markdown, "Registered user accounts") {
		t.Fatalf("unexpected alias hover: ok=%v info=%+v", ok, hoverTbl)
	}

	// R2-P2-3: Doubled-quote qualifier `"my""users".em` and hover on `"my""users".email`.
	quotedCatalog := &model.SchemaCatalog{
		DataSourceID: "ds-q",
		Engine:       model.EnginePostgres,
		Schemas: []model.SchemaInfo{{
			Name:      "public",
			IsDefault: true,
			Tables: []model.TableInfo{{
				Schema: "public",
				Name:   `my"users`,
				Kind:   model.TableKindTable,
				Columns: []model.ColumnInfo{
					{Name: "email", DataType: "text", Nullable: false},
				},
			}},
		}},
	}
	qQuoted := `SELECT "my""users".em FROM "my""users"`
	offQ := strings.Index(qQuoted, `.em`) + len(`.em`)
	qItems := Complete(quotedCatalog, model.EnginePostgres, qQuoted, offQ)
	if len(qItems) != 1 || qItems[0].Label != "email" {
		t.Fatalf("doubled-quote qualifier completion = %+v, want [email]", qItems)
	}
	qHoverSQL := `SELECT "my""users".email FROM "my""users"`
	offQH := strings.Index(qHoverSQL, `.email`) + 2
	qHover, ok := Hover(quotedCatalog, model.EnginePostgres, qHoverSQL, offQH)
	if !ok || !strings.Contains(qHover.Markdown, `my"users.email`) {
		t.Fatalf("doubled-quote qualifier hover: ok=%v info=%+v", ok, qHover)
	}
}
