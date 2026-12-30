package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

const (
	schemaProviderID        = "nativeidea.database.schema"
	maxProviderTables       = 2000
	maxProviderTotalColumns = 20000
)

// emitSchemaChange notifies the host broker of a schema or connectivity change.
// MUST be called strictly outside c.mu. Fails closed if WorkspaceInfo() errors or is untrusted.
func (c *databaseController) emitSchemaChange(kind, dsID, schema, table string) {
	if c.client == nil || c.isDeactivated() {
		return
	}
	info, err := c.client.WorkspaceInfo()
	if err != nil || !info.Trusted {
		c.mu.Lock()
		c.workspaceTrusted = false
		c.mu.Unlock()
		return
	}
	c.mu.RLock()
	trusted := c.workspaceTrusted
	c.mu.RUnlock()
	if !trusted {
		return
	}
	rev := c.schemaRev.Add(1)
	_ = c.client.NotifyDatabaseSchemaChanged(pluginapi.NotifyDatabaseSchemaChangedRequest{
		ProviderID:   schemaProviderID,
		Kind:         kind,
		DataSourceID: dsID,
		Schema:       schema,
		Table:        table,
		Revision:     rev,
	})
}

// handleSchemaProviderRequest serves nativeidea.database.v1 queries strictly from
// in-memory snapshots. It NEVER calls c.client.* or driver.Session synchronously.
func (c *databaseController) handleSchemaProviderRequest(req pluginapi.DatabaseSchemaProviderRequest) (pluginapi.DatabaseSchemaProviderResponse, error) {
	switch req.Op {
	case pluginapi.DatabaseProviderOpListDataSources:
		return c.handleProviderListDataSources(req), nil
	case pluginapi.DatabaseProviderOpListTables:
		return c.handleProviderListTables(req), nil
	case pluginapi.DatabaseProviderOpDescribeTable:
		return c.handleProviderDescribeTable(req), nil
	default:
		return pluginapi.DatabaseSchemaProviderResponse{}, fmt.Errorf("unsupported database provider op %q", req.Op)
	}
}

func (c *databaseController) handleProviderListDataSources(req pluginapi.DatabaseSchemaProviderRequest) pluginapi.DatabaseSchemaProviderResponse {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.workspaceTrusted {
		return pluginapi.DatabaseSchemaProviderResponse{}
	}

	var out []pluginapi.DatabaseDataSourceInfo
	for _, ds := range c.dataSources {
		connected := c.statuses[ds.ID].Connected
		if req.ConnectedOnly && !connected {
			continue
		}
		if req.SQLOnly && !ds.Engine.IsSQL() {
			continue
		}
		if len(req.Engines) > 0 && !engineInFilter(string(ds.Engine), req.Engines) {
			continue
		}

		dbName := ds.Database
		if ds.Engine == model.EngineSQLite {
			dbName = sqliteBaseName(ds.FilePath)
		}

		out = append(out, pluginapi.DatabaseDataSourceInfo{
			ID:            ds.ID,
			Name:          ds.Name,
			Engine:        string(ds.Engine),
			IsSQL:         ds.Engine.IsSQL(),
			Database:      dbName,
			DefaultSchema: defaultSchemaNameFromCatalog(c.catalogs[ds.ID]),
			Connected:     connected,
			ReadOnly:      ds.ReadOnly,
			IsActive:      ds.ID == c.activeDSID,
			ColorTag:      ds.ColorTag,
		})
	}

	return pluginapi.DatabaseSchemaProviderResponse{
		DataSources: out,
	}
}

func (c *databaseController) handleProviderListTables(req pluginapi.DatabaseSchemaProviderRequest) pluginapi.DatabaseSchemaProviderResponse {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.workspaceTrusted {
		return pluginapi.DatabaseSchemaProviderResponse{}
	}

	ds, ok := c.resolveProviderDataSourceLocked(req.DataSourceID)
	if !ok {
		return pluginapi.DatabaseSchemaProviderResponse{}
	}

	cat := c.catalogs[ds.ID]
	resp := pluginapi.DatabaseSchemaProviderResponse{
		DataSourceID:  ds.ID,
		Engine:        string(ds.Engine),
		DefaultSchema: defaultSchemaNameFromCatalog(cat),
	}
	if cat == nil {
		return resp
	}

	filterSchema := strings.TrimSpace(req.Schema)
	schemas := make([]pluginapi.DatabaseSchemaSummary, 0, len(cat.Schemas))
	var tables []pluginapi.DatabaseTableSummary
	totalColumns := 0
	columnsBudgetExhausted := false

	for _, sc := range cat.Schemas {
		schemas = append(schemas, pluginapi.DatabaseSchemaSummary{
			Name:       sc.Name,
			IsDefault:  sc.IsDefault,
			TableCount: len(sc.Tables),
		})
		if filterSchema != "" && !strings.EqualFold(sc.Name, filterSchema) {
			continue
		}
		for _, tbl := range sc.Tables {
			kind := normalizeProviderTableKind(tbl.Kind)
			if !req.IncludeViews && kind != pluginapi.DatabaseTableKindTable {
				continue
			}
			if len(tables) >= maxProviderTables {
				resp.Truncated = true
				break
			}
			tSchema := tbl.Schema
			if tSchema == "" {
				tSchema = sc.Name
			}
			summary := pluginapi.DatabaseTableSummary{
				Schema:        tSchema,
				Name:          tbl.Name,
				Kind:          kind,
				Comment:       tbl.Comment,
				RowEstimate:   tbl.RowEstimate,
				DetailsLoaded: tbl.DetailsLoaded,
			}
			if req.IncludeColumns && tbl.DetailsLoaded && !columnsBudgetExhausted {
				if totalColumns+len(tbl.Columns) <= maxProviderTotalColumns {
					summary.Columns = toProviderColumns(tbl.Columns)
					totalColumns += len(tbl.Columns)
				} else {
					columnsBudgetExhausted = true
					resp.Truncated = true
				}
			}
			tables = append(tables, summary)
		}
		if resp.Truncated && len(tables) >= maxProviderTables {
			break
		}
	}

	resp.Schemas = schemas
	resp.Tables = tables
	return resp
}

func (c *databaseController) handleProviderDescribeTable(req pluginapi.DatabaseSchemaProviderRequest) pluginapi.DatabaseSchemaProviderResponse {
	c.mu.RLock()
	if !c.workspaceTrusted {
		c.mu.RUnlock()
		return pluginapi.DatabaseSchemaProviderResponse{}
	}
	ds, ok := c.resolveProviderDataSourceLocked(req.DataSourceID)
	if !ok {
		c.mu.RUnlock()
		return pluginapi.DatabaseSchemaProviderResponse{}
	}

	resp := pluginapi.DatabaseSchemaProviderResponse{
		DataSourceID: ds.ID,
		Engine:       string(ds.Engine),
	}

	cat := c.catalogs[ds.ID]
	if cat == nil {
		c.mu.RUnlock()
		return resp
	}

	tbl, resolvedSchema := cat.FindTable(req.Schema, req.Table)
	if tbl == nil {
		c.mu.RUnlock()
		return resp
	}

	tableSchema := toProviderTableSchema(tbl, resolvedSchema)
	resp.Found = true
	resp.DetailsLoaded = tbl.DetailsLoaded
	resp.Table = tableSchema

	if tbl.DetailsLoaded {
		c.mu.RUnlock()
		return resp
	}

	inflightKey := tableDetailsInflightKey(ds.ID, resolvedSchema, tbl.Name)
	alreadyInflight := c.inflightTableDetails[inflightKey]
	// Safety invariant: NEVER silently auto-connect, dial SSH, or access Keychain.
	// Only queue background introspection when workspace is strictly trusted AND DS is already connected.
	canFetch := req.FetchIfMissing &&
		c.workspaceTrusted &&
		c.statuses[ds.ID].Connected &&
		c.conns[ds.ID] != nil &&
		c.conns[ds.ID].session != nil
	c.mu.RUnlock()

	if !canFetch {
		resp.Loading = alreadyInflight
		return resp
	}

	shouldLaunch := false
	c.mu.Lock()
	// Re-verify under write lock before queueing.
	if c.workspaceTrusted && c.statuses[ds.ID].Connected && c.conns[ds.ID] != nil && c.conns[ds.ID].session != nil {
		if !c.inflightTableDetails[inflightKey] {
			c.inflightTableDetails[inflightKey] = true
			shouldLaunch = true
		}
		resp.Loading = true
	}
	c.mu.Unlock()

	if shouldLaunch {
		dsID := ds.ID
		schemaName := resolvedSchema
		tableName := tbl.Name
		c.goAsync(func(ctx context.Context) {
			defer func() {
				c.mu.Lock()
				delete(c.inflightTableDetails, inflightKey)
				c.mu.Unlock()
			}()
			c.introspectTableDetailsIfConnected(ctx, dsID, schemaName, tableName)
		})
	}

	return resp
}

// introspectTableDetailsIfConnected fetches table details using ONLY an already-open
// connection. It never calls ensureSession, never reads OS Keychain, and never dials new tunnels.
func (c *databaseController) introspectTableDetailsIfConnected(ctx context.Context, dsID, schema, table string) {
	c.mu.RLock()
	var sess driver.Session
	if c.workspaceTrusted && c.statuses[dsID].Connected {
		if ac := c.conns[dsID]; ac != nil {
			sess = ac.session
		}
	}
	c.mu.RUnlock()
	if sess == nil {
		return
	}

	details, err := sess.IntrospectTableDetails(ctx, schema, table)
	if err != nil || details == nil || c.isDeactivated() {
		return
	}

	c.storeIntrospectedTableDetails(dsID, schema, table, details)
}

func (c *databaseController) storeIntrospectedTableDetails(dsID, schema, table string, details *model.TableInfo) {
	var updatedCat *model.SchemaCatalog
	resolvedSchema := schema
	resolvedTable := table

	c.mu.Lock()
	if oldCat := c.catalogs[dsID]; oldCat != nil {
		// Copy-on-write so *model.SchemaCatalog snapshots remain strictly immutable across goroutines.
		newCat := *oldCat
		newSchemas := make([]model.SchemaInfo, len(oldCat.Schemas))
		copy(newSchemas, oldCat.Schemas)
		for si := range newSchemas {
			if strings.EqualFold(newSchemas[si].Name, schema) || (schema == "" && newSchemas[si].IsDefault) {
				newTables := make([]model.TableInfo, len(newSchemas[si].Tables))
				copy(newTables, newSchemas[si].Tables)
				for ti := range newTables {
					if strings.EqualFold(newTables[ti].Name, table) {
						dCopy := *details
						if dCopy.Schema == "" {
							dCopy.Schema = newSchemas[si].Name
						}
						dCopy.DetailsLoaded = true
						newTables[ti] = dCopy
						newSchemas[si].Tables = newTables
						newCat.Schemas = newSchemas
						c.catalogs[dsID] = &newCat
						updatedCat = &newCat
						resolvedSchema = newSchemas[si].Name
						resolvedTable = dCopy.Name
						break
					}
				}
				if updatedCat != nil {
					break
				}
			}
		}
	}
	c.mu.Unlock()

	if updatedCat != nil {
		if c.store != nil {
			_ = c.store.SaveSchemaCache(*updatedCat)
		}
		c.refreshExplorer()
		c.emitSchemaChange(pluginapi.DatabaseEventTableDetailsLoaded, dsID, resolvedSchema, resolvedTable)
	}
}

func (c *databaseController) resolveProviderDataSourceLocked(reqID string) (model.DataSourceConfig, bool) {
	reqID = strings.TrimSpace(reqID)
	if reqID != "" {
		for _, ds := range c.dataSources {
			if ds.ID == reqID {
				return ds, true
			}
		}
		return model.DataSourceConfig{}, false
	}

	// Empty DataSourceID -> active connected SQL data source, falling back to first connected SQL data source.
	if c.activeDSID != "" {
		for _, ds := range c.dataSources {
			if ds.ID == c.activeDSID && ds.Engine.IsSQL() && c.statuses[ds.ID].Connected {
				return ds, true
			}
		}
	}
	for _, ds := range c.dataSources {
		if ds.Engine.IsSQL() && c.statuses[ds.ID].Connected {
			return ds, true
		}
	}
	return model.DataSourceConfig{}, false
}

func defaultSchemaNameFromCatalog(cat *model.SchemaCatalog) string {
	if cat == nil {
		return ""
	}
	for _, sc := range cat.Schemas {
		if sc.IsDefault {
			return sc.Name
		}
	}
	if len(cat.Schemas) > 0 {
		return cat.Schemas[0].Name
	}
	return ""
}

func sqliteBaseName(rawPath string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return ""
	}
	// Strip URI query parameters and fragments (e.g. "file:/path/app.db?mode=ro").
	if idx := strings.IndexAny(p, "?#"); idx >= 0 {
		p = p[:idx]
	}
	p = strings.TrimPrefix(p, "file:")
	// Normalize Windows separators too so full OS paths are never leaked cross-platform.
	p = strings.ReplaceAll(p, "\\", "/")
	base := filepath.Base(p)
	if base == "." || base == "/" {
		return ""
	}
	return base
}

func engineInFilter(engine string, filter []string) bool {
	for _, f := range filter {
		if strings.EqualFold(strings.TrimSpace(f), engine) {
			return true
		}
	}
	return false
}

func normalizeProviderTableKind(kind model.TableKind) string {
	switch kind {
	case model.TableKindView:
		return pluginapi.DatabaseTableKindView
	case model.TableKindMaterializedView:
		return pluginapi.DatabaseTableKindMaterializedView
	default:
		return pluginapi.DatabaseTableKindTable
	}
}

func tableDetailsInflightKey(dsID, schema, table string) string {
	return dsID + "\x00" + schema + "\x00" + table
}

func toProviderColumns(cols []model.ColumnInfo) []pluginapi.DatabaseColumnInfo {
	if len(cols) == 0 {
		return nil
	}
	out := make([]pluginapi.DatabaseColumnInfo, len(cols))
	for i, col := range cols {
		out[i] = pluginapi.DatabaseColumnInfo{
			Name:          col.Name,
			DataType:      col.DataType,
			Nullable:      col.Nullable,
			DefaultExpr:   col.DefaultExpr,
			HasDefault:    col.HasDefault,
			PrimaryKey:    col.PrimaryKey,
			AutoIncrement: col.AutoIncrement,
			Comment:       col.Comment,
			Ordinal:       col.Ordinal,
		}
	}
	return out
}

func toProviderTableSchema(tbl *model.TableInfo, resolvedSchema string) *pluginapi.DatabaseTableSchema {
	schemaName := tbl.Schema
	if schemaName == "" {
		schemaName = resolvedSchema
	}
	ts := &pluginapi.DatabaseTableSchema{
		Schema:        schemaName,
		Name:          tbl.Name,
		Kind:          normalizeProviderTableKind(tbl.Kind),
		Comment:       tbl.Comment,
		RowEstimate:   tbl.RowEstimate,
		DetailsLoaded: tbl.DetailsLoaded,
	}
	if !tbl.DetailsLoaded {
		return ts
	}
	ts.Columns = toProviderColumns(tbl.Columns)
	if len(tbl.Indexes) > 0 {
		ts.Indexes = make([]pluginapi.DatabaseIndexInfo, len(tbl.Indexes))
		for i, idx := range tbl.Indexes {
			ts.Indexes[i] = pluginapi.DatabaseIndexInfo{
				Name:    idx.Name,
				Columns: append([]string(nil), idx.Columns...),
				Unique:  idx.Unique,
				Primary: idx.Primary,
				Type:    idx.Type,
			}
		}
	}
	if len(tbl.ForeignKeys) > 0 {
		ts.ForeignKeys = make([]pluginapi.DatabaseForeignKeyInfo, len(tbl.ForeignKeys))
		for i, fk := range tbl.ForeignKeys {
			ts.ForeignKeys[i] = pluginapi.DatabaseForeignKeyInfo{
				Name:       fk.Name,
				Columns:    append([]string(nil), fk.Columns...),
				RefSchema:  fk.RefSchema,
				RefTable:   fk.RefTable,
				RefColumns: append([]string(nil), fk.RefColumns...),
				OnUpdate:   fk.OnUpdate,
				OnDelete:   fk.OnDelete,
			}
		}
	}
	return ts
}
