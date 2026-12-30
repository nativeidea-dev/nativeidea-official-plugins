package generator

import (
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
