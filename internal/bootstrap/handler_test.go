package bootstrap

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mchost/internal/nodeca"
)

// fakeStore consumes a single configured token once.
type fakeStore struct {
	hash   string
	nodeID string
	used   bool
}

func (f *fakeStore) ConsumeJoinToken(_ context.Context, tokenHash string) (string, bool, error) {
	if f.used || tokenHash != f.hash {
		return "", false, nil
	}
	f.used = true
	return f.nodeID, true, nil
}

// testSigner builds a real nodeca.Signer over a fresh root+intermediate.
func testSigner(t *testing.T) *nodeca.Signer {
	t.Helper()
	dir := t.TempDir()
	// Reuse clustercerts-style gen via nodeca: make a root, then intermediate.
	// nodeca has no root-gen export, so generate a root with the test helper used
	// by nodeca tests is not accessible here; instead use clustercerts? Simpler:
	// generate a root inline.
	rootCertPath, rootKeyPath := writeTestRoot(t, dir)
	if err := nodeca.GenIntermediate(dir, rootCertPath, rootKeyPath); err != nil {
		t.Fatal(err)
	}
	s, err := nodeca.LoadSigner(filepath.Join(dir, "intermediate.pem"), filepath.Join(dir, "intermediate-key.pem"), rootCertPath)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func postJSON(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/bootstrap", strings.NewReader(body))
	h.ServeHTTP(w, r)
	return w
}

func TestHandlerSignsWithValidToken(t *testing.T) {
	signer := testSigner(t)
	fs := &fakeStore{hash: HashToken("rawtoken"), nodeID: "eu-burst-7"}
	h := NewHandler(fs, signer, "na.truetick.gg:9091", "na.truetick.gg", 90*24*time.Hour)

	csrPEM := genTestCSR(t, "eu-burst-7")
	body, _ := json.Marshal(map[string]string{"token": "rawtoken", "csr": string(csrPEM)})
	w := postJSON(t, h, string(body))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Cert            string `json:"cert"`
		CA              string `json:"ca"`
		NodeID          string `json:"node_id"`
		ControlEndpoint string `json:"control_endpoint"`
		ServerName      string `json:"server_name"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NodeID != "eu-burst-7" || !strings.Contains(resp.Cert, "BEGIN CERTIFICATE") || resp.ControlEndpoint != "na.truetick.gg:9091" {
		t.Fatalf("bad response: %+v", resp)
	}
}

func TestHandlerRejectsBadToken(t *testing.T) {
	h := NewHandler(&fakeStore{hash: HashToken("real"), nodeID: "eu-1"}, testSigner(t), "x", "x", time.Hour)
	body, _ := json.Marshal(map[string]string{"token": "wrong", "csr": string(genTestCSR(t, "eu-1"))})
	w := postJSON(t, h, string(body))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
}

func TestHandlerRejectsNonPOST(t *testing.T) {
	h := NewHandler(&fakeStore{}, testSigner(t), "x", "x", time.Hour)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/bootstrap", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", w.Code)
	}
}

func TestHandlerRejectsMalformedJSON(t *testing.T) {
	h := NewHandler(&fakeStore{}, testSigner(t), "x", "x", time.Hour)
	w := postJSON(t, h, "{not json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func writeTestRoot(t *testing.T, dir string) (string, string) {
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
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certPath := filepath.Join(dir, "ca.pem")
	keyPath := filepath.Join(dir, "ca-key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestHandlerRejectsSANUnsafeStoredNodeID(t *testing.T) {
	// A store returning a SAN-unsafe node id must yield 500 (never a cert).
	fs := &fakeStore{hash: HashToken("rawtoken"), nodeID: "*.evil"}
	h := NewHandler(fs, testSigner(t), "x", "x", time.Hour)
	body, _ := json.Marshal(map[string]string{"token": "rawtoken", "csr": string(genTestCSR(t, "*.evil"))})
	w := postJSON(t, h, string(body))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 for SAN-unsafe stored node id", w.Code)
	}
}

func genTestCSR(t *testing.T, cn string) []byte {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}
