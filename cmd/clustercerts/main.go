// Command clustercerts generates the internal CA and per-box mTLS cert pairs
// used by the cluster mTLS helper (internal/cluster/tlsconfig.go).
//
// Usage:
//
//	# Generate CA (writes ca.pem + ca-key.pem):
//	clustercerts -dir /etc/mchost/certs -ca
//
//	# Generate intermediate CA (signed by root; writes intermediate.pem + intermediate-key.pem):
//	clustercerts -intermediate -ca-cert ca.pem -ca-key ca-key.pem -dir inter
//
//	# Generate per-box cert (writes cert.pem + key.pem):
//	clustercerts -dir /etc/mchost/certs/eu-1 \
//	             -ca-cert /etc/mchost/certs/ca.pem \
//	             -ca-key  /etc/mchost/certs/ca-key.pem \
//	             -name eu-1 \
//	             -san eu-1.internal -san 10.0.0.1
package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"fmt"
	"math/big"
	"mchost/internal/nodeca"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// leafValidDays is the leaf-certificate validity in days, settable via -days
// (M-11). Short-lived leaves bound a leaked key's exposure window; pair a short
// value with scripts/rotate-cluster-certs.sh. Default kept long for back-compat
// with existing 10-year deployments.
var leafValidDays = 3650

// genCA generates an ECDSA P-256 CA and writes ca.pem + ca-key.pem into dir.
func genCA(dir string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate CA key: %w", err)
	}

	serial, err := randomSerial()
	if err != nil {
		return err
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "mchost-cluster-ca",
			Organization: []string{"TrueTick"},
		},
		NotBefore:             time.Unix(0, 0),
		NotAfter:              time.Now().UTC().Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return fmt.Errorf("create CA cert: %w", err)
	}

	if err := writeCert(filepath.Join(dir, "ca.pem"), certDER); err != nil {
		return err
	}
	if err := writeKey(filepath.Join(dir, "ca-key.pem"), key); err != nil {
		return err
	}
	return nil
}

// loadCA reads ca.pem and ca-key.pem and returns the parsed cert + signer.
func loadCA(certPath, keyPath string) (*x509.Certificate, crypto.Signer, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read CA cert %q: %w", certPath, err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return nil, nil, fmt.Errorf("no PEM block in %q", certPath)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse CA cert: %w", err)
	}

	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read CA key %q: %w", keyPath, err)
	}
	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return nil, nil, fmt.Errorf("no PEM block in %q", keyPath)
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse CA key: %w", err)
	}
	return cert, key, nil
}

// genLeaf generates an ECDSA P-256 leaf cert signed by the CA and writes
// cert.pem + key.pem into dir.  Each element of sans is classified as an IP
// address (if net.ParseIP succeeds) or a DNS name.
func genLeaf(dir string, caCert *x509.Certificate, caKey crypto.Signer, name string, sans []string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate leaf key: %w", err)
	}

	serial, err := randomSerial()
	if err != nil {
		return err
	}

	var dnsNames []string
	var ipAddresses []net.IP
	for _, s := range sans {
		if ip := net.ParseIP(s); ip != nil {
			ipAddresses = append(ipAddresses, ip)
		} else {
			dnsNames = append(dnsNames, s)
		}
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   name,
			Organization: []string{"TrueTick"},
		},
		NotBefore:   time.Unix(0, 0),
		NotAfter:    time.Now().UTC().Add(time.Duration(leafValidDays) * 24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:    dnsNames,
		IPAddresses: ipAddresses,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return fmt.Errorf("create leaf cert: %w", err)
	}

	if err := writeCert(filepath.Join(dir, "cert.pem"), certDER); err != nil {
		return err
	}
	if err := writeKey(filepath.Join(dir, "key.pem"), key); err != nil {
		return err
	}
	return nil
}

// writeCert writes a DER-encoded cert as PEM to path (mode 0644).
func writeCert(path string, der []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("create %q: %w", path, err)
	}
	defer f.Close()
	return pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// writeKey writes an ECDSA private key as PEM to path (mode 0600).
func writeKey(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal key: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create %q: %w", path, err)
	}
	defer f.Close()
	return pem.Encode(f, &pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

// randomSerial returns a random 128-bit certificate serial number.
func randomSerial() (*big.Int, error) {
	max := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, max)
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	return serial, nil
}

// sanList is a flag.Value that accepts repeated -san flags or comma-separated values.
type sanList []string

func (s *sanList) String() string { return strings.Join(*s, ",") }
func (s *sanList) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

func main() {
	dir := flag.String("dir", ".", "output directory for generated files")
	caMode := flag.Bool("ca", false, "generate CA (writes ca.pem + ca-key.pem)")
	intermediate := flag.Bool("intermediate", false, "generate an intermediate CA signed by the root (-ca-cert/-ca-key) into -dir")
	caCertFile := flag.String("ca-cert", "", "path to CA cert PEM (leaf mode)")
	caKeyFile := flag.String("ca-key", "", "path to CA key PEM (leaf mode)")
	name := flag.String("name", "", "Common Name for leaf cert")
	days := flag.Int("days", leafValidDays, "leaf cert validity in days (use a short value with scripts/rotate-cluster-certs.sh to bound a leaked key, M-11)")
	var sans sanList
	flag.Var(&sans, "san", "SAN entry (IP or DNS); repeatable, or comma-separated")
	flag.Parse()
	leafValidDays = *days

	if *caMode {
		if err := genCA(*dir); err != nil {
			fmt.Fprintf(os.Stderr, "clustercerts: genCA: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("wrote %s/ca.pem + %s/ca-key.pem\n", *dir, *dir)
		return
	}

	if *intermediate {
		if *caCertFile == "" || *caKeyFile == "" {
			fmt.Fprintln(os.Stderr, "clustercerts: -intermediate requires -ca-cert and -ca-key (the offline root)")
			os.Exit(1)
		}
		if err := os.MkdirAll(*dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "clustercerts: mkdir %s: %v\n", *dir, err)
			os.Exit(1)
		}
		if err := nodeca.GenIntermediate(*dir, *caCertFile, *caKeyFile); err != nil {
			fmt.Fprintf(os.Stderr, "clustercerts: generate intermediate: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("wrote intermediate.pem + intermediate-key.pem to %s\n", *dir)
		return
	}

	// Leaf mode
	if *caCertFile == "" || *caKeyFile == "" {
		fmt.Fprintln(os.Stderr, "clustercerts: -ca-cert and -ca-key are required in leaf mode")
		flag.Usage()
		os.Exit(1)
	}
	if *name == "" {
		fmt.Fprintln(os.Stderr, "clustercerts: -name is required in leaf mode")
		flag.Usage()
		os.Exit(1)
	}
	if len(sans) == 0 {
		fmt.Fprintln(os.Stderr, "clustercerts: at least one -san entry is required in leaf mode")
		flag.Usage()
		os.Exit(1)
	}

	caCert, caKey, err := loadCA(*caCertFile, *caKeyFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "clustercerts: loadCA: %v\n", err)
		os.Exit(1)
	}

	if err := genLeaf(*dir, caCert, caKey, *name, sans); err != nil {
		fmt.Fprintf(os.Stderr, "clustercerts: genLeaf: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s/cert.pem + %s/key.pem\n", *dir, *dir)
}
