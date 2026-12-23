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

	// Mismatched cert without key must fail.
	if _, err := BuildTLSConfig(model.SSLConfig{Mode: model.SSLModeRequire, CertPath: certPath}, "db"); err == nil {
		t.Fatal("expected error when CertPath provided without KeyPath")
	}
}

func TestFormatCellValueAndTruncation(t *testing.T) {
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
	// Multi-byte UTF-8 truncation must never split a rune.
	longUTF8 := strings.Repeat("数据库", 50) // 9 bytes * 50 = 450 bytes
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

func TestValidateWhereFilterAndBuildTablePageSQL(t *testing.T) {
	validFilters := []string{
		"",
		"status = 'active' AND age >= 18",
		"note = 'DROP TABLE; -- not a comment' AND (score > 10 OR flag = true)",
		`"user_id" IN (1, 2, 3)`,
	}
	for _, f := range validFilters {
		if err := ValidateWhereFilter(f); err != nil {
			t.Errorf("expected valid filter %q, got error: %v", f, err)
		}
	}

	unsafeFilters := []string{
		"1=1; DROP TABLE users",
		"1=1 -- trailing comment",
		"1=1 /* block comment */",
		"1=1 UNION SELECT * FROM secrets",
		"1=1) OR (1=1",
		"name = 'unterminated",
		"1=1 # mysql comment",
	}
	for _, f := range unsafeFilters {
		if err := ValidateWhereFilter(f); err == nil {
			t.Errorf("expected unsafe filter %q to be rejected", f)
		}
	}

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

	// Unknown sort column must be rejected.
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
