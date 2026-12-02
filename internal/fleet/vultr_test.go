package fleet

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestVultrCreateNodePollsUntilIP(t *testing.T) {
	getCalls := 0
	var gotUserData string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v2/bare-metals":
			var body struct {
				Region, Plan, UserData string `json:"-"`
				OsID                   int    `json:"os_id"`
			}
			// decode loosely to capture user_data + os_id
			var raw map[string]any
			_ = json.NewDecoder(r.Body).Decode(&raw)
			if s, ok := raw["user_data"].(string); ok {
				gotUserData = s
			}
			_ = body
			_ = json.NewEncoder(w).Encode(map[string]any{"bare_metal": map[string]any{"id": "bm-1", "status": "pending", "main_ip": "0.0.0.0"}})
		case r.Method == http.MethodGet && r.URL.Path == "/v2/bare-metals/bm-1":
			getCalls++
			bm := map[string]any{"id": "bm-1", "status": "pending", "main_ip": "0.0.0.0"}
			if getCalls >= 2 {
				bm = map[string]any{"id": "bm-1", "status": "active", "main_ip": "9.9.9.9"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"bare_metal": bm})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := NewVultrProvider(srv.URL, "tok", "mchost-fleet")
	p.pollInterval = time.Millisecond
	inst, err := p.CreateNode(context.Background(), NodeSpec{
		Name: "eu-burst-2", Region: "ams", Size: "vbm-4c-32gb", Image: "2284", // os_id
		UserData: "#!/bin/sh\necho hi", Tags: []string{"mchost-fleet"},
	})
	if err != nil {
		t.Fatalf("CreateNode: %v", err)
	}
	if inst.InstanceID != "bm-1" || inst.PublicIP != "9.9.9.9" || inst.Status != "active" {
		t.Fatalf("got %+v", inst)
	}
	if getCalls < 2 {
		t.Fatalf("expected polling (>=2 GETs), got %d", getCalls)
	}
	// user_data must be base64 of the raw script.
	dec, _ := base64.StdEncoding.DecodeString(gotUserData)
	if string(dec) != "#!/bin/sh\necho hi" {
		t.Fatalf("user_data not base64-encoded raw script: %q", gotUserData)
	}
}

func TestVultrCreateRejectsBadOsID(t *testing.T) {
	p := NewVultrProvider("http://unused", "tok", "mchost-fleet")
	if _, err := p.CreateNode(context.Background(), NodeSpec{Image: "not-an-int", Region: "ams", Size: "vbm"}); err == nil {
		t.Fatal("expected error for non-integer os_id (Image)")
	}
}

func TestVultrDestroyNode(t *testing.T) {
	var deleted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	p := NewVultrProvider(srv.URL, "tok", "mchost-fleet")
	if err := p.DestroyNode(context.Background(), "bm-1"); err != nil {
		t.Fatalf("DestroyNode: %v", err)
	}
	if deleted != "/v2/bare-metals/bm-1" {
		t.Fatalf("deleted = %q", deleted)
	}
}

func TestVultrListNodesFiltersByTag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"bare_metals": []map[string]any{
			{"id": "bm-1", "status": "active", "main_ip": "9.9.9.9", "tag": "mchost-fleet"},
			{"id": "bm-2", "status": "active", "main_ip": "8.8.8.8", "tag": "someone-else"},
		}})
	}))
	defer srv.Close()
	p := NewVultrProvider(srv.URL, "tok", "mchost-fleet")
	got, err := p.ListNodes(context.Background())
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if len(got) != 1 || got[0].InstanceID != "bm-1" {
		t.Fatalf("tag filter failed: %+v", got)
	}
}

func TestVultrCreateNodeCancelledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// POST returns an id; every GET stays pending with 0.0.0.0.
		_ = json.NewEncoder(w).Encode(map[string]any{"bare_metal": map[string]any{"id": "bm-1", "status": "pending", "main_ip": "0.0.0.0"}})
	}))
	defer srv.Close()
	p := NewVultrProvider(srv.URL, "tok", "mchost-fleet")
	p.pollInterval = 5 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if _, err := p.CreateNode(ctx, NodeSpec{Name: "x", Region: "ams", Size: "vbm", Image: "2284"}); err == nil {
		t.Fatal("expected error when context is cancelled mid-poll")
	}
}
