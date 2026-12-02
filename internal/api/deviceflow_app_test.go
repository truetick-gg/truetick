package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

func postJSON(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestDeviceStartCliUnchanged(t *testing.T) {
	fd := newFakeAppGrants()
	s := &Service{deviceCodes: fd}
	w := postJSON(s.DeviceStartHandler(NewWindowLimiter(100, time.Hour), 0, "https://p/dashboard/cli-auth", "https://p/device"), "{}")
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out["verify_url"] == nil || out["device_code"] == nil || out["interval"].(float64) != 5 {
		t.Fatalf("%d %v", w.Code, out)
	}
	if fd.lastClient != "" {
		t.Fatal("empty body must create a CLI grant")
	}
}

func TestDeviceStartAppValidation(t *testing.T) {
	fd := newFakeAppGrants()
	fd.clients["test-launcher"] = store.AppClient{ClientID: "test-launcher", Name: "Test", AllowedScopes: []string{"servers:list"}}
	s := &Service{deviceCodes: fd}
	h := s.DeviceStartHandler(NewWindowLimiter(100, time.Hour), 0, "https://p/dashboard/cli-auth", "https://p/device")
	if w := postJSON(h, `{"client_id":"nope"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_client") {
		t.Fatalf("unknown client: %d %s", w.Code, w.Body)
	}
	if w := postJSON(h, `{"client_id":"test-launcher","scope":"servers:write"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_scope") {
		t.Fatalf("bad scope: %d %s", w.Code, w.Body)
	}
	w := postJSON(h, `{"client_id":"test-launcher"}`)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out["verification_uri"] != "https://p/device" ||
		!strings.HasPrefix(out["verification_uri_complete"].(string), "https://p/device?code=") {
		t.Fatalf("%d %v", w.Code, out)
	}
	if fd.lastClient != "test-launcher" || strings.Join(fd.lastScopes, " ") != "servers:list" {
		t.Fatalf("stored %q %v", fd.lastClient, fd.lastScopes)
	}
}

func TestAppPollStates(t *testing.T) {
	fd := newFakeAppGrants()
	fd.appCode("dev", "servers:list") // pending app grant with client "test-launcher"
	s := &Service{deviceCodes: fd}
	h := s.DevicePollHandler(NewWindowLimiter(1000, time.Hour), 0)
	pollGapNow = func() time.Time { return time.Unix(0, 0) } // reset gap clock per call below
	w := postJSON(h, `{"device_code":"dev"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "authorization_pending") {
		t.Fatalf("pending: %d %s", w.Code, w.Body)
	}
	fd.approve("dev", "tta_secret")
	pollGapNow = func() time.Time { return time.Unix(100, 0) }
	w = postJSON(h, `{"device_code":"dev"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"access_token":"tta_secret"`) || !strings.Contains(w.Body.String(), `"token_type":"Bearer"`) {
		t.Fatalf("approved: %d %s", w.Code, w.Body)
	}
	pollGapNow = func() time.Time { return time.Unix(200, 0) }
	w = postJSON(h, `{"device_code":"dev"}`)
	if !strings.Contains(w.Body.String(), "expired_token") {
		t.Fatalf("consumed: %s", w.Body)
	}
}

func TestAppPollSlowDown(t *testing.T) {
	fd := newFakeAppGrants()
	fd.appCode("dev", "servers:list")
	s := &Service{deviceCodes: fd}
	h := s.DevicePollHandler(NewWindowLimiter(1000, time.Hour), 0)
	pollGapNow = func() time.Time { return time.Unix(1000, 0) }
	_ = postJSON(h, `{"device_code":"dev"}`)
	pollGapNow = func() time.Time { return time.Unix(1002, 0) } // 2 s < 5 s interval
	w := postJSON(h, `{"device_code":"dev"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "slow_down") {
		t.Fatalf("fast poll: %d %s", w.Code, w.Body)
	}
}

func TestAppPollDenied(t *testing.T) {
	fd := newFakeAppGrants()
	fd.appCode("dev", "servers:list")
	fd.status["dev"] = "denied"
	s := &Service{deviceCodes: fd}
	pollGapNow = func() time.Time { return time.Unix(5000, 0) }
	w := postJSON(s.DevicePollHandler(NewWindowLimiter(1000, time.Hour), 0), `{"device_code":"dev"}`)
	if !strings.Contains(w.Body.String(), "access_denied") {
		t.Fatalf("%s", w.Body)
	}
}

// TestDeviceStartScopeWithoutClient: a scope with no client_id is not a CLI
// grant with a stray field — it's an app that forgot its client_id, and must
// not silently get a full-scope CLI grant (ADR-0084 final review, M10).
func TestDeviceStartScopeWithoutClient(t *testing.T) {
	fd := newFakeAppGrants()
	s := &Service{deviceCodes: fd}
	h := s.DeviceStartHandler(NewWindowLimiter(100, time.Hour), 0, "https://p/dashboard/cli-auth", "https://p/device")
	w := postJSON(h, `{"scope":"servers:list"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"error":"invalid_request"`) {
		t.Fatalf("scope without client_id: %d %s", w.Code, w.Body)
	}
	if len(fd.userCode) != 0 {
		t.Fatal("scope without client_id must not create any grant")
	}
	// The CLI's "{}" is unaffected.
	if w := postJSON(h, `{}`); w.Code != 200 {
		t.Fatalf("CLI start: %d %s", w.Code, w.Body)
	}
}

// assertServerError: a store failure is a 500 {"error":"server_error"} — not
// invalid_client / expired_token / 404, which tell the app to give up.
func assertServerError(t *testing.T, what string, w *httptest.ResponseRecorder) {
	t.Helper()
	var out map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusInternalServerError || out["error"] != "server_error" {
		t.Fatalf("%s: %d %s, want 500 server_error", what, w.Code, w.Body)
	}
}

func TestDeviceStartStoreFailureIsServerError(t *testing.T) {
	fd := newFakeAppGrants()
	fd.clients["test-launcher"] = store.AppClient{ClientID: "test-launcher", AllowedScopes: []string{"servers:list"}}
	fd.clientErr = errors.New("db down")
	s := &Service{deviceCodes: fd}
	h := s.DeviceStartHandler(NewWindowLimiter(100, time.Hour), 0, "https://p/dashboard/cli-auth", "https://p/device")
	assertServerError(t, "GetAppClient failure", postJSON(h, `{"client_id":"test-launcher"}`))
}

// TestDeviceStartGenCodeFailureIsServerError: a genDeviceCode/genUserCode
// failure (crypto/rand exhaustion) must answer 500 server_error, not the
// unmapped 500 "internal error" the public docs never promised.
func TestDeviceStartGenCodeFailureIsServerError(t *testing.T) {
	orig := genDeviceCode
	defer func() { genDeviceCode = orig }()
	genDeviceCode = func() (string, error) { return "", errors.New("rand exhausted") }

	fd := newFakeAppGrants()
	s := &Service{deviceCodes: fd}
	h := s.DeviceStartHandler(NewWindowLimiter(100, time.Hour), 0, "https://p/dashboard/cli-auth", "https://p/device")
	assertServerError(t, "genDeviceCode failure", postJSON(h, "{}"))
}

// TestDeviceStartCreateDeviceCodeFailureIsServerError: the CLI-grant store
// write (CreateDeviceCode) failing must answer 500 server_error.
func TestDeviceStartCreateDeviceCodeFailureIsServerError(t *testing.T) {
	fd := newFakeAppGrants()
	fd.createDeviceErr = errors.New("db down")
	s := &Service{deviceCodes: fd}
	h := s.DeviceStartHandler(NewWindowLimiter(100, time.Hour), 0, "https://p/dashboard/cli-auth", "https://p/device")
	assertServerError(t, "CreateDeviceCode failure", postJSON(h, "{}"))
}

// TestDeviceStartCreateAppDeviceCodeFailureIsServerError: the app-grant store
// write (CreateAppDeviceCode) failing must answer 500 server_error.
func TestDeviceStartCreateAppDeviceCodeFailureIsServerError(t *testing.T) {
	fd := newFakeAppGrants()
	fd.clients["test-launcher"] = store.AppClient{ClientID: "test-launcher", AllowedScopes: []string{"servers:list"}}
	fd.createAppErr = errors.New("db down")
	s := &Service{deviceCodes: fd}
	h := s.DeviceStartHandler(NewWindowLimiter(100, time.Hour), 0, "https://p/dashboard/cli-auth", "https://p/device")
	assertServerError(t, "CreateAppDeviceCode failure", postJSON(h, `{"client_id":"test-launcher"}`))
}

func TestDevicePollStoreFailureIsServerError(t *testing.T) {
	pollGapNow = func() time.Time { return time.Unix(9000, 0) }
	// DeviceCodeClient fails (either grant kind).
	fd := newFakeAppGrants()
	fd.appCode("dev", "servers:list")
	fd.codeClientErr = errors.New("db down")
	s := &Service{deviceCodes: fd}
	assertServerError(t, "DeviceCodeClient failure",
		postJSON(s.DevicePollHandler(NewWindowLimiter(1000, time.Hour), 0), `{"device_code":"dev"}`))

	// App grant: PollDeviceCode fails → not expired_token.
	fd = newFakeAppGrants()
	fd.appCode("dev", "servers:list")
	fd.pollErr = errors.New("db down")
	s = &Service{deviceCodes: fd}
	assertServerError(t, "app PollDeviceCode failure",
		postJSON(s.DevicePollHandler(NewWindowLimiter(1000, time.Hour), 0), `{"device_code":"dev"}`))

	// CLI grant: PollDeviceCode fails → not 404 "unknown device code".
	fd = newFakeAppGrants()
	fd.cliCode("cli", "ABCD-EFGH")
	fd.pollErr = errors.New("db down")
	s = &Service{deviceCodes: fd}
	assertServerError(t, "CLI PollDeviceCode failure",
		postJSON(s.DevicePollHandler(NewWindowLimiter(1000, time.Hour), 0), `{"device_code":"cli"}`))
}

// TestDevicePollUnknownCodeStillTerminal pins the sentinel paths M1 keeps:
// an unknown device code is a 404 (CLI shape) and an app grant whose row
// vanished between the two reads is expired_token.
func TestDevicePollUnknownCodeStillTerminal(t *testing.T) {
	pollGapNow = func() time.Time { return time.Unix(9500, 0) }
	fd := newFakeAppGrants()
	s := &Service{deviceCodes: fd}
	w := postJSON(s.DevicePollHandler(NewWindowLimiter(1000, time.Hour), 0), `{"device_code":"nope"}`)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "unknown device code") {
		t.Fatalf("unknown code: %d %s", w.Code, w.Body)
	}
	fd.appCode("dev", "servers:list")
	fd.pollErr = store.ErrDeviceCodeNotFound
	w = postJSON(s.DevicePollHandler(NewWindowLimiter(1000, time.Hour), 0), `{"device_code":"dev"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "expired_token") {
		t.Fatalf("vanished app grant: %d %s", w.Code, w.Body)
	}
}
