package store

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

const (
	// DirPerm restricts plugin data directories to the owning user.
	DirPerm os.FileMode = 0o700
	// FilePerm restricts plugin config, history, and cache files to the owning user.
	FilePerm os.FileMode = 0o600

	// DefaultMaxHistoryEntries bounds history.jsonl to prevent unbounded growth.
	DefaultMaxHistoryEntries = 2000

	configFormatVersion = 1
)

// ProjectBinding associates a project workspace hash with selected data sources.
type ProjectBinding struct {
	Version             int               `json:"version"`
	ProjectHash         string            `json:"projectHash"`
	DataSourceIDs       []string          `json:"dataSourceIds,omitempty"`
	DefaultDataSourceID string            `json:"defaultDataSourceId,omitempty"`
	ActiveSchemas       map[string]string `json:"activeSchemas,omitempty"` // dataSourceId -> schema
}

type dataSourcesFile struct {
	Version     int                      `json:"version"`
	DataSources []model.DataSourceConfig `json:"dataSources"`
}

// Store manages user-local data source configs, project bindings, bounded query history, and schema caches.
type Store struct {
	mu                sync.Mutex
	dataDir           string
	cacheDir          string
	maxHistoryEntries int
}

// New creates a Store rooted at dataDir and cacheDir.
func New(dataDir, cacheDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("dataDir is required")
	}
	if strings.TrimSpace(cacheDir) == "" {
		cacheDir = filepath.Join(dataDir, "cache")
	}
	return &Store{
		dataDir:           filepath.Clean(dataDir),
		cacheDir:          filepath.Clean(cacheDir),
		maxHistoryEntries: DefaultMaxHistoryEntries,
	}, nil
}

// SetMaxHistoryEntries configures the upper bound for retained history entries.
func (s *Store) SetMaxHistoryEntries(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > 0 {
		s.maxHistoryEntries = n
	}
}

// DataDir returns the configured data directory path.
func (s *Store) DataDir() string { return s.dataDir }

// CacheDir returns the configured cache directory path.
func (s *Store) CacheDir() string { return s.cacheDir }

// ProjectHash computes a stable, filename-safe hash for a project root path.
func ProjectHash(projectRoot string) string {
	clean := filepath.Clean(strings.TrimSpace(projectRoot))
	sum := sha256.Sum256([]byte(clean))
	return hex.EncodeToString(sum[:16])
}

func (s *Store) dataSourcesPath() string {
	return filepath.Join(s.dataDir, "datasources.json")
}

func (s *Store) projectBindingPath(projectRoot string) string {
	return filepath.Join(s.dataDir, "projects", ProjectHash(projectRoot)+".json")
}

func (s *Store) historyPath() string {
	return filepath.Join(s.dataDir, "history.jsonl")
}

func (s *Store) schemaCachePath(dataSourceID string) string {
	sum := sha256.Sum256([]byte(dataSourceID))
	return filepath.Join(s.cacheDir, "schemas", hex.EncodeToString(sum[:16])+".json")
}

// LoadDataSources reads all saved data source configurations from datasources.json.
func (s *Store) LoadDataSources() ([]model.DataSourceConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadDataSourcesLocked()
}

func (s *Store) loadDataSourcesLocked() ([]model.DataSourceConfig, error) {
	raw, err := os.ReadFile(s.dataSourcesPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read datasources: %w", err)
	}
	var env dataSourcesFile
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("parse datasources: %w", err)
	}
	for i := range env.DataSources {
		env.DataSources[i].ApplyDefaults()
	}
	return env.DataSources, nil
}

// SaveDataSources validates and atomically persists all data source configurations.
func (s *Store) SaveDataSources(configs []model.DataSourceConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveDataSourcesLocked(configs)
}

func (s *Store) saveDataSourcesLocked(configs []model.DataSourceConfig) error {
	seen := make(map[string]struct{}, len(configs))
	cleaned := make([]model.DataSourceConfig, 0, len(configs))
	for _, cfg := range configs {
		cfg.ApplyDefaults()
		if err := cfg.Validate(); err != nil {
			return fmt.Errorf("invalid data source %q: %w", cfg.ID, err)
		}
		if _, dup := seen[cfg.ID]; dup {
			return fmt.Errorf("duplicate data source id %q", cfg.ID)
		}
		seen[cfg.ID] = struct{}{}
		cleaned = append(cleaned, cfg)
	}
	env := dataSourcesFile{
		Version:     configFormatVersion,
		DataSources: cleaned,
	}
	data, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return fmt.Errorf("encode datasources: %w", err)
	}
	data = append(data, '\n')
	return atomicWriteFile(s.dataSourcesPath(), data)
}

// UpsertDataSource inserts or replaces a single data source by ID.
func (s *Store) UpsertDataSource(cfg model.DataSourceConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return err
	}
	list, err := s.loadDataSourcesLocked()
	if err != nil {
		return err
	}
	replaced := false
	for i := range list {
		if list[i].ID == cfg.ID {
			list[i] = cfg
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, cfg)
	}
	return s.saveDataSourcesLocked(list)
}

// DeleteDataSource removes a data source by ID.
func (s *Store) DeleteDataSource(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.loadDataSourcesLocked()
	if err != nil {
		return err
	}
	filtered := make([]model.DataSourceConfig, 0, len(list))
	for _, cfg := range list {
		if cfg.ID != id {
			filtered = append(filtered, cfg)
		}
	}
	return s.saveDataSourcesLocked(filtered)
}

// LoadProjectBinding reads the workspace-specific data source binding for projectRoot.
func (s *Store) LoadProjectBinding(projectRoot string) (ProjectBinding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	hash := ProjectHash(projectRoot)
	raw, err := os.ReadFile(s.projectBindingPath(projectRoot))
	if errors.Is(err, os.ErrNotExist) {
		return ProjectBinding{
			Version:       configFormatVersion,
			ProjectHash:   hash,
			ActiveSchemas: map[string]string{},
		}, nil
	}
	if err != nil {
		return ProjectBinding{}, fmt.Errorf("read project binding: %w", err)
	}
	var pb ProjectBinding
	if err := json.Unmarshal(raw, &pb); err != nil {
		return ProjectBinding{}, fmt.Errorf("parse project binding: %w", err)
	}
	if pb.ProjectHash == "" {
		pb.ProjectHash = hash
	}
	if pb.ActiveSchemas == nil {
		pb.ActiveSchemas = map[string]string{}
	}
	return pb, nil
}

// SaveProjectBinding atomically writes the workspace binding for projectRoot.
func (s *Store) SaveProjectBinding(projectRoot string, binding ProjectBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	binding.Version = configFormatVersion
	binding.ProjectHash = ProjectHash(projectRoot)
	data, err := json.MarshalIndent(binding, "", "  ")
	if err != nil {
		return fmt.Errorf("encode project binding: %w", err)
	}
	data = append(data, '\n')
	return atomicWriteFile(s.projectBindingPath(projectRoot), data)
}

// AppendHistory appends a query history entry to history.jsonl and compacts when exceeding the bound.
func (s *Store) AppendHistory(entry model.HistoryEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	path := s.historyPath()
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode history entry: %w", err)
	}
	line = append(line, '\n')

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, FilePerm)
	if err != nil {
		return fmt.Errorf("open history file: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("append history: %w", err)
	}
	if err := f.Chmod(FilePerm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod history: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close history: %w", err)
	}

	return s.compactHistoryLocked()
}

func (s *Store) compactHistoryLocked() error {
	entries, err := s.readAllHistoryLocked()
	if err != nil {
		return err
	}
	if len(entries) <= s.maxHistoryEntries {
		return nil
	}
	entries = entries[len(entries)-s.maxHistoryEntries:]
	return s.writeAllHistoryLocked(entries)
}

func (s *Store) readAllHistoryLocked() ([]model.HistoryEntry, error) {
	f, err := os.Open(s.historyPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open history: %w", err)
	}
	defer f.Close()

	var entries []model.HistoryEntry
	scanner := bufio.NewScanner(f)
	// Allow SQL statements up to 4 MiB per history line.
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var e model.HistoryEntry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			// Skip corrupted lines rather than breaking history loading.
			continue
		}
		entries = append(entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan history: %w", err)
	}
	return entries, nil
}

func (s *Store) writeAllHistoryLocked(entries []model.HistoryEntry) error {
	var buf strings.Builder
	for _, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("encode history entry: %w", err)
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	return atomicWriteFile(s.historyPath(), []byte(buf.String()))
}

// LoadHistory returns history entries in reverse chronological order (newest first).
// If dataSourceID is non-empty, only entries for that data source are returned.
// If limit > 0, at most limit entries are returned.
func (s *Store) LoadHistory(dataSourceID string, limit int) ([]model.HistoryEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	all, err := s.readAllHistoryLocked()
	if err != nil {
		return nil, err
	}
	var out []model.HistoryEntry
	for i := len(all) - 1; i >= 0; i-- {
		if dataSourceID != "" && all[i].DataSourceID != dataSourceID {
			continue
		}
		out = append(out, all[i])
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ClearHistory removes all history entries, or only entries matching dataSourceID when non-empty.
func (s *Store) ClearHistory(dataSourceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if dataSourceID == "" {
		err := os.Remove(s.historyPath())
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	all, err := s.readAllHistoryLocked()
	if err != nil {
		return err
	}
	kept := make([]model.HistoryEntry, 0, len(all))
	for _, e := range all {
		if e.DataSourceID != dataSourceID {
			kept = append(kept, e)
		}
	}
	return s.writeAllHistoryLocked(kept)
}

// SaveSchemaCache atomically persists an introspected SchemaCatalog under cacheDir.
func (s *Store) SaveSchemaCache(catalog model.SchemaCatalog) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if strings.TrimSpace(catalog.DataSourceID) == "" {
		return errors.New("schema catalog dataSourceId is required")
	}
	data, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		return fmt.Errorf("encode schema cache: %w", err)
	}
	data = append(data, '\n')
	return atomicWriteFile(s.schemaCachePath(catalog.DataSourceID), data)
}

// LoadSchemaCache loads a cached SchemaCatalog, returning (nil, nil) if not cached.
func (s *Store) LoadSchemaCache(dataSourceID string) (*model.SchemaCatalog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := os.ReadFile(s.schemaCachePath(dataSourceID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read schema cache: %w", err)
	}
	var catalog model.SchemaCatalog
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return nil, fmt.Errorf("parse schema cache: %w", err)
	}
	return &catalog, nil
}

// DeleteSchemaCache removes a cached schema catalog for dataSourceID.
func (s *Store) DeleteSchemaCache(dataSourceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	err := os.Remove(s.schemaCachePath(dataSourceID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, DirPerm); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, DirPerm); err != nil {
		return fmt.Errorf("chmod dir %s: %w", dir, err)
	}
	return nil
}

// atomicWriteFile writes data via a temporary file in the same directory and renames it atomically.
func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(FilePerm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	cleanup = false
	return nil
}
