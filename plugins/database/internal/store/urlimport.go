package store

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// ParsedConnectionURL is the result of parsing a database connection URL, JDBC string,
// or .env assignment line. Password is ephemeral and must be routed exclusively to
// internal/secrets — never logged or persisted in JSON/YAML.
type ParsedConnectionURL struct {
	Config   model.DataSourceConfig `json:"-"`
	Password string                 `json:"-" yaml:"-"`
	Source   string                 `json:"-"`
}

// ParseConnectionURL parses a connection URL, JDBC URL, or .env line(s) into a
// DataSourceConfig and ephemeral Password. Supported formats:
//   - postgres://, postgresql://, jdbc:postgresql://
//   - mysql://, mariadb://, jdbc:mysql://, jdbc:mariadb://
//   - sqlite://, sqlite3://, file:, jdbc:sqlite:
//   - redis://, rediss://
//   - .env lines: DATABASE_URL=..., REDIS_URL=..., SPRING_DATASOURCE_URL=...
//     (and optional SPRING_DATASOURCE_USERNAME / SPRING_DATASOURCE_PASSWORD lines)
func ParseConnectionURL(raw string) (ParsedConnectionURL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ParsedConnectionURL{}, errors.New("connection URL is empty")
	}

	rawURL, extraUser, extraPass, err := extractEnvOrRawURL(trimmed)
	if err != nil {
		return ParsedConnectionURL{}, err
	}

	lower := strings.ToLower(rawURL)

	var res ParsedConnectionURL
	switch {
	case strings.HasPrefix(lower, "jdbc:postgresql://"):
		res, err = parseNetworkURL("postgresql://"+rawURL[len("jdbc:postgresql://"):], model.EnginePostgres, "PostgreSQL JDBC")
	case strings.HasPrefix(lower, "jdbc:postgres://"):
		res, err = parseNetworkURL("postgres://"+rawURL[len("jdbc:postgres://"):], model.EnginePostgres, "PostgreSQL JDBC")
	case strings.HasPrefix(lower, "postgresql://"), strings.HasPrefix(lower, "postgres://"):
		res, err = parseNetworkURL(rawURL, model.EnginePostgres, "PostgreSQL URL")

	case strings.HasPrefix(lower, "jdbc:mysql://"):
		res, err = parseNetworkURL("mysql://"+rawURL[len("jdbc:mysql://"):], model.EngineMySQL, "MySQL JDBC")
	case strings.HasPrefix(lower, "jdbc:mariadb://"):
		res, err = parseNetworkURL("mariadb://"+rawURL[len("jdbc:mariadb://"):], model.EngineMySQL, "MariaDB JDBC")
	case strings.HasPrefix(lower, "mysql://"), strings.HasPrefix(lower, "mariadb://"):
		res, err = parseNetworkURL(rawURL, model.EngineMySQL, "MySQL URL")

	case strings.HasPrefix(lower, "jdbc:sqlite:"):
		res, err = parseSQLiteURL(rawURL[len("jdbc:sqlite:"):], "SQLite JDBC")
	case strings.HasPrefix(lower, "sqlite3://"):
		res, err = parseSQLiteURL(rawURL[len("sqlite3://"):], "SQLite URL")
	case strings.HasPrefix(lower, "sqlite://"):
		res, err = parseSQLiteURL(rawURL[len("sqlite://"):], "SQLite URL")
	case strings.HasPrefix(lower, "file:"):
		res, err = parseSQLiteURL(rawURL[len("file:"):], "SQLite File URI")

	case strings.HasPrefix(lower, "rediss://"):
		res, err = parseRedisURL(rawURL, true, "Redis TLS URL")
	case strings.HasPrefix(lower, "redis://"):
		res, err = parseRedisURL(rawURL, false, "Redis URL")

	default:
		return ParsedConnectionURL{}, errors.New("unsupported connection URL scheme (expected postgres, mysql, mariadb, sqlite, redis, rediss, jdbc:*, or .env DATABASE_URL/REDIS_URL)")
	}
	if err != nil {
		return ParsedConnectionURL{}, err
	}

	if res.Config.Username == "" && extraUser != "" {
		res.Config.Username = extraUser
	}
	if res.Password == "" && extraPass != "" {
		res.Password = extraPass
	}
	res.Config.ApplyDefaults()
	return res, nil
}

// extractEnvOrRawURL handles single-line or multi-line .env snippets (DATABASE_URL=...,
// REDIS_URL=..., SPRING_DATASOURCE_URL=..., etc.) as well as raw connection URLs.
func extractEnvOrRawURL(input string) (rawURL, extraUser, extraPass string, err error) {
	lines := strings.Split(input, "\n")
	var candidateURL string

	for _, ln := range lines {
		line := strings.TrimSpace(strings.TrimSuffix(ln, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export") && len(line) > len("export") && (line[len("export")] == ' ' || line[len("export")] == '\t') {
			line = strings.TrimSpace(line[len("export"):])
		}

		// If the line already looks like a direct URL (scheme before any '='), use it directly.
		if isDirectURLPrefix(line) {
			if candidateURL == "" {
				candidateURL = unquoteEnvValue(line)
			}
			continue
		}

		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(line[:eq]))
		val := unquoteEnvValue(strings.TrimSpace(line[eq+1:]))

		switch key {
		case "DATABASE_URL", "DB_URL", "REDIS_URL", "SPRING_DATASOURCE_URL", "JDBC_DATABASE_URL", "SQLALCHEMY_DATABASE_URI":
			if candidateURL == "" && val != "" {
				candidateURL = val
			}
		case "SPRING_DATASOURCE_USERNAME", "DATABASE_USER", "DB_USER", "DB_USERNAME", "REDIS_USER", "REDIS_USERNAME":
			if extraUser == "" {
				extraUser = val
			}
		case "SPRING_DATASOURCE_PASSWORD", "DATABASE_PASSWORD", "DB_PASSWORD", "REDIS_PASSWORD":
			if extraPass == "" {
				extraPass = val
			}
		default:
			if candidateURL == "" && isDirectURLPrefix(val) {
				candidateURL = val
			}
		}
	}

	if candidateURL == "" {
		candidateURL = unquoteEnvValue(strings.TrimSpace(input))
	}
	if candidateURL == "" {
		return "", "", "", errors.New("no connection URL found in input")
	}
	return candidateURL, extraUser, extraPass, nil
}

func isDirectURLPrefix(s string) bool {
	u := strings.ToLower(strings.TrimSpace(unquoteEnvValue(s)))
	for _, p := range []string{
		"postgres://", "postgresql://", "jdbc:postgresql://", "jdbc:postgres://",
		"mysql://", "mariadb://", "jdbc:mysql://", "jdbc:mariadb://",
		"sqlite://", "sqlite3://", "jdbc:sqlite:", "file:",
		"redis://", "rediss://",
	} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

func unquoteEnvValue(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') {
		quote := s[0]
		for i := 1; i < len(s); i++ {
			if quote == '"' && s[i] == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if s[i] == quote {
				rest := strings.TrimSpace(s[i+1:])
				if rest == "" || strings.HasPrefix(rest, "#") {
					return s[1:i]
				}
				break
			}
		}
	}
	// Strip trailing inline "# comment" when preceded by whitespace on unquoted values.
	for i := 1; i < len(s); i++ {
		if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return s
}

func parseNetworkURL(rawURL string, engine model.Engine, source string) (ParsedConnectionURL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ParsedConnectionURL{}, fmt.Errorf("invalid %s syntax", source)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return ParsedConnectionURL{}, fmt.Errorf("%s is missing hostname", source)
	}

	port := engine.DefaultPort()
	if ps := u.Port(); ps != "" {
		p, perr := strconv.Atoi(ps)
		if perr != nil || p < 1 || p > 65535 {
			return ParsedConnectionURL{}, fmt.Errorf("invalid port %q in %s", ps, source)
		}
		port = p
	}

	dbName := strings.TrimPrefix(u.Path, "/")
	var username, password string
	if u.User != nil {
		username = u.User.Username()
		if pw, ok := u.User.Password(); ok {
			password = pw
		}
	}

	q := u.Query()
	if username == "" {
		if qu := firstQueryParam(q, "user", "username"); qu != "" {
			username = qu
		}
	}
	if password == "" {
		if qp := firstRawQueryParam(q, "password", "pass"); qp != "" {
			password = qp
		}
	}

	sslCfg := parseSSLQueryParams(engine, q)
	suggestedName := formatSuggestedName(engine, host, port, dbName)

	cfg := model.DataSourceConfig{
		Name:     suggestedName,
		Engine:   engine,
		Scope:    model.ScopeProject,
		Host:     host,
		Port:     port,
		Database: dbName,
		Username: username,
		TxMode:   model.TxModeAuto,
		SSL:      sslCfg,
	}
	return ParsedConnectionURL{
		Config:   cfg,
		Password: password,
		Source:   source,
	}, nil
}

func parseRedisURL(rawURL string, isTLS bool, source string) (ParsedConnectionURL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ParsedConnectionURL{}, fmt.Errorf("invalid %s syntax", source)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return ParsedConnectionURL{}, fmt.Errorf("%s is missing hostname", source)
	}

	port := model.EngineRedis.DefaultPort()
	if ps := u.Port(); ps != "" {
		p, perr := strconv.Atoi(ps)
		if perr != nil || p < 1 || p > 65535 {
			return ParsedConnectionURL{}, fmt.Errorf("invalid port %q in %s", ps, source)
		}
		port = p
	}

	var username, password string
	if u.User != nil {
		username = u.User.Username()
		if pw, ok := u.User.Password(); ok {
			password = pw
		}
	}

	q := u.Query()
	if username == "" {
		username = firstQueryParam(q, "user", "username")
	}
	if password == "" {
		password = firstRawQueryParam(q, "password", "pass")
	}

	dbStr := strings.TrimPrefix(strings.TrimSpace(u.Path), "/")
	if dbStr == "" {
		dbStr = firstQueryParam(q, "db", "database")
	}
	if dbStr != "" {
		cleanDB := strings.TrimPrefix(strings.ToLower(dbStr), "db")
		idx, perr := strconv.Atoi(cleanDB)
		if perr != nil || idx < 0 || idx > 15 {
			return ParsedConnectionURL{}, fmt.Errorf("invalid redis database index %q (expected 0..15)", dbStr)
		}
		dbStr = strconv.Itoa(idx)
	} else {
		dbStr = "0"
	}

	sslCfg := parseSSLQueryParams(model.EngineRedis, q)
	if isTLS && (sslCfg.Mode == "" || sslCfg.Mode == model.SSLModeDisable) {
		sslCfg.Mode = model.SSLModeRequire
	}

	cfg := model.DataSourceConfig{
		Name:     formatSuggestedName(model.EngineRedis, host, port, "db"+dbStr),
		Engine:   model.EngineRedis,
		Scope:    model.ScopeProject,
		Host:     host,
		Port:     port,
		Database: dbStr,
		Username: username,
		SSL:      sslCfg,
	}
	return ParsedConnectionURL{
		Config:   cfg,
		Password: password,
		Source:   source,
	}, nil
}

func parseSQLiteURL(rest, source string) (ParsedConnectionURL, error) {
	pathPart := rest
	var q url.Values
	if idx := strings.IndexByte(rest, '?'); idx >= 0 {
		pathPart = rest[:idx]
		q, _ = url.ParseQuery(rest[idx+1:])
	}

	// Handle file://localhost/abs/path or file:///abs/path
	if strings.HasPrefix(pathPart, "//localhost/") {
		pathPart = pathPart[len("//localhost"):]
	} else if strings.HasPrefix(pathPart, "///") {
		pathPart = pathPart[2:]
	} else if strings.HasPrefix(pathPart, "//") {
		pathPart = pathPart[2:]
	}

	if unesc, err := url.PathUnescape(pathPart); err == nil {
		pathPart = unesc
	}
	if strings.ContainsRune(pathPart, '\x00') {
		return ParsedConnectionURL{}, fmt.Errorf("%s contains null byte in file path", source)
	}
	pathPart = strings.TrimSpace(pathPart)
	if pathPart == "" {
		return ParsedConnectionURL{}, fmt.Errorf("%s is missing database file path", source)
	}

	readOnly := false
	if q != nil {
		mode := strings.ToLower(strings.TrimSpace(q.Get("mode")))
		if mode == "ro" || mode == "readonly" {
			readOnly = true
		}
	}

	name := "SQLite"
	if pathPart == ":memory:" {
		name = "SQLite (:memory:)"
	} else if base := filepath.Base(pathPart); base != "" && base != "." && base != "/" {
		name = base
	}

	cfg := model.DataSourceConfig{
		Name:     name,
		Engine:   model.EngineSQLite,
		Scope:    model.ScopeProject,
		FilePath: pathPart,
		ReadOnly: readOnly,
		TxMode:   model.TxModeAuto,
	}
	return ParsedConnectionURL{
		Config: cfg,
		Source: source,
	}, nil
}

func parseSSLQueryParams(engine model.Engine, q url.Values) model.SSLConfig {
	var cfg model.SSLConfig
	rawMode := strings.ToLower(strings.TrimSpace(firstQueryParam(q, "sslmode", "ssl-mode", "ssl_mode", "tls")))
	switch rawMode {
	case "disable", "false", "off", "0", "disabled":
		cfg.Mode = model.SSLModeDisable
	case "prefer", "preferred":
		cfg.Mode = model.SSLModePrefer
	case "require", "required", "true", "on", "1", "skip-verify":
		cfg.Mode = model.SSLModeRequire
	case "verify-ca", "verify_ca":
		cfg.Mode = model.SSLModeVerifyCA
	case "verify-full", "verify_full", "verify_identity", "verify-identity":
		cfg.Mode = model.SSLModeVerifyFull
	}

	if cfg.Mode == "" && engine == model.EngineMySQL {
		switch strings.ToLower(strings.TrimSpace(q.Get("useSSL"))) {
		case "true", "1":
			cfg.Mode = model.SSLModeRequire
		case "false", "0":
			cfg.Mode = model.SSLModeDisable
		}
	}

	cfg.CAPath = firstQueryParam(q, "sslrootcert", "sslca", "ssl_ca")
	cfg.CertPath = firstQueryParam(q, "sslcert", "ssl_cert")
	cfg.KeyPath = firstQueryParam(q, "sslkey", "ssl_key")
	return cfg
}

func firstQueryParam(q url.Values, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			return v
		}
		for qk, vals := range q {
			if strings.EqualFold(qk, k) && len(vals) > 0 && strings.TrimSpace(vals[0]) != "" {
				return strings.TrimSpace(vals[0])
			}
		}
	}
	return ""
}

// firstRawQueryParam returns the first non-empty query param value without trimming whitespace
// (used for passwords so leading/trailing spaces are preserved verbatim).
func firstRawQueryParam(q url.Values, keys ...string) string {
	for _, k := range keys {
		if vals, ok := q[k]; ok && len(vals) > 0 && vals[0] != "" {
			return vals[0]
		}
		for qk, vals := range q {
			if strings.EqualFold(qk, k) && len(vals) > 0 && vals[0] != "" {
				return vals[0]
			}
		}
	}
	return ""
}

func formatSuggestedName(engine model.Engine, host string, port int, db string) string {
	if db != "" {
		return fmt.Sprintf("%s@%s", db, host)
	}
	if port > 0 && port != engine.DefaultPort() {
		return fmt.Sprintf("%s (%s:%d)", engine.DisplayName(), host, port)
	}
	return fmt.Sprintf("%s (%s)", engine.DisplayName(), host)
}
