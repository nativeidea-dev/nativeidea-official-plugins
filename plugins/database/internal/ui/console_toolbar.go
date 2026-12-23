package ui

import (
	"strconv"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// SQL & Redis editor toolbar identifiers and control IDs.
const (
	EditorToolbarSQLID   = "nativeidea.database.sql_toolbar"
	EditorToolbarRedisID = "nativeidea.database.redis_toolbar"

	ConsoleActRun        = "run"
	ConsoleActStop       = "stop"
	ConsoleActExplain    = "explain"
	ConsoleActDataSource = "datasource"
	ConsoleActSchema     = "schema"
	ConsoleActTxMode     = "tx_mode"
	ConsoleActCommit     = "commit"
	ConsoleActRollback   = "rollback"
	ConsoleActPageLimit  = "page_limit"
	ConsoleActFormat     = "format"
	ConsoleActHistory    = "history"
)

// ConsoleToolbarState captures the current state for the SQL/Redis editor header toolbar.
type ConsoleToolbarState struct {
	DataSourceOptions []string
	ActiveDataSource  string
	Engine            model.Engine
	ColorTag          string
	SchemaOptions     []string
	ActiveSchema      string
	TxMode            string // "auto" | "manual"
	InTransaction     bool
	PageLimit         int
	Running           bool
	ReadOnly          bool
}

// BuildConsoleToolbar builds the declarative SQL editor toolbar items attached via SetEditorToolbar.
func BuildConsoleToolbar(state ConsoleToolbarState, msg i18n.Messages) []pluginapi.ViewToolbarItem {
	txLabel := "Auto"
	if state.TxMode == model.TxModeManual {
		txLabel = "Manual"
	}
	pageLimit := state.PageLimit
	if pageLimit <= 0 {
		pageLimit = model.DefaultPageSize
	}
	pageOptions := []string{"100", "500", "1000"}
	limitStr := strconv.Itoa(pageLimit)
	if limitStr != "100" && limitStr != "500" && limitStr != "1000" {
		pageOptions = append(pageOptions, limitStr)
	}

	isRedis := state.Engine == model.EngineRedis
	schemaLabel := "Schema"
	schemaTip := "Active Schema"
	if isRedis {
		schemaLabel = "DB"
		schemaTip = "Active Redis DB"
	}

	items := []pluginapi.ViewToolbarItem{
		{
			ID:       ConsoleActRun,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    "▶ " + msg.T(i18n.KeyConsoleRun),
			Tooltip:  msg.T(i18n.KeyConsoleRunStatement),
			Primary:  true,
			Disabled: state.Running || state.ActiveDataSource == "",
		},
		{
			ID:       ConsoleActStop,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    "⏹ " + msg.T(i18n.KeyConsoleCancel),
			Tooltip:  msg.T(i18n.KeyConsoleCancel),
			Danger:   true,
			Disabled: !state.Running,
		},
		{
			ID:       ConsoleActExplain,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyConsoleExplain),
			Tooltip:  msg.T(i18n.KeyConsoleExplain),
			Disabled: state.Running || state.ActiveDataSource == "" || isRedis,
		},
		{Kind: pluginapi.ToolbarItemSeparator},
		{
			ID:      ConsoleActDataSource,
			Kind:    pluginapi.ToolbarItemSelect,
			Label:   "Data Source",
			Tooltip: "Active Data Source",
			Value:   state.ActiveDataSource,
			Options: state.DataSourceOptions,
		},
		{
			ID:       ConsoleActSchema,
			Kind:     pluginapi.ToolbarItemSelect,
			Label:    schemaLabel,
			Tooltip:  schemaTip,
			Value:    state.ActiveSchema,
			Options:  state.SchemaOptions,
			Disabled: len(state.SchemaOptions) == 0,
		},
		{Kind: pluginapi.ToolbarItemSeparator},
		{
			ID:       ConsoleActTxMode,
			Kind:     pluginapi.ToolbarItemSelect,
			Label:    "Tx",
			Tooltip:  msg.T(i18n.KeyDialogFieldTxMode),
			Value:    txLabel,
			Options:  []string{"Auto", "Manual"},
			Disabled: isRedis,
		},
		{
			ID:       ConsoleActCommit,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyConsoleCommit),
			Tooltip:  msg.T(i18n.KeyConsoleCommit),
			Disabled: !state.InTransaction || isRedis,
		},
		{
			ID:       ConsoleActRollback,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyConsoleRollback),
			Tooltip:  msg.T(i18n.KeyConsoleRollback),
			Disabled: !state.InTransaction || isRedis,
		},
		{Kind: pluginapi.ToolbarItemSeparator},
		{
			ID:      ConsoleActPageLimit,
			Kind:    pluginapi.ToolbarItemSelect,
			Label:   "Limit",
			Tooltip: msg.T(i18n.KeyDialogFieldPageSize),
			Value:   limitStr,
			Options: pageOptions,
		},
		{
			ID:       ConsoleActFormat,
			Kind:     pluginapi.ToolbarItemButton,
			Label:    msg.T(i18n.KeyConsoleFormat),
			Tooltip:  msg.T(i18n.KeyConsoleFormat),
			Disabled: isRedis,
		},
		{
			ID:      ConsoleActHistory,
			Kind:    pluginapi.ToolbarItemButton,
			Label:   msg.T(i18n.KeyConsoleHistory),
			Tooltip: msg.T(i18n.KeyConsoleHistory),
		},
	}

	if badge, ok := EnvTagToolbarBadge(state.ColorTag, msg); ok {
		items = append(items, badge)
	}

	if state.ReadOnly {
		items = append(items, pluginapi.ViewToolbarItem{
			ID:      "ro_badge",
			Kind:    pluginapi.ToolbarItemBadge,
			Label:   "READ-ONLY",
			Tooltip: "This data source is in read-only mode",
		})
	}
	return items
}
