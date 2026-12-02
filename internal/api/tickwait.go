package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// TickWait (ADR-0105): the open-source plugin measures how long a server's main
// thread waits for a CPU, on any host, and uploads the sums here on its owner's
// command. Uploads and deletes are unauthenticated raw handlers on the public API
// (the pattern of ADR-0034's onboarding endpoints); the panel reads reports via
// GetTickWaitReport / ListTickWaitFleetReports through the trusted gateway.
//
// Nothing here can tell genuine numbers from consistent fabricated ones: the
// validator only refuses what TickWait itself can't produce, and the pages say
// so next to the numbers.

// TickWaitStore is the store port for TickWait reports.
type TickWaitStore interface {
	InsertTickWaitReport(ctx context.Context, r store.TickWaitReport, deleteTokenHash string) error
	GetTickWaitReport(ctx context.Context, id string) (store.TickWaitReport, error)
	DeleteTickWaitReport(ctx context.Context, id, deleteTokenHash string) error
	ListFeaturedTickWaitReports(ctx context.Context, limit int32) ([]store.TickWaitReport, error)
	TickWaitReportsBytes(ctx context.Context) (int64, error)
	ListNodes(ctx context.Context) ([]store.Node, error)
}

// SetTickWaitStore wires the report store. localNodeID is this control box's own
// node: a container on this box reaches the public API from a private address
// (hairpin to our own IP).
func (s *Service) SetTickWaitStore(t TickWaitStore, localNodeID string) {
	s.tickwait = t
	s.tickwaitLocalNode = localNodeID
}

const (
	tickWaitMaxBody    = 256 << 10
	tickWaitMinMinutes = 10
	tickWaitMaxLabel   = 60
	tickWaitMaxEnvStr  = 160
	tickWaitMaxHours   = 168
	tickWaitIDLen      = 10
	// tickWaitMaxTableBytes: past this the endpoint stops taking uploads rather
	// than let anonymous traffic grow the production database without bound.
	tickWaitMaxTableBytes = 512 << 20
	// tickWaitIDAlphabet drops look-alikes (0/o, 1/l) so a link read aloud survives.
	tickWaitIDAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"
)

// tickWaitFieldsV1 is the column order of every summed bucket in a schema-1
// upload. It must match Bucket.FIELDS in the plugin (tickwait_test.go reads the
// Java source to keep the two from drifting).
var tickWaitFieldsV1 = []string{
	"seconds", "wallUs",
	"schedSeconds", "schedWallUs", "schedTicks", "busyUs", "waitUs",
	"capUs", "selfUs", "outsideUs", "unattrUs", "maxWaitUs",
	"throttledSeconds", "throttledUs",
	"otherSeconds", "otherUs", "foreignSeconds", "foreignUs",
	"stealJ", "totalJ",
	"ticks", "paperTicks", "tickUs", "tickSchedTicks", "tickWorkUs", "tickWaitUs",
	"playersSum", "playersMax",
}

// Fields combined with max() rather than summed when buckets merge.
var tickWaitMaxFields = map[string]bool{"maxWaitUs": true, "playersMax": true}

var tickWaitVersionRe = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,20}$`)

type tickWaitTool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type tickWaitLabels struct {
	Host *string `json:"host"`
	Plan *string `json:"plan"`
}

type tickWaitEnv struct {
	OS              *string  `json:"os"`
	Kernel          *string  `json:"kernel"`
	Java            *string  `json:"java"`
	ServerSoftware  *string  `json:"serverSoftware"`
	ServerVersion   *string  `json:"serverVersion"`
	MCVersion       *string  `json:"mcVersion"`
	CPUModel        *string  `json:"cpuModel"`
	Cgroup          *string  `json:"cgroup"`
	AllowedCpus     int64    `json:"allowedCpus"`
	LimitCores      *float64 `json:"limitCores"`
	Schedstat       bool     `json:"schedstat"`
	Steal           bool     `json:"steal"`
	PaperTicks      bool     `json:"paperTicks"`
	ProcStatVirtual bool     `json:"procStatVirtual"`
}

type tickWaitWindow struct {
	FirstMinute int64 `json:"firstMinute"`
	LastMinute  int64 `json:"lastMinute"`
	Minutes     int64 `json:"minutes"`
}

// tickWaitUpload is a schema-1 report. After validation it is re-encoded as the
// stored payload, so only fields we know and checked are ever kept.
type tickWaitUpload struct {
	Schema      int            `json:"schema"`
	Tool        tickWaitTool   `json:"tool"`
	Labels      tickWaitLabels `json:"labels"`
	Env         tickWaitEnv    `json:"env"`
	Window      tickWaitWindow `json:"window"`
	Fields      []string       `json:"fields"`
	Totals      []int64        `json:"totals"`
	WithPlayers []int64        `json:"withPlayers"`
	HourOfDay   [][]int64      `json:"hourOfDay"`
	Timeline    [][]int64      `json:"timeline"`
}

// cleanTickWaitText trims, drops control and format characters (bidi overrides,
// zero-width) and Minecraft colour codes, and collapses whitespace; the result
// is at most max runes.
func cleanTickWaitText(s string, max int) string {
	var b strings.Builder
	skip := false
	lastSpace := true
	for _, r := range s {
		if skip {
			skip = false
			continue
		}
		if r == '§' {
			skip = true
			continue
		}
		if unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == ' ' || r == ' ' {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) > max {
		out = strings.TrimSpace(string([]rune(out)[:max]))
	}
	return out
}

func cleanPtr(p **string, max int) {
	if *p == nil {
		return
	}
	v := cleanTickWaitText(**p, max)
	if v == "" {
		*p = nil
		return
	}
	*p = &v
}

type tickWaitIdx map[string]int

func (ix tickWaitIdx) v(row []int64, name string) int64 { return row[ix[name]] }

// checkTickWaitBucket refuses only what the plugin's own arithmetic cannot
// produce. Bounds that real servers can legitimately cross — a GC pause, /tick
// sprint, a wait the kernel credits to the second it ends in, a bucket of one
// sample — are either absent or deliberately loose; they would turn honest
// reports away and couldn't stop a careful fabrication anyway.
func checkTickWaitBucket(ix tickWaitIdx, row []int64, what string) error {
	for i, x := range row {
		if x < 0 {
			return fmt.Errorf("%s: %s is negative", what, tickWaitFieldsV1[i])
		}
	}
	v := func(n string) int64 { return ix.v(row, n) }
	secs := v("seconds")
	if secs < 1 {
		return fmt.Errorf("%s: no measured seconds", what)
	}
	switch {
	// the sampler keeps only gaps between 0.5 s and 5 s
	case v("wallUs") < secs*500_000 || v("wallUs") > secs*5_000_000:
		return fmt.Errorf("%s: wall time doesn't match its seconds", what)
	case v("schedSeconds") > secs || v("throttledSeconds") > secs || v("otherSeconds") > secs || v("foreignSeconds") > secs:
		return fmt.Errorf("%s: counted seconds exceed measured seconds", what)
	case v("schedWallUs") > v("wallUs"):
		return fmt.Errorf("%s: scheduler wall time exceeds wall time", what)
	// waits are credited when they end, so a bucket can hold more than its wall time — not twice it plus 10 s
	case v("busyUs")+v("waitUs") > 2*v("schedWallUs")+10_000_000:
		return fmt.Errorf("%s: main thread time far exceeds wall time", what)
	case v("capUs")+v("selfUs")+v("outsideUs")+v("unattrUs") > v("waitUs")+4*v("schedSeconds"):
		return fmt.Errorf("%s: wait split exceeds the wait", what)
	case v("maxWaitUs") > v("waitUs"):
		return fmt.Errorf("%s: worst second exceeds the total wait", what)
	case v("stealJ") > v("totalJ"):
		return fmt.Errorf("%s: steal exceeds total CPU time", what)
	case v("schedTicks") > v("ticks") || v("tickSchedTicks") > v("paperTicks")+2:
		return fmt.Errorf("%s: tick counts out of range", what)
	// a tick is at most 600 s long (the plugin drops longer ones)
	case v("tickUs") > v("paperTicks")*600_000_000:
		return fmt.Errorf("%s: tick time out of range", what)
	case v("tickWorkUs")+v("tickWaitUs") > v("tickUs")+v("tickSchedTicks")*2_000+2_000:
		return fmt.Errorf("%s: tick split exceeds tick time", what)
	case v("playersMax") > 1_000_000 || v("playersSum") > v("playersMax")*secs:
		return fmt.Errorf("%s: player counts out of range", what)
	}
	return nil
}

// parseTickWaitUpload validates a schema-1 upload and returns it cleaned.
func parseTickWaitUpload(body []byte, now time.Time) (*tickWaitUpload, error) {
	var up tickWaitUpload
	if err := json.Unmarshal(body, &up); err != nil {
		return nil, errors.New("invalid JSON body")
	}
	if up.Schema != 1 {
		return nil, fmt.Errorf("unsupported report schema %d; update TickWait", up.Schema)
	}
	if up.Tool.Name != "TickWait" || !tickWaitVersionRe.MatchString(up.Tool.Version) {
		return nil, errors.New("not a TickWait report")
	}
	if len(up.Fields) != len(tickWaitFieldsV1) {
		return nil, errors.New("unexpected report fields; update TickWait")
	}
	ix := tickWaitIdx{}
	for i, f := range up.Fields {
		if f != tickWaitFieldsV1[i] {
			return nil, errors.New("unexpected report fields; update TickWait")
		}
		ix[f] = i
	}
	n := len(tickWaitFieldsV1)

	nowMinute := now.Unix() / 60
	w := up.Window
	switch {
	// a day of slack for a server clock that's off; the plugin keeps at most 7 days
	case w.FirstMinute > w.LastMinute || w.LastMinute > nowMinute+1440 || w.FirstMinute < nowMinute-9*1440:
		return nil, errors.New("report window is out of range. Is the server's clock right?")
	case w.Minutes < tickWaitMinMinutes:
		return nil, fmt.Errorf("at least %d measured minutes are needed", tickWaitMinMinutes)
	case w.Minutes > w.LastMinute-w.FirstMinute+1:
		return nil, errors.New("report window is out of range")
	}

	if len(up.Totals) != n || len(up.WithPlayers) != n {
		return nil, errors.New("malformed totals")
	}
	if err := checkTickWaitBucket(ix, up.Totals, "totals"); err != nil {
		return nil, err
	}
	if up.Totals[ix["seconds"]] > w.Minutes*60+60 {
		return nil, errors.New("totals: more seconds than measured minutes")
	}
	if up.WithPlayers[ix["seconds"]] > 0 {
		if err := checkTickWaitBucket(ix, up.WithPlayers, "withPlayers"); err != nil {
			return nil, err
		}
	}
	for i := range up.WithPlayers {
		if up.WithPlayers[i] < 0 || !tickWaitMaxFields[tickWaitFieldsV1[i]] && up.WithPlayers[i] > up.Totals[i] {
			return nil, errors.New("withPlayers exceeds totals")
		}
	}

	if len(up.HourOfDay) > 24 {
		return nil, errors.New("malformed hour-of-day profile")
	}
	sum := make([]int64, n)
	seen := map[int64]bool{}
	for _, row := range up.HourOfDay {
		if len(row) != n+1 || row[0] < 0 || row[0] > 23 || seen[row[0]] {
			return nil, errors.New("malformed hour-of-day profile")
		}
		seen[row[0]] = true
		if err := checkTickWaitBucket(ix, row[1:], fmt.Sprintf("hour %02d", row[0])); err != nil {
			return nil, err
		}
		for i, x := range row[1:] {
			if tickWaitMaxFields[tickWaitFieldsV1[i]] {
				sum[i] = max(sum[i], x)
			} else {
				sum[i] += x
			}
		}
	}
	for i := range sum {
		if sum[i] != up.Totals[i] {
			return nil, errors.New("hour-of-day profile doesn't add up to the totals")
		}
	}

	if len(up.Timeline) > tickWaitMaxHours+1 {
		return nil, errors.New("timeline too long")
	}
	tl := make([]int64, n)
	prev := int64(math.MinInt64)
	for _, row := range up.Timeline {
		if len(row) != n+1 || row[0] <= prev || row[0] < w.FirstMinute/60 || row[0] > w.LastMinute/60 {
			return nil, errors.New("malformed timeline")
		}
		prev = row[0]
		if err := checkTickWaitBucket(ix, row[1:], "timeline"); err != nil {
			return nil, err
		}
		for i, x := range row[1:] {
			if !tickWaitMaxFields[tickWaitFieldsV1[i]] {
				tl[i] += x
			}
		}
	}
	for i := range tl {
		if tl[i] > up.Totals[i] {
			return nil, errors.New("timeline exceeds the totals")
		}
	}

	cleanPtr(&up.Labels.Host, tickWaitMaxLabel)
	cleanPtr(&up.Labels.Plan, tickWaitMaxLabel)
	for _, p := range []**string{&up.Env.OS, &up.Env.Kernel, &up.Env.Java, &up.Env.ServerSoftware,
		&up.Env.ServerVersion, &up.Env.MCVersion, &up.Env.CPUModel, &up.Env.Cgroup} {
		cleanPtr(p, tickWaitMaxEnvStr)
	}
	if up.Env.AllowedCpus < 0 || up.Env.AllowedCpus > 4096 {
		up.Env.AllowedCpus = 0
	}
	if l := up.Env.LimitCores; l != nil && (math.IsNaN(*l) || *l <= 0 || *l > 4096) {
		up.Env.LimitCores = nil
	}
	return &up, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func newTickWaitID() (string, error) {
	b := make([]byte, tickWaitIDLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = tickWaitIDAlphabet[int(b[i])%len(tickWaitIDAlphabet)] // 256 % 32 == 0: unbiased
	}
	return string(b), nil
}

func validTickWaitID(id string) bool {
	if len(id) != tickWaitIDLen {
		return false
	}
	for _, c := range id {
		if !strings.ContainsRune(tickWaitIDAlphabet, c) {
			return false
		}
	}
	return true
}

func tickWaitTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// tickWaitClientIP is clientIP that honours X-Forwarded-For only from a loopback
// peer (Caddy on the same box). Anyone else reaching the listener directly is
// their own address — the fleet label and the limits key on this.
func tickWaitClientIP(r *http.Request, trustedHops int) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return host
	}
	return clientIP(r, trustedHops)
}

// tickWaitLimitKey is what the per-IP limits count under: the address itself,
// or its /64 for IPv6 — one host usually holds a whole /64, so counting each
// /128 would let it rotate around the limit.
func tickWaitLimitKey(ip string) string {
	p := net.ParseIP(ip)
	if p == nil || p.To4() != nil {
		return ip
	}
	return p.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// errTickWaitNodes: the node list couldn't be read, so whether an upload came
// from one of our machines is unknown — better to ask the plugin to retry than
// to store it without the label for good.
var errTickWaitNodes = errors.New("node list unavailable")

// tickWaitFleetNode says whether ip is one of our machines. It is a fact about
// the connection, not about who measured: customers' servers share these
// addresses.
func (s *Service) tickWaitFleetNode(ctx context.Context, ipStr string) (nodeID, region string, err error) {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return "", "", nil
	}
	nodes, err := s.tickwait.ListNodes(ctx)
	if err != nil {
		log.Printf("tickwait: list nodes: %v", err)
		return "", "", errTickWaitNodes
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		for _, n := range nodes {
			if n.ID == s.tickwaitLocalNode {
				return n.ID, n.Region, nil
			}
		}
		return "", "", nil
	}
	for _, n := range nodes {
		if p := net.ParseIP(n.PublicIP); p != nil && p.Equal(ip) {
			return n.ID, n.Region, nil
		}
	}
	return "", "", nil
}

type tickWaitUploadResp struct {
	ID          string `json:"id"`
	URL         string `json:"url"`
	DeleteToken string `json:"deleteToken"`
}

// TickWaitUploadHandler is POST /v1/public/tickwait/reports — UNAUTHENTICATED.
// application/json only (a cross-site form or no-cors fetch can't send that, and
// Caddy gives these paths no CORS), a per-IP limit, a global limit, a table-size
// ceiling. The global limit counts only reports that passed validation: charged
// earlier, one address sending junk could switch uploads off for everyone. The
// delete token is returned once; only its hash is stored.
func (s *Service) TickWaitUploadHandler(global, perIP *windowLimiter, trustedHops int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.tickwait == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "reports are not available right now")
			return
		}
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			writeJSONError(w, http.StatusUnsupportedMediaType, "send the report as application/json")
			return
		}
		ip := tickWaitClientIP(r, trustedHops)
		tooMany := func(retryAfter time.Duration) {
			w.Header().Set("Retry-After", retryAfterHeader(retryAfter))
			writeJSONError(w, http.StatusTooManyRequests, "too many reports right now, try again later")
		}
		if ok, retryAfter := perIP.allowAt(tickWaitLimitKey(ip)); !ok {
			tooMany(retryAfter)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, tickWaitMaxBody))
		if err != nil {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "report too large")
			return
		}
		up, err := parseTickWaitUpload(body, s.now())
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if ok, retryAfter := global.allowAt("all"); !ok {
			tooMany(retryAfter)
			return
		}
		if size, err := s.tickwait.TickWaitReportsBytes(r.Context()); err != nil || size > tickWaitMaxTableBytes {
			if err != nil {
				log.Printf("tickwait: table size: %v", err)
			}
			writeJSONError(w, http.StatusServiceUnavailable, "reports can't be stored right now, try again later")
			return
		}
		payload, err := json.Marshal(up)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
		node, region, err := s.tickWaitFleetNode(r.Context(), ip)
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "reports can't be stored right now, try again later")
			return
		}
		token := make([]byte, 32)
		if _, err := rand.Read(token); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
		tok := hex.EncodeToString(token)
		rec := store.TickWaitReport{
			PluginVersion:  up.Tool.Version,
			HostLabel:      deref(up.Labels.Host),
			PlanLabel:      deref(up.Labels.Plan),
			ServerSoftware: deref(up.Env.ServerSoftware),
			MCVersion:      deref(up.Env.MCVersion),
			CPUModel:       deref(up.Env.CPUModel),
			FleetNodeID:    node,
			FleetRegion:    region,
			WindowStart:    time.Unix(up.Window.FirstMinute*60, 0).UTC(),
			WindowEnd:      time.Unix(up.Window.LastMinute*60+59, 0).UTC(),
			Minutes:        int32(up.Window.Minutes),
			Payload:        payload,
		}
		for attempt := 0; ; attempt++ {
			if rec.ID, err = newTickWaitID(); err == nil {
				err = s.tickwait.InsertTickWaitReport(r.Context(), rec, tickWaitTokenHash(tok))
			}
			if err == nil || attempt == 2 {
				break
			}
		}
		if err != nil {
			log.Printf("tickwait: insert: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(tickWaitUploadResp{
			ID:          rec.ID,
			URL:         strings.TrimRight(s.publicBaseURL, "/") + "/tickwait/r/" + rec.ID,
			DeleteToken: tok,
		})
	}
}

// TickWaitDeleteHandler is DELETE /v1/public/tickwait/reports/{id} with the
// X-Delete-Token header: 204 deleted, 404 no such report, 403 wrong token (a
// report's existence is public anyway — its page is).
func (s *Service) TickWaitDeleteHandler(lim *windowLimiter, trustedHops int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.tickwait == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "reports are not available right now")
			return
		}
		if ok, retryAfter := lim.allowAt(tickWaitLimitKey(tickWaitClientIP(r, trustedHops))); !ok {
			w.Header().Set("Retry-After", retryAfterHeader(retryAfter))
			writeJSONError(w, http.StatusTooManyRequests, "too many requests, try again later")
			return
		}
		id := r.PathValue("id")
		token := strings.TrimSpace(r.Header.Get("X-Delete-Token"))
		if !validTickWaitID(id) {
			writeJSONError(w, http.StatusNotFound, "no such report")
			return
		}
		if token == "" || len(token) > 128 {
			writeJSONError(w, http.StatusForbidden, "the delete token doesn't match")
			return
		}
		err := s.tickwait.DeleteTickWaitReport(r.Context(), id, tickWaitTokenHash(token))
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, store.ErrTickWaitReportNotFound):
			writeJSONError(w, http.StatusNotFound, "no such report")
		case errors.Is(err, store.ErrTickWaitTokenMismatch):
			writeJSONError(w, http.StatusForbidden, "the delete token doesn't match")
		default:
			log.Printf("tickwait: delete: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "internal error")
		}
	}
}

func tickWaitToPB(r store.TickWaitReport, payload []byte) *pb.TickWaitReport {
	return &pb.TickWaitReport{
		Id:              r.ID,
		CreatedAtUnix:   r.CreatedAt.Unix(),
		PluginVersion:   r.PluginVersion,
		HostLabel:       r.HostLabel,
		PlanLabel:       r.PlanLabel,
		ServerSoftware:  r.ServerSoftware,
		McVersion:       r.MCVersion,
		CpuModel:        r.CPUModel,
		FleetRegion:     r.FleetRegion,
		WindowStartUnix: r.WindowStart.Unix(),
		WindowEndUnix:   r.WindowEnd.Unix(),
		Minutes:         r.Minutes,
		PayloadJson:     string(payload),
	}
}

// GetTickWaitReport is a public read: anyone with a report's link may view it,
// so no account is consulted (ADR-0105).
func (s *Service) GetTickWaitReport(ctx context.Context, r *pb.GetTickWaitReportRequest) (*pb.TickWaitReport, error) {
	if s.tickwait == nil {
		return nil, status.Error(codes.Unavailable, "reports are not available")
	}
	if !validTickWaitID(r.GetId()) {
		return nil, status.Error(codes.NotFound, "report not found")
	}
	rep, err := s.tickwait.GetTickWaitReport(ctx, r.GetId())
	if errors.Is(err, store.ErrTickWaitReportNotFound) {
		return nil, status.Error(codes.NotFound, "report not found")
	}
	if err != nil {
		log.Printf("tickwait: get %s: %v", r.GetId(), err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return tickWaitToPB(rep, rep.Payload), nil
}

// tickWaitTotalsOnly cuts a stored payload down to what a listing shows (the
// totals and the fields that name them), so /tickwait doesn't pull every
// report's timeline.
func tickWaitTotalsOnly(payload []byte) []byte {
	var full map[string]json.RawMessage
	if err := json.Unmarshal(payload, &full); err != nil {
		return []byte("{}")
	}
	slim := map[string]json.RawMessage{}
	for _, k := range []string{"schema", "tool", "env", "window", "fields", "totals"} {
		if v, ok := full[k]; ok {
			slim[k] = v
		}
	}
	out, err := json.Marshal(slim)
	if err != nil {
		return []byte("{}")
	}
	return out
}

// ListTickWaitFleetReports lists the reports an operator marked as our own
// measurements (featured), newest first, with payloads cut to their totals.
func (s *Service) ListTickWaitFleetReports(ctx context.Context, r *pb.ListTickWaitFleetReportsRequest) (*pb.ListTickWaitFleetReportsResponse, error) {
	if s.tickwait == nil {
		return nil, status.Error(codes.Unavailable, "reports are not available")
	}
	limit := r.GetLimit()
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	reps, err := s.tickwait.ListFeaturedTickWaitReports(ctx, limit)
	if err != nil {
		log.Printf("tickwait: list featured: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListTickWaitFleetReportsResponse{}
	for _, rep := range reps {
		out.Reports = append(out.Reports, tickWaitToPB(rep, tickWaitTotalsOnly(rep.Payload)))
	}
	return out, nil
}
