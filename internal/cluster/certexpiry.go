package cluster

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"time"
)

// CertExpiryLevel grades how close a cluster leaf is to expiring. Ordered, so
// callers can compare with >=.
type CertExpiryLevel int

const (
	CertExpiryOK CertExpiryLevel = iota
	CertExpiryWarn
	CertExpiryCritical
	CertExpiryExpired
)

func (l CertExpiryLevel) String() string {
	switch l {
	case CertExpiryOK:
		return "ok"
	case CertExpiryWarn:
		return "warn"
	case CertExpiryCritical:
		return "critical"
	default:
		return "expired"
	}
}

// Thresholds. Leaves are issued with a 90-day TTL (cmd/controlplane/main.go),
// so 30 days is roughly a third of the life left — enough to rotate without
// urgency — and 7 days is "do it now".
const (
	CertWarnWindow     = 30 * 24 * time.Hour
	CertCriticalWindow = 7 * 24 * time.Hour
)

// LeafNotAfter reads the NotAfter of the first certificate in a PEM file.
//
// Nothing renews cluster leaves and nothing watched their clock: rotation is
// documented as "re-run on a schedule" with no schedule anywhere in the repo,
// and grepping renew/NotAfter across the cluster packages found only issuance
// (audit 2026-08-27). An expired leaf breaks the mTLS handshake, the node drops
// to "down", and its servers stop being managed or metered.
func LeafNotAfter(certFile string) (time.Time, error) {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return time.Time{}, fmt.Errorf("read leaf %s: %w", certFile, err)
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return time.Time{}, fmt.Errorf("leaf %s: no CERTIFICATE block", certFile)
	}
	crt, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse leaf %s: %w", certFile, err)
	}
	return crt.NotAfter.UTC(), nil
}

// CertExpiryVerdict grades notAfter relative to now. Already-expired is its own
// level: by then the node is off the cluster, so the page has to read
// differently from "rotate soon".
func CertExpiryVerdict(notAfter, now time.Time) CertExpiryLevel {
	left := notAfter.Sub(now)
	switch {
	case left <= 0:
		return CertExpiryExpired
	case left <= CertCriticalWindow:
		return CertExpiryCritical
	case left <= CertWarnWindow:
		return CertExpiryWarn
	default:
		return CertExpiryOK
	}
}
