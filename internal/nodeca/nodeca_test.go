package nodeca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// pemBytes encodes a DER block as PEM.
func pemBytes(typ string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
}

// genRoot creates a self-signed root CA and returns its cert, key, and PEMs.
func genRoot(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "mchost-cluster-ca"},
		NotBefore:             time.Unix(0, 0),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	keyDER, _ := x509.MarshalECPrivateKey(key)
	return cert, key, pemBytes("CERTIFICATE", der), pemBytes("EC PRIVATE KEY", keyDER)
}

// writeFile writes b to dir/name and returns the path.
func writeFile(t *testing.T, dir, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadSignerLoadsIntermediateAndRoot(t *testing.T) {
	dir := t.TempDir()
	_, rootKey, rootCertPEM, rootKeyPEM := genRoot(t)
	rootCertPath := writeFile(t, dir, "ca.pem", rootCertPEM)
	rootKeyPath := writeFile(t, dir, "ca-key.pem", rootKeyPEM)
	_ = rootKey

	// Generate the intermediate via the production function (Task 2), then load it.
	if err := GenIntermediate(dir, rootCertPath, rootKeyPath); err != nil {
		t.Fatalf("GenIntermediate: %v", err)
	}
	s, err := LoadSigner(filepath.Join(dir, "intermediate.pem"), filepath.Join(dir, "intermediate-key.pem"), rootCertPath)
	if err != nil {
		t.Fatalf("LoadSigner: %v", err)
	}
	if string(s.RootCAPEM()) != string(rootCertPEM) {
		t.Fatal("RootCAPEM should return the root ca.pem bytes verbatim")
	}
}

func TestGenIntermediateIsConstrainedCASignedByRoot(t *testing.T) {
	dir := t.TempDir()
	rootCert, _, rootCertPEM, rootKeyPEM := genRoot(t)
	rootCertPath := writeFile(t, dir, "ca.pem", rootCertPEM)
	rootKeyPath := writeFile(t, dir, "ca-key.pem", rootKeyPEM)

	if err := GenIntermediate(dir, rootCertPath, rootKeyPath); err != nil {
		t.Fatalf("GenIntermediate: %v", err)
	}
	interPEM, err := os.ReadFile(filepath.Join(dir, "intermediate.pem"))
	if err != nil {
		t.Fatal(err)
	}
	inter, err := parseCertPEM(interPEM)
	if err != nil {
		t.Fatal(err)
	}
	if !inter.IsCA {
		t.Fatal("intermediate must be a CA")
	}
	if !inter.MaxPathLenZero || inter.MaxPathLen != 0 {
		t.Fatalf("intermediate must have MaxPathLen=0 (got MaxPathLen=%d zero=%v)", inter.MaxPathLen, inter.MaxPathLenZero)
	}
	// Signed by root: verify the intermediate chains to the root.
	roots := x509.NewCertPool()
	roots.AddCert(rootCert)
	if _, err := inter.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		t.Fatalf("intermediate does not verify against root: %v", err)
	}
	// Key file is 0600 (Unix only; Windows does not honour Unix-mode bits).
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(dir, "intermediate-key.pem"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("intermediate-key.pem mode = %v, want 0600", fi.Mode().Perm())
		}
	}
}

// genCSR creates an ECDSA P-256 CSR with the given CommonName.
func genCSR(t *testing.T, cn string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: cn},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pemBytes("CERTIFICATE REQUEST", der)
}

// newTestSigner builds a Signer over a fresh root+intermediate and returns it
// plus the root cert (for chain verification).
func newTestSigner(t *testing.T) (*Signer, *x509.Certificate) {
	t.Helper()
	dir := t.TempDir()
	rootCert, _, rootCertPEM, rootKeyPEM := genRoot(t)
	rootCertPath := writeFile(t, dir, "ca.pem", rootCertPEM)
	rootKeyPath := writeFile(t, dir, "ca-key.pem", rootKeyPEM)
	if err := GenIntermediate(dir, rootCertPath, rootKeyPath); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSigner(filepath.Join(dir, "intermediate.pem"), filepath.Join(dir, "intermediate-key.pem"), rootCertPath)
	if err != nil {
		t.Fatal(err)
	}
	return s, rootCert
}

func TestSignCSRRejectsNodeIDMismatch(t *testing.T) {
	s, _ := newTestSigner(t)
	csr := genCSR(t, "eu-burst-7")
	if _, err := s.SignCSR(csr, "na-1", 90*24*time.Hour); err == nil {
		t.Fatal("expected rejection: CSR CN eu-burst-7 signed under node id na-1")
	}
}

func TestSignCSRRejectsMalformedPEM(t *testing.T) {
	s, _ := newTestSigner(t)
	if _, err := s.SignCSR([]byte("not a pem"), "eu-burst-7", time.Hour); err == nil {
		t.Fatal("expected rejection of non-PEM input")
	}
}

func TestSignCSRRejectsTamperedCSR(t *testing.T) {
	s, _ := newTestSigner(t)
	csr := genCSR(t, "eu-burst-7")
	// Flip a byte inside the DER to break the self-signature.
	block, _ := pem.Decode(csr)
	if block == nil {
		t.Fatal("decode")
	}
	block.Bytes[len(block.Bytes)-1] ^= 0xFF
	tampered := pem.EncodeToMemory(block)
	if _, err := s.SignCSR(tampered, "eu-burst-7", time.Hour); err == nil {
		t.Fatal("expected rejection of CSR with broken signature")
	}
}

func TestSignCSRRejectsEmptyNodeID(t *testing.T) {
	s, _ := newTestSigner(t)
	csr := genCSR(t, "")
	if _, err := s.SignCSR(csr, "", time.Hour); err == nil {
		t.Fatal("expected rejection of empty node id")
	}
}

func TestSignCSRProducesChainBoundToNodeID(t *testing.T) {
	s, rootCert := newTestSigner(t)
	csr := genCSR(t, "eu-burst-7")

	chain, err := s.SignCSR(csr, "eu-burst-7", 90*24*time.Hour)
	if err != nil {
		t.Fatalf("SignCSR: %v", err)
	}
	// The chain must contain exactly two CERTIFICATE blocks: leaf then intermediate.
	var leaf, inter *x509.Certificate
	rest := chain
	for i := 0; ; i++ {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			leaf = c
		} else if i == 1 {
			inter = c
		}
	}
	if leaf == nil || inter == nil {
		t.Fatal("chain must contain leaf + intermediate")
	}
	if leaf.Subject.CommonName != "eu-burst-7" {
		t.Fatalf("leaf CN = %q, want eu-burst-7", leaf.Subject.CommonName)
	}
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "eu-burst-7" {
		t.Fatalf("leaf SAN = %v, want [eu-burst-7]", leaf.DNSNames)
	}
	// Leaf verifies leaf -> intermediate -> root.
	roots := x509.NewCertPool()
	roots.AddCert(rootCert)
	inters := x509.NewCertPool()
	inters.AddCert(inter)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inters, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatalf("leaf does not verify to root: %v", err)
	}
	// TTL roughly honored.
	if leaf.NotAfter.Before(time.Now().Add(89*24*time.Hour)) || leaf.NotAfter.After(time.Now().Add(91*24*time.Hour)) {
		t.Fatalf("leaf NotAfter %v not ~90d out", leaf.NotAfter)
	}
}

func TestSignCSRRejectsNonPositiveTTL(t *testing.T) {
	s, _ := newTestSigner(t)
	csr := genCSR(t, "eu-7")
	for _, ttl := range []time.Duration{0, -time.Hour} {
		if _, err := s.SignCSR(csr, "eu-7", ttl); err == nil {
			t.Fatalf("expected rejection for ttl=%v", ttl)
		}
	}
}

func TestLoadSignerRejectsIntermediateNotSignedByRoot(t *testing.T) {
	dir := t.TempDir()
	_, _, root1PEM, root1KeyPEM := genRoot(t)
	root1CertPath := writeFile(t, dir, "ca1.pem", root1PEM)
	root1KeyPath := writeFile(t, dir, "ca1-key.pem", root1KeyPEM)
	if err := GenIntermediate(dir, root1CertPath, root1KeyPath); err != nil {
		t.Fatal(err)
	}
	// An unrelated second root.
	_, _, root2PEM, _ := genRoot(t)
	root2CertPath := writeFile(t, dir, "ca2.pem", root2PEM)
	if _, err := LoadSigner(filepath.Join(dir, "intermediate.pem"), filepath.Join(dir, "intermediate-key.pem"), root2CertPath); err == nil {
		t.Fatal("expected LoadSigner to reject an intermediate not signed by the supplied root")
	}
}

func TestSignCSRIgnoresCSRSANsAndCABit(t *testing.T) {
	s, _ := newTestSigner(t)
	// A CSR whose CN matches the node id but which also requests extra DNS
	// SANs — the signer MUST ignore them and bind the leaf to the node id only.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: "eu-burst-7"},
		DNSNames: []string{"na-1", "evil.example.com"},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	csr := pemBytes("CERTIFICATE REQUEST", der)

	chain, err := s.SignCSR(csr, "eu-burst-7", 24*time.Hour)
	if err != nil {
		t.Fatalf("SignCSR: %v", err)
	}
	b, _ := pem.Decode(chain)
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "eu-burst-7" {
		t.Fatalf("leaf SAN = %v, want exactly [eu-burst-7] (CSR SANs must be ignored)", leaf.DNSNames)
	}
	if leaf.IsCA {
		t.Fatal("leaf must not be a CA")
	}
}
