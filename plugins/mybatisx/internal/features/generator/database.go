package generator

import (
	"fmt"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

const (
	DialogBtnLoadTable = "load_table"
	DialogBtnGenerate  = "generate"
	DialogBtnCancel    = "cancel"
)

// FromDatabaseTableSchema converts live introspected metadata from nativeidea.database.v1
// directly into the unified generator.TableMeta model.
func FromDatabaseTableSchema(tbl *pluginapi.DatabaseTableSchema, engine string) (TableMeta, error) {
	if tbl == nil || strings.TrimSpace(tbl.Name) == "" {
		return TableMeta{}, fmt.Errorf("empty database table schema")
	}
	if !tbl.DetailsLoaded || len(tbl.Columns) == 0 {
		return TableMeta{}, fmt.Errorf("table %q column metadata is not loaded", tbl.Name)
	}

	tm := TableMeta{
		Name:    strings.TrimSpace(tbl.Name),
		Comment: strings.TrimSpace(tbl.Comment),
		Dialect: normalizeEngineDialect(engine),
	}

	for _, col := range tbl.Columns {
		colName := strings.TrimSpace(col.Name)
		if colName == "" {
			continue
		}
		rawType := strings.TrimSpace(col.DataType)
		fullType, baseType, length, prec, scale, _ := parseSQLColumnType(rawType)
		if fullType == "" {
			fullType = rawType
		}
		if baseType == "" {
			baseType = strings.ToUpper(rawType)
		}
		javaType, javaImport, kotlinType, jdbcType := mapSQLType(baseType, length, prec, scale)
		cm := ColumnMeta{
			Name:          colName,
			PropertyName:  safePropertyIdent(model.SnakeToCamel(colName, false)),
			SQLType:       fullType,
			JavaType:      javaType,
			JavaImport:    javaImport,
			KotlinType:    kotlinType,
			JdbcType:      jdbcType,
			Length:        length,
			Precision:     prec,
			Scale:         scale,
			Nullable:      col.Nullable && !col.PrimaryKey,
			PrimaryKey:    col.PrimaryKey,
			AutoIncrement: col.AutoIncrement,
			DefaultValue:  strings.TrimSpace(col.DefaultExpr),
			Comment:       strings.TrimSpace(col.Comment),
		}
		tm.Columns = append(tm.Columns, cm)
		if col.PrimaryKey {
			tm.PrimaryKeys = append(tm.PrimaryKeys, colName)
		}
	}

	if len(tm.Columns) == 0 {
		return TableMeta{}, fmt.Errorf("table %q has no valid columns", tbl.Name)
	}
	return tm, nil
}

func normalizeEngineDialect(engine string) string {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "postgres", "postgresql":
		return "postgresql"
	case "oracle":
		return "oracle"
	case "sqlite":
		return "sqlite"
	default:
		return "mysql"
	}
}

// FormatDataSourceOption builds a user-friendly select option label for a SQL data source.
func FormatDataSourceOption(ds pluginapi.DatabaseDataSourceInfo) string {
	var tags []string
	if ds.Connected {
		tags = append(tags, "Connected")
	} else {
		tags = append(tags, "Disconnected")
	}
	if ds.ColorTag != "" {
		tags = append(tags, strings.ToUpper(ds.ColorTag))
	}
	label := ds.Name
	if label == "" {
		label = ds.ID
	}
	return fmt.Sprintf("%s [%s] (%s)", label, strings.Join(tags, ", "), ds.ID)
}

// FormatTableOption formats a table option as "schema.table" (or "table" when schema is empty).
func FormatTableOption(schemaName, tableName string) string {
	s := strings.TrimSpace(schemaName)
	t := strings.TrimSpace(tableName)
	if s == "" {
		return t
	}
	return s + "." + t
}

// ParseTableOption splits a formatted "schema.table" option back into schema and table names.
func ParseTableOption(opt string) (schemaName, tableName string) {
	s := strings.TrimSpace(opt)
	if idx := strings.IndexByte(s, '.'); idx > 0 {
		return strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx+1:])
	}
	return "", s
}

// DatabaseDialogConfig carries state needed to build the "Generate Code from Database..." modal.
type DatabaseDialogConfig struct {
	Settings          model.Settings
	DefaultPkg        string
	DataSourceOptions []string
	SelectedDSOption  string
	TableOptions      []string
	SelectedTableOpt  string
	PreviewTable      *pluginapi.DatabaseTableSchema
	PreviewEngine     string
	PreviewLoading    bool
	StatusBanner      *pluginapi.ModalStatusBanner
}

// BuildDatabaseDialogRequest builds the stateful native modal dialog for live database code generation.
func BuildDatabaseDialogRequest(cfg DatabaseDialogConfig) pluginapi.ShowModalDialogRequest {
	msg := i18n.New(cfg.Settings.Locale)
	defaultPkg := strings.TrimSpace(cfg.DefaultPkg)
	if defaultPkg == "" {
		defaultPkg = "com.example"
	}
	xmlDir := strings.TrimSpace(cfg.Settings.DefaultXMLDir)
	if xmlDir == "" {
		xmlDir = "src/main/resources/mapper"
	}

	previewNode := BuildDatabaseColumnPreviewNode(cfg.PreviewTable, cfg.PreviewEngine, cfg.PreviewLoading, cfg.Settings.Locale)
	return pluginapi.ShowModalDialogRequest{
		ID:           DialogIDFromDatabase,
		Title:        msg.GenDialogDatabaseTitle(),
		Message:      "Select a connected SQL data source and table to generate Entity, Mapper, Mapper XML, and optional Service/ServiceImpl.",
		Width:        680,
		StatusBanner: cfg.StatusBanner,
		Body:         &previewNode,
		Fields: []pluginapi.SettingsField{
			{Key: "data_source", Type: pluginapi.FieldSelect, Label: "Data Source", Default: cfg.SelectedDSOption, Options: cfg.DataSourceOptions},
			{Key: "table", Type: pluginapi.FieldSelect, Label: "Table", Default: cfg.SelectedTableOpt, Options: cfg.TableOptions},
			{Key: "template", Type: pluginapi.FieldSelect, Label: "Template", Default: TemplateMyBatisPlus3, Options: []string{TemplateMyBatisPlus3, TemplateMyBatisPlus2, TemplateDefaultAll, TemplateMyBatisPlus3Kotlin}},
			{Key: "base_package", Type: pluginapi.FieldString, Label: "Base Package", Default: defaultPkg},
			{Key: "author", Type: pluginapi.FieldString, Label: "Author", Default: "MybatisX"},
			{Key: "table_prefix", Type: pluginapi.FieldString, Label: "Table Prefix to Strip", Default: ""},
			{Key: "use_lombok", Type: pluginapi.FieldBool, Label: "Use Lombok (@Data)", Default: true},
			{Key: "swagger_mode", Type: pluginapi.FieldSelect, Label: "API Doc Annotations", Default: SwaggerNone, Options: []string{SwaggerNone, Swagger2, SwaggerOpenAPI3}},
			{Key: "generate_service", Type: pluginapi.FieldBool, Label: "Generate Service & ServiceImpl", Default: true},
			{Key: "java_output_dir", Type: pluginapi.FieldString, Label: "Source Output Directory", Default: "src/main/java"},
			{Key: "xml_output_dir", Type: pluginapi.FieldString, Label: "Mapper XML Output Directory", Default: xmlDir},
		},
		Buttons: []pluginapi.ModalDialogButton{
			{ID: DialogBtnCancel, Label: "Cancel"},
			{ID: DialogBtnLoadTable, Label: "Load / Refresh Table", KeepOpen: true},
			{ID: DialogBtnGenerate, Label: "Generate", Primary: true},
		},
	}
}

// BuildDatabaseColumnPreviewNode renders a read-only column summary table for the modal dialog body.
func BuildDatabaseColumnPreviewNode(tbl *pluginapi.DatabaseTableSchema, engine string, loading bool, locale string) pluginapi.ViewNode {
	msg := i18n.New(locale)
	var b strings.Builder

	switch {
	case loading:
		name := ""
		if tbl != nil {
			name = tbl.Name
		}
		b.WriteString(msg.GenDatabaseTableLoading(name))
	case tbl == nil:
		b.WriteString("Select a table and click \"Load / Refresh Table\" to preview columns.")
	case !tbl.DetailsLoaded || len(tbl.Columns) == 0:
		b.WriteString(msg.GenDatabaseTableNotLoaded(tbl.Name))
	default:
		header := FormatTableOption(tbl.Schema, tbl.Name)
		if tbl.Comment != "" {
			header += " — " + tbl.Comment
		}
		b.WriteString(fmt.Sprintf("Table: %s (%d columns)\n", header, len(tbl.Columns)))
		b.WriteString("COLUMN | SQL TYPE | JAVA / KOTLIN | FLAGS | COMMENT\n")
		b.WriteString("------------------------------------------------------------\n")
		for _, col := range tbl.Columns {
			_, baseType, length, prec, scale, _ := parseSQLColumnType(col.DataType)
			if baseType == "" {
				baseType = strings.ToUpper(col.DataType)
			}
			jType, _, kType, _ := mapSQLType(baseType, length, prec, scale)
			typeDisp := jType
			if kType != jType {
				typeDisp = jType + "/" + kType
			}
			var flags []string
			if col.PrimaryKey {
				flags = append(flags, "PK")
			}
			if col.AutoIncrement {
				flags = append(flags, "AUTO")
			}
			if col.Nullable && !col.PrimaryKey {
				flags = append(flags, "NULL")
			} else {
				flags = append(flags, "NOT NULL")
			}
			line := fmt.Sprintf("%s | %s | %s | %s", col.Name, col.DataType, typeDisp, strings.Join(flags, ","))
			if col.Comment != "" {
				line += " | " + col.Comment
			}
			b.WriteString(line + "\n")
		}
	}

	return pluginapi.ViewNode{
		ID:   "db_gen_preview_col",
		Type: pluginapi.NodeColumn,
		Children: []pluginapi.ViewNode{
			{
				ID:    "db_gen_preview_code",
				Type:  pluginapi.NodeCode,
				Label: "Live Table Column Preview",
				Text:  strings.TrimRight(b.String(), "\n"),
			},
		},
	}
}
