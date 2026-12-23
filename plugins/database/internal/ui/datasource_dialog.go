package ui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// Stateful Data Sources & Drivers modal dialog identifiers and button IDs.
const (
	DialogIDDataSource     = "nativeidea.database.datasource.dialog"
	DialogBtnImportURL     = "import_url"
	DialogBtnTestConn      = "test_connection"
	DialogBtnPickFile      = "pick_file"
	DialogBtnSave          = "save"
	DialogBtnCancel        = "cancel"
	DialogTabGeneral       = "general"
	DialogTabSSHSSL        = "ssh_ssl"
	DialogTabOptions       = "options"
	DialogIDDMLPreview     = "nativeidea.database.dml_preview.dialog"
	DialogIDConfirmDestr   = "nativeidea.database.confirm_destructive.dialog"
	DialogIDConfirmDelDS   = "nativeidea.database.confirm_delete_ds.dialog"
	DialogIDConfirmDelKey  = "nativeidea.database.confirm_delete_key.dialog"
	DialogIDRedisTTL       = "nativeidea.database.redis_ttl.dialog"
	DialogIDConfirmTrust   = "nativeidea.database.confirm_restricted.dialog"
	DialogIDConfirmDiscard = "nativeidea.database.confirm_discard_edits.dialog"
)

// BuildDataSourceDialog constructs the tabbed stateful Data Sources & Drivers modal dialog.
func BuildDataSourceDialog(
	cfg model.DataSourceConfig,
	sshProfiles []pluginapi.SSHProfileInfo,
	keychainAvailable bool,
	msg i18n.Messages,
) pluginapi.ShowModalDialogRequest {
	cfg.ApplyDefaults()

	profileOptions := make([]string, 0, len(sshProfiles)+1)
	profileOptions = append(profileOptions, "")
	for _, p := range sshProfiles {
		label := p.ID
		if p.Name != "" && p.Name != p.ID {
			label = fmt.Sprintf("%s (%s)", p.ID, p.Name)
		}
		profileOptions = append(profileOptions, label)
	}

	savePwLabel := msg.T(i18n.KeyDialogFieldSavePassword)
	if !keychainAvailable {
		savePwLabel += " (OS Keychain unavailable — session only)"
	}

	generalTab := pluginapi.ModalDialogTab{
		ID:    DialogTabGeneral,
		Title: "General",
		Fields: []pluginapi.SettingsField{
			{
				Key:         "connection_url",
				Type:        pluginapi.FieldString,
				Label:       msg.T(i18n.KeyDialogFieldConnectionURL),
				Placeholder: "postgres://user:pass@host:5432/db | jdbc:mysql://... | rediss://... | DATABASE_URL=...",
			},
			{
				Key:         "name",
				Type:        pluginapi.FieldString,
				Label:       msg.T(i18n.KeyDialogFieldName),
				Placeholder: "Local PostgreSQL",
				Default:     cfg.Name,
			},
			{
				Key:     "engine",
				Type:    pluginapi.FieldSelect,
				Label:   msg.T(i18n.KeyDialogFieldEngine),
				Default: string(cfg.Engine),
				Options: []string{
					string(model.EnginePostgres),
					string(model.EngineMySQL),
					string(model.EngineSQLite),
					string(model.EngineRedis),
				},
			},
			{
				Key:     "scope",
				Type:    pluginapi.FieldSelect,
				Label:   msg.T(i18n.KeyDialogFieldScope),
				Default: cfg.Scope,
				Options: []string{model.ScopeProject, model.ScopeGlobal},
			},
			{
				Key:     "color_tag",
				Type:    pluginapi.FieldSelect,
				Label:   msg.T(i18n.KeyDialogFieldColorTag),
				Default: cfg.ColorTag,
				Options: []string{model.ColorTagNone, model.ColorTagProd, model.ColorTagStaging, model.ColorTagDev, model.ColorTagLocal},
			},
			{
				Key:         "host",
				Type:        pluginapi.FieldString,
				Label:       msg.T(i18n.KeyDialogFieldHost),
				Placeholder: "127.0.0.1",
				Default:     cfg.Host,
			},
			{
				Key:     "port",
				Type:    pluginapi.FieldNumber,
				Label:   msg.T(i18n.KeyDialogFieldPort),
				Default: cfg.Port,
				Min:     0,
				Max:     65535,
				Step:    1,
			},
			{
				Key:         "database",
				Type:        pluginapi.FieldString,
				Label:       msg.T(i18n.KeyDialogFieldDatabase),
				Placeholder: "postgres",
				Default:     cfg.Database,
			},
			{
				Key:         "file_path",
				Type:        pluginapi.FieldFilePath,
				Label:       msg.T(i18n.KeyDialogFieldFilePath),
				Placeholder: "/path/to/app.sqlite",
				Default:     cfg.FilePath,
			},
			{
				Key:         "username",
				Type:        pluginapi.FieldString,
				Label:       msg.T(i18n.KeyDialogFieldUsername),
				Placeholder: "postgres",
				Default:     cfg.Username,
			},
			{
				Key:         "password",
				Type:        pluginapi.FieldPassword,
				Label:       msg.T(i18n.KeyDialogFieldPassword),
				Placeholder: "Leave empty to keep existing",
			},
			{
				Key:     "save_password",
				Type:    pluginapi.FieldBool,
				Label:   savePwLabel,
				Default: cfg.SavePassword && keychainAvailable,
			},
			{
				Key:     "read_only",
				Type:    pluginapi.FieldBool,
				Label:   msg.T(i18n.KeyDialogFieldReadOnly),
				Default: cfg.ReadOnly,
			},
		},
	}

	sshSSLTab := pluginapi.ModalDialogTab{
		ID:    DialogTabSSHSSL,
		Title: "SSH / SSL",
		Fields: []pluginapi.SettingsField{
			{
				Key:     "ssl_mode",
				Type:    pluginapi.FieldSelect,
				Section: msg.T(i18n.KeyDialogSSLSection),
				Label:   msg.T(i18n.KeyDialogSSLMode),
				Default: cfg.SSL.Mode,
				Options: []string{
					model.SSLModeDisable,
					model.SSLModePrefer,
					model.SSLModeRequire,
					model.SSLModeVerifyCA,
					model.SSLModeVerifyFull,
				},
			},
			{
				Key:     "ssl_ca_path",
				Type:    pluginapi.FieldFilePath,
				Section: msg.T(i18n.KeyDialogSSLSection),
				Label:   msg.T(i18n.KeyDialogSSLCAPath),
				Default: cfg.SSL.CAPath,
			},
			{
				Key:     "ssl_cert_path",
				Type:    pluginapi.FieldFilePath,
				Section: msg.T(i18n.KeyDialogSSLSection),
				Label:   msg.T(i18n.KeyDialogSSLCertPath),
				Default: cfg.SSL.CertPath,
			},
			{
				Key:     "ssl_key_path",
				Type:    pluginapi.FieldFilePath,
				Section: msg.T(i18n.KeyDialogSSLSection),
				Label:   msg.T(i18n.KeyDialogSSLKeyPath),
				Default: cfg.SSL.KeyPath,
			},
			{
				Key:     "ssl_key_passphrase",
				Type:    pluginapi.FieldPassword,
				Section: msg.T(i18n.KeyDialogSSLSection),
				Label:   "SSL Private Key Passphrase",
			},
			{
				Key:     "ssh_enabled",
				Type:    pluginapi.FieldBool,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   msg.T(i18n.KeyDialogSSHEnabled),
				Default: cfg.SSH.Enabled,
			},
			{
				Key:     "ssh_mode",
				Type:    pluginapi.FieldSelect,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   msg.T(i18n.KeyDialogSSHMode),
				Default: nonEmptyOr(cfg.SSH.Mode, model.SSHModeIDEProfile),
				Options: []string{model.SSHModeIDEProfile, model.SSHModeStandalone},
			},
			{
				Key:     "ssh_profile_id",
				Type:    pluginapi.FieldSelect,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   msg.T(i18n.KeyDialogSSHProfile),
				Default: cfg.SSH.ProfileID,
				Options: profileOptions,
			},
			{
				Key:         "ssh_host",
				Type:        pluginapi.FieldString,
				Section:     msg.T(i18n.KeyDialogSSHSection),
				Label:       msg.T(i18n.KeyDialogSSHHost),
				Placeholder: "bastion.example.com",
				Default:     cfg.SSH.Host,
			},
			{
				Key:     "ssh_port",
				Type:    pluginapi.FieldNumber,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   msg.T(i18n.KeyDialogSSHPort),
				Default: nonZeroOr(cfg.SSH.Port, 22),
				Min:     1,
				Max:     65535,
				Step:    1,
			},
			{
				Key:     "ssh_user",
				Type:    pluginapi.FieldString,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   msg.T(i18n.KeyDialogSSHUser),
				Default: cfg.SSH.User,
			},
			{
				Key:     "ssh_auth_type",
				Type:    pluginapi.FieldSelect,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   "SSH Authentication",
				Default: nonEmptyOr(cfg.SSH.AuthType, model.SSHAuthKey),
				Options: []string{model.SSHAuthKey, model.SSHAuthPassword, model.SSHAuthAgent},
			},
			{
				Key:     "ssh_key_path",
				Type:    pluginapi.FieldFilePath,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   msg.T(i18n.KeyDialogSSHKeyPath),
				Default: cfg.SSH.KeyPath,
			},
			{
				Key:     "ssh_password",
				Type:    pluginapi.FieldPassword,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   "SSH Password",
			},
			{
				Key:     "ssh_passphrase",
				Type:    pluginapi.FieldPassword,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   "SSH Key Passphrase",
			},
			{
				Key:     "ssh_known_hosts",
				Type:    pluginapi.FieldFilePath,
				Section: msg.T(i18n.KeyDialogSSHSection),
				Label:   msg.T(i18n.KeyDialogSSHKnownHosts),
				Default: cfg.SSH.KnownHostsPath,
			},
		},
	}

	optionsTab := pluginapi.ModalDialogTab{
		ID:    DialogTabOptions,
		Title: "Options",
		Fields: []pluginapi.SettingsField{
			{
				Key:     "tx_mode",
				Type:    pluginapi.FieldSelect,
				Label:   msg.T(i18n.KeyDialogFieldTxMode),
				Default: cfg.TxMode,
				Options: []string{model.TxModeAuto, model.TxModeManual},
			},
			{
				Key:     "default_page_size",
				Type:    pluginapi.FieldNumber,
				Label:   msg.T(i18n.KeyDialogFieldPageSize),
				Default: cfg.DefaultPageSize,
				Min:     10,
				Max:     model.MaxPageSize,
				Step:    50,
			},
			{
				Key:     "query_timeout_sec",
				Type:    pluginapi.FieldNumber,
				Label:   msg.T(i18n.KeyDialogFieldQueryTimeout),
				Default: cfg.QueryTimeoutSec,
				Min:     1,
				Max:     3600,
				Step:    5,
			},
			{
				Key:         "startup_sql",
				Type:        pluginapi.FieldMultiline,
				Label:       msg.T(i18n.KeyDialogFieldStartupSQL),
				Placeholder: "SET search_path TO app, public;",
				Default:     cfg.StartupSQL,
			},
		},
	}

	return pluginapi.ShowModalDialogRequest{
		ID:    DialogIDDataSource,
		Title: msg.T(i18n.KeyDialogDataSourcesTitle),
		Width: 660,
		Tabs:  []pluginapi.ModalDialogTab{generalTab, sshSSLTab, optionsTab},
		Buttons: []pluginapi.ModalDialogButton{
			{ID: DialogBtnImportURL, Label: msg.T(i18n.KeyDialogBtnImportURL), KeepOpen: true},
			{ID: DialogBtnPickFile, Label: "Browse File...", KeepOpen: true},
			{ID: DialogBtnTestConn, Label: msg.T(i18n.KeyDialogBtnTestConnection), KeepOpen: true},
			{ID: DialogBtnCancel, Label: msg.T(i18n.KeyDialogBtnCancel)},
			{ID: DialogBtnSave, Label: msg.T(i18n.KeyDialogBtnSave), Primary: true, KeepOpen: true},
		},
	}
}

// ParseDataSourceDialogValues parses form values from the Data Sources modal into a validated
// DataSourceConfig and ephemeral runtime Credentials (plus optional SSL key passphrase).
func ParseDataSourceDialogValues(id string, values map[string]any) (model.DataSourceConfig, model.Credentials, string, error) {
	engine := model.Engine(strings.ToLower(strings.TrimSpace(strVal(values, "engine"))))
	if engine == "" {
		engine = model.EnginePostgres
	}

	profileID := strings.TrimSpace(strVal(values, "ssh_profile_id"))
	if idx := strings.Index(profileID, " ("); idx > 0 {
		profileID = strings.TrimSpace(profileID[:idx])
	}

	cfg := model.DataSourceConfig{
		ID:              strings.TrimSpace(id),
		Name:            strings.TrimSpace(strVal(values, "name")),
		Engine:          engine,
		Scope:           strings.TrimSpace(strVal(values, "scope")),
		ColorTag:        strings.TrimSpace(strVal(values, "color_tag")),
		Host:            strings.TrimSpace(strVal(values, "host")),
		Port:            intVal(values, "port"),
		Database:        strings.TrimSpace(strVal(values, "database")),
		FilePath:        strings.TrimSpace(strVal(values, "file_path")),
		Username:        strings.TrimSpace(strVal(values, "username")),
		SavePassword:    boolVal(values, "save_password"),
		ReadOnly:        boolVal(values, "read_only"),
		TxMode:          strings.TrimSpace(strVal(values, "tx_mode")),
		DefaultPageSize: intVal(values, "default_page_size"),
		QueryTimeoutSec: intVal(values, "query_timeout_sec"),
		StartupSQL:      strings.TrimSpace(strVal(values, "startup_sql")),
		SSL: model.SSLConfig{
			Mode:     strings.TrimSpace(strVal(values, "ssl_mode")),
			CAPath:   strings.TrimSpace(strVal(values, "ssl_ca_path")),
			CertPath: strings.TrimSpace(strVal(values, "ssl_cert_path")),
			KeyPath:  strings.TrimSpace(strVal(values, "ssl_key_path")),
		},
		SSH: model.SSHConfig{
			Enabled:        boolVal(values, "ssh_enabled"),
			Mode:           strings.TrimSpace(strVal(values, "ssh_mode")),
			ProfileID:      profileID,
			Host:           strings.TrimSpace(strVal(values, "ssh_host")),
			Port:           intVal(values, "ssh_port"),
			User:           strings.TrimSpace(strVal(values, "ssh_user")),
			AuthType:       strings.TrimSpace(strVal(values, "ssh_auth_type")),
			KeyPath:        strings.TrimSpace(strVal(values, "ssh_key_path")),
			KnownHostsPath: strings.TrimSpace(strVal(values, "ssh_known_hosts")),
		},
	}

	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return model.DataSourceConfig{}, model.Credentials{}, "", err
	}

	creds := model.Credentials{
		Password:      strVal(values, "password"),
		SSHPassword:   strVal(values, "ssh_password"),
		SSHPassphrase: strVal(values, "ssh_passphrase"),
	}
	sslKeyPass := strVal(values, "ssl_key_passphrase")
	return cfg, creds, sslKeyPass, nil
}

// BuildDMLPreviewDialog constructs a read-only SQL preview modal for pending grid edits.
func BuildDMLPreviewDialog(previewSQL string, msg i18n.Messages) pluginapi.ShowModalDialogRequest {
	return pluginapi.ShowModalDialogRequest{
		ID:      DialogIDDMLPreview,
		Title:   msg.T(i18n.KeyGridPreviewDML),
		Message: "Review the parameterized SQL statements that will be executed in a single transaction:",
		Width:   640,
		Body: &pluginapi.ViewNode{
			ID:       "dml_preview_code",
			Type:     pluginapi.NodeCode,
			Language: "sql",
			Value:    previewSQL,
			ReadOnly: true,
			MaxLines: 20,
		},
		Buttons: []pluginapi.ModalDialogButton{
			{ID: DialogBtnCancel, Label: msg.T(i18n.KeyDialogBtnCancel)},
			{ID: "submit", Label: msg.T(i18n.KeyGridSubmitEdits), Primary: true},
		},
	}
}

func strVal(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case fmt.Stringer:
		return t.String()
	default:
		return fmt.Sprintf("%v", t)
	}
}

func intVal(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	default:
		return 0
	}
}

func boolVal(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(t))
		return b
	default:
		return false
	}
}

func nonEmptyOr(val, fallback string) string {
	if strings.TrimSpace(val) != "" {
		return val
	}
	return fallback
}

func nonZeroOr(val, fallback int) int {
	if val != 0 {
		return val
	}
	return fallback
}
