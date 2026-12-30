package generator

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

func TestFromDatabaseTableSchemaAndSkipService(t *testing.T) {
	tbl := &pluginapi.DatabaseTableSchema{
		Schema:        "public",
		Name:          "t_order",
		Kind:          pluginapi.DatabaseTableKindTable,
		Comment:       "Customer orders",
		DetailsLoaded: true,
		Columns: []pluginapi.DatabaseColumnInfo{
			{Name: "id", DataType: "BIGSERIAL", Nullable: false, PrimaryKey: true, AutoIncrement: true, Comment: "Order ID"},
			{Name: "order_no", DataType: "VARCHAR(64)", Nullable: false, Comment: "Order number"},
			{Name: "total_amount", DataType: "NUMERIC(12,2)", Nullable: false, DefaultExpr: "0.00", HasDefault: true},
			{Name: "paid", DataType: "BOOLEAN", Nullable: false},
			{Name: "created_at", DataType: "TIMESTAMPTZ", Nullable: false},
		},
	}

	meta, err := FromDatabaseTableSchema(tbl, "postgres")
	if err != nil {
		t.Fatalf("FromDatabaseTableSchema: %v", err)
	}
	if meta.Name != "t_order" || meta.Dialect != "postgresql" || meta.Comment != "Customer orders" {
		t.Fatalf("unexpected TableMeta header: %+v", meta)
	}
	if len(meta.Columns) != 5 || len(meta.PrimaryKeys) != 1 || meta.PrimaryKeys[0] != "id" {
		t.Fatalf("unexpected columns/pks: %+v", meta)
	}
	if meta.Columns[0].JavaType != "Long" || !meta.Columns[0].AutoIncrement {
		t.Fatalf("expected id -> Long AUTO, got %+v", meta.Columns[0])
	}
	if meta.Columns[2].JavaType != "BigDecimal" || meta.Columns[2].JavaImport != "java.math.BigDecimal" {
		t.Fatalf("expected total_amount -> BigDecimal, got %+v", meta.Columns[2])
	}
	if meta.Columns[4].JavaType != "LocalDateTime" {
		t.Fatalf("expected created_at -> LocalDateTime, got %+v", meta.Columns[4])
	}

	// SkipService: false -> 5 files
	allFiles, err := Generate(meta, GenerateOptions{
		Template:    TemplateMyBatisPlus3,
		BasePackage: "com.acme.shop",
		TablePrefix: "t_",
		UseLombok:   true,
	})
	if err != nil {
		t.Fatalf("Generate (with service): %v", err)
	}
	if len(allFiles) != 5 {
		t.Fatalf("expected 5 files with service, got %d", len(allFiles))
	}

	// SkipService: true -> 3 files (entity, mapper, xml)
	noSvcFiles, err := Generate(meta, GenerateOptions{
		Template:    TemplateMyBatisPlus3,
		BasePackage: "com.acme.shop",
		TablePrefix: "t_",
		UseLombok:   true,
		SkipService: true,
	})
	if err != nil {
		t.Fatalf("Generate (skip service): %v", err)
	}
	if len(noSvcFiles) != 3 {
		t.Fatalf("expected 3 files with SkipService=true, got %d", len(noSvcFiles))
	}
	for _, f := range noSvcFiles {
		if f.Kind == "service" || f.Kind == "service_impl" {
			t.Fatalf("unexpected service file when SkipService=true: %+v", f)
		}
	}

	// Preview node renders column summary cleanly.
	node := BuildDatabaseColumnPreviewNode(tbl, "postgres", false, "en")
	if len(node.Children) != 1 || !strings.Contains(node.Children[0].Text, "total_amount") || !strings.Contains(node.Children[0].Text, "BigDecimal") {
		t.Fatalf("unexpected preview node: %+v", node)
	}
}

func TestCodegenSanitizeJavadocAndXMLEscaping(t *testing.T) {
	// 1. Javadoc / KDoc injection attempts: *\r/, */, /*, **//
	for _, payload := range []string{
		"bad *\r/ comment",
		"nested /* kdoc */ **// attack",
		"line1\r\n*/\r\n/*injected",
	} {
		out := sanitizeJavadoc(payload)
		if strings.Contains(out, "*/") || strings.Contains(out, "/*") || strings.ContainsAny(out, "\r\n") {
			t.Fatalf("sanitizeJavadoc(%q) = %q still contains dangerous sequence", payload, out)
		}
	}

	// 2. XML injection in table & column names must still produce well-formed XML across templates.
	evilTable := TableMeta{
		Name:    "t_user_a<b&c>d",
		Comment: "table *\r/ /*comment*/",
		Columns: []ColumnMeta{
			{
				Name:         `id</sql><injected/>`,
				PropertyName: "id",
				JavaType:     "Long",
				KotlinType:   "Long",
				JdbcType:     "BIGINT",
				PrimaryKey:   true,
				Comment:      "col *\r/ /*nested*/",
			},
			{
				Name:         `a<b&c>d`,
				PropertyName: "userName",
				JavaType:     "String",
				KotlinType:   "String",
				JdbcType:     "VARCHAR",
			},
		},
		PrimaryKeys: []string{`id</sql><injected/>`},
	}

	// Use explicit EntityName since table name has XML metacharacters.
	evilTable.EntityName = "EvilUser"

	for _, tpl := range []string{TemplateMyBatisPlus3, TemplateDefaultAll, TemplateMyBatisPlus3Kotlin} {
		files, err := Generate(evilTable, GenerateOptions{
			Template:    tpl,
			BasePackage: "com.acme.safe",
			Author:      "evil *\r/ /*author*/",
		})
		if err != nil {
			t.Fatalf("Generate(%s): %v", tpl, err)
		}
		for _, f := range files {
			if f.Kind == "xml" {
				if strings.Contains(f.Content, "<injected/>") {
					t.Fatalf("XML injection succeeded in %s:\n%s", tpl, f.Content)
				}
				// Verify strict well-formed XML via encoding/xml decoder.
				dec := xml.NewDecoder(strings.NewReader(f.Content))
				for {
					_, derr := dec.Token()
					if derr == io.EOF {
						break
					}
					if derr != nil {
						t.Fatalf("generated XML for %s is not well-formed: %v\n%s", tpl, derr, f.Content)
					}
				}
			}
			if f.Kind == "entity" {
				// Ensure comment blocks are never broken by *\r/ or nested /*.
				if strings.Contains(f.Content, "/*comment") || strings.Contains(f.Content, "/*nested") || strings.Contains(f.Content, "/*author") {
					t.Fatalf("unescaped KDoc/Javadoc token in %s:\n%s", tpl, f.Content)
				}
			}
		}
	}
}

func TestCodegenDeduplicatesCollidingColumnPropertyNamesAndRejectsReservedPackages(t *testing.T) {
	tbl := &pluginapi.DatabaseTableSchema{
		Schema:        "public",
		Name:          "t_profile",
		Kind:          pluginapi.DatabaseTableKindTable,
		DetailsLoaded: true,
		Columns: []pluginapi.DatabaseColumnInfo{
			{Name: "id", DataType: "BIGINT", PrimaryKey: true},
			{Name: "user_name", DataType: "VARCHAR(64)"},
			{Name: "user-name", DataType: "VARCHAR(64)"},
			{Name: "user name", DataType: "VARCHAR(64)"},
		},
	}
	meta, err := FromDatabaseTableSchema(tbl, "postgres")
	if err != nil {
		t.Fatalf("FromDatabaseTableSchema: %v", err)
	}
	files, err := Generate(meta, GenerateOptions{
		Template:    TemplateMyBatisPlus3,
		BasePackage: "com.acme.profile",
		TablePrefix: "t_",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var entity string
	for _, f := range files {
		if f.Kind == "entity" {
			entity = f.Content
		}
	}
	for _, want := range []string{"private String userName;", "private String userName2;", "private String userName3;"} {
		if !strings.Contains(entity, want) {
			t.Fatalf("expected deduplicated field %q in entity:\n%s", want, entity)
		}
	}

	// Reserved Java/Kotlin keywords in package segments must be rejected.
	for _, badPkg := range []string{"com.class.default", "com.example.package", "com.example.fun", "com.example.object", "import.acme"} {
		if err := ValidatePackageName(badPkg); err == nil {
			t.Fatalf("expected ValidatePackageName(%q) to fail", badPkg)
		}
	}
	if err := ValidatePackageName("com.acme.user_service"); err != nil {
		t.Fatalf("expected valid package name to succeed: %v", err)
	}
}
