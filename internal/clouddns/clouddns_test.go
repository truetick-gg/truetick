package clouddns

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// cfStub is a minimal Cloudflare DNS API v4 stub: it holds records in a map and
// answers list/create/patch/delete for the A-record endpoints used by Cloudflare.
type cfStub struct {
	mu      sync.Mutex
	records map[string]Record // keyed by record id
	nextID  int
	calls   []string
}

func newCFStub() *cfStub { return &cfStub{records: map[string]Record{}} }

func (s *cfStub) handler() http.Handler {
	mux := http.NewServeMux()
	// GET /zones/z1/dns_records?type=A&name=<name>  and generic list
	mux.HandleFunc("/client/v4/zones/z1/dns_records", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			s.calls = append(s.calls, "list:"+r.URL.Query().Get("name"))
			name := r.URL.Query().Get("name")
			var out []Record
			for _, rec := range s.records {
				if name == "" || rec.Name == name {
					out = append(out, rec)
				}
			}
			writeCF(w, out)
		case http.MethodPost:
			var body struct{ Name, Content, Comment string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.nextID++
			id := "rec" + itoa(s.nextID)
			s.records[id] = Record{ID: id, Name: body.Name, Content: body.Content, Comment: body.Comment}
			s.calls = append(s.calls, "create:"+body.Name)
			writeCFOne(w, s.records[id])
		}
	})
	return mux
}

// handlerWithMutations is handler() plus a trailing-id handler for
// /client/v4/zones/z1/dns_records/<id> supporting PATCH (update Content) and
// DELETE (remove by id), so UpsertA's update path and DeleteA can be exercised.
func (s *cfStub) handlerWithMutations() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/client/v4/zones/z1/dns_records", s.handler())
	mux.HandleFunc("/client/v4/zones/z1/dns_records/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		id := strings.TrimPrefix(r.URL.Path, "/client/v4/zones/z1/dns_records/")
		switch r.Method {
		case http.MethodPatch:
			var body struct{ Name, Content, Comment string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec, ok := s.records[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			rec.Content, rec.Comment = body.Content, body.Comment
			s.records[id] = rec
			s.calls = append(s.calls, "patch:"+id)
			writeCFOne(w, rec)
		case http.MethodDelete:
			delete(s.records, id)
			s.calls = append(s.calls, "delete:"+id)
			writeCFOne(w, Record{ID: id})
		}
	})
	return mux
}

func TestUpsertCreatesWhenAbsent(t *testing.T) {
	stub := newCFStub()
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()
	c := NewCloudflare("z1", "tok", srv.URL+"/client/v4", MarkerFor("truetick.gg"))
	if err := c.UpsertA(context.Background(), "foo.truetick.gg", "1.2.3.4"); err != nil {
		t.Fatalf("UpsertA: %v", err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.records) != 1 {
		t.Fatalf("want 1 record, got %d", len(stub.records))
	}
	for _, rec := range stub.records {
		if rec.Name != "foo.truetick.gg" || rec.Content != "1.2.3.4" {
			t.Fatalf("bad record: %+v", rec)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func writeCF(w http.ResponseWriter, recs []Record) {
	type cfRec struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Content string `json:"content"`
		Comment string `json:"comment"`
	}
	out := struct {
		Success bool    `json:"success"`
		Result  []cfRec `json:"result"`
	}{Success: true}
	for _, r := range recs {
		out.Result = append(out.Result, cfRec{r.ID, r.Name, r.Content, r.Comment})
	}
	_ = json.NewEncoder(w).Encode(out)
}

func writeCFOne(w http.ResponseWriter, rec Record) {
	out := struct {
		Success bool `json:"success"`
		Result  struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Content string `json:"content"`
			Comment string `json:"comment"`
		} `json:"result"`
	}{Success: true}
	out.Result.ID, out.Result.Name, out.Result.Content, out.Result.Comment = rec.ID, rec.Name, rec.Content, rec.Comment
	_ = json.NewEncoder(w).Encode(out)
}

func TestUpsertUpdatesWhenPresentAndDeleteTolerant(t *testing.T) {
	stub := newCFStub()
	srv := httptest.NewServer(stub.handlerWithMutations())
	defer srv.Close()
	c := NewCloudflare("z1", "tok", srv.URL+"/client/v4", MarkerFor("truetick.gg"))
	ctx := context.Background()
	if err := c.UpsertA(ctx, "foo.truetick.gg", "1.1.1.1"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpsertA(ctx, "foo.truetick.gg", "2.2.2.2"); err != nil { // update path
		t.Fatal(err)
	}
	recs, _ := c.ListA(ctx)
	if len(recs) != 1 || recs[0].Content != "2.2.2.2" {
		t.Fatalf("want single record ip 2.2.2.2, got %+v", recs)
	}
	if err := c.DeleteA(ctx, "foo.truetick.gg"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteA(ctx, "foo.truetick.gg"); err != nil { // already gone -> success
		t.Fatalf("delete of missing record should succeed: %v", err)
	}
}

// countingHandler serves the A-record list endpoint and lets each test vary the
// response by request ordinal via respond. It counts every request it handles.
type countingHandler struct {
	hits    atomic.Int32
	respond func(w http.ResponseWriter, n int32)
}

func (h *countingHandler) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/client/v4/zones/z1/dns_records", func(w http.ResponseWriter, r *http.Request) {
		n := h.hits.Add(1)
		h.respond(w, n)
	})
	return mux
}

func TestDoRetriesOn5xxThenSucceeds(t *testing.T) {
	h := &countingHandler{respond: func(w http.ResponseWriter, n int32) {
		if n < 3 { // first two attempts fail with 500
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeCF(w, nil) // third attempt: valid empty list
	}}
	srv := httptest.NewServer(h.handler())
	defer srv.Close()
	c := NewCloudflare("z1", "tok", srv.URL+"/client/v4", MarkerFor("truetick.gg"))
	if _, err := c.ListA(context.Background()); err != nil {
		t.Fatalf("ListA should succeed after retries: %v", err)
	}
	if got := h.hits.Load(); got != 3 {
		t.Fatalf("want exactly 3 requests (2 retries), got %d", got)
	}
}

func TestDoReturnsErrorWhenAlways5xx(t *testing.T) {
	h := &countingHandler{respond: func(w http.ResponseWriter, _ int32) {
		w.WriteHeader(http.StatusInternalServerError)
	}}
	srv := httptest.NewServer(h.handler())
	defer srv.Close()
	c := NewCloudflare("z1", "tok", srv.URL+"/client/v4", MarkerFor("truetick.gg"))
	if _, err := c.ListA(context.Background()); err == nil {
		t.Fatal("ListA should return an error when every attempt is 500")
	}
	if got := h.hits.Load(); got != 3 {
		t.Fatalf("want exactly 3 attempts before giving up, got %d", got)
	}
}

func TestDoReturnsErrorOnSuccessFalseWithoutRetry(t *testing.T) {
	// HTTP 200 but the Cloudflare envelope reports a logical failure: this must
	// be reported as an error and must NOT be retried.
	h := &countingHandler{respond: func(w http.ResponseWriter, _ int32) {
		_ = json.NewEncoder(w).Encode(struct {
			Success bool `json:"success"`
			Errors  []struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"errors"`
		}{Success: false, Errors: []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{{Code: 1004, Message: "DNS Validation Error"}}})
	}}
	srv := httptest.NewServer(h.handler())
	defer srv.Close()
	c := NewCloudflare("z1", "tok", srv.URL+"/client/v4", MarkerFor("truetick.gg"))
	if _, err := c.ListA(context.Background()); err == nil {
		t.Fatal("ListA should return an error when success=false")
	}
	if got := h.hits.Load(); got != 1 {
		t.Fatalf("success=false is a logical failure and must not retry: want 1 request, got %d", got)
	}
}

func TestUpsertAWithCommentWritesTheCallersComment(t *testing.T) {
	stub := newCFStub()
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()
	c := NewCloudflare("z1", "tok", srv.URL+"/client/v4", MarkerFor("truetick.gg"))
	if err := c.UpsertAWithComment(context.Background(), "alias.truetick.gg", "1.2.3.4", "alias pin"); err != nil {
		t.Fatalf("UpsertAWithComment: %v", err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.records) != 1 {
		t.Fatalf("want 1 record, got %d", len(stub.records))
	}
	for _, rec := range stub.records {
		if rec.Name != "alias.truetick.gg" || rec.Content != "1.2.3.4" {
			t.Fatalf("bad record: %+v", rec)
		}
		if rec.Comment != "alias pin" {
			t.Fatalf("comment = %q, want %q", rec.Comment, "alias pin")
		}
	}
}

// TestUpsertAStillStampsTheMarker guards the refactor that gave UpsertA and
// UpsertAWithComment a shared body: plain UpsertA must still stamp the
// client's own Marker(), never a caller-supplied comment.
func TestUpsertAStillStampsTheMarker(t *testing.T) {
	stub := newCFStub()
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()
	marker := MarkerFor("truetick.gg")
	c := NewCloudflare("z1", "tok", srv.URL+"/client/v4", marker)
	if err := c.UpsertA(context.Background(), "foo.truetick.gg", "1.2.3.4"); err != nil {
		t.Fatalf("UpsertA: %v", err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.records) != 1 {
		t.Fatalf("want 1 record, got %d", len(stub.records))
	}
	for _, rec := range stub.records {
		if rec.Comment != marker {
			t.Fatalf("comment = %q, want marker %q", rec.Comment, marker)
		}
	}
}

func TestMarkerForIsEnvironmentScoped(t *testing.T) {
	prod := MarkerFor("truetick.gg")
	dev := MarkerFor("dev.truetick.gg")
	if prod == dev {
		t.Fatalf("prod and dev markers must differ, both = %q", prod)
	}
	if prod != "mchost-region-less:truetick.gg" {
		t.Fatalf("MarkerFor = %q", prod)
	}
}

func TestUpsertStampsClientMarkerAndRestampsOnDrift(t *testing.T) {
	stub := newCFStub()
	srv := httptest.NewServer(stub.handlerWithMutations())
	defer srv.Close()
	marker := MarkerFor("truetick.gg")
	c := NewCloudflare("z1", "tok", srv.URL+"/client/v4", marker)
	ctx := context.Background()
	if c.Marker() != marker {
		t.Fatalf("Marker() = %q, want %q", c.Marker(), marker)
	}
	if err := c.UpsertA(ctx, "foo.truetick.gg", "1.1.1.1"); err != nil {
		t.Fatal(err)
	}
	recs, _ := c.ListA(ctx)
	if len(recs) != 1 || recs[0].Comment != marker {
		t.Fatalf("create must stamp the client marker, got %+v", recs)
	}
	// Simulate a record written by an OLDER release (legacy unscoped marker) whose
	// IP is already correct: the upsert must still re-stamp it, otherwise the sweep
	// would never recognise it as ours and the orphan would leak forever.
	stub.mu.Lock()
	for id, r := range stub.records {
		r.Comment = "mchost-region-less"
		stub.records[id] = r
	}
	stub.mu.Unlock()
	if err := c.UpsertA(ctx, "foo.truetick.gg", "1.1.1.1"); err != nil { // same IP, stale comment
		t.Fatal(err)
	}
	recs, _ = c.ListA(ctx)
	if len(recs) != 1 || recs[0].Comment != marker {
		t.Fatalf("upsert must re-stamp a drifted comment, got %+v", recs)
	}
}
