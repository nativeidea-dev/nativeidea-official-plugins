package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

const (
	defaultSSHDialTimeout = 15 * time.Second
	maxSSHPrivateKeyBytes = 1 << 20 // 1 MiB cap on SSH private key files
)

// OpenOptions configures opening an SSH tunnel in either ide_profile or standalone mode.
type OpenOptions struct {
	Client          *pluginapi.Client
	Config          model.SSHConfig
	Credentials     model.Credentials
	RemoteHost      string
	RemotePort      int
	Timeout         time.Duration
	HostKeyCallback ssh.HostKeyCallback // optional explicit override (primarily for tests)
}

// Tunnel represents an active local loopback TCP forwarder (either IDE-managed or standalone Go SSH).
type Tunnel struct {
	mode      string
	localAddr string

	// IDE profile mode fields.
	client   *pluginapi.Client
	tunnelID string
	handle   pluginapi.Handle

	// Standalone mode fields.
	sshClient *ssh.Client
	listener  net.Listener
	agentConn net.Conn
	connMu    sync.Mutex
	closed    bool
	conns     map[net.Conn]struct{}
	wg        sync.WaitGroup

	closeOnce sync.Once
	closeErr  error
}

// ListIDEProfiles fetches SSH profiles configured in the NativeIDEA host via nativeidea.ssh.v1.
func ListIDEProfiles(client *pluginapi.Client) ([]pluginapi.SSHProfileInfo, error) {
	if client == nil {
		return nil, errors.New("plugin client is required to list IDE SSH profiles")
	}
	resp, err := client.ListSSHProfiles()
	if err != nil {
		return nil, fmt.Errorf("list IDE SSH profiles: %w", err)
	}
	return resp.Profiles, nil
}

// Open opens an SSH tunnel according to opts.Config.Mode ("ide_profile" or "standalone").
func Open(ctx context.Context, opts OpenOptions) (*Tunnel, error) {
	if !opts.Config.Enabled {
		return nil, errors.New("ssh tunnel is not enabled")
	}
	remoteHost := strings.TrimSpace(opts.RemoteHost)
	if remoteHost == "" || opts.RemotePort <= 0 || opts.RemotePort > 65535 {
		return nil, fmt.Errorf("invalid remote tunnel target %s:%d", opts.RemoteHost, opts.RemotePort)
	}
	mode := strings.TrimSpace(opts.Config.Mode)
	if mode == "" {
		mode = model.SSHModeStandalone
	}

	switch mode {
	case model.SSHModeIDEProfile:
		return openIDEProfileTunnel(opts, remoteHost)
	case model.SSHModeStandalone:
		return openStandaloneTunnel(ctx, opts, remoteHost)
	default:
		return nil, fmt.Errorf("unsupported ssh tunnel mode %q", mode)
	}
}

func openIDEProfileTunnel(opts OpenOptions, remoteHost string) (*Tunnel, error) {
	if opts.Client == nil {
		return nil, errors.New("plugin client is required for ide_profile SSH tunnel")
	}
	profileID := strings.TrimSpace(opts.Config.ProfileID)
	if profileID == "" {
		return nil, errors.New("ssh profileId is required for ide_profile mode")
	}
	resp, err := opts.Client.OpenSSHTunnel(pluginapi.SSHOpenTunnelRequest{
		ProfileID:  profileID,
		RemoteHost: remoteHost,
		RemotePort: opts.RemotePort,
	})
	if err != nil {
		return nil, fmt.Errorf("open IDE SSH tunnel (profile %q): %w", profileID, err)
	}
	localAddr := strings.TrimSpace(resp.LocalAddr)
	if localAddr == "" && resp.LocalPort > 0 {
		host := strings.TrimSpace(resp.LocalHost)
		if host == "" {
			host = "127.0.0.1"
		}
		localAddr = net.JoinHostPort(host, strconv.Itoa(resp.LocalPort))
	}
	if localAddr == "" {
		_ = opts.Client.CloseSSHTunnel(pluginapi.SSHCloseTunnelRequest{
			TunnelID: resp.TunnelID,
			Handle:   resp.Handle,
		})
		return nil, errors.New("IDE SSH tunnel returned empty local address")
	}
	return &Tunnel{
		mode:      model.SSHModeIDEProfile,
		localAddr: localAddr,
		client:    opts.Client,
		tunnelID:  resp.TunnelID,
		handle:    resp.Handle,
	}, nil
}

func openStandaloneTunnel(ctx context.Context, opts OpenOptions, remoteHost string) (*Tunnel, error) {
	cfg := opts.Config
	sshHost := strings.TrimSpace(cfg.Host)
	if sshHost == "" {
		return nil, errors.New("ssh host is required for standalone tunnel")
	}
	sshPort := cfg.Port
	if sshPort <= 0 {
		sshPort = 22
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultSSHDialTimeout
	}

	hostKeyCB, err := resolveHostKeyCallback(cfg, opts.HostKeyCallback)
	if err != nil {
		return nil, err
	}

	authMethods, agentConn, err := buildAuthMethods(cfg, opts.Credentials)
	if err != nil {
		return nil, err
	}
	closeAgent := func() {
		if agentConn != nil {
			_ = agentConn.Close()
		}
	}

	sshCfg := &ssh.ClientConfig{
		User:            strings.TrimSpace(cfg.User),
		Auth:            authMethods,
		HostKeyCallback: hostKeyCB,
		Timeout:         timeout,
	}

	sshAddr := net.JoinHostPort(sshHost, strconv.Itoa(sshPort))
	dialer := &net.Dialer{Timeout: timeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", sshAddr)
	if err != nil {
		closeAgent()
		return nil, fmt.Errorf("dial ssh server %s: %w", sshAddr, err)
	}

	// Bound the SSH handshake by both wall-clock deadline and context cancellation.
	_ = rawConn.SetDeadline(time.Now().Add(timeout))
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = rawConn.Close()
		case <-done:
		}
	}()
	c, chans, reqs, err := ssh.NewClientConn(rawConn, sshAddr, sshCfg)
	close(done)
	if err != nil {
		_ = rawConn.Close()
		closeAgent()
		return nil, fmt.Errorf("ssh handshake with %s failed: %w", sshAddr, err)
	}
	_ = rawConn.SetDeadline(time.Time{})
	sshClient := ssh.NewClient(c, chans, reqs)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = sshClient.Close()
		closeAgent()
		return nil, fmt.Errorf("listen local loopback forwarder: %w", err)
	}

	t := &Tunnel{
		mode:      model.SSHModeStandalone,
		localAddr: ln.Addr().String(),
		sshClient: sshClient,
		listener:  ln,
		agentConn: agentConn,
		conns:     make(map[net.Conn]struct{}),
	}

	remoteTarget := net.JoinHostPort(remoteHost, strconv.Itoa(opts.RemotePort))
	t.wg.Add(1)
	go t.acceptLoop(remoteTarget)
	return t, nil
}

func resolveHostKeyCallback(cfg model.SSHConfig, override ssh.HostKeyCallback) (ssh.HostKeyCallback, error) {
	if override != nil {
		return override, nil
	}
	khPath := strings.TrimSpace(cfg.KnownHostsPath)
	if khPath == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return nil, errors.New("known_hosts path is required for strict SSH host-key verification")
		}
		khPath = filepath.Join(home, ".ssh", "known_hosts")
	}
	if _, err := os.Stat(khPath); err != nil {
		return nil, fmt.Errorf("known_hosts file %q is unavailable (refusing unverified SSH host key): %w", khPath, err)
	}
	cb, err := knownhosts.New(khPath)
	if err != nil {
		return nil, fmt.Errorf("parse known_hosts %q: %w", khPath, err)
	}
	return cb, nil
}

func buildAuthMethods(cfg model.SSHConfig, creds model.Credentials) ([]ssh.AuthMethod, net.Conn, error) {
	authType := strings.ToLower(strings.TrimSpace(cfg.AuthType))
	if authType == "" {
		switch {
		case strings.TrimSpace(cfg.KeyPath) != "":
			authType = model.SSHAuthKey
		case creds.SSHPassword != "":
			authType = model.SSHAuthPassword
		default:
			authType = model.SSHAuthAgent
		}
	}

	switch authType {
	case model.SSHAuthPassword:
		if creds.SSHPassword == "" {
			return nil, nil, errors.New("ssh password is required for password authentication")
		}
		return []ssh.AuthMethod{ssh.Password(creds.SSHPassword)}, nil, nil

	case model.SSHAuthKey:
		keyPath := strings.TrimSpace(cfg.KeyPath)
		if keyPath == "" {
			return nil, nil, errors.New("ssh private key path is required for key authentication")
		}
		keyBytes, err := readRegularBoundedFile(keyPath, maxSSHPrivateKeyBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("read ssh private key %q: %w", keyPath, err)
		}
		signer, err := ssh.ParsePrivateKey(keyBytes)
		if err != nil {
			var missing *ssh.PassphraseMissingError
			if errors.As(err, &missing) {
				if creds.SSHPassphrase == "" {
					return nil, nil, errors.New("ssh key passphrase is required to decrypt private key")
				}
				signer, err = ssh.ParsePrivateKeyWithPassphrase(keyBytes, []byte(creds.SSHPassphrase))
			}
			if err != nil {
				return nil, nil, fmt.Errorf("parse ssh private key %q: %w", keyPath, err)
			}
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil, nil

	case model.SSHAuthAgent:
		sock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK"))
		if sock == "" {
			return nil, nil, errors.New("SSH_AUTH_SOCK is not set for ssh-agent authentication")
		}
		conn, err := net.Dial("unix", sock)
		if err != nil {
			return nil, nil, fmt.Errorf("connect to ssh-agent: %w", err)
		}
		ag := agent.NewClient(conn)
		return []ssh.AuthMethod{ssh.PublicKeysCallback(ag.Signers)}, conn, nil

	default:
		return nil, nil, fmt.Errorf("unsupported ssh auth type %q", cfg.AuthType)
	}
}

func (t *Tunnel) acceptLoop(remoteTarget string) {
	defer t.wg.Done()
	for {
		localConn, err := t.listener.Accept()
		if err != nil {
			return
		}
		if !t.trackConn(localConn) {
			return
		}
		t.wg.Add(1)
		go t.forwardConn(localConn, remoteTarget)
	}
}

func (t *Tunnel) forwardConn(localConn net.Conn, remoteTarget string) {
	defer t.wg.Done()
	defer t.untrackAndClose(localConn)

	remoteConn, err := t.sshClient.Dial("tcp", remoteTarget)
	if err != nil {
		return
	}
	if !t.trackConn(remoteConn) {
		return
	}
	defer t.untrackAndClose(remoteConn)

	var copyWG sync.WaitGroup
	copyWG.Add(2)

	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(remoteConn, localConn)
		if cw, ok := remoteConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(localConn, remoteConn)
		if cw, ok := localConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()

	copyWG.Wait()
}

func (t *Tunnel) trackConn(c net.Conn) bool {
	t.connMu.Lock()
	if t.closed {
		t.connMu.Unlock()
		_ = c.Close()
		return false
	}
	t.conns[c] = struct{}{}
	t.connMu.Unlock()
	return true
}

func (t *Tunnel) untrackAndClose(c net.Conn) {
	t.connMu.Lock()
	delete(t.conns, c)
	t.connMu.Unlock()
	_ = c.Close()
}

func readRegularBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds maximum size of %d bytes", maxBytes)
	}
	return data, nil
}

// Mode returns the tunnel mode ("ide_profile" or "standalone").
func (t *Tunnel) Mode() string { return t.mode }

// LocalAddr returns the bound local loopback host:port endpoint.
func (t *Tunnel) LocalAddr() string { return t.localAddr }

// DialContext returns a driver.DialFunc routing database traffic through the tunnel's
// local loopback endpoint while allowing drivers to keep the original remote host for TLS SNI.
func (t *Tunnel) DialContext() driver.DialFunc {
	addr := t.localAddr
	return func(ctx context.Context, _ string, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}
}

// Close deterministically closes the SSH tunnel, releases listeners/host handles,
// and waits for all standalone forwarding goroutines to exit.
func (t *Tunnel) Close() error {
	if t == nil {
		return nil
	}
	t.closeOnce.Do(func() {
		if t.mode == model.SSHModeIDEProfile {
			if t.client != nil {
				t.closeErr = t.client.CloseSSHTunnel(pluginapi.SSHCloseTunnelRequest{
					TunnelID: t.tunnelID,
					Handle:   t.handle,
				})
			}
			return
		}

		if t.listener != nil {
			_ = t.listener.Close()
		}
		t.connMu.Lock()
		t.closed = true
		active := make([]net.Conn, 0, len(t.conns))
		for c := range t.conns {
			active = append(active, c)
			delete(t.conns, c)
		}
		t.connMu.Unlock()
		for _, c := range active {
			_ = c.Close()
		}
		if t.sshClient != nil {
			t.closeErr = t.sshClient.Close()
			_ = t.sshClient.Wait()
		}
		if t.agentConn != nil {
			_ = t.agentConn.Close()
		}
		t.wg.Wait()
	})
	return t.closeErr
}
