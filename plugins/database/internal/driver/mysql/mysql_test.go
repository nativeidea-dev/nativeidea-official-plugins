package mysql

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

func TestBuildDSNAndZeroGlobalLeakOnOpenFailure(t *testing.T) {
	dsn, err := BuildDSN(driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:       "my-1",
			Name:     "MySQL Local",
			Engine:   model.EngineMySQL,
			Host:     "127.0.0.1",
			Port:     3307,
			Database: "shop",
			Username: "app",
			SSL:      model.SSLConfig{Mode: model.SSLModeRequire},
		},
		Credentials: model.Credentials{Password: "pw123"},
	}, "custom-dial-1", "custom-tls-1")
	if err != nil {
		t.Fatalf("BuildDSN: %v", err)
	}
	for _, want := range []string{"app:pw123@custom-dial-1(127.0.0.1:3307)/shop", "parseTime=true", "tls=custom-tls-1"} {
		if !strings.Contains(dsn, want) {
			t.Errorf("DSN missing %q: %s", want, dsn)
		}
	}

	// R2-P2-1: BuildDSN with ReadOnly=true must NOT inject MySQL 8-only transaction_read_only=1 param
	// (version-compatible read-only enforcement happens via SET SESSION TRANSACTION READ ONLY on pinned *sql.Conn).
	roDSN, err := BuildDSN(driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:       "my-ro-dsn",
			Name:     "MySQL RO",
			Engine:   model.EngineMySQL,
			Host:     "127.0.0.1",
			Port:     3306,
			Database: "shop",
			Username: "ro",
			ReadOnly: true,
		},
	}, "", "")
	if err != nil {
		t.Fatalf("BuildDSN ro: %v", err)
	}
	if strings.Contains(roDSN, "transaction_read_only=") {
		t.Fatalf("DSN should not hardcode transaction_read_only for MySQL 5.7/MariaDB compatibility: %s", roDSN)
	}

	// Verify Open failure with custom DialContext + custom TLS deregisters both cleanly (zero global leak).
	beforeDials, beforeTLS := ActiveRegistrations()
	drv := NewDriver()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, err = drv.Open(ctx, driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:       "my-fail",
			Name:     "MySQL Fail",
			Engine:   model.EngineMySQL,
			Host:     "127.0.0.1",
			Port:     3306,
			Database: "test",
			Username: "root",
			SSL:      model.SSLConfig{Mode: model.SSLModeRequire, InsecureSkipVerify: true},
		},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return nil, errors.New("simulated dial error")
		},
	})
	if err == nil {
		t.Fatal("expected Open to fail with simulated dial error")
	}
	afterDials, afterTLS := ActiveRegistrations()
	if afterDials != beforeDials || afterTLS != beforeTLS {
		t.Fatalf("global registry leak detected: dials %d->%d, tls %d->%d", beforeDials, afterDials, beforeTLS, afterTLS)
	}
}

func TestParseExplainJSON(t *testing.T) {
	sample := `{
		"query_block": {
			"select_id": 1,
			"cost_info": { "query_cost": "14.20" },
			"ordering_operation": {
				"using_filesort": true,
				"nested_loop": [
					{
						"table": {
							"table_name": "orders",
							"access_type": "ref",
							"key": "idx_orders_user",
							"cost_info": { "read_cost": "4.50" }
						}
					}
				]
			}
		}
	}`
	plan, err := ParseExplainJSON(sample)
	if err != nil {
		t.Fatalf("ParseExplainJSON: %v", err)
	}
	if plan.Engine != model.EngineMySQL || plan.Format != "json" || len(plan.Nodes) != 3 {
		t.Fatalf("unexpected mysql explain plan: %+v", plan)
	}
	if plan.Nodes[2].Target != "orders" || !strings.Contains(plan.Nodes[2].Detail, "idx_orders_user") {
		t.Fatalf("unexpected leaf node: %+v", plan.Nodes[2])
	}
}

// --- Fake sql/driver to verify MySQL Session read-only, KILL QUERY, introspection & SHOW CREATE TABLE ---

type fakeMySQLState struct {
	mu           sync.Mutex
	readOnlySet  bool
	readOnlySets int
	killedQuery  string
	connID       int64
}

type fakeMySQLDriver struct {
	state *fakeMySQLState
}

func (d *fakeMySQLDriver) Open(_ string) (sqldriver.Conn, error) {
	return &fakeMySQLConn{state: d.state}, nil
}

type fakeMySQLConn struct {
	state *fakeMySQLState
}

func (c *fakeMySQLConn) Prepare(query string) (sqldriver.Stmt, error) {
	return nil, errors.New("prepare not used")
}
func (c *fakeMySQLConn) Close() error                 { return nil }
func (c *fakeMySQLConn) Begin() (sqldriver.Tx, error) { return &fakeMySQLTx{}, nil }

func (c *fakeMySQLConn) ExecContext(_ context.Context, query string, _ []sqldriver.NamedValue) (sqldriver.Result, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if strings.Contains(query, "SET SESSION TRANSACTION READ ONLY") {
		c.state.readOnlySet = true
		c.state.readOnlySets++
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "KILL QUERY ") {
		c.state.killedQuery = strings.TrimSpace(query)
	}
	return sqldriver.RowsAffected(1), nil
}

func (c *fakeMySQLConn) QueryContext(_ context.Context, query string, _ []sqldriver.NamedValue) (sqldriver.Rows, error) {
	q := strings.TrimSpace(query)
	switch {
	case strings.Contains(q, "CONNECTION_ID()"):
		c.state.mu.Lock()
		cid := c.state.connID
		c.state.mu.Unlock()
		return newFakeRows([]string{"CONNECTION_ID()"}, [][]sqldriver.Value{{cid}}), nil
	case strings.Contains(q, "@@SESSION.transaction_read_only"):
		val := int64(0)
		c.state.mu.Lock()
		if c.state.readOnlySet {
			val = 1
		}
		c.state.mu.Unlock()
		return newFakeRows([]string{"ro"}, [][]sqldriver.Value{{val}}), nil
	case strings.Contains(q, "VERSION()"):
		return newFakeRows([]string{"VERSION()", "DATABASE()"}, [][]sqldriver.Value{{"8.4.3", "shop"}}), nil
	case strings.Contains(q, "information_schema.SCHEMATA"):
		return newFakeRows([]string{"SCHEMA_NAME", "is_default"}, [][]sqldriver.Value{{"shop", int64(1)}, {"information_schema", int64(0)}}), nil
	case strings.Contains(q, "information_schema.TABLES"):
		return newFakeRows([]string{"TABLE_TYPE", "TABLE_COMMENT", "TABLE_ROWS"}, [][]sqldriver.Value{{"BASE TABLE", "", int64(1)}}), nil
	case strings.Contains(q, "information_schema.COLUMNS"):
		return newFakeRows([]string{"COLUMN_NAME", "COLUMN_TYPE", "IS_NULLABLE", "COLUMN_DEFAULT", "COLUMN_KEY", "EXTRA", "COLUMN_COMMENT", "ORDINAL_POSITION"},
			[][]sqldriver.Value{{"id", "bigint", "NO", nil, "PRI", "", "", int64(1)}}), nil
	case strings.Contains(q, "information_schema.STATISTICS"), strings.Contains(q, "information_schema.KEY_COLUMN_USAGE"):
		return newFakeRows([]string{"x"}, nil), nil
	case strings.Contains(q, "SHOW CREATE TABLE"):
		return newFakeRows([]string{"Table", "Create Table"}, [][]sqldriver.Value{{"users", "CREATE TABLE `users` (`id` bigint NOT NULL PRIMARY KEY)"}}), nil
	case strings.Contains(q, "COUNT(*)"):
		return newFakeRows([]string{"cnt"}, [][]sqldriver.Value{{int64(1)}}), nil
	default:
		return newFakeRows([]string{"id"}, [][]sqldriver.Value{{int64(1)}}), nil
	}
}

type fakeMySQLTx struct{}

func (t *fakeMySQLTx) Commit() error   { return nil }
func (t *fakeMySQLTx) Rollback() error { return nil }

type fakeSQLRows struct {
	cols []string
	data [][]sqldriver.Value
	idx  int
}

func newFakeRows(cols []string, data [][]sqldriver.Value) *fakeSQLRows {
	return &fakeSQLRows{cols: cols, data: data}
}
func (r *fakeSQLRows) Columns() []string { return r.cols }
func (r *fakeSQLRows) Close() error      { return nil }
func (r *fakeSQLRows) Next(dest []sqldriver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

var fakeMySQLDriverSeq atomic.Int64

func TestMySQLSessionReadOnlyKillQueryAndDDL(t *testing.T) {
	state := &fakeMySQLState{connID: 4242}
	driverName := fmt.Sprintf("fake_mysql_test_driver_%d", fakeMySQLDriverSeq.Add(1))
	sql.Register(driverName, &fakeMySQLDriver{state: state})

	db, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("sql.Open fake mysql: %v", err)
	}
	killOpen := func() (*sql.DB, error) {
		return sql.Open(driverName, "")
	}

	ctx := context.Background()
	sess, err := newSession(ctx, model.DataSourceConfig{
		ID:       "my-ro",
		Name:     "MySQL RO",
		Engine:   model.EngineMySQL,
		Database: "shop",
		ReadOnly: true,
	}, db, "", "", "", killOpen)
	if err != nil {
		t.Fatalf("newSession read-only: %v", err)
	}
	defer sess.Close()

	if !state.readOnlySet {
		t.Fatal("expected SET SESSION TRANSACTION READ ONLY to be executed")
	}

	info, err := sess.TestConnection(ctx)
	if err != nil || info.Version != "8.4.3" || info.Database != "shop" || !info.ReadOnly {
		t.Fatalf("unexpected ServerInfo: %+v err=%v", info, err)
	}

	schemas, err := sess.IntrospectSchemas(ctx)
	if err != nil || len(schemas) != 2 || !schemas[0].IsDefault || schemas[0].Name != "shop" {
		t.Fatalf("unexpected schemas: %+v err=%v", schemas, err)
	}

	// R2-P2-3: IntrospectTables rejects NUL byte in schema name up front.
	if _, err := sess.IntrospectTables(ctx, "shop\x00evil"); err == nil {
		t.Fatal("expected IntrospectTables to reject schema containing NUL byte")
	}

	ddl, err := sess.TableDDL(ctx, "shop", "users")
	if err != nil || !strings.Contains(ddl, "CREATE TABLE `users`") || !strings.HasSuffix(ddl, ";") {
		t.Fatalf("unexpected DDL: %q err=%v", ddl, err)
	}

	if _, err := sess.ExecDMLBatch(ctx, []driver.ParameterizedStmt{{SQL: "DELETE FROM users"}}); err != driver.ErrReadOnly {
		t.Fatalf("expected ErrReadOnly, got %v", err)
	}

	// P0-2: Layer 1 blocks SET / START TRANSACTION READ WRITE / writes in read-only mode.
	for _, blocked := range []string{
		"SET SESSION TRANSACTION READ WRITE",
		"START TRANSACTION READ WRITE",
		"UPDATE users SET name = 'x' WHERE id = 1",
		"SELECT 1; DELETE FROM users",
	} {
		if _, err := sess.Query(ctx, blocked, driver.QueryOptions{}); !errors.Is(err, driver.ErrReadOnly) {
			t.Errorf("read-only MySQL Query(%q) err = %v, want ErrReadOnly", blocked, err)
		}
	}

	// P0-2: StartupSQL rejecting non-read-only SQL when ReadOnly=true.
	if _, err := newSession(ctx, model.DataSourceConfig{
		ID:         "my-ro-startup",
		Name:       "MySQL RO Startup",
		Engine:     model.EngineMySQL,
		Database:   "shop",
		ReadOnly:   true,
		StartupSQL: "SET SESSION TRANSACTION READ WRITE",
	}, db, "", "", "", killOpen); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for non-read-only StartupSQL, got %v", err)
	}

	// P2-1: ReadOnly QueryTablePage must set EditableTable == nil.
	pageRes, err := sess.QueryTablePage(ctx, driver.TablePageRequest{Schema: "shop", Table: "users", Limit: 10})
	if err != nil {
		t.Fatalf("ro QueryTablePage: %v", err)
	}
	if pageRes.EditableTable != nil {
		t.Fatalf("read-only MySQL QueryTablePage must set EditableTable == nil, got %+v", pageRes.EditableTable)
	}

	// P0-2: Reconnect re-enforces SET SESSION TRANSACTION READ ONLY and refreshes CONNECTION_ID().
	if err := sess.Cancel(ctx); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if state.killedQuery != "KILL QUERY 4242" {
		t.Fatalf("expected KILL QUERY 4242, got %q", state.killedQuery)
	}
	state.mu.Lock()
	state.connID = 9009
	beforeSets := state.readOnlySets
	state.mu.Unlock()
	if err := sess.Reconnect(ctx); err != nil {
		t.Fatalf("Reconnect: %v", err)
	}
	state.mu.Lock()
	afterSets := state.readOnlySets
	state.mu.Unlock()
	if afterSets <= beforeSets {
		t.Fatalf("expected Reconnect to re-apply SET SESSION TRANSACTION READ ONLY: %d -> %d", beforeSets, afterSets)
	}
	if err := sess.Cancel(ctx); err != nil {
		t.Fatalf("Cancel after reconnect: %v", err)
	}
	if state.killedQuery != "KILL QUERY 9009" {
		t.Fatalf("expected refreshed KILL QUERY 9009 after reconnect, got %q", state.killedQuery)
	}
}

func TestMySQLExpectsRowsWithCTE(t *testing.T) {
	if !mysqlExpectsRows("WITH c AS (SELECT 1) SELECT * FROM c") {
		t.Fatal("expected WITH ... SELECT to expect rows")
	}
	if mysqlExpectsRows("WITH c AS (SELECT id FROM users) DELETE FROM users WHERE id IN (SELECT id FROM c)") {
		t.Fatal("expected MySQL 8.0 WITH ... DELETE to route to Exec (expectsRows=false)")
	}
	if mysqlExpectsRows("WITH c AS (SELECT id FROM users) UPDATE users SET active = 0 WHERE id IN (SELECT id FROM c)") {
		t.Fatal("expected MySQL 8.0 WITH ... UPDATE to route to Exec (expectsRows=false)")
	}
}
