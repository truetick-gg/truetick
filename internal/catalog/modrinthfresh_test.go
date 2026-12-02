package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// modrinthStub serves the two requests the probe makes. /v2/projects returns
// every asked id except "gone" and "unlisted"; /v2/project/<id>/version answers
// by id: "gone" → 404, "broken" → 500, "hang" → no answer until the client
// gives up, anything else → an empty version list. seen records each request.
func modrinthStub(t *testing.T) (*Service, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Path == "/v2/projects" {
			var ids []string
			if err := json.Unmarshal([]byte(r.URL.Query().Get("ids")), &ids); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var out []map[string]string
			for _, id := range ids {
				switch id {
				case "gone", "unlisted":
				case "Chunky":
					out = append(out, map[string]string{"id": "fALzjamp", "slug": "chunky"}) // asked by slug, answered by id
				default:
					out = append(out, map[string]string{"id": id, "slug": strings.ToLower(id) + "-slug"})
				}
			}
			json.NewEncoder(w).Encode(out)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/project/"), "/version")
		switch id {
		case "gone":
			http.NotFound(w, r)
		case "broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "hang":
			<-r.Context().Done()
		default:
			w.Write([]byte("[]"))
		}
	}))
	t.Cleanup(srv.Close)
	return NewWithModrinthBase(srv.URL, "", ""), &seen
}

func TestModrinthFreshAllAnswered(t *testing.T) {
	s, seen := modrinthStub(t)
	if !s.ModrinthFresh(context.Background(), []string{"1u6JkXh5", "5kZMR4tZ:2.1.0"}, "PAPER", "1.21.11") {
		t.Fatal("every request answered: want up")
	}
	if len(*seen) != 3 || !strings.HasPrefix((*seen)[0], "/v2/projects?") {
		t.Fatalf("want the bulk lookup first, then one version list per project, got %v", *seen)
	}
	for _, q := range (*seen)[1:] {
		// The version pin is not part of the project path, and the filters are
		// the ones itzg asks with: its loader for the type, the game version.
		if strings.Contains(q, "2.1.0") || !strings.Contains(q, "loaders=%5B%22paper%22%5D") || !strings.Contains(q, "game_versions=%5B%221.21.11%22%5D") {
			t.Fatalf("unexpected request %q", q)
		}
	}
}

// A project Modrinth no longer returns fails itzg's whole run: opening the
// window on it would send the owner's start into a certain failure (review I2).
func TestModrinthFreshMissingProjectIsDown(t *testing.T) {
	s, _ := modrinthStub(t)
	if s.ModrinthFresh(context.Background(), []string{"1u6JkXh5", "unlisted"}, "PAPER", "1.21.11") {
		t.Fatal("bulk lookup did not return a project: want down")
	}
	if s.ModrinthFresh(context.Background(), []string{"1u6JkXh5", "gone"}, "PAPER", "1.21.11") {
		t.Fatal("version list 404: want down")
	}
}

// A slug in the list is found by the project's slug in the bulk answer.
func TestModrinthFreshMatchesSlugs(t *testing.T) {
	s, _ := modrinthStub(t)
	if !s.ModrinthFresh(context.Background(), []string{"Chunky"}, "PAPER", "1.21.11") {
		t.Fatal("a ref by slug (any case) answered under its id: want up")
	}
}

func TestModrinthFreshOneFailureIsDown(t *testing.T) {
	s, _ := modrinthStub(t)
	if s.ModrinthFresh(context.Background(), []string{"1u6JkXh5", "broken"}, "PAPER", "1.21.11") {
		t.Fatal("a 500 is not an answer a boot can use: want down")
	}
}

// One failure decides it: the requests still hanging are cancelled rather than
// waited out, with no deadline from the caller.
func TestModrinthFreshFailureCancelsTheRest(t *testing.T) {
	s, _ := modrinthStub(t)
	start := time.Now()
	if s.ModrinthFresh(context.Background(), []string{"hang", "broken"}, "PAPER", "1.21.11") {
		t.Fatal("want down")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("took %v: the hung request must be cancelled by the 500, not waited for", took)
	}
}

// The 2026-09-26 shape: the API accepts the request and never answers. With no
// deadline from the caller, the probe's own freshDeadline ends it.
func TestModrinthFreshHangIsDownWithinOwnDeadline(t *testing.T) {
	s, _ := modrinthStub(t)
	start := time.Now()
	if s.ModrinthFresh(context.Background(), []string{"hang"}, "PAPER", "1.21.11") {
		t.Fatal("a hung request: want down")
	}
	if took := time.Since(start); took < freshDeadline-time.Second || took > freshDeadline+2*time.Second {
		t.Fatalf("probe took %v; want it bounded by freshDeadline (%v)", took, freshDeadline)
	}
}

func TestModrinthFreshNoRefs(t *testing.T) {
	s, _ := modrinthStub(t)
	if s.ModrinthFresh(context.Background(), nil, "PAPER", "1.21.11") {
		t.Fatal("nothing asked is nothing answered: want false")
	}
}

func TestItzgLoader(t *testing.T) {
	for typ, want := range map[string]string{"": "paper", "PAPER": "paper", "PURPUR": "purpur", "FABRIC": "fabric", "NEOFORGE": "neoforge", "VANILLA": "datapack"} {
		if got := itzgLoader(typ); got != want {
			t.Errorf("itzgLoader(%q) = %q, want %q", typ, got, want)
		}
	}
}
