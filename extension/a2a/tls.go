package a2a

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"path/filepath"

	"nekocode/internal/fs"
)

// All paths are supplied by local configuration, never by a discovered card.
type tlsFiles struct {
	CertFile string `json:"cert_file,omitempty"`
	KeyFile  string `json:"key_file,omitempty"`
	CAFile   string `json:"ca_file,omitempty"`
}

func (f tlsFiles) validate() error {
	if (f.CertFile == "") != (f.KeyFile == "") {
		return fmt.Errorf("cert_file and key_file must be configured together")
	}
	if f.CertFile == "" && f.CAFile == "" {
		return fmt.Errorf("expected ca_file or a client certificate pair")
	}
	return nil
}

func (f tlsFiles) load(ctx context.Context, home string) (*tls.Config, error) {
	read := func(path string) ([]byte, error) {
		if !filepath.IsAbs(path) {
			path = filepath.Join(home, path)
		}
		return fs.ReadRegularFile(ctx, path, 4<<20)
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if f.CAFile != "" {
		b, err := read(f.CAFile)
		if err != nil {
			return nil, err
		}
		// Trust this scope's configured CA bundle; other peers use system roots.
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(b) {
			return nil, fmt.Errorf("ca_file contains no CA certificates")
		}
	}
	if f.CertFile != "" {
		c, err := read(f.CertFile)
		if err != nil {
			return nil, err
		}
		k, err := read(f.KeyFile)
		if err != nil {
			return nil, err
		}
		cert, err := tls.X509KeyPair(c, k)
		clear(k)
		if err != nil {
			return nil, fmt.Errorf("invalid client certificate pair: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}
