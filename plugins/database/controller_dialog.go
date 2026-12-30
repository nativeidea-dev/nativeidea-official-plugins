package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	redisdrv "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver/redis"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/secrets"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/store"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/tunnel"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/ui"
)

func (c *databaseController) openDataSourceDialog(existingID string) {
	msg := c.messages()

	cfg := model.DataSourceConfig{
		Engine: model.EnginePostgres,
		Scope:  model.ScopeProject,
		TxMode: model.TxModeAuto,
	}
	if existingID != "" {
		if existing, ok := c.getDataSource(existingID); ok {
			cfg = existing
		}
	}
	cfg.ApplyDefaults()

	profiles, _ := tunnel.ListIDEProfiles(c.client)
	keychainAvail := c.secrets.Available()

	req := ui.BuildDataSourceDialog(cfg, profiles, keychainAvail, msg)
	_, _ = c.client.ShowModalDialog(req, func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID == ui.DialogBtnCancel {
			return nil
		}

		switch res.ButtonID {
		case ui.DialogBtnImportURL:
			c.handleDialogImportURL(res.Values)
			return nil

		case ui.DialogBtnPickFile:
			c.handleDialogPickFile(res.Values)
			return nil

		case ui.DialogBtnTestConn:
			c.handleDialogTestConnection(existingID, res.Values)
			return nil

		case ui.DialogBtnSave:
			c.handleDialogSave(existingID, res.Values)
			return nil
		}
		return nil
	})
}

func (c *databaseController) handleDialogImportURL(values map[string]any) {
	msg := c.messages()
	rawURL, _ := values["connection_url"].(string)
	parsed, err := store.ParseConnectionURL(rawURL)
	if err != nil {
		_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
			ID: ui.DialogIDDataSource,
			StatusBanner: &pluginapi.ModalStatusBanner{
				Severity: pluginapi.SeverityError,
				Text:     msg.T(i18n.KeyDialogURLImportFailed, err.Error()),
			},
		})
		return
	}

	fieldUpdates := map[string]any{
		"engine":         string(parsed.Config.Engine),
		"host":           parsed.Config.Host,
		"port":           parsed.Config.Port,
		"database":       parsed.Config.Database,
		"file_path":      parsed.Config.FilePath,
		"username":       parsed.Config.Username,
		"password":       parsed.Password,
		"read_only":      parsed.Config.ReadOnly,
		"ssl_mode":       parsed.Config.SSL.Mode,
		"ssl_ca_path":    parsed.Config.SSL.CAPath,
		"ssl_cert_path":  parsed.Config.SSL.CertPath,
		"ssl_key_path":   parsed.Config.SSL.KeyPath,
		"connection_url": "", // Clear raw URL so credentials do not linger in the input field.
	}
	if curName, _ := values["name"].(string); strings.TrimSpace(curName) == "" && parsed.Config.Name != "" {
		fieldUpdates["name"] = parsed.Config.Name
	}

	_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
		ID:          ui.DialogIDDataSource,
		FieldValues: fieldUpdates,
		StatusBanner: &pluginapi.ModalStatusBanner{
			Severity: pluginapi.SeveritySuccess,
			Text:     msg.T(i18n.KeyDialogURLImported, parsed.Source),
		},
	})
}

func (c *databaseController) handleDialogPickFile(values map[string]any) {
	engine := strings.ToLower(strings.TrimSpace(fmt.Sprint(values["engine"])))
	targetField := "file_path"
	title := "Select SQLite Database File"
	filters := []pluginapi.FileDialogFilter{
		{Name: "SQLite Databases", Extensions: []string{"db", "sqlite", "sqlite3"}},
	}
	if engine != string(model.EngineSQLite) {
		if sshEnabled, _ := values["ssh_enabled"].(bool); sshEnabled {
			targetField = "ssh_key_path"
			title = "Select SSH Private Key"
			filters = []pluginapi.FileDialogFilter{{Name: "Private Keys", Extensions: []string{"pem", "key", "pub"}}}
		} else {
			targetField = "ssl_ca_path"
			title = "Select SSL CA Certificate"
			filters = []pluginapi.FileDialogFilter{{Name: "Certificates", Extensions: []string{"pem", "crt", "cer"}}}
		}
	}

	_, _ = c.client.PickFiles(pluginapi.PickFilesRequest{
		Title:   title,
		Filters: filters,
	}, func(pickRes pluginapi.PickFilesResult) error {
		if pickRes.Cancelled || len(pickRes.Paths) == 0 {
			return nil
		}
		_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
			ID: ui.DialogIDDataSource,
			FieldValues: map[string]any{
				targetField: pickRes.Paths[0],
			},
		})
		return nil
	})
}

func (c *databaseController) handleDialogTestConnection(existingID string, values map[string]any) {
	msg := c.messages()
	testID := existingID
	if testID == "" {
		testID = "test-temp"
	}

	cfg, creds, _, err := ui.ParseDataSourceDialogValues(testID, values)
	if err != nil {
		_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
			ID: ui.DialogIDDataSource,
			StatusBanner: &pluginapi.ModalStatusBanner{
				Severity: pluginapi.SeverityError,
				Text:     msg.T(i18n.KeyErrInvalidConfig, err.Error()),
			},
		})
		return
	}

	// If editing an existing data source and password field was left blank, reuse saved credentials.
	if existingID != "" {
		savedCreds, _ := c.secrets.LoadCredentials(existingID, cfg.SavePassword)
		if creds.Password == "" {
			creds.Password = savedCreds.Password
		}
		if creds.SSHPassword == "" {
			creds.SSHPassword = savedCreds.SSHPassword
		}
		if creds.SSHPassphrase == "" {
			creds.SSHPassphrase = savedCreds.SSHPassphrase
		}
	}

	_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
		ID: ui.DialogIDDataSource,
		StatusBanner: &pluginapi.ModalStatusBanner{
			Severity: pluginapi.SeverityInfo,
			Text:     "Testing connection...",
			Loading:  true,
		},
		ButtonDisabled: map[string]bool{
			ui.DialogBtnTestConn: true,
		},
	})

	c.goAsync(func(ctx context.Context) {
		timeout := time.Duration(cfg.QueryTimeoutSec) * time.Second
		if timeout <= 0 || timeout > 30*time.Second {
			timeout = 15 * time.Second
		}
		testCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		start := time.Now()
		var tun *tunnel.Tunnel
		var dialFn driver.DialFunc
		var testErr error
		var info *driver.ServerInfo

		if cfg.SSH.Enabled {
			tun, testErr = tunnel.Open(testCtx, tunnel.OpenOptions{
				Client:      c.client,
				Config:      cfg.SSH,
				Credentials: creds,
				RemoteHost:  cfg.Host,
				RemotePort:  cfg.Port,
				Timeout:     timeout,
			})
			if testErr == nil {
				defer tun.Close()
				dialFn = tun.DialContext()
			}
		}

		if testErr == nil {
			var sess driver.Session
			sess, testErr = c.registry.Open(testCtx, driver.ConnectOptions{
				Config:      cfg,
				Credentials: creds,
				DialContext: dialFn,
			})
			if testErr == nil {
				defer sess.Close()
				info, testErr = sess.TestConnection(testCtx)
			}
		}

		elapsedMs := time.Since(start).Milliseconds()
		banner := &pluginapi.ModalStatusBanner{}
		if testErr != nil {
			banner.Severity = pluginapi.SeverityError
			banner.Text = msg.T(i18n.KeyDialogTestFailed, testErr.Error())
		} else {
			ver := "OK"
			if info != nil && info.Version != "" {
				ver = info.Version
			}
			banner.Severity = pluginapi.SeveritySuccess
			banner.Text = fmt.Sprintf("%s (%dms)", msg.T(i18n.KeyDialogTestSuccess, cfg.Engine.DisplayName(), ver), elapsedMs)
		}

		_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
			ID:           ui.DialogIDDataSource,
			StatusBanner: banner,
			ButtonDisabled: map[string]bool{
				ui.DialogBtnTestConn: false,
			},
		})
	})
}

func (c *databaseController) handleDialogSave(existingID string, values map[string]any) {
	msg := c.messages()
	id := existingID
	if id == "" {
		seq := c.dsSeq.Add(1)
		id = fmt.Sprintf("ds-%d-%d", time.Now().UnixMilli(), seq)
	}

	cfg, creds, sslKeyPass, err := ui.ParseDataSourceDialogValues(id, values)
	if err != nil {
		_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
			ID: ui.DialogIDDataSource,
			StatusBanner: &pluginapi.ModalStatusBanner{
				Severity: pluginapi.SeverityError,
				Text:     msg.T(i18n.KeyErrInvalidConfig, err.Error()),
			},
		})
		return
	}

	if c.store != nil {
		if err := c.store.UpsertDataSource(cfg); err != nil {
			_ = c.client.UpdateModalDialog(pluginapi.UpdateModalDialogRequest{
				ID: ui.DialogIDDataSource,
				StatusBanner: &pluginapi.ModalStatusBanner{
					Severity: pluginapi.SeverityError,
					Text:     err.Error(),
				},
			})
			return
		}
	}

	// Synchronously detach any previous active connection before updating credentials/config,
	// then close only the detached handle in the background without clearing newly saved session secrets.
	var detachedConn *activeConnection
	if existingID != "" {
		detachedConn = c.detachConnection(existingID)
	}
	if detachedConn != nil {
		oldConn := detachedConn
		c.goAsync(func(_ context.Context) {
			closeActiveConnection(oldConn)
		})
	}

	if err := c.secrets.SaveCredentials(cfg.ID, creds, cfg.SavePassword); err != nil {
		c.showErrorBalloon(err.Error())
	}
	if sslKeyPass != "" {
		if err := c.secrets.SetSecret(cfg.ID, secrets.FieldSSLKeyPassphrase, sslKeyPass, cfg.SavePassword); err != nil {
			c.showErrorBalloon(err.Error())
		}
	}

	c.mu.Lock()
	replaced := false
	for i := range c.dataSources {
		if c.dataSources[i].ID == cfg.ID {
			c.dataSources[i] = cfg
			replaced = true
			break
		}
	}
	if !replaced {
		c.dataSources = append(c.dataSources, cfg)
	}
	prevActive := c.activeDSID
	c.activeDSID = cfg.ID
	c.explorerSelected = ui.EncodeExplorerNodeID(ui.ExplorerNodeRef{
		Kind:         ui.NodeKindDataSource,
		DataSourceID: cfg.ID,
	})
	c.mu.Unlock()

	_ = c.client.CloseModalDialog(ui.DialogIDDataSource)
	c.refreshExplorer()
	c.refreshStatusBar()
	c.refreshSQLToolbar("")
	if detachedConn != nil {
		c.emitSchemaChange(pluginapi.DatabaseEventDataSourceDisconnected, cfg.ID, "", "")
	}
	if prevActive != cfg.ID {
		c.emitSchemaChange(pluginapi.DatabaseEventActiveDataSourceChanged, cfg.ID, "", "")
	}
	c.showInfoBalloon(msg.T(i18n.KeyNotifySaved, cfg.Name), pluginapi.SeveritySuccess)
}

func (c *databaseController) confirmDeleteDataSource(dsID string) {
	ds, ok := c.getDataSource(dsID)
	if !ok {
		return
	}
	msg := c.messages()
	_, _ = c.client.ShowModalDialog(pluginapi.ShowModalDialogRequest{
		ID:      ui.DialogIDConfirmDelDS,
		Title:   msg.T(i18n.KeyExplorerDelete),
		Message: msg.T(i18n.KeySafetyDeleteDataSource, ds.Name),
		Width:   440,
		Buttons: []pluginapi.ModalDialogButton{
			{ID: ui.DialogBtnCancel, Label: msg.T(i18n.KeyDialogBtnCancel)},
			{ID: "delete", Label: msg.T(i18n.KeyExplorerDelete), Danger: true},
		},
	}, func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID != "delete" {
			return nil
		}
		c.goAsync(func(_ context.Context) {
			c.disconnectDataSource(dsID)
			if c.store != nil {
				_ = c.store.DeleteDataSource(dsID)
				_ = c.store.DeleteSchemaCache(dsID)
			}
			_ = c.secrets.DeleteDataSource(dsID)

			var newActive string
			c.mu.Lock()
			kept := make([]model.DataSourceConfig, 0, len(c.dataSources))
			for _, item := range c.dataSources {
				if item.ID != dsID {
					kept = append(kept, item)
				}
			}
			c.dataSources = kept
			delete(c.catalogs, dsID)
			for k := range c.redisPages {
				if strings.HasPrefix(k, dsID+":") {
					delete(c.redisPages, k)
				}
			}
			if c.activeDSID == dsID {
				c.activeDSID = ""
				if len(kept) > 0 {
					c.activeDSID = kept[0].ID
					newActive = c.activeDSID
				}
			}
			c.mu.Unlock()

			c.refreshExplorer()
			c.refreshStatusBar()
			c.refreshSQLToolbar("")
			c.emitSchemaChange(pluginapi.DatabaseEventDataSourceRemoved, dsID, "", "")
			if newActive != "" {
				c.emitSchemaChange(pluginapi.DatabaseEventActiveDataSourceChanged, newActive, "", "")
			}
			c.showInfoBalloon(msg.T(i18n.KeyNotifyDeleted, ds.Name), pluginapi.SeverityInfo)
		})
		return nil
	})
}

func (c *databaseController) openRedisTTLDialog(dsID, dbName, key string) {
	ds, ok := c.getDataSource(dsID)
	if !ok {
		return
	}
	msg := c.messages()
	if ds.ReadOnly {
		c.showInfoBalloon(msg.T(i18n.KeyRedisReadOnlyBlocked, ds.Name), pluginapi.SeverityWarning)
		return
	}

	defaultTTL := -1
	tabID := tableEditorTabID(dsID, dbName, key)
	c.mu.RLock()
	if tab, exists := c.tableTabs[tabID]; exists && tab.RedisKeyMeta != nil {
		defaultTTL = int(tab.RedisKeyMeta.TTLSeconds)
	}
	c.mu.RUnlock()

	_, _ = c.client.ShowModalDialog(pluginapi.ShowModalDialogRequest{
		ID:      ui.DialogIDRedisTTL,
		Title:   msg.T(i18n.KeyRedisTTLDialogTitle),
		Message: fmt.Sprintf("%s (%s)", key, dbName),
		Width:   440,
		Fields: []pluginapi.SettingsField{
			{
				Key:     "ttl_seconds",
				Type:    pluginapi.FieldNumber,
				Label:   msg.T(i18n.KeyRedisTTLFieldLabel),
				Default: defaultTTL,
				Min:     -1,
				Max:     315360000,
				Step:    10,
			},
		},
		Buttons: []pluginapi.ModalDialogButton{
			{ID: ui.DialogBtnCancel, Label: msg.T(i18n.KeyDialogBtnCancel)},
			{ID: ui.DialogBtnSave, Label: msg.T(i18n.KeyDialogBtnSave), Primary: true},
		},
	}, func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID != ui.DialogBtnSave {
			return nil
		}
		var ttl int64 = -1
		switch v := res.Values["ttl_seconds"].(type) {
		case float64:
			ttl = int64(v)
		case int:
			ttl = int64(v)
		case int64:
			ttl = v
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				ttl = n
			}
		}
		c.runWithTrustCheck(dsID, func() {
			c.goAsync(func(ctx context.Context) {
				sess, _, err := c.ensureSession(ctx, dsID)
				if err != nil {
					c.showErrorBalloon(err.Error())
					return
				}
				rs, ok := sess.(*redisdrv.Session)
				if !ok {
					return
				}
				dbIdx, err := redisdrv.ParseDBIndex(dbName)
				if err != nil {
					c.showErrorBalloon(err.Error())
					return
				}
				if err := rs.SetTTL(ctx, dbIdx, key, ttl); err != nil {
					c.showErrorBalloon(err.Error())
					return
				}
				c.showInfoBalloon(msg.T(i18n.KeyRedisTTLUpdated, key), pluginapi.SeveritySuccess)
				c.mu.RLock()
				_, open := c.tableTabs[tabID]
				c.mu.RUnlock()
				if open {
					c.loadTableTabPage(ctx, tabID)
				}
			})
		})
		return nil
	})
}

func (c *databaseController) confirmDeleteRedisKey(dsID, dbName, key string) {
	ds, ok := c.getDataSource(dsID)
	if !ok {
		return
	}
	msg := c.messages()
	if ds.ReadOnly {
		c.showInfoBalloon(msg.T(i18n.KeyRedisReadOnlyBlocked, ds.Name), pluginapi.SeverityWarning)
		return
	}

	body := msg.T(i18n.KeyRedisConfirmDeleteKey, key, dbName)
	if ds.ColorTag == model.ColorTagProd {
		body = msg.T(i18n.KeySafetyDestructiveProd, ds.Name) + "\n\n" + body
	}

	_, _ = c.client.ShowModalDialog(pluginapi.ShowModalDialogRequest{
		ID:      ui.DialogIDConfirmDelKey,
		Title:   msg.T(i18n.KeyRedisDeleteKey),
		Message: body,
		Width:   460,
		Buttons: []pluginapi.ModalDialogButton{
			{ID: ui.DialogBtnCancel, Label: msg.T(i18n.KeyDialogBtnCancel)},
			{ID: "delete_key", Label: msg.T(i18n.KeyRedisDeleteKey), Danger: true},
		},
	}, func(res pluginapi.ModalDialogResult) error {
		if res.Cancelled || res.ButtonID != "delete_key" {
			return nil
		}
		c.runWithTrustCheck(dsID, func() {
			c.goAsync(func(ctx context.Context) {
				sess, _, err := c.ensureSession(ctx, dsID)
				if err != nil {
					c.showErrorBalloon(err.Error())
					return
				}
				rs, ok := sess.(*redisdrv.Session)
				if !ok {
					return
				}
				dbIdx, err := redisdrv.ParseDBIndex(dbName)
				if err != nil {
					c.showErrorBalloon(err.Error())
					return
				}
				if _, err := rs.DeleteKey(ctx, dbIdx, key); err != nil {
					c.showErrorBalloon(err.Error())
					return
				}

				// Remove deleted key from cached Explorer page and close any open key tab.
				pageKey := dsID + ":" + dbName
				tabID := tableEditorTabID(dsID, dbName, key)
				var closeTab bool
				c.mu.Lock()
				if page := c.redisPages[pageKey]; page != nil {
					kept := make([]redisdrv.KeyMeta, 0, len(page.Keys))
					for _, km := range page.Keys {
						if km.Key != key {
							kept = append(kept, km)
						}
					}
					page.Keys = kept
				}
				if _, open := c.tableTabs[tabID]; open {
					delete(c.tableTabs, tabID)
					closeTab = true
				}
				c.mu.Unlock()

				if closeTab && c.client != nil {
					_ = c.client.CloseEditorTab(tabID)
				}
				c.refreshExplorer()
				c.showInfoBalloon(msg.T(i18n.KeyRedisKeyDeleted, key), pluginapi.SeverityInfo)
			})
		})
		return nil
	})
}
