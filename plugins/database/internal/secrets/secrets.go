package secrets

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// Secret field identifiers stored per data source.
const (
	FieldPassword         = "password"
	FieldSSHPassword      = "ssh_password"
	FieldSSHPassphrase    = "ssh_passphrase"
	FieldSSLKeyPassphrase = "ssl_key_passphrase"
)

var allFields = []string{
	FieldPassword,
	FieldSSHPassword,
	FieldSSHPassphrase,
	FieldSSLKeyPassphrase,
}

// Key formats a plugin-scoped OS Keychain key for dataSourceID and field.
func Key(dataSourceID, field string) string {
	return strings.TrimSpace(dataSourceID) + ":" + strings.TrimSpace(field)
}

// Manager wraps nativeidea.secrets.v1 with an in-memory ephemeral session cache
// for non-persisted credentials. Manager never holds its mutex across invoke_host calls
// and never logs secret values.
type Manager struct {
	client *pluginapi.Client

	mu    sync.RWMutex
	cache map[string]map[string]string // dsID -> field -> secret value
}

// NewManager constructs a secrets Manager backed by client (may be nil in offline tests).
func NewManager(client *pluginapi.Client) *Manager {
	return &Manager{
		client: client,
		cache:  make(map[string]map[string]string),
	}
}

// String redacts internal secret state.
func (m *Manager) String() string {
	return "secrets.Manager{cache:[REDACTED]}"
}

// GoString redacts internal secret state.
func (m *Manager) GoString() string {
	return "secrets.Manager{cache:[REDACTED]}"
}

// Available reports whether the host OS Keychain is accessible to this plugin.
func (m *Manager) Available() bool {
	if m == nil || m.client == nil {
		return false
	}
	resp, err := m.client.SecretsAvailable()
	if err != nil {
		return false
	}
	return resp.Available
}

func validateSecretDSID(dsID string) (string, error) {
	dsID = strings.TrimSpace(dsID)
	if dsID == "" {
		return "", errors.New("data source id is required")
	}
	if strings.Contains(dsID, ":") {
		return "", fmt.Errorf("data source id %q must not contain ':'", dsID)
	}
	return dsID, nil
}

// SetSecret caches value in memory for the active session, and persists it to the
// OS Keychain when persist is true.
func (m *Manager) SetSecret(dsID, field, value string, persist bool) error {
	if m == nil {
		return errors.New("secrets manager is nil")
	}
	var err error
	dsID, err = validateSecretDSID(dsID)
	if err != nil {
		return err
	}
	field = strings.TrimSpace(field)
	if field == "" {
		return errors.New("secret field is required")
	}

	m.mu.Lock()
	if value == "" {
		if m.cache[dsID] != nil {
			delete(m.cache[dsID], field)
		}
	} else {
		if m.cache[dsID] == nil {
			m.cache[dsID] = make(map[string]string)
		}
		m.cache[dsID][field] = value
	}
	m.mu.Unlock()

	if !persist || m.client == nil {
		return nil
	}
	key := Key(dsID, field)
	if value == "" {
		if err := m.client.SecretsDelete(key); err != nil {
			return fmt.Errorf("delete secret %q: %w", key, err)
		}
		return nil
	}
	if err := m.client.SecretsSet(key, value); err != nil {
		return fmt.Errorf("store secret %q: %w", key, err)
	}
	return nil
}

// GetSecret retrieves a secret from the in-memory session cache first, falling back
// to the host OS Keychain when allowKeychain is true.
func (m *Manager) GetSecret(dsID, field string, allowKeychain bool) (string, bool, error) {
	if m == nil {
		return "", false, nil
	}
	var err error
	dsID, err = validateSecretDSID(dsID)
	if err != nil {
		return "", false, err
	}
	field = strings.TrimSpace(field)
	if field == "" {
		return "", false, nil
	}

	m.mu.RLock()
	if fields, ok := m.cache[dsID]; ok {
		if val, found := fields[field]; found && val != "" {
			m.mu.RUnlock()
			return val, true, nil
		}
	}
	m.mu.RUnlock()

	if !allowKeychain || m.client == nil {
		return "", false, nil
	}
	resp, err := m.client.SecretsGet(Key(dsID, field))
	if err != nil {
		return "", false, fmt.Errorf("read secret %q: %w", Key(dsID, field), err)
	}
	if !resp.Found {
		return "", false, nil
	}
	return resp.Value, true, nil
}

// SaveCredentials stores non-empty fields in creds into the session cache and,
// when savePassword is true, into the host OS Keychain. When savePassword is false,
// previously persisted keychain entries for all credential fields of dsID (including
// ssl_key_passphrase) are removed so credentials are not retained.
func (m *Manager) SaveCredentials(dsID string, creds model.Credentials, savePassword bool) error {
	if m == nil {
		return errors.New("secrets manager is nil")
	}
	var err error
	dsID, err = validateSecretDSID(dsID)
	if err != nil {
		return err
	}

	pairs := []struct {
		field string
		value string
	}{
		{FieldPassword, creds.Password},
		{FieldSSHPassword, creds.SSHPassword},
		{FieldSSHPassphrase, creds.SSHPassphrase},
	}

	var firstErr error
	for _, p := range pairs {
		if p.value != "" {
			if err := m.SetSecret(dsID, p.field, p.value, savePassword); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if !savePassword && m.client != nil {
			// Ensure stale persisted entries are purged whenever SavePassword is disabled.
			_ = m.client.SecretsDelete(Key(dsID, p.field))
		}
	}
	if !savePassword && m.client != nil {
		_ = m.client.SecretsDelete(Key(dsID, FieldSSLKeyPassphrase))
	}
	return firstErr
}

// LoadCredentials resolves runtime credentials for dsID from session cache and
// (when savePassword is true) OS Keychain.
func (m *Manager) LoadCredentials(dsID string, savePassword bool) (model.Credentials, error) {
	if m == nil {
		return model.Credentials{}, nil
	}
	var creds model.Credentials
	var firstErr error

	if v, ok, err := m.GetSecret(dsID, FieldPassword, savePassword); err != nil {
		firstErr = err
	} else if ok {
		creds.Password = v
	}
	if v, ok, err := m.GetSecret(dsID, FieldSSHPassword, savePassword); err != nil && firstErr == nil {
		firstErr = err
	} else if ok {
		creds.SSHPassword = v
	}
	if v, ok, err := m.GetSecret(dsID, FieldSSHPassphrase, savePassword); err != nil && firstErr == nil {
		firstErr = err
	} else if ok {
		creds.SSHPassphrase = v
	}
	return creds, firstErr
}

// DeleteDataSource removes all cached and OS Keychain secrets associated with dsID.
func (m *Manager) DeleteDataSource(dsID string) error {
	if m == nil {
		return nil
	}
	var err error
	dsID, err = validateSecretDSID(dsID)
	if err != nil {
		return err
	}
	m.ClearSession(dsID)

	if m.client == nil {
		return nil
	}
	var firstErr error
	for _, field := range allFields {
		if err := m.client.SecretsDelete(Key(dsID, field)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ClearSession wipes ephemeral in-memory secrets for dsID (called on Disconnect).
func (m *Manager) ClearSession(dsID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.cache, strings.TrimSpace(dsID))
	m.mu.Unlock()
}

// ClearAllSessions wipes all ephemeral in-memory secrets (called on Deactivate).
func (m *Manager) ClearAllSessions() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clear(m.cache)
	m.mu.Unlock()
}
