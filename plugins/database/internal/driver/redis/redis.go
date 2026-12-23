package redis

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

const (
	// DefaultScanLimit bounds each SCAN page so large Redis keyspaces never freeze or OOM.
	DefaultScanLimit = 500
	// MaxScanLimit caps any single SCAN request.
	MaxScanLimit = 2000
	// MaxScanRounds caps consecutive empty SCAN rounds for sparse patterns.
	MaxScanRounds = 64
	// DefaultNamespaceDelimiter splits Redis keys into hierarchical namespaces.
	DefaultNamespaceDelimiter = ":"
)

// largeHashScanThreshold controls when InspectKey switches from HGETALL to bounded HSCAN.
var largeHashScanThreshold int64 = 1000

// Driver implements driver.Driver for Redis using pure-Go github.com/redis/go-redis/v9.
type Driver struct{}

// NewDriver creates a Redis Driver.
func NewDriver() *Driver { return &Driver{} }

// Engine returns model.EngineRedis.
func (d *Driver) Engine() model.Engine { return model.EngineRedis }

// ParseDBIndex parses a Redis database identifier (e.g. "", "0", "3", "db2") into a 0-based DB index.
func ParseDBIndex(raw string) (int, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return 0, nil
	}
	s = strings.TrimPrefix(s, "db")
	idx, err := strconv.Atoi(s)
	if err != nil || idx < 0 || idx > 15 {
		return 0, fmt.Errorf("invalid redis database index %q (expected 0..15)", raw)
	}
	return idx, nil
}

// FormatDBName formats a 0-based Redis database index as "dbN".
func FormatDBName(db int) string {
	if db < 0 {
		db = 0
	}
	return "db" + strconv.Itoa(db)
}

// BuildClientOptions builds *goredis.Options from driver.ConnectOptions, supporting
// custom SSH dialers, TLS/mTLS (including TLS over SSH tunnel), ACL username/password,
// and database index selection.
func BuildClientOptions(opts driver.ConnectOptions) (*goredis.Options, error) {
	cfg := opts.Config
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	dbIdx, err := ParseDBIndex(cfg.Database)
	if err != nil {
		return nil, err
	}

	timeout := time.Duration(cfg.QueryTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = time.Duration(model.DefaultTimeout) * time.Second
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	tlsCfg, err := driver.BuildTLSConfig(cfg.SSL, cfg.Host)
	if err != nil {
		return nil, fmt.Errorf("build redis tls config: %w", err)
	}

	ropts := &goredis.Options{
		Addr:            addr,
		Username:        strings.TrimSpace(cfg.Username),
		Password:        opts.Credentials.Password,
		DB:              dbIdx,
		TLSConfig:       tlsCfg,
		DialTimeout:     timeout,
		ReadTimeout:     timeout,
		WriteTimeout:    timeout,
		PoolSize:        4,
		MinIdleConns:    0,
		DisableIdentity: true,
		// Disable Redis Enterprise maintenance notifications so standard/mini servers
		// receive clean RESP2/RESP3 commands without extra background goroutines.
		MaintNotificationsConfig: &maintnotifications.Config{
			Mode: maintnotifications.ModeDisabled,
		},
	}

	if opts.DialContext != nil {
		baseDial := opts.DialContext
		if tlsCfg != nil {
			tlsClone := tlsCfg.Clone()
			ropts.Dialer = func(ctx context.Context, network, targetAddr string) (net.Conn, error) {
				rawConn, dialErr := baseDial(ctx, network, targetAddr)
				if dialErr != nil {
					return nil, dialErr
				}
				tlsConn := tls.Client(rawConn, tlsClone)
				if hsErr := tlsConn.HandshakeContext(ctx); hsErr != nil {
					_ = rawConn.Close()
					return nil, hsErr
				}
				return tlsConn, nil
			}
		} else {
			ropts.Dialer = baseDial
		}
	}

	return ropts, nil
}

// readOnlyHook enforces Layer-3 read-only protection directly in the go-redis command pipeline
// so no write command can ever be transmitted when ReadOnly == true.
type readOnlyHook struct{}

func (readOnlyHook) DialHook(next goredis.DialHook) goredis.DialHook {
	return next
}

func (readOnlyHook) ProcessHook(next goredis.ProcessHook) goredis.ProcessHook {
	return func(ctx context.Context, cmd goredis.Cmder) error {
		if !isWireCommandAllowedReadOnly(cmd.Args()) {
			return fmt.Errorf("%w: blocked Redis command %q", driver.ErrReadOnly, cmd.Name())
		}
		return next(ctx, cmd)
	}
}

func (readOnlyHook) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []goredis.Cmder) error {
		for _, cmd := range cmds {
			if !isWireCommandAllowedReadOnly(cmd.Args()) {
				return fmt.Errorf("%w: blocked Redis command %q", driver.ErrReadOnly, cmd.Name())
			}
		}
		return next(ctx, cmds)
	}
}

func isWireCommandAllowedReadOnly(rawArgs []any) bool {
	if len(rawArgs) == 0 {
		return true
	}
	args := make([]string, 0, len(rawArgs))
	for _, a := range rawArgs {
		args = append(args, fmt.Sprint(a))
	}
	cmd := strings.ToUpper(strings.TrimSpace(args[0]))
	// Connection handshake / auth / replica-read-only commands permitted on wire.
	switch cmd {
	case "AUTH", "HELLO", "SELECT", "PING", "READONLY", "QUIT":
		return true
	case "CLIENT":
		if len(args) >= 2 && strings.EqualFold(args[1], "SETINFO") {
			return true
		}
	}
	return ClassifyCommand(args).IsReadOnly
}

// Open connects to Redis, installs the Layer-3 read-only hook when configured, and verifies connectivity via PING.
func (d *Driver) Open(ctx context.Context, opts driver.ConnectOptions) (driver.Session, error) {
	ropts, err := BuildClientOptions(opts)
	if err != nil {
		return nil, err
	}
	client := goredis.NewClient(ropts)
	if opts.Config.ReadOnly {
		client.AddHook(readOnlyHook{})
	}
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("connect redis: %w", err)
	}
	return &Session{
		cfg:       opts.Config,
		baseOpts:  ropts,
		client:    client,
		db:        ropts.DB,
		dbClients: map[int]*goredis.Client{ropts.DB: client},
	}, nil
}

// DatabaseInfo describes one Redis logical database discovered via INFO keyspace.
type DatabaseInfo struct {
	Index        int    `json:"index"`
	Name         string `json:"name"`
	KeysCount    int64  `json:"keysCount"`
	ExpiresCount int64  `json:"expiresCount"`
	IsDefault    bool   `json:"isDefault,omitempty"`
}

// KeyMeta captures lightweight metadata for a Redis key shown in Explorer and Key Inspector.
type KeyMeta struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	TTLSeconds  int64  `json:"ttlSeconds"`  // -1 persistent, -2 missing, >=0 seconds
	PTTLMs      int64  `json:"pttlMs"`      // -1 persistent, -2 missing, >=0 ms
	MemoryBytes int64  `json:"memoryBytes"` // -1 when MEMORY USAGE unavailable
	Length      int64  `json:"length"`      // -1 when unknown
}

// KeyScanPage holds one bounded SCAN page of Redis keys.
type KeyScanPage struct {
	DB         int       `json:"db"`
	Pattern    string    `json:"pattern,omitempty"`
	Keys       []KeyMeta `json:"keys"`
	NextCursor uint64    `json:"nextCursor"`
	HasMore    bool      `json:"hasMore"`
}

// KeyInspection bundles key metadata with its structured tabular value representation.
type KeyInspection struct {
	DB     int                `json:"db"`
	Meta   KeyMeta            `json:"meta"`
	Result *model.QueryResult `json:"result"`
}

// KeyTreeNode represents either a namespace folder or a leaf key in the hierarchical key tree.
type KeyTreeNode struct {
	Name       string        `json:"name"`
	FullPath   string        `json:"fullPath"`
	IsFolder   bool          `json:"isFolder"`
	KeyCount   int           `json:"keyCount,omitempty"`
	KeyMeta    *KeyMeta      `json:"keyMeta,omitempty"`
	Children   []KeyTreeNode `json:"children,omitempty"`
	LeafCursor bool          `json:"leafCursor,omitempty"`
}

// GroupKeysByNamespace organizes flat Redis keys into a sorted hierarchical namespace tree
// split by delimiter (default ":"). Keys that share a name with a namespace prefix are preserved
// cleanly alongside the folder without collisions.
func GroupKeysByNamespace(keys []KeyMeta, delimiter string) []KeyTreeNode {
	if delimiter == "" {
		delimiter = DefaultNamespaceDelimiter
	}

	type folderBuilder struct {
		name     string
		fullPath string
		folders  map[string]*folderBuilder
		leaves   []KeyMeta
	}

	root := &folderBuilder{
		folders: make(map[string]*folderBuilder),
	}

	for _, km := range keys {
		rawParts := strings.Split(km.Key, delimiter)
		// Filter out leading/trailing empty parts only if there are non-empty segments;
		// keep the full key name intact on the leaf KeyMeta.
		var parts []string
		for _, p := range rawParts {
			if p != "" {
				parts = append(parts, p)
			}
		}
		if len(parts) <= 1 {
			root.leaves = append(root.leaves, km)
			continue
		}

		cur := root
		var prefixParts []string
		for i := 0; i < len(parts)-1; i++ {
			seg := parts[i]
			prefixParts = append(prefixParts, seg)
			child, ok := cur.folders[seg]
			if !ok {
				child = &folderBuilder{
					name:     seg,
					fullPath: strings.Join(prefixParts, delimiter),
					folders:  make(map[string]*folderBuilder),
				}
				cur.folders[seg] = child
			}
			cur = child
		}
		cur.leaves = append(cur.leaves, km)
	}

	var build func(fb *folderBuilder) ([]KeyTreeNode, int)
	build = func(fb *folderBuilder) ([]KeyTreeNode, int) {
		folderNames := make([]string, 0, len(fb.folders))
		for name := range fb.folders {
			folderNames = append(folderNames, name)
		}
		sort.Strings(folderNames)

		sort.Slice(fb.leaves, func(i, j int) bool {
			return fb.leaves[i].Key < fb.leaves[j].Key
		})

		nodes := make([]KeyTreeNode, 0, len(folderNames)+len(fb.leaves))
		totalLeaves := 0

		for _, fname := range folderNames {
			childFB := fb.folders[fname]
			children, childCount := build(childFB)
			totalLeaves += childCount
			nodes = append(nodes, KeyTreeNode{
				Name:     childFB.name,
				FullPath: childFB.fullPath,
				IsFolder: true,
				KeyCount: childCount,
				Children: children,
			})
		}

		for i := range fb.leaves {
			km := fb.leaves[i]
			leafName := km.Key
			if fb.fullPath != "" {
				trimmed := strings.TrimPrefix(km.Key, fb.fullPath+delimiter)
				if trimmed != "" {
					leafName = trimmed
				}
			}
			kmCopy := km
			nodes = append(nodes, KeyTreeNode{
				Name:     leafName,
				FullPath: km.Key,
				IsFolder: false,
				KeyMeta:  &kmCopy,
			})
			totalLeaves++
		}

		return nodes, totalLeaves
	}

	nodes, _ := build(root)
	return nodes
}

// Session implements driver.Session and Redis-specific key inspection/mutation operations.
type Session struct {
	cfg      model.DataSourceConfig
	baseOpts *goredis.Options
	client   *goredis.Client
	db       int

	mu        sync.Mutex
	dbClients map[int]*goredis.Client
	closed    bool
}

// Engine returns model.EngineRedis.
func (s *Session) Engine() model.Engine { return model.EngineRedis }

// InTransaction always returns false for Redis sessions.
func (s *Session) InTransaction() bool { return false }

// Begin is not used for interactive SQL transactions on Redis.
func (s *Session) Begin(ctx context.Context) error {
	_ = ctx
	return errors.New("manual SQL transactions are not supported on Redis; use MULTI/EXEC in the command console")
}

// Commit is not used on Redis.
func (s *Session) Commit(ctx context.Context) error {
	_ = ctx
	return driver.ErrNoActiveTransaction
}

// Rollback is not used on Redis.
func (s *Session) Rollback(ctx context.Context) error {
	_ = ctx
	return driver.ErrNoActiveTransaction
}

// Cancel is a no-op because per-command context cancellation already cancels Redis operations.
func (s *Session) Cancel(ctx context.Context) error {
	_ = ctx
	return nil
}

// Close closes the underlying go-redis client and all per-DB pooled clients cleanly.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	clients := make([]*goredis.Client, 0, len(s.dbClients)+1)
	seen := make(map[*goredis.Client]struct{}, len(s.dbClients)+1)
	if s.client != nil {
		clients = append(clients, s.client)
		seen[s.client] = struct{}{}
	}
	for _, cl := range s.dbClients {
		if cl != nil {
			if _, ok := seen[cl]; !ok {
				clients = append(clients, cl)
				seen[cl] = struct{}{}
			}
		}
	}
	clear(s.dbClients)
	s.mu.Unlock()

	var firstErr error
	for _, cl := range clients {
		if err := cl.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Session) cloneClientOptions(targetDB int, poolSize int) *goredis.Options {
	cp := *s.baseOpts
	cp.DB = targetDB
	if poolSize > 0 {
		cp.PoolSize = poolSize
	}
	if s.baseOpts.TLSConfig != nil {
		cp.TLSConfig = s.baseOpts.TLSConfig.Clone()
	}
	if s.baseOpts.MaintNotificationsConfig != nil {
		mc := *s.baseOpts.MaintNotificationsConfig
		cp.MaintNotificationsConfig = &mc
	}
	return &cp
}

// clientForDB returns a dedicated go-redis client bound exclusively to targetDB,
// eliminating cross-DB SELECT state mutation on shared pooled connections.
func (s *Session) clientForDB(targetDB int) (*goredis.Client, error) {
	if targetDB < 0 || targetDB > 15 {
		return nil, fmt.Errorf("invalid redis db index %d", targetDB)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("redis session is closed")
	}
	if cl, ok := s.dbClients[targetDB]; ok && cl != nil {
		return cl, nil
	}
	cl := goredis.NewClient(s.cloneClientOptions(targetDB, 4))
	if s.cfg.ReadOnly {
		cl.AddHook(readOnlyHook{})
	}
	s.dbClients[targetDB] = cl
	return cl, nil
}

// withDBConn checks out a pooled Redis connection bound natively to targetDB and runs fn.
// Because each logical DB uses its own pool, no SELECT/restore occurs on shared connections.
func (s *Session) withDBConn(ctx context.Context, targetDB int, fn func(conn *goredis.Conn) error) error {
	cl, err := s.clientForDB(targetDB)
	if err != nil {
		return err
	}
	conn := cl.Conn()
	defer conn.Close()
	return fn(conn)
}

// withIsolatedConn runs fn on a dedicated single-connection client bound to targetDB and
// destroys it immediately afterward so session-mutating commands (SELECT, AUTH, HELLO,
// MULTI/EXEC/WATCH, CLIENT SETNAME, READONLY/READWRITE, etc.) never pollute shared pools.
func (s *Session) withIsolatedConn(ctx context.Context, targetDB int, fn func(conn *goredis.Conn) error) error {
	if targetDB < 0 || targetDB > 15 {
		return fmt.Errorf("invalid redis db index %d", targetDB)
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return errors.New("redis session is closed")
	}

	isoClient := goredis.NewClient(s.cloneClientOptions(targetDB, 1))
	if s.cfg.ReadOnly {
		isoClient.AddHook(readOnlyHook{})
	}
	defer isoClient.Close()

	conn := isoClient.Conn()
	defer conn.Close()
	return fn(conn)
}

// TestConnection verifies Redis connectivity via PING and extracts redis_version from INFO server.
func (s *Session) TestConnection(ctx context.Context) (*driver.ServerInfo, error) {
	if err := s.client.Ping(ctx).Err(); err != nil {
		return nil, err
	}
	version := "Redis"
	if info, err := s.client.Info(ctx, "server").Result(); err == nil {
		if v := parseInfoField(info, "redis_version"); v != "" {
			version = v
		}
	}
	return &driver.ServerInfo{
		Engine:   model.EngineRedis,
		Version:  version,
		Database: FormatDBName(s.db),
		ReadOnly: s.cfg.ReadOnly,
	}, nil
}

// ListDatabases returns Redis logical databases discovered via INFO keyspace plus the configured active DB.
func (s *Session) ListDatabases(ctx context.Context) ([]DatabaseInfo, error) {
	byIdx := make(map[int]DatabaseInfo)
	byIdx[s.db] = DatabaseInfo{
		Index:     s.db,
		Name:      FormatDBName(s.db),
		IsDefault: true,
	}

	if info, err := s.client.Info(ctx, "keyspace").Result(); err == nil {
		for _, line := range strings.Split(info, "\n") {
			line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			if !strings.HasPrefix(line, "db") {
				continue
			}
			colon := strings.IndexByte(line, ':')
			if colon <= 2 {
				continue
			}
			idx, perr := strconv.Atoi(line[2:colon])
			if perr != nil || idx < 0 || idx > 15 {
				continue
			}
			var keysCount, expiresCount int64
			for _, part := range strings.Split(line[colon+1:], ",") {
				kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
				if len(kv) != 2 {
					continue
				}
				switch kv[0] {
				case "keys":
					keysCount, _ = strconv.ParseInt(kv[1], 10, 64)
				case "expires":
					expiresCount, _ = strconv.ParseInt(kv[1], 10, 64)
				}
			}
			byIdx[idx] = DatabaseInfo{
				Index:        idx,
				Name:         FormatDBName(idx),
				KeysCount:    keysCount,
				ExpiresCount: expiresCount,
				IsDefault:    idx == s.db,
			}
		}
	}

	// If the active DB had 0 in keyspace or INFO keyspace was unavailable, try DBSIZE.
	if cur := byIdx[s.db]; cur.KeysCount == 0 {
		if sz, err := s.client.DBSize(ctx).Result(); err == nil && sz > 0 {
			cur.KeysCount = sz
			byIdx[s.db] = cur
		}
	}

	out := make([]DatabaseInfo, 0, len(byIdx))
	for _, info := range byIdx {
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Index < out[j].Index
	})
	return out, nil
}

// IntrospectSchemas implements driver.Session by returning Redis logical databases (db0..db15).
func (s *Session) IntrospectSchemas(ctx context.Context) ([]model.SchemaInfo, error) {
	dbs, err := s.ListDatabases(ctx)
	if err != nil {
		return nil, err
	}
	schemas := make([]model.SchemaInfo, 0, len(dbs))
	for _, db := range dbs {
		schemas = append(schemas, model.SchemaInfo{
			Name:      db.Name,
			IsDefault: db.IsDefault,
		})
	}
	return schemas, nil
}

// ScanKeys performs cursor-paginated SCAN against db with a bounded page size (default 500)
// and pipelines TYPE lookups so large keyspaces never freeze or OOM.
func (s *Session) ScanKeys(ctx context.Context, db int, pattern string, cursor uint64, limit int) (*KeyScanPage, error) {
	if db < 0 || db > 15 {
		return nil, fmt.Errorf("invalid redis db index %d", db)
	}
	if limit <= 0 {
		limit = DefaultScanLimit
	}
	if limit > MaxScanLimit {
		limit = MaxScanLimit
	}
	matchPattern := strings.TrimSpace(pattern)
	if matchPattern == "" {
		matchPattern = "*"
	}

	var metas []KeyMeta
	seen := make(map[string]struct{}, limit)
	nextCursor := cursor

	err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		var keys []string
		batchCount := int64(limit)
		if batchCount > 250 {
			batchCount = 250
		}
		for round := 0; round < MaxScanRounds && len(keys) < limit; round++ {
			batch, cur, serr := conn.Scan(ctx, nextCursor, matchPattern, batchCount).Result()
			if serr != nil {
				return serr
			}
			for _, k := range batch {
				if _, dup := seen[k]; dup {
					continue
				}
				seen[k] = struct{}{}
				keys = append(keys, k)
				if len(keys) >= limit {
					break
				}
			}
			nextCursor = cur
			if nextCursor == 0 {
				break
			}
		}

		// Pipeline TYPE lookups for all keys in this page.
		metas = make([]KeyMeta, len(keys))
		if len(keys) > 0 {
			pipe := conn.Pipeline()
			typeCmds := make([]*goredis.StatusCmd, len(keys))
			for i, k := range keys {
				typeCmds[i] = pipe.Type(ctx, k)
			}
			_, _ = pipe.Exec(ctx)
			for i, k := range keys {
				kt := "string"
				if typeCmds[i] != nil && typeCmds[i].Err() == nil && typeCmds[i].Val() != "" {
					kt = typeCmds[i].Val()
				}
				metas[i] = KeyMeta{
					Key:         k,
					Type:        kt,
					TTLSeconds:  -1,
					PTTLMs:      -1,
					MemoryBytes: -1,
					Length:      -1,
				}
			}
		}

		sort.Slice(metas, func(i, j int) bool {
			return metas[i].Key < metas[j].Key
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &KeyScanPage{
		DB:         db,
		Pattern:    matchPattern,
		Keys:       metas,
		NextCursor: nextCursor,
		HasMore:    nextCursor != 0,
	}, nil
}

// IntrospectTables implements driver.Session by scanning the first page of keys in schema (dbN).
func (s *Session) IntrospectTables(ctx context.Context, schema string) ([]model.TableInfo, error) {
	dbIdx, err := ParseDBIndex(schema)
	if err != nil {
		dbIdx = s.db
	}
	page, err := s.ScanKeys(ctx, dbIdx, "*", 0, DefaultScanLimit)
	if err != nil {
		return nil, err
	}
	tables := make([]model.TableInfo, 0, len(page.Keys))
	for _, km := range page.Keys {
		tables = append(tables, model.TableInfo{
			Schema:  FormatDBName(dbIdx),
			Name:    km.Key,
			Kind:    model.TableKindTable,
			Comment: km.Type,
		})
	}
	return tables, nil
}

// IntrospectTableDetails implements driver.Session by returning key metadata as column descriptors.
func (s *Session) IntrospectTableDetails(ctx context.Context, schema, key string) (*model.TableInfo, error) {
	dbIdx, err := ParseDBIndex(schema)
	if err != nil {
		dbIdx = s.db
	}
	insp, err := s.InspectKey(ctx, dbIdx, key, 10, 0, driver.DefaultMaxCellBytes)
	if err != nil {
		return nil, err
	}
	cols := make([]model.ColumnInfo, 0, len(insp.Result.Columns))
	for i, c := range insp.Result.Columns {
		cols = append(cols, model.ColumnInfo{
			Name:       c.Name,
			DataType:   c.DataType,
			PrimaryKey: c.PrimaryKey,
			Nullable:   c.Nullable,
			Ordinal:    i + 1,
		})
	}
	return &model.TableInfo{
		Schema:        FormatDBName(dbIdx),
		Name:          key,
		Kind:          model.TableKindTable,
		Comment:       formatKeyMetaSummary(insp.Meta),
		RowEstimate:   insp.Meta.Length,
		Columns:       cols,
		DetailsLoaded: true,
	}, nil
}

// TableDDL implements driver.Session by returning a readable Redis key inspection summary & command preview.
func (s *Session) TableDDL(ctx context.Context, schema, key string) (string, error) {
	dbIdx, err := ParseDBIndex(schema)
	if err != nil {
		dbIdx = s.db
	}
	insp, err := s.InspectKey(ctx, dbIdx, key, 50, 0, driver.DefaultMaxCellBytes)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Redis Key: %s (db%d)\n", key, dbIdx)
	fmt.Fprintf(&b, "# %s\n", formatKeyMetaSummary(insp.Meta))
	if insp.Meta.Type == "string" && len(insp.Result.Rows) > 0 && len(insp.Result.Rows[0]) >= 2 {
		fmt.Fprintf(&b, "SET %q %q\n", key, insp.Result.Rows[0][1].Display)
	}
	if insp.Meta.TTLSeconds > 0 {
		fmt.Fprintf(&b, "EXPIRE %q %d\n", key, insp.Meta.TTLSeconds)
	}
	return b.String(), nil
}

// InspectKey fetches key metadata (TYPE, TTL/PTTL, MEMORY USAGE, length) and a paginated
// structured QueryResult for all 6 Redis data types (string, hash, list, set, zset, stream).
func (s *Session) InspectKey(ctx context.Context, db int, key string, limit int, offset int64, maxCellBytes int) (*KeyInspection, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("redis key is required")
	}
	limit = driver.NormalizePageLimit(limit)
	if offset < 0 {
		offset = 0
	}
	maxCellBytes = driver.NormalizeMaxCellBytes(maxCellBytes)
	start := time.Now()

	meta := KeyMeta{
		Key:         key,
		TTLSeconds:  -1,
		PTTLMs:      -1,
		MemoryBytes: -1,
		Length:      -1,
	}
	var qr *model.QueryResult

	err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		keyType, err := conn.Type(ctx, key).Result()
		if err != nil {
			return fmt.Errorf("TYPE %q: %w", key, err)
		}
		meta.Type = keyType

		if ttlDur, err := conn.TTL(ctx, key).Result(); err == nil {
			meta.TTLSeconds = durationToTTLSeconds(ttlDur)
		}
		if pttlDur, err := conn.PTTL(ctx, key).Result(); err == nil {
			meta.PTTLMs = durationToPTTLMs(pttlDur)
		}
		// Graceful fallback if MEMORY USAGE is unsupported on older/minimal Redis servers.
		if mem, err := conn.MemoryUsage(ctx, key).Result(); err == nil {
			meta.MemoryBytes = mem
		}

		dbName := FormatDBName(db)
		editable := !s.cfg.ReadOnly

		switch keyType {
		case "none":
			return fmt.Errorf("key %q does not exist in %s", key, dbName)

		case "string":
			val, err := conn.Get(ctx, key).Result()
			if err != nil && !errors.Is(err, goredis.Nil) {
				return err
			}
			meta.Length = int64(len(val))
			cols := []model.ColumnMeta{
				{Name: "key", DataType: "string", PrimaryKey: true, Editable: false},
				{Name: "value", DataType: "string", Nullable: false, Editable: editable},
			}
			qr = &model.QueryResult{
				Columns: cols,
				Rows: [][]model.CellValue{
					{
						driver.FormatCellValue(key, maxCellBytes),
						driver.FormatCellValue(val, maxCellBytes),
					},
				},
				TotalRows:  1,
				PageOffset: 0,
				HasMore:    false,
				EditableTable: &model.EditableTableMeta{
					Schema:     dbName,
					Table:      key,
					KeyColumns: []string{"key"},
					Columns:    cols,
				},
			}

		case "hash":
			total, hlenErr := conn.HLen(ctx, key).Result()
			if hlenErr != nil {
				total = -1
			}
			var allFields map[string]string
			var scanCursor uint64
			if total >= 0 && total > largeHashScanThreshold {
				// Use bounded HSCAN for large hashes so huge keyspaces never OOM or freeze.
				target := int(offset) + limit + 1
				allFields = make(map[string]string, limit)
				for round := 0; round < MaxScanRounds && len(allFields) < target; round++ {
					batch, nextCur, serr := conn.HScan(ctx, key, scanCursor, "*", int64(limit)).Result()
					if serr != nil {
						return serr
					}
					for i := 0; i+1 < len(batch); i += 2 {
						allFields[batch[i]] = batch[i+1]
					}
					scanCursor = nextCur
					if scanCursor == 0 {
						break
					}
				}
			} else {
				var err error
				allFields, err = conn.HGetAll(ctx, key).Result()
				if err != nil {
					return err
				}
				total = int64(len(allFields))
			}

			names := make([]string, 0, len(allFields))
			for k := range allFields {
				names = append(names, k)
			}
			sort.Strings(names)
			meta.Length = total

			avail := int64(len(names))
			end := offset + int64(limit)
			if end > avail {
				end = avail
			}
			var rows [][]model.CellValue
			if offset < avail {
				for _, field := range names[offset:end] {
					rows = append(rows, []model.CellValue{
						driver.FormatCellValue(field, maxCellBytes),
						driver.FormatCellValue(allFields[field], maxCellBytes),
					})
				}
			}
			cols := []model.ColumnMeta{
				{Name: "field", DataType: "string", PrimaryKey: true, Editable: editable},
				{Name: "value", DataType: "string", Nullable: false, Editable: editable},
			}
			qr = &model.QueryResult{
				Columns:    cols,
				Rows:       rows,
				TotalRows:  total,
				PageOffset: offset,
				HasMore:    end < total || scanCursor != 0,
				EditableTable: &model.EditableTableMeta{
					Schema:     dbName,
					Table:      key,
					KeyColumns: []string{"field"},
					Columns:    cols,
				},
			}

		case "list":
			total, err := conn.LLen(ctx, key).Result()
			if err != nil {
				return err
			}
			meta.Length = total
			stopIdx := offset + int64(limit) - 1
			vals, err := conn.LRange(ctx, key, offset, stopIdx).Result()
			if err != nil {
				return err
			}
			rows := make([][]model.CellValue, 0, len(vals))
			for i, v := range vals {
				rows = append(rows, []model.CellValue{
					driver.FormatCellValue(offset+int64(i), maxCellBytes),
					driver.FormatCellValue(v, maxCellBytes),
				})
			}
			cols := []model.ColumnMeta{
				{Name: "index", DataType: "int", PrimaryKey: true, Editable: false},
				{Name: "value", DataType: "string", Nullable: false, Editable: editable},
			}
			qr = &model.QueryResult{
				Columns:    cols,
				Rows:       rows,
				TotalRows:  total,
				PageOffset: offset,
				HasMore:    offset+int64(len(vals)) < total,
				EditableTable: &model.EditableTableMeta{
					Schema:     dbName,
					Table:      key,
					KeyColumns: []string{"index"},
					Columns:    cols,
				},
			}

		case "set":
			total, err := conn.SCard(ctx, key).Result()
			if err != nil {
				return err
			}
			meta.Length = total

			// Collect members via SSCAN up to offset+limit+1 (bounded) so huge sets stay responsive.
			target := int(offset) + limit + 1
			var members []string
			seen := make(map[string]struct{})
			var cursor uint64
			for round := 0; round < MaxScanRounds && len(members) < target; round++ {
				batch, nextCur, serr := conn.SScan(ctx, key, cursor, "*", int64(limit)).Result()
				if serr != nil {
					return serr
				}
				for _, m := range batch {
					if _, dup := seen[m]; dup {
						continue
					}
					seen[m] = struct{}{}
					members = append(members, m)
				}
				cursor = nextCur
				if cursor == 0 {
					break
				}
			}
			sort.Strings(members)
			startIdx := int(offset)
			if startIdx > len(members) {
				startIdx = len(members)
			}
			endIdx := startIdx + limit
			if endIdx > len(members) {
				endIdx = len(members)
			}
			rows := make([][]model.CellValue, 0, endIdx-startIdx)
			for _, m := range members[startIdx:endIdx] {
				rows = append(rows, []model.CellValue{
					driver.FormatCellValue(m, maxCellBytes),
				})
			}
			cols := []model.ColumnMeta{
				{Name: "member", DataType: "string", PrimaryKey: true, Editable: editable},
			}
			qr = &model.QueryResult{
				Columns:    cols,
				Rows:       rows,
				TotalRows:  total,
				PageOffset: offset,
				HasMore:    int64(endIdx) < total || cursor != 0,
				EditableTable: &model.EditableTableMeta{
					Schema:     dbName,
					Table:      key,
					KeyColumns: []string{"member"},
					Columns:    cols,
				},
			}

		case "zset":
			total, err := conn.ZCard(ctx, key).Result()
			if err != nil {
				return err
			}
			meta.Length = total
			stopIdx := offset + int64(limit) - 1
			zs, err := conn.ZRangeWithScores(ctx, key, offset, stopIdx).Result()
			if err != nil {
				return err
			}
			rows := make([][]model.CellValue, 0, len(zs))
			for _, z := range zs {
				rows = append(rows, []model.CellValue{
					driver.FormatCellValue(fmt.Sprint(z.Member), maxCellBytes),
					driver.FormatCellValue(z.Score, maxCellBytes),
				})
			}
			cols := []model.ColumnMeta{
				{Name: "member", DataType: "string", PrimaryKey: true, Editable: editable},
				{Name: "score", DataType: "float", Nullable: false, Editable: editable},
			}
			qr = &model.QueryResult{
				Columns:    cols,
				Rows:       rows,
				TotalRows:  total,
				PageOffset: offset,
				HasMore:    offset+int64(len(zs)) < total,
				EditableTable: &model.EditableTableMeta{
					Schema:     dbName,
					Table:      key,
					KeyColumns: []string{"member"},
					Columns:    cols,
				},
			}

		case "stream":
			total, err := conn.XLen(ctx, key).Result()
			if err != nil {
				return err
			}
			meta.Length = total
			fetchCount := offset + int64(limit)
			msgs, err := conn.XRangeN(ctx, key, "-", "+", fetchCount).Result()
			if err != nil {
				return err
			}
			startIdx := int(offset)
			if startIdx > len(msgs) {
				startIdx = len(msgs)
			}
			rows := make([][]model.CellValue, 0, len(msgs)-startIdx)
			for _, m := range msgs[startIdx:] {
				encoded, _ := json.Marshal(m.Values)
				rows = append(rows, []model.CellValue{
					driver.FormatCellValue(m.ID, maxCellBytes),
					driver.FormatCellValue(string(encoded), maxCellBytes),
				})
			}
			cols := []model.ColumnMeta{
				{Name: "id", DataType: "string", PrimaryKey: true, Editable: false},
				{Name: "fields", DataType: "json", Nullable: false, Editable: false},
			}
			qr = &model.QueryResult{
				Columns:    cols,
				Rows:       rows,
				TotalRows:  total,
				PageOffset: offset,
				HasMore:    offset+int64(len(rows)) < total,
			}

		default:
			cols := []model.ColumnMeta{
				{Name: "key", DataType: "string", PrimaryKey: true},
				{Name: "type", DataType: "string"},
			}
			qr = &model.QueryResult{
				Columns: cols,
				Rows: [][]model.CellValue{
					{
						driver.FormatCellValue(key, maxCellBytes),
						driver.FormatCellValue(keyType, maxCellBytes),
					},
				},
				TotalRows:  1,
				PageOffset: 0,
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	qr.ElapsedMs = time.Since(start).Milliseconds()
	return &KeyInspection{
		DB:     db,
		Meta:   meta,
		Result: qr,
	}, nil
}

// QueryTablePage implements driver.Session by inspecting a Redis key (req.Schema = dbN, req.Table = key).
func (s *Session) QueryTablePage(ctx context.Context, req driver.TablePageRequest) (*model.QueryResult, error) {
	dbIdx, err := ParseDBIndex(req.Schema)
	if err != nil {
		dbIdx = s.db
	}
	insp, err := s.InspectKey(ctx, dbIdx, req.Table, req.Limit, req.Offset, req.MaxCellBytes)
	if err != nil {
		return nil, err
	}
	return insp.Result, nil
}

// Query implements driver.Session by executing one Redis command line and formatting the reply.
func (s *Session) Query(ctx context.Context, commandLine string, opts driver.QueryOptions) (*model.QueryResult, error) {
	args, err := TokenizeCommand(strings.TrimSpace(commandLine))
	if err != nil {
		return nil, fmt.Errorf("parse redis command: %w", err)
	}
	if len(args) == 0 {
		return nil, errors.New("empty redis command")
	}

	cls := ClassifyCommand(args)
	if s.cfg.ReadOnly && !cls.IsReadOnly {
		return nil, fmt.Errorf("%w: %s", driver.ErrReadOnly, cls.Command)
	}

	targetDB := s.db
	if strings.TrimSpace(opts.Schema) != "" {
		if parsed, perr := ParseDBIndex(opts.Schema); perr == nil {
			targetDB = parsed
		}
	}

	maxCellBytes := driver.NormalizeMaxCellBytes(opts.MaxCellBytes)
	anyArgs := make([]any, len(args))
	for i, a := range args {
		anyArgs[i] = a
	}

	start := time.Now()
	var reply any
	var execErr error
	execFn := func(conn *goredis.Conn) error {
		reply, execErr = conn.Do(ctx, anyArgs...).Result()
		if errors.Is(execErr, goredis.Nil) {
			reply = nil
			execErr = nil
		}
		return execErr
	}
	if IsSessionMutatingCommand(args) {
		err = s.withIsolatedConn(ctx, targetDB, execFn)
	} else {
		err = s.withDBConn(ctx, targetDB, execFn)
	}
	if err != nil {
		return nil, err
	}

	qr := formatRedisReply(strings.ToUpper(args[0]), args, reply, maxCellBytes)
	qr.ElapsedMs = time.Since(start).Milliseconds()
	qr.Statement = RedactSensitiveCommand(commandLine)
	return qr, nil
}

// Explain is not applicable to Redis commands.
func (s *Session) Explain(ctx context.Context, cmd string) (*driver.ExplainPlan, error) {
	_, _ = ctx, cmd
	return nil, errors.New("EXPLAIN plan is only available for SQL data sources")
}

// ExecDMLBatch is not used for SQL parameterized batches on Redis; use ApplyKeyDelta instead.
func (s *Session) ExecDMLBatch(ctx context.Context, stmts []driver.ParameterizedStmt) (int64, error) {
	_, _ = ctx, stmts
	if s.cfg.ReadOnly {
		return 0, driver.ErrReadOnly
	}
	return 0, errors.New("use Redis key mutation methods for Redis edits")
}

// SetStringKeepTTL updates a string key's value while preserving any existing positive TTL.
// Prefers atomic Redis 6+ SET ... KEEPTTL; falls back to PTTL+PX only on syntax/unsupported
// errors and fails closed if PTTL itself fails so TTL is never silently cleared.
func (s *Session) SetStringKeepTTL(ctx context.Context, db int, key, value string) error {
	if s.cfg.ReadOnly {
		return driver.ErrReadOnly
	}
	return s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		err := conn.Set(ctx, key, value, goredis.KeepTTL).Err()
		if err == nil {
			return nil
		}
		// Fall back to PTTL+PX only when the server does not support KEEPTTL (e.g. Redis < 6.0).
		lowerErr := strings.ToLower(err.Error())
		if !strings.Contains(lowerErr, "syntax") && !strings.Contains(lowerErr, "keepttl") {
			return err
		}
		pttl, perr := conn.PTTL(ctx, key).Result()
		if perr != nil {
			return fmt.Errorf("read key PTTL before SET fallback: %w", perr)
		}
		if pttl > 0 {
			return conn.Set(ctx, key, value, pttl).Err()
		}
		return conn.Set(ctx, key, value, 0).Err()
	})
}

// HSet sets field=value on a Redis hash key.
func (s *Session) HSet(ctx context.Context, db int, key, field, value string) error {
	if s.cfg.ReadOnly {
		return driver.ErrReadOnly
	}
	return s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		return conn.HSet(ctx, key, field, value).Err()
	})
}

// HDel removes one or more fields from a Redis hash key.
func (s *Session) HDel(ctx context.Context, db int, key string, fields ...string) (int64, error) {
	if s.cfg.ReadOnly {
		return 0, driver.ErrReadOnly
	}
	var removed int64
	err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		n, err := conn.HDel(ctx, key, fields...).Result()
		removed = n
		return err
	})
	return removed, err
}

// LSet updates an element in a Redis list by 0-based index.
func (s *Session) LSet(ctx context.Context, db int, key string, index int64, value string) error {
	if s.cfg.ReadOnly {
		return driver.ErrReadOnly
	}
	return s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		return conn.LSet(ctx, key, index, value).Err()
	})
}

// RPush appends one or more values to a Redis list.
func (s *Session) RPush(ctx context.Context, db int, key string, values ...string) error {
	if s.cfg.ReadOnly {
		return driver.ErrReadOnly
	}
	anys := make([]any, len(values))
	for i, v := range values {
		anys[i] = v
	}
	return s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		return conn.RPush(ctx, key, anys...).Err()
	})
}

// SAdd adds one or more members to a Redis set.
func (s *Session) SAdd(ctx context.Context, db int, key string, members ...string) (int64, error) {
	if s.cfg.ReadOnly {
		return 0, driver.ErrReadOnly
	}
	anys := make([]any, len(members))
	for i, m := range members {
		anys[i] = m
	}
	var added int64
	err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		n, err := conn.SAdd(ctx, key, anys...).Result()
		added = n
		return err
	})
	return added, err
}

// SRem removes one or more members from a Redis set.
func (s *Session) SRem(ctx context.Context, db int, key string, members ...string) (int64, error) {
	if s.cfg.ReadOnly {
		return 0, driver.ErrReadOnly
	}
	anys := make([]any, len(members))
	for i, m := range members {
		anys[i] = m
	}
	var removed int64
	err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		n, err := conn.SRem(ctx, key, anys...).Result()
		removed = n
		return err
	})
	return removed, err
}

// ZAdd adds or updates a member with score in a Redis sorted set.
func (s *Session) ZAdd(ctx context.Context, db int, key string, score float64, member string) error {
	if s.cfg.ReadOnly {
		return driver.ErrReadOnly
	}
	return s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		return conn.ZAdd(ctx, key, goredis.Z{Score: score, Member: member}).Err()
	})
}

// ZRem removes one or more members from a Redis sorted set.
func (s *Session) ZRem(ctx context.Context, db int, key string, members ...string) (int64, error) {
	if s.cfg.ReadOnly {
		return 0, driver.ErrReadOnly
	}
	anys := make([]any, len(members))
	for i, m := range members {
		anys[i] = m
	}
	var removed int64
	err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		n, err := conn.ZRem(ctx, key, anys...).Result()
		removed = n
		return err
	})
	return removed, err
}

// SetTTL updates a key's expiration in seconds. Negative values remove expiration via PERSIST.
func (s *Session) SetTTL(ctx context.Context, db int, key string, ttlSeconds int64) error {
	if s.cfg.ReadOnly {
		return driver.ErrReadOnly
	}
	return s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		if ttlSeconds < 0 {
			return conn.Persist(ctx, key).Err()
		}
		return conn.Expire(ctx, key, time.Duration(ttlSeconds)*time.Second).Err()
	})
}

// DeleteKey removes key from db via DEL.
func (s *Session) DeleteKey(ctx context.Context, db int, key string) (int64, error) {
	if s.cfg.ReadOnly {
		return 0, driver.ErrReadOnly
	}
	var removed int64
	err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
		n, err := conn.Del(ctx, key).Result()
		removed = n
		return err
	})
	return removed, err
}

// ApplyKeyDelta applies staged Table Editor GridEditDelta changes directly against a Redis key
// based on its Redis data type (string, hash, list, set, zset).
func (s *Session) ApplyKeyDelta(ctx context.Context, db int, key, keyType string, delta model.GridEditDelta) (int64, error) {
	if s.cfg.ReadOnly {
		return 0, driver.ErrReadOnly
	}
	if delta.IsEmpty() {
		return 0, nil
	}

	var changes int64
	switch keyType {
	case "string":
		for _, ce := range delta.ModifiedCells {
			if ce.Column == "value" {
				if err := s.SetStringKeepTTL(ctx, db, key, ce.Value); err != nil {
					return changes, err
				}
				changes++
			}
		}

	case "hash":
		for _, dr := range delta.DeletedRows {
			field := dr.KeyValues["field"].Display
			if field != "" {
				if _, err := s.HDel(ctx, db, key, field); err != nil {
					return changes, err
				}
				changes++
			}
		}
		for _, ce := range delta.ModifiedCells {
			oldField := ce.KeyValues["field"].Display
			switch ce.Column {
			case "value":
				if oldField != "" {
					if err := s.HSet(ctx, db, key, oldField, ce.Value); err != nil {
						return changes, err
					}
					changes++
				}
			case "field":
				if oldField != "" && ce.Value != "" && ce.Value != oldField {
					// Rename hash field: read existing value, HSET new, HDEL old.
					var val string
					err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
						v, gerr := conn.HGet(ctx, key, oldField).Result()
						if gerr != nil {
							return gerr
						}
						val = v
						if serr := conn.HSet(ctx, key, ce.Value, val).Err(); serr != nil {
							return serr
						}
						return conn.HDel(ctx, key, oldField).Err()
					})
					if err != nil {
						return changes, err
					}
					changes++
				}
			}
		}
		for _, ins := range delta.InsertedRows {
			field := strings.TrimSpace(ins.Values["field"])
			if field == "" {
				return changes, errors.New("hash field name is required")
			}
			if err := s.HSet(ctx, db, key, field, ins.Values["value"]); err != nil {
				return changes, err
			}
			changes++
		}

	case "list":
		// Apply in-place updates before deletions so indices stay valid.
		for _, ce := range delta.ModifiedCells {
			if ce.Column == "value" {
				idx, err := strconv.ParseInt(strings.TrimSpace(ce.KeyValues["index"].Display), 10, 64)
				if err != nil {
					return changes, fmt.Errorf("invalid list index: %w", err)
				}
				if err := s.LSet(ctx, db, key, idx, ce.Value); err != nil {
					return changes, err
				}
				changes++
			}
		}
		if len(delta.DeletedRows) > 0 {
			indices := make([]int64, 0, len(delta.DeletedRows))
			for _, dr := range delta.DeletedRows {
				idx, err := strconv.ParseInt(strings.TrimSpace(dr.KeyValues["index"].Display), 10, 64)
				if err != nil {
					return changes, fmt.Errorf("invalid list delete index: %w", err)
				}
				indices = append(indices, idx)
			}
			// Sort descending so removing an element does not shift lower indices.
			sort.Slice(indices, func(i, j int) bool { return indices[i] > indices[j] })
			sentinel := fmt.Sprintf("__nativeidea_del_%d__", time.Now().UnixNano())
			err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
				for _, idx := range indices {
					if serr := conn.LSet(ctx, key, idx, sentinel).Err(); serr != nil {
						return serr
					}
					if rerr := conn.LRem(ctx, key, 1, sentinel).Err(); rerr != nil {
						return rerr
					}
					changes++
				}
				return nil
			})
			if err != nil {
				return changes, err
			}
		}
		for _, ins := range delta.InsertedRows {
			if err := s.RPush(ctx, db, key, ins.Values["value"]); err != nil {
				return changes, err
			}
			changes++
		}

	case "set":
		for _, dr := range delta.DeletedRows {
			m := dr.KeyValues["member"].Display
			if m != "" {
				if _, err := s.SRem(ctx, db, key, m); err != nil {
					return changes, err
				}
				changes++
			}
		}
		for _, ce := range delta.ModifiedCells {
			oldMember := ce.KeyValues["member"].Display
			if ce.Column == "member" && ce.Value != "" && ce.Value != oldMember {
				if oldMember != "" {
					if _, err := s.SRem(ctx, db, key, oldMember); err != nil {
						return changes, err
					}
				}
				if _, err := s.SAdd(ctx, db, key, ce.Value); err != nil {
					return changes, err
				}
				changes++
			}
		}
		for _, ins := range delta.InsertedRows {
			m := ins.Values["member"]
			if m == "" {
				return changes, errors.New("set member value is required")
			}
			if _, err := s.SAdd(ctx, db, key, m); err != nil {
				return changes, err
			}
			changes++
		}

	case "zset":
		for _, dr := range delta.DeletedRows {
			m := dr.KeyValues["member"].Display
			if m != "" {
				if _, err := s.ZRem(ctx, db, key, m); err != nil {
					return changes, err
				}
				changes++
			}
		}
		// Group cell edits by row so simultaneous member rename + score edit applies atomically.
		type zsetRowEdit struct {
			oldMember string
			newMember string
			hasMember bool
			newScore  string
			hasScore  bool
		}
		rowOrder := make([]int, 0)
		byRow := make(map[int]*zsetRowEdit)
		for _, ce := range delta.ModifiedCells {
			re, ok := byRow[ce.RowIndex]
			if !ok {
				re = &zsetRowEdit{oldMember: ce.KeyValues["member"].Display}
				byRow[ce.RowIndex] = re
				rowOrder = append(rowOrder, ce.RowIndex)
			}
			if ce.Column == "member" {
				re.newMember = ce.Value
				re.hasMember = true
			} else if ce.Column == "score" {
				re.newScore = ce.Value
				re.hasScore = true
			}
		}
		for _, rowIdx := range rowOrder {
			re := byRow[rowIdx]
			if re.oldMember == "" {
				continue
			}
			targetMember := re.oldMember
			if re.hasMember && re.newMember != "" {
				targetMember = re.newMember
			}
			var sc float64
			if re.hasScore {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(re.newScore), 64)
				if err != nil {
					return changes, fmt.Errorf("invalid zset score %q: %w", re.newScore, err)
				}
				sc = parsed
			} else if targetMember != re.oldMember {
				// Preserve existing score when renaming a zset member.
				err := s.withDBConn(ctx, db, func(conn *goredis.Conn) error {
					v, zerr := conn.ZScore(ctx, key, re.oldMember).Result()
					if zerr != nil {
						return zerr
					}
					sc = v
					return nil
				})
				if err != nil {
					return changes, err
				}
			} else {
				continue
			}

			if targetMember != re.oldMember {
				if _, err := s.ZRem(ctx, db, key, re.oldMember); err != nil {
					return changes, err
				}
			}
			if err := s.ZAdd(ctx, db, key, sc, targetMember); err != nil {
				return changes, err
			}
			changes++
		}
		for _, ins := range delta.InsertedRows {
			member := ins.Values["member"]
			if member == "" {
				return changes, errors.New("zset member is required")
			}
			scoreStr := strings.TrimSpace(ins.Values["score"])
			if scoreStr == "" {
				scoreStr = "0"
			}
			sc, err := strconv.ParseFloat(scoreStr, 64)
			if err != nil {
				return changes, fmt.Errorf("invalid zset score %q: %w", scoreStr, err)
			}
			if err := s.ZAdd(ctx, db, key, sc, member); err != nil {
				return changes, err
			}
			changes++
		}

	default:
		return 0, fmt.Errorf("inline editing is not supported for Redis type %q", keyType)
	}
	return changes, nil
}

func formatRedisReply(cmd string, args []string, reply any, maxCellBytes int) *model.QueryResult {
	if reply == nil {
		return &model.QueryResult{
			Columns:   []model.ColumnMeta{{Name: "result", DataType: "null", Nullable: true}},
			Rows:      [][]model.CellValue{{model.NullCell()}},
			TotalRows: 1,
		}
	}

	switch v := reply.(type) {
	case map[any]any:
		type kv struct{ k, v string }
		pairs := make([]kv, 0, len(v))
		for mk, mv := range v {
			pairs = append(pairs, kv{k: fmt.Sprint(mk), v: formatAnyValue(mv)})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].k < pairs[j].k })
		rows := make([][]model.CellValue, 0, len(pairs))
		for _, p := range pairs {
			rows = append(rows, []model.CellValue{
				driver.FormatCellValue(p.k, maxCellBytes),
				driver.FormatCellValue(p.v, maxCellBytes),
			})
		}
		return &model.QueryResult{
			Columns: []model.ColumnMeta{
				{Name: "field", DataType: "string"},
				{Name: "value", DataType: "string"},
			},
			Rows:      rows,
			TotalRows: int64(len(rows)),
		}

	case []any:
		if isPairReply(cmd, args) && len(v)%2 == 0 {
			col1, col2 := "field", "value"
			if cmd == "ZRANGE" || cmd == "ZREVRANGE" || cmd == "ZRANGEBYSCORE" || cmd == "ZREVRANGEBYSCORE" {
				col1, col2 = "member", "score"
			}
			rows := make([][]model.CellValue, 0, len(v)/2)
			for i := 0; i+1 < len(v); i += 2 {
				rows = append(rows, []model.CellValue{
					driver.FormatCellValue(formatAnyValue(v[i]), maxCellBytes),
					driver.FormatCellValue(formatAnyValue(v[i+1]), maxCellBytes),
				})
			}
			return &model.QueryResult{
				Columns: []model.ColumnMeta{
					{Name: col1, DataType: "string"},
					{Name: col2, DataType: "string"},
				},
				Rows:      rows,
				TotalRows: int64(len(rows)),
			}
		}
		rows := make([][]model.CellValue, 0, len(v))
		for i, item := range v {
			var cell model.CellValue
			if item == nil {
				cell = model.NullCell()
			} else {
				cell = driver.FormatCellValue(formatAnyValue(item), maxCellBytes)
			}
			rows = append(rows, []model.CellValue{
				driver.FormatCellValue(i, maxCellBytes),
				cell,
			})
		}
		return &model.QueryResult{
			Columns: []model.ColumnMeta{
				{Name: "index", DataType: "int"},
				{Name: "value", DataType: "string", Nullable: true},
			},
			Rows:      rows,
			TotalRows: int64(len(rows)),
		}

	case int64:
		return &model.QueryResult{
			Columns:      []model.ColumnMeta{{Name: "result", DataType: "int"}},
			Rows:         [][]model.CellValue{{driver.FormatCellValue(v, maxCellBytes)}},
			AffectedRows: v,
			TotalRows:    1,
		}

	default:
		cell := driver.FormatCellValue(formatAnyValue(v), maxCellBytes)
		return &model.QueryResult{
			Columns:   []model.ColumnMeta{{Name: "result", DataType: string(cell.RawKind)}},
			Rows:      [][]model.CellValue{{cell}},
			TotalRows: 1,
		}
	}
}

func isPairReply(cmd string, args []string) bool {
	if cmd == "HGETALL" {
		return true
	}
	if cmd == "CONFIG" && len(args) >= 2 && strings.EqualFold(args[1], "GET") {
		return true
	}
	if cmd == "ZRANGE" || cmd == "ZREVRANGE" || cmd == "ZRANGEBYSCORE" || cmd == "ZREVRANGEBYSCORE" {
		for _, a := range args[2:] {
			if strings.EqualFold(a, "WITHSCORES") {
				return true
			}
		}
	}
	return false
}

func formatAnyValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	case []any, map[any]any, map[string]any:
		normalized := normalizeForJSON(t)
		if b, err := json.Marshal(normalized); err == nil {
			return string(b)
		}
		return fmt.Sprint(t)
	default:
		return fmt.Sprint(t)
	}
}

func normalizeForJSON(v any) any {
	switch t := v.(type) {
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[fmt.Sprint(k)] = normalizeForJSON(val)
		}
		return m
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = normalizeForJSON(item)
		}
		return out
	case []byte:
		return string(t)
	default:
		return t
	}
}

func parseInfoField(info, key string) string {
	prefix := key + ":"
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func durationToTTLSeconds(d time.Duration) int64 {
	// go-redis returns -1ns for persistent keys and -2ns for missing keys.
	if d == -1 {
		return -1
	}
	if d == -2 {
		return -2
	}
	if d < 0 {
		return -1
	}
	return int64(d / time.Second)
}

func durationToPTTLMs(d time.Duration) int64 {
	if d == -1 {
		return -1
	}
	if d == -2 {
		return -2
	}
	if d < 0 {
		return -1
	}
	return int64(d / time.Millisecond)
}

func formatKeyMetaSummary(m KeyMeta) string {
	parts := []string{"type=" + m.Type}
	switch {
	case m.TTLSeconds == -1:
		parts = append(parts, "TTL=persistent")
	case m.TTLSeconds >= 0:
		parts = append(parts, fmt.Sprintf("TTL=%ds", m.TTLSeconds))
	}
	if m.MemoryBytes >= 0 {
		parts = append(parts, fmt.Sprintf("mem=%dB", m.MemoryBytes))
	}
	if m.Length >= 0 {
		parts = append(parts, fmt.Sprintf("len=%d", m.Length))
	}
	return strings.Join(parts, " · ")
}
