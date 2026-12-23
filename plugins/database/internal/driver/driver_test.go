package driver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

func TestBuildTLSConfigAndMTLS(t *testing.T) {
	// Disabled returns nil.
	cfg, err := BuildTLSConfig(model.SSLConfig{Mode: model.SSLModeDisable}, "db.local")
	if err != nil || cfg != nil {
		t.Fatalf("disable mode: cfg=%v err=%v", cfg, err)
	}

	// Generate ephemeral self-signed CA + client cert for mTLS tests.
	dir := t.TempDir()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create ca cert: %v", err)
	}
	caPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatalf("write ca.pem: %v", err)
	}

	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen client key: %v", err)
	}
	clientTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, clientTmpl, caTmpl, &clientKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}
	certPath := filepath.Join(dir, "client.pem")
	keyPath := filepath.Join(dir, "client.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: clientDER}), 0o600); err != nil {
		t.Fatalf("write client.pem: %v", err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(clientKey)
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}), 0o600); err != nil {
		t.Fatalf("write client.key: %v", err)
	}

	// verify-full + mTLS
	fullCfg, err := BuildTLSConfig(model.SSLConfig{
		Mode:     model.SSLModeVerifyFull,
		CAPath:   caPath,
		CertPath: certPath,
		KeyPath:  keyPath,
	}, "db.internal")
	if err != nil {
		t.Fatalf("verify-full mTLS: %v", err)
	}
	if fullCfg.InsecureSkipVerify || fullCfg.ServerName != "db.internal" || len(fullCfg.Certificates) != 1 || fullCfg.RootCAs == nil {
		t.Fatalf("unexpected verify-full tls config: %+v", fullCfg)
	}

	// verify-ca installs VerifyPeerCertificate that validates against CA without hostname check.
	caCfg, err := BuildTLSConfig(model.SSLConfig{
		Mode:   model.SSLModeVerifyCA,
		CAPath: caPath,
	}, "wrong-hostname")
	if err != nil {
		t.Fatalf("verify-ca: %v", err)
	}
	if caCfg.VerifyPeerCertificate == nil {
		t.Fatal("expected VerifyPeerCertificate for verify-ca")
	}
	if err := caCfg.VerifyPeerCertificate([][]byte{clientDER}, nil); err != nil {
		t.Fatalf("expected cert signed by CA to pass verify-ca: %v", err)
	}

	// P2-4: verify-full and verify-ca must error when InsecureSkipVerify=true.
	if _, err := BuildTLSConfig(model.SSLConfig{Mode: model.SSLModeVerifyFull, InsecureSkipVerify: true}, "db"); err == nil {
		t.Fatal("expected error for verify-full + InsecureSkipVerify=true")
	}
	if _, err := BuildTLSConfig(model.SSLConfig{Mode: model.SSLModeVerifyCA, InsecureSkipVerify: true}, "db"); err == nil {
		t.Fatal("expected error for verify-ca + InsecureSkipVerify=true")
	}

	// Mismatched cert without key must fail.
	if _, err := BuildTLSConfig(model.SSLConfig{Mode: model.SSLModeRequire, CertPath: certPath}, "db"); err == nil {
		t.Fatal("expected error when CertPath provided without KeyPath")
	}
}

func TestFormatCellValueUUIDNumericAndTruncation(t *testing.T) {
	if c := FormatCellValue(nil, 64); !c.IsNull || c.RawKind != model.KindNull {
		t.Fatalf("nil cell = %+v", c)
	}
	if c := FormatCellValue(int64(42), 64); c.Display != "42" || c.RawKind != model.KindInt {
		t.Fatalf("int cell = %+v", c)
	}
	if c := FormatCellValue(true, 64); c.Display != "true" || c.RawKind != model.KindBool {
		t.Fatalf("bool cell = %+v", c)
	}
	if c := FormatCellValue(`{"a":1}`, 64); c.RawKind != model.KindJSON {
		t.Fatalf("json cell = %+v", c)
	}

	// P1-3: [16]byte and pgtype.UUID format as standard UUID string.
	rawUUID := [16]byte{0x12, 0x3e, 0x45, 0x67, 0xe8, 0x9b, 0x12, 0xd3, 0xa4, 0x56, 0x42, 0x66, 0x14, 0x17, 0x40, 0x00}
	if c := FormatCellValue(rawUUID, 64); c.RawKind != model.KindUUID || c.Display != "123e4567-e89b-12d3-a456-426614174000" {
		t.Fatalf("[16]byte UUID cell = %+v", c)
	}
	if c := FormatCellValue(pgtype.UUID{Bytes: rawUUID, Valid: true}, 64); c.RawKind != model.KindUUID || c.Display != "123e4567-e89b-12d3-a456-426614174000" {
		t.Fatalf("pgtype.UUID cell = %+v", c)
	}
	if c := FormatCellValue(pgtype.UUID{Valid: false}, 64); !c.IsNull {
		t.Fatalf("invalid pgtype.UUID should be null, got %+v", c)
	}

	// P1-3: pgtype.Numeric formats as exact decimal string without falling back to fmt.Sprint.
	num := pgtype.Numeric{Int: big.NewInt(1234567890), Exp: -4, Valid: true}
	if c := FormatCellValue(num, 64); c.RawKind != model.KindFloat || c.Display != "123456.7890" {
		t.Fatalf("pgtype.Numeric decimal = %+v", c)
	}
	intNum := pgtype.Numeric{Int: big.NewInt(9001), Exp: 0, Valid: true}
	if c := FormatCellValue(intNum, 64); c.RawKind != model.KindInt || c.Display != "9001" {
		t.Fatalf("pgtype.Numeric integer = %+v", c)
	}
	if c := FormatCellValue(pgtype.Numeric{Valid: false}, 64); !c.IsNull {
		t.Fatalf("invalid pgtype.Numeric should be null, got %+v", c)
	}

	// Multi-byte UTF-8 truncation must never split a rune.
	longUTF8 := strings.Repeat("数据库", 50)
	trunc := FormatCellValue(longUTF8, 20)
	if !trunc.Truncated || trunc.OriginalBytes != len(longUTF8) || len(trunc.Display) > 20 {
		t.Fatalf("truncated UTF-8 cell = %+v", trunc)
	}

	// Binary bytes render as 0x... and respect maxBytes.
	bin := make([]byte, 100)
	for i := range bin {
		bin[i] = byte(i)
	}
	binCell := FormatCellValue(bin, 22)
	if binCell.RawKind != model.KindBytes || !binCell.Truncated || !strings.HasPrefix(binCell.Display, "0x") || binCell.OriginalBytes != 100 {
		t.Fatalf("binary cell = %+v", binCell)
	}
}

func TestValidateWhereFilterDialectAwareAndNULIdentifiers(t *testing.T) {
	// Valid filters across engines.
	for _, eng := range []model.Engine{model.EnginePostgres, model.EngineMySQL, model.EngineSQLite} {
		for _, f := range []string{
			"",
			"status = 'active' AND age >= 18",
			"note = 'DROP TABLE; -- not a comment' AND (score > 10 OR flag = true)",
		} {
			if err := ValidateWhereFilter(eng, f); err != nil {
				t.Errorf("engine=%s valid filter %q failed: %v", eng, f, err)
			}
		}
	}

	// P0-1: Backslash escape breakout attack MUST be rejected on PostgreSQL and SQLite!
	breakouts := []string{
		`name = '\' ) UNION SELECT 1,2,3 --'`,
		`name = '\' ); DROP TABLE users; --'`,
		`name = '\' OR 1=1 --'`,
	}
	for _, eng := range []model.Engine{model.EnginePostgres, model.EngineSQLite} {
		for _, f := range breakouts {
			if err := ValidateWhereFilter(eng, f); err == nil {
				t.Errorf("engine=%s MUST reject backslash escape breakout %q", eng, f)
			}
		}
	}

	// Valid trailing backslash literal in PG/SQLite (in PG/SQLite, \' is a literal backslash then closing quote).
	for _, eng := range []model.Engine{model.EnginePostgres, model.EngineSQLite} {
		if err := ValidateWhereFilter(eng, `dir = 'C:\temp\' AND active = 1`); err != nil {
			t.Errorf("engine=%s expected valid trailing backslash string, got: %v", eng, err)
		}
	}

	// Valid backslash-escaped quote inside PostgreSQL E'...' and standard '' escaping on MySQL.
	if err := ValidateWhereFilter(model.EnginePostgres, `name = E'O\'Reilly' AND active = true`); err != nil {
		t.Errorf("postgres E'...' escaped quote should be valid: %v", err)
	}
	if err := ValidateWhereFilter(model.EngineMySQL, "name = 'O''Reilly' AND `status` = 'ok'"); err != nil {
		t.Errorf("mysql standard '' quote and backtick identifier should be valid: %v", err)
	}

	// R2-P0-1: MySQL MUST reject double quotes and backslash-quote escapes regardless of NO_BACKSLASH_ESCAPES.
	for _, myAttack := range []string{
		`name = "a\"" ) UNION SELECT 1 #"`,
		`name = 'a\' ) UNION SELECT 1 #'`,
		`name = 'a\'`,
		`name = "alice"`,
	} {
		if err := ValidateWhereFilter(model.EngineMySQL, myAttack); err == nil {
			t.Errorf("MySQL ValidateWhereFilter MUST reject %q", myAttack)
		}
	}

	// P0-1: Reject PostgreSQL dollar-quoting, subqueries (SELECT/WITH), comments, and statement separators.
	unsafeFilters := []string{
		`note = $$hello; DROP TABLE users$$`,
		`note = $tag$hello$tag$`,
		`id IN (SELECT id FROM secrets)`,
		`EXISTS (WITH x AS (SELECT 1) SELECT * FROM x)`,
		"1=1; DROP TABLE users",
		"1=1 -- trailing comment",
		"1=1 /* block comment */",
		"1=1) OR (1=1",
		"name = 'unterminated",
		"1=1 # mysql comment",
	}
	for _, f := range unsafeFilters {
		if err := ValidateWhereFilter(model.EnginePostgres, f); err == nil {
			t.Errorf("expected unsafe filter %q to be rejected", f)
		}
	}

	// BuildTablePageSQL tests including NUL byte rejection.
	dataSQL, countSQL, limit, err := BuildTablePageSQL(model.EnginePostgres, TablePageRequest{
		Schema:      "public",
		Table:       "users",
		Limit:       50,
		Offset:      100,
		Sort:        []SortSpec{{Column: "created_at", Desc: true}, {Column: "id"}},
		WhereFilter: "active = true",
	}, "*", map[string]bool{"id": true, "created_at": true})
	if err != nil {
		t.Fatalf("BuildTablePageSQL: %v", err)
	}
	if limit != 50 {
		t.Fatalf("limit = %d, want 50", limit)
	}
	wantData := `SELECT * FROM "public"."users" WHERE (active = true) ORDER BY "created_at" DESC, "id" ASC LIMIT 51 OFFSET 100`
	if dataSQL != wantData {
		t.Fatalf("dataSQL =\n  %s\nwant:\n  %s", dataSQL, wantData)
	}
	wantCount := `SELECT COUNT(*) FROM "public"."users" WHERE (active = true)`
	if countSQL != wantCount {
		t.Fatalf("countSQL = %s, want %s", countSQL, wantCount)
	}

	// NUL byte identifiers in table, schema, or sort column must fail.
	if _, _, _, err := BuildTablePageSQL(model.EnginePostgres, TablePageRequest{Schema: "public", Table: "users\x00x"}, "*", nil); err == nil {
		t.Fatal("expected NUL byte in table to fail")
	}
	if _, _, _, err := BuildTablePageSQL(model.EnginePostgres, TablePageRequest{Schema: "pub\x00lic", Table: "users"}, "*", nil); err == nil {
		t.Fatal("expected NUL byte in schema to fail")
	}
	if _, _, _, err := BuildTablePageSQL(model.EnginePostgres, TablePageRequest{Table: "users", Sort: []SortSpec{{Column: "id\x00x"}}}, "*", nil); err == nil {
		t.Fatal("expected NUL byte in sort column to fail")
	}
	if _, _, _, err := BuildTablePageSQL(model.EnginePostgres, TablePageRequest{
		Table: "users",
		Sort:  []SortSpec{{Column: "evil; DROP TABLE users"}},
	}, "*", map[string]bool{"id": true}); err == nil {
		t.Fatal("expected unknown sort column error")
	}
}

func TestRegistryUnsupportedEngine(t *testing.T) {
	reg := NewRegistry()
	_, err := reg.Open(context.Background(), ConnectOptions{
		Config: model.DataSourceConfig{ID: "r1", Name: "Redis", Engine: model.EngineRedis},
	})
	if err == nil {
		t.Fatal("expected ErrUnsupportedEngine")
	}
}
