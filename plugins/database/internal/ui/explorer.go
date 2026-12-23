package ui

import (
	"fmt"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/assets"
	redisdrv "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/redis"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// Explorer tool window and node identifiers.
const (
	ToolWindowExplorerID = "nativeidea.database.explorer"
	ExplorerTreeNodeID   = "explorer_tree"
	ExplorerFilterNodeID = "explorer_filter"

	// Explorer toolbar & menu action IDs.
	ExplorerActNewDataSource   = "new_datasource"
	ExplorerActRefresh         = "refresh"
	ExplorerActNewConsole      = "new_console"
	ExplorerActProperties      = "properties"
	ExplorerActDisconnect      = "disconnect"
	ExplorerActToggleFilter    = "toggle_filter"
	ExplorerActDelete          = "delete"
	ExplorerActViewData        = "view_data"
	ExplorerActViewDDL         = "view_ddl"
	ExplorerActCopyQualified   = "copy_qualified_name"
	ExplorerActExportTable     = "export_table"
	ExplorerActMybatisXGen     = "mybatisx_generate"
	ExplorerActRedisInspectKey = "redis_inspect_key"
	ExplorerActRedisEditTTL    = "redis_edit_ttl"
	ExplorerActRedisDeleteKey  = "redis_delete_key"
	ExplorerActRedisLoadMore   = "redis_load_more"
)

// ExplorerNodeKind classifies a decoded Database Explorer tree item ID.
type ExplorerNodeKind string

const (
	NodeKindUnknown        ExplorerNodeKind = ""
	NodeKindDataSource     ExplorerNodeKind = "ds"
	NodeKindSchema         ExplorerNodeKind = "schema"
	NodeKindFolder         ExplorerNodeKind = "folder"
	NodeKindTable          ExplorerNodeKind = "table"
	NodeKindView           ExplorerNodeKind = "view"
	NodeKindRoutine        ExplorerNodeKind = "routine"
	NodeKindColumn         ExplorerNodeKind = "col"
	NodeKindIndex          ExplorerNodeKind = "idx"
	NodeKindForeignKey     ExplorerNodeKind = "fk"
	NodeKindRedisNamespace ExplorerNodeKind = "rns"
	NodeKindRedisKey       ExplorerNodeKind = "rkey"
	NodeKindRedisLoadMore  ExplorerNodeKind = "rmore"
)

// ExplorerNodeRef is a parsed reference to a node in the Database Explorer tree.
type ExplorerNodeRef struct {
	Kind         ExplorerNodeKind
	DataSourceID string
	Schema       string
	Folder       string
	Object       string
	SubObject    string
}

// EncodeExplorerNodeID builds a stable, unambiguous tree item ID.
func EncodeExplorerNodeID(ref ExplorerNodeRef) string {
	parts := []string{string(ref.Kind), ref.DataSourceID}
	switch ref.Kind {
	case NodeKindDataSource:
		return strings.Join(parts, "\x1f")
	case NodeKindSchema, NodeKindRedisLoadMore:
		return strings.Join(append(parts, ref.Schema), "\x1f")
	case NodeKindFolder:
		return strings.Join(append(parts, ref.Schema, ref.Folder), "\x1f")
	case NodeKindTable, NodeKindView, NodeKindRoutine, NodeKindRedisNamespace, NodeKindRedisKey:
		return strings.Join(append(parts, ref.Schema, ref.Object), "\x1f")
	case NodeKindColumn, NodeKindIndex, NodeKindForeignKey:
		return strings.Join(append(parts, ref.Schema, ref.Object, ref.SubObject), "\x1f")
	default:
		return string(ref.Kind)
	}
}

// ParseExplorerNodeID decodes a tree item ID produced by EncodeExplorerNodeID.
func ParseExplorerNodeID(id string) ExplorerNodeRef {
	parts := strings.Split(id, "\x1f")
	if len(parts) < 2 {
		return ExplorerNodeRef{}
	}
	kind := ExplorerNodeKind(parts[0])
	ref := ExplorerNodeRef{
		Kind:         kind,
		DataSourceID: parts[1],
	}
	switch kind {
	case NodeKindDataSource:
		return ref
	case NodeKindSchema, NodeKindRedisLoadMore:
		if len(parts) >= 3 {
			ref.Schema = parts[2]
		}
	case NodeKindFolder:
		if len(parts) >= 4 {
			ref.Schema = parts[2]
			ref.Folder = parts[3]
		}
	case NodeKindTable, NodeKindView, NodeKindRoutine, NodeKindRedisNamespace, NodeKindRedisKey:
		if len(parts) >= 4 {
			ref.Schema = parts[2]
			ref.Object = parts[3]
		}
	case NodeKindColumn, NodeKindIndex, NodeKindForeignKey:
		if len(parts) >= 5 {
			ref.Schema = parts[2]
			ref.Object = parts[3]
			ref.SubObject = parts[4]
		}
	}
	return ref
}

// DataSourceStatus captures live connection state for Explorer rendering.
type DataSourceStatus struct {
	Connected bool
	ErrorText string
}

// ExplorerState holds all view-model data required to render the Database Explorer.
type ExplorerState struct {
	DataSources   []model.DataSourceConfig
	Statuses      map[string]DataSourceStatus
	Catalogs      map[string]*model.SchemaCatalog
	RedisKeyPages map[string]*redisdrv.KeyScanPage // keyed by dsID + ":" + dbName
	Expanded      map[string]bool
	SelectedID    string
	Filter        string
	ShowFilter    bool
	HasMybatisX   bool
}

// BuildExplorerToolbar returns the Database Explorer tool window header toolbar.
func BuildExplorerToolbar(state ExplorerState, msg i18n.Messages) []pluginapi.ViewToolbarItem {
	selRef := ParseExplorerNodeID(state.SelectedID)
	hasDS := selRef.DataSourceID != ""
	isConnected := hasDS && state.Statuses[selRef.DataSourceID].Connected

	return []pluginapi.ViewToolbarItem{
		{
			ID:      ExplorerActNewDataSource,
			Kind:    pluginapi.ToolbarItemButton,
			Label:   "+",
			Tooltip: msg.T(i18n.KeyExplorerAddDataSource),
			Primary: true,
		},
		{
			ID:       ExplorerActRefresh,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyExplorerRefresh),
			Tooltip:  msg.T(i18n.KeyExplorerRefresh),
			Disabled: len(state.DataSources) == 0,
		},
		{
			ID:       ExplorerActNewConsole,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    "SQL",
			Tooltip:  msg.T(i18n.KeyExplorerNewConsole),
			Disabled: len(state.DataSources) == 0,
		},
		{
			ID:       ExplorerActProperties,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyExplorerProperties),
			Tooltip:  msg.T(i18n.KeyExplorerProperties),
			Disabled: !hasDS,
		},
		{
			ID:       ExplorerActDisconnect,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyExplorerDisconnect),
			Tooltip:  msg.T(i18n.KeyExplorerDisconnect),
			Disabled: !isConnected,
		},
		{
			Kind: pluginapi.ToolbarItemSeparator,
		},
		{
			ID:      ExplorerActToggleFilter,
			Kind:    pluginapi.ToolbarItemToggle,
			Label:   "Filter",
			Tooltip: "Toggle Explorer Filter",
			Active:  state.ShowFilter,
		},
	}
}

// BuildExplorerRoot constructs the declarative ViewNode tree for the Database Explorer.
func BuildExplorerRoot(state ExplorerState, msg i18n.Messages) pluginapi.ViewNode {
	var children []pluginapi.ViewNode

	if state.ShowFilter {
		children = append(children, pluginapi.ViewNode{
			ID:          ExplorerFilterNodeID,
			Type:        pluginapi.NodeInput,
			Value:       state.Filter,
			Placeholder: "Filter tables, views, columns...",
		})
	}

	if len(state.DataSources) == 0 {
		children = append(children,
			pluginapi.ViewNode{
				ID:   "explorer_empty_text",
				Type: pluginapi.NodeText,
				Text: msg.T(i18n.KeyExplorerEmpty),
			},
			pluginapi.ViewNode{
				ID:       "explorer_empty_add_btn",
				Type:     pluginapi.NodeButton,
				Text:     msg.T(i18n.KeyExplorerAddDataSource),
				ActionID: ExplorerActNewDataSource,
				Variant:  "primary",
			},
		)
		return pluginapi.ViewNode{
			ID:       "explorer_root",
			Type:     pluginapi.NodeColumn,
			Children: children,
		}
	}

	filterLower := strings.ToLower(strings.TrimSpace(state.Filter))
	items := make([]pluginapi.ViewListItem, 0, len(state.DataSources))
	for _, ds := range state.DataSources {
		item, ok := buildDataSourceItem(ds, state, filterLower, msg)
		if ok {
			items = append(items, item)
		}
	}

	children = append(children, pluginapi.ViewNode{
		ID:    ExplorerTreeNodeID,
		Type:  pluginapi.NodeTree,
		Items: items,
	})

	return pluginapi.ViewNode{
		ID:       "explorer_root",
		Type:     pluginapi.NodeColumn,
		Children: children,
	}
}

func buildDataSourceItem(ds model.DataSourceConfig, state ExplorerState, filterLower string, msg i18n.Messages) (pluginapi.ViewListItem, bool) {
	dsNodeID := EncodeExplorerNodeID(ExplorerNodeRef{
		Kind:         NodeKindDataSource,
		DataSourceID: ds.ID,
	})
	st := state.Statuses[ds.ID]
	statusDot := pluginapi.StatusDotIdle
	switch {
	case st.ErrorText != "":
		statusDot = pluginapi.StatusDotError
	case st.Connected && ds.ReadOnly:
		statusDot = pluginapi.StatusDotReadOnly
	case st.Connected:
		statusDot = pluginapi.StatusDotConnected
	}

	subtitle := formatDataSourceSubtitle(ds)
	if st.ErrorText != "" {
		subtitle = st.ErrorText
	}

	badge := formatDataSourceBadge(ds, msg)
	expanded := state.Expanded[dsNodeID] || filterLower != ""

	var schemaItems []pluginapi.ViewListItem
	if cat := state.Catalogs[ds.ID]; cat != nil {
		for _, sc := range cat.Schemas {
			if ds.Engine == model.EngineRedis {
				if scItem, ok := buildRedisDBItem(ds, sc, state, filterLower, msg); ok {
					schemaItems = append(schemaItems, scItem)
				}
			} else {
				if scItem, ok := buildSchemaItem(ds.ID, sc, state, filterLower, msg); ok {
					schemaItems = append(schemaItems, scItem)
				}
			}
		}
	}

	if filterLower != "" && len(schemaItems) == 0 && !strings.Contains(strings.ToLower(ds.Name), filterLower) {
		return pluginapi.ViewListItem{}, false
	}

	menu := []pluginapi.ViewMenuItem{
		{ID: ExplorerActNewConsole, Label: msg.T(i18n.KeyExplorerNewConsole)},
		{ID: ExplorerActRefresh, Label: msg.T(i18n.KeyExplorerRefresh)},
		{ID: ExplorerActProperties, Label: msg.T(i18n.KeyExplorerProperties)},
		{ID: ExplorerActDisconnect, Label: msg.T(i18n.KeyExplorerDisconnect), Disabled: !st.Connected},
		{Separator: true},
		{ID: ExplorerActDelete, Label: msg.T(i18n.KeyExplorerDelete), Danger: true},
	}

	return pluginapi.ViewListItem{
		ID:          dsNodeID,
		Title:       ds.Name,
		Subtitle:    subtitle,
		Badge:       badge,
		IconSVG:     assets.NodeDataSourceSVG,
		StatusDot:   statusDot,
		HasChildren: true,
		Expanded:    expanded,
		Selected:    state.SelectedID == dsNodeID,
		ContextMenu: menu,
		Children:    schemaItems,
	}, true
}

func buildSchemaItem(dsID string, sc model.SchemaInfo, state ExplorerState, filterLower string, msg i18n.Messages) (pluginapi.ViewListItem, bool) {
	scNodeID := EncodeExplorerNodeID(ExplorerNodeRef{
		Kind:         NodeKindSchema,
		DataSourceID: dsID,
		Schema:       sc.Name,
	})

	var tables, views []model.TableInfo
	for _, t := range sc.Tables {
		if t.Kind == model.TableKindView || t.Kind == model.TableKindMaterializedView {
			views = append(views, t)
		} else {
			tables = append(tables, t)
		}
	}

	var children []pluginapi.ViewListItem

	if tblFolder, ok := buildTablesFolder(dsID, sc.Name, "tables", msg.T(i18n.KeyExplorerSectionTables), tables, NodeKindTable, state, filterLower, msg); ok {
		children = append(children, tblFolder)
	}
	if len(views) > 0 {
		if viewFolder, ok := buildTablesFolder(dsID, sc.Name, "views", msg.T(i18n.KeyExplorerSectionViews), views, NodeKindView, state, filterLower, msg); ok {
			children = append(children, viewFolder)
		}
	}
	if len(sc.Routines) > 0 {
		if routineFolder, ok := buildRoutinesFolder(dsID, sc.Name, sc.Routines, state, filterLower, msg); ok {
			children = append(children, routineFolder)
		}
	}

	if filterLower != "" && len(children) == 0 && !strings.Contains(strings.ToLower(sc.Name), filterLower) {
		return pluginapi.ViewListItem{}, false
	}

	expanded := state.Expanded[scNodeID] || filterLower != ""
	subtitle := ""
	if sc.IsDefault {
		subtitle = "default"
	}

	return pluginapi.ViewListItem{
		ID:          scNodeID,
		Title:       sc.Name,
		Subtitle:    subtitle,
		IconSVG:     assets.NodeSchemaSVG,
		HasChildren: true,
		Expanded:    expanded,
		Selected:    state.SelectedID == scNodeID,
		Children:    children,
	}, true
}

func buildTablesFolder(
	dsID, schema, folderKey, title string,
	tables []model.TableInfo,
	nodeKind ExplorerNodeKind,
	state ExplorerState,
	filterLower string,
	msg i18n.Messages,
) (pluginapi.ViewListItem, bool) {
	folderID := EncodeExplorerNodeID(ExplorerNodeRef{
		Kind:         NodeKindFolder,
		DataSourceID: dsID,
		Schema:       schema,
		Folder:       folderKey,
	})

	items := make([]pluginapi.ViewListItem, 0, len(tables))
	for _, tbl := range tables {
		if tItem, ok := buildTableItem(dsID, schema, tbl, nodeKind, state, filterLower, msg); ok {
			items = append(items, tItem)
		}
	}
	if filterLower != "" && len(items) == 0 {
		return pluginapi.ViewListItem{}, false
	}

	expanded := state.Expanded[folderID] || filterLower != ""
	return pluginapi.ViewListItem{
		ID:          folderID,
		Title:       title,
		Badge:       fmt.Sprintf("%d", len(items)),
		IconSVG:     assets.NodeIcon(string(nodeKind)),
		HasChildren: len(items) > 0,
		Expanded:    expanded,
		Selected:    state.SelectedID == folderID,
		Children:    items,
	}, true
}

func buildTableItem(
	dsID, schema string,
	tbl model.TableInfo,
	nodeKind ExplorerNodeKind,
	state ExplorerState,
	filterLower string,
	msg i18n.Messages,
) (pluginapi.ViewListItem, bool) {
	tblNodeID := EncodeExplorerNodeID(ExplorerNodeRef{
		Kind:         nodeKind,
		DataSourceID: dsID,
		Schema:       schema,
		Object:       tbl.Name,
	})

	fkCols := make(map[string]bool)
	for _, fk := range tbl.ForeignKeys {
		for _, c := range fk.Columns {
			fkCols[strings.ToLower(c)] = true
		}
	}

	nameMatch := filterLower == "" || strings.Contains(strings.ToLower(tbl.Name), filterLower)
	var childNodes []pluginapi.ViewListItem

	// Columns
	for _, col := range tbl.Columns {
		if filterLower != "" && !nameMatch && !strings.Contains(strings.ToLower(col.Name), filterLower) {
			continue
		}
		isFK := fkCols[strings.ToLower(col.Name)]
		subParts := []string{col.DataType}
		if col.PrimaryKey {
			subParts = append(subParts, "PK")
		}
		if isFK {
			subParts = append(subParts, "FK")
		}
		if !col.Nullable {
			subParts = append(subParts, "NOT NULL")
		}
		icon := assets.NodeColumnSVG
		if col.PrimaryKey || isFK {
			icon = assets.NodeKeySVG
		}
		colID := EncodeExplorerNodeID(ExplorerNodeRef{
			Kind:         NodeKindColumn,
			DataSourceID: dsID,
			Schema:       schema,
			Object:       tbl.Name,
			SubObject:    col.Name,
		})
		childNodes = append(childNodes, pluginapi.ViewListItem{
			ID:       colID,
			Title:    col.Name,
			Subtitle: strings.Join(subParts, " · "),
			IconSVG:  icon,
			Selected: state.SelectedID == colID,
		})
	}

	// Indexes
	for _, idx := range tbl.Indexes {
		if filterLower != "" && !nameMatch && !strings.Contains(strings.ToLower(idx.Name), filterLower) {
			continue
		}
		sub := strings.Join(idx.Columns, ", ")
		if idx.Primary {
			sub = "PRIMARY (" + sub + ")"
		} else if idx.Unique {
			sub = "UNIQUE (" + sub + ")"
		}
		idxID := EncodeExplorerNodeID(ExplorerNodeRef{
			Kind:         NodeKindIndex,
			DataSourceID: dsID,
			Schema:       schema,
			Object:       tbl.Name,
			SubObject:    idx.Name,
		})
		childNodes = append(childNodes, pluginapi.ViewListItem{
			ID:       idxID,
			Title:    idx.Name,
			Subtitle: sub,
			IconSVG:  assets.NodeIndexSVG,
			Selected: state.SelectedID == idxID,
		})
	}

	// Foreign Keys
	for _, fk := range tbl.ForeignKeys {
		if filterLower != "" && !nameMatch && !strings.Contains(strings.ToLower(fk.Name), filterLower) {
			continue
		}
		target := fk.RefTable
		if fk.RefSchema != "" {
			target = fk.RefSchema + "." + fk.RefTable
		}
		sub := fmt.Sprintf("(%s) → %s(%s)", strings.Join(fk.Columns, ", "), target, strings.Join(fk.RefColumns, ", "))
		fkID := EncodeExplorerNodeID(ExplorerNodeRef{
			Kind:         NodeKindForeignKey,
			DataSourceID: dsID,
			Schema:       schema,
			Object:       tbl.Name,
			SubObject:    fk.Name,
		})
		childNodes = append(childNodes, pluginapi.ViewListItem{
			ID:       fkID,
			Title:    fk.Name,
			Subtitle: sub,
			IconSVG:  assets.NodeKeySVG,
			Selected: state.SelectedID == fkID,
		})
	}

	if filterLower != "" && !nameMatch && len(childNodes) == 0 {
		return pluginapi.ViewListItem{}, false
	}

	menu := []pluginapi.ViewMenuItem{
		{ID: ExplorerActViewData, Label: msg.T(i18n.KeyExplorerOpenTable)},
		{ID: ExplorerActNewConsole, Label: msg.T(i18n.KeyExplorerNewConsole)},
		{ID: ExplorerActViewDDL, Label: msg.T(i18n.KeyExplorerViewDDL)},
		{ID: ExplorerActCopyQualified, Label: "Copy Qualified Name"},
		{ID: ExplorerActExportTable, Label: "Export Table..."},
	}
	if state.HasMybatisX {
		menu = append(menu,
			pluginapi.ViewMenuItem{Separator: true},
			pluginapi.ViewMenuItem{ID: ExplorerActMybatisXGen, Label: "Generate MyBatis Code (MybatisX)..."},
		)
	}

	expanded := state.Expanded[tblNodeID] || (filterLower != "" && !nameMatch && len(childNodes) > 0)
	icon := assets.NodeTableSVG
	if nodeKind == NodeKindView {
		icon = assets.NodeViewSVG
	}

	return pluginapi.ViewListItem{
		ID:          tblNodeID,
		Title:       tbl.Name,
		Subtitle:    tbl.Comment,
		IconSVG:     icon,
		HasChildren: true,
		Expanded:    expanded,
		Selected:    state.SelectedID == tblNodeID,
		ContextMenu: menu,
		Children:    childNodes,
	}, true
}

func buildRoutinesFolder(
	dsID, schema string,
	routines []model.RoutineInfo,
	state ExplorerState,
	filterLower string,
	msg i18n.Messages,
) (pluginapi.ViewListItem, bool) {
	folderID := EncodeExplorerNodeID(ExplorerNodeRef{
		Kind:         NodeKindFolder,
		DataSourceID: dsID,
		Schema:       schema,
		Folder:       "routines",
	})
	items := make([]pluginapi.ViewListItem, 0, len(routines))
	for _, r := range routines {
		if filterLower != "" && !strings.Contains(strings.ToLower(r.Name), filterLower) {
			continue
		}
		rID := EncodeExplorerNodeID(ExplorerNodeRef{
			Kind:         NodeKindRoutine,
			DataSourceID: dsID,
			Schema:       schema,
			Object:       r.Name,
		})
		sub := r.Kind
		if r.ReturnType != "" {
			sub += " → " + r.ReturnType
		}
		items = append(items, pluginapi.ViewListItem{
			ID:       rID,
			Title:    r.Name,
			Subtitle: sub,
			IconSVG:  assets.NodeRoutineSVG,
			Selected: state.SelectedID == rID,
		})
	}
	if filterLower != "" && len(items) == 0 {
		return pluginapi.ViewListItem{}, false
	}
	return pluginapi.ViewListItem{
		ID:          folderID,
		Title:       msg.T(i18n.KeyExplorerSectionRoutines),
		Badge:       fmt.Sprintf("%d", len(items)),
		IconSVG:     assets.NodeRoutineSVG,
		HasChildren: len(items) > 0,
		Expanded:    state.Expanded[folderID] || filterLower != "",
		Selected:    state.SelectedID == folderID,
		Children:    items,
	}, true
}

func formatDataSourceSubtitle(ds model.DataSourceConfig) string {
	if ds.Engine == model.EngineSQLite {
		return fmt.Sprintf("SQLite · %s", ds.FilePath)
	}
	host := ds.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := ds.Port
	if port <= 0 {
		port = ds.Engine.DefaultPort()
	}
	target := fmt.Sprintf("%s:%d", host, port)
	if ds.Database != "" {
		target += "/" + ds.Database
	}
	return fmt.Sprintf("%s · %s", ds.Engine.DisplayName(), target)
}

func buildRedisDBItem(
	ds model.DataSourceConfig,
	sc model.SchemaInfo,
	state ExplorerState,
	filterLower string,
	msg i18n.Messages,
) (pluginapi.ViewListItem, bool) {
	scNodeID := EncodeExplorerNodeID(ExplorerNodeRef{
		Kind:         NodeKindSchema,
		DataSourceID: ds.ID,
		Schema:       sc.Name,
	})

	var keys []redisdrv.KeyMeta
	hasMore := false
	if page := state.RedisKeyPages[ds.ID+":"+sc.Name]; page != nil {
		keys = page.Keys
		hasMore = page.HasMore
	} else if len(sc.Tables) > 0 {
		keys = make([]redisdrv.KeyMeta, 0, len(sc.Tables))
		for _, t := range sc.Tables {
			kt := t.Comment
			if kt == "" {
				kt = "string"
			}
			keys = append(keys, redisdrv.KeyMeta{
				Key:  t.Name,
				Type: kt,
			})
		}
	}

	var filteredKeys []redisdrv.KeyMeta
	if filterLower == "" {
		filteredKeys = keys
	} else {
		for _, km := range keys {
			if strings.Contains(strings.ToLower(km.Key), filterLower) || strings.Contains(strings.ToLower(km.Type), filterLower) {
				filteredKeys = append(filteredKeys, km)
			}
		}
	}

	if filterLower != "" && len(filteredKeys) == 0 && !strings.Contains(strings.ToLower(sc.Name), filterLower) {
		return pluginapi.ViewListItem{}, false
	}

	grouped := redisdrv.GroupKeysByNamespace(filteredKeys, redisdrv.DefaultNamespaceDelimiter)
	children := buildRedisTreeItems(ds, sc.Name, grouped, state, filterLower, msg)
	if hasMore && filterLower == "" {
		loadMoreID := EncodeExplorerNodeID(ExplorerNodeRef{
			Kind:         NodeKindRedisLoadMore,
			DataSourceID: ds.ID,
			Schema:       sc.Name,
		})
		children = append(children, pluginapi.ViewListItem{
			ID:       loadMoreID,
			Title:    msg.T(i18n.KeyRedisLoadMoreKeys),
			Subtitle: fmt.Sprintf("%d loaded", len(keys)),
			ActionID: ExplorerActRedisLoadMore,
			Selected: state.SelectedID == loadMoreID,
		})
	}

	badge := fmt.Sprintf("%d", len(filteredKeys))
	if hasMore && filterLower == "" {
		badge = fmt.Sprintf("%d+", len(filteredKeys))
	}
	subtitle := ""
	if sc.IsDefault {
		subtitle = "default"
	}

	return pluginapi.ViewListItem{
		ID:          scNodeID,
		Title:       sc.Name,
		Subtitle:    subtitle,
		Badge:       badge,
		IconSVG:     assets.NodeSchemaSVG,
		HasChildren: true,
		Expanded:    state.Expanded[scNodeID] || filterLower != "",
		Selected:    state.SelectedID == scNodeID,
		Children:    children,
	}, true
}

func buildRedisTreeItems(
	ds model.DataSourceConfig,
	dbName string,
	nodes []redisdrv.KeyTreeNode,
	state ExplorerState,
	filterLower string,
	msg i18n.Messages,
) []pluginapi.ViewListItem {
	items := make([]pluginapi.ViewListItem, 0, len(nodes))
	for _, n := range nodes {
		if n.IsFolder {
			nsID := EncodeExplorerNodeID(ExplorerNodeRef{
				Kind:         NodeKindRedisNamespace,
				DataSourceID: ds.ID,
				Schema:       dbName,
				Object:       n.FullPath,
			})
			children := buildRedisTreeItems(ds, dbName, n.Children, state, filterLower, msg)
			items = append(items, pluginapi.ViewListItem{
				ID:          nsID,
				Title:       n.Name + ":",
				Badge:       fmt.Sprintf("%d", n.KeyCount),
				IconSVG:     assets.NodeSchemaSVG,
				HasChildren: len(children) > 0,
				Expanded:    state.Expanded[nsID] || filterLower != "",
				Selected:    state.SelectedID == nsID,
				Children:    children,
			})
			continue
		}

		keyID := EncodeExplorerNodeID(ExplorerNodeRef{
			Kind:         NodeKindRedisKey,
			DataSourceID: ds.ID,
			Schema:       dbName,
			Object:       n.FullPath,
		})
		badge := ""
		if n.KeyMeta != nil && n.KeyMeta.Type != "" {
			badge = strings.ToUpper(n.KeyMeta.Type)
		}
		menu := []pluginapi.ViewMenuItem{
			{ID: ExplorerActRedisInspectKey, Label: msg.T(i18n.KeyRedisInspectKey)},
			{ID: ExplorerActRedisEditTTL, Label: msg.T(i18n.KeyRedisEditTTL), Disabled: ds.ReadOnly},
			{ID: ExplorerActCopyQualified, Label: "Copy Key Name"},
			{Separator: true},
			{ID: ExplorerActRedisDeleteKey, Label: msg.T(i18n.KeyRedisDeleteKey), Disabled: ds.ReadOnly, Danger: true},
		}
		items = append(items, pluginapi.ViewListItem{
			ID:          keyID,
			Title:       n.Name,
			Subtitle:    n.FullPath,
			Badge:       badge,
			IconSVG:     assets.NodeKeySVG,
			Selected:    state.SelectedID == keyID,
			ContextMenu: menu,
		})
	}
	return items
}

func formatDataSourceBadge(ds model.DataSourceConfig, msg i18n.Messages) string {
	var parts []string
	if envLabel := EnvTagLabel(ds.ColorTag, msg); envLabel != "" {
		parts = append(parts, envLabel)
	}
	if ds.ReadOnly {
		parts = append(parts, "RO")
	}
	return strings.Join(parts, " ")
}
