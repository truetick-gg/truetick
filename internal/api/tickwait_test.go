package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// twNow sits at hh:59 so a two-hour window ending now fits whole hours.
var twNow = time.Unix(483_336*3600+59*60, 0).UTC()

func twIndex() map[string]int {
	ix := map[string]int{}
	for i, f := range tickWaitFieldsV1 {
		ix[f] = i
	}
	return ix
}

// twRow is one plausible bucket: `seconds` one-second samples of a lightly loaded Paper server.
func twRow(seconds int64) []int64 {
	ix := twIndex()
	row := make([]int64, len(tickWaitFieldsV1))
	set := func(n string, v int64) { row[ix[n]] = v }
	set("seconds", seconds)
	set("wallUs", seconds*1_000_000)
	set("schedSeconds", seconds)
	set("schedWallUs", seconds*1_000_000)
	set("schedTicks", seconds*20)
	set("busyUs", seconds*20_000)
	set("waitUs", seconds*5_000)
	set("selfUs", seconds*1_000)
	set("outsideUs", seconds*4_000)
	set("maxWaitUs", 9_000)
	set("otherSeconds", seconds)
	set("otherUs", seconds*30_000)
	set("foreignSeconds", seconds)
	set("foreignUs", seconds*120_000)
	set("stealJ", seconds)
	set("totalJ", seconds*400)
	set("ticks", seconds*20)
	set("paperTicks", seconds*20)
	set("tickUs", seconds*20*1_500)
	set("tickSchedTicks", seconds*20)
	set("tickWorkUs", seconds*20*1_000)
	set("tickWaitUs", seconds*20*200)
	set("playersSum", seconds*2)
	set("playersMax", 3)
	return row
}

func twWithKey(key int64, row []int64) []int64 { return append([]int64{key}, row...) }

func twValid() tickWaitUpload {
	h1, h2 := int64(483_335), int64(483_336)
	host := "§aApex  Hosting\n"
	sw := "Paper"
	mc := "1.21.11-R0.1-SNAPSHOT"
	cpu := "AMD Ryzen 9 7950X 16-Core Processor"
	limit := 2.0
	totals := twRow(7200)
	return tickWaitUpload{
		Schema: 1,
		Tool:   tickWaitTool{Name: "TickWait", Version: "0.1.0"},
		Labels: tickWaitLabels{Host: &host},
		Env: tickWaitEnv{ServerSoftware: &sw, MCVersion: &mc, CPUModel: &cpu, AllowedCpus: 32, LimitCores: &limit,
			Schedstat: true, Steal: true, PaperTicks: true},
		Window:      tickWaitWindow{FirstMinute: h1 * 60, LastMinute: h2*60 + 59, Minutes: 120},
		Fields:      append([]string(nil), tickWaitFieldsV1...),
		Totals:      totals,
		WithPlayers: twRow(3600),
		HourOfDay:   [][]int64{twWithKey(h1%24, twRow(3600)), twWithKey(h2%24, twRow(3600))},
		Timeline:    [][]int64{twWithKey(h1, twRow(3600)), twWithKey(h2, twRow(3600))},
	}
}

func twJSON(t *testing.T, up tickWaitUpload) []byte {
	t.Helper()
	b, err := json.Marshal(up)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The Go and Java lists must name the same columns in the same order; an
// upload from a plugin built off a different list would be refused wholesale.
func TestTickWaitFieldsMatchPlugin(t *testing.T) {
	src, err := os.ReadFile("../../tickwait/src/main/java/gg/truetick/tickwait/sums/Bucket.java")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)FIELDS = \{(.*?)\};`).FindSubmatch(src)
	if m == nil {
		t.Fatal("FIELDS not found in Bucket.java")
	}
	var java []string
	for _, q := range regexp.MustCompile(`"([A-Za-z]+)"`).FindAllSubmatch(m[1], -1) {
		java = append(java, string(q[1]))
	}
	if strings.Join(java, ",") != strings.Join(tickWaitFieldsV1, ",") {
		t.Fatalf("plugin fields\n%v\ndiffer from the API's\n%v", java, tickWaitFieldsV1)
	}
}

func TestParseTickWaitUploadAcceptsAndCleans(t *testing.T) {
	up, err := parseTickWaitUpload(twJSON(t, twValid()), twNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := deref(up.Labels.Host); got != "Apex Hosting" {
		t.Fatalf("host label = %q; colour codes, doubled spaces and newlines must go", got)
	}
	if up.Labels.Plan != nil {
		t.Fatal("absent plan label must stay absent")
	}
}

func TestParseTickWaitUploadRejects(t *testing.T) {
	ix := twIndex()
	cases := []struct {
		name string
		mut  func(u *tickWaitUpload)
		want string
	}{
		{"schema", func(u *tickWaitUpload) { u.Schema = 2 }, "unsupported report schema"},
		{"tool", func(u *tickWaitUpload) { u.Tool.Name = "Other" }, "not a TickWait report"},
		{"version", func(u *tickWaitUpload) { u.Tool.Version = "1.0 <script>" }, "not a TickWait report"},
		{"fields", func(u *tickWaitUpload) { u.Fields[0], u.Fields[1] = u.Fields[1], u.Fields[0] }, "unexpected report fields"},
		{"two days in the future", func(u *tickWaitUpload) { u.Window.LastMinute = twNow.Unix()/60 + 2880 }, "window is out of range"},
		{"too short", func(u *tickWaitUpload) { u.Window.Minutes = 5 }, "at least 10"},
		{"negative", func(u *tickWaitUpload) { u.Totals[ix["ticks"]] = -1 }, "is negative"},
		{"thread far longer than wall", func(u *tickWaitUpload) { u.Totals[ix["busyUs"]] = 15_000 * 1_000_000 }, "main thread time far exceeds wall time"},
		{"split over wait", func(u *tickWaitUpload) { u.Totals[ix["outsideUs"]] += 1_000_000 }, "wait split exceeds the wait"},
		{"steal", func(u *tickWaitUpload) { u.Totals[ix["stealJ"]] = u.Totals[ix["totalJ"]] + 1 }, "steal exceeds"},
		{"profile sum", func(u *tickWaitUpload) { u.HourOfDay = u.HourOfDay[:1] }, "doesn't add up"},
		{"duplicate hour", func(u *tickWaitUpload) { u.HourOfDay[1][0] = u.HourOfDay[0][0] }, "malformed hour-of-day profile"},
		{"timeline outside window", func(u *tickWaitUpload) { u.Timeline[0][0] -= 5 }, "malformed timeline"},
		{"players", func(u *tickWaitUpload) { u.WithPlayers[ix["ticks"]] = u.Totals[ix["ticks"]] + 1 }, "withPlayers exceeds totals"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := twValid()
			c.mut(&u)
			_, err := parseTickWaitUpload(twJSON(t, u), twNow)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v; want an error containing %q", err, c.want)
			}
		})
	}
}

type fakeTickWaitStore struct {
	mu       sync.Mutex
	reports  map[string]store.TickWaitReport
	hashes   map[string]string
	featured map[string]bool
	nodes    []store.Node
	nodesErr error
	bytes    int64
}

func newFakeTickWaitStore() *fakeTickWaitStore {
	return &fakeTickWaitStore{
		reports:  map[string]store.TickWaitReport{},
		hashes:   map[string]string{},
		featured: map[string]bool{},
		nodes: []store.Node{
			{ID: "na-1", Region: "na"},
			{ID: "eu-1", Region: "eu", PublicIP: "203.0.113.10"},
		},
	}
}

func (f *fakeTickWaitStore) InsertTickWaitReport(_ context.Context, r store.TickWaitReport, h string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.CreatedAt = twNow
	f.reports[r.ID] = r
	f.hashes[r.ID] = h
	return nil
}

func (f *fakeTickWaitStore) GetTickWaitReport(_ context.Context, id string) (store.TickWaitReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.reports[id]
	if !ok {
		return store.TickWaitReport{}, store.ErrTickWaitReportNotFound
	}
	return r, nil
}

func (f *fakeTickWaitStore) DeleteTickWaitReport(_ context.Context, id, h string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.reports[id]; !ok {
		return store.ErrTickWaitReportNotFound
	}
	if f.hashes[id] != h {
		return store.ErrTickWaitTokenMismatch
	}
	delete(f.reports, id)
	delete(f.hashes, id)
	return nil
}

func (f *fakeTickWaitStore) ListFeaturedTickWaitReports(_ context.Context, limit int32) ([]store.TickWaitReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.TickWaitReport
	for id, r := range f.reports {
		if f.featured[id] && int32(len(out)) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeTickWaitStore) TickWaitReportsBytes(context.Context) (int64, error) { return f.bytes, nil }

func (f *fakeTickWaitStore) ListNodes(context.Context) ([]store.Node, error) {
	return f.nodes, f.nodesErr
}

func twService(st *fakeTickWaitStore) *Service {
	s := &Service{now: func() time.Time { return twNow }, publicBaseURL: "https://truetick.gg/"}
	s.SetTickWaitStore(st, "na-1")
	return s
}

type twReq struct {
	remote      string // the TCP peer; Caddy on the box by default
	xff         string
	contentType string
	global      *windowLimiter
	perIP       *windowLimiter
}

func twPost(t *testing.T, s *Service, q twReq, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/public/tickwait/reports", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5555"
	if q.remote != "" {
		req.RemoteAddr = q.remote
	}
	if q.xff != "" {
		req.Header.Set("X-Forwarded-For", q.xff)
	}
	ct := "application/json; charset=utf-8"
	if q.contentType != "" {
		ct = q.contentType
	}
	req.Header.Set("Content-Type", ct)
	if q.global == nil {
		q.global = newWindowLimiter(1000, time.Hour)
	}
	if q.perIP == nil {
		q.perIP = newWindowLimiter(1000, time.Hour)
	}
	rec := httptest.NewRecorder()
	s.TickWaitUploadHandler(q.global, q.perIP, 1).ServeHTTP(rec, req)
	return rec
}

func twUpload(t *testing.T, s *Service, xff string, body []byte) (*httptest.ResponseRecorder, tickWaitUploadResp) {
	t.Helper()
	rec := twPost(t, s, twReq{xff: xff}, body)
	var resp tickWaitUploadResp
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec, resp
}

func TestTickWaitUploadStoresTheCleanReportAndOnlyTheTokenHash(t *testing.T) {
	st := newFakeTickWaitStore()
	s := twService(st)
	body := twJSON(t, twValid())
	body = bytes.Replace(body, []byte(`{"schema":1,`), []byte(`{"schema":1,"injected":"<b>x</b>",`), 1)
	rec, resp := twUpload(t, s, "203.0.113.7", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !validTickWaitID(resp.ID) || resp.URL != "https://truetick.gg/tickwait/r/"+resp.ID || len(resp.DeleteToken) != 64 {
		t.Fatalf("unexpected response %+v", resp)
	}
	sum := sha256.Sum256([]byte(resp.DeleteToken))
	if st.hashes[resp.ID] != hex.EncodeToString(sum[:]) {
		t.Fatal("the store must hold the token's hash, not the token")
	}
	rep := st.reports[resp.ID]
	if strings.Contains(string(rep.Payload), "injected") {
		t.Fatal("fields we don't know must not reach the stored payload")
	}
	if rep.HostLabel != "Apex Hosting" || rep.FleetNodeID != "" || rep.Minutes != 120 {
		t.Fatalf("unexpected stored row %+v", rep)
	}
}

func TestTickWaitFleetLabelComesFromTheConnection(t *testing.T) {
	cases := []struct{ remote, xff, node, region string }{
		{"", "203.0.113.10", "eu-1", "eu"}, // an agent node's public address, via Caddy
		{"", "172.17.0.5", "na-1", "na"},     // a container on this very box (hairpin), via Caddy
		{"", "203.0.113.7", "", ""},          // anyone else
		// a peer that isn't Caddy is its own address, whatever header it sends
		{"203.0.113.9:4000", "203.0.113.10", "", ""},
	}
	for _, c := range cases {
		st := newFakeTickWaitStore()
		s := twService(st)
		rec := twPost(t, s, twReq{remote: c.remote, xff: c.xff}, twJSON(t, twValid()))
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: status %d: %s", c.xff, rec.Code, rec.Body)
		}
		for _, r := range st.reports {
			if r.FleetNodeID != c.node || r.FleetRegion != c.region {
				t.Fatalf("%s/%s: fleet %q/%q; want %q/%q", c.remote, c.xff, r.FleetNodeID, r.FleetRegion, c.node, c.region)
			}
		}
	}
	// A spoofed X-Forwarded-For prefix is ignored: only the hop Caddy appended counts.
	st := newFakeTickWaitStore()
	twUpload(t, twService(st), "203.0.113.10, 203.0.113.7", twJSON(t, twValid()))
	for _, r := range st.reports {
		if r.FleetNodeID != "" {
			t.Fatal("a client-supplied X-Forwarded-For entry must not earn the fleet label")
		}
	}
}

func TestTickWaitUploadHardening(t *testing.T) {
	good := twJSON(t, twValid())
	s := twService(newFakeTickWaitStore())

	// a cross-site form or a no-cors fetch can't send application/json
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
		if rec := twPost(t, s, twReq{xff: "198.51.100.1", contentType: ct}, good); rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("%s: %d", ct, rec.Code)
		}
	}

	perIP := newWindowLimiter(1, time.Hour)
	if rec := twPost(t, s, twReq{xff: "198.51.100.2", perIP: perIP}, good); rec.Code != http.StatusCreated {
		t.Fatalf("first upload: %d", rec.Code)
	}
	if rec := twPost(t, s, twReq{xff: "198.51.100.2", perIP: perIP}, good); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("second upload from the same address: %d", rec.Code)
	}

	global := newWindowLimiter(1, time.Hour)
	twPost(t, s, twReq{xff: "198.51.100.3", global: global}, good)
	if rec := twPost(t, s, twReq{xff: "198.51.100.4", global: global}, good); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over the global limit from a fresh address: %d", rec.Code)
	}

	big := bytes.Repeat([]byte(" "), tickWaitMaxBody+1)
	if rec := twPost(t, s, twReq{xff: "198.51.100.5"}, big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: %d", rec.Code)
	}

	bad := twValid()
	bad.Schema = 7
	rec := twPost(t, s, twReq{xff: "198.51.100.6"}, twJSON(t, bad))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "update TickWait") {
		t.Fatalf("bad schema: %d %s", rec.Code, rec.Body)
	}

	full := newFakeTickWaitStore()
	full.bytes = tickWaitMaxTableBytes + 1
	if rec := twPost(t, twService(full), twReq{xff: "198.51.100.7"}, good); rec.Code != http.StatusServiceUnavailable || len(full.reports) != 0 {
		t.Fatalf("over the storage ceiling: %d", rec.Code)
	}

	// No node list means no way to know whether to label it: ask to retry, don't store it unlabelled.
	broken := newFakeTickWaitStore()
	broken.nodesErr = errors.New("db down")
	if rec := twPost(t, twService(broken), twReq{xff: "203.0.113.10"}, good); rec.Code != http.StatusServiceUnavailable || len(broken.reports) != 0 {
		t.Fatalf("node list unavailable: %d", rec.Code)
	}
}

// Junk from one address must not use up everyone's global budget (second review,
// IMP-1): the global limit counts only reports that passed validation.
func TestTickWaitJunkFromOneAddressDoesNotBlockOthers(t *testing.T) {
	s := twService(newFakeTickWaitStore())
	global := newWindowLimiter(300, time.Hour)
	perIP := newWindowLimiter(20, time.Hour)
	for i := 0; i < 300; i++ {
		twPost(t, s, twReq{xff: "198.51.100.66", global: global, perIP: perIP}, []byte(`{}`))
	}
	if rec := twPost(t, s, twReq{xff: "198.51.100.67", global: global, perIP: perIP}, twJSON(t, twValid())); rec.Code != http.StatusCreated {
		t.Fatalf("a valid upload from another address after 300 junk requests: %d %s", rec.Code, rec.Body)
	}
}

func TestTickWaitPerIPLimitCountsIPv6By64(t *testing.T) {
	if a, b := tickWaitLimitKey("2001:db8:1:2::1"), tickWaitLimitKey("2001:db8:1:2:ffff::9"); a != b {
		t.Fatalf("one /64, two keys: %q %q", a, b)
	}
	if a, b := tickWaitLimitKey("2001:db8:1:2::1"), tickWaitLimitKey("2001:db8:1:3::1"); a == b {
		t.Fatal("two /64s share a key")
	}
	if k := tickWaitLimitKey("203.0.113.7"); k != "203.0.113.7" {
		t.Fatalf("IPv4 key %q", k)
	}
	s := twService(newFakeTickWaitStore())
	perIP := newWindowLimiter(1, time.Hour)
	good := twJSON(t, twValid())
	if rec := twPost(t, s, twReq{xff: "2001:db8:1:2::1", perIP: perIP}, good); rec.Code != http.StatusCreated {
		t.Fatalf("first IPv6 upload: %d %s", rec.Code, rec.Body)
	}
	if rec := twPost(t, s, twReq{xff: "2001:db8:1:2::abcd", perIP: perIP}, good); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("another address in the same /64: %d", rec.Code)
	}
}

// Real servers that the first validator would have turned away (review I3).
func TestTickWaitAcceptsWhatRealServersDo(t *testing.T) {
	ix := twIndex()
	all := func(u *tickWaitUpload, f func(row []int64)) {
		f(u.Totals)
		for _, r := range u.HourOfDay {
			f(r[1:])
		}
		for _, r := range u.Timeline {
			f(r[1:])
		}
	}
	// add puts perHour into every hour's bucket, and their sum into the totals.
	add := func(u *tickWaitUpload, field string, perHour int64) {
		u.Totals[ix[field]] += perHour * int64(len(u.HourOfDay))
		for _, r := range u.HourOfDay {
			r[1+ix[field]] += perHour
		}
		for _, r := range u.Timeline {
			r[1+ix[field]] += perHour
		}
	}
	cases := []struct {
		name string
		mut  func(u *tickWaitUpload)
	}{
		{"a long GC pause credited to the tick that spanned it", func(u *tickWaitUpload) {
			// every bucket holds a pause: tick time over wall time by far more than 600 s in total
			add(u, "tickUs", 590_000_000)
		}},
		{"/tick sprint running thousands of ticks a second", func(u *tickWaitUpload) {
			all(u, func(r []int64) { r[ix["ticks"]] *= 100 })
		}},
		{"waits credited to the second they end in", func(u *tickWaitUpload) {
			add(u, "waitUs", 3_000_000)
			add(u, "unattrUs", 3_000_000)
		}},
		{"a server clock two hours fast", func(u *tickWaitUpload) {
			u.Window.FirstMinute += 120
			u.Window.LastMinute += 120
			for _, r := range u.Timeline {
				r[0] += 2
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := twValid()
			c.mut(&u)
			if _, err := parseTickWaitUpload(twJSON(t, u), twNow); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTickWaitLabelsLoseFormatCharacters(t *testing.T) {
	got := cleanTickWaitText("Host ‮abc​ def", 60)
	if got != "Host abc def" {
		t.Fatalf("got %q", got)
	}
}

func TestTickWaitDeleteAnswersHonestly(t *testing.T) {
	st := newFakeTickWaitStore()
	s := twService(st)
	_, resp := twUpload(t, s, "198.51.100.9", twJSON(t, twValid()))

	del := func(id, token string) int {
		mux := http.NewServeMux()
		mux.HandleFunc("DELETE /v1/public/tickwait/reports/{id}", s.TickWaitDeleteHandler(newWindowLimiter(10, time.Hour), 1))
		req := httptest.NewRequest(http.MethodDelete, "/v1/public/tickwait/reports/"+id, nil)
		req.Header.Set("X-Delete-Token", token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}
	if code := del(resp.ID, strings.Repeat("0", 64)); code != http.StatusForbidden {
		t.Fatalf("wrong token: %d (the plugin must not hear deleted)", code)
	}
	if code := del("not-an-id", resp.DeleteToken); code != http.StatusNotFound {
		t.Fatalf("malformed id: %d", code)
	}
	if code := del(resp.ID, resp.DeleteToken); code != http.StatusNoContent {
		t.Fatalf("right token: %d", code)
	}
	if _, ok := st.reports[resp.ID]; ok {
		t.Fatal("report still stored after delete")
	}
	if code := del(resp.ID, resp.DeleteToken); code != http.StatusNotFound {
		t.Fatalf("already deleted: %d", code)
	}
}

func TestGetTickWaitReportAndTheFeaturedList(t *testing.T) {
	st := newFakeTickWaitStore()
	s := twService(st)
	_, resp := twUpload(t, s, "203.0.113.10", twJSON(t, twValid()))

	got, err := s.GetTickWaitReport(context.Background(), &pb.GetTickWaitReportRequest{Id: resp.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetFleetRegion() != "eu" || got.GetMinutes() != 120 || !strings.HasPrefix(got.GetPayloadJson(), `{"schema":1`) {
		t.Fatalf("unexpected report %+v", got)
	}
	for _, id := range []string{"", "zzzzzzzzz1", "../../etc"} {
		if _, err := s.GetTickWaitReport(context.Background(), &pb.GetTickWaitReportRequest{Id: id}); status.Code(err) != codes.NotFound {
			t.Fatalf("id %q: %v; want NotFound", id, err)
		}
	}

	// Coming from a node address isn't enough to be listed as ours: customers share it.
	list, err := s.ListTickWaitFleetReports(context.Background(), &pb.ListTickWaitFleetReportsRequest{})
	if err != nil || len(list.GetReports()) != 0 {
		t.Fatalf("unfeatured fleet upload listed: %v %v", list, err)
	}
	st.featured[resp.ID] = true
	list, err = s.ListTickWaitFleetReports(context.Background(), &pb.ListTickWaitFleetReportsRequest{})
	if err != nil || len(list.GetReports()) != 1 {
		t.Fatalf("featured list: %v %v", list, err)
	}
	slim := list.GetReports()[0].GetPayloadJson()
	if strings.Contains(slim, "timeline") || strings.Contains(slim, "hourOfDay") || !strings.Contains(slim, `"totals"`) {
		t.Fatalf("listing must carry only the totals: %s", slim)
	}
}

func TestTickWaitUnavailableWithoutAStore(t *testing.T) {
	s := &Service{now: time.Now}
	if _, err := s.GetTickWaitReport(context.Background(), &pb.GetTickWaitReportRequest{Id: "abcdefghij"}); status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/public/tickwait/reports", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	s.TickWaitUploadHandler(newWindowLimiter(1, time.Hour), newWindowLimiter(1, time.Hour), 1).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", rec.Code)
	}
}

// A report the real plugin exported on the DEV box (Paper 1.21.11, 256 villagers
// on one CPU, with a neighbour container and then a 0.5-core quota during the
// window) — not a hand-built one. Its 8 minutes are under the share minimum, so
// the upload is refused for exactly that reason and no other: every summed
// bucket of honest output must pass the arithmetic checks.
func TestRealPluginExportPassesEveryBucketCheck(t *testing.T) {
	raw, err := os.ReadFile("testdata/tickwait-report-dev-2026-10-11-8min.json")
	if err != nil {
		t.Fatal(err)
	}
	var up tickWaitUpload
	if err := json.Unmarshal(raw, &up); err != nil {
		t.Fatal(err)
	}
	ix := tickWaitIdx(twIndex())
	if err := checkTickWaitBucket(ix, up.Totals, "totals"); err != nil {
		t.Fatal(err)
	}
	for _, row := range append(up.HourOfDay, up.Timeline...) {
		if err := checkTickWaitBucket(ix, row[1:], "row"); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix((up.Window.LastMinute+1)*60, 0)
	_, err = parseTickWaitUpload(raw, now)
	if err == nil || !strings.Contains(err.Error(), "at least 10 measured minutes") {
		t.Fatalf("got %v; want only the minimum-length refusal", err)
	}
	up.Window.Minutes = tickWaitMinMinutes // what the plugin would send after two more minutes
	up.Window.FirstMinute = up.Window.LastMinute - tickWaitMinMinutes + 1
	if _, err := parseTickWaitUpload(twJSON(t, up), now); err != nil {
		t.Fatalf("the same sums with a 10-minute window: %v", err)
	}
}
