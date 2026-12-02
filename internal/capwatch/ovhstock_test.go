package capwatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStockFetchFiltersRegionDatacenters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("planCode") != "25rises01-v1" {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(`[{"planCode":"25rises01-v1","datacenters":[
			{"datacenter":"bhs","availability":"1H-high"},
			{"datacenter":"gra","availability":"unavailable"},
			{"datacenter":"sgp","availability":"72H"}]}]`))
	}))
	defer srv.Close()
	s := NewStockChecker(srv.URL, []PlanStock{{PlanCode: "25rises01-v1", Label: "RISE-S"}},
		map[string][]string{"na": {"bhs"}, "eu": {"gra", "rbx"}}, srv.Client(), func(string, ...any) {})
	got := s.Fetch(context.Background(), "na")
	if !strings.Contains(got, "RISE-S @ bhs: 1H-high") || strings.Contains(got, "gra") || strings.Contains(got, "sgp") {
		t.Fatalf("wrong stock lines: %q", got)
	}
	if eu := s.Fetch(context.Background(), "eu"); !strings.Contains(eu, "RISE-S @ gra: unavailable") {
		t.Fatalf("eu stock wrong: %q", eu)
	}
}

func TestStockFetchErrorsAreNonFatal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	s := NewStockChecker(srv.URL, []PlanStock{{PlanCode: "x", Label: "X"}},
		map[string][]string{"na": {"bhs"}}, srv.Client(), func(string, ...any) {})
	if got := s.Fetch(context.Background(), "na"); got != "" {
		t.Fatalf("want empty on error, got %q", got)
	}
}

func TestStockUnknownRegionEmpty(t *testing.T) {
	s := NewStockChecker("http://127.0.0.1:0", []PlanStock{{PlanCode: "x", Label: "X"}},
		map[string][]string{"na": {"bhs"}}, nil, func(string, ...any) {})
	if got := s.Fetch(context.Background(), "mars"); got != "" {
		t.Fatalf("unknown region must be empty, got %q", got)
	}
}
