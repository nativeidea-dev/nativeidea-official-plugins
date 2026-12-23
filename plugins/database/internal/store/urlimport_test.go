package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

func TestParseConnectionURLMatrix(t *testing.T) {
	tests := []struct {
		name         string
		input        string
		wantEngine   model.Engine
		wantHost     string
		wantPort     int
		wantDB       string
		wantFilePath string
		wantUser     string
		wantPass     string
		wantSSLMode  string
		wantReadOnly bool
	}{
		{
			name:        "postgres standard url",
			input:       "postgres://alice:s3cr3t@db.example.com:5433/orders?sslmode=verify-full",
			wantEngine:  model.EnginePostgres,
			wantHost:    "db.example.com",
			wantPort:    5433,
			wantDB:      "orders",
			wantUser:    "alice",
			wantPass:    "s3cr3t",
			wantSSLMode: model.SSLModeVerifyFull,
		},
		{
			name:        "postgresql jdbc with query auth",
			input:       "jdbc:postgresql://pg.internal:5432/analytics?user=bi_user&password=pw123&sslmode=require",
			wantEngine:  model.EnginePostgres,
			wantHost:    "pg.internal",
			wantPort:    5432,
			wantDB:      "analytics",
			wantUser:    "bi_user",
			wantPass:    "pw123",
			wantSSLMode: model.SSLModeRequire,
		},
		{
			name:        "mysql url default port",
			input:       "mysql://root:my%21pass@127.0.0.1/shop?tls=skip-verify",
			wantEngine:  model.EngineMySQL,
			wantHost:    "127.0.0.1",
			wantPort:    3306,
			wantDB:      "shop",
			wantUser:    "root",
			wantPass:    "my!pass",
			wantSSLMode: model.SSLModeRequire,
		},
		{
			name:        "mysql jdbc with useSSL",
			input:       "jdbc:mysql://mysql.prod:3307/billing?user=svc&password=secret&useSSL=true",
			wantEngine:  model.EngineMySQL,
			wantHost:    "mysql.prod",
			wantPort:    3307,
			wantDB:      "billing",
			wantUser:    "svc",
			wantPass:    "secret",
			wantSSLMode: model.SSLModeRequire,
		},
		{
			name:        "mariadb jdbc",
			input:       "jdbc:mariadb://maria.local:3306/crm?sslMode=verify-ca",
			wantEngine:  model.EngineMySQL,
			wantHost:    "maria.local",
			wantPort:    3306,
			wantDB:      "crm",
			wantSSLMode: model.SSLModeVerifyCA,
		},
		{
			name:         "sqlite url absolute path",
			input:        "sqlite:///var/data/app.sqlite",
			wantEngine:   model.EngineSQLite,
			wantFilePath: "/var/data/app.sqlite",
			wantSSLMode:  model.SSLModeDisable,
		},
		{
			name:         "sqlite file uri readonly",
			input:        "file:./local.db?mode=ro",
			wantEngine:   model.EngineSQLite,
			wantFilePath: "./local.db",
			wantSSLMode:  model.SSLModeDisable,
			wantReadOnly: true,
		},
		{
			name:         "sqlite jdbc memory",
			input:        "jdbc:sqlite::memory:",
			wantEngine:   model.EngineSQLite,
			wantFilePath: ":memory:",
			wantSSLMode:  model.SSLModeDisable,
		},
		{
			name:        "redis standard url with default user password",
			input:       "redis://:redispass@127.0.0.1:6379/3",
			wantEngine:  model.EngineRedis,
			wantHost:    "127.0.0.1",
			wantPort:    6379,
			wantDB:      "3",
			wantUser:    "",
			wantPass:    "redispass",
			wantSSLMode: model.SSLModeDisable,
		},
		{
			name:        "rediss tls url with ACL username",
			input:       "rediss://cache_reader:topsecret@redis.prod.internal:6380/1",
			wantEngine:  model.EngineRedis,
			wantHost:    "redis.prod.internal",
			wantPort:    6380,
			wantDB:      "1",
			wantUser:    "cache_reader",
			wantPass:    "topsecret",
			wantSSLMode: model.SSLModeRequire,
		},
		{
			name:        "dotenv DATABASE_URL quoted",
			input:       `DATABASE_URL="postgresql://app:envpass@db.local:5432/appdb?sslmode=prefer"`,
			wantEngine:  model.EnginePostgres,
			wantHost:    "db.local",
			wantPort:    5432,
			wantDB:      "appdb",
			wantUser:    "app",
			wantPass:    "envpass",
			wantSSLMode: model.SSLModePrefer,
		},
		{
			name:        "dotenv export REDIS_URL",
			input:       `export REDIS_URL='rediss://:epass@cache.example.com:6379/0'`,
			wantEngine:  model.EngineRedis,
			wantHost:    "cache.example.com",
			wantPort:    6379,
			wantDB:      "0",
			wantPass:    "epass",
			wantSSLMode: model.SSLModeRequire,
		},
		{
			name: "dotenv multiline SPRING_DATASOURCE",
			input: `# Spring config
SPRING_DATASOURCE_URL=jdbc:mysql://10.0.0.5:3306/erp
SPRING_DATASOURCE_USERNAME=erp_user
SPRING_DATASOURCE_PASSWORD=erp_secret`,
			wantEngine:  model.EngineMySQL,
			wantHost:    "10.0.0.5",
			wantPort:    3306,
			wantDB:      "erp",
			wantUser:    "erp_user",
			wantPass:    "erp_secret",
			wantSSLMode: model.SSLModeDisable,
		},
		{
			name:        "dotenv quoted value with trailing comment and export tab",
			input:       "export\tDATABASE_URL=\"postgres://u:pw@db.local:5432/mydb\" # primary prod db",
			wantEngine:  model.EnginePostgres,
			wantHost:    "db.local",
			wantPort:    5432,
			wantDB:      "mydb",
			wantUser:    "u",
			wantPass:    "pw",
			wantSSLMode: model.SSLModeDisable,
		},
		{
			name:        "dotenv REDIS_USERNAME and unquoted trailing comment",
			input:       "REDIS_URL=redis://127.0.0.1:6379/2 # local cache\nREDIS_USERNAME=cache_user\nREDIS_PASSWORD=cache_pw",
			wantEngine:  model.EngineRedis,
			wantHost:    "127.0.0.1",
			wantPort:    6379,
			wantDB:      "2",
			wantUser:    "cache_user",
			wantPass:    "cache_pw",
			wantSSLMode: model.SSLModeDisable,
		},
		{
			name:        "query password preserves leading and trailing spaces",
			input:       "jdbc:postgresql://pg.local:5432/app?user=u&password=%20spaced%20pass%20",
			wantEngine:  model.EnginePostgres,
			wantHost:    "pg.local",
			wantPort:    5432,
			wantDB:      "app",
			wantUser:    "u",
			wantPass:    " spaced pass ",
			wantSSLMode: model.SSLModeDisable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := ParseConnectionURL(tc.input)
			if err != nil {
				t.Fatalf("ParseConnectionURL(%q) error: %v", tc.input, err)
			}
			cfg := parsed.Config
			if cfg.Engine != tc.wantEngine {
				t.Errorf("Engine = %q, want %q", cfg.Engine, tc.wantEngine)
			}
			if tc.wantEngine == model.EngineSQLite {
				if cfg.FilePath != tc.wantFilePath {
					t.Errorf("FilePath = %q, want %q", cfg.FilePath, tc.wantFilePath)
				}
			} else {
				if cfg.Host != tc.wantHost {
					t.Errorf("Host = %q, want %q", cfg.Host, tc.wantHost)
				}
				if cfg.Port != tc.wantPort {
					t.Errorf("Port = %d, want %d", cfg.Port, tc.wantPort)
				}
				if cfg.Database != tc.wantDB {
					t.Errorf("Database = %q, want %q", cfg.Database, tc.wantDB)
				}
			}
			if cfg.Username != tc.wantUser {
				t.Errorf("Username = %q, want %q", cfg.Username, tc.wantUser)
			}
			if parsed.Password != tc.wantPass {
				t.Errorf("Password = %q, want %q", parsed.Password, tc.wantPass)
			}
			if cfg.SSL.Mode != tc.wantSSLMode {
				t.Errorf("SSL.Mode = %q, want %q", cfg.SSL.Mode, tc.wantSSLMode)
			}
			if cfg.ReadOnly != tc.wantReadOnly {
				t.Errorf("ReadOnly = %v, want %v", cfg.ReadOnly, tc.wantReadOnly)
			}

			// Verify password is NEVER serialized into DataSourceConfig JSON.
			if tc.wantPass != "" {
				rawJSON, err := json.Marshal(cfg)
				if err != nil {
					t.Fatalf("marshal config: %v", err)
				}
				if strings.Contains(string(rawJSON), tc.wantPass) {
					t.Fatalf("password leaked into DataSourceConfig JSON: %s", rawJSON)
				}
			}
		})
	}
}

func TestParseConnectionURLInvalid(t *testing.T) {
	invalid := []string{
		"",
		"   ",
		"http://example.com/db",
		"oracle://user:pw@host:1521/orcl",
		"postgres://:5432/db",
		"postgres://user:secret@host:99999/db",
		"redis://host:6379/99",
		"sqlite://",
		"sqlite:///tmp/evil%00.db",
		"jdbc:sqlite:/tmp/evil%00.db",
		"DATABASE_URL=not-a-valid-url",
	}
	for _, raw := range invalid {
		if _, err := ParseConnectionURL(raw); err == nil {
			t.Errorf("expected error for invalid URL %q, got nil", raw)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("error message leaked password: %v", err)
		}
	}
}
