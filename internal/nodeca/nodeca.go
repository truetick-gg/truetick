// Package nodeca is the online intermediate certificate authority for
// auto-provisioned agent nodes. It generates an intermediate CA (signed by the
// offline cluster root) and signs node CSRs into short-TTL leaf certs bound to
// a node id. Pure crypto: no DB, no network.
package nodeca

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

// Signer signs node CSRs with the online intermediate CA.
type Signer struct {
	interCert *x509.Certificate
	interKey  crypto.Signer
	interPEM  []byte // intermediate cert PEM, appended to each leaf for chain presentation
	rootPEM   []byte // root ca.pem, returned to nodes as their trust anchor
}

// loadCertKeyPEM reads a cert PEM and an EC private key PEM from disk.
func loadCertKeyPEM(certPath, keyPath string) (*x509.Certificate, *ecdsa.PrivateKey, []byte, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read cert %q: %w", certPath, err)
	}
	cert, err := parseCertPEM(certPEM)
	if err != nil {
		return nil, nil, nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read key %q: %w", keyPath, err)
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, nil, nil, fmt.Errorf("no PEM block in key %q", keyPath)
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse EC key %q: %w", keyPath, err)
	}
	return cert, key, certPEM, nil
}

// parseCertPEM decodes the first CERTIFICATE block from p.
func parseCertPEM(p []byte) (*x509.Certificate, error) {
	b, _ := pem.Decode(p)
	if b == nil {
		return nil, fmt.Errorf("no PEM block")
	}
	if b.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("expected CERTIFICATE PEM block, got %q", b.Type)
	}
	return x509.ParseCertificate(b.Bytes)
}

// LoadSigner loads the online intermediate cert+key and the root cert. The
// root cert is returned to bootstrapping nodes as their trust anchor.
func LoadSigner(interCertPath, interKeyPath, rootCertPath string) (*Signer, error) {
	cert, key, interPEM, err := loadCertKeyPEM(interCertPath, interKeyPath)
	if err != nil {
		return nil, err
	}
	if !cert.IsCA {
		return nil, fmt.Errorf("intermediate %q is not a CA cert", interCertPath)
	}
	rootPEM, err := os.ReadFile(rootCertPath)
	if err != nil {
		return nil, fmt.Errorf("read root %q: %w", rootCertPath, err)
	}
	root, err := parseCertPEM(rootPEM)
	if err != nil {
		return nil, fmt.Errorf("parse root %q: %w", rootCertPath, err)
	}
	if err := cert.CheckSignatureFrom(root); err != nil {
		return nil, fmt.Errorf("intermediate %q is not signed by root %q: %w", interCertPath, rootCertPath, err)
	}
	return &Signer{interCert: cert, interKey: key, interPEM: interPEM, rootPEM: rootPEM}, nil
}

// RootCAPEM returns the root ca.pem bytes (a node's trust anchor for control).
func (s *Signer) RootCAPEM() []byte { return s.rootPEM }

// randomSerial returns a positive 128-bit random serial number.
func randomSerial() (*big.Int, error) {
	max := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, max)
}

// writeCertFile writes a DER cert as PEM (mode 0644).
func writeCertFile(path string, der []byte) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

// writeKeyFile writes an EC private key as PEM (mode 0600).
func writeKeyFile(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal key: %w", err)
	}
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600)
}

// SignCSR parses csrPEM, verifies its self-signature, and issues a short-TTL
// leaf cert bound to nodeID (CN and the sole DNS SAN). The returned chainPEM is
// the leaf PEM followed by the intermediate PEM — the new node writes it as its
// cert.pem so it can present [leaf, intermediate] in the mTLS handshake.
func (s *Signer) SignCSR(csrPEM []byte, nodeID string, ttl time.Duration) ([]byte, error) {
	if nodeID == "" {
		return nil, fmt.Errorf("nodeID required")
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("ttl must be positive, got %v", ttl)
	}
	block, _ := pem.Decode(csrPEM)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return nil, fmt.Errorf("no CERTIFICATE REQUEST PEM block")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("CSR signature: %w", err)
	}
	if csr.Subject.CommonName != nodeID {
		return nil, fmt.Errorf("CSR CN %q does not match node id %q", csr.Subject.CommonName, nodeID)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: nodeID, Organization: []string{"TrueTick"}},
		NotBefore:             time.Now().UTC().Add(-1 * time.Hour),
		NotAfter:              time.Now().UTC().Add(ttl),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:              []string{nodeID},
		BasicConstraintsValid: true,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, tmpl, s.interCert, csr.PublicKey, s.interKey)
	if err != nil {
		return nil, fmt.Errorf("create leaf: %w", err)
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	out = append(out, s.interPEM...)
	return out, nil
}

// GenIntermediate creates a constrained (path-len 0) intermediate CA signed by
// the root and writes intermediate.pem + intermediate-key.pem into dir. The
// root key is read only to sign; keep it offline otherwise.
func GenIntermediate(dir, rootCertPath, rootKeyPath string) error {
	rootCert, rootKey, _, err := loadCertKeyPEM(rootCertPath, rootKeyPath)
	if err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate intermediate key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return fmt.Errorf("generate serial: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "mchost-cluster-intermediate", Organization: []string{"TrueTick"}},
		NotBefore:             time.Now().UTC().Add(-1 * time.Hour),
		NotAfter:              time.Now().UTC().Add(5 * 365 * 24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, rootCert, &key.PublicKey, rootKey)
	if err != nil {
		return fmt.Errorf("create intermediate: %w", err)
	}
	if err := writeCertFile(filepath.Join(dir, "intermediate.pem"), der); err != nil {
		return err
	}
	return writeKeyFile(filepath.Join(dir, "intermediate-key.pem"), key)
}
