package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestEngineHelpers(t *testing.T) {
	if !EnginePostgres.Valid() || !EngineMySQL.Valid() || !EngineSQLite.Valid() || !EngineRedis.Valid() {
		t.Fatal("expected built-in engines to be valid")
	}
	if Engine("oracle").Valid() {
		t.Fatal("unexpected validity for unknown engine")
	}
	if !EnginePostgres.IsSQL() || !EngineMySQL.IsSQL() || !EngineSQLite.IsSQL() || EngineRedis.IsSQL() {
		t.Fatal("IsSQL mismatch")
	}
	if EnginePostgres.DefaultPort() != 5432 || EngineMySQL.DefaultPort() != 3306 || EngineSQLite.DefaultPort() != 0 || EngineRedis.DefaultPort() != 6379 {
		t.Fatal("DefaultPort mismatch")
	}
	if got := EnginePostgres.QuoteIdent(`my"col`); got != `"my""col"` {
		t.Fatalf("postgres QuoteIdent = %s", got)
	}
	if got := EngineMySQL.QuoteIdent("my`col"); got != "`my``col`" {
		t.Fatalf("mysql QuoteIdent = %s", got)
	}
	if got := EnginePostgres.QuoteTable("public", "users"); got != `"public"."users"` {
		t.Fatalf("postgres QuoteTable = %s", got)
	}
	if got := EngineMySQL.QuoteTable("app", "users"); got != "`app`.`users`" {
		t.Fatalf("mysql QuoteTable = %s", got)
	}
	if EnginePostgres.Placeholder(3) != "$3" || EngineMySQL.Placeholder(3) != "?" || EngineSQLite.Placeholder(3) != "?" {
		t.Fatal("Placeholder mismatch")
	}
	if err := ValidateIdent("users\x00evil"); err == nil {
		t.Fatal("expected ValidateIdent to reject NUL byte")
	}
	if _, err := EnginePostgres.SafeQuoteIdent("col\x00x"); err == nil {
		t.Fatal("expected SafeQuoteIdent to reject NUL byte")
	}
	if _, err := EnginePostgres.SafeQuoteTable("pub\x00lic", "users"); err == nil {
		t.Fatal("expected SafeQuoteTable to reject NUL byte in schema")
	}
	if _, err := EngineMySQL.SafeQuoteTable("app", "usr\x00tbl"); err == nil {
		t.Fatal("expected SafeQuoteTable to reject NUL byte in table")
	}
}

func TestDataSourceConfigValidationAndDefaults(t *testing.T) {
	cfg := DataSourceConfig{
		ID:       "pg-local",
		Name:     "Local PG",
		Engine:   EnginePostgres,
		Database: "appdb",
		Username: "postgres",
	}
	cfg.ApplyDefaults()
	if cfg.Port != 5432 || cfg.Host != "127.0.0.1" || cfg.Scope != ScopeProject || cfg.TxMode != TxModeAuto || cfg.DefaultPageSize != DefaultPageSize || cfg.QueryTimeoutSec != DefaultTimeout || cfg.SSL.Mode != SSLModeDisable {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid config, got: %v", err)
	}

	invalidCases := []DataSourceConfig{
		{Name: "No ID", Engine: EnginePostgres},
		{ID: ".", Name: "Dot ID", Engine: EnginePostgres},
		{ID: "..", Name: "DotDot ID", Engine: EnginePostgres},
		{ID: "bad/id", Name: "Slash ID", Engine: EnginePostgres},
		{ID: `bad\id`, Name: "Backslash ID", Engine: EnginePostgres},
		{ID: "bad:id", Name: "Colon ID", Engine: EnginePostgres},
		{ID: "bad id", Name: "Space ID", Engine: EnginePostgres},
		{ID: "../escape", Name: "Traversal ID", Engine: EnginePostgres},
		{ID: "no-name", Engine: EnginePostgres},
		{ID: "bad-eng", Name: "Bad", Engine: "unknown"},
		{ID: "bad-scope", Name: "Bad", Engine: EnginePostgres, Scope: "workspace"},
		{ID: "bad-color", Name: "Bad", Engine: EnginePostgres, ColorTag: "blue"},
		{ID: "bad-tx", Name: "Bad", Engine: EnginePostgres, TxMode: "lazy"},
		{ID: "bad-sqlite", Name: "Bad", Engine: EngineSQLite},
		{ID: "bad-port", Name: "Bad", Engine: EnginePostgres, Port: 70000},
		{ID: "bad-ssl", Name: "Bad", Engine: EnginePostgres, SSL: SSLConfig{Mode: "strict"}},
		{ID: "bad-ssh-ide", Name: "Bad", Engine: EnginePostgres, SSH: SSHConfig{Enabled: true, Mode: SSHModeIDEProfile}},
		{ID: "bad-ssh-standalone", Name: "Bad", Engine: EnginePostgres, SSH: SSHConfig{Enabled: true, Mode: SSHModeStandalone}},
	}
	for _, tc := range invalidCases {
		if err := tc.Validate(); err == nil {
			t.Errorf("expected validation error for %+v", tc)
		}
	}
}

func TestNoSecretsSerializedOnConfigOrCredentials(t *testing.T) {
	// Ensure DataSourceConfig and nested structs have no password/passphrase fields.
	checkStruct := func(tp reflect.Type) {
		for i := 0; i < tp.NumField(); i++ {
			name := strings.ToLower(tp.Field(i).Name)
			if name == "savepassword" {
				continue
			}
			for _, banned := range []string{"password", "passphrase", "secret", "token"} {
				if strings.Contains(name, banned) {
					t.Fatalf("struct %s must not contain secret field %q", tp.Name(), tp.Field(i).Name)
				}
			}
		}
	}
	checkStruct(reflect.TypeOf(DataSourceConfig{}))
	checkStruct(reflect.TypeOf(SSLConfig{}))
	checkStruct(reflect.TypeOf(SSHConfig{}))

	// Ensure Credentials never serializes to JSON or YAML.
	creds := Credentials{
		Password:      "super-secret-pw",
		SSHPassword:   "ssh-secret-pw",
		SSHPassphrase: "ssh-key-passphrase",
	}
	jBytes, err := json.Marshal(creds)
	if err != nil {
		t.Fatalf("json marshal credentials: %v", err)
	}
	if string(jBytes) != "{}" {
		t.Fatalf("credentials serialized to json: %s", string(jBytes))
	}
	yBytes, err := yaml.Marshal(creds)
	if err != nil {
		t.Fatalf("yaml marshal credentials: %v", err)
	}
	if strings.Contains(string(yBytes), "secret") || strings.Contains(string(yBytes), "passphrase") {
		t.Fatalf("credentials leaked into yaml: %s", string(yBytes))
	}
}

func TestSchemaCatalogFindTable(t *testing.T) {
	cat := &SchemaCatalog{
		DataSourceID: "ds1",
		Engine:       EnginePostgres,
		Schemas: []SchemaInfo{
			{Name: "audit", IsDefault: false, Tables: []TableInfo{{Schema: "audit", Name: "users", Kind: TableKindTable}}},
			{Name: "public", IsDefault: true, Tables: []TableInfo{{Schema: "public", Name: "users", Kind: TableKindTable}, {Schema: "public", Name: "Orders", Kind: TableKindTable}}},
		},
	}

	tbl, sc := cat.FindTable("", "users")
	if tbl == nil || sc != "public" {
		t.Fatalf("expected default schema public.users, got %v / %q", tbl, sc)
	}
	tbl, sc = cat.FindTable("audit", "USERS")
	if tbl == nil || sc != "audit" {
		t.Fatalf("expected audit.users, got %v / %q", tbl, sc)
	}
	tbl, sc = cat.FindTable("", "orders")
	if tbl == nil || tbl.Name != "Orders" || sc != "public" {
		t.Fatalf("expected case-insensitive Orders, got %v / %q", tbl, sc)
	}
}
