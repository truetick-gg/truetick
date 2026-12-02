package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"mchost/internal/store"
)

func TestPublicSignupHandlerMintsKey(t *testing.T) {
	s := newOnboardingTestService(t) // same fakes as Task 3
	h := s.PublicSignupHandler(newWindowLimiter(5, time.Hour), 1)
	body := `{"email":"u@x.com","password":"password1"}`
	req := httptest.NewRequest("POST", "/v1/public/signup", strings.NewReader(body))
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	h(w, req)
	if w.Code != 200 {
		t.Fatalf("code %d: %s", w.Code, w.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v — body: %s", err, w.Body)
	}
	// fakeAuth generates account_id = "acct_" + email
	if out["api_key"] == "" || out["account_id"] != "acct_u@x.com" {
		t.Fatalf("resp %v", out)
	}
}

func TestPublicSignupHandlerRateLimited(t *testing.T) {
	s := newOnboardingTestService(t)
	h := s.PublicSignupHandler(newWindowLimiter(1, time.Hour), 1) // 1/window
	mk := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/public/signup", strings.NewReader(`{"email":"a@x.com","password":"password1"}`))
		req.Header.Set("X-Forwarded-For", "9.9.9.9")
		w := httptest.NewRecorder()
		h(w, req)
		return w
	}
	_ = mk()                      // 1st consumes the window
	if w := mk(); w.Code != 429 { // 2nd from same IP blocked
		t.Fatalf("2nd code = %d, want 429", w.Code)
	}
}

// TestPublicSignupHandlerRateLimitedRetryAfterMatchesWindow: Retry-After must
// reflect the caller's actual remaining window (signupLim is a fixed 1-hour
// window in production), not a hard-coded constant that happens to equal the
// window length regardless of when the caller's window started.
func TestPublicSignupHandlerRateLimitedRetryAfterMatchesWindow(t *testing.T) {
	s := newOnboardingTestService(t)
	lim := newWindowLimiter(1, time.Hour)
	fixedNow := time.Unix(1_700_000_000, 0)
	lim.now = func() time.Time { return fixedNow }
	h := s.PublicSignupHandler(lim, 1)
	mk := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/public/signup", strings.NewReader(`{"email":"a@x.com","password":"password1"}`))
		req.Header.Set("X-Forwarded-For", "9.9.9.9")
		w := httptest.NewRecorder()
		h(w, req)
		return w
	}
	_ = mk() // consumes the window
	fixedNow = fixedNow.Add(20 * time.Minute)
	w := mk()
	if w.Code != 429 {
		t.Fatalf("code %d", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "2400" { // 40 min left of 60
		t.Fatalf("Retry-After = %q, want 2400", got)
	}
}

// TestPublicLoginHandlerRateLimitedRetryAfterMatchesWindow: same as above for
// /v1/public/login (loginLim is a fixed 10-minute window in production).
func TestPublicLoginHandlerRateLimitedRetryAfterMatchesWindow(t *testing.T) {
	s := newOnboardingTestService(t)
	lim := newWindowLimiter(1, 10*time.Minute)
	fixedNow := time.Unix(1_700_000_000, 0)
	lim.now = func() time.Time { return fixedNow }
	h := s.PublicLoginHandler(lim, 1)
	mk := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/public/login", strings.NewReader(`{"email":"u@x.com","password":"WRONG"}`))
		req.Header.Set("X-Forwarded-For", "9.9.9.9")
		w := httptest.NewRecorder()
		h(w, req)
		return w
	}
	_ = mk() // consumes the window
	fixedNow = fixedNow.Add(4 * time.Minute)
	w := mk()
	if w.Code != 429 {
		t.Fatalf("code %d", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "360" { // 6 min left of 10
		t.Fatalf("Retry-After = %q, want 360", got)
	}
}

func TestPublicLoginHandlerWrongPassword401(t *testing.T) {
	s := newOnboardingTestService(t)
	h := s.PublicLoginHandler(newWindowLimiter(10, time.Minute), 1)
	req := httptest.NewRequest("POST", "/v1/public/login", strings.NewReader(`{"email":"u@x.com","password":"WRONG"}`))
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	h(w, req)
	if w.Code != 401 {
		t.Fatalf("code = %d, want 401", w.Code)
	}
}

// TestPublicSignupHandler500Sanitized verifies that when an internal (unmapped)
// error occurs during key minting, the HTTP handler returns 500 with a generic
// body and does NOT forward the raw upstream error text to the client.
func TestPublicSignupHandler500Sanitized(t *testing.T) {
	const rawSentinel = "boom-db-detail"

	s := newOnboardingTestService(t)
	// Inject a raw DB-style error into CreateApiKey; mintCliKey will wrap it
	// as codes.Internal, and the HTTP handler must sanitize the 500 body.
	s.fakeKeys.forceErr = errors.New(rawSentinel)

	h := s.PublicSignupHandler(newWindowLimiter(5, time.Hour), 1)
	req := httptest.NewRequest("POST", "/v1/public/signup", strings.NewReader(`{"email":"u@x.com","password":"password1"}`))
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	h(w, req)

	if w.Code != 500 {
		t.Fatalf("code = %d, want 500; body: %s", w.Code, w.Body)
	}
	body := w.Body.String()
	if !strings.Contains(body, "internal error") {
		t.Fatalf("body missing 'internal error': %s", body)
	}
	if strings.Contains(body, rawSentinel) {
		t.Fatalf("body leaks raw error text %q: %s", rawSentinel, body)
	}
}

// TestPublicLoginHandler500Sanitized is the login-path equivalent of
// TestPublicSignupHandler500Sanitized: an internal mint error must not leak
// raw upstream text through the 500 response.
func TestPublicLoginHandler500Sanitized(t *testing.T) {
	const rawSentinel = "boom-db-detail"

	s := newOnboardingTestService(t)
	// Seed a valid user so the credential check passes; the error fires in mintCliKey.
	hash, _ := bcrypt.GenerateFromPassword([]byte("password1"), bcrypt.DefaultCost)
	s.fakeAuth.users["u@x.com"] = store.User{
		ID: "u1", Email: "u@x.com", PasswordHash: string(hash), AccountID: "acct_u1",
	}
	s.ownerOf("acct_u1", "u1")
	s.fakeKeys.forceErr = errors.New(rawSentinel)

	h := s.PublicLoginHandler(newWindowLimiter(10, time.Minute), 1)
	req := httptest.NewRequest("POST", "/v1/public/login", strings.NewReader(`{"email":"u@x.com","password":"password1"}`))
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	h(w, req)

	if w.Code != 500 {
		t.Fatalf("code = %d, want 500; body: %s", w.Code, w.Body)
	}
	body := w.Body.String()
	if !strings.Contains(body, "internal error") {
		t.Fatalf("body missing 'internal error': %s", body)
	}
	if strings.Contains(body, rawSentinel) {
		t.Fatalf("body leaks raw error text %q: %s", rawSentinel, body)
	}
}

// TestPublicLoginHandlerNonOwnerRefusalIs400: the owner refusal must reach the
// terminal as its own reason — the CLI prints the body's "error" — with the
// status the public API documents for an unmet precondition (docs-site
// errors.mdx: 400), not fall through to a sanitized 500 "internal error".
func TestPublicLoginHandlerNonOwnerRefusalIs400(t *testing.T) {
	s := newOnboardingTestService(t)
	s.seedLoginUser(t, "a@x.com", "u1", "acct_home") // users row only: no owner membership anywhere

	h := s.PublicLoginHandler(newWindowLimiter(10, time.Minute), 1)
	req := httptest.NewRequest("POST", "/v1/public/login", strings.NewReader(`{"email":"a@x.com","password":"password1"}`))
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	h(w, req)

	if w.Code != 400 {
		t.Fatalf("code = %d, want 400; body: %s", w.Code, w.Body)
	}
	var out map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v — body: %s", err, w.Body)
	}
	if !strings.Contains(out["error"], "owner") {
		t.Fatalf("error = %q, want the owner-only reason", out["error"])
	}
	if _, ok := out["api_key"]; ok {
		t.Fatalf("refusal carried an api_key: %s", w.Body)
	}
}

// TestPublicLoginHandlerKeyCapIs429: the cap refusal keeps the status and
// message the public API documents for it (docs-site errors.mdx: 429, "api key
// limit reached (max 25 per account)") instead of a sanitized 500.
func TestPublicLoginHandlerKeyCapIs429(t *testing.T) {
	s := newOnboardingTestService(t)
	s.seedLoginUser(t, "a@x.com", "u1", "acct_home")
	s.ownerOf("acct_home", "u1")
	for i := 0; i < maxApiKeysPerAccount; i++ { // all hand-made: nothing to revoke
		s.addKey("acct_home", fmt.Sprintf("hand-%d", i), fmt.Sprintf("deploy-%d", i), i, -1)
	}

	h := s.PublicLoginHandler(newWindowLimiter(10, time.Minute), 1)
	req := httptest.NewRequest("POST", "/v1/public/login", strings.NewReader(`{"email":"a@x.com","password":"password1"}`))
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	h(w, req)

	if w.Code != 429 {
		t.Fatalf("code = %d, want 429; body: %s", w.Code, w.Body)
	}
	var out map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v — body: %s", err, w.Body)
	}
	if !strings.Contains(out["error"], "api key limit reached (max 25 per account)") {
		t.Fatalf("error = %q, want the documented key-limit message", out["error"])
	}
}
