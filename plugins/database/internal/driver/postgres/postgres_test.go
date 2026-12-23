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

func TestBuildConnConfigOptions(t *testing.T) {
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
	roState        string
	setROExecCount int
	cancelCalled   bool
	closed         bool
	typeMap        *pgtype.Map
	queryFn        func(sql string) (pgRows, error)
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

	// Cancel invokes server-side CancelRequest.
	if err := sess.Cancel(ctx); err != nil || !mc.cancelCalled {
		t.Fatalf("Cancel failed: called=%v err=%v", mc.cancelCalled, err)
	}
	if err := sess.Close(); err != nil || !mc.closed {
		t.Fatalf("Close failed: closed=%v err=%v", mc.closed, err)
	}
}
