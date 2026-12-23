package store

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

func TestStoreDataSourcesPermissionsAndAtomicWrite(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")

	st, err := New(dataDir, cacheDir)
	if err != nil {
		t.Fatalf("New store: %v", err)
	}

	ds1 := model.DataSourceConfig{
		ID:       "pg-prod",
		Name:     "Production PG",
		Engine:   model.EnginePostgres,
		Scope:    model.ScopeGlobal,
		ColorTag: model.ColorTagProd,
		Host:     "db.example.internal",
		Port:     5432,
		Database: "prod",
		Username: "readonly_user",
		ReadOnly: true,
		SSL:      model.SSLConfig{Mode: model.SSLModeVerifyFull},
	}
	if err := st.UpsertDataSource(ds1); err != nil {
		t.Fatalf("UpsertDataSource: %v", err)
	}

	ds2 := model.DataSourceConfig{
		ID:       "sqlite-dev",
		Name:     "Local SQLite",
		Engine:   model.EngineSQLite,
		FilePath: filepath.Join(root, "dev.db"),
	}
	if err := st.UpsertDataSource(ds2); err != nil {
		t.Fatalf("UpsertDataSource 2: %v", err)
	}

	// Update existing data source.
	ds1.Name = "Production PG (RO)"
	if err := st.UpsertDataSource(ds1); err != nil {
		t.Fatalf("UpsertDataSource update: %v", err)
	}

	loaded, err := st.LoadDataSources()
	if err != nil {
		t.Fatalf("LoadDataSources: %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("len(loaded) = %d, want 2", len(loaded))
	}
	if loaded[0].Name != "Production PG (RO)" {
		t.Fatalf("updated name = %q", loaded[0].Name)
	}

	// Verify 0700 dir perm & 0600 file perm on POSIX systems.
	if runtime.GOOS != "windows" {
		di, err := os.Stat(dataDir)
		if err != nil {
			t.Fatalf("stat dataDir: %v", err)
		}
		if di.Mode().Perm() != DirPerm {
			t.Fatalf("dataDir perm = %o, want %o", di.Mode().Perm(), DirPerm)
		}
		fi, err := os.Stat(filepath.Join(dataDir, "datasources.json"))
		if err != nil {
			t.Fatalf("stat datasources.json: %v", err)
		}
		if fi.Mode().Perm() != FilePerm {
			t.Fatalf("datasources.json perm = %o, want %o", fi.Mode().Perm(), FilePerm)
		}
	}

	// Verify no leftover temp files.
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("found leftover temp file %q", e.Name())
		}
	}

	if err := st.DeleteDataSource("pg-prod"); err != nil {
		t.Fatalf("DeleteDataSource: %v", err)
	}
	loaded, err = st.LoadDataSources()
	if err != nil || len(loaded) != 1 || loaded[0].ID != "sqlite-dev" {
		t.Fatalf("after delete: len=%d err=%v", len(loaded), err)
	}
}

func TestStoreProjectBindingHistoryAndSchemaCache(t *testing.T) {
	root := t.TempDir()
	st, err := New(filepath.Join(root, "data"), filepath.Join(root, "cache"))
	if err != nil {
		t.Fatalf("New store: %v", err)
	}
	st.SetMaxHistoryEntries(5)

	// Project bindings.
	projRoot := filepath.Join(root, "workspace-a")
	pb := ProjectBinding{
		DataSourceIDs:       []string{"ds1", "ds2"},
		DefaultDataSourceID: "ds1",
		ActiveSchemas:       map[string]string{"ds1": "public"},
	}
	if err := st.SaveProjectBinding(projRoot, pb); err != nil {
		t.Fatalf("SaveProjectBinding: %v", err)
	}
	gotPB, err := st.LoadProjectBinding(projRoot)
	if err != nil {
		t.Fatalf("LoadProjectBinding: %v", err)
	}
	if gotPB.DefaultDataSourceID != "ds1" || gotPB.ActiveSchemas["ds1"] != "public" || gotPB.ProjectHash != ProjectHash(projRoot) {
		t.Fatalf("unexpected project binding: %+v", gotPB)
	}

	// Bounded history.
	for i := 0; i < 8; i++ {
		dsID := "ds1"
		if i%2 == 1 {
			dsID = "ds2"
		}
		if err := st.AppendHistory(model.HistoryEntry{
			Timestamp:    time.Now().Add(time.Duration(i) * time.Second),
			DataSourceID: dsID,
			Schema:       "public",
			SQL:          "SELECT " + string(rune('a'+i)),
			ElapsedMs:    int64(i + 1),
		}); err != nil {
			t.Fatalf("AppendHistory %d: %v", i, err)
		}
	}

	allHist, err := st.LoadHistory("", 0)
	if err != nil {
		t.Fatalf("LoadHistory: %v", err)
	}
	if len(allHist) != 5 {
		t.Fatalf("bounded history len = %d, want 5", len(allHist))
	}
	// Newest entry first: i=7 ('h').
	if allHist[0].SQL != "SELECT h" || allHist[4].SQL != "SELECT d" {
		t.Fatalf("unexpected history ordering: first=%q last=%q", allHist[0].SQL, allHist[4].SQL)
	}

	ds1Hist, err := st.LoadHistory("ds1", 0)
	if err != nil {
		t.Fatalf("LoadHistory ds1: %v", err)
	}
	if len(ds1Hist) != 2 {
		t.Fatalf("ds1 history len = %d, want 2", len(ds1Hist))
	}

	if err := st.ClearHistory("ds1"); err != nil {
		t.Fatalf("ClearHistory ds1: %v", err)
	}
	remaining, err := st.LoadHistory("", 0)
	if err != nil || len(remaining) != 3 {
		t.Fatalf("remaining history len=%d err=%v", len(remaining), err)
	}

	// Schema cache.
	cat := model.SchemaCatalog{
		DataSourceID: "ds1",
		Engine:       model.EnginePostgres,
		Schemas:      []model.SchemaInfo{{Name: "public", IsDefault: true}},
		UpdatedAt:    time.Now().UTC().Truncate(time.Second),
	}
	if err := st.SaveSchemaCache(cat); err != nil {
		t.Fatalf("SaveSchemaCache: %v", err)
	}
	gotCat, err := st.LoadSchemaCache("ds1")
	if err != nil || gotCat == nil || len(gotCat.Schemas) != 1 || gotCat.Schemas[0].Name != "public" {
		t.Fatalf("LoadSchemaCache mismatch: %+v err=%v", gotCat, err)
	}
	if err := st.DeleteSchemaCache("ds1"); err != nil {
		t.Fatalf("DeleteSchemaCache: %v", err)
	}
	gotCat, err = st.LoadSchemaCache("ds1")
	if err != nil || gotCat != nil {
		t.Fatalf("expected nil schema cache after delete, got %+v err=%v", gotCat, err)
	}
}

func TestYAMLImportExportStripsSecretsAndValidatesPaths(t *testing.T) {
	projRoot := t.TempDir()
	configs := []model.DataSourceConfig{
		{
			ID:       "app-pg",
			Name:     "App Postgres",
			Engine:   model.EnginePostgres,
			Host:     "localhost",
			Port:     5432,
			Database: "app",
			Username: "dev",
			ColorTag: model.ColorTagDev,
		},
		{
			ID:       "local-db",
			Name:     "Local SQLite",
			Engine:   model.EngineSQLite,
			FilePath: "data/local.db",
		},
	}

	exported, err := ExportYAML(configs)
	if err != nil {
		t.Fatalf("ExportYAML: %v", err)
	}
	if strings.Contains(strings.ToLower(string(exported)), "password:") {
		t.Fatalf("exported YAML must not contain password fields:\n%s", string(exported))
	}

	imported, warnings, err := ImportYAML(exported, projRoot)
	if err != nil {
		t.Fatalf("ImportYAML clean: %v", err)
	}
	if len(warnings) != 0 || len(imported) != 2 {
		t.Fatalf("expected 2 configs and 0 warnings, got %d / %v", len(imported), warnings)
	}

	// YAML containing secret fields must strip them and emit warnings.
	dirtyYAML := `
version: 1
data_sources:
  - id: pg-dirty
    name: Dirty PG
    engine: postgres
    host: db.internal
    port: 5432
    username: alice
    password: leaked-password
    token: leaked-token
    ssh:
      enabled: true
      mode: standalone
      host: bastion.internal
      user: alice
      passphrase: leaked-ssh-passphrase
      ssh_password: leaked-ssh-password
`
	cleanConfigs, warnList, err := ImportYAML([]byte(dirtyYAML), projRoot)
	if err != nil {
		t.Fatalf("ImportYAML dirty: %v", err)
	}
	if len(cleanConfigs) != 1 || cleanConfigs[0].ID != "pg-dirty" {
		t.Fatalf("unexpected imported configs: %+v", cleanConfigs)
	}
	if len(warnList) != 4 {
		t.Fatalf("expected 4 secret-stripped warnings, got %d: %v", len(warnList), warnList)
	}

	// Reject path traversal escaping projectRoot.
	traversalYAML := `
version: 1
data_sources:
  - id: evil-sqlite
    name: Evil
    engine: sqlite
    file_path: "../../etc/passwd"
`
	if _, _, err := ImportYAML([]byte(traversalYAML), projRoot); err == nil {
		t.Fatal("expected path traversal rejection for relative sqlite path")
	}

	// Reject SQLite URI injection in portable YAML.
	uriYAML := `
version: 1
data_sources:
  - id: uri-sqlite
    name: URI
    engine: sqlite
    file_path: "file:app.db?_pragma=journal_mode(WAL)"
`
	if _, _, err := ImportYAML([]byte(uriYAML), projRoot); err == nil {
		t.Fatal("expected sqlite URI rejection in portable YAML")
	}
}
