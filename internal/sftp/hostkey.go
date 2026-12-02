// Package sftp provides a per-server-jailed SFTP daemon (ADR-0031). The daemon
// authenticates with an injected per-server Authenticator and serves each
// session jailed to <dataRoot>/<serverID> via os.Root. It does not import the
// DB, lifecycle, or any wake/meter path — an SFTP session only touches the
// persistent data dir (no-wake, no-meter invariant).
package sftp

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
)

// LoadOrCreateHostKey returns an ssh.Signer for the host key at path, generating
// and persisting a new ed25519 key (PKCS#8 PEM, 0600) if the file is absent so
// the host key is stable across restarts (clients pin it).
func LoadOrCreateHostKey(path string) (ssh.Signer, error) {
	if b, err := os.ReadFile(path); err == nil {
		signer, perr := ssh.ParsePrivateKey(b)
		if perr != nil {
			return nil, fmt.Errorf("sftp: parse host key %s: %w", path, perr)
		}
		return signer, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("sftp: read host key %s: %w", path, err)
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("sftp: generate host key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("sftp: marshal host key: %w", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("sftp: mkdir for host key: %w", err)
	}
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		return nil, fmt.Errorf("sftp: write host key %s: %w", path, err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, fmt.Errorf("sftp: signer from key: %w", err)
	}
	return signer, nil
}
