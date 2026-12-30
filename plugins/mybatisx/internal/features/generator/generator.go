package generator

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

var reValidClassIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var reservedIdentifiers = map[string]bool{
	// Java reserved keywords
	"abstract": true, "assert": true, "boolean": true, "break": true, "byte": true,
	"case": true, "catch": true, "char": true, "class": true, "const": true,
	"continue": true, "default": true, "do": true, "double": true, "else": true,
	"enum": true, "extends": true, "final": true, "finally": true, "float": true,
	"for": true, "goto": true, "if": true, "implements": true, "import": true,
	"instanceof": true, "int": true, "interface": true, "long": true, "native": true,
	"new": true, "package": true, "private": true, "protected": true, "public": true,
	"return": true, "short": true, "static": true, "strictfp": true, "super": true,
	"switch": true, "synchronized": true, "this": true, "throw": true, "throws": true,
	"transient": true, "try": true, "void": true, "volatile": true, "while": true,
	"true": true, "false": true, "null": true, "record": true, "sealed": true, "var": true,
	// Kotlin hard keywords
	"as": true, "fun": true, "in": true, "is": true, "object": true,
	"typealias": true, "typeof": true, "val": true, "when": true,
}

func safePropertyIdent(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return "field"
	}
	var b strings.Builder
	for i, r := range s {
		if i == 0 && !unicode.IsLetter(r) && r != '_' {
			b.WriteString("col")
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if out == "" {
		out = "field"
	}
	if reservedIdentifiers[out] {
		out += "Field"
	}
	return out
}

func quoteJavaString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func quoteKotlinString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '$':
			b.WriteString(`\$`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

var xmlAttrEscaper = strings.NewReplacer(
	"&", "&amp;",
	`"`, "&quot;",
	"'", "&apos;",
	"<", "&lt;",
	">", "&gt;",
)

func escapeXMLAttr(s string) string {
	return xmlAttrEscaper.Replace(s)
}

var xmlTextEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
)

func escapeXMLText(s string) string {
	return xmlTextEscaper.Replace(s)
}

const (
	TemplateMyBatisPlus3       = "mybatis-plus3"
	TemplateMyBatisPlus2       = "mybatis-plus2"
	TemplateDefaultAll         = "default-all"
	TemplateMyBatisPlus3Kotlin = "mybatis-plus3-kotlin"

	SwaggerNone     = "none"
	Swagger2        = "swagger2"
	SwaggerOpenAPI3 = "openapi3"

	DialogIDFromDDL      = "nativeidea.mybatisx.gen.ddl"
	DialogIDFromEntity   = "nativeidea.mybatisx.gen.entity"
	DialogIDFromDatabase = "nativeidea.mybatisx.gen.database"
)

// GenerateOptions configures code generation output.
type GenerateOptions struct {
	Template      string
	BasePackage   string
	Author        string
	UseLombok     bool
	SwaggerMode   string // "none", "swagger2", "openapi3"
	JavaOutputDir string
	XMLOutputDir  string
	TablePrefix   string
	SkipEntity    bool
	SkipService   bool
}

// GeneratedFile represents one generated project-relative source or XML file.
type GeneratedFile struct {
	Path    string
	Content string
	Kind    string // "entity", "mapper", "xml", "service", "service_impl"
}

// FromJavaType converts an indexed Java/Kotlin Entity type into the unified TableMeta model.
func FromJavaType(jt *model.JavaType, cfg model.ProjectConfig) (TableMeta, error) {
	if jt == nil || jt.Name == "" {
		return TableMeta{}, fmt.Errorf("empty entity type")
	}
	tableName := strings.TrimSpace(jt.TableName)
	if tableName == "" {
		tableName = cfg.TablePrefix + model.CamelToSnake(jt.Name)
	}
	tm := TableMeta{
		Name:          tableName,
		EntityName:    jt.Name,
		EntityPackage: jt.Package,
	}
	for _, f := range jt.Fields {
		if !f.Exist || f.Name == "" || f.Name == "serialVersionUID" {
			continue
		}
		colName := strings.TrimSpace(f.ColumnName)
		if colName == "" {
			colName = model.CamelToSnake(f.Name)
		}
		jtName, jImport, ktName, jdbc := mapJavaFieldType(f.TypeName)
		isPK := f.IsTableID || strings.EqualFold(f.Name, "id")
		col := ColumnMeta{
			Name:          colName,
			PropertyName:  f.Name,
			SQLType:       jdbc,
			JavaType:      jtName,
			JavaImport:    jImport,
			KotlinType:    ktName,
			JdbcType:      jdbc,
			Nullable:      !isPK,
			PrimaryKey:    isPK,
			AutoIncrement: isPK && (jtName == "Long" || jtName == "Integer"),
		}
		tm.Columns = append(tm.Columns, col)
		if isPK {
			tm.PrimaryKeys = append(tm.PrimaryKeys, colName)
		}
	}
	if len(tm.Columns) == 0 {
		return TableMeta{}, fmt.Errorf("entity %s has no persistent fields", jt.Name)
	}
	return tm, nil
}

// Generate produces Entity, Mapper, Mapper XML, Service, and ServiceImpl files for one table.
func Generate(table TableMeta, opts GenerateOptions) ([]GeneratedFile, error) {
	if strings.TrimSpace(table.Name) == "" || len(table.Columns) == 0 {
		return nil, fmt.Errorf("table metadata must have a name and at least one column")
	}
	// Reject path separators, traversal tokens, or NUL bytes in table name before deriving file names.
	if strings.ContainsAny(table.Name, "/\\\x00") || strings.Contains(table.Name, "..") {
		return nil, fmt.Errorf("invalid table name %q", table.Name)
	}
	normOpts, err := normalizeOptions(opts)
	if err != nil {
		return nil, err
	}

	className := ""
	if strings.TrimSpace(table.EntityName) != "" {
		className = strings.TrimSpace(table.EntityName)
	} else {
		className = entityClassName(table.Name, normOpts.TablePrefix)
	}
	if !reValidClassIdent.MatchString(className) || reservedIdentifiers[strings.ToLower(className)] {
		return nil, fmt.Errorf("invalid generated class name %q derived from table %q", className, table.Name)
	}

	// Sanitize and deduplicate column property names so generated Java/Kotlin compiles cleanly.
	safeTable := table
	safeTable.Columns = make([]ColumnMeta, len(table.Columns))
	usedProps := make(map[string]int, len(table.Columns))
	for i, c := range table.Columns {
		base := safePropertyIdent(c.PropertyName)
		if count := usedProps[base]; count > 0 {
			suffix := count + 1
			cand := fmt.Sprintf("%s%d", base, suffix)
			for usedProps[cand] > 0 || reservedIdentifiers[cand] {
				suffix++
				cand = fmt.Sprintf("%s%d", base, suffix)
			}
			usedProps[base] = suffix
			usedProps[cand] = 1
			c.PropertyName = cand
		} else {
			usedProps[base] = 1
			c.PropertyName = base
		}
		safeTable.Columns[i] = c
	}

	entityFQN := normOpts.BasePackage + ".entity." + className
	if normOpts.SkipEntity && strings.TrimSpace(table.EntityPackage) != "" {
		if err := ValidatePackageName(strings.TrimSpace(table.EntityPackage)); err != nil {
			return nil, err
		}
		entityFQN = strings.TrimSpace(table.EntityPackage) + "." + className
	}

	pkgPath := strings.ReplaceAll(normOpts.BasePackage, ".", "/")
	isKotlin := normOpts.Template == TemplateMyBatisPlus3Kotlin
	ext := ".java"
	if isKotlin {
		ext = ".kt"
	}

	var files []GeneratedFile
	if !normOpts.SkipEntity {
		var entityContent string
		if isKotlin {
			entityContent = renderKotlinEntity(safeTable, className, normOpts)
		} else {
			entityContent = renderJavaEntity(safeTable, className, normOpts)
		}
		files = append(files, GeneratedFile{
			Path:    path.Join(normOpts.JavaOutputDir, pkgPath, "entity", className+ext),
			Content: entityContent,
			Kind:    "entity",
		})
	}

	var mapperContent, xmlContent, svcContent, svcImplContent string
	switch normOpts.Template {
	case TemplateMyBatisPlus3:
		mapperContent = renderMPJavaMapper(className, entityFQN, normOpts, false)
		xmlContent = renderMPMapperXML(safeTable, className, entityFQN, normOpts)
		svcContent = renderMPJavaService(className, entityFQN, normOpts, false)
		svcImplContent = renderMPJavaServiceImpl(className, entityFQN, normOpts, false)
	case TemplateMyBatisPlus2:
		mapperContent = renderMPJavaMapper(className, entityFQN, normOpts, true)
		xmlContent = renderMPMapperXML(safeTable, className, entityFQN, normOpts)
		svcContent = renderMPJavaService(className, entityFQN, normOpts, true)
		svcImplContent = renderMPJavaServiceImpl(className, entityFQN, normOpts, true)
	case TemplateDefaultAll:
		mapperContent = renderClassicJavaMapper(safeTable, className, entityFQN, normOpts)
		xmlContent = renderClassicMapperXML(safeTable, className, entityFQN, normOpts)
		svcContent = renderClassicJavaService(safeTable, className, entityFQN, normOpts)
		svcImplContent = renderClassicJavaServiceImpl(safeTable, className, entityFQN, normOpts)
	case TemplateMyBatisPlus3Kotlin:
		mapperContent = renderMPKotlinMapper(className, entityFQN, normOpts)
		xmlContent = renderMPMapperXML(safeTable, className, entityFQN, normOpts)
		svcContent = renderMPKotlinService(className, entityFQN, normOpts)
		svcImplContent = renderMPKotlinServiceImpl(className, entityFQN, normOpts)
	}

	files = append(files,
		GeneratedFile{
			Path:    path.Join(normOpts.JavaOutputDir, pkgPath, "mapper", className+"Mapper"+ext),
			Content: mapperContent,
			Kind:    "mapper",
		},
		GeneratedFile{
			Path:    path.Join(normOpts.XMLOutputDir, className+"Mapper.xml"),
			Content: xmlContent,
			Kind:    "xml",
		},
	)
	if !normOpts.SkipService {
		files = append(files,
			GeneratedFile{
				Path:    path.Join(normOpts.JavaOutputDir, pkgPath, "service", className+"Service"+ext),
				Content: svcContent,
				Kind:    "service",
			},
			GeneratedFile{
				Path:    path.Join(normOpts.JavaOutputDir, pkgPath, "service", "impl", className+"ServiceImpl"+ext),
				Content: svcImplContent,
				Kind:    "service_impl",
			},
		)
	}

	// Re-validate every generated relative path AND enforce output directory prefix containment.
	for _, f := range files {
		if err := ValidateSafeRelPath(f.Path); err != nil {
			return nil, err
		}
		if f.Kind == "xml" {
			if !strings.HasPrefix(f.Path, normOpts.XMLOutputDir+"/") {
				return nil, fmt.Errorf("generated XML path %q escapes %q", f.Path, normOpts.XMLOutputDir)
			}
		} else {
			if !strings.HasPrefix(f.Path, normOpts.JavaOutputDir+"/") {
				return nil, fmt.Errorf("generated source path %q escapes %q", f.Path, normOpts.JavaOutputDir)
			}
		}
	}
	return files, nil
}

// BuildWorkspaceEdit generates files for one or more tables and packages them into a safe
// workspace.v1.applyWorkspaceEdit request, enforcing Restricted Mode and path safety.
func BuildWorkspaceEdit(tables []TableMeta, opts GenerateOptions, trusted bool) (*pluginapi.ApplyWorkspaceEditRequest, int, error) {
	if !trusted {
		return nil, 0, fmt.Errorf("restricted mode: cannot create or modify files")
	}
	var creates []pluginapi.WorkspaceCreateFile
	for _, tbl := range tables {
		genFiles, err := Generate(tbl, opts)
		if err != nil {
			return nil, 0, err
		}
		for _, gf := range genFiles {
			creates = append(creates, pluginapi.WorkspaceCreateFile{
				Path:             gf.Path,
				Text:             gf.Content,
				OverwriteIfEmpty: true,
			})
		}
	}
	return &pluginapi.ApplyWorkspaceEditRequest{
		Title:       fmt.Sprintf("MybatisX: Generate %d file(s)", len(creates)),
		CreateFiles: creates,
		OpenFirst:   true,
	}, len(creates), nil
}

// BuildDDLDialogRequest builds the native modal wizard dialog for "Generate Code from DDL SQL...".
func BuildDDLDialogRequest(settings model.Settings, defaultPkg string) pluginapi.ShowModalDialogRequest {
	msg := i18n.New(settings.Locale)
	if defaultPkg == "" {
		defaultPkg = "com.example"
	}
	xmlDir := settings.DefaultXMLDir
	if xmlDir == "" {
		xmlDir = "src/main/resources/mapper"
	}
	return pluginapi.ShowModalDialogRequest{
		ID:      DialogIDFromDDL,
		Title:   msg.GenDialogDDLTitle(),
		Message: "Paste one or more CREATE TABLE DDL statements (MySQL / PostgreSQL / Oracle / H2).",
		Width:   640,
		Fields: []pluginapi.SettingsField{
			{Key: "ddl_sql", Type: pluginapi.FieldMultiline, Label: "CREATE TABLE DDL SQL", Placeholder: "CREATE TABLE t_user (\n  id BIGINT PRIMARY KEY AUTO_INCREMENT,\n  user_name VARCHAR(64) NOT NULL\n);"},
			{Key: "template", Type: pluginapi.FieldSelect, Label: "Template", Default: TemplateMyBatisPlus3, Options: []string{TemplateMyBatisPlus3, TemplateMyBatisPlus2, TemplateDefaultAll, TemplateMyBatisPlus3Kotlin}},
			{Key: "base_package", Type: pluginapi.FieldString, Label: "Base Package", Default: defaultPkg},
			{Key: "author", Type: pluginapi.FieldString, Label: "Author", Default: "MybatisX"},
			{Key: "table_prefix", Type: pluginapi.FieldString, Label: "Table Prefix to Strip", Default: ""},
			{Key: "use_lombok", Type: pluginapi.FieldBool, Label: "Use Lombok (@Data)", Default: true},
			{Key: "swagger_mode", Type: pluginapi.FieldSelect, Label: "API Doc Annotations", Default: SwaggerNone, Options: []string{SwaggerNone, Swagger2, SwaggerOpenAPI3}},
			{Key: "java_output_dir", Type: pluginapi.FieldString, Label: "Source Output Directory", Default: "src/main/java"},
			{Key: "xml_output_dir", Type: pluginapi.FieldString, Label: "Mapper XML Output Directory", Default: xmlDir},
		},
		Buttons: []pluginapi.ModalDialogButton{
			{ID: "cancel", Label: "Cancel"},
			{ID: "generate", Label: "Generate", Primary: true},
		},
	}
}

// BuildEntityDialogRequest builds the native modal wizard dialog for "Generate Code from Entity...".
func BuildEntityDialogRequest(entity *model.JavaType, settings model.Settings) pluginapi.ShowModalDialogRequest {
	msg := i18n.New(settings.Locale)
	basePkg := "com.example"
	if entity != nil && entity.Package != "" {
		basePkg = strings.TrimSuffix(entity.Package, ".entity")
		basePkg = strings.TrimSuffix(basePkg, ".domain")
		basePkg = strings.TrimSuffix(basePkg, ".model")
		basePkg = strings.TrimSuffix(basePkg, ".po")
	}
	defaultTpl := TemplateMyBatisPlus3
	defaultSrcDir := "src/main/java"
	if entity != nil && entity.Language == "kotlin" {
		defaultTpl = TemplateMyBatisPlus3Kotlin
		defaultSrcDir = "src/main/kotlin"
	}
	xmlDir := settings.DefaultXMLDir
	if xmlDir == "" {
		xmlDir = "src/main/resources/mapper"
	}
	name := ""
	if entity != nil {
		name = entity.Name
	}
	return pluginapi.ShowModalDialogRequest{
		ID:      DialogIDFromEntity,
		Title:   msg.GenDialogEntityTitle(name),
		Message: "Configure target template and directories for Mapper, XML, Service, and ServiceImpl.",
		Width:   560,
		Fields: []pluginapi.SettingsField{
			{Key: "template", Type: pluginapi.FieldSelect, Label: "Template", Default: defaultTpl, Options: []string{TemplateMyBatisPlus3, TemplateMyBatisPlus2, TemplateDefaultAll, TemplateMyBatisPlus3Kotlin}},
			{Key: "base_package", Type: pluginapi.FieldString, Label: "Base Package", Default: basePkg},
			{Key: "author", Type: pluginapi.FieldString, Label: "Author", Default: "MybatisX"},
			{Key: "use_lombok", Type: pluginapi.FieldBool, Label: "Use Lombok (@Data)", Default: true},
			{Key: "swagger_mode", Type: pluginapi.FieldSelect, Label: "API Doc Annotations", Default: SwaggerNone, Options: []string{SwaggerNone, Swagger2, SwaggerOpenAPI3}},
			{Key: "java_output_dir", Type: pluginapi.FieldString, Label: "Source Output Directory", Default: defaultSrcDir},
			{Key: "xml_output_dir", Type: pluginapi.FieldString, Label: "Mapper XML Output Directory", Default: xmlDir},
		},
		Buttons: []pluginapi.ModalDialogButton{
			{ID: "cancel", Label: "Cancel"},
			{ID: "generate", Label: "Generate", Primary: true},
		},
	}
}

// OptionsFromDialogValues extracts GenerateOptions from a ModalDialogResult.Values map.
func OptionsFromDialogValues(values map[string]any, skipEntity bool) GenerateOptions {
	getStr := func(k, def string) string {
		if v, ok := values[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	getBool := func(k string, def bool) bool {
		if v, ok := values[k].(bool); ok {
			return v
		}
		return def
	}
	return GenerateOptions{
		Template:      getStr("template", TemplateMyBatisPlus3),
		BasePackage:   getStr("base_package", "com.example"),
		Author:        getStr("author", "MybatisX"),
		UseLombok:     getBool("use_lombok", true),
		SwaggerMode:   getStr("swagger_mode", SwaggerNone),
		JavaOutputDir: getStr("java_output_dir", ""),
		XMLOutputDir:  getStr("xml_output_dir", "src/main/resources/mapper"),
		TablePrefix:   getStr("table_prefix", ""),
		SkipEntity:    skipEntity,
		SkipService:   !getBool("generate_service", true),
	}
}

func normalizeOptions(opts GenerateOptions) (GenerateOptions, error) {
	switch opts.Template {
	case "", TemplateMyBatisPlus3:
		opts.Template = TemplateMyBatisPlus3
	case TemplateMyBatisPlus2, TemplateDefaultAll, TemplateMyBatisPlus3Kotlin:
	default:
		return opts, fmt.Errorf("unsupported template %q", opts.Template)
	}
	opts.BasePackage = strings.TrimSpace(opts.BasePackage)
	if opts.BasePackage == "" {
		opts.BasePackage = "com.example"
	}
	if err := ValidatePackageName(opts.BasePackage); err != nil {
		return opts, err
	}
	if strings.TrimSpace(opts.Author) == "" {
		opts.Author = "MybatisX"
	}
	switch strings.ToLower(strings.TrimSpace(opts.SwaggerMode)) {
	case "", SwaggerNone:
		opts.SwaggerMode = SwaggerNone
	case Swagger2:
		opts.SwaggerMode = Swagger2
	case SwaggerOpenAPI3:
		opts.SwaggerMode = SwaggerOpenAPI3
	default:
		opts.SwaggerMode = SwaggerNone
	}
	if strings.TrimSpace(opts.JavaOutputDir) == "" {
		if opts.Template == TemplateMyBatisPlus3Kotlin {
			opts.JavaOutputDir = "src/main/kotlin"
		} else {
			opts.JavaOutputDir = "src/main/java"
		}
	}
	if strings.TrimSpace(opts.XMLOutputDir) == "" {
		opts.XMLOutputDir = "src/main/resources/mapper"
	}
	if err := ValidateSafeRelPath(opts.JavaOutputDir); err != nil {
		return opts, fmt.Errorf("java_output_dir: %w", err)
	}
	if err := ValidateSafeRelPath(opts.XMLOutputDir); err != nil {
		return opts, fmt.Errorf("xml_output_dir: %w", err)
	}
	opts.JavaOutputDir = cleanRelPath(opts.JavaOutputDir)
	opts.XMLOutputDir = cleanRelPath(opts.XMLOutputDir)
	return opts, nil
}

// ValidateSafeRelPath ensures p is a clean project-relative path with no traversal or absolute roots.
func ValidateSafeRelPath(p string) error {
	s := strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	if s == "" {
		return fmt.Errorf("empty path")
	}
	if strings.ContainsRune(s, '\x00') {
		return fmt.Errorf("path contains NUL byte")
	}
	if strings.HasPrefix(s, "/") || (len(s) >= 2 && s[1] == ':') {
		return fmt.Errorf("absolute path %q is not allowed", p)
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return fmt.Errorf("path traversal '..' in %q is not allowed", p)
		}
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("invalid relative path %q", p)
	}
	return nil
}

// ValidatePackageName validates a dot-separated Java/Kotlin package identifier,
// rejecting empty segments, invalid identifier characters, and reserved keywords.
func ValidatePackageName(pkg string) error {
	parts := strings.Split(pkg, ".")
	if len(parts) == 0 {
		return fmt.Errorf("empty package name")
	}
	for _, seg := range parts {
		if seg == "" {
			return fmt.Errorf("invalid package name %q", pkg)
		}
		if reservedIdentifiers[seg] {
			return fmt.Errorf("reserved keyword segment %q in package %q", seg, pkg)
		}
		for i, r := range seg {
			if i == 0 {
				if !unicode.IsLetter(r) && r != '_' {
					return fmt.Errorf("invalid package segment %q in %q", seg, pkg)
				}
			} else if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
				return fmt.Errorf("invalid package segment %q in %q", seg, pkg)
			}
		}
	}
	return nil
}

func cleanRelPath(p string) string {
	return path.Clean(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"))
}

func entityClassName(tableName, prefix string) string {
	name := strings.TrimSpace(tableName)
	if prefix != "" && strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix)) && len(name) > len(prefix) {
		name = name[len(prefix):]
	}
	return model.SnakeToCamel(name, true)
}

// --- Template Renderers ---

func renderJavaEntity(table TableMeta, className string, opts GenerateOptions) string {
	imports := map[string]bool{
		"java.io.Serializable": true,
	}
	for _, c := range table.Columns {
		if c.JavaImport != "" {
			imports[c.JavaImport] = true
		}
	}
	if opts.UseLombok {
		imports["lombok.Data"] = true
	}
	switch opts.Template {
	case TemplateMyBatisPlus3:
		imports["com.baomidou.mybatisplus.annotation.TableName"] = true
		imports["com.baomidou.mybatisplus.annotation.TableField"] = true
		if hasPrimaryKey(table) {
			imports["com.baomidou.mybatisplus.annotation.TableId"] = true
			if hasAutoIncPK(table) {
				imports["com.baomidou.mybatisplus.annotation.IdType"] = true
			}
		}
	case TemplateMyBatisPlus2:
		imports["com.baomidou.mybatisplus.annotations.TableName"] = true
		imports["com.baomidou.mybatisplus.annotations.TableField"] = true
		if hasPrimaryKey(table) {
			imports["com.baomidou.mybatisplus.annotations.TableId"] = true
			if hasAutoIncPK(table) {
				imports["com.baomidou.mybatisplus.enums.IdType"] = true
			}
		}
	}
	switch opts.SwaggerMode {
	case Swagger2:
		imports["io.swagger.annotations.ApiModel"] = true
		imports["io.swagger.annotations.ApiModelProperty"] = true
	case SwaggerOpenAPI3:
		imports["io.swagger.v3.oas.annotations.media.Schema"] = true
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.entity;\n\n", opts.BasePackage))
	writeSortedJavaImports(&b, imports)
	b.WriteString("\n")
	writeJavadoc(&b, table.Comment, opts.Author)

	if opts.UseLombok {
		b.WriteString("@Data\n")
	}
	if opts.Template == TemplateMyBatisPlus3 || opts.Template == TemplateMyBatisPlus2 {
		b.WriteString(fmt.Sprintf("@TableName(%s)\n", quoteJavaString(table.Name)))
	}
	switch opts.SwaggerMode {
	case Swagger2:
		b.WriteString(fmt.Sprintf("@ApiModel(value = %s, description = %s)\n", quoteJavaString(className), quoteJavaString(firstNonEmpty(table.Comment, table.Name))))
	case SwaggerOpenAPI3:
		b.WriteString(fmt.Sprintf("@Schema(name = %s, description = %s)\n", quoteJavaString(className), quoteJavaString(firstNonEmpty(table.Comment, table.Name))))
	}
	b.WriteString(fmt.Sprintf("public class %s implements Serializable {\n", className))
	b.WriteString("    private static final long serialVersionUID = 1L;\n\n")

	for _, c := range table.Columns {
		if c.Comment != "" {
			b.WriteString(fmt.Sprintf("    /** %s */\n", sanitizeJavadoc(c.Comment)))
		}
		switch opts.SwaggerMode {
		case Swagger2:
			b.WriteString(fmt.Sprintf("    @ApiModelProperty(value = %s)\n", quoteJavaString(firstNonEmpty(c.Comment, c.PropertyName))))
		case SwaggerOpenAPI3:
			b.WriteString(fmt.Sprintf("    @Schema(description = %s)\n", quoteJavaString(firstNonEmpty(c.Comment, c.PropertyName))))
		}
		if opts.Template == TemplateMyBatisPlus3 || opts.Template == TemplateMyBatisPlus2 {
			if c.PrimaryKey {
				if c.AutoIncrement {
					b.WriteString(fmt.Sprintf("    @TableId(value = %s, type = IdType.AUTO)\n", quoteJavaString(c.Name)))
				} else {
					b.WriteString(fmt.Sprintf("    @TableId(%s)\n", quoteJavaString(c.Name)))
				}
			} else {
				b.WriteString(fmt.Sprintf("    @TableField(%s)\n", quoteJavaString(c.Name)))
			}
		}
		b.WriteString(fmt.Sprintf("    private %s %s;\n\n", c.JavaType, c.PropertyName))
	}

	if !opts.UseLombok {
		for _, c := range table.Columns {
			capName := upperFirst(c.PropertyName)
			b.WriteString(fmt.Sprintf("    public %s get%s() {\n        return this.%s;\n    }\n\n", c.JavaType, capName, c.PropertyName))
			b.WriteString(fmt.Sprintf("    public void set%s(%s %s) {\n        this.%s = %s;\n    }\n\n", capName, c.JavaType, c.PropertyName, c.PropertyName, c.PropertyName))
		}
	}

	b.WriteString("}\n")
	return b.String()
}

func renderKotlinEntity(table TableMeta, className string, opts GenerateOptions) string {
	imports := map[string]bool{
		"java.io.Serializable":                           true,
		"com.baomidou.mybatisplus.annotation.TableName":  true,
		"com.baomidou.mybatisplus.annotation.TableField": true,
	}
	if hasPrimaryKey(table) {
		imports["com.baomidou.mybatisplus.annotation.TableId"] = true
		if hasAutoIncPK(table) {
			imports["com.baomidou.mybatisplus.annotation.IdType"] = true
		}
	}
	for _, c := range table.Columns {
		if c.JavaImport != "" {
			imports[c.JavaImport] = true
		}
	}
	switch opts.SwaggerMode {
	case Swagger2:
		imports["io.swagger.annotations.ApiModel"] = true
		imports["io.swagger.annotations.ApiModelProperty"] = true
	case SwaggerOpenAPI3:
		imports["io.swagger.v3.oas.annotations.media.Schema"] = true
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.entity\n\n", opts.BasePackage))
	writeSortedKotlinImports(&b, imports)
	b.WriteString("\n")
	writeJavadoc(&b, table.Comment, opts.Author)
	b.WriteString(fmt.Sprintf("@TableName(%s)\n", quoteKotlinString(table.Name)))
	switch opts.SwaggerMode {
	case Swagger2:
		b.WriteString(fmt.Sprintf("@ApiModel(value = %s, description = %s)\n", quoteKotlinString(className), quoteKotlinString(firstNonEmpty(table.Comment, table.Name))))
	case SwaggerOpenAPI3:
		b.WriteString(fmt.Sprintf("@Schema(name = %s, description = %s)\n", quoteKotlinString(className), quoteKotlinString(firstNonEmpty(table.Comment, table.Name))))
	}
	b.WriteString(fmt.Sprintf("data class %s(\n", className))
	for i, c := range table.Columns {
		if c.Comment != "" {
			b.WriteString(fmt.Sprintf("    /** %s */\n", sanitizeJavadoc(c.Comment)))
		}
		switch opts.SwaggerMode {
		case Swagger2:
			b.WriteString(fmt.Sprintf("    @ApiModelProperty(value = %s)\n", quoteKotlinString(firstNonEmpty(c.Comment, c.PropertyName))))
		case SwaggerOpenAPI3:
			b.WriteString(fmt.Sprintf("    @Schema(description = %s)\n", quoteKotlinString(firstNonEmpty(c.Comment, c.PropertyName))))
		}
		if c.PrimaryKey {
			if c.AutoIncrement {
				b.WriteString(fmt.Sprintf("    @TableId(value = %s, type = IdType.AUTO)\n", quoteKotlinString(c.Name)))
			} else {
				b.WriteString(fmt.Sprintf("    @TableId(%s)\n", quoteKotlinString(c.Name)))
			}
		} else {
			b.WriteString(fmt.Sprintf("    @TableField(%s)\n", quoteKotlinString(c.Name)))
		}
		comma := ","
		if i == len(table.Columns)-1 {
			comma = ""
		}
		b.WriteString(fmt.Sprintf("    var %s: %s? = null%s\n", c.PropertyName, c.KotlinType, comma))
	}
	b.WriteString(") : Serializable\n")
	return b.String()
}

func renderMPJavaMapper(className, entityFQN string, opts GenerateOptions, mp2 bool) string {
	baseMapperImport := "com.baomidou.mybatisplus.core.mapper.BaseMapper"
	if mp2 {
		baseMapperImport = "com.baomidou.mybatisplus.mapper.BaseMapper"
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.mapper;\n\n", opts.BasePackage))
	b.WriteString(fmt.Sprintf("import %s;\n", baseMapperImport))
	b.WriteString(fmt.Sprintf("import %s;\n", entityFQN))
	b.WriteString("import org.apache.ibatis.annotations.Mapper;\n\n")
	writeJavadoc(&b, className+" Mapper interface", opts.Author)
	b.WriteString("@Mapper\n")
	b.WriteString(fmt.Sprintf("public interface %sMapper extends BaseMapper<%s> {\n}\n", className, className))
	return b.String()
}

func renderMPJavaService(className, entityFQN string, opts GenerateOptions, mp2 bool) string {
	iServiceImport := "com.baomidou.mybatisplus.extension.service.IService"
	if mp2 {
		iServiceImport = "com.baomidou.mybatisplus.service.IService"
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.service;\n\n", opts.BasePackage))
	b.WriteString(fmt.Sprintf("import %s;\n", iServiceImport))
	b.WriteString(fmt.Sprintf("import %s;\n\n", entityFQN))
	writeJavadoc(&b, className+" Service interface", opts.Author)
	b.WriteString(fmt.Sprintf("public interface %sService extends IService<%s> {\n}\n", className, className))
	return b.String()
}

func renderMPJavaServiceImpl(className, entityFQN string, opts GenerateOptions, mp2 bool) string {
	svcImplImport := "com.baomidou.mybatisplus.extension.service.impl.ServiceImpl"
	if mp2 {
		svcImplImport = "com.baomidou.mybatisplus.service.impl.ServiceImpl"
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.service.impl;\n\n", opts.BasePackage))
	b.WriteString(fmt.Sprintf("import %s;\n", svcImplImport))
	b.WriteString(fmt.Sprintf("import %s;\n", entityFQN))
	b.WriteString(fmt.Sprintf("import %s.mapper.%sMapper;\n", opts.BasePackage, className))
	b.WriteString(fmt.Sprintf("import %s.service.%sService;\n", opts.BasePackage, className))
	b.WriteString("import org.springframework.stereotype.Service;\n\n")
	writeJavadoc(&b, className+" Service implementation", opts.Author)
	b.WriteString("@Service\n")
	b.WriteString(fmt.Sprintf("public class %sServiceImpl extends ServiceImpl<%sMapper, %s> implements %sService {\n}\n", className, className, className, className))
	return b.String()
}

func renderMPKotlinMapper(className, entityFQN string, opts GenerateOptions) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.mapper\n\n", opts.BasePackage))
	b.WriteString("import com.baomidou.mybatisplus.core.mapper.BaseMapper\n")
	b.WriteString(fmt.Sprintf("import %s\n", entityFQN))
	b.WriteString("import org.apache.ibatis.annotations.Mapper\n\n")
	writeJavadoc(&b, className+" Mapper interface", opts.Author)
	b.WriteString("@Mapper\n")
	b.WriteString(fmt.Sprintf("interface %sMapper : BaseMapper<%s>\n", className, className))
	return b.String()
}

func renderMPKotlinService(className, entityFQN string, opts GenerateOptions) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.service\n\n", opts.BasePackage))
	b.WriteString("import com.baomidou.mybatisplus.extension.service.IService\n")
	b.WriteString(fmt.Sprintf("import %s\n\n", entityFQN))
	writeJavadoc(&b, className+" Service interface", opts.Author)
	b.WriteString(fmt.Sprintf("interface %sService : IService<%s>\n", className, className))
	return b.String()
}

func renderMPKotlinServiceImpl(className, entityFQN string, opts GenerateOptions) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.service.impl\n\n", opts.BasePackage))
	b.WriteString("import com.baomidou.mybatisplus.extension.service.impl.ServiceImpl\n")
	b.WriteString(fmt.Sprintf("import %s\n", entityFQN))
	b.WriteString(fmt.Sprintf("import %s.mapper.%sMapper\n", opts.BasePackage, className))
	b.WriteString(fmt.Sprintf("import %s.service.%sService\n", opts.BasePackage, className))
	b.WriteString("import org.springframework.stereotype.Service\n\n")
	writeJavadoc(&b, className+" Service implementation", opts.Author)
	b.WriteString("@Service\n")
	b.WriteString(fmt.Sprintf("open class %sServiceImpl : ServiceImpl<%sMapper, %s>(), %sService\n", className, className, className, className))
	return b.String()
}

func renderMPMapperXML(table TableMeta, className, entityFQN string, opts GenerateOptions) string {
	var b strings.Builder
	writeXMLHeader(&b, opts.BasePackage+".mapper."+className+"Mapper")
	writeBaseResultMapAndCols(&b, table, entityFQN)
	b.WriteString("</mapper>\n")
	return b.String()
}

func renderClassicJavaMapper(table TableMeta, className, entityFQN string, opts GenerateOptions) string {
	pk := primaryKeyColumn(table)
	imports := map[string]bool{
		entityFQN:                              true,
		"org.apache.ibatis.annotations.Mapper": true,
		"org.apache.ibatis.annotations.Param":  true,
	}
	if pk.JavaImport != "" {
		imports[pk.JavaImport] = true
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.mapper;\n\n", opts.BasePackage))
	writeSortedJavaImports(&b, imports)
	b.WriteString("\n")
	writeJavadoc(&b, className+" classic MyBatis Mapper", opts.Author)
	b.WriteString("@Mapper\n")
	b.WriteString(fmt.Sprintf("public interface %sMapper {\n", className))
	b.WriteString(fmt.Sprintf("    %s selectByPrimaryKey(@Param(%s) %s %s);\n\n", className, quoteJavaString(pk.PropertyName), pk.JavaType, pk.PropertyName))
	b.WriteString(fmt.Sprintf("    int insert(%s record);\n\n", className))
	b.WriteString(fmt.Sprintf("    int insertSelective(%s record);\n\n", className))
	b.WriteString(fmt.Sprintf("    int updateByPrimaryKeySelective(%s record);\n\n", className))
	b.WriteString(fmt.Sprintf("    int deleteByPrimaryKey(@Param(%s) %s %s);\n", quoteJavaString(pk.PropertyName), pk.JavaType, pk.PropertyName))
	b.WriteString("}\n")
	return b.String()
}

func renderClassicMapperXML(table TableMeta, className, entityFQN string, opts GenerateOptions) string {
	pk := primaryKeyColumn(table)
	var b strings.Builder
	writeXMLHeader(&b, opts.BasePackage+".mapper."+className+"Mapper")
	writeBaseResultMapAndCols(&b, table, entityFQN)

	escapedEntity := escapeXMLAttr(entityFQN)
	escapedTable := escapeXMLText(table.Name)
	escapedPK := escapeXMLText(pk.Name)
	// selectByPrimaryKey
	b.WriteString(fmt.Sprintf("\n    <select id=\"selectByPrimaryKey\" resultMap=\"BaseResultMap\">\n        SELECT <include refid=\"Base_Column_List\"/>\n        FROM %s\n        WHERE %s = #{%s, jdbcType=%s}\n    </select>\n",
		escapedTable, escapedPK, pk.PropertyName, escapeXMLText(pk.JdbcType)))

	// insert
	cols := make([]string, 0, len(table.Columns))
	vals := make([]string, 0, len(table.Columns))
	for _, c := range table.Columns {
		cols = append(cols, escapeXMLText(c.Name))
		vals = append(vals, fmt.Sprintf("#{%s, jdbcType=%s}", c.PropertyName, escapeXMLText(c.JdbcType)))
	}
	b.WriteString(fmt.Sprintf("\n    <insert id=\"insert\" parameterType=\"%s\">\n        INSERT INTO %s (%s)\n        VALUES (%s)\n    </insert>\n",
		escapedEntity, escapedTable, strings.Join(cols, ", "), strings.Join(vals, ", ")))

	// insertSelective
	b.WriteString(fmt.Sprintf("\n    <insert id=\"insertSelective\" parameterType=\"%s\">\n        INSERT INTO %s\n        <trim prefix=\"(\" suffix=\")\" suffixOverrides=\",\">\n", escapedEntity, escapedTable))
	for _, c := range table.Columns {
		b.WriteString(fmt.Sprintf("            <if test=\"%s != null\">%s,</if>\n", escapeXMLAttr(c.PropertyName), escapeXMLText(c.Name)))
	}
	b.WriteString("        </trim>\n        <trim prefix=\"VALUES (\" suffix=\")\" suffixOverrides=\",\">\n")
	for _, c := range table.Columns {
		b.WriteString(fmt.Sprintf("            <if test=\"%s != null\">#{%s, jdbcType=%s},</if>\n", escapeXMLAttr(c.PropertyName), c.PropertyName, escapeXMLText(c.JdbcType)))
	}
	b.WriteString("        </trim>\n    </insert>\n")

	// updateByPrimaryKeySelective
	b.WriteString(fmt.Sprintf("\n    <update id=\"updateByPrimaryKeySelective\" parameterType=\"%s\">\n        UPDATE %s\n        <set>\n", escapedEntity, escapedTable))
	for _, c := range table.Columns {
		if c.Name == pk.Name {
			continue
		}
		b.WriteString(fmt.Sprintf("            <if test=\"%s != null\">%s = #{%s, jdbcType=%s},</if>\n", escapeXMLAttr(c.PropertyName), escapeXMLText(c.Name), c.PropertyName, escapeXMLText(c.JdbcType)))
	}
	b.WriteString(fmt.Sprintf("        </set>\n        WHERE %s = #{%s, jdbcType=%s}\n    </update>\n", escapedPK, pk.PropertyName, escapeXMLText(pk.JdbcType)))

	// deleteByPrimaryKey
	b.WriteString(fmt.Sprintf("\n    <delete id=\"deleteByPrimaryKey\">\n        DELETE FROM %s\n        WHERE %s = #{%s, jdbcType=%s}\n    </delete>\n",
		escapedTable, escapedPK, pk.PropertyName, escapeXMLText(pk.JdbcType)))

	b.WriteString("</mapper>\n")
	return b.String()
}

func renderClassicJavaService(table TableMeta, className, entityFQN string, opts GenerateOptions) string {
	pk := primaryKeyColumn(table)
	imports := map[string]bool{entityFQN: true}
	if pk.JavaImport != "" {
		imports[pk.JavaImport] = true
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.service;\n\n", opts.BasePackage))
	writeSortedJavaImports(&b, imports)
	b.WriteString("\n")
	writeJavadoc(&b, className+" Service interface", opts.Author)
	b.WriteString(fmt.Sprintf("public interface %sService {\n", className))
	b.WriteString(fmt.Sprintf("    %s getById(%s %s);\n\n", className, pk.JavaType, pk.PropertyName))
	b.WriteString(fmt.Sprintf("    int create(%s record);\n\n", className))
	b.WriteString(fmt.Sprintf("    int update(%s record);\n\n", className))
	b.WriteString(fmt.Sprintf("    int deleteById(%s %s);\n", pk.JavaType, pk.PropertyName))
	b.WriteString("}\n")
	return b.String()
}

func renderClassicJavaServiceImpl(table TableMeta, className, entityFQN string, opts GenerateOptions) string {
	pk := primaryKeyColumn(table)
	imports := map[string]bool{
		entityFQN: true,
		fmt.Sprintf("%s.mapper.%sMapper", opts.BasePackage, className):   true,
		fmt.Sprintf("%s.service.%sService", opts.BasePackage, className): true,
		"org.springframework.stereotype.Service":                         true,
	}
	if pk.JavaImport != "" {
		imports[pk.JavaImport] = true
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("package %s.service.impl;\n\n", opts.BasePackage))
	writeSortedJavaImports(&b, imports)
	b.WriteString("\n")
	writeJavadoc(&b, className+" Service implementation", opts.Author)
	b.WriteString("@Service\n")
	b.WriteString(fmt.Sprintf("public class %sServiceImpl implements %sService {\n", className, className))
	b.WriteString(fmt.Sprintf("    private final %sMapper mapper;\n\n", className))
	b.WriteString(fmt.Sprintf("    public %sServiceImpl(%sMapper mapper) {\n        this.mapper = mapper;\n    }\n\n", className, className))
	b.WriteString(fmt.Sprintf("    @Override\n    public %s getById(%s %s) {\n        return mapper.selectByPrimaryKey(%s);\n    }\n\n", className, pk.JavaType, pk.PropertyName, pk.PropertyName))
	b.WriteString(fmt.Sprintf("    @Override\n    public int create(%s record) {\n        return mapper.insertSelective(record);\n    }\n\n", className))
	b.WriteString(fmt.Sprintf("    @Override\n    public int update(%s record) {\n        return mapper.updateByPrimaryKeySelective(record);\n    }\n\n", className))
	b.WriteString(fmt.Sprintf("    @Override\n    public int deleteById(%s %s) {\n        return mapper.deleteByPrimaryKey(%s);\n    }\n", pk.JavaType, pk.PropertyName, pk.PropertyName))
	b.WriteString("}\n")
	return b.String()
}

func writeXMLHeader(b *strings.Builder, namespace string) {
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE mapper PUBLIC "-//mybatis.org//DTD Mapper 3.0//EN" "http://mybatis.org/dtd/mybatis-3-mapper.dtd">` + "\n")
	b.WriteString(fmt.Sprintf("<mapper namespace=\"%s\">\n", escapeXMLAttr(namespace)))
}

func writeBaseResultMapAndCols(b *strings.Builder, table TableMeta, entityFQN string) {
	b.WriteString(fmt.Sprintf("    <resultMap id=\"BaseResultMap\" type=\"%s\">\n", escapeXMLAttr(entityFQN)))
	colNames := make([]string, 0, len(table.Columns))
	for _, c := range table.Columns {
		colNames = append(colNames, escapeXMLText(c.Name))
		tag := "result"
		if c.PrimaryKey {
			tag = "id"
		}
		b.WriteString(fmt.Sprintf("        <%s column=\"%s\" property=\"%s\" jdbcType=\"%s\"/>\n",
			tag, escapeXMLAttr(c.Name), escapeXMLAttr(c.PropertyName), escapeXMLAttr(c.JdbcType)))
	}
	b.WriteString("    </resultMap>\n\n")
	b.WriteString("    <sql id=\"Base_Column_List\">\n")
	b.WriteString("        " + strings.Join(colNames, ", ") + "\n")
	b.WriteString("    </sql>\n")
}

func writeSortedJavaImports(b *strings.Builder, imports map[string]bool) {
	keys := make([]string, 0, len(imports))
	for k := range imports {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		b.WriteString("import " + k + ";\n")
	}
}

func writeSortedKotlinImports(b *strings.Builder, imports map[string]bool) {
	keys := make([]string, 0, len(imports))
	for k := range imports {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		b.WriteString("import " + k + "\n")
	}
}

func writeJavadoc(b *strings.Builder, desc, author string) {
	b.WriteString("/**\n")
	if desc != "" {
		b.WriteString(" * " + sanitizeJavadoc(desc) + "\n")
	}
	b.WriteString(" *\n")
	b.WriteString(" * @author " + sanitizeJavadoc(author) + "\n")
	b.WriteString(" */\n")
}

func sanitizeJavadoc(s string) string {
	// Normalize line breaks FIRST so split sequences like "*\r/" cannot reconstitute "*/" after stripping.
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	// Iteratively neutralize both "*/" and "/*" (nested KDoc in Kotlin) until neither remains.
	for strings.Contains(s, "*/") || strings.Contains(s, "/*") {
		s = strings.ReplaceAll(s, "*/", "* /")
		s = strings.ReplaceAll(s, "/*", "/ *")
	}
	return strings.TrimSpace(s)
}

func primaryKeyColumn(table TableMeta) ColumnMeta {
	for _, c := range table.Columns {
		if c.PrimaryKey {
			return c
		}
	}
	return table.Columns[0]
}

func hasPrimaryKey(table TableMeta) bool {
	for _, c := range table.Columns {
		if c.PrimaryKey {
			return true
		}
	}
	return false
}

func hasAutoIncPK(table TableMeta) bool {
	for _, c := range table.Columns {
		if c.PrimaryKey && c.AutoIncrement {
			return true
		}
	}
	return false
}

func mapJavaFieldType(raw string) (javaType, javaImport, kotlinType, jdbcType string) {
	s := strings.TrimSpace(strings.TrimSuffix(raw, "?"))
	switch s {
	case "Long", "long":
		return "Long", "", "Long", "BIGINT"
	case "Integer", "int", "Int":
		return "Integer", "", "Int", "INTEGER"
	case "Short", "short":
		return "Short", "", "Short", "SMALLINT"
	case "Boolean", "boolean":
		return "Boolean", "", "Boolean", "BOOLEAN"
	case "Double", "double":
		return "Double", "", "Double", "DOUBLE"
	case "Float", "float":
		return "Float", "", "Float", "FLOAT"
	case "BigDecimal":
		return "BigDecimal", "java.math.BigDecimal", "BigDecimal", "DECIMAL"
	case "LocalDateTime":
		return "LocalDateTime", "java.time.LocalDateTime", "LocalDateTime", "TIMESTAMP"
	case "LocalDate":
		return "LocalDate", "java.time.LocalDate", "LocalDate", "DATE"
	case "LocalTime":
		return "LocalTime", "java.time.LocalTime", "LocalTime", "TIME"
	case "Date":
		return "Date", "java.util.Date", "Date", "TIMESTAMP"
	case "byte[]", "ByteArray":
		return "byte[]", "", "ByteArray", "BLOB"
	default:
		return "String", "", "String", "VARCHAR"
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func upperFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}
