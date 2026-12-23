package ui

import (
	"fmt"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// Database Output tool window identifiers and tab IDs.
const (
	ToolWindowOutputID   = "nativeidea.database.output"
	OutputTabsNodeID     = "output_tabs"
	OutputTabLogID       = "execution_log"
	OutputTabExplainID   = "explain_plan"
	OutputTabHistoryID   = "query_history"
	OutputHistoryTableID = "history_table"
)

// OutputResultTab holds one query result tab inside Database Output.
type OutputResultTab struct {
	ID    string
	Title string
	Grid  GridState
}

// ExecutionLogEntry captures one status line in the Database Output Execution Log.
type ExecutionLogEntry struct {
	Timestamp    string
	DataSource   string
	SQL          string
	Summary      string
	ErrorMessage string
}

// OutputState holds all view-model data for the Database Output tool window.
type OutputState struct {
	ActiveTab   string
	ResultTabs  []OutputResultTab
	Logs        []ExecutionLogEntry
	ExplainPlan *driver.ExplainPlan
	History     []model.HistoryEntry
}

// BuildOutputRoot renders the Database Output tool window (Result Set tabs, Execution Log, Explain Plan, Query History).
func BuildOutputRoot(state OutputState, msg i18n.Messages) pluginapi.ViewNode {
	var tabs []pluginapi.ViewTab

	for _, rt := range state.ResultTabs {
		grid := rt.Grid
		grid.IncludeInlineToolbar = true
		badge := ""
		if grid.Result != nil {
			badge = fmt.Sprintf("%d", len(grid.Result.Rows))
		}
		tabs = append(tabs, pluginapi.ViewTab{
			ID:        rt.ID,
			Title:     rt.Title,
			Badge:     badge,
			Closeable: true,
			Root:      BuildGridView(grid, msg),
		})
	}

	tabs = append(tabs, pluginapi.ViewTab{
		ID:    OutputTabLogID,
		Title: "Execution Log",
		Badge: fmt.Sprintf("%d", len(state.Logs)),
		Root:  buildExecutionLogNode(state.Logs),
	})

	tabs = append(tabs, pluginapi.ViewTab{
		ID:    OutputTabExplainID,
		Title: msg.T(i18n.KeyConsoleExplain),
		Root:  BuildExplainView(state.ExplainPlan, msg),
	})

	tabs = append(tabs, pluginapi.ViewTab{
		ID:    OutputTabHistoryID,
		Title: msg.T(i18n.KeyConsoleHistory),
		Badge: fmt.Sprintf("%d", len(state.History)),
		Root:  buildHistoryNode(state.History),
	})

	activeTab := state.ActiveTab
	if activeTab == "" {
		if len(state.ResultTabs) > 0 {
			activeTab = state.ResultTabs[0].ID
		} else {
			activeTab = OutputTabLogID
		}
	}

	return pluginapi.ViewNode{
		ID:        OutputTabsNodeID,
		Type:      pluginapi.NodeTabs,
		ActiveTab: activeTab,
		Tabs:      tabs,
	}
}

// BuildExplainView renders a structured execution plan table alongside the raw plan text/JSON.
func BuildExplainView(plan *driver.ExplainPlan, msg i18n.Messages) pluginapi.ViewNode {
	if plan == nil {
		return pluginapi.ViewNode{
			ID:   "explain_empty",
			Type: pluginapi.NodeText,
			Text: "Run Explain Plan on a SQL statement to inspect its execution plan.",
		}
	}

	var rows [][]pluginapi.ViewTableCell
	for _, n := range plan.Nodes {
		rows = append(rows, []pluginapi.ViewTableCell{
			{Value: fmt.Sprintf("%d", n.ID)},
			{Value: fmt.Sprintf("%d", n.Parent)},
			{Value: n.Operation},
			{Value: n.Target},
			{Value: n.Detail},
			{Value: n.Cost},
		})
	}

	dt := pluginapi.ViewDataTable{
		RowHeader: true,
		Columns: []pluginapi.ViewTableColumn{
			{Key: "id", Title: "ID", Width: 60, Align: pluginapi.TableAlignRight},
			{Key: "parent", Title: "Parent", Width: 70, Align: pluginapi.TableAlignRight},
			{Key: "operation", Title: "Operation", Width: 160},
			{Key: "target", Title: "Target", Width: 140},
			{Key: "detail", Title: "Detail", Width: 320},
			{Key: "cost", Title: "Cost", Width: 120},
		},
		Rows:      rows,
		TotalRows: len(rows),
		EmptyText: "No structured plan nodes.",
	}

	lang := "text"
	if strings.EqualFold(plan.Format, "json") {
		lang = "json"
	}

	tableNode := pluginapi.ViewNode{
		ID:    "explain_table",
		Type:  pluginapi.NodeDataTable,
		Table: &dt,
	}
	rawNode := pluginapi.ViewNode{
		ID:       "explain_raw",
		Type:     pluginapi.NodeCode,
		Language: lang,
		Value:    plan.Raw,
		ReadOnly: true,
	}

	return pluginapi.ViewNode{
		ID:        "explain_split",
		Type:      pluginapi.NodeSplit,
		Direction: pluginapi.SplitVertical,
		Ratio:     0.55,
		First:     &tableNode,
		Second:    &rawNode,
	}
}

func buildExecutionLogNode(logs []ExecutionLogEntry) pluginapi.ViewNode {
	if len(logs) == 0 {
		return pluginapi.ViewNode{
			ID:   "execution_log_empty",
			Type: pluginapi.NodeText,
			Text: "No SQL statements executed yet.",
		}
	}
	var b strings.Builder
	for i := len(logs) - 1; i >= 0; i-- {
		e := logs[i]
		status := e.Summary
		if e.ErrorMessage != "" {
			status = "ERROR: " + e.ErrorMessage
		}
		fmt.Fprintf(&b, "[%s] (%s) %s\n  %s\n\n", e.Timestamp, e.DataSource, status, singleLinePreview(e.SQL, 240))
	}
	return pluginapi.ViewNode{
		ID:       "execution_log_code",
		Type:     pluginapi.NodeCode,
		Language: "sql",
		Value:    strings.TrimSpace(b.String()),
		ReadOnly: true,
	}
}

func buildHistoryNode(entries []model.HistoryEntry) pluginapi.ViewNode {
	items := make([]pluginapi.ViewListItem, 0, len(entries))
	for i, e := range entries {
		sub := fmt.Sprintf("%s · %dms · %d rows", e.DataSourceID, e.ElapsedMs, e.RowsAffected)
		badge := "OK"
		if e.ErrText != "" {
			sub = fmt.Sprintf("%s · %dms · ERROR: %s", e.DataSourceID, e.ElapsedMs, e.ErrText)
			badge = "ERR"
		}
		items = append(items, pluginapi.ViewListItem{
			ID:       fmt.Sprintf("history:%d", i),
			Title:    singleLinePreview(e.SQL, 120),
			Subtitle: sub,
			Badge:    badge,
			Payload:  e.SQL,
		})
	}
	if len(items) == 0 {
		return pluginapi.ViewNode{
			ID:   "history_empty",
			Type: pluginapi.NodeText,
			Text: "Query history is empty.",
		}
	}
	return pluginapi.ViewNode{
		ID:    OutputHistoryTableID,
		Type:  pluginapi.NodeList,
		Items: items,
	}
}

func singleLinePreview(s string, maxLen int) string {
	clean := strings.Join(strings.Fields(s), " ")
	if len(clean) <= maxLen {
		return clean
	}
	return clean[:maxLen-3] + "..."
}
