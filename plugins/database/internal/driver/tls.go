package driver

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// BuildTLSConfig constructs a *tls.Config for the given SSLConfig and target hostname.
// Returns (nil, nil) when SSL is disabled.
func BuildTLSConfig(cfg model.SSLConfig, serverName string) (*tls.Config, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" || mode == model.SSLModeDisable {
		return nil, nil
	}

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}

	var rootCAs *x509.CertPool
	if strings.TrimSpace(cfg.CAPath) != "" {
		pemBytes, err := os.ReadFile(cfg.CAPath)
		if err != nil {
			return nil, fmt.Errorf("read ssl ca certificate %q: %w", cfg.CAPath, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("parse ssl ca certificate %q: no valid PEM certificates found", cfg.CAPath)
		}
		rootCAs = pool
		tlsCfg.RootCAs = pool
	}

	certPath := strings.TrimSpace(cfg.CertPath)
	keyPath := strings.TrimSpace(cfg.KeyPath)
	if certPath != "" || keyPath != "" {
		if certPath == "" || keyPath == "" {
			return nil, errors.New("both ssl certPath and keyPath must be provided for client mTLS authentication")
		}
		cert, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return nil, fmt.Errorf("load ssl client key pair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	switch mode {
	case model.SSLModePrefer, model.SSLModeRequire:
		// Encrypt transport without strict CA/hostname verification unless explicitly enabled.
		tlsCfg.InsecureSkipVerify = true
	case model.SSLModeVerifyCA:
		if cfg.InsecureSkipVerify {
			return nil, fmt.Errorf("ssl mode %q cannot be combined with insecureSkipVerify=true", cfg.Mode)
		}
		// Verify certificate chain against CA without enforcing hostname matching.
		tlsCfg.InsecureSkipVerify = true
		tlsCfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyCertificateChainOnly(rawCerts, rootCAs)
		}
	case model.SSLModeVerifyFull:
		if cfg.InsecureSkipVerify {
			return nil, fmt.Errorf("ssl mode %q cannot be combined with insecureSkipVerify=true", cfg.Mode)
		}
		tlsCfg.InsecureSkipVerify = false
		tlsCfg.ServerName = strings.TrimSpace(serverName)
	default:
		return nil, fmt.Errorf("unsupported ssl mode %q", cfg.Mode)
	}

	return tlsCfg, nil
}

func verifyCertificateChainOnly(rawCerts [][]byte, rootCAs *x509.CertPool) error {
	if len(rawCerts) == 0 {
		return errors.New("server presented no TLS certificates")
	}
	certs := make([]*x509.Certificate, 0, len(rawCerts))
	for _, raw := range rawCerts {
		c, err := x509.ParseCertificate(raw)
		if err != nil {
			return fmt.Errorf("parse server certificate: %w", err)
		}
		certs = append(certs, c)
	}
	intermediates := x509.NewCertPool()
	for _, c := range certs[1:] {
		intermediates.AddCert(c)
	}
	opts := x509.VerifyOptions{
		Roots:         rootCAs,
		Intermediates: intermediates,
	}
	_, err := certs[0].Verify(opts)
	return err
}
