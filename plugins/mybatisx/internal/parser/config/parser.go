package config

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

// ParseMyBatisConfigXML parses a mybatis-config.xml file and extracts <typeAlias>,
// <typeAliases>/<package>, and mapUnderscoreToCamelCase settings.
func ParseMyBatisConfigXML(text string) (model.ProjectConfig, bool) {
	cfg := model.NewProjectConfig()
	dec := xml.NewDecoder(strings.NewReader(text))
	dec.Strict = false
	isConfig := false
	var stack []string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			parent := ""
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, name)
			attrs := make(map[string]string, len(t.Attr))
			for _, a := range t.Attr {
				attrs[strings.ToLower(a.Name.Local)] = strings.TrimSpace(a.Value)
			}
			switch name {
			case "configuration":
				isConfig = true
			case "typealias":
				if isConfig && parent == "typealiases" {
					alias := strings.ToLower(attrs["alias"])
					typ := attrs["type"]
					if alias != "" && typ != "" {
						cfg.ExplicitAliases[alias] = typ
					}
				}
			case "package":
				// Strictly distinguish <typeAliases><package .../> from <mappers><package .../>.
				if isConfig && parent == "typealiases" {
					if pkg := attrs["name"]; pkg != "" {
						cfg.TypeAliasesPackages = appendUnique(cfg.TypeAliasesPackages, pkg)
					}
				}
			case "setting":
				if isConfig && strings.EqualFold(attrs["name"], "mapUnderscoreToCamelCase") {
					if strings.EqualFold(attrs["value"], "true") {
						cfg.MapUnderscoreToCamelCase = true
					}
				}
			}
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	return cfg, isConfig
}

// ParseApplicationYAML parses Spring Boot application.yml / application.yaml (including
// multi-document YAML) for mybatis.* and mybatis-plus.* settings.
func ParseApplicationYAML(text string) model.ProjectConfig {
	cfg := model.NewProjectConfig()
	dec := yaml.NewDecoder(bytes.NewReader([]byte(text)))
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			// Fault-tolerant: continue scanning or stop cleanly without panicking.
			break
		}
		if doc == nil {
			continue
		}
		flat := make(map[string]any)
		flattenYAML("", doc, flat)
		applyFlatConfig(flat, &cfg)
	}
	return cfg
}

// ParseApplicationProperties parses Spring Boot application.properties for mybatis.*
// and mybatis-plus.* settings.
func ParseApplicationProperties(text string) model.ProjectConfig {
	cfg := model.NewProjectConfig()
	flat := make(map[string]any)
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		sep := strings.IndexAny(line, "=:")
		if sep <= 0 {
			continue
		}
		key := normalizePropKey(strings.TrimSpace(line[:sep]))
		val := strings.TrimSpace(line[sep+1:])
		flat[key] = val
	}
	applyFlatConfig(flat, &cfg)
	return cfg
}

// Merge combines src into dst without duplicating list entries.
func Merge(dst *model.ProjectConfig, src model.ProjectConfig) {
	if dst.ExplicitAliases == nil {
		dst.ExplicitAliases = make(map[string]string)
	}
	for _, loc := range src.MapperLocations {
		dst.MapperLocations = appendUnique(dst.MapperLocations, loc)
	}
	for _, pkg := range src.TypeAliasesPackages {
		dst.TypeAliasesPackages = appendUnique(dst.TypeAliasesPackages, pkg)
	}
	for k, v := range src.ExplicitAliases {
		dst.ExplicitAliases[k] = v
	}
	if src.TablePrefix != "" && dst.TablePrefix == "" {
		dst.TablePrefix = src.TablePrefix
	}
	if src.MapUnderscoreToCamelCase {
		dst.MapUnderscoreToCamelCase = true
	}
}

func flattenYAML(prefix string, m map[string]any, out map[string]any) {
	for rawKey, val := range m {
		key := normalizePropKey(rawKey)
		full := key
		if prefix != "" {
			full = prefix + "." + key
		}
		switch typed := val.(type) {
		case map[string]any:
			flattenYAML(full, typed, out)
		case map[any]any:
			conv := make(map[string]any, len(typed))
			for k, v := range typed {
				if ks, ok := k.(string); ok {
					conv[ks] = v
				}
			}
			flattenYAML(full, conv, out)
		default:
			out[full] = val
		}
	}
}

func applyFlatConfig(flat map[string]any, cfg *model.ProjectConfig) {
	for k, v := range flat {
		switch k {
		case "mybatis.mapperlocations", "mybatisplus.mapperlocations":
			for _, item := range splitConfigValues(v) {
				cfg.MapperLocations = appendUnique(cfg.MapperLocations, item)
			}
		case "mybatis.typealiasespackage", "mybatisplus.typealiasespackage":
			for _, item := range splitConfigValues(v) {
				cfg.TypeAliasesPackages = appendUnique(cfg.TypeAliasesPackages, item)
			}
		case "mybatisplus.globalconfig.dbconfig.tableprefix":
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				cfg.TablePrefix = strings.TrimSpace(s)
			}
		case "mybatis.configuration.mapunderscoretocamelcase",
			"mybatisplus.configuration.mapunderscoretocamelcase":
			switch b := v.(type) {
			case bool:
				if b {
					cfg.MapUnderscoreToCamelCase = true
				}
			case string:
				if strings.EqualFold(strings.TrimSpace(b), "true") {
					cfg.MapUnderscoreToCamelCase = true
				}
			}
		}
	}
}

func splitConfigValues(v any) []string {
	var raw []string
	switch t := v.(type) {
	case string:
		raw = append(raw, t)
	case []any:
		for _, elem := range t {
			if s, ok := elem.(string); ok {
				raw = append(raw, s)
			}
		}
	case []string:
		raw = append(raw, t...)
	}
	var out []string
	for _, entry := range raw {
		for _, part := range strings.FieldsFunc(entry, func(r rune) bool {
			return r == ',' || r == ';'
		}) {
			p := strings.TrimSpace(part)
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// normalizePropKey collapses Spring Boot relaxed binding (camelCase, kebab-case, snake_case).
func normalizePropKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if r == '-' || r == '_' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func appendUnique(slice []string, item string) []string {
	for _, s := range slice {
		if s == item {
			return slice
		}
	}
	return append(slice, item)
}
