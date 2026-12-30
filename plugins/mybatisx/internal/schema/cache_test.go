package schema

import (
	"encoding/json"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

type mockDBBroker struct {
	available     bool
	dataSources   []pluginapi.DatabaseDataSourceInfo
	tablesByDS    map[string]pluginapi.ListDatabaseTablesResponse
	detailsByName map[string]*pluginapi.DatabaseTableSchema
	describeCount int
}

func (m *mockDBBroker) InvokeHost(service, method string, payload []byte, _ pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	if service != pluginapi.ServiceDatabase {
		return 0, nil, nil
	}
	switch method {
	case pluginapi.MethodDatabaseListDataSources:
		if !m.available {
			out, _ := json.Marshal(pluginapi.ListDatabaseDataSourcesResponse{Available: false})
			return 0, out, nil
		}
		out, _ := json.Marshal(pluginapi.ListDatabaseDataSourcesResponse{
			Available:   true,
			DataSources: m.dataSources,
		})
		return 0, out, nil
	case pluginapi.MethodDatabaseListTables:
		var req pluginapi.ListDatabaseTablesRequest
		_ = json.Unmarshal(payload, &req)
		resp := m.tablesByDS[req.DataSourceID]
		resp.Available = m.available
		out, _ := json.Marshal(resp)
		return 0, out, nil
	case pluginapi.MethodDatabaseDescribeTable:
		m.describeCount++
		var req pluginapi.DescribeDatabaseTableRequest
		_ = json.Unmarshal(payload, &req)
		tbl := m.detailsByName[req.Table]
		resp := pluginapi.DescribeDatabaseTableResponse{
			Available:    m.available,
			Found:        tbl != nil,
			DataSourceID: req.DataSourceID,
			Table:        tbl,
		}
		if tbl != nil {
			resp.DetailsLoaded = tbl.DetailsLoaded
			resp.Loading = !tbl.DetailsLoaded && req.FetchIfMissing
		}
		out, _ := json.Marshal(resp)
		return 0, out, nil
	}
	return 0, nil, nil
}

func TestCacheLifecycleAndDeduplicatedFetch(t *testing.T) {
	broker := &mockDBBroker{
		available: true,
		dataSources: []pluginapi.DatabaseDataSourceInfo{
			{ID: "ds1", Name: "Primary", Engine: "postgres", IsSQL: true, DefaultSchema: "public", Connected: true, IsActive: true},
		},
		tablesByDS: map[string]pluginapi.ListDatabaseTablesResponse{
			"ds1": {
				DataSourceID:  "ds1",
				Engine:        "postgres",
				DefaultSchema: "public",
				Schemas:       []pluginapi.DatabaseSchemaSummary{{Name: "public", IsDefault: true, TableCount: 1}},
				Tables: []pluginapi.DatabaseTableSummary{
					{Schema: "public", Name: "orders", Kind: pluginapi.DatabaseTableKindTable, DetailsLoaded: false},
				},
			},
		},
		detailsByName: map[string]*pluginapi.DatabaseTableSchema{
			"orders": {Schema: "public", Name: "orders", Kind: pluginapi.DatabaseTableKindTable, DetailsLoaded: false},
		},
	}

	client := pluginapi.NewClient(broker)
	cache := NewCache()

	if !cache.Sync(client) {
		t.Fatal("expected Sync to succeed")
	}
	if !cache.HasLiveSchema() || !cache.HasSchema("PUBLIC") {
		t.Fatal("expected live schema and case-insensitive schema lookup")
	}
	tbl, ok := cache.FindTable("", "ORDERS")
	if !ok || tbl.DetailsLoaded {
		t.Fatalf("unexpected FindTable result: %+v ok=%v", tbl, ok)
	}

	// First RequestDetailsOnce issues 1 RPC; second call in same revision is deduplicated.
	if !cache.RequestDetailsOnce(client, "", "orders") {
		t.Fatal("expected first RequestDetailsOnce to fire")
	}
	if cache.RequestDetailsOnce(client, "public", "orders") {
		t.Fatal("expected duplicate RequestDetailsOnce in same revision to be skipped")
	}
	if broker.describeCount != 1 {
		t.Fatalf("describeCount = %d, want 1", broker.describeCount)
	}

	// Apply loaded details.
	broker.detailsByName["orders"] = &pluginapi.DatabaseTableSchema{
		Schema:        "public",
		Name:          "orders",
		Kind:          pluginapi.DatabaseTableKindTable,
		DetailsLoaded: true,
		Columns:       []pluginapi.DatabaseColumnInfo{{Name: "id", DataType: "BIGINT", PrimaryKey: true}},
	}
	if !cache.FetchTableDetails(client, "ds1", "public", "orders") {
		t.Fatal("expected FetchTableDetails to merge loaded columns")
	}
	tbl, ok = cache.FindTable("public", "orders")
	if !ok || !tbl.DetailsLoaded {
		t.Fatalf("expected DetailsLoaded=true, got %+v", tbl)
	}
	if _, hasCol := tbl.FindColumn("ID"); !hasCol {
		t.Fatal("expected case-insensitive column 'ID' to be found")
	}

	// Clear resets live schema and increments revision.
	revBefore := cache.Revision()
	cache.Clear()
	if cache.HasLiveSchema() || cache.Revision() <= revBefore {
		t.Fatal("expected Clear to empty cache and advance revision")
	}
}
