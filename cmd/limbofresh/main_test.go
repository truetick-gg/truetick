package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mchost/internal/limbo/gen"
	"mchost/internal/limbo/piston"
)

func TestCheckFreshness(t *testing.T) {
	supported := []int{775, 776, 777}

	err := checkFreshness("26.4", 778, supported)
	if err == nil {
		t.Fatal("a release on protocol 778 when the limbo speaks up to 777 must fail")
	}
	for _, want := range []string{"26.4", "778", "777"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message must name %q: %v", want, err)
		}
	}

	if err := checkFreshness("26.3", 777, supported); err != nil {
		t.Errorf("the newest supported protocol is fresh: %v", err)
	}
	if err := checkFreshness("26.3.1", 777, supported); err != nil {
		t.Errorf("a patch release that keeps protocol 777 is fresh: %v", err)
	}
	if err := checkFreshness("26.3", 777, []int{777, 775, 776}); err != nil {
		t.Errorf("the maximum must not depend on the order of the set: %v", err)
	}
	if err := checkFreshness("26.3", 777, nil); err == nil {
		t.Error("an empty supported set cannot be fresh")
	}
}

// fakePiston serves Mojang's manifest -> version json -> server jar chain for
// one release whose jar reports proto, wired together by sha1 like the real
// endpoints.
func fakePiston(t *testing.T, release string, proto int) *httptest.Server {
	t.Helper()
	var jarBuf bytes.Buffer
	zw := zip.NewWriter(&jarBuf)
	w, err := zw.Create("version.json")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(w, `{"id":%q,"protocol_version":%d}`, release, proto)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	jar := jarBuf.Bytes()

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	vj := []byte(fmt.Sprintf(`{"id":%q,"downloads":{"server":{"sha1":%q,"url":%q}}}`,
		release, piston.SHA1Hex(jar), srv.URL+"/server.jar"))
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"latest":{"release":%q,"snapshot":"x-snapshot-1"},"versions":[{"id":"x-snapshot-1","type":"snapshot","url":"%s/nope","sha1":"0"},{"id":%q,"type":"release","url":%q,"sha1":%q}]}`,
			release, srv.URL, release, srv.URL+"/version.json", piston.SHA1Hex(vj))
	})
	mux.HandleFunc("/version.json", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(vj) })
	mux.HandleFunc("/server.jar", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(jar) })
	return srv
}

// TestRunFailsOnSyntheticNewProtocol is the freshness gate's acceptance test:
// against the committed supported set, a (synthetic) newest release whose own
// jar reports one protocol more than the limbo speaks must fail the run and
// say which release and protocol; the newest supported protocol must pass.
func TestRunFailsOnSyntheticNewProtocol(t *testing.T) {
	supported := gen.SupportedProtocols()
	newest := supported[len(supported)-1]

	var out bytes.Buffer
	srv := fakePiston(t, "99.1", newest+1)
	if code := run(http.DefaultClient, srv.URL+"/manifest.json", supported, &out); code != 1 {
		t.Fatalf("run = %d, want 1 (stale) for protocol %d; output: %s", code, newest+1, out.String())
	}
	if !strings.Contains(out.String(), "99.1") || !strings.Contains(out.String(), fmt.Sprint(newest+1)) {
		t.Fatalf("output must name the release and its protocol: %s", out.String())
	}

	out.Reset()
	srv = fakePiston(t, "99.0", newest)
	if code := run(http.DefaultClient, srv.URL+"/manifest.json", supported, &out); code != 0 {
		t.Fatalf("run = %d, want 0 for the newest supported protocol %d; output: %s", code, newest, out.String())
	}
}

// TestRunCannotCheckIsItsOwnFailure: when the newest release cannot be
// determined (piston-meta down, a jar that fails its sha1), the run fails
// with a different code and says it could not check — never "OK".
func TestRunCannotCheckIsItsOwnFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	var out bytes.Buffer
	if code := run(http.DefaultClient, srv.URL+"/manifest.json", []int{777}, &out); code != 2 {
		t.Fatalf("run = %d, want 2 (could not check); output: %s", code, out.String())
	}
	if strings.Contains(out.String(), "OK") {
		t.Fatalf("a run that could not check must not say OK: %s", out.String())
	}
}
