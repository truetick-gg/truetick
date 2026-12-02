package players

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveOffline(t *testing.T) {
	r := NewResolver()
	uuid, name, err := r.Resolve(context.Background(), "Notch", false)
	if err != nil || name != "Notch" || uuid != OfflineUUID("Notch") {
		t.Fatalf("offline resolve got=%s,%s,%v", uuid, name, err)
	}
}

func TestResolveOnlineFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"069a79f444e94726a5befca90e38aaf5","name":"Notch"}`))
	}))
	defer srv.Close()
	r := &Resolver{HTTP: srv.Client(), BaseURL: srv.URL}
	uuid, name, err := r.Resolve(context.Background(), "notch", true)
	if err != nil || name != "Notch" || uuid != "069a79f4-44e9-4726-a5be-fca90e38aaf5" {
		t.Fatalf("online resolve got=%s,%s,%v", uuid, name, err)
	}
}

func TestResolveOnlineNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	r := &Resolver{HTTP: srv.Client(), BaseURL: srv.URL}
	if _, _, err := r.Resolve(context.Background(), "ghost", true); err != ErrUnknownAccount {
		t.Fatalf("want ErrUnknownAccount got %v", err)
	}
}
