package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/sqlengine"
)

// Driver implements driver.Driver for SQLite using pure-Go Wasm/wazero (github.com/ncruces/go-sqlite3).
type Driver struct{}

// NewDriver creates a pure-Go SQLite Driver.
func NewDriver() *Driver { return &Driver{} }

// Engine returns model.EngineSQLite.
func (d *Driver) Engine() model.Engine { return model.EngineSQLite }

// BuildDSN constructs a SQLite URI DSN honoring read-only, cross-platform paths, and PRAGMA settings.
func BuildDSN(cfg model.DataSourceConfig) (string, error) {
	fp := strings.TrimSpace(cfg.FilePath)
	if fp == "" {
		return "", errors.New("sqlite filePath is required")
	}
	if strings.ContainsRune(fp, '\x00') {
		return "", errors.New("sqlite filePath contains null byte")
	}

	params := url.Values{}
	params.Add("_pragma", "busy_timeout(5000)")
	params.Add("_pragma", "foreign_keys(ON)")
	if cfg.ReadOnly {
		params.Add("_pragma", "query_only(ON)")
	}

	if fp == ":memory:" {
		return "file::memory:?" + params.Encode(), nil
	}

	if cfg.ReadOnly {
		params.Set("mode", "ro")
	}

	uriPath := sqlitePathToURI(fp)
	return "file:" + uriPath + "?" + params.Encode(), nil
}

// sqlitePathToURI converts local POSIX or Windows paths into a valid SQLite file: URI path segment.
func sqlitePathToURI(fp string) string {
	// Normalize Windows backslashes regardless of host OS so cross-platform paths work uniformly.
	slashed := strings.ReplaceAll(fp, `\`, `/`)
	// Convert Windows drive paths like "C:/dir/app.db" to RFC 8089 "/C:/dir/app.db" for SQLite URI.
	if len(slashed) >= 2 && ((slashed[0] >= 'A' && slashed[0] <= 'Z') || (slashed[0] >= 'a' && slashed[0] <= 'z')) && slashed[1] == ':' {
		slashed = "/" + slashed
	}
	return escapeSQLiteURIPath(slashed)
}

func escapeSQLiteURIPath(p string) string {
	var b strings.Builder
	b.Grow(len(p))
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '?':
			b.WriteString("%3F")
		case '#':
			b.WriteString("%23")
		case '%':
			b.WriteString("%25")
		default:
			b.WriteByte(p[i])
		}
	}
	return b.String()
}

// Open opens a pure-Go SQLite Session.
func (d *Driver) Open(ctx context.Context, opts driver.ConnectOptions) (driver.Session, error) {
	cfg := opts.Config
	cfg.ApplyDefaults()
	dsn, err := BuildDSN(cfg)
	if err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Pin to a single connection so PRAGMAs, temp state, and transactions remain consistent.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	if cfg.ReadOnly {
		if err := enforceAndVerifySQLiteReadOnly(ctx, db); err != nil {
			_ = db.Close()
			return nil, err
		}
	}

	if stmt := strings.TrimSpace(cfg.StartupSQL); stmt != "" {
		if cfg.ReadOnly {
			cls := sqlengine.Classify(stmt, model.EngineSQLite)
			if !cls.IsReadOnly {
				_ = db.Close()
				return nil, fmt.Errorf("%w: startup sql is not read-only (%s)", driver.ErrReadOnly, cls.PrimaryVerb)
			}
		}
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("execute startup sql: %w", err)
		}
		if cfg.ReadOnly {
			if err := verifySQLiteReadOnly(ctx, db); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("post-startup read-only verification failed: %w", err)
			}
		}
	}

	return &Session{
		cfg:           cfg,
		db:            db,
		activeCancels: make(map[uint64]context.CancelFunc),
	}, nil
}

func enforceAndVerifySQLiteReadOnly(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
		return fmt.Errorf("enforce sqlite query_only: %w", err)
	}
	return verifySQLiteReadOnly(ctx, db)
}

func verifySQLiteReadOnly(ctx context.Context, db *sql.DB) error {
	var qo int
	if err := db.QueryRowContext(ctx, "PRAGMA query_only").Scan(&qo); err != nil || qo != 1 {
		return fmt.Errorf("verify sqlite query_only failed (value=%d, err=%v)", qo, err)
	}
	return nil
}

// Session implements driver.Session for SQLite.
type Session struct {
	cfg model.DataSourceConfig
	db  *sql.DB

	opMu sync.Mutex // serializes single-connection operations
	tx   *sql.Tx
	inTx atomic.Bool

	cancelSeq     atomic.Uint64
	cancelMu      sync.Mutex
	activeCancels map[uint64]context.CancelFunc
	closed        bool
}

// Engine returns model.EngineSQLite.
func (s *Session) Engine() model.Engine { return model.EngineSQLite }

type queryRunner interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Session) runnerLocked() queryRunner {
	if s.tx != nil {
		return s.tx
	}
	return s.db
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

// TestConnection verifies connectivity and returns SQLite version & read-only status.
func (s *Session) TestConnection(ctx context.Context) (*driver.ServerInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	var version string
	if err := s.runnerLocked().QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version); err != nil {
		return nil, fmt.Errorf("sqlite version check: %w", err)
	}
	var qo int
	_ = s.runnerLocked().QueryRowContext(ctx, "PRAGMA query_only").Scan(&qo)
	return &driver.ServerInfo{
		Engine:   model.EngineSQLite,
		Version:  version,
		Database: s.cfg.FilePath,
		ReadOnly: s.cfg.ReadOnly || qo == 1,
	}, nil
}

// IntrospectSchemas lists attached SQLite databases ("main", "temp", etc.).
func (s *Session) IntrospectSchemas(ctx context.Context) ([]model.SchemaInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	rows, err := s.runnerLocked().QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return nil, fmt.Errorf("sqlite database_list: %w", err)
	}
	defer rows.Close()

	var schemas []model.SchemaInfo
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return nil, fmt.Errorf("scan database_list: %w", err)
		}
		schemas = append(schemas, model.SchemaInfo{
			Name:      name,
			IsDefault: name == "main",
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return schemas, nil
}

func normalizeSQLiteSchema(schema string) string {
	s := strings.TrimSpace(schema)
	if s == "" {
		return "main"
	}
	return s
}

// IntrospectTables returns all user tables and views in the given schema.
func (s *Session) IntrospectTables(ctx context.Context, schema string) ([]model.TableInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	schema = normalizeSQLiteSchema(schema)
	qSchema, err := model.EngineSQLite.SafeQuoteIdent(schema)
	if err != nil {
		return nil, err
	}
	master := qSchema + ".sqlite_master"
	q := fmt.Sprintf(`SELECT name, type FROM %s WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite_%%' ORDER BY name`, master)

	rows, err := s.runnerLocked().QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("sqlite introspect tables: %w", err)
	}
	defer rows.Close()

	var tables []model.TableInfo
	for rows.Next() {
		var name, objType string
		if err := rows.Scan(&name, &objType); err != nil {
			return nil, err
		}
		kind := model.TableKindTable
		if strings.EqualFold(objType, "view") {
			kind = model.TableKindView
		}
		tables = append(tables, model.TableInfo{
			Schema: schema,
			Name:   name,
			Kind:   kind,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tables, nil
}

// IntrospectTableDetails loads columns, indexes, and foreign keys for a table or view.
func (s *Session) IntrospectTableDetails(ctx context.Context, schema, table string) (*model.TableInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.introspectTableDetailsLocked(ctx, schema, table)
}

func (s *Session) introspectTableDetailsLocked(ctx context.Context, schema, table string) (*model.TableInfo, error) {
	schema = normalizeSQLiteSchema(schema)
	qSchema, err := model.EngineSQLite.SafeQuoteIdent(schema)
	if err != nil {
		return nil, err
	}
	if err := model.ValidateIdent(table); err != nil {
		return nil, err
	}

	master := qSchema + ".sqlite_master"
	var objType string
	var ddl sql.NullString
	err = s.runnerLocked().QueryRowContext(ctx,
		fmt.Sprintf(`SELECT type, sql FROM %s WHERE type IN ('table', 'view') AND name = ?`, master),
		table,
	).Scan(&objType, &ddl)
	if err != nil {
		return nil, fmt.Errorf("sqlite table %s.%s not found: %w", schema, table, err)
	}

	kind := model.TableKindTable
	if strings.EqualFold(objType, "view") {
		kind = model.TableKindView
	}
	info := &model.TableInfo{
		Schema:        schema,
		Name:          table,
		Kind:          kind,
		DetailsLoaded: true,
	}

	autoInc := strings.Contains(strings.ToUpper(ddl.String), "AUTOINCREMENT")

	cols, err := s.introspectColumnsLocked(ctx, schema, table, autoInc)
	if err != nil {
		return nil, err
	}
	info.Columns = cols

	if kind == model.TableKindTable {
		idxs, err := s.introspectIndexesLocked(ctx, schema, table)
		if err != nil {
			return nil, err
		}
		info.Indexes = idxs

		fks, err := s.introspectForeignKeysLocked(ctx, schema, table)
		if err != nil {
			return nil, err
		}
		info.ForeignKeys = fks
	}

	return info, nil
}

func (s *Session) introspectColumnsLocked(ctx context.Context, schema, table string, hasAutoInc bool) ([]model.ColumnInfo, error) {
	qSchema, err := model.EngineSQLite.SafeQuoteIdent(schema)
	if err != nil {
		return nil, err
	}
	qTable, err := model.EngineSQLite.SafeQuoteIdent(table)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf("PRAGMA %s.table_info(%s)", qSchema, qTable)
	rows, err := s.runnerLocked().QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("sqlite table_info: %w", err)
	}
	defer rows.Close()

	var cols []model.ColumnInfo
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		isAutoInc := false
		if pk > 0 && hasAutoInc && strings.EqualFold(strings.TrimSpace(colType), "INTEGER") {
			isAutoInc = true
		}
		cols = append(cols, model.ColumnInfo{
			Name:          name,
			DataType:      colType,
			Nullable:      notNull == 0 && pk == 0,
			DefaultExpr:   dflt.String,
			HasDefault:    dflt.Valid,
			PrimaryKey:    pk > 0,
			AutoIncrement: isAutoInc,
			Ordinal:       cid + 1,
		})
	}
	return cols, rows.Err()
}

func (s *Session) introspectIndexesLocked(ctx context.Context, schema, table string) ([]model.IndexInfo, error) {
	qSchema, err := model.EngineSQLite.SafeQuoteIdent(schema)
	if err != nil {
		return nil, err
	}
	qTable, err := model.EngineSQLite.SafeQuoteIdent(table)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf("PRAGMA %s.index_list(%s)", qSchema, qTable)
	rows, err := s.runnerLocked().QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("sqlite index_list: %w", err)
	}

	type rawIdx struct {
		name   string
		unique bool
		origin string
	}
	var rawList []rawIdx
	for rows.Next() {
		var seq int
		var name string
		var unique int
		var origin string
		var partial int
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			rows.Close()
			return nil, err
		}
		rawList = append(rawList, rawIdx{name: name, unique: unique != 0, origin: origin})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	indexes := make([]model.IndexInfo, 0, len(rawList))
	for _, ri := range rawList {
		qIdx, err := model.EngineSQLite.SafeQuoteIdent(ri.name)
		if err != nil {
			return nil, err
		}
		iq := fmt.Sprintf("PRAGMA %s.index_info(%s)", qSchema, qIdx)
		irows, err := s.runnerLocked().QueryContext(ctx, iq)
		if err != nil {
			return nil, fmt.Errorf("sqlite index_info(%s): %w", ri.name, err)
		}
		var colNames []string
		for irows.Next() {
			var seqno, cid int
			var colName sql.NullString
			if err := irows.Scan(&seqno, &cid, &colName); err != nil {
				irows.Close()
				return nil, err
			}
			if colName.Valid {
				colNames = append(colNames, colName.String)
			}
		}
		if err := irows.Err(); err != nil {
			irows.Close()
			return nil, err
		}
		irows.Close()

		indexes = append(indexes, model.IndexInfo{
			Name:    ri.name,
			Columns: colNames,
			Unique:  ri.unique,
			Primary: ri.origin == "pk",
			Type:    "BTREE",
		})
	}
	return indexes, nil
}

func (s *Session) introspectForeignKeysLocked(ctx context.Context, schema, table string) ([]model.ForeignKeyInfo, error) {
	qSchema, err := model.EngineSQLite.SafeQuoteIdent(schema)
	if err != nil {
		return nil, err
	}
	qTable, err := model.EngineSQLite.SafeQuoteIdent(table)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf("PRAGMA %s.foreign_key_list(%s)", qSchema, qTable)
	rows, err := s.runnerLocked().QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("sqlite foreign_key_list: %w", err)
	}
	defer rows.Close()

	type fkPart struct {
		seq      int
		from     string
		to       string
		refTable string
		onUpdate string
		onDelete string
	}
	grouped := make(map[int][]fkPart)
	var ids []int

	for rows.Next() {
		var id, seq int
		var refTable, fromCol string
		var toCol sql.NullString
		var onUpdate, onDelete, match string
		if err := rows.Scan(&id, &seq, &refTable, &fromCol, &toCol, &onUpdate, &onDelete, &match); err != nil {
			return nil, err
		}
		if _, exists := grouped[id]; !exists {
			ids = append(ids, id)
		}
		grouped[id] = append(grouped[id], fkPart{
			seq:      seq,
			from:     fromCol,
			to:       toCol.String,
			refTable: refTable,
			onUpdate: onUpdate,
			onDelete: onDelete,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Deterministic ordering by FK id.
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if ids[j] < ids[i] {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}

	fks := make([]model.ForeignKeyInfo, 0, len(ids))
	for _, id := range ids {
		parts := grouped[id]
		for i := 0; i < len(parts); i++ {
			for j := i + 1; j < len(parts); j++ {
				if parts[j].seq < parts[i].seq {
					parts[i], parts[j] = parts[j], parts[i]
				}
			}
		}
		fk := model.ForeignKeyInfo{
			Name:      fmt.Sprintf("fk_%s_%d", table, id),
			RefSchema: schema,
			RefTable:  parts[0].refTable,
			OnUpdate:  parts[0].onUpdate,
			OnDelete:  parts[0].onDelete,
		}
		for _, p := range parts {
			fk.Columns = append(fk.Columns, p.from)
			fk.RefColumns = append(fk.RefColumns, p.to)
		}
		fks = append(fks, fk)
	}
	return fks, nil
}

// TableDDL returns the CREATE TABLE / CREATE VIEW statement plus index DDL from sqlite_master.
func (s *Session) TableDDL(ctx context.Context, schema, table string) (string, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.tableDDLLocked(ctx, schema, table)
}

func (s *Session) tableDDLLocked(ctx context.Context, schema, table string) (string, error) {
	schema = normalizeSQLiteSchema(schema)
	qSchema, err := model.EngineSQLite.SafeQuoteIdent(schema)
	if err != nil {
		return "", err
	}
	if err := model.ValidateIdent(table); err != nil {
		return "", err
	}
	master := qSchema + ".sqlite_master"

	var mainDDL sql.NullString
	err = s.runnerLocked().QueryRowContext(ctx,
		fmt.Sprintf(`SELECT sql FROM %s WHERE type IN ('table', 'view') AND name = ?`, master),
		table,
	).Scan(&mainDDL)
	if err != nil {
		return "", fmt.Errorf("sqlite ddl for %s.%s: %w", schema, table, err)
	}

	var b strings.Builder
	b.WriteString(strings.TrimSpace(mainDDL.String))
	if !strings.HasSuffix(strings.TrimSpace(mainDDL.String), ";") {
		b.WriteByte(';')
	}

	rows, err := s.runnerLocked().QueryContext(ctx,
		fmt.Sprintf(`SELECT sql FROM %s WHERE type = 'index' AND tbl_name = ? AND sql IS NOT NULL ORDER BY name`, master),
		table,
	)
	if err != nil {
		return b.String(), nil
	}
	defer rows.Close()

	for rows.Next() {
		var idxDDL sql.NullString
		if err := rows.Scan(&idxDDL); err != nil {
			continue
		}
		stmt := strings.TrimSpace(idxDDL.String)
		if stmt == "" {
			continue
		}
		b.WriteString("\n\n")
		b.WriteString(stmt)
		if !strings.HasSuffix(stmt, ";") {
			b.WriteByte(';')
		}
	}
	return b.String(), nil
}

// Query executes an ad-hoc SQL statement with Layer 1 read-only guard, row-limit, and cell-byte caps.
func (s *Session) Query(ctx context.Context, sqlText string, opts driver.QueryOptions) (*model.QueryResult, error) {
	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		return nil, errors.New("empty sql statement")
	}
	if s.cfg.ReadOnly {
		cls := sqlengine.Classify(trimmed, model.EngineSQLite)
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
	if expectsRows(trimmed) {
		rows, err := s.runnerLocked().QueryContext(cctx, trimmed)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		res, err := scanSQLRows(rows, limit, maxCell)
		if err != nil {
			return nil, err
		}
		res.ElapsedMs = time.Since(start).Milliseconds()
		res.PageOffset = opts.PageOffset
		res.Statement = trimmed
		return res, nil
	}

	execRes, err := s.runnerLocked().ExecContext(cctx, trimmed)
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

// QueryTablePage fetches a server-side paginated page of a table/view with optional sort and WHERE filter.
func (s *Session) QueryTablePage(ctx context.Context, req driver.TablePageRequest) (*model.QueryResult, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	schema := normalizeSQLiteSchema(req.Schema)
	req.Schema = schema

	info, err := s.introspectTableDetailsLocked(ctx, schema, req.Table)
	if err != nil {
		return nil, err
	}

	allowedCols := make(map[string]bool, len(info.Columns)+1)
	var keyCols []string
	hasExplicitRowIDCol := false
	for _, col := range info.Columns {
		allowedCols[col.Name] = true
		if strings.EqualFold(col.Name, "rowid") {
			hasExplicitRowIDCol = true
		}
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
		} else {
			ddl, _ := s.tableDDLLocked(ctx, schema, req.Table)
			if !isWithoutRowID(ddl) {
				editable = &model.EditableTableMeta{
					Schema:     schema,
					Table:      req.Table,
					KeyColumns: []string{"rowid"},
					UseRowID:   true,
				}
				allowedCols["rowid"] = true
				if !hasExplicitRowIDCol {
					selectCols = `"rowid", *`
				}
			}
		}
	}

	dataSQL, countSQL, limit, err := driver.BuildTablePageSQL(model.EngineSQLite, req, selectCols, allowedCols)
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

	res, err := scanSQLRows(rows, limit, driver.NormalizeMaxCellBytes(req.MaxCellBytes))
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
		name := res.Columns[i].Name
		if ci, ok := colByName[name]; ok {
			if res.Columns[i].DataType == "" {
				res.Columns[i].DataType = ci.DataType
			}
			res.Columns[i].Nullable = ci.Nullable
			res.Columns[i].PrimaryKey = ci.PrimaryKey
			res.Columns[i].Editable = canEdit
		} else if editable != nil && editable.UseRowID && strings.EqualFold(name, "rowid") {
			res.Columns[i].DataType = "INTEGER"
			res.Columns[i].PrimaryKey = true
			res.Columns[i].Editable = false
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

// Explain runs EXPLAIN QUERY PLAN for sqlText.
func (s *Session) Explain(ctx context.Context, sqlText string) (*driver.ExplainPlan, error) {
	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		return nil, errors.New("empty sql statement")
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()

	cctx, done := s.withCancel(ctx)
	defer done()

	rows, err := s.runnerLocked().QueryContext(cctx, "EXPLAIN QUERY PLAN "+trimmed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	plan := &driver.ExplainPlan{
		Engine: model.EngineSQLite,
		Format: "text",
	}
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			return nil, err
		}
		plan.Nodes = append(plan.Nodes, driver.ExplainNode{
			ID:     id,
			Parent: parent,
			Detail: detail,
		})
		lines = append(lines, fmt.Sprintf("%d|%d|%s", id, parent, detail))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	plan.Raw = strings.Join(lines, "\n")
	return plan, nil
}

// ExecDMLBatch executes parameterized DML statements atomically inside a transaction or savepoint.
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

	tx, err := s.db.BeginTx(cctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin dml batch tx: %w", err)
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
		return 0, fmt.Errorf("commit dml batch tx: %w", err)
	}
	return total, nil
}

// Begin starts an explicit manual transaction on the session.
func (s *Session) Begin(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.tx != nil {
		return driver.ErrTransactionActive
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: s.cfg.ReadOnly})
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

// InTransaction reports whether a manual transaction is currently active without acquiring opMu.
func (s *Session) InTransaction() bool {
	return s.inTx.Load()
}

// Cancel interrupts all currently executing queries via context cancellation.
func (s *Session) Cancel(_ context.Context) error {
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

	for _, fn := range cancels {
		fn()
	}
	return nil
}

// Close rolls back any active transaction and closes the underlying database handle.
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
	if s.tx != nil {
		_ = s.tx.Rollback()
		s.tx = nil
		s.inTx.Store(false)
	}
	return s.db.Close()
}

func scanSQLRows(rows *sql.Rows, limit, maxCellBytes int) (*model.QueryResult, error) {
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

	result := &model.QueryResult{
		Columns:   cols,
		TotalRows: -1,
	}

	rawVals := make([]any, len(colNames))
	scanPtrs := make([]any, len(colNames))
	for i := range rawVals {
		scanPtrs[i] = &rawVals[i]
	}

	for rows.Next() {
		if len(result.Rows) >= limit {
			result.HasMore = true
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
		result.Rows = append(result.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// isWithoutRowID detects WITHOUT ROWID table option even across arbitrary whitespace, newlines, or comments.
func isWithoutRowID(ddl string) bool {
	words := extractUnquotedWords(ddl)
	for i := 0; i+1 < len(words); i++ {
		if words[i] == "WITHOUT" && words[i+1] == "ROWID" {
			return true
		}
	}
	return false
}

func extractUnquotedWords(s string) []string {
	var words []string
	n := len(s)
	i := 0
	for i < n {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < n {
				if s[i] == q {
					if i+1 < n && s[i+1] == q {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' {
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			i += 2
			for i+1 < n && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' {
			start := i
			i++
			for i < n && isIdentChar(s[i]) {
				i++
			}
			words = append(words, strings.ToUpper(s[start:i]))
			continue
		}
		i++
	}
	return words
}

func expectsRows(sqlText string) bool {
	s := stripLeadingComments(sqlText)
	upper := strings.ToUpper(s)
	first := firstSQLWord(upper)
	switch first {
	case "SELECT", "EXPLAIN", "VALUES":
		return true
	case "PRAGMA":
		// PRAGMA foo = bar sets a value; PRAGMA foo or PRAGMA foo('a=b') returns rows.
		return !containsCharOutsideQuotes(s, '=')
	case "WITH":
		if containsWordOutsideQuotes(upper, "RETURNING") {
			return true
		}
		for _, kw := range []string{"INSERT", "UPDATE", "DELETE"} {
			if hasTopLevelWriteVerb(upper, kw) {
				return false
			}
		}
		return true
	case "INSERT", "UPDATE", "DELETE", "REPLACE":
		return containsWordOutsideQuotes(upper, "RETURNING")
	default:
		return false
	}
}

func containsCharOutsideQuotes(s string, target byte) bool {
	n := len(s)
	for i := 0; i < n; i++ {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < n {
				if s[i] == q {
					if i+1 < n && s[i+1] == q {
						i++
						continue
					}
					break
				}
				i++
			}
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' {
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			i += 2
			for i+1 < n && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		if c == target {
			return true
		}
	}
	return false
}

func stripLeadingComments(s string) string {
	for {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "--") {
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = s[idx+1:]
				continue
			}
			return ""
		}
		if strings.HasPrefix(s, "/*") {
			if idx := strings.Index(s[2:], "*/"); idx >= 0 {
				s = s[idx+4:]
				continue
			}
			return ""
		}
		return s
	}
}

func firstSQLWord(s string) string {
	i := 0
	for i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') || s[i] == '_') {
		i++
	}
	return s[:i]
}

func containsWordOutsideQuotes(upper, word string) bool {
	inSingle := false
	inDouble := false
	for i := 0; i < len(upper); i++ {
		c := upper[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if inSingle || inDouble {
			continue
		}
		if strings.HasPrefix(upper[i:], word) {
			beforeOK := i == 0 || !isIdentChar(upper[i-1])
			afterIdx := i + len(word)
			afterOK := afterIdx == len(upper) || !isIdentChar(upper[afterIdx])
			if beforeOK && afterOK {
				return true
			}
		}
	}
	return false
}

func hasTopLevelWriteVerb(upper, verb string) bool {
	depth := 0
	inSingle := false
	inDouble := false
	for i := 0; i < len(upper); i++ {
		c := upper[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if inSingle || inDouble {
			continue
		}
		if c == '(' {
			depth++
			continue
		}
		if c == ')' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && strings.HasPrefix(upper[i:], verb) {
			beforeOK := i == 0 || !isIdentChar(upper[i-1])
			afterIdx := i + len(verb)
			afterOK := afterIdx == len(upper) || !isIdentChar(upper[afterIdx])
			if beforeOK && afterOK {
				return true
			}
		}
	}
	return false
}

func isIdentChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
}
