package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/connectivity"
)

func okProbe(name string) healthProbe {
	return healthProbe{name: name, fn: func(context.Context) error { return nil }}
}

func failProbe(name string, err error) healthProbe {
	return healthProbe{name: name, fn: func(context.Context) error { return err }}
}

func doHealthz(t *testing.T, h http.HandlerFunc) (int, map[string]any, http.Header) {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON (%v): %q", err, rec.Body.String())
	}
	return rec.Code, body, rec.Header()
}

func TestHealthzOKWhenAllProbesPass(t *testing.T) {
	h := healthzHandler(time.Second, []healthProbe{okProbe("db"), okProbe("docker")})
	code, body, _ := doHealthz(t, h)
	if code != http.StatusOK {
		t.Fatalf("code = %d, want 200", code)
	}
	if body["status"] != "ok" {
		t.Errorf("status = %v, want ok", body["status"])
	}
	checks, _ := body["checks"].(map[string]any)
	if checks["db"] != "ok" || checks["docker"] != "ok" {
		t.Errorf("checks = %v, want both ok", checks)
	}
}

// The whole point of the endpoint: a broken dependency must make the deploy job
// fail, so a failing probe has to be a non-2xx that `curl -f` rejects. A 200 with
// a "fail" body would keep the ssh block green — exactly the bug this closes.
func TestHealthzFailsWhenOneProbeFails(t *testing.T) {
	h := healthzHandler(time.Second, []healthProbe{
		okProbe("docker"),
		failProbe("db", errors.New("connection refused")),
	})
	code, body, _ := doHealthz(t, h)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503", code)
	}
	if body["status"] != "fail" {
		t.Errorf("status = %v, want fail", body["status"])
	}
	checks, _ := body["checks"].(map[string]any)
	if checks["db"] != "fail" {
		t.Errorf("db check = %v, want fail", checks["db"])
	}
	if checks["docker"] != "ok" {
		t.Errorf("docker check = %v, want ok (only db was broken)", checks["docker"])
	}
}

// /healthz is unauthenticated so the deploy can curl it without a key. A driver
// error can carry the DSN (user, password, host), so the response body must
// carry the verdict only — the detail goes to the log, where it is already private.
func TestHealthzBodyCarriesNoErrorDetail(t *testing.T) {
	secret := "postgres://mchost:hunter2@10.0.0.7:5432/mchost"
	h := healthzHandler(time.Second, []healthProbe{failProbe("db", errors.New("dial "+secret+": refused"))})
	_, _, _ = doHealthz(t, h)

	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "10.0.0.7") {
		t.Fatalf("response leaked probe error detail: %q", rec.Body.String())
	}
}

// A hung dependency must not hang the deploy job: the handler answers within the
// budget and reports the stuck probe as failed rather than waiting on it.
func TestHealthzTimesOutSlowProbe(t *testing.T) {
	blocked := make(chan struct{})
	defer close(blocked)
	slow := healthProbe{name: "db", fn: func(ctx context.Context) error {
		select {
		case <-blocked:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}

	start := time.Now()
	h := healthzHandler(50*time.Millisecond, []healthProbe{slow})
	code, body, _ := doHealthz(t, h)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("handler blocked for %v — probe timeout not enforced", elapsed)
	}
	if code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503 for a stuck probe", code)
	}
	checks, _ := body["checks"].(map[string]any)
	if checks["db"] != "fail" {
		t.Errorf("db check = %v, want fail", checks["db"])
	}
}

// Probes run concurrently: three 40ms probes must not serialise into 120ms.
// The deploy gate is retried in a loop, so a slow answer costs real wall clock.
func TestHealthzRunsProbesConcurrently(t *testing.T) {
	slowOK := func(name string) healthProbe {
		return healthProbe{name: name, fn: func(ctx context.Context) error {
			select {
			case <-time.After(40 * time.Millisecond):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
	}
	h := healthzHandler(time.Second, []healthProbe{slowOK("a"), slowOK("b"), slowOK("c")})
	start := time.Now()
	code, _, _ := doHealthz(t, h)
	elapsed := time.Since(start)
	if code != http.StatusOK {
		t.Fatalf("code = %d, want 200", code)
	}
	if elapsed > 100*time.Millisecond {
		t.Errorf("three 40ms probes took %v — they ran serially", elapsed)
	}
}

// A cached 200 from an intermediary would defeat the gate.
func TestHealthzIsNotCacheable(t *testing.T) {
	h := healthzHandler(time.Second, []healthProbe{okProbe("db")})
	_, _, hdr := doHealthz(t, h)
	if cc := hdr.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

// The agent has no DB: its liveness is "docker answers" plus "the control link
// is not broken". A gRPC conn sitting Idle is healthy — grpc parks a conn with
// no active RPCs there, and the agent's stream is long-lived but bursty — while
// TransientFailure and Shutdown mean the node is cut off from control.
func TestControlLinkProbeAcceptsReadyAndIdle(t *testing.T) {
	for _, st := range []connectivity.State{connectivity.Ready, connectivity.Idle, connectivity.Connecting} {
		p := controlLinkProbe(func() connectivity.State { return st })
		if err := p.fn(context.Background()); err != nil {
			t.Errorf("state %v: got error %v, want healthy", st, err)
		}
	}
}

func TestControlLinkProbeRejectsBrokenStates(t *testing.T) {
	for _, st := range []connectivity.State{connectivity.TransientFailure, connectivity.Shutdown} {
		p := controlLinkProbe(func() connectivity.State { return st })
		if err := p.fn(context.Background()); err == nil {
			t.Errorf("state %v: got healthy, want error", st)
		}
	}
}
