package model

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Engine identifies a supported database engine.
type Engine string

const (
	EnginePostgres Engine = "postgres"
	EngineMySQL    Engine = "mysql"
	EngineSQLite   Engine = "sqlite"
	EngineRedis    Engine = "redis" // reserved for Phase 3
)

// Valid reports whether e is a known database engine.
func (e Engine) Valid() bool {
	switch e {
	case EnginePostgres, EngineMySQL, EngineSQLite, EngineRedis:
		return true
	default:
		return false
	}
}

// IsSQL reports whether e is a relational SQL engine.
func (e Engine) IsSQL() bool {
	switch e {
	case EnginePostgres, EngineMySQL, EngineSQLite:
		return true
	default:
		return false
	}
}

// DefaultPort returns the default TCP port for e, or 0 for file-based engines.
func (e Engine) DefaultPort() int {
	switch e {
	case EnginePostgres:
		return 5432
	case EngineMySQL:
		return 3306
	case EngineRedis:
		return 6379
	default:
		return 0
	}
}

// DisplayName returns a user-facing label for e.
func (e Engine) DisplayName() string {
	switch e {
	case EnginePostgres:
		return "PostgreSQL"
	case EngineMySQL:
		return "MySQL / MariaDB"
	case EngineSQLite:
		return "SQLite"
	case EngineRedis:
		return "Redis"
	default:
		return string(e)
	}
}

// ValidateIdent validates that a SQL identifier is non-empty and free of NUL bytes.
func ValidateIdent(ident string) error {
	if strings.TrimSpace(ident) == "" {
		return errors.New("identifier must not be empty")
	}
	if strings.ContainsRune(ident, '\x00') {
		return errors.New("identifier must not contain null byte")
	}
	return nil
}

// SafeQuoteIdent validates ident (rejecting empty or NUL bytes) and quotes it for e's dialect.
func (e Engine) SafeQuoteIdent(ident string) (string, error) {
	if err := ValidateIdent(ident); err != nil {
		return "", err
	}
	return e.QuoteIdent(ident), nil
}

// SafeQuoteTable validates schema (if non-empty) and table (rejecting NUL bytes) and quotes them.
func (e Engine) SafeQuoteTable(schema, table string) (string, error) {
	if err := ValidateIdent(table); err != nil {
		return "", fmt.Errorf("invalid table identifier: %w", err)
	}
	if strings.TrimSpace(schema) == "" {
		return e.QuoteIdent(table), nil
	}
	if strings.ContainsRune(schema, '\x00') {
		return "", errors.New("schema identifier must not contain null byte")
	}
	return e.QuoteIdent(schema) + "." + e.QuoteIdent(table), nil
}

// QuoteIdent quotes a SQL identifier according to the engine's dialect rules.
// Any NUL bytes are stripped defensively; callers accepting untrusted input should use SafeQuoteIdent.
func (e Engine) QuoteIdent(ident string) string {
	clean := strings.ReplaceAll(ident, "\x00", "")
	switch e {
	case EngineMySQL:
		return "`" + strings.ReplaceAll(clean, "`", "``") + "`"
	default:
		return `"` + strings.ReplaceAll(clean, `"`, `""`) + `"`
	}
}

// QuoteTable returns a dialect-quoted [schema.]table identifier.
func (e Engine) QuoteTable(schema, table string) string {
	if strings.TrimSpace(schema) == "" {
		return e.QuoteIdent(table)
	}
	return e.QuoteIdent(schema) + "." + e.QuoteIdent(table)
}

// Placeholder returns a 1-based parameter placeholder for the engine.
func (e Engine) Placeholder(index int) string {
	if e == EnginePostgres {
		return "$" + strconv.Itoa(index)
	}
	return "?"
}

// Scope constants for DataSourceConfig.Scope.
const (
	ScopeProject = "project"
	ScopeGlobal  = "global"
)

// ColorTag constants for DataSourceConfig.ColorTag.
const (
	ColorTagNone    = ""
	ColorTagProd    = "prod"
	ColorTagStaging = "staging"
	ColorTagDev     = "dev"
	ColorTagLocal   = "local"
)

// TxMode constants for DataSourceConfig.TxMode.
const (
	TxModeAuto   = "auto"
	TxModeManual = "manual"
)

// SSLMode constants for SSLConfig.Mode.
const (
	SSLModeDisable    = "disable"
	SSLModePrefer     = "prefer"
	SSLModeRequire    = "require"
	SSLModeVerifyCA   = "verify-ca"
	SSLModeVerifyFull = "verify-full"
)

// SSHMode constants for SSHConfig.Mode.
const (
	SSHModeIDEProfile = "ide_profile"
	SSHModeStandalone = "standalone"
)

// SSHAuthType constants for SSHConfig.AuthType.
const (
	SSHAuthKey      = "key"
	SSHAuthPassword = "password"
	SSHAuthAgent    = "agent"
)

// Default settings for query execution.
const (
	DefaultPageSize = 500
	MaxPageSize     = 10000
	DefaultTimeout  = 30
)

// SSLConfig holds TLS settings for a data source.
type SSLConfig struct {
	Mode               string `json:"mode,omitempty" yaml:"mode,omitempty"`
	CAPath             string `json:"caPath,omitempty" yaml:"ca_path,omitempty"`
	CertPath           string `json:"certPath,omitempty" yaml:"cert_path,omitempty"`
	KeyPath            string `json:"keyPath,omitempty" yaml:"key_path,omitempty"`
	InsecureSkipVerify bool   `json:"insecureSkipVerify,omitempty" yaml:"insecure_skip_verify,omitempty"`
}

// SSHConfig holds SSH tunnel configuration (strictly no secrets).
type SSHConfig struct {
	Enabled        bool   `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Mode           string `json:"mode,omitempty" yaml:"mode,omitempty"` // "ide_profile" | "standalone"
	ProfileID      string `json:"profileId,omitempty" yaml:"profile_id,omitempty"`
	Host           string `json:"host,omitempty" yaml:"host,omitempty"`
	Port           int    `json:"port,omitempty" yaml:"port,omitempty"`
	User           string `json:"user,omitempty" yaml:"user,omitempty"`
	AuthType       string `json:"authType,omitempty" yaml:"auth_type,omitempty"`
	KeyPath        string `json:"keyPath,omitempty" yaml:"key_path,omitempty"`
	KnownHostsPath string `json:"knownHostsPath,omitempty" yaml:"known_hosts_path,omitempty"`
}

// DataSourceConfig defines a persisted database connection configuration.
// Passwords and passphrases are NEVER stored or serialized on this struct.
type DataSourceConfig struct {
	ID              string    `json:"id" yaml:"id"`
	Name            string    `json:"name" yaml:"name"`
	Engine          Engine    `json:"engine" yaml:"engine"`
	Scope           string    `json:"scope,omitempty" yaml:"scope,omitempty"`
	ColorTag        string    `json:"colorTag,omitempty" yaml:"color_tag,omitempty"`
	Host            string    `json:"host,omitempty" yaml:"host,omitempty"`
	Port            int       `json:"port,omitempty" yaml:"port,omitempty"`
	Database        string    `json:"database,omitempty" yaml:"database,omitempty"`
	FilePath        string    `json:"filePath,omitempty" yaml:"file_path,omitempty"`
	Username        string    `json:"username,omitempty" yaml:"username,omitempty"`
	SavePassword    bool      `json:"savePassword,omitempty" yaml:"save_password,omitempty"`
	ReadOnly        bool      `json:"readOnly,omitempty" yaml:"read_only,omitempty"`
	SSL             SSLConfig `json:"ssl,omitempty" yaml:"ssl,omitempty"`
	SSH             SSHConfig `json:"ssh,omitempty" yaml:"ssh,omitempty"`
	StartupSQL      string    `json:"startupSql,omitempty" yaml:"startup_sql,omitempty"`
	TxMode          string    `json:"txMode,omitempty" yaml:"tx_mode,omitempty"`
	DefaultPageSize int       `json:"defaultPageSize,omitempty" yaml:"default_page_size,omitempty"`
	QueryTimeoutSec int       `json:"queryTimeoutSec,omitempty" yaml:"query_timeout_sec,omitempty"`
	SelectedSchemas []string  `json:"selectedSchemas,omitempty" yaml:"selected_schemas,omitempty"`
}

// Credentials holds ephemeral runtime-only secrets resolved from OS Keychain or user prompt.
// All fields are tagged json:"-" and yaml:"-" to prevent accidental serialization.
type Credentials struct {
	Password      string `json:"-" yaml:"-"`
	SSHPassword   string `json:"-" yaml:"-"`
	SSHPassphrase string `json:"-" yaml:"-"`
}

// ApplyDefaults fills empty optional fields with safe defaults.
func (c *DataSourceConfig) ApplyDefaults() {
	if c.Scope == "" {
		c.Scope = ScopeProject
	}
	if c.TxMode == "" {
		c.TxMode = TxModeAuto
	}
	if c.DefaultPageSize <= 0 {
		c.DefaultPageSize = DefaultPageSize
	} else if c.DefaultPageSize > MaxPageSize {
		c.DefaultPageSize = MaxPageSize
	}
	if c.QueryTimeoutSec <= 0 {
		c.QueryTimeoutSec = DefaultTimeout
	}
	if c.Engine != EngineSQLite && c.Port <= 0 {
		c.Port = c.Engine.DefaultPort()
	}
	if c.Engine != EngineSQLite && c.Host == "" {
		c.Host = "127.0.0.1"
	}
	if c.SSL.Mode == "" {
		c.SSL.Mode = SSLModeDisable
	}
	if c.SSH.Enabled {
		if c.SSH.Mode == "" {
			c.SSH.Mode = SSHModeStandalone
		}
		if c.SSH.Mode == SSHModeStandalone && c.SSH.Port <= 0 {
			c.SSH.Port = 22
		}
	}
}

// ValidateDataSourceID enforces a strict safe character set ([A-Za-z0-9._-]) and rejects
// empty strings, ".", "..", colons, path separators, whitespace, and control characters.
func ValidateDataSourceID(id string) error {
	if id == "" || strings.TrimSpace(id) != id {
		return errors.New("data source id is required and must not contain surrounding whitespace")
	}
	if id == "." || id == ".." {
		return fmt.Errorf("invalid data source id %q", id)
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		ok := (b >= 'a' && b <= 'z') ||
			(b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') ||
			b == '.' || b == '_' || b == '-'
		if !ok {
			return fmt.Errorf("invalid data source id %q: only [A-Za-z0-9._-] allowed", id)
		}
	}
	return nil
}

// Validate checks that c has valid required fields and option values.
func (c DataSourceConfig) Validate() error {
	if err := ValidateDataSourceID(c.ID); err != nil {
		return err
	}
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("data source name is required")
	}
	if !c.Engine.Valid() {
		return fmt.Errorf("unsupported database engine %q", c.Engine)
	}
	switch c.Scope {
	case "", ScopeProject, ScopeGlobal:
	default:
		return fmt.Errorf("invalid scope %q", c.Scope)
	}
	switch c.ColorTag {
	case ColorTagNone, ColorTagProd, ColorTagStaging, ColorTagDev, ColorTagLocal:
	default:
		return fmt.Errorf("invalid color tag %q", c.ColorTag)
	}
	switch c.TxMode {
	case "", TxModeAuto, TxModeManual:
	default:
		return fmt.Errorf("invalid transaction mode %q", c.TxMode)
	}
	if c.DefaultPageSize < 0 || c.DefaultPageSize > MaxPageSize {
		return fmt.Errorf("default page size %d out of bounds (1..%d)", c.DefaultPageSize, MaxPageSize)
	}
	if c.QueryTimeoutSec < 0 {
		return fmt.Errorf("query timeout %d must be non-negative", c.QueryTimeoutSec)
	}
	if c.Engine == EngineSQLite {
		if strings.TrimSpace(c.FilePath) == "" {
			return errors.New("sqlite filePath is required")
		}
		if strings.ContainsRune(c.FilePath, '\x00') {
			return errors.New("sqlite filePath contains null byte")
		}
	} else {
		if c.Port < 0 || c.Port > 65535 {
			return fmt.Errorf("invalid port %d", c.Port)
		}
	}
	switch c.SSL.Mode {
	case "", SSLModeDisable, SSLModePrefer, SSLModeRequire, SSLModeVerifyCA, SSLModeVerifyFull:
	default:
		return fmt.Errorf("invalid ssl mode %q", c.SSL.Mode)
	}
	for _, p := range []string{c.SSL.CAPath, c.SSL.CertPath, c.SSL.KeyPath, c.SSH.KeyPath, c.SSH.KnownHostsPath} {
		if strings.ContainsRune(p, '\x00') {
			return errors.New("file path contains null byte")
		}
	}
	if c.SSH.Enabled {
		switch c.SSH.Mode {
		case SSHModeIDEProfile:
			if strings.TrimSpace(c.SSH.ProfileID) == "" {
				return errors.New("ssh profileId is required for ide_profile mode")
			}
		case "", SSHModeStandalone:
			if strings.TrimSpace(c.SSH.Host) == "" {
				return errors.New("ssh host is required for standalone mode")
			}
			if c.SSH.Port < 0 || c.SSH.Port > 65535 {
				return fmt.Errorf("invalid ssh port %d", c.SSH.Port)
			}
		default:
			return fmt.Errorf("invalid ssh mode %q", c.SSH.Mode)
		}
	}
	return nil
}

// TableKind classifies database relation objects.
type TableKind string

const (
	TableKindTable            TableKind = "table"
	TableKindView             TableKind = "view"
	TableKindMaterializedView TableKind = "materialized_view"
)

// SchemaCatalog caches introspected metadata for a data source.
type SchemaCatalog struct {
	DataSourceID string       `json:"dataSourceId"`
	Engine       Engine       `json:"engine"`
	Schemas      []SchemaInfo `json:"schemas"`
	UpdatedAt    time.Time    `json:"updatedAt"`
}

// FindTable locates a table by schema and name (case-insensitive fallback).
// When schema is empty, searches default schemas first, then all schemas.
func (c *SchemaCatalog) FindTable(schema, table string) (*TableInfo, string) {
	if c == nil || strings.TrimSpace(table) == "" {
		return nil, ""
	}
	targetSchema := strings.TrimSpace(schema)
	targetTable := strings.TrimSpace(table)

	searchSchema := func(s *SchemaInfo) *TableInfo {
		for i := range s.Tables {
			if s.Tables[i].Name == targetTable {
				return &s.Tables[i]
			}
		}
		for i := range s.Tables {
			if strings.EqualFold(s.Tables[i].Name, targetTable) {
				return &s.Tables[i]
			}
		}
		return nil
	}

	if targetSchema != "" {
		for i := range c.Schemas {
			if c.Schemas[i].Name == targetSchema || strings.EqualFold(c.Schemas[i].Name, targetSchema) {
				if t := searchSchema(&c.Schemas[i]); t != nil {
					return t, c.Schemas[i].Name
				}
			}
		}
		return nil, ""
	}

	for i := range c.Schemas {
		if c.Schemas[i].IsDefault {
			if t := searchSchema(&c.Schemas[i]); t != nil {
				return t, c.Schemas[i].Name
			}
		}
	}
	for i := range c.Schemas {
		if !c.Schemas[i].IsDefault {
			if t := searchSchema(&c.Schemas[i]); t != nil {
				return t, c.Schemas[i].Name
			}
		}
	}
	return nil, ""
}

// SchemaInfo describes a single database schema/namespace.
type SchemaInfo struct {
	Name      string        `json:"name"`
	IsDefault bool          `json:"isDefault,omitempty"`
	Tables    []TableInfo   `json:"tables,omitempty"`
	Routines  []RoutineInfo `json:"routines,omitempty"`
}

// TableInfo describes a table, view, or materialized view.
type TableInfo struct {
	Schema        string           `json:"schema"`
	Name          string           `json:"name"`
	Kind          TableKind        `json:"kind"`
	Comment       string           `json:"comment,omitempty"`
	RowEstimate   int64            `json:"rowEstimate,omitempty"`
	Columns       []ColumnInfo     `json:"columns,omitempty"`
	Indexes       []IndexInfo      `json:"indexes,omitempty"`
	ForeignKeys   []ForeignKeyInfo `json:"foreignKeys,omitempty"`
	DetailsLoaded bool             `json:"detailsLoaded,omitempty"`
}

// ColumnInfo describes a single table/view column.
type ColumnInfo struct {
	Name          string `json:"name"`
	DataType      string `json:"dataType"`
	Nullable      bool   `json:"nullable"`
	DefaultExpr   string `json:"defaultExpr,omitempty"`
	HasDefault    bool   `json:"hasDefault,omitempty"`
	PrimaryKey    bool   `json:"primaryKey,omitempty"`
	AutoIncrement bool   `json:"autoIncrement,omitempty"`
	Comment       string `json:"comment,omitempty"`
	Ordinal       int    `json:"ordinal,omitempty"`
}

// IndexInfo describes a table index.
type IndexInfo struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Unique  bool     `json:"unique,omitempty"`
	Primary bool     `json:"primary,omitempty"`
	Type    string   `json:"type,omitempty"`
}

// ForeignKeyInfo describes a foreign key constraint.
type ForeignKeyInfo struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	RefSchema  string   `json:"refSchema,omitempty"`
	RefTable   string   `json:"refTable"`
	RefColumns []string `json:"refColumns"`
	OnUpdate   string   `json:"onUpdate,omitempty"`
	OnDelete   string   `json:"onDelete,omitempty"`
}

// RoutineInfo describes a stored procedure or function.
type RoutineInfo struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // "function" | "procedure"
	ReturnType string `json:"returnType,omitempty"`
	Signature  string `json:"signature,omitempty"`
	Comment    string `json:"comment,omitempty"`
}

// RawKind classifies a CellValue's underlying data type for formatting and export.
type RawKind string

const (
	KindNull   RawKind = "null"
	KindBool   RawKind = "bool"
	KindInt    RawKind = "int"
	KindFloat  RawKind = "float"
	KindString RawKind = "string"
	KindBytes  RawKind = "bytes"
	KindTime   RawKind = "time"
	KindJSON   RawKind = "json"
	KindUUID   RawKind = "uuid"
	KindOther  RawKind = "other"
)

// CellValue represents a single result cell with null/truncation metadata.
type CellValue struct {
	IsNull        bool    `json:"isNull,omitempty"`
	Display       string  `json:"display,omitempty"`
	RawKind       RawKind `json:"rawKind"`
	Truncated     bool    `json:"truncated,omitempty"`
	OriginalBytes int     `json:"originalBytes,omitempty"`
}

// NullCell returns a canonical NULL CellValue.
func NullCell() CellValue {
	return CellValue{IsNull: true, RawKind: KindNull}
}

// ColumnMeta describes one column in a QueryResult.
type ColumnMeta struct {
	Name       string `json:"name"`
	DataType   string `json:"dataType,omitempty"`
	Nullable   bool   `json:"nullable"`
	PrimaryKey bool   `json:"primaryKey,omitempty"`
	Editable   bool   `json:"editable,omitempty"`
}

// EditableTableMeta captures table identity and key columns required for safe inline grid edits.
type EditableTableMeta struct {
	Schema     string       `json:"schema,omitempty"`
	Table      string       `json:"table"`
	KeyColumns []string     `json:"keyColumns"`
	UseRowID   bool         `json:"useRowId,omitempty"`
	Columns    []ColumnMeta `json:"columns,omitempty"`
}

// QueryResult is the normalized result of executing a query or statement.
type QueryResult struct {
	Columns       []ColumnMeta       `json:"columns,omitempty"`
	Rows          [][]CellValue      `json:"rows,omitempty"`
	AffectedRows  int64              `json:"affectedRows,omitempty"`
	ElapsedMs     int64              `json:"elapsedMs"`
	TotalRows     int64              `json:"totalRows"` // -1 when unknown
	PageOffset    int64              `json:"pageOffset,omitempty"`
	HasMore       bool               `json:"hasMore,omitempty"`
	Warnings      []string           `json:"warnings,omitempty"`
	EditableTable *EditableTableMeta `json:"editableTable,omitempty"`
	Statement     string             `json:"statement,omitempty"`
}

// CellEdit represents an inline modification to a single cell in an existing row.
type CellEdit struct {
	RowIndex  int                  `json:"rowIndex"`
	Column    string               `json:"column"`
	Value     string               `json:"value,omitempty"`
	SetNull   bool                 `json:"setNull,omitempty"`
	KeyValues map[string]CellValue `json:"keyValues"`
}

// RowInsert represents a new row staged for insertion in the data grid.
type RowInsert struct {
	Values      map[string]string `json:"values"`
	NullColumns map[string]bool   `json:"nullColumns,omitempty"`
}

// RowDelete represents an existing row staged for deletion in the data grid.
type RowDelete struct {
	RowIndex  int                  `json:"rowIndex"`
	KeyValues map[string]CellValue `json:"keyValues"`
}

// GridEditDelta aggregates pending inline grid edits for transactional submission.
type GridEditDelta struct {
	ModifiedCells []CellEdit  `json:"modifiedCells,omitempty"`
	InsertedRows  []RowInsert `json:"insertedRows,omitempty"`
	DeletedRows   []RowDelete `json:"deletedRows,omitempty"`
}

// IsEmpty reports whether delta contains no edits.
func (d GridEditDelta) IsEmpty() bool {
	return len(d.ModifiedCells) == 0 && len(d.InsertedRows) == 0 && len(d.DeletedRows) == 0
}

// HistoryEntry records one executed SQL statement in the local query history log.
type HistoryEntry struct {
	Timestamp    time.Time `json:"timestamp"`
	DataSourceID string    `json:"dataSourceId"`
	Schema       string    `json:"schema,omitempty"`
	SQL          string    `json:"sql"`
	ElapsedMs    int64     `json:"elapsedMs"`
	RowsAffected int64     `json:"rowsAffected,omitempty"`
	ErrText      string    `json:"errText,omitempty"`
}
