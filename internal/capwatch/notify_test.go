package capwatch

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNotifierPostsToDiscord(t *testing.T) {
	var got map[string]string
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(204)
	}))
	defer srv.Close()
	n := NewNotifier(srv.URL, srv.Client(), func(string, ...any) {})
	n("subj", "body")
	if got == nil || !strings.Contains(got["content"], "subj") || !strings.Contains(got["content"], "body") {
		t.Fatalf("discord payload wrong: %v", got)
	}
	// Discord — единственный рельс (ADR-0058): ровно один исходящий вызов,
	// никакого письма рядом с ним.
	if calls != 1 {
		t.Fatalf("want exactly one outbound call (discord only), got %d", calls)
	}
}

func TestNotifierChannelOptionalAndFailureSurvivable(t *testing.T) {
	// Канал выключен (вебхук пуст) — не паникует и ничего не шлёт.
	n := NewNotifier("", nil, func(string, ...any) {})
	n("s", "b")
	// Discord 500 логируется и не роняет вызывающего.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	var logged string
	n2 := NewNotifier(srv.URL, srv.Client(), func(f string, a ...any) { logged = fmt.Sprintf(f, a...) })
	n2("s2", "b2")
	if !strings.Contains(logged, "status 500") {
		t.Fatalf("discord failure must be logged, got %q", logged)
	}
}

func TestNotifierTruncatesDiscord(t *testing.T) {
	var content string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]string
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		content = m["content"]
		w.WriteHeader(204)
	}))
	defer srv.Close()
	n := NewNotifier(srv.URL, srv.Client(), func(string, ...any) {})
	n("s", strings.Repeat("x", 3000))
	if len(content) > 2000 {
		t.Fatalf("discord content over 2000 chars: %d", len(content))
	}
}
