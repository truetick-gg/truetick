package cluster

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
	"testing"
	"time"
)

func writeLeaf(t *testing.T, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "eu-2"},
		NotBefore:    notAfter.Add(-90 * 24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("cert: %v", err)
	}
	path := filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func TestLeafNotAfterReadsTheDate(t *testing.T) {
	want := time.Now().Add(37 * 24 * time.Hour).Truncate(time.Second)
	got, err := LeafNotAfter(writeLeaf(t, want))
	if err != nil {
		t.Fatalf("LeafNotAfter: %v", err)
	}
	if !got.Equal(want.UTC()) {
		t.Errorf("NotAfter = %v, want %v", got, want.UTC())
	}
}

// A missing or unreadable cert must be an error, never a zero time: a zero time
// would read as "expired long ago" and page every day, or — worse, depending on
// the comparison — as "fine forever".
func TestLeafNotAfterRejectsGarbage(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "junk.pem")
	if err := os.WriteFile(notPEM, []byte("this is not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "absent.pem"), notPEM} {
		if _, err := LeafNotAfter(path); err == nil {
			t.Errorf("%s: got nil error, want failure", filepath.Base(path))
		}
	}
}

// The whole point: leaves default to a 90-day TTL, nothing renews them and
// nothing watched the clock, so eu-2's expiry on 2026-10-22 would have taken
// the node off the cluster with no warning (audit 2026-08-27).
func TestCertExpiryVerdictEscalatesAsTheDateApproaches(t *testing.T) {
	now := time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		daysLeft int
		want     CertExpiryLevel
	}{
		{89, CertExpiryOK},
		{31, CertExpiryOK},
		{30, CertExpiryWarn},
		{8, CertExpiryWarn},
		{7, CertExpiryCritical},
		{1, CertExpiryCritical},
		{0, CertExpiryExpired},
		{-3, CertExpiryExpired},
	}
	for _, c := range cases {
		got := CertExpiryVerdict(now.AddDate(0, 0, c.daysLeft), now)
		if got != c.want {
			t.Errorf("%d days left: got %v, want %v", c.daysLeft, got, c.want)
		}
	}
}

func TestCertExpiryLevelsAreOrdered(t *testing.T) {
	if !(CertExpiryOK < CertExpiryWarn && CertExpiryWarn < CertExpiryCritical && CertExpiryCritical < CertExpiryExpired) {
		t.Fatal("levels must be ordered so callers can compare with >=")
	}
}
