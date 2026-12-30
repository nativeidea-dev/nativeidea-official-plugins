package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/features/generator"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
)

type generateFromDatabaseArgs struct {
	DataSourceID string `json:"data_source_id,omitempty"`
	Schema       string `json:"schema,omitempty"`
	Table        string `json:"table,omitempty"`
}

type generateFromDDLArgs struct {
	DDL     string `json:"ddl,omitempty"`
	Table   string `json:"table,omitempty"`
	Schema  string `json:"schema,omitempty"`
	Dialect string `json:"dialect,omitempty"`
}

type dbGenDialogState struct {
	open           bool
	dataSources    []pluginapi.DatabaseDataSourceInfo
	dsByOption     map[string]pluginapi.DatabaseDataSourceInfo
	selectedDSID   string
	selectedEngine string
	selectedSchema string
	selectedTable  string
	tableOptions   []string
	previewTable   *pluginapi.DatabaseTableSchema
}

func cloneDatabaseTableSchema(tbl *pluginapi.DatabaseTableSchema) *pluginapi.DatabaseTableSchema {
	if tbl == nil {
		return nil
	}
	cp := *tbl
	cp.Columns = append([]pluginapi.DatabaseColumnInfo(nil), tbl.Columns...)
	if len(tbl.Indexes) > 0 {
		cp.Indexes = make([]pluginapi.DatabaseIndexInfo, len(tbl.Indexes))
		for i, idx := range tbl.Indexes {
			idx.Columns = append([]string(nil), idx.Columns...)
			cp.Indexes[i] = idx
		}
	}
	if len(tbl.ForeignKeys) > 0 {
		cp.ForeignKeys = make([]pluginapi.DatabaseForeignKeyInfo, len(tbl.ForeignKeys))
		for i, fk := range tbl.ForeignKeys {
			fk.Columns = append([]string(nil), fk.Columns...)
			fk.RefColumns = append([]string(nil), fk.RefColumns...)
			cp.ForeignKeys[i] = fk
		}
	}
	return &cp
}

func (s *dbGenDialogState) clone() *dbGenDialogState {
	if s == nil {
		return nil
	}
	cp := *s
	cp.dataSources = append([]pluginapi.DatabaseDataSourceInfo(nil), s.dataSources...)
	if s.dsByOption != nil {
		cp.dsByOption = make(map[string]pluginapi.DatabaseDataSourceInfo, len(s.dsByOption))
		for k, v := range s.dsByOption {
			cp.dsByOption[k] = v
		}
	}
	cp.tableOptions = append([]string(nil), s.tableOptions...)
	cp.previewTable = cloneDatabaseTableSchema(s.previewTable)
	return &cp
}

// verifyWorkspaceTrusted re-verifies workspace trust authoritatively via WorkspaceInfo().
// Fails closed if WorkspaceInfo() returns an error or reports an untrusted/missing workspace.
func (c *mybatisxController) verifyWorkspaceTrusted() bool {
	if !c.store.Trusted() {
		return false
	}
	info, err := c.client.WorkspaceInfo()
	if err != nil || !info.HasProject || !info.Trusted {
		c.store.SetTrusted(false)
		c.schemaCache.Clear()
		return false
	}
	return true
}

func (c *mybatisxController) handleDatabaseSchemaEvent(ev pluginapi.DatabaseSchemaChangeEvent) error {
	if !c.store.Trusted() {
		c.schemaCache.Clear()
		return nil
	}

	switch ev.Kind {
	case pluginapi.DatabaseEventDataSourceConnected,
		pluginapi.DatabaseEventSchemaUpdated,
		pluginapi.DatabaseEventActiveDataSourceChanged,
		pluginapi.DatabaseEventProviderRegistered:
		c.schemaCache.Sync(c.client)
		c.refreshAllOpenFiles()

	case pluginapi.DatabaseEventTableDetailsLoaded:
		c.schemaCache.FetchTableDetails(c.client, ev.DataSourceID, ev.Schema, ev.Table)
		c.refreshOpenDBGenDialogIfMatching(ev.DataSourceID, ev.Schema, ev.Table)
		c.refreshAllOpenFiles()

	case pluginapi.DatabaseEventDataSourceDisconnected,
		pluginapi.DatabaseEventDataSourceRemoved,
		pluginapi.DatabaseEventProviderRemoved:
		// Sync rebinds to any remaining connected SQL DS or clears the cache (offline mode).
		c.schemaCache.Sync(c.client)
		c.refreshAllOpenFiles()
	}
	return nil
}

func (c *mybatisxController) handleGenerateFromDatabaseAction(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)
	if !c.verifyWorkspaceTrusted() {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifyRestrictedMode(),
			Severity: pluginapi.SeverityWarning,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.NotifyRestrictedMode()}, nil
	}

	var args generateFromDatabaseArgs
	if len(ev.Args) > 0 {
		_ = json.Unmarshal(ev.Args, &args)
	}

	dsResp, err := c.client.ListDatabaseDataSources(pluginapi.ListDatabaseDataSourcesRequest{
		SQLOnly: true,
	})
	if err != nil || !dsResp.Available || len(dsResp.DataSources) == 0 {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.GenNoDatabaseAvailable(),
			Severity: pluginapi.SeverityInfo,
		})
		return pluginapi.ActionInvokeResult{OK: false, Message: msg.GenNoDatabaseAvailable()}, nil
	}

	dsOpts := make([]string, 0, len(dsResp.DataSources))
	dsByOpt := make(map[string]pluginapi.DatabaseDataSourceInfo, len(dsResp.DataSources))
	chosenDS := dsResp.DataSources[0]
	chosenFound := false

	for _, ds := range dsResp.DataSources {
		opt := generator.FormatDataSourceOption(ds)
		dsOpts = append(dsOpts, opt)
		dsByOpt[opt] = ds
		if args.DataSourceID != "" && ds.ID == args.DataSourceID {
			chosenDS = ds
			chosenFound = true
		}
	}
	if !chosenFound {
		for _, ds := range dsResp.DataSources {
			if ds.IsActive && ds.Connected {
				chosenDS = ds
				chosenFound = true
				break
			}
		}
	}
	if !chosenFound {
		for _, ds := range dsResp.DataSources {
			if ds.Connected {
				chosenDS = ds
				break
			}
		}
	}
	selectedDSOpt := generator.FormatDataSourceOption(chosenDS)

	tableOpts, selectedTableOpt, selSchema, selTable := c.loadDatabaseTableOptions(chosenDS.ID, args.Schema, args.Table)

	var previewTable *pluginapi.DatabaseTableSchema
	var previewLoading bool
	var statusBanner *pluginapi.ModalStatusBanner
	if selTable != "" {
		desc, descErr := c.client.DescribeDatabaseTable(pluginapi.DescribeDatabaseTableRequest{
			DataSourceID:   chosenDS.ID,
			Schema:         selSchema,
			Table:          selTable,
			FetchIfMissing: true,
		})
		if descErr == nil && desc.Available && desc.Found {
			previewTable = desc.Table
			previewLoading = !desc.DetailsLoaded && desc.Loading
			if previewLoading {
				statusBanner = &pluginapi.ModalStatusBanner{
					Severity: pluginapi.SeverityInfo,
					Text:     msg.GenDatabaseTableLoading(selTable),
					Loading:  true,
				}
			}
		}
	}

	state := &dbGenDialogState{
		open:           true,
		dataSources:    append([]pluginapi.DatabaseDataSourceInfo(nil), dsResp.DataSources...),
		dsByOption:     dsByOpt,
		selectedDSID:   chosenDS.ID,
		selectedEngine: chosenDS.Engine,
		selectedSchema: selSchema,
		selectedTable:  selTable,
		tableOptions:   append([]string(nil), tableOpts...),
		previewTable:   cloneDatabaseTableSchema(previewTable),
	}
	c.mu.Lock()
	c.dbDialog = state
	c.mu.Unlock()

	req := generator.BuildDatabaseDialogRequest(generator.DatabaseDialogConfig{
		Settings:          settings,
		DefaultPkg:        c.inferDefaultBasePackage(),
		DataSourceOptions: dsOpts,
		SelectedDSOption:  selectedDSOpt,
		TableOptions:      tableOpts,
		SelectedTableOpt:  selectedTableOpt,
		PreviewTable:      previewTable,
		PreviewEngine:     chosenDS.Engine,
		PreviewLoading:    previewLoading,
		StatusBanner:      statusBanner,
	})

	_, err = c.client.ShowModalDialog(req, func(res pluginapi.ModalDialogResult) error {
		return c.handleGenerateFromDatabaseDialogResult(res)
	})
	if err != nil {
		c.mu.Lock()
		c.dbDialog = nil
		c.mu.Unlock()
		return pluginapi.ActionInvokeResult{OK: false, Message: err.Error()}, err
	}
	return pluginapi.ActionInvokeResult{OK: true}, nil
}

func (c *mybatisxController) loadDatabaseTableOptions(dsID, wantSchema, wantTable string) (options []string, selectedOpt, resolvedSchema, resolvedTable string) {
	tblResp, err := c.client.ListDatabaseTables(pluginapi.ListDatabaseTablesRequest{
		DataSourceID:   dsID,
		IncludeViews:   false,
		IncludeColumns: true,
	})
	if err != nil || !tblResp.Available {
		if wantTable != "" {
			opt := generator.FormatTableOption(wantSchema, wantTable)
			return []string{opt}, opt, wantSchema, wantTable
		}
		return nil, "", "", ""
	}

	for _, t := range tblResp.Tables {
		opt := generator.FormatTableOption(t.Schema, t.Name)
		options = append(options, opt)
		if selectedOpt == "" && wantTable != "" && strings.EqualFold(t.Name, wantTable) {
			if wantSchema == "" || strings.EqualFold(t.Schema, wantSchema) {
				selectedOpt = opt
				resolvedSchema = t.Schema
				resolvedTable = t.Name
			}
		}
	}
	if selectedOpt == "" && len(tblResp.Tables) > 0 {
		first := tblResp.Tables[0]
		selectedOpt = generator.FormatTableOption(first.Schema, first.Name)
		resolvedSchema = first.Schema
		resolvedTable = first.Name
	} else if selectedOpt == "" && wantTable != "" {
		selectedOpt = generator.FormatTableOption(wantSchema, wantTable)
		options = append(options, selectedOpt)
		resolvedSchema = wantSchema
		resolvedTable = wantTable
	}
	return options, selectedOpt, resolvedSchema, resolvedTable
}

func (c *mybatisxController) handleGenerateFromDatabaseDialogResult(res pluginapi.ModalDialogResult) error {
	settings := c.currentSettings()
	msg := i18n.New(settings.Locale)

	if res.Cancelled || res.ButtonID == generator.DialogBtnCancel {
		c.mu.Lock()
		c.dbDialog = nil
		c.mu.Unlock()
		return nil
	}

	c.mu.RLock()
	st := c.dbDialog.clone()
	c.mu.RUnlock()

	dsID, engine := c.resolveDialogDataSource(st, res.Values)
	rawTableOpt, _ := res.Values["table"].(string)
	selSchema, selTable := generator.ParseTableOption(rawTableOpt)
	if selTable == "" && st != nil {
		selSchema = st.selectedSchema
		selTable = st.selectedTable
	}

	if res.ButtonID == generator.DialogBtnLoadTable {
		// If data source changed, refresh table selection for the new DS.
		fieldUpdates := make(map[string]any)
		if st != nil && dsID != "" && dsID != st.selectedDSID {
			tableOpts, selectedOpt, rSchema, rTable := c.loadDatabaseTableOptions(dsID, selSchema, selTable)
			selSchema, selTable = rSchema, rTable
			if selectedOpt != "" {
				fieldUpdates["table"] = selectedOpt
			}
			c.mu.Lock()
			if c.dbDialog != nil {
				c.dbDialog.selectedDSID = dsID
				c.dbDialog.selectedEngine = engine
				c.dbDialog.tableOptions = tableOpts
			}
			c.mu.Unlock()
		}

		var preview *pluginapi.DatabaseTableSchema
		var loading bool
		var banner *pluginapi.ModalStatusBanner
		if selTable != "" {
			desc, err := c.client.DescribeDatabaseTable(pluginapi.DescribeDatabaseTableRequest{
				DataSourceID:   dsID,
				Schema:         selSchema,
				Table:          selTable,
				FetchIfMissing: true,
			})
			if err != nil {
				banner = &pluginapi.ModalStatusBanner{
					Severity: pluginapi.SeverityError,
					Text:     err.Error(),
				}
			} else if !desc.Available || !desc.Found {
				banner = &pluginapi.ModalStatusBanner{
					Severity: pluginapi.SeverityWarning,
					Text:     fmt.Sprintf("Table %q not found in data source.", selTable),
				}
			} else {
				preview = desc.Table
				if desc.DetailsLoaded && desc.Table != nil {
					banner = &pluginapi.ModalStatusBanner{
						Severity: pluginapi.SeveritySuccess,
						Text:     fmt.Sprintf("Loaded %d column(s) for %s.", len(desc.Table.Columns), generator.FormatTableOption(desc.Table.Schema, desc.Table.Name)),
					}
				} else if desc.Loading {
					loading = true
					banner = &pluginapi.ModalStatusBanner{
						Severity: pluginapi.SeverityInfo,
						Text:     msg.GenDatabaseTableLoading(selTable),
						Loading:  true,
					}
				} else {
					banner = &pluginapi.ModalStatusBanner{
						Severity: pluginapi.SeverityWarning,
						Text:     msg.GenDatabaseTableNotLoaded(selTable),
					}
				}
			}
		}

		c.mu.Lock()
		if c.dbDialog != nil {
			c.dbDialog.selectedDSID = dsID
			c.dbDialog.selectedEngine = engine
			c.dbDialog.selectedSchema = selSchema
			c.dbDialog.selectedTable = selTable
			c.dbDialog.previewTable = cloneDatabaseTableSchema(preview)
		}
		c.mu.Unlock()

		node := generator.BuildDatabaseColumnPreviewNode(preview, engine, loading, settings.Locale)
		_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
			ID:           generator.DialogIDFromDatabase,
			FieldValues:  fieldUpdates,
			StatusBanner: banner,
			Body:         &node,
		})
		return nil
	}

	if res.ButtonID != generator.DialogBtnGenerate {
		return nil
	}

	// Strictly fail-closed in Restricted Mode (re-verifying authoritative WorkspaceInfo() before writes).
	if !c.verifyWorkspaceTrusted() {
		c.mu.Lock()
		c.dbDialog = nil
		c.mu.Unlock()
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifyRestrictedMode(),
			Severity: pluginapi.SeverityWarning,
		})
		return nil
	}

	var tableSchema *pluginapi.DatabaseTableSchema
	if selTable != "" {
		if desc, err := c.client.DescribeDatabaseTable(pluginapi.DescribeDatabaseTableRequest{
			DataSourceID:   dsID,
			Schema:         selSchema,
			Table:          selTable,
			FetchIfMissing: false,
		}); err == nil && desc.Available && desc.Found && desc.DetailsLoaded && desc.Table != nil {
			tableSchema = desc.Table
			if desc.Engine != "" {
				engine = desc.Engine
			}
		}
	}
	if tableSchema == nil && st != nil && st.previewTable != nil && st.previewTable.DetailsLoaded &&
		strings.EqualFold(st.previewTable.Name, selTable) {
		tableSchema = st.previewTable
	}

	if tableSchema == nil || !tableSchema.DetailsLoaded || len(tableSchema.Columns) == 0 {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.GenDatabaseTableNotLoaded(selTable),
			Severity: pluginapi.SeverityWarning,
		})
		c.mu.Lock()
		c.dbDialog = nil
		c.mu.Unlock()
		return nil
	}

	tableMeta, convErr := generator.FromDatabaseTableSchema(tableSchema, engine)
	if convErr != nil {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     convErr.Error(),
			Severity: pluginapi.SeverityError,
		})
		c.mu.Lock()
		c.dbDialog = nil
		c.mu.Unlock()
		return nil
	}

	opts := generator.OptionsFromDialogValues(res.Values, false)
	// Final write-time trust re-verification immediately before applying workspace edits.
	if !c.verifyWorkspaceTrusted() {
		c.mu.Lock()
		c.dbDialog = nil
		c.mu.Unlock()
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.NotifyRestrictedMode(),
			Severity: pluginapi.SeverityWarning,
		})
		return nil
	}
	editReq, count, buildErr := generator.BuildWorkspaceEdit([]generator.TableMeta{tableMeta}, opts, true)
	if buildErr != nil {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     msg.GenInvalidPath(buildErr.Error()),
			Severity: pluginapi.SeverityError,
		})
		c.mu.Lock()
		c.dbDialog = nil
		c.mu.Unlock()
		return nil
	}

	applyResp, applyErr := c.client.ApplyWorkspaceEdit(*editReq)
	c.mu.Lock()
	c.dbDialog = nil
	c.mu.Unlock()
	if applyErr != nil {
		return applyErr
	}
	if !applyResp.Applied {
		_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
			Title:    mybatisxPluginName,
			Body:     applyResp.Error,
			Severity: pluginapi.SeverityError,
		})
		return nil
	}

	for _, cf := range editReq.CreateFiles {
		c.store.UpdateFile(cf.Path, cf.Text)
	}
	c.syncFileIconOverrides(false)
	_ = c.client.ShowBalloon(pluginapi.ShowBalloonRequest{
		Title:    mybatisxPluginName,
		Body:     msg.GenSuccess(count, tableMeta.Name),
		Severity: pluginapi.SeveritySuccess,
	})
	return nil
}

func (c *mybatisxController) resolveDialogDataSource(st *dbGenDialogState, values map[string]any) (dsID, engine string) {
	if rawDS, ok := values["data_source"].(string); ok && strings.TrimSpace(rawDS) != "" && st != nil {
		trimmed := strings.TrimSpace(rawDS)
		if ds, found := st.dsByOption[trimmed]; found {
			return ds.ID, ds.Engine
		}
		for _, ds := range st.dataSources {
			if ds.ID == trimmed || ds.Name == trimmed {
				return ds.ID, ds.Engine
			}
		}
	}
	if st != nil {
		return st.selectedDSID, st.selectedEngine
	}
	return "", ""
}

func (c *mybatisxController) refreshOpenDBGenDialogIfMatching(dsID, schemaName, tableName string) {
	c.mu.RLock()
	st := c.dbDialog
	if st == nil || !st.open {
		c.mu.RUnlock()
		return
	}
	match := (dsID == "" || st.selectedDSID == dsID) &&
		strings.EqualFold(st.selectedTable, tableName) &&
		(schemaName == "" || st.selectedSchema == "" || strings.EqualFold(st.selectedSchema, schemaName))
	targetDS := st.selectedDSID
	targetSchema := st.selectedSchema
	targetTable := st.selectedTable
	targetEngine := st.selectedEngine
	c.mu.RUnlock()

	if !match || targetTable == "" {
		return
	}

	desc, err := c.client.DescribeDatabaseTable(pluginapi.DescribeDatabaseTableRequest{
		DataSourceID:   targetDS,
		Schema:         targetSchema,
		Table:          targetTable,
		FetchIfMissing: false,
	})
	if err != nil || !desc.Available || !desc.Found || !desc.DetailsLoaded || desc.Table == nil {
		return
	}

	c.mu.Lock()
	if c.dbDialog != nil && c.dbDialog.open {
		c.dbDialog.previewTable = cloneDatabaseTableSchema(desc.Table)
		if desc.Engine != "" {
			c.dbDialog.selectedEngine = desc.Engine
			targetEngine = desc.Engine
		}
	}
	c.mu.Unlock()

	settings := c.currentSettings()
	node := generator.BuildDatabaseColumnPreviewNode(desc.Table, targetEngine, false, settings.Locale)
	_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
		ID:   generator.DialogIDFromDatabase,
		Body: &node,
		StatusBanner: &pluginapi.ModalStatusBanner{
			Severity: pluginapi.SeveritySuccess,
			Text:     fmt.Sprintf("Loaded %d column(s) for %s.", len(desc.Table.Columns), generator.FormatTableOption(desc.Table.Schema, desc.Table.Name)),
		},
	})
}
