package assets

import (
	_ "embed"
	"strings"
)

//go:embed icon.svg
var IconSVG string

//go:embed node_datasource.svg
var NodeDataSourceSVG string

//go:embed node_schema.svg
var NodeSchemaSVG string

//go:embed node_table.svg
var NodeTableSVG string

//go:embed node_view.svg
var NodeViewSVG string

//go:embed node_column.svg
var NodeColumnSVG string

//go:embed node_key.svg
var NodeKeySVG string

//go:embed node_index.svg
var NodeIndexSVG string

//go:embed node_routine.svg
var NodeRoutineSVG string

//go:embed gutter_run.svg
var GutterRunSVG string

// NodeIcon returns the embedded SVG icon for a database explorer node kind.
func NodeIcon(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "datasource", "data_source":
		return NodeDataSourceSVG
	case "schema":
		return NodeSchemaSVG
	case "table":
		return NodeTableSVG
	case "view", "materialized_view":
		return NodeViewSVG
	case "column":
		return NodeColumnSVG
	case "key", "primary_key", "foreign_key":
		return NodeKeySVG
	case "index":
		return NodeIndexSVG
	case "routine", "function", "procedure":
		return NodeRoutineSVG
	case "run", "gutter_run":
		return GutterRunSVG
	default:
		return IconSVG
	}
}

// AllSVGs returns all embedded SVG assets keyed by filename.
func AllSVGs() map[string]string {
	return map[string]string{
		"icon.svg":            IconSVG,
		"node_datasource.svg": NodeDataSourceSVG,
		"node_schema.svg":     NodeSchemaSVG,
		"node_table.svg":      NodeTableSVG,
		"node_view.svg":       NodeViewSVG,
		"node_column.svg":     NodeColumnSVG,
		"node_key.svg":        NodeKeySVG,
		"node_index.svg":      NodeIndexSVG,
		"node_routine.svg":    NodeRoutineSVG,
		"gutter_run.svg":      GutterRunSVG,
	}
}
