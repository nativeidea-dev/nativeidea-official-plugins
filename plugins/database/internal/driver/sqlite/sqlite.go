package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// Driver implements driver.Driver for SQLite using pure-Go Wasm/wazero (github.com/ncruces/go-sqlite3).
type Driver struct{}

// NewDriver creates a pure-Go SQLite Driver.
func NewDriver() *Driver { return &Driver{} }

// Engine returns model.EngineSQLite.
func (d *Driver) Engine() model.Engine { return model.EngineSQLite }

// BuildDSN constructs a SQLite URI DSN honoring read-only and PRAGMA settings.
func BuildDSN(cfg model.DataSourceConfig) (string, error) {
	fp := strings.TrimSpace(cfg.FilePath)
	if fp == "" {
		return "", errors.New("sqlite filePath is required")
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

	slashed := filepath.ToSlash(fp)
	escapedPath := escapeSQLiteURIPath(slashed)
	return "file:" + escapedPath + "?" + params.Encode(), nil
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
		if _, err := db.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("enforce sqlite query_only: %w", err)
		}
		var qo int
		if err := db.QueryRowContext(ctx, "PRAGMA query_only").Scan(&qo); err != nil || qo != 1 {
			_ = db.Close()
			return nil, fmt.Errorf("verify sqlite query_only failed (value=%d, err=%v)", qo, err)
		}
	}

	if stmt := strings.TrimSpace(cfg.StartupSQL); stmt != "" {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("execute startup sql: %w", err)
		}
	}

	return &Session{
		cfg: cfg,
		db:  db,
	}, nil
}

// Session implements driver.Session for SQLite.
type Session struct {
	cfg model.DataSourceConfig
	db  *sql.DB

	txMu sync.Mutex
	tx   *sql.Tx

	cancelMu     sync.Mutex
	activeCancel context.CancelFunc
	closed       bool
}

// Engine returns model.EngineSQLite.
func (s *Session) Engine() model.Engine { return model.EngineSQLite }

type queryRunner interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Session) runner() queryRunner {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	if s.tx != nil {
		return s.tx
	}
	return s.db
}

func (s *Session) withCancel(ctx context.Context) (context.Context, func()) {
	cctx, cancel := context.WithCancel(ctx)
	s.cancelMu.Lock()
	s.activeCancel = cancel
	s.cancelMu.Unlock()
	return cctx, func() {
		s.cancelMu.Lock()
		s.activeCancel = nil
		s.cancelMu.Unlock()
		cancel()
	}
}

// TestConnection verifies connectivity and returns SQLite version & read-only status.
func (s *Session) TestConnection(ctx context.Context) (*driver.ServerInfo, error) {
	var version string
	if err := s.runner().QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version); err != nil {
		return nil, fmt.Errorf("sqlite version check: %w", err)
	}
	var qo int
	_ = s.runner().QueryRowContext(ctx, "PRAGMA query_only").Scan(&qo)
	return &driver.ServerInfo{
		Engine:   model.EngineSQLite,
		Version:  version,
		Database: s.cfg.FilePath,
		ReadOnly: s.cfg.ReadOnly || qo == 1,
	}, nil
}

// IntrospectSchemas lists attached SQLite databases ("main", "temp", etc.).
func (s *Session) IntrospectSchemas(ctx context.Context) ([]model.SchemaInfo, error) {
	rows, err := s.runner().QueryContext(ctx, "PRAGMA database_list")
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
	schema = normalizeSQLiteSchema(schema)
	master := model.EngineSQLite.QuoteIdent(schema) + ".sqlite_master"
	q := fmt.Sprintf(`SELECT name, type FROM %s WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite_%%' ORDER BY name`, master)

	rows, err := s.runner().QueryContext(ctx, q)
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
	schema = normalizeSQLiteSchema(schema)
	if strings.TrimSpace(table) == "" {
		return nil, errors.New("table name is required")
	}

	master := model.EngineSQLite.QuoteIdent(schema) + ".sqlite_master"
	var objType string
	var ddl sql.NullString
	err := s.runner().QueryRowContext(ctx,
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

	// Columns via PRAGMA table_info.
	cols, err := s.introspectColumns(ctx, schema, table, autoInc)
	if err != nil {
		return nil, err
	}
	info.Columns = cols

	if kind == model.TableKindTable {
		idxs, err := s.introspectIndexes(ctx, schema, table)
		if err != nil {
			return nil, err
		}
		info.Indexes = idxs

		fks, err := s.introspectForeignKeys(ctx, schema, table)
		if err != nil {
			return nil, err
		}
		info.ForeignKeys = fks
	}

	return info, nil
}

func (s *Session) introspectColumns(ctx context.Context, schema, table string, hasAutoInc bool) ([]model.ColumnInfo, error) {
	q := fmt.Sprintf("PRAGMA %s.table_info(%s)", model.EngineSQLite.QuoteIdent(schema), model.EngineSQLite.QuoteIdent(table))
	rows, err := s.runner().QueryContext(ctx, q)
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

func (s *Session) introspectIndexes(ctx context.Context, schema, table string) ([]model.IndexInfo, error) {
	q := fmt.Sprintf("PRAGMA %s.index_list(%s)", model.EngineSQLite.QuoteIdent(schema), model.EngineSQLite.QuoteIdent(table))
	rows, err := s.runner().QueryContext(ctx, q)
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
		iq := fmt.Sprintf("PRAGMA %s.index_info(%s)", model.EngineSQLite.QuoteIdent(schema), model.EngineSQLite.QuoteIdent(ri.name))
		irows, err := s.runner().QueryContext(ctx, iq)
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

func (s *Session) introspectForeignKeys(ctx context.Context, schema, table string) ([]model.ForeignKeyInfo, error) {
	q := fmt.Sprintf("PRAGMA %s.foreign_key_list(%s)", model.EngineSQLite.QuoteIdent(schema), model.EngineSQLite.QuoteIdent(table))
	rows, err := s.runner().QueryContext(ctx, q)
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
	sort.Ints(ids)

	fks := make([]model.ForeignKeyInfo, 0, len(ids))
	for _, id := range ids {
		parts := grouped[id]
		sort.Slice(parts, func(i, j int) bool { return parts[i].seq < parts[j].seq })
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
	schema = normalizeSQLiteSchema(schema)
	master := model.EngineSQLite.QuoteIdent(schema) + ".sqlite_master"

	var mainDDL sql.NullString
	err := s.runner().QueryRowContext(ctx,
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

	rows, err := s.runner().QueryContext(ctx,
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

// Query executes an ad-hoc SQL statement with row-limit and cell-byte caps.
func (s *Session) Query(ctx context.Context, sqlText string, opts driver.QueryOptions) (*model.QueryResult, error) {
	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		return nil, errors.New("empty sql statement")
	}

	limit := driver.NormalizePageLimit(opts.PageSize)
	maxCell := driver.NormalizeMaxCellBytes(opts.MaxCellBytes)

	cctx, done := s.withCancel(ctx)
	defer done()

	start := time.Now()
	if expectsRows(trimmed) {
		rows, err := s.runner().QueryContext(cctx, trimmed)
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

	execRes, err := s.runner().ExecContext(cctx, trimmed)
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
	schema := normalizeSQLiteSchema(req.Schema)
	req.Schema = schema

	info, err := s.IntrospectTableDetails(ctx, schema, req.Table)
	if err != nil {
		return nil, err
	}

	allowedCols := make(map[string]bool, len(info.Columns)+1)
	pkSet := make(map[string]bool)
	var keyCols []string
	hasExplicitRowIDCol := false
	for _, col := range info.Columns {
		allowedCols[col.Name] = true
		if strings.EqualFold(col.Name, "rowid") {
			hasExplicitRowIDCol = true
		}
		if col.PrimaryKey {
			pkSet[col.Name] = true
			keyCols = append(keyCols, col.Name)
		}
	}

	var editable *model.EditableTableMeta
	selectCols := "*"
	if info.Kind == model.TableKindTable {
		if len(keyCols) > 0 {
			editable = &model.EditableTableMeta{
				Schema:     schema,
				Table:      req.Table,
				KeyColumns: keyCols,
			}
		} else {
			ddl, _ := s.TableDDL(ctx, schema, req.Table)
			if !strings.Contains(strings.ToUpper(ddl), "WITHOUT ROWID") {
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
	rows, err := s.runner().QueryContext(cctx, dataSQL)
	if err != nil {
		return nil, err
	}

	res, err := scanSQLRows(rows, limit, driver.NormalizeMaxCellBytes(req.MaxCellBytes))
	_ = rows.Close()
	if err != nil {
		return nil, err
	}

	// Enrich column metadata with introspected nullability, PK, and editability.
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
	if err := s.runner().QueryRowContext(cctx, countSQL).Scan(&total); err == nil {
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
	cctx, done := s.withCancel(ctx)
	defer done()

	rows, err := s.runner().QueryContext(cctx, "EXPLAIN QUERY PLAN "+trimmed)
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

	cctx, done := s.withCancel(ctx)
	defer done()

	s.txMu.Lock()
	existingTx := s.tx
	s.txMu.Unlock()

	if existingTx != nil {
		const sp = "nativeidea_dml_batch"
		if _, err := existingTx.ExecContext(cctx, "SAVEPOINT "+sp); err != nil {
			return 0, fmt.Errorf("create savepoint: %w", err)
		}
		var total int64
		for i, st := range stmts {
			res, err := existingTx.ExecContext(cctx, st.SQL, st.Args...)
			if err != nil {
				_, _ = existingTx.ExecContext(context.Background(), "ROLLBACK TO SAVEPOINT "+sp)
				_, _ = existingTx.ExecContext(context.Background(), "RELEASE SAVEPOINT "+sp)
				return 0, fmt.Errorf("statement %d failed: %w", i+1, err)
			}
			aff, _ := res.RowsAffected()
			total += aff
		}
		if _, err := existingTx.ExecContext(cctx, "RELEASE SAVEPOINT "+sp); err != nil {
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
	s.txMu.Lock()
	defer s.txMu.Unlock()
	if s.tx != nil {
		return driver.ErrTransactionActive
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: s.cfg.ReadOnly})
	if err != nil {
		return err
	}
	s.tx = tx
	return nil
}

// Commit commits the active manual transaction.
func (s *Session) Commit(_ context.Context) error {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	if s.tx == nil {
		return driver.ErrNoActiveTransaction
	}
	tx := s.tx
	s.tx = nil
	return tx.Commit()
}

// Rollback rolls back the active manual transaction.
func (s *Session) Rollback(_ context.Context) error {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	if s.tx == nil {
		return driver.ErrNoActiveTransaction
	}
	tx := s.tx
	s.tx = nil
	return tx.Rollback()
}

// InTransaction reports whether a manual transaction is currently active.
func (s *Session) InTransaction() bool {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	return s.tx != nil
}

// Cancel interrupts the currently executing query via context cancellation.
func (s *Session) Cancel(_ context.Context) error {
	s.cancelMu.Lock()
	cancel := s.activeCancel
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// Close rolls back any active transaction and closes the underlying database handle.
func (s *Session) Close() error {
	s.cancelMu.Lock()
	if s.activeCancel != nil {
		s.activeCancel()
		s.activeCancel = nil
	}
	if s.closed {
		s.cancelMu.Unlock()
		return nil
	}
	s.closed = true
	s.cancelMu.Unlock()

	s.txMu.Lock()
	if s.tx != nil {
		_ = s.tx.Rollback()
		s.tx = nil
	}
	s.txMu.Unlock()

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

func expectsRows(sqlText string) bool {
	s := stripLeadingComments(sqlText)
	upper := strings.ToUpper(s)
	first := firstSQLWord(upper)
	switch first {
	case "SELECT", "EXPLAIN", "VALUES":
		return true
	case "PRAGMA":
		// PRAGMA foo = bar sets a value; PRAGMA foo or PRAGMA foo(...) returns rows.
		return !strings.Contains(upper, "=")
	case "WITH":
		if containsWordOutsideQuotes(upper, "RETURNING") {
			return true
		}
		// Check whether CTE is followed by INSERT/UPDATE/DELETE rather than SELECT.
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
