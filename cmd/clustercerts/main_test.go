package main

import (
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func parseCertPEM(t *testing.T, pemBytes []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		t.Fatal("failed to decode PEM block")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	return cert
}

func TestGenCAAndLeaf(t *testing.T) {
	dir := t.TempDir()
	if err := genCA(dir); err != nil {
		t.Fatalf("genCA: %v", err)
	}
	caCert, caKey, err := loadCA(filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca-key.pem"))
	if err != nil {
		t.Fatalf("loadCA: %v", err)
	}
	if err := genLeaf(dir, caCert, caKey, "eu-1", []string{"127.0.0.1"}); err != nil {
		t.Fatalf("genLeaf: %v", err)
	}
	pemBytes, _ := os.ReadFile(filepath.Join(dir, "cert.pem"))
	leaf := parseCertPEM(t, pemBytes)
	if err := leaf.CheckSignatureFrom(caCert); err != nil {
		t.Fatalf("leaf not signed by CA: %v", err)
	}
	if !leaf.IPAddresses[0].Equal(net.ParseIP("127.0.0.1")) {
		t.Fatalf("missing SAN IP")
	}
}

func TestGenCAAndLeafDNS(t *testing.T) {
	dir := t.TempDir()
	if err := genCA(dir); err != nil {
		t.Fatalf("genCA: %v", err)
	}
	caCert, caKey, err := loadCA(filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca-key.pem"))
	if err != nil {
		t.Fatalf("loadCA: %v", err)
	}
	if err := genLeaf(dir, caCert, caKey, "eu-1", []string{"localhost", "eu-1.internal"}); err != nil {
		t.Fatalf("genLeaf: %v", err)
	}
	pemBytes, _ := os.ReadFile(filepath.Join(dir, "cert.pem"))
	leaf := parseCertPEM(t, pemBytes)
	if err := leaf.CheckSignatureFrom(caCert); err != nil {
		t.Fatalf("leaf not signed by CA: %v", err)
	}
	// Should have DNS SANs, no IP SANs
	if len(leaf.DNSNames) != 2 {
		t.Fatalf("expected 2 DNS SANs, got %d: %v", len(leaf.DNSNames), leaf.DNSNames)
	}
	if len(leaf.IPAddresses) != 0 {
		t.Fatalf("expected 0 IP SANs, got %d", len(leaf.IPAddresses))
	}
}

func TestGenCAAndLeafMixedSANs(t *testing.T) {
	dir := t.TempDir()
	if err := genCA(dir); err != nil {
		t.Fatalf("genCA: %v", err)
	}
	caCert, caKey, err := loadCA(filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca-key.pem"))
	if err != nil {
		t.Fatalf("loadCA: %v", err)
	}
	if err := genLeaf(dir, caCert, caKey, "eu-1", []string{"localhost", "127.0.0.1", "::1"}); err != nil {
		t.Fatalf("genLeaf: %v", err)
	}
	pemBytes, _ := os.ReadFile(filepath.Join(dir, "cert.pem"))
	leaf := parseCertPEM(t, pemBytes)
	if err := leaf.CheckSignatureFrom(caCert); err != nil {
		t.Fatalf("leaf not signed by CA: %v", err)
	}
	if len(leaf.DNSNames) != 1 {
		t.Fatalf("expected 1 DNS SAN, got %d", len(leaf.DNSNames))
	}
	if len(leaf.IPAddresses) != 2 {
		t.Fatalf("expected 2 IP SANs, got %d", len(leaf.IPAddresses))
	}
}

func TestLeafEKUs(t *testing.T) {
	dir := t.TempDir()
	if err := genCA(dir); err != nil {
		t.Fatalf("genCA: %v", err)
	}
	caCert, caKey, err := loadCA(filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca-key.pem"))
	if err != nil {
		t.Fatalf("loadCA: %v", err)
	}
	if err := genLeaf(dir, caCert, caKey, "box-1", []string{"127.0.0.1"}); err != nil {
		t.Fatalf("genLeaf: %v", err)
	}
	pemBytes, _ := os.ReadFile(filepath.Join(dir, "cert.pem"))
	leaf := parseCertPEM(t, pemBytes)

	hasServer, hasClient := false, false
	for _, eku := range leaf.ExtKeyUsage {
		if eku == x509.ExtKeyUsageServerAuth {
			hasServer = true
		}
		if eku == x509.ExtKeyUsageClientAuth {
			hasClient = true
		}
	}
	if !hasServer {
		t.Error("leaf missing ExtKeyUsageServerAuth")
	}
	if !hasClient {
		t.Error("leaf missing ExtKeyUsageClientAuth")
	}
}

// TestLeafValidityConfigurable verifies the -days knob (M-11): short-lived leaves
// bound a leaked key's window, paired with scripts/rotate-cluster-certs.sh. The
// default stays long for back-compat; here we issue a 90-day leaf and confirm it
// is nowhere near the 10-year default.
func TestLeafValidityConfigurable(t *testing.T) {
	dir := t.TempDir()
	if err := genCA(dir); err != nil {
		t.Fatalf("genCA: %v", err)
	}
	caCert, caKey, err := loadCA(filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca-key.pem"))
	if err != nil {
		t.Fatalf("loadCA: %v", err)
	}
	old := leafValidDays
	leafValidDays = 90
	defer func() { leafValidDays = old }()

	if err := genLeaf(dir, caCert, caKey, "eu-1", []string{"127.0.0.1"}); err != nil {
		t.Fatalf("genLeaf: %v", err)
	}
	pemBytes, _ := os.ReadFile(filepath.Join(dir, "cert.pem"))
	leaf := parseCertPEM(t, pemBytes)
	gotDays := time.Until(leaf.NotAfter).Hours() / 24
	if gotDays < 80 || gotDays > 100 {
		t.Fatalf("leaf validity = %.0f days, want ~90 (configurable, not the 10y default)", gotDays)
	}
}

func TestCAProperties(t *testing.T) {
	dir := t.TempDir()
	if err := genCA(dir); err != nil {
		t.Fatalf("genCA: %v", err)
	}
	pemBytes, _ := os.ReadFile(filepath.Join(dir, "ca.pem"))
	ca := parseCertPEM(t, pemBytes)
	if !ca.IsCA {
		t.Error("CA cert IsCA=false")
	}
	if ca.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Error("CA cert missing KeyUsageCertSign")
	}
}

func TestKeyFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file permission bits are not enforced on Windows NTFS")
	}
	dir := t.TempDir()
	if err := genCA(dir); err != nil {
		t.Fatalf("genCA: %v", err)
	}
	caCert, caKey, err := loadCA(filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca-key.pem"))
	if err != nil {
		t.Fatalf("loadCA: %v", err)
	}
	if err := genLeaf(dir, caCert, caKey, "node-1", []string{"127.0.0.1"}); err != nil {
		t.Fatalf("genLeaf: %v", err)
	}

	for _, name := range []string{"ca-key.pem", "key.pem"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		mode := info.Mode().Perm()
		if mode != 0o600 {
			t.Errorf("%s has mode %04o, want 0600", name, mode)
		}
	}
}
