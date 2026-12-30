package schema

import (
	"slices"
	"strings"
	"sync"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

// TableEntry caches one live table or view from the active connected SQL data source.
type TableEntry struct {
	Schema        string
	Name          string
	Kind          string
	Comment       string
	RowEstimate   int64
	DetailsLoaded bool
	Columns       []pluginapi.DatabaseColumnInfo
	ColsByName    map[string]pluginapi.DatabaseColumnInfo
	Indexes       []pluginapi.DatabaseIndexInfo
	ForeignKeys   []pluginapi.DatabaseForeignKeyInfo
}

// FindColumn performs a case-insensitive column lookup on the table entry.
func (t *TableEntry) FindColumn(name string) (pluginapi.DatabaseColumnInfo, bool) {
	if t == nil || !t.DetailsLoaded {
		return pluginapi.DatabaseColumnInfo{}, false
	}
	c, ok := t.ColsByName[strings.ToLower(strings.TrimSpace(name))]
	return c, ok
}

// Cache holds a thread-safe in-memory snapshot of the active connected SQL data source
// exposed by the host broker on nativeidea.database.v1.
type Cache struct {
	mu sync.RWMutex

	available        bool
	dataSourceID     string
	dataSourceName   string
	engine           string
	defaultSchema    string
	revision         uint64
	tables           []*TableEntry
	byName           map[string]*TableEntry // lowercase table -> entry (prefers default schema)
	byQualified      map[string]*TableEntry // lowercase schema.table -> entry
	schemas          map[string]bool        // lowercase schema names
	requestedDetails map[string]bool        // lowercase schema.table requested in current revision
}

// NewCache creates an empty live database schema cache.
func NewCache() *Cache {
	return &Cache{
		byName:           make(map[string]*TableEntry),
		byQualified:      make(map[string]*TableEntry),
		schemas:          make(map[string]bool),
		requestedDetails: make(map[string]bool),
	}
}

// Clear drops all cached live schema data (e.g., on disconnect, provider removal, project close, or untrusted workspace).
func (c *Cache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.available = false
	c.dataSourceID = ""
	c.dataSourceName = ""
	c.engine = ""
	c.defaultSchema = ""
	c.revision++
	c.tables = nil
	clear(c.byName)
	clear(c.byQualified)
	clear(c.schemas)
	clear(c.requestedDetails)
	c.mu.Unlock()
}

// HasLiveSchema reports whether a connected SQL catalog with at least one table/view is cached.
func (c *Cache) HasLiveSchema() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.available && len(c.tables) > 0
}

// ActiveDataSource returns metadata for the currently cached connected SQL data source.
func (c *Cache) ActiveDataSource() (id, name, engine, defaultSchema string, ok bool) {
	if c == nil {
		return "", "", "", "", false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.dataSourceID, c.dataSourceName, c.engine, c.defaultSchema, c.available
}

// Revision returns the monotonic cache revision counter.
func (c *Cache) Revision() uint64 {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.revision
}

// HasSchema reports whether schemaName exists in the cached catalog (case-insensitive).
func (c *Cache) HasSchema(schemaName string) bool {
	if c == nil {
		return false
	}
	key := strings.ToLower(strings.TrimSpace(schemaName))
	if key == "" {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.available && c.schemas[key]
}

// AllTables returns a shallow-cloned snapshot slice of all cached tables and views.
func (c *Cache) AllTables() []TableEntry {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.available || len(c.tables) == 0 {
		return nil
	}
	out := make([]TableEntry, len(c.tables))
	for i, t := range c.tables {
		out[i] = cloneTableEntry(t)
	}
	return out
}

// TablesInSchema returns all cached tables/views belonging to schemaName (or all if empty).
func (c *Cache) TablesInSchema(schemaName string) []TableEntry {
	if c == nil {
		return nil
	}
	target := strings.ToLower(strings.TrimSpace(schemaName))
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.available || len(c.tables) == 0 {
		return nil
	}
	var out []TableEntry
	for _, t := range c.tables {
		if target == "" || strings.EqualFold(t.Schema, target) {
			out = append(out, cloneTableEntry(t))
		}
	}
	return out
}

// FindTable looks up a table by optional schema and name (case-insensitive).
func (c *Cache) FindTable(schemaName, tableName string) (TableEntry, bool) {
	if c == nil {
		return TableEntry{}, false
	}
	tn := strings.ToLower(strings.TrimSpace(tableName))
	if tn == "" {
		return TableEntry{}, false
	}
	sn := strings.ToLower(strings.TrimSpace(schemaName))

	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.available {
		return TableEntry{}, false
	}
	if sn != "" {
		if t, ok := c.byQualified[sn+"."+tn]; ok {
			return cloneTableEntry(t), true
		}
		return TableEntry{}, false
	}
	if c.defaultSchema != "" {
		if t, ok := c.byQualified[strings.ToLower(c.defaultSchema)+"."+tn]; ok {
			return cloneTableEntry(t), true
		}
	}
	if t, ok := c.byName[tn]; ok {
		return cloneTableEntry(t), true
	}
	return TableEntry{}, false
}

// Sync refreshes the cache from the host broker's active connected SQL data source.
// When no provider is registered, the workspace is untrusted, or no SQL data source is
// connected, Sync clears the cache and returns false (offline mode).
func (c *Cache) Sync(client *pluginapi.Client) bool {
	if c == nil || client == nil {
		c.Clear()
		return false
	}

	dsResp, err := client.ListDatabaseDataSources(pluginapi.ListDatabaseDataSourcesRequest{
		ConnectedOnly: true,
		SQLOnly:       true,
	})
	if err != nil || !dsResp.Available || len(dsResp.DataSources) == 0 {
		c.Clear()
		return false
	}

	chosen := dsResp.DataSources[0]
	for _, ds := range dsResp.DataSources {
		if ds.IsActive && ds.Connected && ds.IsSQL {
			chosen = ds
			break
		}
	}

	tblResp, err := client.ListDatabaseTables(pluginapi.ListDatabaseTablesRequest{
		DataSourceID:   chosen.ID,
		IncludeViews:   true,
		IncludeColumns: true,
	})
	if err != nil || !tblResp.Available {
		c.Clear()
		return false
	}

	defaultSchema := tblResp.DefaultSchema
	if defaultSchema == "" {
		defaultSchema = chosen.DefaultSchema
	}
	engine := tblResp.Engine
	if engine == "" {
		engine = chosen.Engine
	}

	schemas := make(map[string]bool, len(tblResp.Schemas))
	for _, sc := range tblResp.Schemas {
		if s := strings.ToLower(strings.TrimSpace(sc.Name)); s != "" {
			schemas[s] = true
		}
		if defaultSchema == "" && sc.IsDefault {
			defaultSchema = sc.Name
		}
	}

	tables := make([]*TableEntry, 0, len(tblResp.Tables))
	byName := make(map[string]*TableEntry, len(tblResp.Tables))
	byQualified := make(map[string]*TableEntry, len(tblResp.Tables))

	for _, t := range tblResp.Tables {
		entry := &TableEntry{
			Schema:        t.Schema,
			Name:          t.Name,
			Kind:          t.Kind,
			Comment:       t.Comment,
			RowEstimate:   t.RowEstimate,
			DetailsLoaded: t.DetailsLoaded,
		}
		if t.DetailsLoaded && len(t.Columns) > 0 {
			entry.Columns = append([]pluginapi.DatabaseColumnInfo(nil), t.Columns...)
			entry.ColsByName = buildColumnMap(entry.Columns)
		}
		tables = append(tables, entry)
		registerTableEntry(entry, defaultSchema, byName, byQualified, schemas)
	}

	c.mu.Lock()
	c.available = true
	c.dataSourceID = chosen.ID
	c.dataSourceName = chosen.Name
	c.engine = engine
	c.defaultSchema = defaultSchema
	c.revision++
	c.tables = tables
	c.byName = byName
	c.byQualified = byQualified
	c.schemas = schemas
	clear(c.requestedDetails)
	c.mu.Unlock()
	return true
}

// FetchTableDetails pulls already-loaded table details from the host broker (FetchIfMissing: false)
// and merges them into the cache.
func (c *Cache) FetchTableDetails(client *pluginapi.Client, dsID, schemaName, tableName string) bool {
	if c == nil || client == nil || strings.TrimSpace(tableName) == "" {
		return false
	}
	c.mu.RLock()
	activeID := c.dataSourceID
	avail := c.available
	c.mu.RUnlock()
	if !avail {
		return false
	}
	if dsID != "" && activeID != "" && dsID != activeID {
		return false
	}
	targetDS := dsID
	if targetDS == "" {
		targetDS = activeID
	}

	resp, err := client.DescribeDatabaseTable(pluginapi.DescribeDatabaseTableRequest{
		DataSourceID:   targetDS,
		Schema:         schemaName,
		Table:          tableName,
		FetchIfMissing: false,
	})
	if err != nil || !resp.Available || !resp.Found || !resp.DetailsLoaded || resp.Table == nil {
		return false
	}
	return c.ApplyTableDetails(resp.DataSourceID, resp.Table)
}

// ApplyTableDetails merges a loaded DatabaseTableSchema into the cache.
func (c *Cache) ApplyTableDetails(dsID string, tbl *pluginapi.DatabaseTableSchema) bool {
	if c == nil || tbl == nil || strings.TrimSpace(tbl.Name) == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.available {
		return false
	}
	if dsID != "" && c.dataSourceID != "" && dsID != c.dataSourceID {
		return false
	}

	sn := strings.ToLower(strings.TrimSpace(tbl.Schema))
	tn := strings.ToLower(strings.TrimSpace(tbl.Name))

	var target *TableEntry
	if sn != "" {
		target = c.byQualified[sn+"."+tn]
	}
	if target == nil && c.defaultSchema != "" {
		target = c.byQualified[strings.ToLower(c.defaultSchema)+"."+tn]
	}
	if target == nil {
		target = c.byName[tn]
	}
	if target == nil {
		target = &TableEntry{
			Schema: tbl.Schema,
			Name:   tbl.Name,
			Kind:   tbl.Kind,
		}
		c.tables = append(c.tables, target)
		registerTableEntry(target, c.defaultSchema, c.byName, c.byQualified, c.schemas)
	}

	target.Comment = tbl.Comment
	target.RowEstimate = tbl.RowEstimate
	target.DetailsLoaded = tbl.DetailsLoaded
	if tbl.DetailsLoaded {
		target.Columns = append([]pluginapi.DatabaseColumnInfo(nil), tbl.Columns...)
		target.ColsByName = buildColumnMap(target.Columns)
		target.Indexes = slices.Clone(tbl.Indexes)
		target.ForeignKeys = slices.Clone(tbl.ForeignKeys)
	}
	return true
}

// RequestDetailsOnce triggers at most one DescribeDatabaseTable(FetchIfMissing: true) call
// per table per schema revision when the table exists in the cache but DetailsLoaded is false.
// If the provider returns already-loaded details immediately, they are merged into the cache.
func (c *Cache) RequestDetailsOnce(client *pluginapi.Client, schemaName, tableName string) bool {
	if c == nil || client == nil || strings.TrimSpace(tableName) == "" {
		return false
	}

	tn := strings.ToLower(strings.TrimSpace(tableName))
	sn := strings.ToLower(strings.TrimSpace(schemaName))

	c.mu.Lock()
	if !c.available {
		c.mu.Unlock()
		return false
	}
	var entry *TableEntry
	if sn != "" {
		entry = c.byQualified[sn+"."+tn]
	} else if c.defaultSchema != "" {
		entry = c.byQualified[strings.ToLower(c.defaultSchema)+"."+tn]
	}
	if entry == nil && sn == "" {
		entry = c.byName[tn]
	}
	if entry == nil || entry.DetailsLoaded {
		c.mu.Unlock()
		return false
	}
	reqKey := strings.ToLower(entry.Schema) + "." + strings.ToLower(entry.Name)
	if c.requestedDetails[reqKey] {
		c.mu.Unlock()
		return false
	}
	c.requestedDetails[reqKey] = true
	dsID := c.dataSourceID
	resolvedSchema := entry.Schema
	resolvedTable := entry.Name
	c.mu.Unlock()

	resp, err := client.DescribeDatabaseTable(pluginapi.DescribeDatabaseTableRequest{
		DataSourceID:   dsID,
		Schema:         resolvedSchema,
		Table:          resolvedTable,
		FetchIfMissing: true,
	})
	if err == nil && resp.Available && resp.Found && resp.DetailsLoaded && resp.Table != nil {
		c.ApplyTableDetails(resp.DataSourceID, resp.Table)
	}
	return true
}

func registerTableEntry(
	entry *TableEntry,
	defaultSchema string,
	byName map[string]*TableEntry,
	byQualified map[string]*TableEntry,
	schemas map[string]bool,
) {
	sn := strings.ToLower(strings.TrimSpace(entry.Schema))
	tn := strings.ToLower(strings.TrimSpace(entry.Name))
	if tn == "" {
		return
	}
	if sn != "" {
		schemas[sn] = true
		byQualified[sn+"."+tn] = entry
	}
	if prev, exists := byName[tn]; !exists || (defaultSchema != "" && strings.EqualFold(entry.Schema, defaultSchema) && !strings.EqualFold(prev.Schema, defaultSchema)) {
		byName[tn] = entry
	}
}

func buildColumnMap(cols []pluginapi.DatabaseColumnInfo) map[string]pluginapi.DatabaseColumnInfo {
	m := make(map[string]pluginapi.DatabaseColumnInfo, len(cols))
	for _, col := range cols {
		if k := strings.ToLower(strings.TrimSpace(col.Name)); k != "" {
			m[k] = col
		}
	}
	return m
}

func cloneTableEntry(t *TableEntry) TableEntry {
	if t == nil {
		return TableEntry{}
	}
	cp := *t
	if len(t.Columns) > 0 {
		cp.Columns = append([]pluginapi.DatabaseColumnInfo(nil), t.Columns...)
		cp.ColsByName = buildColumnMap(cp.Columns)
	}
	if len(t.Indexes) > 0 {
		cp.Indexes = slices.Clone(t.Indexes)
	}
	if len(t.ForeignKeys) > 0 {
		cp.ForeignKeys = slices.Clone(t.ForeignKeys)
	}
	return cp
}
