package fleet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDOCreateNodePollsUntilActive(t *testing.T) {
	getCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v2/droplets":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"droplet": map[string]any{"id": 123, "status": "new"}})
		case r.Method == http.MethodGet && r.URL.Path == "/v2/droplets/123":
			getCalls++
			d := map[string]any{"id": 123, "status": "new"}
			if getCalls >= 2 {
				d = map[string]any{"id": 123, "status": "active",
					"networks": map[string]any{"v4": []map[string]any{
						{"ip_address": "10.0.0.9", "type": "private"},
						{"ip_address": "1.2.3.4", "type": "public"},
					}}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"droplet": d})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := NewDOProvider(srv.URL, "tok", "mchost-fleet")
	p.pollInterval = time.Millisecond
	inst, err := p.CreateNode(context.Background(), NodeSpec{
		Name: "eu-burst-1", Region: "fra1", Size: "c-2", Image: "ubuntu-24-04-x64",
		UserData: "#!/bin/sh", Tags: []string{"mchost-fleet"},
	})
	if err != nil {
		t.Fatalf("CreateNode: %v", err)
	}
	if inst.InstanceID != "123" || inst.PublicIP != "1.2.3.4" || inst.Status != "active" {
		t.Fatalf("got %+v, want id=123 ip=1.2.3.4 active", inst)
	}
	if getCalls < 2 {
		t.Fatalf("expected polling (>=2 GETs), got %d", getCalls)
	}
}

func TestDODestroyNode(t *testing.T) {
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
	p := NewDOProvider(srv.URL, "tok", "mchost-fleet")
	if err := p.DestroyNode(context.Background(), "123"); err != nil {
		t.Fatalf("DestroyNode: %v", err)
	}
	if deleted != "/v2/droplets/123" {
		t.Fatalf("deleted path = %q", deleted)
	}
}

func TestDOListNodesByTag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tag_name") != "mchost-fleet" {
			t.Errorf("missing tag_name filter: %s", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"droplets": []map[string]any{
			{"id": 7, "status": "active", "networks": map[string]any{"v4": []map[string]any{{"ip_address": "5.6.7.8", "type": "public"}}}},
		}})
	}))
	defer srv.Close()
	p := NewDOProvider(srv.URL, "tok", "mchost-fleet")
	got, err := p.ListNodes(context.Background())
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if len(got) != 1 || got[0].InstanceID != "7" || got[0].PublicIP != "5.6.7.8" {
		t.Fatalf("got %+v", got)
	}
}

func TestDOCreateNodeAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"bad size"}`))
	}))
	defer srv.Close()
	p := NewDOProvider(srv.URL, "tok", "mchost-fleet")
	if _, err := p.CreateNode(context.Background(), NodeSpec{Name: "x", Region: "fra1", Size: "bad"}); err == nil {
		t.Fatal("expected error on 422")
	}
}

func TestDOCreateNodeCancelledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// POST returns an id; every GET stays "new" (never active).
		_ = json.NewEncoder(w).Encode(map[string]any{"droplet": map[string]any{"id": 1, "status": "new"}})
	}))
	defer srv.Close()
	p := NewDOProvider(srv.URL, "tok", "mchost-fleet")
	p.pollInterval = 5 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if _, err := p.CreateNode(ctx, NodeSpec{Name: "x", Region: "fra1", Size: "c-2", Image: "ubuntu"}); err == nil {
		t.Fatal("expected error when context is cancelled mid-poll")
	}
}
