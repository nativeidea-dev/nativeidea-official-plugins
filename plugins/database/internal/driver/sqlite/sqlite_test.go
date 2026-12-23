package sqlite_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/sqlite"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/sqlengine"
)

func openTestSQLite(t *testing.T, path string, readOnly bool) driver.Session {
	t.Helper()
	drv := sqlite.NewDriver()
	sess, err := drv.Open(context.Background(), driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:       "sqlite-test",
			Name:     "SQLite Test",
			Engine:   model.EngineSQLite,
			FilePath: path,
			ReadOnly: readOnly,
		},
	})
	if err != nil {
		t.Fatalf("open sqlite (%s, ro=%v): %v", path, readOnly, err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestSQLiteEndToEndIntrospectionPaginationDMLAndReadOnly(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "app.db")

	sess := openTestSQLite(t, dbPath, false)

	// 1. TestConnection
	info, err := sess.TestConnection(ctx)
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if info.Engine != model.EngineSQLite || info.Version == "" || info.ReadOnly {
		t.Fatalf("unexpected ServerInfo: %+v", info)
	}

	// 2. Create schema objects: tables, indexes, foreign keys, keyless table, view.
	ddlStmts := []string{
		`CREATE TABLE departments (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE
		)`,
		`CREATE TABLE employees (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			dept_id INTEGER NOT NULL REFERENCES departments(id) ON DELETE CASCADE ON UPDATE NO ACTION,
			name TEXT NOT NULL,
			email TEXT,
			salary REAL DEFAULT 0
		)`,
		`CREATE INDEX idx_employees_dept ON employees(dept_id)`,
		`CREATE TABLE notes (body TEXT, tag TEXT)`,
		`CREATE VIEW active_employees AS SELECT e.id, e.name, d.name AS dept_name FROM employees e JOIN departments d ON d.id = e.dept_id`,
	}
	for _, stmt := range ddlStmts {
		if _, err := sess.Query(ctx, stmt, driver.QueryOptions{}); err != nil {
			t.Fatalf("exec DDL %q: %v", stmt, err)
		}
	}

	// Seed rows.
	if _, err := sess.Query(ctx, `INSERT INTO departments(name) VALUES ('Engineering'), ('Design')`, driver.QueryOptions{}); err != nil {
		t.Fatalf("seed departments: %v", err)
	}
	if _, err := sess.Query(ctx, `INSERT INTO employees(dept_id, name, email, salary) VALUES
		(1, 'Alice', 'alice@example.com', 150000),
		(1, 'Bob', 'bob@example.com', 130000),
		(2, 'Carol', NULL, 120000),
		(2, 'Dave', 'dave@example.com', 110000)`, driver.QueryOptions{}); err != nil {
		t.Fatalf("seed employees: %v", err)
	}
	if _, err := sess.Query(ctx, `INSERT INTO notes(body, tag) VALUES ('first', 'a'), ('second', 'b')`, driver.QueryOptions{}); err != nil {
		t.Fatalf("seed notes: %v", err)
	}

	// 3. IntrospectSchemas & IntrospectTables
	schemas, err := sess.IntrospectSchemas(ctx)
	if err != nil || len(schemas) == 0 || !schemas[0].IsDefault || schemas[0].Name != "main" {
		t.Fatalf("IntrospectSchemas: %+v err=%v", schemas, err)
	}
	tables, err := sess.IntrospectTables(ctx, "main")
	if err != nil {
		t.Fatalf("IntrospectTables: %v", err)
	}
	if len(tables) != 4 {
		t.Fatalf("len(tables) = %d, want 4: %+v", len(tables), tables)
	}

	// 4. IntrospectTableDetails (columns, PK, autoincrement, indexes, FKs)
	empInfo, err := sess.IntrospectTableDetails(ctx, "main", "employees")
	if err != nil {
		t.Fatalf("IntrospectTableDetails(employees): %v", err)
	}
	if len(empInfo.Columns) != 5 {
		t.Fatalf("employees columns = %d, want 5", len(empInfo.Columns))
	}
	if !empInfo.Columns[0].PrimaryKey || !empInfo.Columns[0].AutoIncrement {
		t.Fatalf("expected id PK+AutoIncrement, got %+v", empInfo.Columns[0])
	}
	if len(empInfo.Indexes) != 1 || empInfo.Indexes[0].Name != "idx_employees_dept" {
		t.Fatalf("unexpected indexes: %+v", empInfo.Indexes)
	}
	if len(empInfo.ForeignKeys) != 1 || empInfo.ForeignKeys[0].RefTable != "departments" || empInfo.ForeignKeys[0].OnDelete != "CASCADE" {
		t.Fatalf("unexpected foreign keys: %+v", empInfo.ForeignKeys)
	}

	// 5. TableDDL includes CREATE TABLE + CREATE INDEX
	ddl, err := sess.TableDDL(ctx, "main", "employees")
	if err != nil {
		t.Fatalf("TableDDL: %v", err)
	}
	if !strings.Contains(ddl, "CREATE TABLE employees") || !strings.Contains(ddl, "idx_employees_dept") {
		t.Fatalf("unexpected DDL:\n%s", ddl)
	}

	// 6. QueryTablePage with pagination, sort, and WHERE filter
	page1, err := sess.QueryTablePage(ctx, driver.TablePageRequest{
		Schema:      "main",
		Table:       "employees",
		Limit:       2,
		Offset:      0,
		Sort:        []driver.SortSpec{{Column: "salary", Desc: true}},
		WhereFilter: "salary >= 115000",
	})
	if err != nil {
		t.Fatalf("QueryTablePage: %v", err)
	}
	if len(page1.Rows) != 2 || !page1.HasMore || page1.TotalRows != 3 {
		t.Fatalf("page1 len=%d hasMore=%v total=%d", len(page1.Rows), page1.HasMore, page1.TotalRows)
	}
	if page1.Rows[0][2].Display != "Alice" || page1.Rows[1][2].Display != "Bob" {
		t.Fatalf("unexpected page1 sort order: %+v", page1.Rows)
	}
	if page1.EditableTable == nil || len(page1.EditableTable.KeyColumns) != 1 || page1.EditableTable.KeyColumns[0] != "id" {
		t.Fatalf("expected editable PK metadata, got %+v", page1.EditableTable)
	}

	// Keyless table uses rowid for editing.
	notesPage, err := sess.QueryTablePage(ctx, driver.TablePageRequest{
		Schema: "main",
		Table:  "notes",
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("QueryTablePage(notes): %v", err)
	}
	if notesPage.EditableTable == nil || !notesPage.EditableTable.UseRowID || notesPage.EditableTable.KeyColumns[0] != "rowid" {
		t.Fatalf("expected rowid editable metadata for notes, got %+v", notesPage.EditableTable)
	}

	// View is not editable.
	viewPage, err := sess.QueryTablePage(ctx, driver.TablePageRequest{
		Schema: "main",
		Table:  "active_employees",
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("QueryTablePage(view): %v", err)
	}
	if viewPage.EditableTable != nil {
		t.Fatalf("expected view not editable, got %+v", viewPage.EditableTable)
	}

	// Unsafe WHERE filter rejected.
	if _, err := sess.QueryTablePage(ctx, driver.TablePageRequest{
		Schema:      "main",
		Table:       "employees",
		WhereFilter: "1=1; DROP TABLE employees",
	}); err == nil {
		t.Fatal("expected unsafe WHERE filter to fail")
	}

	// 7. EXPLAIN QUERY PLAN
	plan, err := sess.Explain(ctx, "SELECT * FROM employees WHERE dept_id = 1")
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if plan.Engine != model.EngineSQLite || len(plan.Nodes) == 0 || !strings.Contains(plan.Raw, "idx_employees_dept") {
		t.Fatalf("unexpected explain plan: %+v", plan)
	}

	// 8. Transactional dmlgen INSERT / UPDATE (with SetNull) / DELETE round-trip
	delta := model.GridEditDelta{
		ModifiedCells: []model.CellEdit{
			{
				RowIndex:  0,
				Column:    "email",
				SetNull:   true,
				KeyValues: map[string]model.CellValue{"id": {Display: "1", RawKind: model.KindInt}},
			},
			{
				RowIndex:  0,
				Column:    "salary",
				Value:     "165000",
				KeyValues: map[string]model.CellValue{"id": {Display: "1", RawKind: model.KindInt}},
			},
		},
		InsertedRows: []model.RowInsert{
			{
				Values:      map[string]string{"dept_id": "1", "name": "Eve", "salary": "140000"},
				NullColumns: map[string]bool{"email": true},
			},
		},
		DeletedRows: []model.RowDelete{
			{
				RowIndex:  3,
				KeyValues: map[string]model.CellValue{"id": {Display: "4", RawKind: model.KindInt}},
			},
		},
	}
	gen, err := sqlengine.GenerateDML(model.EngineSQLite, page1.EditableTable, delta)
	if err != nil {
		t.Fatalf("GenerateDML: %v", err)
	}
	affected, err := sess.ExecDMLBatch(ctx, gen.Statements)
	if err != nil {
		t.Fatalf("ExecDMLBatch: %v", err)
	}
	if affected != 3 {
		t.Fatalf("ExecDMLBatch affected = %d, want 3", affected)
	}

	verifyRes, err := sess.Query(ctx, `SELECT id, name, email, salary FROM employees ORDER BY id`, driver.QueryOptions{})
	if err != nil {
		t.Fatalf("verify query: %v", err)
	}
	if len(verifyRes.Rows) != 4 { // Alice, Bob, Carol, Eve (Dave deleted)
		t.Fatalf("expected 4 rows after DML batch, got %d", len(verifyRes.Rows))
	}
	if !verifyRes.Rows[0][2].IsNull || verifyRes.Rows[0][3].Display != "165000" {
		t.Fatalf("Alice update not persisted: %+v", verifyRes.Rows[0])
	}
	if verifyRes.Rows[3][1].Display != "Eve" || !verifyRes.Rows[3][2].IsNull {
		t.Fatalf("Eve insert not persisted: %+v", verifyRes.Rows[3])
	}

	// Verify atomicity: second statement fails FK constraint -> entire batch rolls back.
	badBatch := []driver.ParameterizedStmt{
		{SQL: `UPDATE "main"."employees" SET "name" = ? WHERE "id" = ?`, Args: []any{"ShouldRollback", int64(1)}},
		{SQL: `INSERT INTO "main"."employees" ("dept_id", "name") VALUES (?, ?)`, Args: []any{int64(9999), "BrokenFK"}},
	}
	if _, err := sess.ExecDMLBatch(ctx, badBatch); err == nil {
		t.Fatal("expected FK failure in bad batch")
	}
	checkAlice, err := sess.Query(ctx, `SELECT name FROM employees WHERE id = 1`, driver.QueryOptions{})
	if err != nil || len(checkAlice.Rows) != 1 || checkAlice.Rows[0][0].Display != "Alice" {
		t.Fatalf("expected rolled back name Alice, got %+v err=%v", checkAlice, err)
	}

	// 9. Manual transaction Begin / Rollback / Commit
	if err := sess.Begin(ctx); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if !sess.InTransaction() {
		t.Fatal("expected InTransaction() == true")
	}
	if _, err := sess.Query(ctx, `UPDATE employees SET name = 'TempName' WHERE id = 1`, driver.QueryOptions{}); err != nil {
		t.Fatalf("update inside tx: %v", err)
	}
	if err := sess.Rollback(ctx); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if sess.InTransaction() {
		t.Fatal("expected InTransaction() == false after rollback")
	}
	checkAlice, _ = sess.Query(ctx, `SELECT name FROM employees WHERE id = 1`, driver.QueryOptions{})
	if checkAlice.Rows[0][0].Display != "Alice" {
		t.Fatalf("expected Alice after rollback, got %q", checkAlice.Rows[0][0].Display)
	}

	// 10. Read-only enforcement on file-backed DB (mode=ro + PRAGMA query_only = ON)
	roSess := openTestSQLite(t, dbPath, true)
	roInfo, err := roSess.TestConnection(ctx)
	if err != nil || !roInfo.ReadOnly {
		t.Fatalf("ro TestConnection: %+v err=%v", roInfo, err)
	}
	if _, err := roSess.Query(ctx, `SELECT COUNT(*) FROM employees`, driver.QueryOptions{}); err != nil {
		t.Fatalf("read-only SELECT should succeed: %v", err)
	}
	for _, writeSQL := range []string{
		`INSERT INTO departments(name) VALUES ('Blocked')`,
		`UPDATE employees SET salary = 1 WHERE id = 1`,
		`DELETE FROM notes`,
		`CREATE TABLE forbidden (x INT)`,
	} {
		if _, err := roSess.Query(ctx, writeSQL, driver.QueryOptions{}); err == nil {
			t.Errorf("read-only session must reject write SQL: %s", writeSQL)
		}
	}
	if _, err := roSess.ExecDMLBatch(ctx, []driver.ParameterizedStmt{{SQL: "DELETE FROM notes"}}); err != driver.ErrReadOnly {
		t.Fatalf("read-only ExecDMLBatch err = %v, want ErrReadOnly", err)
	}

	// P0-3: Layer 1 blocks PRAGMA privilege escalation / ATTACH / VACUUM in read-only mode.
	for _, blocked := range []string{
		`PRAGMA query_only(0)`,
		`PRAGMA query_only = OFF`,
		`PRAGMA writable_schema = ON`,
		`ATTACH DATABASE ':memory:' AS aux`,
		`VACUUM`,
		`SELECT 1; DELETE FROM notes`,
	} {
		if _, err := roSess.Query(ctx, blocked, driver.QueryOptions{}); err == nil {
			t.Errorf("read-only SQLite must block %q via Layer 1", blocked)
		}
	}

	// P2-1: Read-only QueryTablePage must set EditableTable == nil.
	roPage, err := roSess.QueryTablePage(ctx, driver.TablePageRequest{Schema: "main", Table: "employees", Limit: 10})
	if err != nil {
		t.Fatalf("ro QueryTablePage: %v", err)
	}
	if roPage.EditableTable != nil {
		t.Fatalf("read-only QueryTablePage must return EditableTable == nil, got %+v", roPage.EditableTable)
	}
}

func TestSQLiteReadOnlyMemoryStartupSQLAndPathConversion(t *testing.T) {
	ctx := context.Background()
	drv := sqlite.NewDriver()

	// P0-3: :memory: with ReadOnly=true enforces PRAGMA query_only = ON and Layer 1 guard.
	memRO, err := drv.Open(ctx, driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:       "mem-ro",
			Name:     "Memory RO",
			Engine:   model.EngineSQLite,
			FilePath: ":memory:",
			ReadOnly: true,
		},
	})
	if err != nil {
		t.Fatalf("open :memory: ro: %v", err)
	}
	defer memRO.Close()
	if _, err := memRO.Query(ctx, "SELECT 1", driver.QueryOptions{}); err != nil {
		t.Fatalf("select on :memory: ro failed: %v", err)
	}
	if _, err := memRO.Query(ctx, "CREATE TABLE x (id INT)", driver.QueryOptions{}); err == nil {
		t.Fatal("expected write on :memory: ro to be blocked")
	}

	// P0-3: StartupSQL with non-read-only statement rejected when ReadOnly=true.
	if _, err := drv.Open(ctx, driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:         "mem-ro-startup",
			Name:       "Memory RO Startup",
			Engine:     model.EngineSQLite,
			FilePath:   ":memory:",
			ReadOnly:   true,
			StartupSQL: "PRAGMA query_only = OFF",
		},
	}); err == nil {
		t.Fatal("expected StartupSQL PRAGMA query_only = OFF to be rejected in read-only mode")
	}

	// P2-3: Windows drive-letter path conversion in BuildDSN.
	winDSN, err := sqlite.BuildDSN(model.DataSourceConfig{
		ID:       "win-db",
		Name:     "Win DB",
		Engine:   model.EngineSQLite,
		FilePath: `C:\data\db\app#1?.db`,
		ReadOnly: true,
	})
	if err != nil {
		t.Fatalf("BuildDSN windows path: %v", err)
	}
	if !strings.HasPrefix(winDSN, "file:/C:/data/db/app%231%3F.db?") || !strings.Contains(winDSN, "mode=ro") {
		t.Fatalf("unexpected Windows SQLite URI DSN: %s", winDSN)
	}

	// P2-3: WITHOUT ROWID with multi-whitespace / comments is detected accurately.
	sess := openTestSQLite(t, ":memory:", false)
	if _, err := sess.Query(ctx, `CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT) WITHOUT /* keep */
		ROWID`, driver.QueryOptions{}); err != nil {
		t.Fatalf("create without rowid table: %v", err)
	}
	if _, err := sess.Query(ctx, `INSERT INTO kv(k, v) VALUES ('a', '1')`, driver.QueryOptions{}); err != nil {
		t.Fatalf("insert kv: %v", err)
	}
	kvPage, err := sess.QueryTablePage(ctx, driver.TablePageRequest{Schema: "main", Table: "kv", Limit: 10})
	if err != nil {
		t.Fatalf("QueryTablePage(kv): %v", err)
	}
	if kvPage.EditableTable == nil || kvPage.EditableTable.UseRowID {
		t.Fatalf("expected PK-based editable table without rowid, got %+v", kvPage.EditableTable)
	}
}

func TestSQLiteCellTruncationAndContextCancellation(t *testing.T) {
	ctx := context.Background()
	sess := openTestSQLite(t, ":memory:", false)

	// Cell truncation test with large UTF-8 text and binary blob.
	if _, err := sess.Query(ctx, `CREATE TABLE blobs (id INTEGER PRIMARY KEY, txt TEXT, raw BLOB)`, driver.QueryOptions{}); err != nil {
		t.Fatalf("create blobs: %v", err)
	}
	bigText := strings.Repeat("你好SQLite-", 10000) // ~130 KiB
	bigBlob := make([]byte, 50000)
	for i := range bigBlob {
		bigBlob[i] = byte(i % 251)
	}
	if _, err := sess.ExecDMLBatch(ctx, []driver.ParameterizedStmt{
		{SQL: `INSERT INTO blobs(id, txt, raw) VALUES (?, ?, ?)`, Args: []any{1, bigText, bigBlob}},
	}); err != nil {
		t.Fatalf("insert blobs: %v", err)
	}

	res, err := sess.Query(ctx, `SELECT txt, raw FROM blobs WHERE id = 1`, driver.QueryOptions{MaxCellBytes: 512})
	if err != nil {
		t.Fatalf("query blobs: %v", err)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(res.Rows))
	}
	txtCell := res.Rows[0][0]
	if !txtCell.Truncated || txtCell.OriginalBytes != len(bigText) || len(txtCell.Display) > 512 || !utf8.ValidString(txtCell.Display) {
		t.Fatalf("unexpected truncated text cell: truncated=%v orig=%d len=%d", txtCell.Truncated, txtCell.OriginalBytes, len(txtCell.Display))
	}
	blobCell := res.Rows[0][1]
	if !blobCell.Truncated || blobCell.RawKind != model.KindBytes || blobCell.OriginalBytes != len(bigBlob) {
		t.Fatalf("unexpected truncated blob cell: %+v", blobCell)
	}

	// Context cancellation test on expensive recursive CTE.
	qctx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	_, err = sess.Query(qctx, `
		WITH RECURSIVE cnt(x) AS (
			SELECT 1
			UNION ALL
			SELECT x + 1 FROM cnt WHERE x < 50000000
		)
		SELECT SUM(x) FROM cnt`, driver.QueryOptions{})
	if err == nil {
		t.Fatal("expected context cancellation error on long-running recursive CTE")
	}
}
