package formatter

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
	"go.yaml.in/yaml/v3"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

const maxIndentWidth = 16

// Config controls SQL formatting style.
type Config struct {
	KeywordCase string // "upper", "lower", "preserve"
	IndentWidth int
	UseTabs     bool
	Dialect     string // "mysql", "postgresql", "oracle"
}

// DefaultConfig creates a Config initialized from plugin settings and editor request options.
func DefaultConfig(settings model.Settings, tabSize int, insertSpaces bool) Config {
	indent := clampIndentWidth(tabSize)
	dialect := strings.TrimSpace(settings.SQLDialect)
	if dialect == "" {
		dialect = "mysql"
	}
	return Config{
		KeywordCase: "upper",
		IndentWidth: indent,
		UseTabs:     !insertSpaces && tabSize > 0,
		Dialect:     dialect,
	}
}

func clampIndentWidth(w int) int {
	if w <= 0 {
		return 4
	}
	if w > maxIndentWidth {
		return maxIndentWidth
	}
	return w
}

type rawConfigFile struct {
	KeywordCase      string `json:"keyword_case" yaml:"keyword_case"`
	KeywordCaseCamel string `json:"keywordCase" yaml:"keywordCase"`
	IndentWidth      *int   `json:"indent_width" yaml:"indent_width"`
	IndentWidthCamel *int   `json:"indentWidth" yaml:"indentWidth"`
	TabSize          *int   `json:"tab_size" yaml:"tab_size"`
	UseTabs          *bool  `json:"use_tabs" yaml:"use_tabs"`
	UseTabsCamel     *bool  `json:"useTabs" yaml:"useTabs"`
	Dialect          string `json:"dialect" yaml:"dialect"`
}

// LoadProjectConfig reads and merges project root .sqlformat, .sqlformat.yml, .sqlformat.yaml,
// and .sqlformat.json files via nativeidea.workspace.v1 readFile.
func LoadProjectConfig(client *pluginapi.Client, base Config) Config {
	if client == nil {
		return base
	}
	cfg := base
	for _, name := range []string{".sqlformat", ".sqlformat.yml", ".sqlformat.yaml", ".sqlformat.json"} {
		resp, err := client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
			Path:         name,
			PreferBuffer: true,
			MaxBytes:     64 << 10,
		})
		if err != nil || strings.TrimSpace(resp.Text) == "" {
			continue
		}
		cfg = MergeConfigText(cfg, name, resp.Text)
	}
	return cfg
}

// MergeConfigText parses a .sqlformat / .sqlformat.yml / .sqlformat.json payload and merges non-empty options into base.
func MergeConfigText(base Config, fileName, text string) Config {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return base
	}
	lowerName := strings.ToLower(fileName)
	var raw rawConfigFile
	parsed := false

	if strings.HasSuffix(lowerName, ".json") || strings.HasPrefix(trimmed, "{") {
		if err := json.Unmarshal([]byte(trimmed), &raw); err == nil {
			parsed = true
		}
	}
	if !parsed && (strings.HasSuffix(lowerName, ".yml") || strings.HasSuffix(lowerName, ".yaml") || strings.ContainsRune(trimmed, ':')) {
		if err := yaml.Unmarshal([]byte(trimmed), &raw); err == nil {
			parsed = true
		}
	}
	if !parsed {
		// Fallback simple key=value format for .sqlformat.
		for _, line := range strings.Split(trimmed, "\n") {
			l := strings.TrimSpace(line)
			if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "//") {
				continue
			}
			sep := strings.IndexAny(l, "=:")
			if sep <= 0 {
				continue
			}
			k := strings.ToLower(strings.TrimSpace(l[:sep]))
			v := strings.Trim(strings.TrimSpace(l[sep+1:]), `"'`)
			switch k {
			case "keyword_case", "keywordcase":
				raw.KeywordCase = v
			case "indent_width", "indentwidth", "tab_size", "indent":
				if n, err := strconv.Atoi(v); err == nil {
					raw.IndentWidth = &n
				}
			case "use_tabs", "usetabs":
				if b, err := strconv.ParseBool(v); err == nil {
					raw.UseTabs = &b
				}
			case "dialect":
				raw.Dialect = v
			}
		}
	}

	out := base
	kc := strings.ToLower(strings.TrimSpace(firstStr(raw.KeywordCase, raw.KeywordCaseCamel)))
	if kc == "upper" || kc == "lower" || kc == "preserve" {
		out.KeywordCase = kc
	}
	if raw.IndentWidth != nil && *raw.IndentWidth > 0 && *raw.IndentWidth <= 16 {
		out.IndentWidth = *raw.IndentWidth
	} else if raw.IndentWidthCamel != nil && *raw.IndentWidthCamel > 0 && *raw.IndentWidthCamel <= 16 {
		out.IndentWidth = *raw.IndentWidthCamel
	} else if raw.TabSize != nil && *raw.TabSize > 0 && *raw.TabSize <= 16 {
		out.IndentWidth = *raw.TabSize
	}
	if raw.UseTabs != nil {
		out.UseTabs = *raw.UseTabs
	} else if raw.UseTabsCamel != nil {
		out.UseTabs = *raw.UseTabsCamel
	}
	if d := strings.ToLower(strings.TrimSpace(raw.Dialect)); d != "" {
		out.Dialect = d
	}
	return out
}

func (c Config) indentUnit() string {
	if c.UseTabs {
		return "\t"
	}
	return strings.Repeat(" ", clampIndentWidth(c.IndentWidth))
}

func firstStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
