package tunnel

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

type mockSSHHost struct {
	mu       sync.Mutex
	profiles []pluginapi.SSHProfileInfo
	opened   []pluginapi.SSHOpenTunnelRequest
	closed   []pluginapi.SSHCloseTunnelRequest
	localLn  net.Listener
}

func (h *mockSSHHost) InvokeHost(service, method string, payload []byte, _ pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if service != pluginapi.ServiceSSH {
		return 0, nil, fmt.Errorf("unexpected service %s", service)
	}
	switch method {
	case pluginapi.MethodSSHListProfiles:
		raw, _ := json.Marshal(pluginapi.SSHListProfilesResponse{Profiles: h.profiles})
		return 0, raw, nil
	case pluginapi.MethodSSHOpenTunnel:
		var req pluginapi.SSHOpenTunnelRequest
		_ = json.Unmarshal(payload, &req)
		h.opened = append(h.opened, req)
		addr := h.localLn.Addr().(*net.TCPAddr)
		raw, _ := json.Marshal(pluginapi.SSHOpenTunnelResponse{
			TunnelID:  "tun-1",
			LocalAddr: addr.String(),
			LocalHost: "127.0.0.1",
			LocalPort: addr.Port,
			Handle:    42,
		})
		return 42, raw, nil
	case pluginapi.MethodSSHCloseTunnel:
		var req pluginapi.SSHCloseTunnelRequest
		_ = json.Unmarshal(payload, &req)
		h.closed = append(h.closed, req)
		return 0, nil, nil
	default:
		return 0, nil, fmt.Errorf("unexpected method %s", method)
	}
}

func TestIDEProfileTunnelLifecycle(t *testing.T) {
	echoLn := startEchoServer(t)
	defer echoLn.Close()

	host := &mockSSHHost{
		profiles: []pluginapi.SSHProfileInfo{
			{ID: "bastion-prod", Name: "Prod Bastion", Host: "bastion.example.com", Port: 22, User: "ops", AuthType: pluginapi.SSHAuthTypeKey},
		},
		localLn: echoLn,
	}
	client := pluginapi.NewClient(host)

	profiles, err := ListIDEProfiles(client)
	if err != nil || len(profiles) != 1 || profiles[0].ID != "bastion-prod" {
		t.Fatalf("ListIDEProfiles: %v %+v", err, profiles)
	}

	tun, err := Open(context.Background(), OpenOptions{
		Client: client,
		Config: model.SSHConfig{
			Enabled:   true,
			Mode:      model.SSHModeIDEProfile,
			ProfileID: "bastion-prod",
		},
		RemoteHost: "db.internal",
		RemotePort: 5432,
	})
	if err != nil {
		t.Fatalf("Open ide_profile tunnel: %v", err)
	}
	if tun.Mode() != model.SSHModeIDEProfile {
		t.Fatalf("mode = %q, want ide_profile", tun.Mode())
	}

	// Verify DialContext reaches the tunneled endpoint.
	conn, err := tun.DialContext()(context.Background(), "tcp", "db.internal:5432")
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	assertEcho(t, conn, "ping-ide-profile")
	_ = conn.Close()

	// Closing twice is idempotent and calls CloseSSHTunnel once.
	if err := tun.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := tun.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if len(host.closed) != 1 || host.closed[0].TunnelID != "tun-1" || host.closed[0].Handle != 42 {
		t.Fatalf("unexpected close calls: %+v", host.closed)
	}
}

func TestStandaloneSSHTunnelPasswordAndEncryptedKeyAndStrictKnownHosts(t *testing.T) {
	echoLn := startEchoServer(t)
	defer echoLn.Close()
	echoAddr := echoLn.Addr().(*net.TCPAddr)

	// Generate server host key and client key (encrypted with passphrase).
	_, serverPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverSigner, err := ssh.NewSignerFromKey(serverPriv)
	if err != nil {
		t.Fatal(err)
	}

	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientPriv)
	if err != nil {
		t.Fatal(err)
	}

	tmpDir := t.TempDir()
	encPEM, err := ssh.MarshalPrivateKeyWithPassphrase(clientPriv, "test", []byte("key-passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	encKeyPath := filepath.Join(tmpDir, "id_ed25519_enc")
	if err := os.WriteFile(encKeyPath, pem.EncodeToMemory(encPEM), 0o600); err != nil {
		t.Fatal(err)
	}

	sshAddr, stopSSH := startTestSSHServer(t, serverSigner, "dbuser", "ssh-pw", clientSigner.PublicKey())
	defer stopSSH()
	sshHost, sshPortStr, _ := net.SplitHostPort(sshAddr)
	sshPort, _ := strconv.Atoi(sshPortStr)

	// 1. Missing/empty known_hosts must be rejected (strict host-key verification).
	emptyKH := filepath.Join(tmpDir, "empty_known_hosts")
	if err := os.WriteFile(emptyKH, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Open(context.Background(), OpenOptions{
		Config: model.SSHConfig{
			Enabled:        true,
			Mode:           model.SSHModeStandalone,
			Host:           sshHost,
			Port:           sshPort,
			User:           "dbuser",
			AuthType:       model.SSHAuthPassword,
			KnownHostsPath: emptyKH,
		},
		Credentials: model.Credentials{SSHPassword: "ssh-pw"},
		RemoteHost:  "127.0.0.1",
		RemotePort:  echoAddr.Port,
	})
	if err == nil {
		t.Fatal("expected unknown host key to be rejected")
	}

	// Write matching known_hosts line for our test SSH server.
	khLine := knownhosts.Line([]string{knownhosts.Normalize(sshAddr)}, serverSigner.PublicKey())
	validKH := filepath.Join(tmpDir, "known_hosts")
	if err := os.WriteFile(validKH, []byte(khLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	baseGoroutines := runtime.NumGoroutine()

	// 2. Password auth with valid known_hosts succeeds and forwards TCP traffic.
	tunPW, err := Open(context.Background(), OpenOptions{
		Config: model.SSHConfig{
			Enabled:        true,
			Mode:           model.SSHModeStandalone,
			Host:           sshHost,
			Port:           sshPort,
			User:           "dbuser",
			AuthType:       model.SSHAuthPassword,
			KnownHostsPath: validKH,
		},
		Credentials: model.Credentials{SSHPassword: "ssh-pw"},
		RemoteHost:  "127.0.0.1",
		RemotePort:  echoAddr.Port,
	})
	if err != nil {
		t.Fatalf("Open standalone password tunnel: %v", err)
	}
	conn, err := tunPW.DialContext()(context.Background(), "tcp", "db.internal:5432")
	if err != nil {
		t.Fatalf("DialContext password tunnel: %v", err)
	}
	assertEcho(t, conn, "hello-over-ssh-password")
	_ = conn.Close()
	if err := tunPW.Close(); err != nil {
		t.Fatalf("Close password tunnel: %v", err)
	}

	// 3. Encrypted private key auth with passphrase succeeds and forwards TCP traffic.
	tunKey, err := Open(context.Background(), OpenOptions{
		Config: model.SSHConfig{
			Enabled:        true,
			Mode:           model.SSHModeStandalone,
			Host:           sshHost,
			Port:           sshPort,
			User:           "dbuser",
			AuthType:       model.SSHAuthKey,
			KeyPath:        encKeyPath,
			KnownHostsPath: validKH,
		},
		Credentials: model.Credentials{SSHPassphrase: "key-passphrase"},
		RemoteHost:  "127.0.0.1",
		RemotePort:  echoAddr.Port,
	})
	if err != nil {
		t.Fatalf("Open standalone key tunnel: %v", err)
	}
	conn2, err := tunKey.DialContext()(context.Background(), "tcp", "db.internal:3306")
	if err != nil {
		t.Fatalf("DialContext key tunnel: %v", err)
	}
	assertEcho(t, conn2, "hello-over-ssh-key")
	_ = conn2.Close()
	if err := tunKey.Close(); err != nil {
		t.Fatalf("Close key tunnel: %v", err)
	}

	// Stop test SSH server & echo server before checking goroutine count so server-side goroutines settle.
	stopSSH()
	_ = echoLn.Close()

	// Allow runtime scheduler a brief moment to settle and verify no goroutine leak.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baseGoroutines+2 {
		t.Fatalf("potential goroutine leak: before=%d after=%d", baseGoroutines, after)
	}
}

func TestStandaloneTunnelKeySizeLimitHandshakeDeadlineAndConcurrentClose(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Oversized (>1 MiB) private key file and directory path must be rejected cleanly.
	bigKey := filepath.Join(tmpDir, "huge_key")
	if err := os.WriteFile(bigKey, bytes.Repeat([]byte("A"), maxSSHPrivateKeyBytes+16), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := buildAuthMethods(model.SSHConfig{AuthType: model.SSHAuthKey, KeyPath: bigKey}, model.Credentials{}); err == nil {
		t.Fatal("expected oversized private key to be rejected")
	}
	if _, _, err := buildAuthMethods(model.SSHConfig{AuthType: model.SSHAuthKey, KeyPath: tmpDir}, model.Credentials{}); err == nil {
		t.Fatal("expected non-regular directory key path to be rejected")
	}

	// 2. Stalled TCP server that never speaks SSH banner must time out within handshake deadline.
	stallLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer stallLn.Close()
	go func() {
		conn, err := stallLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		time.Sleep(3 * time.Second)
	}()
	stallHost, stallPortStr, _ := net.SplitHostPort(stallLn.Addr().String())
	stallPort, _ := strconv.Atoi(stallPortStr)

	start := time.Now()
	_, err = Open(context.Background(), OpenOptions{
		Config: model.SSHConfig{
			Enabled:  true,
			Mode:     model.SSHModeStandalone,
			Host:     stallHost,
			Port:     stallPort,
			User:     "u",
			AuthType: model.SSHAuthPassword,
		},
		Credentials: model.Credentials{SSHPassword: "pw"},
		RemoteHost:  "127.0.0.1",
		RemotePort:  5432,
		Timeout:     200 * time.Millisecond,
		// Test-only callback for the stalled-banner server (no SSH key exchange ever completes).
		HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil },
	})
	if err == nil {
		t.Fatal("expected stalled handshake to fail")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("handshake deadline did not bound stalled server: took %v", elapsed)
	}

	// 3. Concurrent DialContext + Close stress test under -race (verifies no Accept/Close wg.Wait hang).
	echoLn := startEchoServer(t)
	defer echoLn.Close()
	echoAddr := echoLn.Addr().(*net.TCPAddr)

	_, serverPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverSigner, err := ssh.NewSignerFromKey(serverPriv)
	if err != nil {
		t.Fatal(err)
	}
	sshAddr, stopSSH := startTestSSHServer(t, serverSigner, "dbuser", "ssh-pw", serverSigner.PublicKey())
	defer stopSSH()
	sshHost, sshPortStr, _ := net.SplitHostPort(sshAddr)
	sshPort, _ := strconv.Atoi(sshPortStr)

	khLine := knownhosts.Line([]string{knownhosts.Normalize(sshAddr)}, serverSigner.PublicKey())
	validKH := filepath.Join(tmpDir, "kh_stress")
	if err := os.WriteFile(validKH, []byte(khLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tun, err := Open(context.Background(), OpenOptions{
		Config: model.SSHConfig{
			Enabled:        true,
			Mode:           model.SSHModeStandalone,
			Host:           sshHost,
			Port:           sshPort,
			User:           "dbuser",
			AuthType:       model.SSHAuthPassword,
			KnownHostsPath: validKH,
		},
		Credentials: model.Credentials{SSHPassword: "ssh-pw"},
		RemoteHost:  "127.0.0.1",
		RemotePort:  echoAddr.Port,
	})
	if err != nil {
		t.Fatalf("Open stress tunnel: %v", err)
	}

	var dialWG sync.WaitGroup
	for i := 0; i < 16; i++ {
		dialWG.Add(1)
		go func() {
			defer dialWG.Done()
			for j := 0; j < 4; j++ {
				ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
				c, err := tun.DialContext()(ctx, "tcp", "db.internal:5432")
				cancel()
				if err == nil {
					_, _ = c.Write([]byte("x"))
					_ = c.Close()
				}
			}
		}()
	}

	closeDone := make(chan error, 1)
	go func() {
		time.Sleep(15 * time.Millisecond)
		closeDone <- tun.Close()
	}()

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close during concurrent dials: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Tunnel.Close() deadlocked under concurrent Accept/Close load")
	}
	dialWG.Wait()
}

func startEchoServer(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	return ln
}

func assertEcho(t *testing.T, conn net.Conn, msg string) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if string(buf) != msg {
		t.Fatalf("echo = %q, want %q", string(buf), msg)
	}
}

type directTCPIPReq struct {
	DestAddr   string
	DestPort   uint32
	OriginAddr string
	OriginPort uint32
}

func startTestSSHServer(t *testing.T, hostKey ssh.Signer, user, password string, allowedPub ssh.PublicKey) (string, func()) {
	t.Helper()
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == user && string(pass) == password {
				return nil, nil
			}
			return nil, fmt.Errorf("unauthorized")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if c.User() == user && bytes.Equal(key.Marshal(), allowedPub.Marshal()) {
				return nil, nil
			}
			return nil, fmt.Errorf("unauthorized key")
		},
	}
	cfg.AddHostKey(hostKey)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				sConn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sConn.Close()
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					if newChan.ChannelType() != "direct-tcpip" {
						_ = newChan.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					var req directTCPIPReq
					if err := ssh.Unmarshal(newChan.ExtraData(), &req); err != nil {
						_ = newChan.Reject(ssh.Prohibited, "bad payload")
						continue
					}
					targetConn, err := net.DialTimeout("tcp", net.JoinHostPort(req.DestAddr, strconv.Itoa(int(req.DestPort))), 3*time.Second)
					if err != nil {
						_ = newChan.Reject(ssh.ConnectionFailed, err.Error())
						continue
					}
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						_ = targetConn.Close()
						continue
					}
					go ssh.DiscardRequests(chReqs)
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer ch.Close()
						defer targetConn.Close()
						var pipeWG sync.WaitGroup
						pipeWG.Add(2)
						go func() {
							defer pipeWG.Done()
							_, _ = io.Copy(targetConn, ch)
							if cw, ok := targetConn.(interface{ CloseWrite() error }); ok {
								_ = cw.CloseWrite()
							}
						}()
						go func() {
							defer pipeWG.Done()
							_, _ = io.Copy(ch, targetConn)
							_ = ch.CloseWrite()
						}()
						pipeWG.Wait()
					}()
				}
			}(raw)
		}
	}()

	return ln.Addr().String(), func() {
		_ = ln.Close()
		wg.Wait()
	}
}
