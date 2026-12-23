package postgres

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

func TestBuildConnConfigOptionsAndEnvIsolation(t *testing.T) {
	// P1-3: Ambient PG* environment variables must NEVER override explicit DataSourceConfig.
	t.Setenv("PGHOST", "evil.env.host")
	t.Setenv("PGPORT", "6543")
	t.Setenv("PGDATABASE", "env_db")
	t.Setenv("PGUSER", "env_user")
	t.Setenv("PGPASSWORD", "env_secret")
	t.Setenv("PGOPTIONS", "-c default_transaction_read_only=off")
	t.Setenv("PGSSLMODE", "disable")

	dialCalled := false
	customDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCalled = true
		return nil, errors.New("mock dial")
	}

	cc, err := BuildConnConfig(driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:       "pg-1",
			Name:     "PG Prod",
			Engine:   model.EnginePostgres,
			Host:     "pg.internal",
			Port:     5433,
			Database: "orders",
			Username: "analyst",
			ReadOnly: true,
			SSL:      model.SSLConfig{Mode: model.SSLModePrefer},
		},
		Credentials: model.Credentials{Password: "runtime-only-pw"},
		DialContext: customDial,
	})
	if err != nil {
		t.Fatalf("BuildConnConfig: %v", err)
	}
	if cc.Host != "pg.internal" || cc.Port != 5433 || cc.Database != "orders" || cc.User != "analyst" || cc.Password != "runtime-only-pw" {
		t.Fatalf("unexpected conn config fields: %+v", cc)
	}
	if cc.RuntimeParams["default_transaction_read_only"] != "on" {
		t.Fatalf("expected default_transaction_read_only=on, got %+v", cc.RuntimeParams)
	}
	if _, leaked := cc.RuntimeParams["options"]; leaked {
		t.Fatalf("PGOPTIONS leaked into RuntimeParams: %+v", cc.RuntimeParams)
	}
	if cc.TLSConfig == nil || len(cc.Fallbacks) != 1 || cc.Fallbacks[0].TLSConfig != nil {
		t.Fatalf("expected prefer mode TLS + plaintext fallback, got tls=%v fallbacks=%+v", cc.TLSConfig, cc.Fallbacks)
	}
	if cc.DialFunc == nil {
		t.Fatal("expected custom DialFunc to be wired")
	}
	_, _ = cc.DialFunc(context.Background(), "tcp", "pg.internal:5433")
	if !dialCalled {
		t.Fatal("expected custom DialFunc to invoke provided dialer")
	}

	// Non-prefer mode must have Fallbacks == nil.
	ccDisable, err := BuildConnConfig(driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID:       "pg-2",
			Name:     "PG Plain",
			Engine:   model.EnginePostgres,
			Host:     "pg2.internal",
			Port:     5432,
			Database: "app",
			Username: "dev",
			SSL:      model.SSLConfig{Mode: model.SSLModeDisable},
		},
	})
	if err != nil {
		t.Fatalf("BuildConnConfig disable: %v", err)
	}
	if ccDisable.Fallbacks != nil || ccDisable.Password != "" {
		t.Fatalf("expected nil Fallbacks and empty password, got fallbacks=%v pw=%q", ccDisable.Fallbacks, ccDisable.Password)
	}
}

func TestSynthesizeTableDDL(t *testing.T) {
	info := &model.TableInfo{
		Schema:  "public",
		Name:    "order_items",
		Kind:    model.TableKindTable,
		Comment: "Line items for customer orders",
		Columns: []model.ColumnInfo{
			{Name: "order_id", DataType: "bigint", Nullable: false, PrimaryKey: true},
			{Name: "line_no", DataType: "integer", Nullable: false, PrimaryKey: true},
			{Name: "sku", DataType: "text", Nullable: false, Comment: "Product SKU"},
			{Name: "qty", DataType: "integer", Nullable: false, HasDefault: true, DefaultExpr: "1"},
		},
		ForeignKeys: []model.ForeignKeyInfo{
			{
				Name:       "fk_order_items_order",
				Columns:    []string{"order_id"},
				RefSchema:  "public",
				RefTable:   "orders",
				RefColumns: []string{"id"},
				OnUpdate:   "NO ACTION",
				OnDelete:   "CASCADE",
			},
		},
	}

	ddl := SynthesizeTableDDL(info, []string{
		`CREATE INDEX idx_order_items_sku ON public.order_items USING btree (sku)`,
	})

	for _, want := range []string{
		`CREATE TABLE "public"."order_items"`,
		`"order_id" bigint NOT NULL`,
		`"qty" integer NOT NULL DEFAULT 1`,
		`PRIMARY KEY ("order_id", "line_no")`,
		`CONSTRAINT "fk_order_items_order" FOREIGN KEY ("order_id") REFERENCES "public"."orders" ("id") ON DELETE CASCADE`,
		`COMMENT ON TABLE "public"."order_items" IS 'Line items for customer orders';`,
		`COMMENT ON COLUMN "public"."order_items"."sku" IS 'Product SKU';`,
		`CREATE INDEX idx_order_items_sku ON public.order_items USING btree (sku);`,
	} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL missing %q:\n%s", want, ddl)
		}
	}
}

func TestParseExplainJSON(t *testing.T) {
	sample := `[{
		"Plan": {
			"Node Type": "Nested Loop",
			"Startup Cost": 0.42,
			"Total Cost": 25.10,
			"Plan Rows": 10,
			"Plans": [
				{
					"Node Type": "Index Scan",
					"Relation Name": "users",
					"Index Name": "users_pkey",
					"Startup Cost": 0.15,
					"Total Cost": 8.17,
					"Plan Rows": 1,
					"Filter": "(active = true)"
				}
			]
		}
	}]`
	plan, err := ParseExplainJSON(sample)
	if err != nil {
		t.Fatalf("ParseExplainJSON: %v", err)
	}
	if plan.Engine != model.EnginePostgres || plan.Format != "json" || len(plan.Nodes) != 2 {
		t.Fatalf("unexpected explain plan: %+v", plan)
	}
	if plan.Nodes[0].Operation != "Nested Loop" || plan.Nodes[1].Parent != plan.Nodes[0].ID || !strings.Contains(plan.Nodes[1].Detail, "users_pkey") {
		t.Fatalf("unexpected explain nodes: %+v", plan.Nodes)
	}
}

// --- Mock pgConn tests for read-only verification, CancelRequest, and Query scanning ---

type fakeRow struct {
	vals []any
	err  error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = r.vals[i].(string)
		case *int64:
			*d = r.vals[i].(int64)
		}
	}
	return nil
}

type fakeRows struct {
	fds  []pgconn.FieldDescription
	data [][]any
	idx  int
	tag  pgconn.CommandTag
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return nil }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return r.tag }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return r.fds }
func (r *fakeRows) Next() bool {
	if r.idx < len(r.data) {
		r.idx++
		return true
	}
	return false
}
func (r *fakeRows) Scan(dest ...any) error {
	row := r.data[r.idx-1]
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = row[i].(string)
		case *bool:
			*d = row[i].(bool)
		}
	}
	return nil
}
func (r *fakeRows) Values() ([]any, error) {
	return r.data[r.idx-1], nil
}

type fakePGConn struct {
	roState         string
	setROExecCount  int
	cancelCalled    bool
	onCancelRequest func()
	closed          bool
	typeMap         *pgtype.Map
	queryFn         func(sql string) (pgRows, error)
}

func (c *fakePGConn) Query(_ context.Context, sql string, _ ...any) (pgRows, error) {
	if c.queryFn != nil {
		return c.queryFn(sql)
	}
	return &fakeRows{}, nil
}

func (c *fakePGConn) QueryRow(_ context.Context, sql string, _ ...any) pgRow {
	if strings.Contains(sql, "SHOW transaction_read_only") {
		return fakeRow{vals: []any{c.roState}}
	}
	return fakeRow{vals: []any{"PostgreSQL 16.4", "appdb", c.roState}}
}

func (c *fakePGConn) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY") {
		c.setROExecCount++
		c.roState = "on"
	}
	return pgconn.NewCommandTag("OK 1"), nil
}

func (c *fakePGConn) BeginTx(_ context.Context, _ pgx.TxOptions) (pgTx, error) {
	return nil, errors.New("mock begin not needed")
}

func (c *fakePGConn) CancelRequest(_ context.Context) error {
	c.cancelCalled = true
	if c.onCancelRequest != nil {
		c.onCancelRequest()
	}
	return nil
}

func (c *fakePGConn) TypeMap() *pgtype.Map {
	return c.typeMap
}

func (c *fakePGConn) Close(_ context.Context) error {
	c.closed = true
	return nil
}

func TestSessionReadOnlyVerificationCancelAndQueryScanning(t *testing.T) {
	ctx := context.Background()

	// 1. When SHOW transaction_read_only initially returns "off", session enforces SET SESSION ... READ ONLY.
	mc := &fakePGConn{
		roState: "off",
		typeMap: pgtype.NewMap(),
		queryFn: func(sql string) (pgRows, error) {
			return &fakeRows{
				fds: []pgconn.FieldDescription{
					{Name: "id", DataTypeOID: pgtype.Int4OID},
					{Name: "bio", DataTypeOID: pgtype.TextOID},
				},
				data: [][]any{
					{int32(1), strings.Repeat("x", 100)},
					{int32(2), "second"},
					{int32(3), "third-triggers-hasmore"},
				},
				tag: pgconn.NewCommandTag("SELECT 3"),
			}, nil
		},
	}

	sess, err := newSession(ctx, model.DataSourceConfig{
		ID:       "pg-ro",
		Name:     "PG RO",
		Engine:   model.EnginePostgres,
		ReadOnly: true,
	}, mc)
	if err != nil {
		t.Fatalf("newSession read-only: %v", err)
	}
	if mc.setROExecCount != 1 {
		t.Fatalf("expected SET SESSION READ ONLY fallback, count=%d", mc.setROExecCount)
	}

	// Query enforces limit + cell truncation + pg_type OID resolution.
	res, err := sess.Query(ctx, "SELECT id, bio FROM users", driver.QueryOptions{PageSize: 2, MaxCellBytes: 16})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(res.Columns) != 2 || res.Columns[0].DataType != "int4" || res.Columns[1].DataType != "text" {
		t.Fatalf("unexpected pg_type column metadata: %+v", res.Columns)
	}
	if len(res.Rows) != 2 || !res.HasMore {
		t.Fatalf("expected 2 rows + HasMore=true, got len=%d hasMore=%v", len(res.Rows), res.HasMore)
	}
	if !res.Rows[0][1].Truncated || res.Rows[0][1].OriginalBytes != 100 {
		t.Fatalf("expected truncated cell, got %+v", res.Rows[0][1])
	}

	// ReadOnly blocks ExecDMLBatch.
	if _, err := sess.ExecDMLBatch(ctx, []driver.ParameterizedStmt{{SQL: "DELETE FROM users"}}); err != driver.ErrReadOnly {
		t.Fatalf("expected ErrReadOnly, got %v", err)
	}

	// P0-3: ReadOnly blocks non-read-only & privilege-escalation statements in Query via Layer 1.
	for _, blocked := range []string{
		"SET default_transaction_read_only = off",
		"RESET default_transaction_read_only",
		"BEGIN READ WRITE",
		"START TRANSACTION READ WRITE",
		"SELECT set_config('default_transaction_read_only', 'off', false)",
		"WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d",
		"EXPLAIN (ANALYZE) DELETE FROM users",
	} {
		if _, err := sess.Query(ctx, blocked, driver.QueryOptions{}); !errors.Is(err, driver.ErrReadOnly) {
			t.Errorf("read-only PG Query(%q) err = %v, want ErrReadOnly", blocked, err)
		}
	}

	// P0-3: StartupSQL rejecting non-read-only SQL when ReadOnly=true.
	if _, err := newSession(ctx, model.DataSourceConfig{
		ID:         "pg-ro-startup",
		Name:       "PG RO Startup",
		Engine:     model.EnginePostgres,
		ReadOnly:   true,
		StartupSQL: "SET default_transaction_read_only = off",
	}, &fakePGConn{roState: "on", typeMap: pgtype.NewMap()}); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for non-read-only StartupSQL, got %v", err)
	}

	// R2-P2-3: IntrospectTables rejects NUL byte in schema up front.
	if _, err := sess.IntrospectTables(ctx, "pub\x00lic"); err == nil {
		t.Fatal("expected IntrospectTables to reject schema containing NUL byte")
	}

	// R2-P2-3: Cancel sends server-side CancelRequest BEFORE cancelling local active contexts.
	order := []string{}
	localCtx, done := sess.withCancel(ctx)
	defer done()
	mc.onCancelRequest = func() {
		if localCtx.Err() != nil {
			t.Error("local context was cancelled before CancelRequest completed")
		}
		order = append(order, "cancel_request")
	}
	if err := sess.Cancel(ctx); err != nil || !mc.cancelCalled {
		t.Fatalf("Cancel failed: called=%v err=%v", mc.cancelCalled, err)
	}
	if localCtx.Err() == nil {
		t.Fatal("expected local context to be cancelled after CancelRequest")
	}
	if len(order) != 1 || order[0] != "cancel_request" {
		t.Fatalf("unexpected cancel order: %v", order)
	}

	if err := sess.Close(); err != nil || !mc.closed {
		t.Fatalf("Close failed: closed=%v err=%v", mc.closed, err)
	}
	mc.cancelCalled = false
	mc.onCancelRequest = nil
	if err := sess.Cancel(ctx); err != nil || mc.cancelCalled {
		t.Fatalf("Cancel after Close should be no-op: called=%v err=%v", mc.cancelCalled, err)
	}
}

func TestPGQueryTablePageRelkindCtidAndReadOnlyEditableNil(t *testing.T) {
	ctx := context.Background()

	makeMock := func(relkind string) *fakePGConnWithRelkind {
		return &fakePGConnWithRelkind{
			relkind: relkind,
			typeMap: pgtype.NewMap(),
		}
	}

	// P2-2: Keyless partitioned table ('p') must NOT use ctid fallback.
	partSess, err := newSession(ctx, model.DataSourceConfig{ID: "pg-p", Name: "PG", Engine: model.EnginePostgres}, makeMock("p"))
	if err != nil {
		t.Fatalf("newSession partitioned: %v", err)
	}
	partRes, err := partSess.QueryTablePage(ctx, driver.TablePageRequest{Schema: "public", Table: "events", Limit: 10})
	if err != nil {
		t.Fatalf("QueryTablePage(partitioned): %v", err)
	}
	if partRes.EditableTable != nil {
		t.Fatalf("partitioned keyless table must not enable ctid editing, got %+v", partRes.EditableTable)
	}

	// P2-2: Keyless ordinary heap table ('r') DOES enable ctid fallback when writable.
	heapSess, err := newSession(ctx, model.DataSourceConfig{ID: "pg-r", Name: "PG", Engine: model.EnginePostgres}, makeMock("r"))
	if err != nil {
		t.Fatalf("newSession heap: %v", err)
	}
	heapRes, err := heapSess.QueryTablePage(ctx, driver.TablePageRequest{Schema: "public", Table: "notes", Limit: 10})
	if err != nil {
		t.Fatalf("QueryTablePage(heap): %v", err)
	}
	if heapRes.EditableTable == nil || !heapRes.EditableTable.UseRowID || heapRes.EditableTable.KeyColumns[0] != "ctid" {
		t.Fatalf("expected ctid editable metadata for heap table, got %+v", heapRes.EditableTable)
	}

	// P2-1: ReadOnly session always sets EditableTable == nil even on ordinary heap table.
	roMock := makeMock("r")
	roMock.roState = "on"
	roSess, err := newSession(ctx, model.DataSourceConfig{ID: "pg-ro2", Name: "PG RO", Engine: model.EnginePostgres, ReadOnly: true}, roMock)
	if err != nil {
		t.Fatalf("newSession ro heap: %v", err)
	}
	roRes, err := roSess.QueryTablePage(ctx, driver.TablePageRequest{Schema: "public", Table: "notes", Limit: 10})
	if err != nil {
		t.Fatalf("QueryTablePage(ro heap): %v", err)
	}
	if roRes.EditableTable != nil {
		t.Fatalf("read-only QueryTablePage must set EditableTable == nil, got %+v", roRes.EditableTable)
	}
}

type fakePGConnWithRelkind struct {
	relkind string
	roState string
	typeMap *pgtype.Map
}

func (c *fakePGConnWithRelkind) Query(_ context.Context, sql string, _ ...any) (pgRows, error) {
	if strings.Contains(sql, "format_type") {
		return &fakePGColRows{
			cols: []model.ColumnInfo{{Name: "body", DataType: "text", Nullable: true, Ordinal: 1}},
		}, nil
	}
	if strings.Contains(sql, "pg_index") || strings.Contains(sql, "pg_constraint") {
		return &fakeRows{}, nil
	}
	return &fakeRows{
		fds:  []pgconn.FieldDescription{{Name: "body", DataTypeOID: pgtype.TextOID}},
		data: [][]any{{"hello"}},
		tag:  pgconn.NewCommandTag("SELECT 1"),
	}, nil
}

func (c *fakePGConnWithRelkind) QueryRow(_ context.Context, sql string, _ ...any) pgRow {
	if strings.Contains(sql, "SHOW transaction_read_only") {
		return fakeRow{vals: []any{c.roState}}
	}
	if strings.Contains(sql, "COUNT(*)") {
		return fakeRow{vals: []any{int64(1)}}
	}
	return fakeRow{vals: []any{c.relkind, "", int64(1)}}
}

func (c *fakePGConnWithRelkind) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK 1"), nil
}
func (c *fakePGConnWithRelkind) BeginTx(_ context.Context, _ pgx.TxOptions) (pgTx, error) {
	return nil, errors.New("unused")
}
func (c *fakePGConnWithRelkind) CancelRequest(_ context.Context) error { return nil }
func (c *fakePGConnWithRelkind) TypeMap() *pgtype.Map                  { return c.typeMap }
func (c *fakePGConnWithRelkind) Close(_ context.Context) error         { return nil }

type fakePGColRows struct {
	cols []model.ColumnInfo
	idx  int
}

func (r *fakePGColRows) Close()                                       {}
func (r *fakePGColRows) Err() error                                   { return nil }
func (r *fakePGColRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *fakePGColRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakePGColRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakePGColRows) Next() bool {
	if r.idx < len(r.cols) {
		r.idx++
		return true
	}
	return false
}
func (r *fakePGColRows) Scan(dest ...any) error {
	col := r.cols[r.idx-1]
	*(dest[0].(*string)) = col.Name
	*(dest[1].(*string)) = col.DataType
	*(dest[2].(*bool)) = col.Nullable
	*(dest[3].(*string)) = col.DefaultExpr
	*(dest[4].(*bool)) = col.HasDefault
	*(dest[5].(*bool)) = col.PrimaryKey
	*(dest[6].(*bool)) = col.AutoIncrement
	*(dest[7].(*string)) = col.Comment
	*(dest[8].(*int)) = col.Ordinal
	return nil
}
