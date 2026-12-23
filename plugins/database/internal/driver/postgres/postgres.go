package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/sqlengine"
)

// Driver implements driver.Driver for PostgreSQL using pure-Go github.com/jackc/pgx/v5.
type Driver struct{}

// NewDriver creates a PostgreSQL Driver.
func NewDriver() *Driver { return &Driver{} }

// Engine returns model.EnginePostgres.
func (d *Driver) Engine() model.Engine { return model.EnginePostgres }

// BuildConnConfig constructs a pgx.ConnConfig isolated from ambient PG* environment variables
// and honoring custom SSH dialers, TLS/mTLS, ephemeral runtime passwords, and server-side read-only.
func BuildConnConfig(opts driver.ConnectOptions) (*pgx.ConnConfig, error) {
	cfg := opts.Config
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	// Pass an explicit base DSN so pgx does not inherit ambient PGHOST/PGPORT/PGDATABASE/PGUSER/PGSSLMODE/PGPASSFILE.
	cc, err := pgx.ParseConfig("host=127.0.0.1 port=5432 dbname=postgres user=postgres sslmode=disable")
	if err != nil {
		return nil, fmt.Errorf("init pgx config: %w", err)
	}
	cc.Host = cfg.Host
	cc.Port = uint16(cfg.Port)
	cc.Database = cfg.Database
	cc.User = cfg.Username
	cc.Password = opts.Credentials.Password
	cc.ConnectTimeout = time.Duration(cfg.QueryTimeoutSec) * time.Second
	// Explicitly clear any environment-derived fallbacks and runtime parameters (e.g. PGOPTIONS).
	cc.Fallbacks = nil
	cc.RuntimeParams = map[string]string{
		"application_name": "NativeIDEA Database",
	}

	if opts.DialContext != nil {
		cc.DialFunc = pgconn.DialFunc(opts.DialContext)
	}

	tlsCfg, err := driver.BuildTLSConfig(cfg.SSL, cfg.Host)
	if err != nil {
		return nil, fmt.Errorf("build postgres tls config: %w", err)
	}
	cc.TLSConfig = tlsCfg
	if strings.EqualFold(strings.TrimSpace(cfg.SSL.Mode), model.SSLModePrefer) && tlsCfg != nil {
		cc.Fallbacks = []*pgconn.FallbackConfig{
			{
				Host:      cc.Host,
				Port:      cc.Port,
				TLSConfig: nil,
			},
		}
	}

	if cfg.ReadOnly {
		cc.RuntimeParams["default_transaction_read_only"] = "on"
	}
	return cc, nil
}

// Open connects to PostgreSQL, verifies 3-layer read-only when configured, and runs StartupSQL.
func (d *Driver) Open(ctx context.Context, opts driver.ConnectOptions) (driver.Session, error) {
	cc, err := BuildConnConfig(opts)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	return newSession(ctx, opts.Config, &pgxConnAdapter{conn: conn})
}

// pgRows abstracts pgx.Rows for clean unit testing without a live PostgreSQL server.
type pgRows interface {
	Close()
	Err() error
	CommandTag() pgconn.CommandTag
	FieldDescriptions() []pgconn.FieldDescription
	Next() bool
	Scan(dest ...any) error
	Values() ([]any, error)
}

type pgRow interface {
	Scan(dest ...any) error
}

type pgTx interface {
	Query(ctx context.Context, sql string, args ...any) (pgRows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgRow
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

type pgConn interface {
	Query(ctx context.Context, sql string, args ...any) (pgRows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgRow
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgTx, error)
	CancelRequest(ctx context.Context) error
	TypeMap() *pgtype.Map
	Close(ctx context.Context) error
}

type pgxConnAdapter struct {
	conn *pgx.Conn
}

func (a *pgxConnAdapter) Query(ctx context.Context, sql string, args ...any) (pgRows, error) {
	return a.conn.Query(ctx, sql, args...)
}
func (a *pgxConnAdapter) QueryRow(ctx context.Context, sql string, args ...any) pgRow {
	return a.conn.QueryRow(ctx, sql, args...)
}
func (a *pgxConnAdapter) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return a.conn.Exec(ctx, sql, args...)
}
func (a *pgxConnAdapter) BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgTx, error) {
	tx, err := a.conn.BeginTx(ctx, txOptions)
	if err != nil {
		return nil, err
	}
	return &pgxTxAdapter{tx: tx}, nil
}
func (a *pgxConnAdapter) CancelRequest(ctx context.Context) error {
	return a.conn.PgConn().CancelRequest(ctx)
}
func (a *pgxConnAdapter) TypeMap() *pgtype.Map {
	return a.conn.TypeMap()
}
func (a *pgxConnAdapter) Close(ctx context.Context) error {
	return a.conn.Close(ctx)
}

type pgxTxAdapter struct {
	tx pgx.Tx
}

func (t *pgxTxAdapter) Query(ctx context.Context, sql string, args ...any) (pgRows, error) {
	return t.tx.Query(ctx, sql, args...)
}
func (t *pgxTxAdapter) QueryRow(ctx context.Context, sql string, args ...any) pgRow {
	return t.tx.QueryRow(ctx, sql, args...)
}
func (t *pgxTxAdapter) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.tx.Exec(ctx, sql, args...)
}
func (t *pgxTxAdapter) Commit(ctx context.Context) error   { return t.tx.Commit(ctx) }
func (t *pgxTxAdapter) Rollback(ctx context.Context) error { return t.tx.Rollback(ctx) }

// Session implements driver.Session for PostgreSQL.
type Session struct {
	cfg  model.DataSourceConfig
	conn pgConn

	opMu sync.Mutex // serializes single-connection pgx operations
	tx   pgTx
	inTx atomic.Bool

	cancelSeq     atomic.Uint64
	cancelMu      sync.Mutex
	activeCancels map[uint64]context.CancelFunc
	closed        bool
}

func newSession(ctx context.Context, cfg model.DataSourceConfig, conn pgConn) (*Session, error) {
	cfg.ApplyDefaults()
	s := &Session{
		cfg:           cfg,
		conn:          conn,
		activeCancels: make(map[uint64]context.CancelFunc),
	}

	if cfg.ReadOnly {
		if err := s.verifyReadOnly(ctx, true); err != nil {
			_ = conn.Close(ctx)
			return nil, err
		}
	}

	if stmt := strings.TrimSpace(cfg.StartupSQL); stmt != "" {
		if cfg.ReadOnly {
			cls := sqlengine.Classify(stmt, model.EnginePostgres)
			if !cls.IsReadOnly {
				_ = conn.Close(ctx)
				return nil, fmt.Errorf("%w: startup sql is not read-only (%s)", driver.ErrReadOnly, cls.PrimaryVerb)
			}
		}
		if _, err := conn.Exec(ctx, stmt); err != nil {
			_ = conn.Close(ctx)
			return nil, fmt.Errorf("execute startup sql: %w", err)
		}
		if cfg.ReadOnly {
			if err := s.verifyReadOnly(ctx, false); err != nil {
				_ = conn.Close(ctx)
				return nil, fmt.Errorf("post-startup read-only verification failed: %w", err)
			}
		}
	}

	return s, nil
}

func (s *Session) verifyReadOnly(ctx context.Context, allowSet bool) error {
	var state string
	if err := s.conn.QueryRow(ctx, "SHOW transaction_read_only").Scan(&state); err != nil {
		return fmt.Errorf("verify postgres read-only state: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(state), "on") {
		if !allowSet {
			return fmt.Errorf("postgres read-only state was weakened (transaction_read_only=%q)", state)
		}
		if _, err := s.conn.Exec(ctx, "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY"); err != nil {
			return fmt.Errorf("set postgres session read-only: %w", err)
		}
		if err := s.conn.QueryRow(ctx, "SHOW transaction_read_only").Scan(&state); err != nil {
			return fmt.Errorf("re-verify postgres read-only state: %w", err)
		}
		if !strings.EqualFold(strings.TrimSpace(state), "on") {
			return fmt.Errorf("postgres server did not enforce read-only mode (transaction_read_only=%q)", state)
		}
	}
	return nil
}

// Engine returns model.EnginePostgres.
func (s *Session) Engine() model.Engine { return model.EnginePostgres }

func (s *Session) withCancel(ctx context.Context) (context.Context, func()) {
	cctx, cancel := context.WithCancel(ctx)
	id := s.cancelSeq.Add(1)
	s.cancelMu.Lock()
	if s.closed {
		s.cancelMu.Unlock()
		cancel()
		return cctx, func() {}
	}
	s.activeCancels[id] = cancel
	s.cancelMu.Unlock()
	return cctx, func() {
		s.cancelMu.Lock()
		delete(s.activeCancels, id)
		s.cancelMu.Unlock()
		cancel()
	}
}

func (s *Session) queryLocked(ctx context.Context, sql string, args ...any) (pgRows, error) {
	if s.tx != nil {
		return s.tx.Query(ctx, sql, args...)
	}
	return s.conn.Query(ctx, sql, args...)
}

func (s *Session) queryRowLocked(ctx context.Context, sql string, args ...any) pgRow {
	if s.tx != nil {
		return s.tx.QueryRow(ctx, sql, args...)
	}
	return s.conn.QueryRow(ctx, sql, args...)
}

// TestConnection verifies PostgreSQL connectivity and retrieves server version and read-only status.
func (s *Session) TestConnection(ctx context.Context) (*driver.ServerInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	var version, dbName, ro string
	err := s.queryRowLocked(ctx, `SELECT version(), current_database(), current_setting('transaction_read_only')`).Scan(&version, &dbName, &ro)
	if err != nil {
		return nil, fmt.Errorf("postgres test connection: %w", err)
	}
	return &driver.ServerInfo{
		Engine:   model.EnginePostgres,
		Version:  version,
		Database: dbName,
		ReadOnly: s.cfg.ReadOnly || strings.EqualFold(strings.TrimSpace(ro), "on"),
	}, nil
}

// SQL queries used for PostgreSQL introspection (exported constants for inspection/testing).
const (
	SQLIntrospectSchemas = `
SELECT nspname, (nspname = current_schema()) AS is_default
FROM pg_catalog.pg_namespace
WHERE nspname NOT LIKE 'pg_toast%'
  AND nspname NOT LIKE 'pg_temp_%'
ORDER BY is_default DESC, nspname ASC`

	SQLIntrospectTables = `
SELECT c.relname,
       c.relkind::text,
       COALESCE(d.description, ''),
       GREATEST(c.reltuples::bigint, 0)
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_catalog.pg_description d ON d.objoid = c.oid AND d.objsubid = 0
WHERE n.nspname = $1
  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
ORDER BY c.relname ASC`

	SQLIntrospectColumns = `
SELECT a.attname,
       pg_catalog.format_type(a.atttypid, a.atttypmod) AS data_type,
       NOT a.attnotnull AS is_nullable,
       COALESCE(pg_catalog.pg_get_expr(ad.adbin, ad.adrelid), '') AS default_expr,
       (ad.adbin IS NOT NULL) AS has_default,
       COALESCE(pk.is_pk, false) AS is_pk,
       (a.attidentity IN ('a', 'd') OR COALESCE(pg_catalog.pg_get_expr(ad.adbin, ad.adrelid), '') LIKE 'nextval(%') AS is_autoinc,
       COALESCE(d.description, '') AS comment,
       a.attnum
FROM pg_catalog.pg_attribute a
JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
LEFT JOIN pg_catalog.pg_description d ON d.objoid = a.attrelid AND d.objsubid = a.attnum
LEFT JOIN (
    SELECT i.indrelid, unnest(i.indkey) AS attnum, true AS is_pk
    FROM pg_catalog.pg_index i
    WHERE i.indisprimary
) pk ON pk.indrelid = a.attrelid AND pk.attnum = a.attnum
WHERE n.nspname = $1
  AND c.relname = $2
  AND a.attnum > 0
  AND NOT a.attisdropped
ORDER BY a.attnum ASC`

	SQLIntrospectIndexes = `
SELECT ic.relname AS index_name,
       i.indisunique,
       i.indisprimary,
       am.amname,
       ARRAY(
           SELECT a.attname
           FROM unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
           JOIN pg_catalog.pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum
           ORDER BY k.ord
       ) AS columns
FROM pg_catalog.pg_index i
JOIN pg_catalog.pg_class t ON t.oid = i.indrelid
JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
JOIN pg_catalog.pg_class ic ON ic.oid = i.indexrelid
JOIN pg_catalog.pg_am am ON am.oid = ic.relam
WHERE n.nspname = $1
  AND t.relname = $2
ORDER BY i.indisprimary DESC, ic.relname ASC`

	SQLIntrospectForeignKeys = `
SELECT con.conname,
       ARRAY(
           SELECT a.attname
           FROM unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)
           JOIN pg_catalog.pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
           ORDER BY k.ord
       ) AS columns,
       rn.nspname AS ref_schema,
       rc.relname AS ref_table,
       ARRAY(
           SELECT a.attname
           FROM unnest(con.confkey) WITH ORDINALITY AS k(attnum, ord)
           JOIN pg_catalog.pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = k.attnum
           ORDER BY k.ord
       ) AS ref_columns,
       con.confupdtype::text,
       con.confdeltype::text
FROM pg_catalog.pg_constraint con
JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
JOIN pg_catalog.pg_class rc ON rc.oid = con.confrelid
JOIN pg_catalog.pg_namespace rn ON rn.oid = rc.relnamespace
WHERE con.contype = 'f'
  AND n.nspname = $1
  AND c.relname = $2
ORDER BY con.conname ASC`
)

// IntrospectSchemas lists non-temporary PostgreSQL schemas.
func (s *Session) IntrospectSchemas(ctx context.Context) ([]model.SchemaInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	rows, err := s.queryLocked(ctx, SQLIntrospectSchemas)
	if err != nil {
		return nil, fmt.Errorf("postgres introspect schemas: %w", err)
	}
	defer rows.Close()

	var schemas []model.SchemaInfo
	for rows.Next() {
		var name string
		var isDefault bool
		if err := rows.Scan(&name, &isDefault); err != nil {
			return nil, err
		}
		schemas = append(schemas, model.SchemaInfo{Name: name, IsDefault: isDefault})
	}
	return schemas, rows.Err()
}

// IntrospectTables lists tables, views, and materialized views in schema.
func (s *Session) IntrospectTables(ctx context.Context, schema string) ([]model.TableInfo, error) {
	if strings.ContainsRune(schema, '\x00') {
		return nil, errors.New("schema identifier must not contain null byte")
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()

	schema = normalizePGSchema(schema)
	rows, err := s.queryLocked(ctx, SQLIntrospectTables, schema)
	if err != nil {
		return nil, fmt.Errorf("postgres introspect tables: %w", err)
	}
	defer rows.Close()

	var tables []model.TableInfo
	for rows.Next() {
		var name, relkind, comment string
		var rowEst int64
		if err := rows.Scan(&name, &relkind, &comment, &rowEst); err != nil {
			return nil, err
		}
		kind := model.TableKindTable
		switch relkind {
		case "v":
			kind = model.TableKindView
		case "m":
			kind = model.TableKindMaterializedView
		}
		tables = append(tables, model.TableInfo{
			Schema:      schema,
			Name:        name,
			Kind:        kind,
			Comment:     comment,
			RowEstimate: rowEst,
		})
	}
	return tables, rows.Err()
}

// IntrospectTableDetails loads columns, indexes, and foreign keys for schema.table.
func (s *Session) IntrospectTableDetails(ctx context.Context, schema, table string) (*model.TableInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	info, _, err := s.introspectTableDetailsWithRelkindLocked(ctx, schema, table)
	return info, err
}

func (s *Session) introspectTableDetailsWithRelkindLocked(ctx context.Context, schema, table string) (*model.TableInfo, string, error) {
	schema = normalizePGSchema(schema)
	if err := model.ValidateIdent(table); err != nil {
		return nil, "", err
	}
	if strings.ContainsRune(schema, '\x00') {
		return nil, "", errors.New("schema identifier must not contain null byte")
	}

	var relkind, comment string
	var rowEst int64
	err := s.queryRowLocked(ctx, `
SELECT c.relkind::text, COALESCE(d.description, ''), GREATEST(c.reltuples::bigint, 0)
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_catalog.pg_description d ON d.objoid = c.oid AND d.objsubid = 0
WHERE n.nspname = $1 AND c.relname = $2`, schema, table).Scan(&relkind, &comment, &rowEst)
	if err != nil {
		return nil, "", fmt.Errorf("postgres table %s.%s not found: %w", schema, table, err)
	}

	kind := model.TableKindTable
	if relkind == "v" {
		kind = model.TableKindView
	} else if relkind == "m" {
		kind = model.TableKindMaterializedView
	}

	info := &model.TableInfo{
		Schema:        schema,
		Name:          table,
		Kind:          kind,
		Comment:       comment,
		RowEstimate:   rowEst,
		DetailsLoaded: true,
	}

	crows, err := s.queryLocked(ctx, SQLIntrospectColumns, schema, table)
	if err != nil {
		return nil, "", fmt.Errorf("postgres introspect columns: %w", err)
	}
	for crows.Next() {
		var col model.ColumnInfo
		if err := crows.Scan(
			&col.Name, &col.DataType, &col.Nullable,
			&col.DefaultExpr, &col.HasDefault,
			&col.PrimaryKey, &col.AutoIncrement,
			&col.Comment, &col.Ordinal,
		); err != nil {
			crows.Close()
			return nil, "", err
		}
		info.Columns = append(info.Columns, col)
	}
	if err := crows.Err(); err != nil {
		crows.Close()
		return nil, "", err
	}
	crows.Close()

	if kind == model.TableKindTable || kind == model.TableKindMaterializedView {
		irows, err := s.queryLocked(ctx, SQLIntrospectIndexes, schema, table)
		if err != nil {
			return nil, "", fmt.Errorf("postgres introspect indexes: %w", err)
		}
		for irows.Next() {
			var idx model.IndexInfo
			if err := irows.Scan(&idx.Name, &idx.Unique, &idx.Primary, &idx.Type, &idx.Columns); err != nil {
				irows.Close()
				return nil, "", err
			}
			info.Indexes = append(info.Indexes, idx)
		}
		if err := irows.Err(); err != nil {
			irows.Close()
			return nil, "", err
		}
		irows.Close()
	}

	if kind == model.TableKindTable {
		frows, err := s.queryLocked(ctx, SQLIntrospectForeignKeys, schema, table)
		if err != nil {
			return nil, "", fmt.Errorf("postgres introspect foreign keys: %w", err)
		}
		for frows.Next() {
			var fk model.ForeignKeyInfo
			var updCode, delCode string
			if err := frows.Scan(&fk.Name, &fk.Columns, &fk.RefSchema, &fk.RefTable, &fk.RefColumns, &updCode, &delCode); err != nil {
				frows.Close()
				return nil, "", err
			}
			fk.OnUpdate = decodePGFKAction(updCode)
			fk.OnDelete = decodePGFKAction(delCode)
			info.ForeignKeys = append(info.ForeignKeys, fk)
		}
		if err := frows.Err(); err != nil {
			frows.Close()
			return nil, "", err
		}
		frows.Close()
	}

	return info, relkind, nil
}

// TableDDL synthesizes CREATE TABLE DDL (with constraints and indexes) or returns view DDL.
func (s *Session) TableDDL(ctx context.Context, schema, table string) (string, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	info, _, err := s.introspectTableDetailsWithRelkindLocked(ctx, schema, table)
	if err != nil {
		return "", err
	}
	if info.Kind == model.TableKindView || info.Kind == model.TableKindMaterializedView {
		qTarget, err := model.EnginePostgres.SafeQuoteTable(info.Schema, info.Name)
		if err != nil {
			return "", err
		}
		var def string
		if err := s.queryRowLocked(ctx, `SELECT pg_catalog.pg_get_viewdef($1::regclass, true)`, qTarget).Scan(&def); err != nil {
			return "", fmt.Errorf("postgres view ddl: %w", err)
		}
		prefix := "CREATE VIEW"
		if info.Kind == model.TableKindMaterializedView {
			prefix = "CREATE MATERIALIZED VIEW"
		}
		return fmt.Sprintf("%s %s AS\n%s;", prefix, qTarget, strings.TrimRight(strings.TrimSpace(def), ";")), nil
	}

	var indexDefs []string
	rows, err := s.queryLocked(ctx, `
SELECT pg_catalog.pg_get_indexdef(i.indexrelid)
FROM pg_catalog.pg_index i
JOIN pg_catalog.pg_class t ON t.oid = i.indrelid
JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
WHERE n.nspname = $1 AND t.relname = $2 AND NOT i.indisprimary
ORDER BY i.indexrelid`, info.Schema, info.Name)
	if err == nil {
		for rows.Next() {
			var def string
			if scanErr := rows.Scan(&def); scanErr == nil && strings.TrimSpace(def) != "" {
				indexDefs = append(indexDefs, strings.TrimSpace(def))
			}
		}
		rows.Close()
	}

	return SynthesizeTableDDL(info, indexDefs), nil
}

// SynthesizeTableDDL builds a readable PostgreSQL CREATE TABLE statement from introspected metadata.
func SynthesizeTableDDL(info *model.TableInfo, indexDefs []string) string {
	var b strings.Builder
	qTable := model.EnginePostgres.QuoteTable(info.Schema, info.Name)
	b.WriteString("CREATE TABLE ")
	b.WriteString(qTable)
	b.WriteString(" (\n")

	var lines []string
	var pkCols []string
	for _, col := range info.Columns {
		var cl strings.Builder
		cl.WriteString("    ")
		cl.WriteString(model.EnginePostgres.QuoteIdent(col.Name))
		cl.WriteByte(' ')
		cl.WriteString(col.DataType)
		if !col.Nullable {
			cl.WriteString(" NOT NULL")
		}
		if col.HasDefault && strings.TrimSpace(col.DefaultExpr) != "" {
			cl.WriteString(" DEFAULT ")
			cl.WriteString(col.DefaultExpr)
		}
		lines = append(lines, cl.String())
		if col.PrimaryKey {
			pkCols = append(pkCols, model.EnginePostgres.QuoteIdent(col.Name))
		}
	}

	if len(pkCols) > 0 {
		lines = append(lines, fmt.Sprintf("    PRIMARY KEY (%s)", strings.Join(pkCols, ", ")))
	}

	for _, fk := range info.ForeignKeys {
		cols := make([]string, len(fk.Columns))
		for i, c := range fk.Columns {
			cols[i] = model.EnginePostgres.QuoteIdent(c)
		}
		refCols := make([]string, len(fk.RefColumns))
		for i, c := range fk.RefColumns {
			refCols[i] = model.EnginePostgres.QuoteIdent(c)
		}
		var fl strings.Builder
		fl.WriteString("    CONSTRAINT ")
		fl.WriteString(model.EnginePostgres.QuoteIdent(fk.Name))
		fl.WriteString(" FOREIGN KEY (")
		fl.WriteString(strings.Join(cols, ", "))
		fl.WriteString(") REFERENCES ")
		fl.WriteString(model.EnginePostgres.QuoteTable(fk.RefSchema, fk.RefTable))
		fl.WriteString(" (")
		fl.WriteString(strings.Join(refCols, ", "))
		fl.WriteByte(')')
		if fk.OnUpdate != "" && fk.OnUpdate != "NO ACTION" {
			fl.WriteString(" ON UPDATE ")
			fl.WriteString(fk.OnUpdate)
		}
		if fk.OnDelete != "" && fk.OnDelete != "NO ACTION" {
			fl.WriteString(" ON DELETE ")
			fl.WriteString(fk.OnDelete)
		}
		lines = append(lines, fl.String())
	}

	b.WriteString(strings.Join(lines, ",\n"))
	b.WriteString("\n);")

	if info.Comment != "" {
		b.WriteString(fmt.Sprintf("\n\nCOMMENT ON TABLE %s IS '%s';", qTable, strings.ReplaceAll(info.Comment, "'", "''")))
	}
	for _, col := range info.Columns {
		if col.Comment != "" {
			b.WriteString(fmt.Sprintf("\nCOMMENT ON COLUMN %s.%s IS '%s';",
				qTable, model.EnginePostgres.QuoteIdent(col.Name), strings.ReplaceAll(col.Comment, "'", "''")))
		}
	}
	for _, idx := range indexDefs {
		b.WriteString("\n\n")
		b.WriteString(idx)
		if !strings.HasSuffix(idx, ";") {
			b.WriteByte(';')
		}
	}
	return b.String()
}

// Query executes an ad-hoc SQL statement on PostgreSQL with Layer 1 read-only guard,
// pg_type metadata, and row/cell bounds.
func (s *Session) Query(ctx context.Context, sqlText string, opts driver.QueryOptions) (*model.QueryResult, error) {
	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		return nil, errors.New("empty sql statement")
	}
	if s.cfg.ReadOnly {
		cls := sqlengine.Classify(trimmed, model.EnginePostgres)
		if !cls.IsReadOnly {
			return nil, fmt.Errorf("%w: statement %q blocked in read-only mode", driver.ErrReadOnly, cls.PrimaryVerb)
		}
	}

	limit := driver.NormalizePageLimit(opts.PageSize)
	maxCell := driver.NormalizeMaxCellBytes(opts.MaxCellBytes)

	s.opMu.Lock()
	defer s.opMu.Unlock()

	cctx, done := s.withCancel(ctx)
	defer done()

	start := time.Now()
	rows, err := s.queryLocked(cctx, trimmed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res, err := s.scanPGRows(rows, limit, maxCell)
	if err != nil {
		return nil, err
	}
	res.ElapsedMs = time.Since(start).Milliseconds()
	res.PageOffset = opts.PageOffset
	res.Statement = trimmed
	return res, nil
}

// QueryTablePage executes a paginated table/view query with PK or heap-table ctid editable metadata.
func (s *Session) QueryTablePage(ctx context.Context, req driver.TablePageRequest) (*model.QueryResult, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	schema := normalizePGSchema(req.Schema)
	req.Schema = schema

	info, relkind, err := s.introspectTableDetailsWithRelkindLocked(ctx, schema, req.Table)
	if err != nil {
		return nil, err
	}

	allowedCols := make(map[string]bool, len(info.Columns)+1)
	var keyCols []string
	for _, col := range info.Columns {
		allowedCols[col.Name] = true
		if col.PrimaryKey {
			keyCols = append(keyCols, col.Name)
		}
	}

	var editable *model.EditableTableMeta
	selectCols := "*"
	if !s.cfg.ReadOnly && info.Kind == model.TableKindTable {
		if len(keyCols) > 0 {
			editable = &model.EditableTableMeta{
				Schema:     schema,
				Table:      req.Table,
				KeyColumns: keyCols,
			}
		} else if relkind == "r" {
			// Only ordinary heap tables ('r') support safe ctid row identification;
			// partitioned ('p') and foreign ('f') tables do not.
			editable = &model.EditableTableMeta{
				Schema:     schema,
				Table:      req.Table,
				KeyColumns: []string{"ctid"},
				UseRowID:   true,
			}
			allowedCols["ctid"] = true
			selectCols = `"ctid"::text AS "ctid", *`
		}
	}

	dataSQL, countSQL, limit, err := driver.BuildTablePageSQL(model.EnginePostgres, req, selectCols, allowedCols)
	if err != nil {
		return nil, err
	}

	cctx, done := s.withCancel(ctx)
	defer done()

	start := time.Now()
	rows, err := s.queryLocked(cctx, dataSQL)
	if err != nil {
		return nil, err
	}

	res, err := s.scanPGRows(rows, limit, driver.NormalizeMaxCellBytes(req.MaxCellBytes))
	rows.Close()
	if err != nil {
		return nil, err
	}

	colByName := make(map[string]model.ColumnInfo, len(info.Columns))
	for _, c := range info.Columns {
		colByName[c.Name] = c
	}
	canEdit := editable != nil && !s.cfg.ReadOnly
	for i := range res.Columns {
		name := res.Columns[i].Name
		if ci, ok := colByName[name]; ok {
			res.Columns[i].DataType = ci.DataType
			res.Columns[i].Nullable = ci.Nullable
			res.Columns[i].PrimaryKey = ci.PrimaryKey
			res.Columns[i].Editable = canEdit
		} else if editable != nil && editable.UseRowID && name == "ctid" {
			res.Columns[i].DataType = "tid"
			res.Columns[i].PrimaryKey = true
			res.Columns[i].Editable = false
		}
	}
	if editable != nil {
		editable.Columns = append([]model.ColumnMeta(nil), res.Columns...)
		res.EditableTable = editable
	}

	var total int64 = -1
	if err := s.queryRowLocked(cctx, countSQL).Scan(&total); err == nil {
		res.TotalRows = total
	}
	res.PageOffset = req.Offset
	res.ElapsedMs = time.Since(start).Milliseconds()
	res.Statement = dataSQL
	return res, nil
}

// Explain executes EXPLAIN (FORMAT JSON) and parses the plan tree.
func (s *Session) Explain(ctx context.Context, sqlText string) (*driver.ExplainPlan, error) {
	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		return nil, errors.New("empty sql statement")
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()

	cctx, done := s.withCancel(ctx)
	defer done()

	var raw string
	if err := s.queryRowLocked(cctx, "EXPLAIN (FORMAT JSON) "+trimmed).Scan(&raw); err != nil {
		return nil, err
	}
	return ParseExplainJSON(raw)
}

// ParseExplainJSON parses PostgreSQL EXPLAIN (FORMAT JSON) output into driver.ExplainPlan.
func ParseExplainJSON(raw string) (*driver.ExplainPlan, error) {
	plan := &driver.ExplainPlan{
		Engine: model.EnginePostgres,
		Format: "json",
		Raw:    raw,
	}

	var envelope []struct {
		Plan pgPlanNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return plan, fmt.Errorf("parse postgres explain json: %w", err)
	}
	nextID := 1
	for _, item := range envelope {
		flattenPGPlan(item.Plan, 0, &nextID, &plan.Nodes)
	}
	return plan, nil
}

type pgPlanNode struct {
	NodeType     string       `json:"Node Type"`
	RelationName string       `json:"Relation Name"`
	IndexName    string       `json:"Index Name"`
	StartupCost  float64      `json:"Startup Cost"`
	TotalCost    float64      `json:"Total Cost"`
	PlanRows     float64      `json:"Plan Rows"`
	Filter       string       `json:"Filter"`
	Plans        []pgPlanNode `json:"Plans"`
}

func flattenPGPlan(node pgPlanNode, parent int, nextID *int, out *[]driver.ExplainNode) {
	if node.NodeType == "" {
		return
	}
	id := *nextID
	*nextID++
	target := node.RelationName
	if node.IndexName != "" {
		if target != "" {
			target += " (" + node.IndexName + ")"
		} else {
			target = node.IndexName
		}
	}
	detail := node.NodeType
	if target != "" {
		detail += " on " + target
	}
	if node.Filter != "" {
		detail += " [Filter: " + node.Filter + "]"
	}
	*out = append(*out, driver.ExplainNode{
		ID:        id,
		Parent:    parent,
		Operation: node.NodeType,
		Target:    target,
		Detail:    detail,
		Cost:      fmt.Sprintf("%.2f..%.2f rows=%.0f", node.StartupCost, node.TotalCost, node.PlanRows),
	})
	for _, child := range node.Plans {
		flattenPGPlan(child, id, nextID, out)
	}
}

// ExecDMLBatch executes parameterized DML statements transactionally (or inside a SAVEPOINT).
func (s *Session) ExecDMLBatch(ctx context.Context, stmts []driver.ParameterizedStmt) (int64, error) {
	if s.cfg.ReadOnly {
		return 0, driver.ErrReadOnly
	}
	if len(stmts) == 0 {
		return 0, nil
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()

	cctx, done := s.withCancel(ctx)
	defer done()

	if s.tx != nil {
		const sp = "nativeidea_dml_batch"
		if _, err := s.tx.Exec(cctx, "SAVEPOINT "+sp); err != nil {
			return 0, fmt.Errorf("create savepoint: %w", err)
		}
		var total int64
		for i, st := range stmts {
			tag, err := s.tx.Exec(cctx, st.SQL, st.Args...)
			if err != nil {
				_, _ = s.tx.Exec(context.Background(), "ROLLBACK TO SAVEPOINT "+sp)
				_, _ = s.tx.Exec(context.Background(), "RELEASE SAVEPOINT "+sp)
				return 0, fmt.Errorf("statement %d failed: %w", i+1, err)
			}
			total += tag.RowsAffected()
		}
		if _, err := s.tx.Exec(cctx, "RELEASE SAVEPOINT "+sp); err != nil {
			return 0, fmt.Errorf("release savepoint: %w", err)
		}
		return total, nil
	}

	tx, err := s.conn.BeginTx(cctx, pgx.TxOptions{})
	if err != nil {
		return 0, fmt.Errorf("begin postgres dml batch: %w", err)
	}
	var total int64
	for i, st := range stmts {
		tag, err := tx.Exec(cctx, st.SQL, st.Args...)
		if err != nil {
			_ = tx.Rollback(context.Background())
			return 0, fmt.Errorf("statement %d failed: %w", i+1, err)
		}
		total += tag.RowsAffected()
	}
	if err := tx.Commit(cctx); err != nil {
		return 0, fmt.Errorf("commit postgres dml batch: %w", err)
	}
	return total, nil
}

// Begin starts a manual transaction.
func (s *Session) Begin(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.tx != nil {
		return driver.ErrTransactionActive
	}
	accessMode := pgx.ReadWrite
	if s.cfg.ReadOnly {
		accessMode = pgx.ReadOnly
	}
	tx, err := s.conn.BeginTx(ctx, pgx.TxOptions{AccessMode: accessMode})
	if err != nil {
		return err
	}
	s.tx = tx
	s.inTx.Store(true)
	return nil
}

// Commit commits the active manual transaction.
func (s *Session) Commit(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.tx == nil {
		return driver.ErrNoActiveTransaction
	}
	tx := s.tx
	s.tx = nil
	s.inTx.Store(false)
	return tx.Commit(ctx)
}

// Rollback rolls back the active manual transaction.
func (s *Session) Rollback(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.tx == nil {
		return driver.ErrNoActiveTransaction
	}
	tx := s.tx
	s.tx = nil
	s.inTx.Store(false)
	return tx.Rollback(ctx)
}

// InTransaction reports whether a manual transaction is active without acquiring opMu.
func (s *Session) InTransaction() bool {
	return s.inTx.Load()
}

// Cancel sends a PostgreSQL server-side CancelRequest first, then cancels all active local query contexts.
func (s *Session) Cancel(ctx context.Context) error {
	s.cancelMu.Lock()
	if s.closed {
		s.cancelMu.Unlock()
		return nil
	}
	cancels := make([]context.CancelFunc, 0, len(s.activeCancels))
	for _, fn := range s.activeCancels {
		cancels = append(cancels, fn)
	}
	s.cancelMu.Unlock()

	err := s.conn.CancelRequest(ctx)
	for _, fn := range cancels {
		fn()
	}
	return err
}

// Close closes any open transaction and the underlying PostgreSQL connection.
func (s *Session) Close() error {
	s.cancelMu.Lock()
	if s.closed {
		s.cancelMu.Unlock()
		return nil
	}
	s.closed = true
	cancels := make([]context.CancelFunc, 0, len(s.activeCancels))
	for k, fn := range s.activeCancels {
		cancels = append(cancels, fn)
		delete(s.activeCancels, k)
	}
	s.cancelMu.Unlock()

	for _, fn := range cancels {
		fn()
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if s.tx != nil {
		_ = s.tx.Rollback(ctx)
		s.tx = nil
		s.inTx.Store(false)
	}
	return s.conn.Close(ctx)
}

func (s *Session) scanPGRows(rows pgRows, limit, maxCellBytes int) (*model.QueryResult, error) {
	fds := rows.FieldDescriptions()
	typeMap := s.conn.TypeMap()

	cols := make([]model.ColumnMeta, len(fds))
	for i, fd := range fds {
		typeName := fmt.Sprintf("oid(%d)", fd.DataTypeOID)
		if typeMap != nil {
			if dt, ok := typeMap.TypeForOID(fd.DataTypeOID); ok && dt != nil {
				typeName = dt.Name
			}
		}
		cols[i] = model.ColumnMeta{
			Name:     fd.Name,
			DataType: typeName,
			Nullable: true,
		}
	}

	res := &model.QueryResult{
		Columns:   cols,
		TotalRows: -1,
	}

	for rows.Next() {
		if len(res.Rows) >= limit {
			res.HasMore = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		row := make([]model.CellValue, len(vals))
		for i, v := range vals {
			row[i] = driver.FormatCellValue(v, maxCellBytes)
		}
		res.Rows = append(res.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	res.AffectedRows = rows.CommandTag().RowsAffected()
	return res, nil
}

func normalizePGSchema(schema string) string {
	s := strings.TrimSpace(schema)
	if s == "" {
		return "public"
	}
	return s
}

func decodePGFKAction(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "a":
		return "NO ACTION"
	case "r":
		return "RESTRICT"
	case "c":
		return "CASCADE"
	case "n":
		return "SET NULL"
	case "d":
		return "SET DEFAULT"
	default:
		return code
	}
}
