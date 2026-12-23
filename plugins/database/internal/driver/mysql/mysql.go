package mysql

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/sqlengine"
)

var (
	regSeq         atomic.Uint64
	activeDialRegs atomic.Int64
	activeTLSRegs  atomic.Int64
)

// ActiveRegistrations returns the number of currently registered MySQL custom dialers and TLS configs.
// Exposed for tests to verify zero global registry leaks after Open failure or Session.Close.
func ActiveRegistrations() (dials, tlsConfigs int64) {
	return activeDialRegs.Load(), activeTLSRegs.Load()
}

// Driver implements driver.Driver for MySQL and MariaDB using pure-Go github.com/go-sql-driver/mysql.
type Driver struct{}

// NewDriver creates a MySQL / MariaDB Driver.
func NewDriver() *Driver { return &Driver{} }

// Engine returns model.EngineMySQL.
func (d *Driver) Engine() model.Engine { return model.EngineMySQL }

// BuildConfig builds a *gomysql.Config using optional per-session dialer/TLS registry keys.
func BuildConfig(opts driver.ConnectOptions, dialKey, tlsKey string) (*gomysql.Config, error) {
	cfg := opts.Config
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	mc := gomysql.NewConfig()
	mc.User = cfg.Username
	mc.Passwd = opts.Credentials.Password
	mc.Net = "tcp"
	if dialKey != "" {
		mc.Net = dialKey
	}
	mc.Addr = net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	mc.DBName = cfg.Database
	mc.ParseTime = true
	mc.Timeout = time.Duration(cfg.QueryTimeoutSec) * time.Second
	mc.ReadTimeout = time.Duration(cfg.QueryTimeoutSec) * time.Second
	mc.WriteTimeout = time.Duration(cfg.QueryTimeoutSec) * time.Second
	mc.InterpolateParams = false
	mc.MultiStatements = false

	mode := strings.ToLower(strings.TrimSpace(cfg.SSL.Mode))
	switch {
	case tlsKey != "":
		mc.TLSConfig = tlsKey
	case mode == "" || mode == model.SSLModeDisable:
		mc.TLSConfig = "false"
	case mode == model.SSLModePrefer:
		mc.TLSConfig = "preferred"
	case mode == model.SSLModeRequire:
		mc.TLSConfig = "skip-verify"
	case mode == model.SSLModeVerifyCA || mode == model.SSLModeVerifyFull:
		mc.TLSConfig = "true"
	default:
		return nil, fmt.Errorf("unsupported mysql ssl mode %q", cfg.SSL.Mode)
	}
	return mc, nil
}

// BuildDSN formats a MySQL DSN string for opts and optional per-session dialKey/tlsKey.
func BuildDSN(opts driver.ConnectOptions, dialKey, tlsKey string) (string, error) {
	mc, err := BuildConfig(opts, dialKey, tlsKey)
	if err != nil {
		return "", err
	}
	return mc.FormatDSN(), nil
}

// Open connects to MySQL / MariaDB, registering per-session dialer/TLS hooks cleanly
// and guaranteeing deregistration on error or Close.
func (d *Driver) Open(ctx context.Context, opts driver.ConnectOptions) (driver.Session, error) {
	cfg := opts.Config
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	var dialKey, tlsKey string
	cleanupRegs := func() {
		if dialKey != "" {
			gomysql.DeregisterDialContext(dialKey)
			activeDialRegs.Add(-1)
			dialKey = ""
		}
		if tlsKey != "" {
			gomysql.DeregisterTLSConfig(tlsKey)
			activeTLSRegs.Add(-1)
			tlsKey = ""
		}
	}

	seq := regSeq.Add(1)
	if opts.DialContext != nil {
		dialKey = fmt.Sprintf("nativeidea-mysql-dial-%d", seq)
		dialFn := opts.DialContext
		gomysql.RegisterDialContext(dialKey, func(ctx context.Context, addr string) (net.Conn, error) {
			return dialFn(ctx, "tcp", addr)
		})
		activeDialRegs.Add(1)
	}

	if needsCustomTLS(cfg.SSL) {
		tlsCfg, err := driver.BuildTLSConfig(cfg.SSL, cfg.Host)
		if err != nil {
			cleanupRegs()
			return nil, fmt.Errorf("build mysql tls config: %w", err)
		}
		if tlsCfg != nil {
			tlsKey = fmt.Sprintf("nativeidea-mysql-tls-%d", seq)
			if err := gomysql.RegisterTLSConfig(tlsKey, tlsCfg); err != nil {
				cleanupRegs()
				return nil, fmt.Errorf("register mysql tls config: %w", err)
			}
			activeTLSRegs.Add(1)
		}
	}

	dsn, err := BuildDSN(opts, dialKey, tlsKey)
	if err != nil {
		cleanupRegs()
		return nil, err
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		cleanupRegs()
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	sess, err := newSession(ctx, cfg, db, dsn, dialKey, tlsKey, nil)
	if err != nil {
		_ = db.Close()
		cleanupRegs()
		return nil, err
	}
	return sess, nil
}

func needsCustomTLS(ssl model.SSLConfig) bool {
	mode := strings.ToLower(strings.TrimSpace(ssl.Mode))
	if mode == "" || mode == model.SSLModeDisable {
		return false
	}
	if strings.TrimSpace(ssl.CAPath) != "" || strings.TrimSpace(ssl.CertPath) != "" || strings.TrimSpace(ssl.KeyPath) != "" {
		return true
	}
	if mode == model.SSLModeVerifyCA || ssl.InsecureSkipVerify {
		return true
	}
	return false
}

// Session implements driver.Session for MySQL and MariaDB.
// A pinned *sql.Conn is held under opMu so session read-only state and CONNECTION_ID()
// are strictly re-initialized on every connect or reconnect.
type Session struct {
	cfg        model.DataSourceConfig
	db         *sql.DB
	dsn        string
	dialKey    string
	tlsKey     string
	killOpenFn func() (*sql.DB, error) // optional override for testing Cancel()

	opMu   sync.Mutex
	conn   *sql.Conn
	tx     *sql.Tx
	inTx   atomic.Bool
	connID int64

	cancelSeq     atomic.Uint64
	cancelMu      sync.Mutex
	activeCancels map[uint64]context.CancelFunc
	closed        bool
}

func newSession(ctx context.Context, cfg model.DataSourceConfig, db *sql.DB, dsn, dialKey, tlsKey string, killOpenFn func() (*sql.DB, error)) (*Session, error) {
	s := &Session{
		cfg:           cfg,
		db:            db,
		dsn:           dsn,
		dialKey:       dialKey,
		tlsKey:        tlsKey,
		killOpenFn:    killOpenFn,
		activeCancels: make(map[uint64]context.CancelFunc),
	}

	if err := s.acquireConnLocked(ctx); err != nil {
		return nil, err
	}

	if stmt := strings.TrimSpace(cfg.StartupSQL); stmt != "" {
		if cfg.ReadOnly {
			cls := sqlengine.Classify(stmt, model.EngineMySQL)
			if !cls.IsReadOnly {
				_ = s.conn.Close()
				s.conn = nil
				return nil, fmt.Errorf("%w: startup sql is not read-only (%s)", driver.ErrReadOnly, cls.PrimaryVerb)
			}
		}
		if _, err := s.conn.ExecContext(ctx, stmt); err != nil {
			_ = s.conn.Close()
			s.conn = nil
			return nil, fmt.Errorf("execute startup sql: %w", err)
		}
		if cfg.ReadOnly {
			if err := verifyMySQLReadOnly(ctx, s.conn); err != nil {
				_ = s.conn.Close()
				s.conn = nil
				return nil, fmt.Errorf("post-startup read-only verification failed: %w", err)
			}
		}
	}
	return s, nil
}

// acquireConnLocked obtains a fresh pinned *sql.Conn, refreshes CONNECTION_ID(),
// and enforces + verifies session read-only mode when cfg.ReadOnly is true.
func (s *Session) acquireConnLocked(ctx context.Context) error {
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire mysql conn: %w", err)
	}
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		return fmt.Errorf("ping mysql: %w", err)
	}

	var cid int64
	_ = conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&cid)

	if s.cfg.ReadOnly {
		if err := enforceMySQLReadOnly(ctx, conn); err != nil {
			_ = conn.Close()
			return err
		}
	}

	s.conn = conn
	s.cancelMu.Lock()
	s.connID = cid
	s.cancelMu.Unlock()
	return nil
}

// ensureConnLocked ensures the pinned *sql.Conn is alive; if dropped outside a transaction,
// reconnects and re-applies session read-only + refreshes CONNECTION_ID().
func (s *Session) ensureConnLocked(ctx context.Context) error {
	if s.conn == nil {
		return s.acquireConnLocked(ctx)
	}
	if s.tx != nil {
		return nil
	}
	if err := s.conn.PingContext(ctx); err != nil {
		return s.acquireConnLocked(ctx)
	}
	return nil
}

// Reconnect explicitly replaces the pinned *sql.Conn (re-enforcing read-only and refreshing CONNECTION_ID()).
func (s *Session) Reconnect(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.tx != nil {
		_ = s.tx.Rollback()
		s.tx = nil
		s.inTx.Store(false)
	}
	return s.acquireConnLocked(ctx)
}

func enforceMySQLReadOnly(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, "SET SESSION TRANSACTION READ ONLY"); err != nil {
		return fmt.Errorf("set mysql session read-only: %w", err)
	}
	return verifyMySQLReadOnly(ctx, conn)
}

func verifyMySQLReadOnly(ctx context.Context, conn *sql.Conn) error {
	var ro int
	err := conn.QueryRowContext(ctx, "SELECT @@SESSION.transaction_read_only").Scan(&ro)
	if err != nil {
		if err2 := conn.QueryRowContext(ctx, "SELECT @@SESSION.tx_read_only").Scan(&ro); err2 != nil {
			return fmt.Errorf("verify mysql session read-only: %w", err)
		}
	}
	if ro != 1 {
		return fmt.Errorf("mysql server did not enforce read-only mode (transaction_read_only=%d)", ro)
	}
	return nil
}

// Engine returns model.EngineMySQL.
func (s *Session) Engine() model.Engine { return model.EngineMySQL }

type queryRunner interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Session) runnerLocked() queryRunner {
	if s.tx != nil {
		return s.tx
	}
	return s.conn
}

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

// TestConnection verifies MySQL connectivity and returns server version & database info.
func (s *Session) TestConnection(ctx context.Context) (*driver.ServerInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.ensureConnLocked(ctx); err != nil {
		return nil, err
	}

	var version string
	var dbName sql.NullString
	if err := s.runnerLocked().QueryRowContext(ctx, "SELECT VERSION(), DATABASE()").Scan(&version, &dbName); err != nil {
		return nil, fmt.Errorf("mysql test connection: %w", err)
	}
	return &driver.ServerInfo{
		Engine:   model.EngineMySQL,
		Version:  version,
		Database: dbName.String,
		ReadOnly: s.cfg.ReadOnly,
	}, nil
}

// SQL queries used for MySQL / MariaDB introspection.
const (
	SQLIntrospectSchemas = `
SELECT SCHEMA_NAME, (SCHEMA_NAME = DATABASE()) AS is_default
FROM information_schema.SCHEMATA
ORDER BY is_default DESC, SCHEMA_NAME ASC`

	SQLIntrospectTables = `
SELECT TABLE_NAME,
       TABLE_TYPE,
       COALESCE(TABLE_COMMENT, ''),
       COALESCE(TABLE_ROWS, 0)
FROM information_schema.TABLES
WHERE TABLE_SCHEMA = ?
ORDER BY TABLE_NAME ASC`

	SQLIntrospectColumns = `
SELECT COLUMN_NAME,
       COLUMN_TYPE,
       IS_NULLABLE,
       COLUMN_DEFAULT,
       COLUMN_KEY,
       EXTRA,
       COALESCE(COLUMN_COMMENT, ''),
       ORDINAL_POSITION
FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
ORDER BY ORDINAL_POSITION ASC`

	SQLIntrospectIndexes = `
SELECT INDEX_NAME,
       NON_UNIQUE,
       INDEX_TYPE,
       COLUMN_NAME,
       SEQ_IN_INDEX
FROM information_schema.STATISTICS
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
ORDER BY INDEX_NAME ASC, SEQ_IN_INDEX ASC`

	SQLIntrospectForeignKeys = `
SELECT kcu.CONSTRAINT_NAME,
       kcu.COLUMN_NAME,
       kcu.REFERENCED_TABLE_SCHEMA,
       kcu.REFERENCED_TABLE_NAME,
       kcu.REFERENCED_COLUMN_NAME,
       COALESCE(rc.UPDATE_RULE, ''),
       COALESCE(rc.DELETE_RULE, '')
FROM information_schema.KEY_COLUMN_USAGE kcu
LEFT JOIN information_schema.REFERENTIAL_CONSTRAINTS rc
  ON rc.CONSTRAINT_SCHEMA = kcu.CONSTRAINT_SCHEMA
 AND rc.CONSTRAINT_NAME = kcu.CONSTRAINT_NAME
 AND rc.TABLE_NAME = kcu.TABLE_NAME
WHERE kcu.TABLE_SCHEMA = ?
  AND kcu.TABLE_NAME = ?
  AND kcu.REFERENCED_TABLE_NAME IS NOT NULL
ORDER BY kcu.CONSTRAINT_NAME ASC, kcu.ORDINAL_POSITION ASC`
)

// IntrospectSchemas lists databases/schemas from information_schema.SCHEMATA.
func (s *Session) IntrospectSchemas(ctx context.Context) ([]model.SchemaInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.ensureConnLocked(ctx); err != nil {
		return nil, err
	}

	rows, err := s.runnerLocked().QueryContext(ctx, SQLIntrospectSchemas)
	if err != nil {
		return nil, fmt.Errorf("mysql introspect schemas: %w", err)
	}
	defer rows.Close()

	var schemas []model.SchemaInfo
	for rows.Next() {
		var name string
		var isDefault sql.NullInt64
		if err := rows.Scan(&name, &isDefault); err != nil {
			return nil, err
		}
		schemas = append(schemas, model.SchemaInfo{
			Name:      name,
			IsDefault: isDefault.Valid && isDefault.Int64 != 0,
		})
	}
	return schemas, rows.Err()
}

func (s *Session) resolveSchema(schema string) string {
	if trimmed := strings.TrimSpace(schema); trimmed != "" {
		return trimmed
	}
	return strings.TrimSpace(s.cfg.Database)
}

// IntrospectTables lists tables and views in schema.
func (s *Session) IntrospectTables(ctx context.Context, schema string) ([]model.TableInfo, error) {
	if strings.ContainsRune(schema, '\x00') {
		return nil, errors.New("schema identifier must not contain null byte")
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.ensureConnLocked(ctx); err != nil {
		return nil, err
	}

	schema = s.resolveSchema(schema)
	rows, err := s.runnerLocked().QueryContext(ctx, SQLIntrospectTables, schema)
	if err != nil {
		return nil, fmt.Errorf("mysql introspect tables: %w", err)
	}
	defer rows.Close()

	var tables []model.TableInfo
	for rows.Next() {
		var name, tableType, comment string
		var rowEst int64
		if err := rows.Scan(&name, &tableType, &comment, &rowEst); err != nil {
			return nil, err
		}
		kind := model.TableKindTable
		if strings.EqualFold(tableType, "VIEW") {
			kind = model.TableKindView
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
	if err := s.ensureConnLocked(ctx); err != nil {
		return nil, err
	}
	return s.introspectTableDetailsLocked(ctx, schema, table)
}

func (s *Session) introspectTableDetailsLocked(ctx context.Context, schema, table string) (*model.TableInfo, error) {
	schema = s.resolveSchema(schema)
	if err := model.ValidateIdent(table); err != nil {
		return nil, err
	}
	if strings.ContainsRune(schema, '\x00') {
		return nil, errors.New("schema identifier must not contain null byte")
	}

	var tableType, comment string
	var rowEst int64
	err := s.runnerLocked().QueryRowContext(ctx,
		`SELECT TABLE_TYPE, COALESCE(TABLE_COMMENT, ''), COALESCE(TABLE_ROWS, 0) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`,
		schema, table,
	).Scan(&tableType, &comment, &rowEst)
	if err != nil {
		return nil, fmt.Errorf("mysql table %s.%s not found: %w", schema, table, err)
	}

	kind := model.TableKindTable
	if strings.EqualFold(tableType, "VIEW") {
		kind = model.TableKindView
	}
	info := &model.TableInfo{
		Schema:        schema,
		Name:          table,
		Kind:          kind,
		Comment:       comment,
		RowEstimate:   rowEst,
		DetailsLoaded: true,
	}

	crows, err := s.runnerLocked().QueryContext(ctx, SQLIntrospectColumns, schema, table)
	if err != nil {
		return nil, fmt.Errorf("mysql introspect columns: %w", err)
	}
	for crows.Next() {
		var col model.ColumnInfo
		var isNullable, colKey, extra string
		var dflt sql.NullString
		if err := crows.Scan(
			&col.Name, &col.DataType, &isNullable, &dflt,
			&colKey, &extra, &col.Comment, &col.Ordinal,
		); err != nil {
			crows.Close()
			return nil, err
		}
		col.Nullable = strings.EqualFold(isNullable, "YES")
		col.HasDefault = dflt.Valid
		col.DefaultExpr = dflt.String
		col.PrimaryKey = strings.EqualFold(colKey, "PRI")
		col.AutoIncrement = strings.Contains(strings.ToLower(extra), "auto_increment")
		info.Columns = append(info.Columns, col)
	}
	if err := crows.Err(); err != nil {
		crows.Close()
		return nil, err
	}
	crows.Close()

	if kind == model.TableKindTable {
		irows, err := s.runnerLocked().QueryContext(ctx, SQLIntrospectIndexes, schema, table)
		if err != nil {
			return nil, fmt.Errorf("mysql introspect indexes: %w", err)
		}
		idxMap := make(map[string]int)
		for irows.Next() {
			var idxName, idxType, colName string
			var nonUnique, seq int
			if err := irows.Scan(&idxName, &nonUnique, &idxType, &colName, &seq); err != nil {
				irows.Close()
				return nil, err
			}
			pos, exists := idxMap[idxName]
			if !exists {
				idxMap[idxName] = len(info.Indexes)
				info.Indexes = append(info.Indexes, model.IndexInfo{
					Name:    idxName,
					Unique:  nonUnique == 0,
					Primary: strings.EqualFold(idxName, "PRIMARY"),
					Type:    idxType,
					Columns: []string{colName},
				})
			} else {
				info.Indexes[pos].Columns = append(info.Indexes[pos].Columns, colName)
			}
		}
		if err := irows.Err(); err != nil {
			irows.Close()
			return nil, err
		}
		irows.Close()

		frows, err := s.runnerLocked().QueryContext(ctx, SQLIntrospectForeignKeys, schema, table)
		if err != nil {
			return nil, fmt.Errorf("mysql introspect foreign keys: %w", err)
		}
		fkMap := make(map[string]int)
		for frows.Next() {
			var fkName, colName, refSchema, refTable, refCol, onUpd, onDel string
			if err := frows.Scan(&fkName, &colName, &refSchema, &refTable, &refCol, &onUpd, &onDel); err != nil {
				frows.Close()
				return nil, err
			}
			pos, exists := fkMap[fkName]
			if !exists {
				fkMap[fkName] = len(info.ForeignKeys)
				info.ForeignKeys = append(info.ForeignKeys, model.ForeignKeyInfo{
					Name:       fkName,
					Columns:    []string{colName},
					RefSchema:  refSchema,
					RefTable:   refTable,
					RefColumns: []string{refCol},
					OnUpdate:   onUpd,
					OnDelete:   onDel,
				})
			} else {
				info.ForeignKeys[pos].Columns = append(info.ForeignKeys[pos].Columns, colName)
				info.ForeignKeys[pos].RefColumns = append(info.ForeignKeys[pos].RefColumns, refCol)
			}
		}
		if err := frows.Err(); err != nil {
			frows.Close()
			return nil, err
		}
		frows.Close()
	}

	return info, nil
}

// TableDDL returns SHOW CREATE TABLE output for schema.table.
func (s *Session) TableDDL(ctx context.Context, schema, table string) (string, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.ensureConnLocked(ctx); err != nil {
		return "", err
	}

	schema = s.resolveSchema(schema)
	target, err := model.EngineMySQL.SafeQuoteTable(schema, table)
	if err != nil {
		return "", err
	}
	rows, err := s.runnerLocked().QueryContext(ctx, "SHOW CREATE TABLE "+target)
	if err != nil {
		return "", fmt.Errorf("mysql show create table: %w", err)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	if !rows.Next() {
		return "", fmt.Errorf("mysql show create table %s returned no rows", target)
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return "", err
	}
	if len(vals) < 2 {
		return "", errors.New("unexpected SHOW CREATE TABLE column count")
	}
	ddl := fmt.Sprint(vals[1])
	if b, ok := vals[1].([]byte); ok {
		ddl = string(b)
	}
	ddl = strings.TrimSpace(ddl)
	if !strings.HasSuffix(ddl, ";") {
		ddl += ";"
	}
	return ddl, nil
}

// Query executes an ad-hoc SQL statement with Layer 1 read-only guard, row-limit, and cell-byte caps.
func (s *Session) Query(ctx context.Context, sqlText string, opts driver.QueryOptions) (*model.QueryResult, error) {
	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		return nil, errors.New("empty sql statement")
	}
	if s.cfg.ReadOnly {
		cls := sqlengine.Classify(trimmed, model.EngineMySQL)
		if !cls.IsReadOnly {
			return nil, fmt.Errorf("%w: statement %q blocked in read-only mode", driver.ErrReadOnly, cls.PrimaryVerb)
		}
	}

	limit := driver.NormalizePageLimit(opts.PageSize)
	maxCell := driver.NormalizeMaxCellBytes(opts.MaxCellBytes)

	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.ensureConnLocked(ctx); err != nil {
		return nil, err
	}

	cctx, done := s.withCancel(ctx)
	defer done()

	start := time.Now()
	if mysqlExpectsRows(trimmed) {
		rows, err := s.runnerLocked().QueryContext(cctx, trimmed)
		if errors.Is(err, sqldriver.ErrBadConn) && s.tx == nil {
			if rerr := s.acquireConnLocked(ctx); rerr == nil {
				rows, err = s.runnerLocked().QueryContext(cctx, trimmed)
			}
		}
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		res, err := scanMySQLRows(rows, limit, maxCell)
		if err != nil {
			return nil, err
		}
		res.ElapsedMs = time.Since(start).Milliseconds()
		res.PageOffset = opts.PageOffset
		res.Statement = trimmed
		return res, nil
	}

	execRes, err := s.runnerLocked().ExecContext(cctx, trimmed)
	if errors.Is(err, sqldriver.ErrBadConn) && s.tx == nil {
		if rerr := s.acquireConnLocked(ctx); rerr == nil {
			execRes, err = s.runnerLocked().ExecContext(cctx, trimmed)
		}
	}
	if err != nil {
		return nil, err
	}
	affected, _ := execRes.RowsAffected()
	return &model.QueryResult{
		AffectedRows: affected,
		ElapsedMs:    time.Since(start).Milliseconds(),
		TotalRows:    -1,
		Statement:    trimmed,
	}, nil
}

// QueryTablePage executes a paginated table query with PK editable detection.
func (s *Session) QueryTablePage(ctx context.Context, req driver.TablePageRequest) (*model.QueryResult, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.ensureConnLocked(ctx); err != nil {
		return nil, err
	}

	schema := s.resolveSchema(req.Schema)
	req.Schema = schema

	info, err := s.introspectTableDetailsLocked(ctx, schema, req.Table)
	if err != nil {
		return nil, err
	}

	allowedCols := make(map[string]bool, len(info.Columns))
	var keyCols []string
	for _, col := range info.Columns {
		allowedCols[col.Name] = true
		if col.PrimaryKey {
			keyCols = append(keyCols, col.Name)
		}
	}

	var editable *model.EditableTableMeta
	if !s.cfg.ReadOnly && info.Kind == model.TableKindTable && len(keyCols) > 0 {
		editable = &model.EditableTableMeta{
			Schema:     schema,
			Table:      req.Table,
			KeyColumns: keyCols,
		}
	}

	dataSQL, countSQL, limit, err := driver.BuildTablePageSQL(model.EngineMySQL, req, "*", allowedCols)
	if err != nil {
		return nil, err
	}

	cctx, done := s.withCancel(ctx)
	defer done()

	start := time.Now()
	rows, err := s.runnerLocked().QueryContext(cctx, dataSQL)
	if err != nil {
		return nil, err
	}

	res, err := scanMySQLRows(rows, limit, driver.NormalizeMaxCellBytes(req.MaxCellBytes))
	_ = rows.Close()
	if err != nil {
		return nil, err
	}

	colByName := make(map[string]model.ColumnInfo, len(info.Columns))
	for _, c := range info.Columns {
		colByName[c.Name] = c
	}
	canEdit := editable != nil && !s.cfg.ReadOnly
	for i := range res.Columns {
		if ci, ok := colByName[res.Columns[i].Name]; ok {
			res.Columns[i].DataType = ci.DataType
			res.Columns[i].Nullable = ci.Nullable
			res.Columns[i].PrimaryKey = ci.PrimaryKey
			res.Columns[i].Editable = canEdit
		}
	}
	if editable != nil {
		editable.Columns = append([]model.ColumnMeta(nil), res.Columns...)
		res.EditableTable = editable
	}

	var total int64 = -1
	if err := s.runnerLocked().QueryRowContext(cctx, countSQL).Scan(&total); err == nil {
		res.TotalRows = total
	}
	res.PageOffset = req.Offset
	res.ElapsedMs = time.Since(start).Milliseconds()
	res.Statement = dataSQL
	return res, nil
}

// Explain executes EXPLAIN FORMAT=JSON and parses the execution plan.
func (s *Session) Explain(ctx context.Context, sqlText string) (*driver.ExplainPlan, error) {
	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		return nil, errors.New("empty sql statement")
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.ensureConnLocked(ctx); err != nil {
		return nil, err
	}

	cctx, done := s.withCancel(ctx)
	defer done()

	var raw string
	if err := s.runnerLocked().QueryRowContext(cctx, "EXPLAIN FORMAT=JSON "+trimmed).Scan(&raw); err != nil {
		return nil, err
	}
	return ParseExplainJSON(raw)
}

// ParseExplainJSON parses MySQL EXPLAIN FORMAT=JSON output into driver.ExplainPlan.
func ParseExplainJSON(raw string) (*driver.ExplainPlan, error) {
	plan := &driver.ExplainPlan{
		Engine: model.EngineMySQL,
		Format: "json",
		Raw:    raw,
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(raw), &root); err != nil {
		return plan, fmt.Errorf("parse mysql explain json: %w", err)
	}
	nextID := 1
	extractMySQLPlanNodes(root, 0, &nextID, &plan.Nodes)
	return plan, nil
}

func extractMySQLPlanNodes(obj map[string]any, parent int, nextID *int, out *[]driver.ExplainNode) {
	if qb, ok := obj["query_block"].(map[string]any); ok {
		id := *nextID
		*nextID++
		cost := ""
		if ci, ok := qb["cost_info"].(map[string]any); ok {
			if qc, ok := ci["query_cost"]; ok {
				cost = fmt.Sprintf("cost=%v", qc)
			}
		}
		*out = append(*out, driver.ExplainNode{
			ID:        id,
			Parent:    parent,
			Operation: "query_block",
			Detail:    fmt.Sprintf("query_block (select_id=%v)", qb["select_id"]),
			Cost:      cost,
		})
		extractMySQLPlanNodes(qb, id, nextID, out)
		return
	}

	if tbl, ok := obj["table"].(map[string]any); ok {
		appendMySQLTableNode(tbl, parent, nextID, out)
	}
	if nl, ok := obj["nested_loop"].([]any); ok {
		for _, item := range nl {
			if m, ok := item.(map[string]any); ok {
				if tbl, ok := m["table"].(map[string]any); ok {
					appendMySQLTableNode(tbl, parent, nextID, out)
				}
			}
		}
	}
	if op, ok := obj["ordering_operation"].(map[string]any); ok {
		id := *nextID
		*nextID++
		*out = append(*out, driver.ExplainNode{
			ID:        id,
			Parent:    parent,
			Operation: "ordering_operation",
			Detail:    "ORDER BY (filesort)",
		})
		extractMySQLPlanNodes(op, id, nextID, out)
	}
	if gp, ok := obj["grouping_operation"].(map[string]any); ok {
		id := *nextID
		*nextID++
		*out = append(*out, driver.ExplainNode{
			ID:        id,
			Parent:    parent,
			Operation: "grouping_operation",
			Detail:    "GROUP BY",
		})
		extractMySQLPlanNodes(gp, id, nextID, out)
	}
}

func appendMySQLTableNode(tbl map[string]any, parent int, nextID *int, out *[]driver.ExplainNode) {
	id := *nextID
	*nextID++
	tName, _ := tbl["table_name"].(string)
	access, _ := tbl["access_type"].(string)
	key, _ := tbl["key"].(string)
	detail := fmt.Sprintf("table %s (access=%s)", tName, access)
	if key != "" {
		detail += fmt.Sprintf(" using key %s", key)
	}
	cost := ""
	if ci, ok := tbl["cost_info"].(map[string]any); ok {
		if rc, ok := ci["read_cost"]; ok {
			cost = fmt.Sprintf("read_cost=%v", rc)
		}
	}
	*out = append(*out, driver.ExplainNode{
		ID:        id,
		Parent:    parent,
		Operation: access,
		Target:    tName,
		Detail:    detail,
		Cost:      cost,
	})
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
	if err := s.ensureConnLocked(ctx); err != nil {
		return 0, err
	}

	cctx, done := s.withCancel(ctx)
	defer done()

	if s.tx != nil {
		const sp = "nativeidea_dml_batch"
		if _, err := s.tx.ExecContext(cctx, "SAVEPOINT "+sp); err != nil {
			return 0, fmt.Errorf("create savepoint: %w", err)
		}
		var total int64
		for i, st := range stmts {
			res, err := s.tx.ExecContext(cctx, st.SQL, st.Args...)
			if err != nil {
				_, _ = s.tx.ExecContext(context.Background(), "ROLLBACK TO SAVEPOINT "+sp)
				_, _ = s.tx.ExecContext(context.Background(), "RELEASE SAVEPOINT "+sp)
				return 0, fmt.Errorf("statement %d failed: %w", i+1, err)
			}
			aff, _ := res.RowsAffected()
			total += aff
		}
		if _, err := s.tx.ExecContext(cctx, "RELEASE SAVEPOINT "+sp); err != nil {
			return 0, fmt.Errorf("release savepoint: %w", err)
		}
		return total, nil
	}

	tx, err := s.conn.BeginTx(cctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin mysql dml batch: %w", err)
	}
	var total int64
	for i, st := range stmts {
		res, err := tx.ExecContext(cctx, st.SQL, st.Args...)
		if err != nil {
			_ = tx.Rollback()
			return 0, fmt.Errorf("statement %d failed: %w", i+1, err)
		}
		aff, _ := res.RowsAffected()
		total += aff
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit mysql dml batch: %w", err)
	}
	return total, nil
}

// Begin starts a manual transaction on the pinned *sql.Conn.
func (s *Session) Begin(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.tx != nil {
		return driver.ErrTransactionActive
	}
	if err := s.ensureConnLocked(ctx); err != nil {
		return err
	}
	tx, err := s.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: s.cfg.ReadOnly})
	if err != nil {
		return err
	}
	s.tx = tx
	s.inTx.Store(true)
	return nil
}

// Commit commits the active manual transaction.
func (s *Session) Commit(_ context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.tx == nil {
		return driver.ErrNoActiveTransaction
	}
	tx := s.tx
	s.tx = nil
	s.inTx.Store(false)
	return tx.Commit()
}

// Rollback rolls back the active manual transaction.
func (s *Session) Rollback(_ context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.tx == nil {
		return driver.ErrNoActiveTransaction
	}
	tx := s.tx
	s.tx = nil
	s.inTx.Store(false)
	return tx.Rollback()
}

// InTransaction reports whether a manual transaction is active without acquiring opMu.
func (s *Session) InTransaction() bool {
	return s.inTx.Load()
}

// Cancel cancels all active local query contexts and issues server-side KILL QUERY <CONNECTION_ID()>.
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
	connID := s.connID
	s.cancelMu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	if connID <= 0 {
		return nil
	}

	var killDB *sql.DB
	var err error
	if s.killOpenFn != nil {
		killDB, err = s.killOpenFn()
	} else if s.dsn != "" {
		killDB, err = sql.Open("mysql", s.dsn)
	} else {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open kill connection: %w", err)
	}
	defer killDB.Close()

	_, err = killDB.ExecContext(ctx, fmt.Sprintf("KILL QUERY %d", connID))
	return err
}

// Close closes the pinned connection, DB handle, and cleanly deregisters per-session dialer and TLS configs.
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
	dialKey := s.dialKey
	tlsKey := s.tlsKey
	s.dialKey = ""
	s.tlsKey = ""
	s.cancelMu.Unlock()

	for _, fn := range cancels {
		fn()
	}

	s.opMu.Lock()
	if s.tx != nil {
		_ = s.tx.Rollback()
		s.tx = nil
		s.inTx.Store(false)
	}
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
	err := s.db.Close()
	s.opMu.Unlock()

	if dialKey != "" {
		gomysql.DeregisterDialContext(dialKey)
		activeDialRegs.Add(-1)
	}
	if tlsKey != "" {
		gomysql.DeregisterTLSConfig(tlsKey)
		activeTLSRegs.Add(-1)
	}
	return err
}

func scanMySQLRows(rows *sql.Rows, limit, maxCellBytes int) (*model.QueryResult, error) {
	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	colNames, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	cols := make([]model.ColumnMeta, len(colNames))
	for i, name := range colNames {
		cm := model.ColumnMeta{Name: name, Nullable: true}
		if i < len(colTypes) {
			cm.DataType = colTypes[i].DatabaseTypeName()
			if nullable, ok := colTypes[i].Nullable(); ok {
				cm.Nullable = nullable
			}
		}
		cols[i] = cm
	}

	res := &model.QueryResult{
		Columns:   cols,
		TotalRows: -1,
	}

	rawVals := make([]any, len(colNames))
	scanPtrs := make([]any, len(colNames))
	for i := range rawVals {
		scanPtrs[i] = &rawVals[i]
	}

	for rows.Next() {
		if len(res.Rows) >= limit {
			res.HasMore = true
			break
		}
		if err := rows.Scan(scanPtrs...); err != nil {
			return nil, err
		}
		row := make([]model.CellValue, len(colNames))
		for i, v := range rawVals {
			row[i] = driver.FormatCellValue(v, maxCellBytes)
			rawVals[i] = nil
		}
		res.Rows = append(res.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func mysqlExpectsRows(sqlText string) bool {
	s := strings.TrimSpace(sqlText)
	for {
		if strings.HasPrefix(s, "--") || strings.HasPrefix(s, "#") {
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = strings.TrimSpace(s[idx+1:])
				continue
			}
			return false
		}
		if strings.HasPrefix(s, "/*") {
			if idx := strings.Index(s[2:], "*/"); idx >= 0 {
				s = strings.TrimSpace(s[idx+4:])
				continue
			}
			return false
		}
		break
	}
	i := 0
	for i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') || s[i] == '_') {
		i++
	}
	verb := strings.ToUpper(s[:i])
	switch verb {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "HELP", "TABLE", "VALUES":
		return true
	case "WITH":
		// MySQL 8.0 supports WITH ... UPDATE / DELETE; route writes to ExecContext to preserve AffectedRows.
		cls := sqlengine.Classify(sqlText, model.EngineMySQL)
		return cls.Kind == sqlengine.KindRead
	default:
		return false
	}
}
