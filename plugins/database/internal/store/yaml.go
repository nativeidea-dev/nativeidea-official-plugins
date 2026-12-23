package store

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// MaxYAMLImportBytes caps imported .nativeidea/datasources.yaml files at 1 MiB to prevent OOM.
const MaxYAMLImportBytes = 1 << 20

type yamlDataSourcesFile struct {
	Version     int                      `yaml:"version"`
	DataSources []model.DataSourceConfig `yaml:"data_sources"`
}

// forbiddenSecretKeys are stripped from imported YAML documents to enforce credential-free sharing.
var forbiddenSecretKeys = map[string]struct{}{
	"password":       {},
	"passwd":         {},
	"passphrase":     {},
	"secret":         {},
	"token":          {},
	"api_key":        {},
	"apikey":         {},
	"private_key":    {},
	"privatekey":     {},
	"ssh_password":   {},
	"sshpassword":    {},
	"ssh_passphrase": {},
	"sshpassphrase":  {},
	"credentials":    {},
}

// ExportYAML encodes data sources into credential-free .nativeidea/datasources.yaml format.
// Local credential-saving flags (SavePassword) and auto-executing StartupSQL are always stripped.
func ExportYAML(configs []model.DataSourceConfig) ([]byte, error) {
	cleaned := make([]model.DataSourceConfig, 0, len(configs))
	for _, cfg := range configs {
		cfg.ApplyDefaults()
		if err := cfg.Validate(); err != nil {
			return nil, fmt.Errorf("export data source %q: %w", cfg.ID, err)
		}
		cfg.SavePassword = false
		cfg.StartupSQL = ""
		cleaned = append(cleaned, cfg)
	}
	doc := yamlDataSourcesFile{
		Version:     configFormatVersion,
		DataSources: cleaned,
	}
	var buf bytes.Buffer
	buf.WriteString("# NativeIDEA Database data sources (credential-free; passwords are stored in OS Keychain)\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		_ = enc.Close()
		return nil, fmt.Errorf("encode yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("close yaml encoder: %w", err)
	}
	return buf.Bytes(), nil
}

// ExportYAMLFile atomically writes credential-free data source definitions to path
// using standard workspace-shared file permissions (0755/0644).
func ExportYAMLFile(path string, configs []model.DataSourceConfig) error {
	raw, err := ExportYAML(configs)
	if err != nil {
		return err
	}
	return atomicWriteSharedFile(path, raw)
}

// ImportYAML parses credential-free .nativeidea/datasources.yaml content.
// Any secret-like fields present in the YAML are explicitly stripped and reported in warnings.
// All file paths (SQLite, SSL, SSH) are strictly validated against absolute paths, traversal, and symlink escapes.
func ImportYAML(data []byte, projectRoot string) ([]model.DataSourceConfig, []string, error) {
	if len(data) > MaxYAMLImportBytes {
		return nil, nil, fmt.Errorf("yaml document exceeds maximum size of %d bytes", MaxYAMLImportBytes)
	}

	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, nil, fmt.Errorf("parse yaml: %w", err)
	}
	if root.Kind == 0 || len(root.Content) == 0 {
		return nil, nil, nil
	}

	var warnings []string
	stripSecretNodes(&root, "", &warnings)

	var doc yamlDataSourcesFile
	if err := root.Decode(&doc); err != nil {
		return nil, warnings, fmt.Errorf("decode yaml data sources: %w", err)
	}

	seen := make(map[string]struct{}, len(doc.DataSources))
	out := make([]model.DataSourceConfig, 0, len(doc.DataSources))
	for _, cfg := range doc.DataSources {
		cfg.ApplyDefaults()
		if strings.TrimSpace(cfg.StartupSQL) != "" {
			warnings = append(warnings, fmt.Sprintf("stripped startup_sql from imported data source %q for safety", cfg.ID))
			cfg.StartupSQL = ""
		}
		cfg.SavePassword = false
		if err := validateImportedConfig(&cfg, projectRoot); err != nil {
			return nil, warnings, fmt.Errorf("invalid imported data source %q: %w", cfg.ID, err)
		}
		if _, dup := seen[cfg.ID]; dup {
			return nil, warnings, fmt.Errorf("duplicate imported data source id %q", cfg.ID)
		}
		seen[cfg.ID] = struct{}{}
		out = append(out, cfg)
	}
	return out, warnings, nil
}

// ImportYAMLFile reads up to MaxYAMLImportBytes (1 MiB) from path and validates it.
func ImportYAMLFile(path, projectRoot string) ([]model.DataSourceConfig, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("open yaml file: %w", err)
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, MaxYAMLImportBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read yaml file: %w", err)
	}
	if len(raw) > MaxYAMLImportBytes {
		return nil, nil, fmt.Errorf("yaml file %q exceeds maximum allowed size of %d bytes", path, MaxYAMLImportBytes)
	}
	return ImportYAML(raw, projectRoot)
}

func stripSecretNodes(node *yaml.Node, path string, warnings *[]string) {
	if node == nil {
		return
	}
	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			stripSecretNodes(child, path, warnings)
		}
	case yaml.SequenceNode:
		for i, child := range node.Content {
			elemPath := fmt.Sprintf("%s[%d]", path, i)
			stripSecretNodes(child, elemPath, warnings)
		}
	case yaml.MappingNode:
		kept := make([]*yaml.Node, 0, len(node.Content))
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i]
			v := node.Content[i+1]
			keyLower := strings.ToLower(strings.TrimSpace(k.Value))
			fieldPath := k.Value
			if path != "" {
				fieldPath = path + "." + k.Value
			}
			if _, forbidden := forbiddenSecretKeys[keyLower]; forbidden {
				*warnings = append(*warnings, fmt.Sprintf("stripped forbidden secret field %q from YAML import", fieldPath))
				continue
			}
			stripSecretNodes(v, fieldPath, warnings)
			kept = append(kept, k, v)
		}
		node.Content = kept
	}
}

func validateImportedConfig(cfg *model.DataSourceConfig, projectRoot string) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.Engine == model.EngineSQLite {
		fp := strings.TrimSpace(cfg.FilePath)
		if fp != ":memory:" {
			if strings.HasPrefix(strings.ToLower(fp), "file:") {
				return errors.New("sqlite URI syntax is not allowed in portable YAML; use a plain relative file path")
			}
			clean, err := validatePortableRelativePath(fp, projectRoot)
			if err != nil {
				return fmt.Errorf("sqlite file_path %q: %w", fp, err)
			}
			cfg.FilePath = clean
		}
	}

	pathPtrs := []*string{
		&cfg.SSL.CAPath,
		&cfg.SSL.CertPath,
		&cfg.SSL.KeyPath,
		&cfg.SSH.KeyPath,
		&cfg.SSH.KnownHostsPath,
	}
	for _, pp := range pathPtrs {
		p := strings.TrimSpace(*pp)
		if p == "" {
			continue
		}
		clean, err := validatePortableRelativePath(p, projectRoot)
		if err != nil {
			return fmt.Errorf("path %q: %w", p, err)
		}
		*pp = clean
	}
	return nil
}

// validatePortableRelativePath rejects absolute paths (POSIX, Windows drive, UNC),
// cross-platform traversal segments ("..", trailing "/..", backslash escapes),
// and symlink escapes outside projectRoot.
func validatePortableRelativePath(raw, projectRoot string) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", errors.New("must not contain null byte")
	}
	if isAnyAbsPath(raw) {
		return "", errors.New("absolute paths are not allowed in portable YAML")
	}
	// Normalize Windows backslashes so traversal checks work identically on all OSes.
	normalized := strings.ReplaceAll(raw, `\`, `/`)
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", errors.New("must not contain parent traversal segments")
		}
	}
	clean := filepath.Clean(filepath.FromSlash(normalized))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || isAnyAbsPath(clean) {
		return "", errors.New("escapes project directory")
	}

	if strings.TrimSpace(projectRoot) != "" {
		if err := ensureWithinProjectRoot(projectRoot, clean); err != nil {
			return "", err
		}
	}
	return clean, nil
}

func isAnyAbsPath(p string) bool {
	if p == "" {
		return false
	}
	if filepath.IsAbs(p) {
		return true
	}
	// POSIX absolute or UNC path (//server/share or \\server\share) or Windows root-relative (\foo).
	if p[0] == '/' || p[0] == '\\' {
		return true
	}
	// Windows drive-letter path (C:... or c:...).
	if len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' {
		return true
	}
	return false
}

// ensureWithinProjectRoot verifies that joining relPath under projectRoot does not escape
// projectRoot even after resolving symlinks on existing ancestors.
func ensureWithinProjectRoot(projectRoot, relPath string) error {
	absRoot, err := filepath.Abs(projectRoot)
	if err != nil {
		return fmt.Errorf("resolve project root: %w", err)
	}
	resolvedRoot := absRoot
	if evalRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		resolvedRoot = evalRoot
	}

	joined := filepath.Clean(filepath.Join(absRoot, relPath))
	resolvedTarget, err := evalSymlinksWithMissingTail(joined)
	if err != nil {
		return fmt.Errorf("resolve target path: %w", err)
	}

	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil {
		return fmt.Errorf("escapes project root: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return errors.New("symlink or path resolves outside project root")
	}
	return nil
}

// evalSymlinksWithMissingTail resolves symlinks on the deepest existing ancestor of path
// and re-attaches non-existent tail components cleanly. Dangling symlinks are explicitly rejected.
func evalSymlinksWithMissingTail(path string) (string, error) {
	curr := filepath.Clean(path)
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(curr)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		// Detect dangling symlinks (the link itself exists even though its target does not).
		if info, lerr := os.Lstat(curr); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("dangling symlink %q is not allowed", curr)
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return filepath.Clean(path), nil
		}
		tail = append(tail, filepath.Base(curr))
		curr = parent
	}
}
