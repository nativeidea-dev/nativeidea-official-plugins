package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/secrets"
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

			c.mu.Lock()
			kept := make([]model.DataSourceConfig, 0, len(c.dataSources))
			for _, item := range c.dataSources {
				if item.ID != dsID {
					kept = append(kept, item)
				}
			}
			c.dataSources = kept
			delete(c.catalogs, dsID)
			if c.activeDSID == dsID {
				c.activeDSID = ""
				if len(kept) > 0 {
					c.activeDSID = kept[0].ID
				}
			}
			c.mu.Unlock()

			c.refreshExplorer()
			c.refreshStatusBar()
			c.refreshSQLToolbar("")
			c.showInfoBalloon(msg.T(i18n.KeyNotifyDeleted, ds.Name), pluginapi.SeverityInfo)
		})
		return nil
	})
}
