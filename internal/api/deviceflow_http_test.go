package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDeviceStartReturnsCodes(t *testing.T) {
	s := newDeviceFlowTestService(t)
	h := s.DeviceStartHandler(newWindowLimiter(10, time.Minute), 1, "https://panel.example/dashboard/cli-auth", "https://panel.example/device")
	req := httptest.NewRequest("POST", "/v1/public/device/start", nil)
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	h(w, req)
	if w.Code != 200 {
		t.Fatalf("code %d", w.Code)
	}
	var out map[string]string
	json.Unmarshal(w.Body.Bytes(), &out)
	if out["device_code"] == "" || out["user_code"] == "" || !strings.Contains(out["verify_url"], out["user_code"]) {
		t.Fatalf("resp %v", out)
	}
}

func TestDeviceStartRateLimited(t *testing.T) {
	s := newDeviceFlowTestService(t)
	h := s.DeviceStartHandler(newWindowLimiter(1, time.Minute), 1, "https://panel.example/dashboard/cli-auth", "https://panel.example/device")
	mk := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/public/device/start", nil)
		req.Header.Set("X-Forwarded-For", "9.9.9.9")
		w := httptest.NewRecorder()
		h(w, req)
		return w
	}
	_ = mk() // first call uses the window
	if w := mk(); w.Code != 429 {
		t.Fatalf("second call = %d, want 429", w.Code)
	}
}

// TestDeviceStartRateLimitedRetryAfterMatchesWindow: Retry-After must reflect
// the caller's actual remaining window (deviceStartLim is a fixed 1-hour
// window in production), not a hard-coded constant unrelated to it.
func TestDeviceStartRateLimitedRetryAfterMatchesWindow(t *testing.T) {
	s := newDeviceFlowTestService(t)
	lim := newWindowLimiter(1, 30*time.Minute)
	fixedNow := time.Unix(1_700_000_000, 0)
	lim.now = func() time.Time { return fixedNow }
	h := s.DeviceStartHandler(lim, 1, "https://panel.example/dashboard/cli-auth", "https://panel.example/device")
	mk := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/public/device/start", nil)
		req.Header.Set("X-Forwarded-For", "9.9.9.9")
		w := httptest.NewRecorder()
		h(w, req)
		return w
	}
	_ = mk() // consumes the window
	fixedNow = fixedNow.Add(5 * time.Minute)
	w := mk()
	if w.Code != 429 {
		t.Fatalf("code %d", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "1500" { // 25 min left of 30
		t.Fatalf("Retry-After = %q, want 1500", got)
	}
}

func TestDevicePollPending(t *testing.T) {
	s := newDeviceFlowTestService(t)
	s.fakeDC.pollSeq = []pollResult{{"pending", ""}}
	h := s.DevicePollHandler(newWindowLimiter(60, time.Minute), 1)
	req := httptest.NewRequest("POST", "/v1/public/device/poll", strings.NewReader(`{"device_code":"dev-1"}`))
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	h(w, req)
	var out map[string]string
	json.Unmarshal(w.Body.Bytes(), &out)
	if out["status"] != "pending" {
		t.Fatalf("status = %q, want pending", out["status"])
	}
	if _, ok := out["api_key"]; ok {
		t.Fatal("api_key must not be present in pending response")
	}
}

// TestDevicePollRateLimitedRetryAfterMatchesWindow: same as the device/start
// case above but for /v1/public/device/poll, keyed by device_code
// (devicePollLim is a fixed 1-hour window in production).
func TestDevicePollRateLimitedRetryAfterMatchesWindow(t *testing.T) {
	s := newDeviceFlowTestService(t)
	s.fakeDC.pollSeq = []pollResult{{"pending", ""}, {"pending", ""}}
	lim := newWindowLimiter(1, time.Hour)
	fixedNow := time.Unix(1_700_000_000, 0)
	lim.now = func() time.Time { return fixedNow }
	h := s.DevicePollHandler(lim, 1)
	mk := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/public/device/poll", strings.NewReader(`{"device_code":"dev-1"}`))
		req.Header.Set("X-Forwarded-For", "9.9.9.9")
		w := httptest.NewRecorder()
		h(w, req)
		return w
	}
	_ = mk() // consumes the window
	fixedNow = fixedNow.Add(45 * time.Minute)
	w := mk()
	if w.Code != 429 {
		t.Fatalf("code %d", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "900" { // 15 min left of 60
		t.Fatalf("Retry-After = %q, want 900", got)
	}
}

func TestDevicePollApprovedThenConsumed(t *testing.T) {
	s := newDeviceFlowTestService(t)
	s.fakeDC.pollSeq = []pollResult{{"approved", "ttk_s"}, {"consumed", ""}}
	h := s.DevicePollHandler(newWindowLimiter(60, time.Minute), 1)
	call := func() map[string]string {
		req := httptest.NewRequest("POST", "/v1/public/device/poll", strings.NewReader(`{"device_code":"dev-1"}`))
		req.Header.Set("X-Forwarded-For", "9.9.9.9")
		w := httptest.NewRecorder()
		h(w, req)
		var out map[string]string
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	if a := call(); a["status"] != "approved" || a["api_key"] != "ttk_s" {
		t.Fatalf("first %v", a)
	}
	if b := call(); b["api_key"] != "" {
		t.Fatalf("second leaked key: %v", b)
	}
}
