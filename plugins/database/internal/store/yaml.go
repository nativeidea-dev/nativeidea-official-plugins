package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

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
func ExportYAML(configs []model.DataSourceConfig) ([]byte, error) {
	cleaned := make([]model.DataSourceConfig, 0, len(configs))
	for _, cfg := range configs {
		cfg.ApplyDefaults()
		if err := cfg.Validate(); err != nil {
			return nil, fmt.Errorf("export data source %q: %w", cfg.ID, err)
		}
		// Never export local credential-saving preference flags as secrets.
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

// ExportYAMLFile atomically writes credential-free data source definitions to path.
func ExportYAMLFile(path string, configs []model.DataSourceConfig) error {
	raw, err := ExportYAML(configs)
	if err != nil {
		return err
	}
	return atomicWriteFile(path, raw)
}

// ImportYAML parses credential-free .nativeidea/datasources.yaml content.
// Any secret-like fields present in the YAML are explicitly stripped and reported in warnings.
// When projectRoot is non-empty, relative SQLite paths are validated not to escape projectRoot.
func ImportYAML(data []byte, projectRoot string) ([]model.DataSourceConfig, []string, error) {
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

// ImportYAMLFile reads and validates a .nativeidea/datasources.yaml file.
func ImportYAMLFile(path, projectRoot string) ([]model.DataSourceConfig, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read yaml file: %w", err)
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
		if fp == ":memory:" {
			return nil
		}
		if strings.HasPrefix(strings.ToLower(fp), "file:") {
			return errors.New("sqlite URI syntax is not allowed in portable YAML; use a plain file path")
		}
		if !filepath.IsAbs(fp) {
			clean := filepath.Clean(fp)
			if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
				return fmt.Errorf("relative sqlite path %q escapes project directory", fp)
			}
			if strings.TrimSpace(projectRoot) != "" {
				absRoot, err := filepath.Abs(projectRoot)
				if err != nil {
					return fmt.Errorf("resolve project root: %w", err)
				}
				joined := filepath.Clean(filepath.Join(absRoot, clean))
				rel, err := filepath.Rel(absRoot, joined)
				if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					return fmt.Errorf("sqlite path %q escapes project root", fp)
				}
			}
			cfg.FilePath = clean
		}
	}
	for _, p := range []string{cfg.SSL.CAPath, cfg.SSL.CertPath, cfg.SSL.KeyPath, cfg.SSH.KeyPath, cfg.SSH.KnownHostsPath} {
		if p == "" {
			continue
		}
		if strings.Contains(p, ".."+string(filepath.Separator)) || strings.Contains(p, "../") || p == ".." {
			return fmt.Errorf("path %q must not contain parent traversal segments", p)
		}
	}
	return nil
}
