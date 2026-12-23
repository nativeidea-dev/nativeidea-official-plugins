package secrets

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

type mockSecretHost struct {
	mu        sync.Mutex
	available bool
	store     map[string]string
	calls     []string
}

func newMockSecretHost(available bool) *mockSecretHost {
	return &mockSecretHost{
		available: available,
		store:     make(map[string]string),
	}
}

func (h *mockSecretHost) InvokeHost(service, method string, payload []byte, _ pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, service+"."+method)

	switch method {
	case pluginapi.MethodSecretsAvailable:
		raw, _ := json.Marshal(pluginapi.SecretsAvailableResponse{Available: h.available})
		return 0, raw, nil
	case pluginapi.MethodSecretsGet:
		var req pluginapi.SecretsGetRequest
		_ = json.Unmarshal(payload, &req)
		v, ok := h.store[req.Key]
		raw, _ := json.Marshal(pluginapi.SecretsGetResponse{Value: v, Found: ok})
		return 0, raw, nil
	case pluginapi.MethodSecretsSet:
		var req pluginapi.SecretsSetRequest
		_ = json.Unmarshal(payload, &req)
		h.store[req.Key] = req.Value
		return 0, nil, nil
	case pluginapi.MethodSecretsDelete:
		var req pluginapi.SecretsDeleteRequest
		_ = json.Unmarshal(payload, &req)
		delete(h.store, req.Key)
		return 0, nil, nil
	default:
		return 0, nil, nil
	}
}

func TestManagerKeychainPersistenceAndSessionCache(t *testing.T) {
	host := newMockSecretHost(true)
	mgr := NewManager(pluginapi.NewClient(host))

	if !mgr.Available() {
		t.Fatal("expected secrets service to be available")
	}

	// 1. Persisted credentials (SavePassword == true).
	err := mgr.SaveCredentials("ds-prod", model.Credentials{
		Password:      "s3cr3t-db-pw",
		SSHPassphrase: "ssh-key-passphrase",
	}, true)
	if err != nil {
		t.Fatalf("SaveCredentials: %v", err)
	}
	if err := mgr.SetSecret("ds-prod", FieldSSLKeyPassphrase, "ssl-pass", true); err != nil {
		t.Fatalf("SetSecret ssl: %v", err)
	}

	if host.store["ds-prod:password"] != "s3cr3t-db-pw" {
		t.Fatalf("expected keychain password stored, got %q", host.store["ds-prod:password"])
	}
	if host.store["ds-prod:ssh_passphrase"] != "ssh-key-passphrase" {
		t.Fatalf("expected keychain ssh_passphrase stored")
	}
	if host.store["ds-prod:ssl_key_passphrase"] != "ssl-pass" {
		t.Fatalf("expected keychain ssl_key_passphrase stored")
	}

	// Clear in-memory session cache and verify LoadCredentials still reads from OS Keychain.
	mgr.ClearSession("ds-prod")
	loaded, err := mgr.LoadCredentials("ds-prod", true)
	if err != nil {
		t.Fatalf("LoadCredentials: %v", err)
	}
	if loaded.Password != "s3cr3t-db-pw" || loaded.SSHPassphrase != "ssh-key-passphrase" {
		t.Fatalf("unexpected loaded credentials from keychain")
	}

	// Verify Manager.String and GoString redact secrets.
	if strings.Contains(mgr.String(), "s3cr3t") || strings.Contains(mgr.GoString(), "s3cr3t") {
		t.Fatalf("Manager stringer leaked secret value")
	}

	// 2. Ephemeral credentials (SavePassword == false) never write to OS Keychain.
	err = mgr.SaveCredentials("ds-ephemeral", model.Credentials{
		Password: "temp-only-password",
	}, false)
	if err != nil {
		t.Fatalf("SaveCredentials ephemeral: %v", err)
	}
	if _, persisted := host.store["ds-ephemeral:password"]; persisted {
		t.Fatalf("ephemeral password must not be persisted to OS Keychain")
	}

	ephemLoaded, err := mgr.LoadCredentials("ds-ephemeral", false)
	if err != nil {
		t.Fatalf("LoadCredentials ephemeral: %v", err)
	}
	if ephemLoaded.Password != "temp-only-password" {
		t.Fatalf("expected session-cached password, got %q", ephemLoaded.Password)
	}

	// ClearSession wipes ephemeral secret immediately.
	mgr.ClearSession("ds-ephemeral")
	ephemAfter, err := mgr.LoadCredentials("ds-ephemeral", false)
	if err != nil {
		t.Fatalf("LoadCredentials after clear: %v", err)
	}
	if ephemAfter.Password != "" {
		t.Fatalf("expected empty password after ClearSession, got %q", ephemAfter.Password)
	}

	// 3. DeleteDataSource removes both cache and keychain entries.
	if err := mgr.DeleteDataSource("ds-prod"); err != nil {
		t.Fatalf("DeleteDataSource: %v", err)
	}
	if len(host.store) != 0 {
		t.Fatalf("expected keychain store empty after DeleteDataSource, got %d entries", len(host.store))
	}
}

func TestManagerClearAllSessions(t *testing.T) {
	mgr := NewManager(nil)
	if mgr.Available() {
		t.Fatal("expected Available() == false when client is nil")
	}
	_ = mgr.SetSecret("a", FieldPassword, "pw-a", false)
	_ = mgr.SetSecret("b", FieldPassword, "pw-b", false)
	mgr.ClearAllSessions()
	if _, ok, _ := mgr.GetSecret("a", FieldPassword, false); ok {
		t.Fatal("expected secret a cleared")
	}
	if _, ok, _ := mgr.GetSecret("b", FieldPassword, false); ok {
		t.Fatal("expected secret b cleared")
	}
}

func TestManagerRejectsColonDSIDAndPurgesSSLPassphraseOnDisableSave(t *testing.T) {
	host := newMockSecretHost(true)
	mgr := NewManager(pluginapi.NewClient(host))

	if err := mgr.SetSecret("bad:id", FieldPassword, "x", true); err == nil {
		t.Fatal("expected error for dsID containing ':'")
	}
	if _, _, err := mgr.GetSecret("bad:id", FieldPassword, true); err == nil {
		t.Fatal("expected error for GetSecret with dsID containing ':'")
	}
	if err := mgr.SaveCredentials("bad:id", model.Credentials{Password: "x"}, true); err == nil {
		t.Fatal("expected error for SaveCredentials with dsID containing ':'")
	}

	// Persist password + ssl_key_passphrase, then disable SavePassword -> both must be purged from Keychain.
	if err := mgr.SaveCredentials("ds-tls", model.Credentials{Password: "dbpw"}, true); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetSecret("ds-tls", FieldSSLKeyPassphrase, "keypw", true); err != nil {
		t.Fatal(err)
	}
	if host.store["ds-tls:ssl_key_passphrase"] != "keypw" {
		t.Fatal("expected ssl_key_passphrase in keychain")
	}

	if err := mgr.SaveCredentials("ds-tls", model.Credentials{Password: "ephemeral-pw"}, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := host.store["ds-tls:password"]; ok {
		t.Fatal("expected password deleted from keychain when SavePassword == false")
	}
	if _, ok := host.store["ds-tls:ssl_key_passphrase"]; ok {
		t.Fatal("expected ssl_key_passphrase deleted from keychain when SavePassword == false")
	}
	// Session cache still holds the new ephemeral password.
	creds, err := mgr.LoadCredentials("ds-tls", false)
	if err != nil || creds.Password != "ephemeral-pw" {
		t.Fatalf("expected session-cached ephemeral password, got %+v, err=%v", creds, err)
	}
}
