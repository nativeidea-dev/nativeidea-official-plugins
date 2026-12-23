package driver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

const (
	// DefaultMaxCellBytes caps inline cell previews to keep UI grids responsive.
	DefaultMaxCellBytes = 64 * 1024
	// DefaultPageSize is the default row limit per query page.
	DefaultPageSize = model.DefaultPageSize
)

var (
	// ErrReadOnly is returned when a write operation is attempted on a read-only session.
	ErrReadOnly = errors.New("connection is read-only")
	// ErrNotEditable is returned when inline grid edits target a view or keyless table.
	ErrNotEditable = errors.New("table is not editable without a primary key or rowid")
	// ErrUnsupportedEngine is returned when no driver is registered for the requested engine.
	ErrUnsupportedEngine = errors.New("unsupported database engine")
	// ErrUnsafeFilter is returned when a table WHERE filter contains disallowed SQL constructs.
	ErrUnsafeFilter = errors.New("unsafe WHERE filter expression")
	// ErrNoActiveTransaction is returned when Commit or Rollback is called without Begin.
	ErrNoActiveTransaction = errors.New("no active transaction")
	// ErrTransactionActive is returned when Begin is called while a transaction is already open.
	ErrTransactionActive = errors.New("transaction already active")
)

// DialFunc establishes a network connection (used to route traffic through SSH tunnels).
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// ConnectOptions bundles connection configuration, ephemeral runtime credentials, and optional dialer.
type ConnectOptions struct {
	Config      model.DataSourceConfig
	Credentials model.Credentials
	DialContext DialFunc
}

// QueryOptions configures execution limits for ad-hoc SQL queries.
type QueryOptions struct {
	PageSize     int
	PageOffset   int64
	MaxCellBytes int
	Schema       string
}

// SortSpec specifies one ORDER BY column and direction for QueryTablePage.
type SortSpec struct {
	Column string
	Desc   bool
}

// TablePageRequest requests a server-side paginated slice of a table or view.
type TablePageRequest struct {
	Schema       string
	Table        string
	Limit        int
	Offset       int64
	Sort         []SortSpec
	WhereFilter  string
	MaxCellBytes int
}

// ParameterizedStmt represents a prepared SQL statement and its bound arguments.
type ParameterizedStmt struct {
	SQL  string
	Args []any
}

// ExplainNode represents one step in an execution plan.
type ExplainNode struct {
	ID        int    `json:"id"`
	Parent    int    `json:"parent"`
	Operation string `json:"operation,omitempty"`
	Target    string `json:"target,omitempty"`
	Detail    string `json:"detail"`
	Cost      string `json:"cost,omitempty"`
}

// ExplainPlan holds the raw and structured output of an EXPLAIN query.
type ExplainPlan struct {
	Engine model.Engine  `json:"engine"`
	Format string        `json:"format"` // "text" | "json"
	Raw    string        `json:"raw"`
	Nodes  []ExplainNode `json:"nodes,omitempty"`
}

// ServerInfo summarizes database server metadata returned by TestConnection.
type ServerInfo struct {
	Engine   model.Engine `json:"engine"`
	Version  string       `json:"version"`
	Database string       `json:"database,omitempty"`
	ReadOnly bool         `json:"readOnly"`
}

// Session is an active connection to a single database data source.
type Session interface {
	Engine() model.Engine
	TestConnection(ctx context.Context) (*ServerInfo, error)
	IntrospectSchemas(ctx context.Context) ([]model.SchemaInfo, error)
	IntrospectTables(ctx context.Context, schema string) ([]model.TableInfo, error)
	IntrospectTableDetails(ctx context.Context, schema, table string) (*model.TableInfo, error)
	TableDDL(ctx context.Context, schema, table string) (string, error)
	Query(ctx context.Context, sql string, opts QueryOptions) (*model.QueryResult, error)
	QueryTablePage(ctx context.Context, req TablePageRequest) (*model.QueryResult, error)
	Explain(ctx context.Context, sql string) (*ExplainPlan, error)
	ExecDMLBatch(ctx context.Context, stmts []ParameterizedStmt) (int64, error)
	Begin(ctx context.Context) error
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
	InTransaction() bool
	Cancel(ctx context.Context) error
	Close() error
}

// Driver opens Sessions for a specific database engine.
type Driver interface {
	Engine() model.Engine
	Open(ctx context.Context, opts ConnectOptions) (Session, error)
}

// Registry maps database engines to their Driver implementations.
type Registry struct {
	mu      sync.RWMutex
	drivers map[model.Engine]Driver
}

// NewRegistry creates an empty Driver registry.
func NewRegistry() *Registry {
	return &Registry{drivers: make(map[model.Engine]Driver)}
}

// Register adds or replaces the driver for d.Engine().
func (r *Registry) Register(d Driver) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drivers[d.Engine()] = d
}

// Get returns the driver for engine, if registered.
func (r *Registry) Get(engine model.Engine) (Driver, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.drivers[engine]
	return d, ok
}

// Open validates opts.Config and opens a Session using the registered driver.
func (r *Registry) Open(ctx context.Context, opts ConnectOptions) (Session, error) {
	opts.Config.ApplyDefaults()
	if err := opts.Config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid data source config: %w", err)
	}
	d, ok := r.Get(opts.Config.Engine)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedEngine, opts.Config.Engine)
	}
	return d.Open(ctx, opts)
}
