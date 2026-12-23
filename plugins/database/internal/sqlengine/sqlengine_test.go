package sqlengine

import (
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
		{"select into", model.EnginePostgres, "SELECT * INTO backup_users FROM users", false, false, "SELECT"},
		{"pragma read", model.EngineSQLite, "PRAGMA table_info(users)", true, false, "PRAGMA"},
		{"pragma write", model.EngineSQLite, "PRAGMA query_only = OFF", false, false, "PRAGMA"},
		{"insert", model.EnginePostgres, "INSERT INTO users(name) VALUES ('a')", false, false, "INSERT"},
		{"update with where", model.EnginePostgres, "UPDATE users SET name = 'b' WHERE id = 1", false, false, "UPDATE"},
		{"update without where", model.EnginePostgres, "UPDATE users SET active = false", false, true, "UPDATE"},
		{"delete with where", model.EnginePostgres, "DELETE FROM users WHERE id = 1", false, false, "DELETE"},
		{"delete without where", model.EnginePostgres, "DELETE FROM users", false, true, "DELETE"},
		{"cte delete without where", model.EnginePostgres, "WITH stale AS (SELECT id FROM users WHERE old = true) DELETE FROM users", false, true, "DELETE"},
		{"cte delete with where", model.EnginePostgres, "WITH stale AS (SELECT id FROM users WHERE old = true) DELETE FROM users WHERE id IN (SELECT id FROM stale)", false, false, "DELETE"},
		{"drop table", model.EnginePostgres, "DROP TABLE users", false, true, "DROP"},
		{"truncate table", model.EnginePostgres, "TRUNCATE TABLE logs", false, true, "TRUNCATE"},
		{"alter table", model.EngineMySQL, "ALTER TABLE users ADD COLUMN age INT", false, true, "ALTER"},
		{"explain select", model.EnginePostgres, "EXPLAIN ANALYZE SELECT * FROM users", true, false, "EXPLAIN"},
		{"explain analyze delete", model.EnginePostgres, "EXPLAIN ANALYZE DELETE FROM users", false, true, "EXPLAIN"},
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

func TestGenerateDMLParameterizedAndDialects(t *testing.T) {
	meta := &model.EditableTableMeta{
		Schema:     "public",
		Table:      "users",
		KeyColumns: []string{"tenant_id", "id"},
		Columns: []model.ColumnMeta{
			{Name: "tenant_id", PrimaryKey: true},
			{Name: "id", PrimaryKey: true},
			{Name: "name"},
			{Name: "bio"},
		},
	}

	// Verify refusal without key columns.
	if _, err := GenerateDML(model.EnginePostgres, &model.EditableTableMeta{Table: "logs"}, model.GridEditDelta{
		DeletedRows: []model.RowDelete{{RowIndex: 0}},
	}); err != driver.ErrNotEditable {
		t.Fatalf("expected ErrNotEditable for keyless table, got %v", err)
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

	ins := pgDML.Statements[1]
	wantInsSQL := `INSERT INTO "public"."users" ("bio", "id", "name", "tenant_id") VALUES (NULL, $1, $2, $3)`
	if ins.SQL != wantInsSQL || len(ins.Args) != 3 {
		t.Fatalf("pg INSERT = %s args=%#v", ins.SQL, ins.Args)
	}

	del := pgDML.Statements[2]
	wantDelSQL := `DELETE FROM "public"."users" WHERE "tenant_id" = $1 AND "id" = $2`
	if del.SQL != wantDelSQL || len(del.Args) != 2 {
		t.Fatalf("pg DELETE = %s args=%#v", del.SQL, del.Args)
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

func TestFormatSQLPreservesLiteralsCommentsAndParams(t *testing.T) {
	raw := `select u.id, u.name, 'keep lower select from where' as msg -- keep comment
from users u left join orders o on o.user_id = u.id where u.id = $1 and o.status = :status order by u.id desc limit 20`

	formatted := FormatSQL(raw, model.EnginePostgres)
	// Must be deterministic on repeated calls.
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
		"\nWHERE u.id = $1",
		"\n  AND o.status = :status",
		"\nORDER BY u.id DESC",
		"\nLIMIT 20",
	} {
		if !strings.Contains(formatted, want) {
			t.Errorf("formatted SQL missing %q:\n%s", want, formatted)
		}
	}
}

func TestCompletionAndHoverAliasAware(t *testing.T) {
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

	// 1. Alias dot completion: "u." suggests users columns (email, id, created_at).
	q1 := "SELECT u.em FROM users u JOIN orders AS o ON o.user_id = u.id"
	off1 := strings.Index(q1, "u.em") + len("u.em")
	items1 := Complete(catalog, model.EnginePostgres, q1, off1)
	if len(items1) != 1 || items1[0].Label != "email" || items1[0].Kind != CompletionColumn {
		t.Fatalf("alias completion u.em = %+v, want [email]", items1)
	}

	// 2. Schema dot completion: "public." suggests tables.
	q2 := "SELECT * FROM public."
	items2 := Complete(catalog, model.EnginePostgres, q2, len(q2))
	if len(items2) < 2 {
		t.Fatalf("schema completion public. = %+v, want >=2 tables", items2)
	}

	// 3. FROM context suggests tables/schemas first.
	q3 := "SELECT * FROM us"
	items3 := Complete(catalog, model.EnginePostgres, q3, len(q3))
	if len(items3) == 0 || items3[0].Label != "users" || items3[0].Kind != CompletionTable {
		t.Fatalf("FROM completion = %+v, want users first", items3)
	}

	// 4. Hover on aliased FK column o.user_id shows type, NOT NULL, and FOREIGN KEY target.
	q4 := "SELECT u.email, o.user_id FROM users u JOIN orders AS o ON o.user_id = u.id"
	offFK := strings.Index(q4, "o.user_id") + len("o.use")
	hoverFK, ok := Hover(catalog, model.EnginePostgres, q4, offFK)
	if !ok {
		t.Fatal("expected hover info for o.user_id")
	}
	if !strings.Contains(hoverFK.Markdown, "bigint") || !strings.Contains(hoverFK.Markdown, "NOT NULL") || !strings.Contains(hoverFK.Markdown, "FOREIGN KEY → `public.users(id)`") {
		t.Fatalf("unexpected FK hover markdown:\n%s", hoverFK.Markdown)
	}

	// 5. Hover on alias "u" resolves to users table summary.
	offAlias := strings.Index(q4, "u.email")
	hoverTbl, ok := Hover(catalog, model.EnginePostgres, q4, offAlias)
	if !ok || !strings.Contains(hoverTbl.Markdown, "public.users") || !strings.Contains(hoverTbl.Markdown, "Registered user accounts") {
		t.Fatalf("unexpected alias hover: ok=%v info=%+v", ok, hoverTbl)
	}
}
