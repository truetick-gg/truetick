package assistant

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

type MembershipStore interface {
	Membership(ctx context.Context, accountID, userID string) (string, error)
}

type ThreadRepo interface {
	ThreadStore
	LatestOpen(ctx context.Context, serverID, userID string) (store.AssistantThread, bool, error)
	Create(ctx context.Context, t store.AssistantThread) error
	Close(ctx context.Context, id, userID string) error
	Delete(ctx context.Context, id, userID string) error
	MonthConsumption(ctx context.Context, accountID string) (int64, error)
	MarkEscalated(ctx context.Context, id string) error
	SetSolved(ctx context.Context, id, userID string, solved bool) error
	AdminList(ctx context.Context, limit int32) ([]store.AssistantThreadRow, error)
	Get(ctx context.Context, id string) (store.AssistantThread, bool, error)
}

type Deps struct {
	APIKey      string
	API         ServerAPI
	Members     MembershipStore
	Threads     ThreadRepo
	Budget      BudgetPolicy
	Beta        map[string]bool
	AllAccounts bool // every account passes the beta check
	NewLoop     func() *Loop
	TurnTimeout time.Duration
	Support     SupportSender
	Users       UserEmails
	Admins      PlatformRoles
	// Writes (S2) is nil when the assistant only reads. Undo still works for
	// actions journaled while writes were on, so an emergency switch-off never
	// strands a change the owner wants reverted.
	Writes *Writes
	// Actions reads the journal for GET /thread and Undo; set whenever the
	// journal exists, independent of Writes.
	Actions ActionStore
	// SupportMail and SupportEmail email the owner a copy of a support reply
	// (admin reply route); nil/"" = the reply is saved but not emailed, and
	// the admin is told so.
	SupportMail  SupportMailer
	SupportEmail string
	// PanelURL is the panel origin for links in mail; "" = links are left
	// out (never relative).
	PanelURL string
}

type Handler struct {
	d        Deps
	mu       sync.Mutex
	inFlight map[string]bool // conversationKey(sc) -> a turn/new/delete is in progress
}

func NewHandler(d Deps) *Handler { return &Handler{d: d, inFlight: map[string]bool{}} }

// conversationKey identifies one owner's conversation on one server — the
// same key regardless of whether a thread row exists yet. Fix round 1,
// finding 1: locking by thread id let two concurrent first-turns each open
// their own thread and both run, because neither had a thread id to collide
// on yet. Locking by (server, user) instead closes that gap.
func conversationKey(sc Scope) string { return sc.ServerID + "/" + sc.UserID }

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/servers/{id}/assistant/thread", h.thread)
	mux.HandleFunc("POST /v1/servers/{id}/assistant/turn", h.turn)
	mux.HandleFunc("POST /v1/servers/{id}/assistant/new", h.newThread)
	mux.HandleFunc("POST /v1/servers/{id}/assistant/delete", h.deleteThread)
	mux.HandleFunc("POST /v1/servers/{id}/assistant/escalate", h.escalate) // Task 12
	mux.HandleFunc("POST /v1/servers/{id}/assistant/solved", h.solved)     // Task 12
	mux.HandleFunc("GET /v1/admin/assistant/threads", h.adminThreads)      // Task 13
	mux.HandleFunc("GET /v1/admin/assistant/threads/{tid}", h.adminThread)
	mux.HandleFunc("POST /v1/admin/assistant/threads/{tid}/reply", h.adminReply)
	mux.HandleFunc("POST /v1/servers/{id}/assistant/apply", h.apply) // S2
	mux.HandleFunc("POST /v1/servers/{id}/assistant/undo", h.undo)   // S2
}

// Request body caps (final review F5). The panel forwards at most 8,000
// UTF-16 code units of turn text and 4,000 of an escalation note
// (web/app/dashboard/servers/[id]/assistant/route.ts). JSON-encoded, one code
// unit is at most 6 bytes (a control character escaped as \u00XX), so the
// caps sit above 6x the panel's slices: 48,000 and 24,000 bytes plus the
// JSON wrapper. A body over its cap fails to decode and the owner sees
// "unavailable" (turn) or loses the note (escalate).
const (
	maxTurnBody     = 64 << 10
	maxEscalateBody = 32 << 10
)

func keyOK(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// authorize: service key, beta list, REAL membership (no platformOverride —
// an admin's chat would be billed to the customer and run with owner rights),
// then ownServer through GetServer (tenant + limited scope). Every refusal
// after the key check is a 404 so nothing about the server leaks.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) (Scope, *pb.Server, bool) {
	if !keyOK(r.Header.Get("x-api-key"), h.d.APIKey) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return Scope{}, nil, false
	}
	sc := Scope{AccountID: r.Header.Get("X-Account-Id"), UserID: r.Header.Get("X-User-Id"), ServerID: r.PathValue("id")}
	if sc.AccountID == "" || sc.UserID == "" || !(h.d.AllAccounts || h.d.Beta[sc.AccountID]) {
		http.Error(w, "not found", http.StatusNotFound)
		return Scope{}, nil, false
	}
	role, err := h.d.Members.Membership(r.Context(), sc.AccountID, sc.UserID)
	if err != nil || role == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return Scope{}, nil, false
	}
	srv, err := h.d.API.GetServer(ScopedContext(r.Context(), sc), &pb.GetServerRequest{Id: sc.ServerID})
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return Scope{}, nil, false
	}
	return sc, srv, true
}

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// openThread finds the server/user's open thread, or opens a fresh one. A
// thread found under a DIFFERENT account (task-11-carry #1: a manual
// ownership transfer leaves LatestOpenAssistantThread's account_id stale) is
// never read from or charged to the current scope: it is closed and a new
// thread is created for the current account instead. A thread written by a
// different provider or model is treated the same way (final review F2): its
// thinking blocks are bound to the model that produced them and its
// operator-channel messages are rejected by a model without that channel,
// so after a config change it cannot be continued.
func (h *Handler) openThread(ctx context.Context, sc Scope, loop *Loop) (store.AssistantThread, error) {
	t, ok, err := h.d.Threads.LatestOpen(ctx, sc.ServerID, sc.UserID)
	if err != nil {
		return store.AssistantThread{}, err
	}
	if ok && t.AccountID == sc.AccountID && sameModel(t, loop) {
		return t, nil
	}
	if ok {
		if err := h.d.Threads.Close(ctx, t.ID, sc.UserID); err != nil {
			return store.AssistantThread{}, err
		}
	}
	t = store.AssistantThread{ID: newID(), ServerID: sc.ServerID, AccountID: sc.AccountID, UserID: sc.UserID,
		Provider: loop.Provider.Name(), Model: loop.Provider.Model()}
	return t, h.d.Threads.Create(ctx, t)
}

// sameModel: the thread was written by the provider and model the current
// loop would continue it with.
func sameModel(t store.AssistantThread, loop *Loop) bool {
	return t.Provider == loop.Provider.Name() && t.Model == loop.Provider.Model()
}

// budget is the account's month budget; unpaid = no consumption this month
// (the platform cap's unpaid share, TurnInput.Unpaid).
func (h *Handler) budget(ctx context.Context, sc Scope, srv *pb.Server) (micros int64, unpaid bool, err error) {
	consumption, err := h.d.Threads.MonthConsumption(ctx, sc.AccountID)
	if err != nil {
		return 0, false, err
	}
	return h.d.Budget.MonthBudget(consumption, consumption == 0 && srv.Plan == "free"), consumption == 0, nil
}

func (h *Handler) turn(w http.ResponseWriter, r *http.Request) {
	sc, srv, ok := h.authorize(w, r)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTurnBody)).Decode(&body); err != nil || body.Text == "" {
		http.Error(w, "text is required", http.StatusBadRequest)
		return
	}
	// Fix round 1, finding 1: reserve the conversation BEFORE openThread and
	// hold it across the whole turn (thread open, budget read, every model
	// call, every append), releasing only after RunTurn returns. Reserving
	// only after openThread let two concurrent first-turns each create their
	// own thread and both get charged.
	release, busy := h.reserve(sc)
	if busy {
		http.Error(w, "a reply is already being written in this conversation", http.StatusConflict)
		return
	}
	defer release()

	loop := h.d.NewLoop()
	th, err := h.openThread(r.Context(), sc, loop)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	budget, unpaid, err := h.budget(r.Context(), sc, srv)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	emit := func(e Event) {
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.d.TurnTimeout)
	defer cancel()
	if err := loop.RunTurn(ctx, TurnInput{Scope: sc, ThreadID: th.ID, UserText: body.Text, BudgetMicros: budget, Unpaid: unpaid}, emit); err != nil {
		log.Printf("assistant: turn thread=%s: %v", th.ID, err)
		emit(Event{Type: "error", Text: "The assistant hit an internal error. Try again, or send this to a human."})
		emit(Event{Type: "done"})
	}
}

func (h *Handler) thread(w http.ResponseWriter, r *http.Request) {
	sc, srv, ok := h.authorize(w, r)
	if !ok {
		return
	}
	t, found, err := h.d.Threads.LatestOpen(r.Context(), sc.ServerID, sc.UserID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// task-11-carry #1: a thread under a different (stale) account is treated
	// as no thread here too — never read into the current scope's view. Final
	// review F2: so is a thread from another provider/model — the next turn
	// will not continue it (openThread closes it), so showing its transcript
	// would promise a conversation that is not there. NewLoop is only built
	// here to read the configured provider name and model; nothing runs.
	if found && (t.AccountID != sc.AccountID || !sameModel(t, h.d.NewLoop())) {
		found = false
	}
	resp := struct {
		ThreadID      string  `json:"threadId,omitempty"`
		Events        []Event `json:"events"`
		BudgetLeftPct *int    `json:"budgetLeftPct"`
		// Writes: the assistant can change this server (S2); the drawer's
		// empty state says what it can and cannot do from this.
		Writes  bool         `json:"writes"`
		Actions []actionView `json:"actions"`
		// Recent: this person's changes on this server that can still be
		// undone, from ANY of their threads (final review I2: after "New
		// conversation" or a model change the old transcript is hidden,
		// and with it every Undo button).
		Recent []actionView `json:"recent"`
	}{Events: []Event{}, Actions: []actionView{}, Recent: []actionView{}, Writes: h.d.Writes != nil}
	if found {
		resp.ThreadID = t.ID
		msgs, err := h.d.Threads.ListMessages(r.Context(), t.ID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		for _, m := range msgs {
			resp.Events = append(resp.Events, m.Display...)
		}
		resp.ThreadID = t.ID
		if h.d.Actions != nil {
			acts, err := h.d.Actions.ListActions(r.Context(), t.ID)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			for _, a := range acts {
				if owns(a, sc) {
					resp.Actions = append(resp.Actions, viewOf(a))
				}
			}
		}
	}
	if h.d.Actions != nil {
		recent, err := h.d.Actions.ListUndoable(r.Context(), sc.ServerID, sc.UserID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		for _, a := range recent {
			if owns(a, sc) && a.ThreadID != resp.ThreadID {
				resp.Recent = append(resp.Recent, viewOf(a))
			}
		}
	}
	// Fix round 1, finding 2: budgetLeftPct is only ever set when BOTH the
	// budget and the month-to-date spend were actually read. Swallowing a
	// MonthCost error would show a false 100%-left on a store failure — the
	// wrong kind of honest empty state is none at all (null), not "full".
	if b, _, err := h.budget(r.Context(), sc, srv); err == nil {
		if spent, err := h.d.Threads.MonthCost(r.Context(), sc.AccountID); err == nil {
			resp.BudgetLeftPct = pct(b-spent, b)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(resp)
}

// reserve claims the conversation's key for the duration of a non-turn
// mutation (new/delete): 409 if a turn (or another new/delete) is already
// holding it, otherwise the returned release func must be deferred by the
// caller. Fix round 1, finding 1: reading inFlight, unlocking, and only then
// acting let a turn start in the gap between the check and the mutation.
func (h *Handler) reserve(sc Scope) (release func(), busy bool) {
	key := conversationKey(sc)
	h.mu.Lock()
	if h.inFlight[key] {
		h.mu.Unlock()
		return nil, true
	}
	h.inFlight[key] = true
	h.mu.Unlock()
	return func() { h.mu.Lock(); delete(h.inFlight, key); h.mu.Unlock() }, false
}

func (h *Handler) newThread(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := h.authorize(w, r)
	if !ok {
		return
	}
	release, busy := h.reserve(sc)
	if busy {
		http.Error(w, "a reply is being written — try again when it finishes", http.StatusConflict)
		return
	}
	defer release()
	t, found, err := h.d.Threads.LatestOpen(r.Context(), sc.ServerID, sc.UserID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Fix round 1, finding 4: a store error is a 500. 204 is reserved for an
	// actual success (closed, or nothing open to close) — never a swallowed
	// failure the caller cannot see.
	if found {
		if err := h.d.Threads.Close(r.Context(), t.ID, sc.UserID); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteThread: the owner removes the open conversation before retention does
// (spec §4). Refused while a turn (or another new/delete) is writing into it.
func (h *Handler) deleteThread(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := h.authorize(w, r)
	if !ok {
		return
	}
	release, busy := h.reserve(sc)
	if busy {
		http.Error(w, "a reply is being written — try again when it finishes", http.StatusConflict)
		return
	}
	defer release()
	t, found, err := h.d.Threads.LatestOpen(r.Context(), sc.ServerID, sc.UserID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Fix round 2, finding 2 (confirmed gap of carry #1): a thread left behind
	// by a manual ownership transfer under a DIFFERENT account is not this
	// scope's thread to delete — openThread and GET /thread already treat it
	// as "no open thread"; deleteThread must too, or the caller can hard-delete
	// a conversation GET /thread hides from them.
	// The provider/model guard is deliberately NOT applied here: a thread hidden
	// after a model change is still this user's data, and delete is their only
	// way to remove it before retention does.
	if found && t.AccountID != sc.AccountID {
		found = false
	}
	if !found {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Fix round 1, finding 4: a store error is a 500, not a swallowed 204.
	if err := h.d.Threads.Delete(r.Context(), t.ID, sc.UserID); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SupportSender and UserEmails are the real interfaces wired by Task 12
// (escalate/solved) — *api.Service.SubmitSupportRequest and
// store.GetUserByID satisfy them respectively. PlatformRoles is still a
// placeholder for Task 13 (admin), declared here so Deps compiles ahead of
// that task.
type SupportSender interface {
	SubmitSupportRequest(ctx context.Context, r *pb.SubmitSupportRequestRequest) (*pb.SubmitSupportRequestResponse, error)
}

type UserEmails interface {
	GetUserByID(ctx context.Context, id string) (store.User, error)
}

// PlatformRoles resolves a user's platform role for the admin thread list —
// *store.Store satisfies it via GetUserByID, same as UserEmails.
type PlatformRoles interface {
	GetUserByID(ctx context.Context, id string) (store.User, error)
}

// supportMax mirrors supportMessageMaxLen in internal/api/supportrpc.go —
// SubmitSupportRequest rejects anything longer, so the escalation body must
// stay under it even when the owner's note is huge.
const supportMax = 5000

// EscalationMessage builds the support-inbox body for a "send to a human":
// enough context for a human to pick up the thread (server, account, user,
// thread id, which tools the assistant ran, where to answer it in the panel)
// followed by the owner's own note, truncated so the whole thing never
// exceeds supportMax runes. replyURL == "" drops the panel line.
func EscalationMessage(sc Scope, threadID string, tools []string, note, replyURL string) string {
	head := fmt.Sprintf("Escalated from the assistant.\nServer: %s\nAccount: %s\nUser: %s\nThread: %s\nTools used: %s\n",
		sc.ServerID, sc.AccountID, sc.UserID, threadID, strings.Join(tools, ", "))
	if replyURL != "" {
		// Replying there also shows the answer in the owner's assistant; a plain
		// email reply reaches them by email only.
		head += "Read and reply in the panel: " + replyURL + "\n"
	}
	head += "\nOwner's note:\n"
	room := supportMax - utf8.RuneCountInString(head)
	r := []rune(note)
	if len(r) > room {
		r = r[:room]
	}
	return head + string(r)
}

// escalate sends the current open conversation to the support inbox via
// SubmitSupportRequest and marks the thread escalated. task-11-carry #1's
// guard (a thread found under a DIFFERENT account is stale, never this
// scope's) applies here too: it is treated as no conversation to send.
func (h *Handler) escalate(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := h.authorize(w, r)
	if !ok {
		return
	}
	var body struct {
		Note string `json:"note"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEscalateBody)).Decode(&body)
	t, found, err := h.d.Threads.LatestOpen(r.Context(), sc.ServerID, sc.UserID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// A thread of another provider/model is hidden by GET /thread (final review
	// F2): the owner sees an empty drawer, so escalating it would send support a
	// conversation they never saw.
	if found && (t.AccountID != sc.AccountID || !sameModel(t, h.d.NewLoop())) {
		found = false
	}
	if !found {
		http.Error(w, "nothing to send yet — ask the assistant something first", http.StatusBadRequest)
		return
	}
	u, err := h.d.Users.GetUserByID(r.Context(), sc.UserID)
	if err != nil || u.Email == "" {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// task-12-carry #3: an error here must not send an escalation with a
	// silently empty tool list — 500, don't guess.
	msgs, err := h.d.Threads.ListMessages(r.Context(), t.ID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	seen := map[string]bool{}
	var tools []string
	for _, m := range msgs {
		for _, e := range m.Display {
			if e.Type == "tool_call" && !seen[e.Tool] {
				seen[e.Tool] = true
				tools = append(tools, e.Tool)
			}
		}
	}
	note := body.Note
	if strings.TrimSpace(note) == "" {
		note = "(no note)"
	}
	_, err = h.d.Support.SubmitSupportRequest(r.Context(), &pb.SubmitSupportRequestRequest{
		Email: u.Email, Message: EscalationMessage(sc, t.ID, tools, note, h.adminThreadURL(t.ID)), Page: "assistant:" + sc.ServerID, AccountId: sc.AccountID})
	if err != nil {
		http.Error(w, "could not send right now — try the support email or Discord", http.StatusServiceUnavailable)
		return
	}
	// task-12-carry #3: MarkEscalated failing AFTER the support email was
	// sent is bookkeeping only — the human already has the message — so log
	// it and still return 204 rather than telling the owner sending failed.
	if err := h.d.Threads.MarkEscalated(r.Context(), t.ID); err != nil {
		log.Printf("assistant: MarkEscalated thread=%s: %v", t.ID, err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// solved records the owner's own verdict on the open conversation. Same
// stale-account guard as escalate: a thread under a different account is
// treated as no conversation.
func (h *Handler) solved(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := h.authorize(w, r)
	if !ok {
		return
	}
	var body struct {
		Solved *bool `json:"solved"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Solved == nil {
		http.Error(w, "solved is required", http.StatusBadRequest)
		return
	}
	t, found, err := h.d.Threads.LatestOpen(r.Context(), sc.ServerID, sc.UserID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Same guard as escalate: a verdict on a hidden thread would skew the
	// solved-rate the admin page reports.
	if found && (t.AccountID != sc.AccountID || !sameModel(t, h.d.NewLoop())) {
		found = false
	}
	if !found {
		http.Error(w, "no conversation", http.StatusBadRequest)
		return
	}
	if err := h.d.Threads.SetSolved(r.Context(), t.ID, sc.UserID, *body.Solved); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// adminThreads lists recent assistant threads across all accounts for
// platform admins only — the deflection metric (cost, escalations, solved
// answers). Same service-key gate as every other route, then a role check
// that fails closed to 404 (not 403) so nothing about the route's existence
// leaks to staff or ordinary users.
func (h *Handler) adminThreads(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminUser(w, r); !ok {
		return
	}
	rows, err := h.d.Threads.AdminList(r.Context(), 200)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	type row struct {
		ID         string `json:"id"`
		ServerID   string `json:"serverId"`
		AccountID  string `json:"accountId"`
		UserID     string `json:"userId"`
		Model      string `json:"model"`
		CreatedAt  string `json:"createdAt"`
		LastAt     string `json:"lastAt"`
		Escalated  bool   `json:"escalated"`
		Solved     *bool  `json:"solved"`
		CostMicros int64  `json:"costMicros"`
		Messages   int32  `json:"messages"`
	}
	out := make([]row, 0, len(rows))
	for _, t := range rows {
		out = append(out, row{t.ID, t.ServerID, t.AccountID, t.UserID, t.Model, t.CreatedAt.UTC().Format(time.RFC3339),
			t.LastAt.UTC().Format(time.RFC3339), t.EscalatedAt != nil, t.Solved, t.CostMicros, t.Messages})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"threads": out})
}

// actionView is an action's CURRENT state for the drawer. The transcript's
// action event keeps the state it was written with; the panel overlays this.
type actionView struct {
	ID        string `json:"id"`
	TurnID    string `json:"turnId"`
	Tool      string `json:"tool"`
	Status    string `json:"status"`
	Summary   string `json:"summary"`
	Diff      string `json:"diff"`
	Reason    string `json:"reason,omitempty"`
	Result    string `json:"result,omitempty"`
	Undoable  bool   `json:"undoable"`
	ExpiresAt string `json:"expiresAt"`
}

func viewOf(a store.AssistantAction) actionView {
	exp := a.ExpiresAt.UTC().Format(time.RFC3339)
	// A pending card past its deadline cannot be applied (Claim checks
	// expires_at); say so now instead of waiting for the janitor.
	if a.Status == ActionPending && !time.Now().Before(a.ExpiresAt) {
		a.Status = ActionExpired
	}
	return actionView{ID: a.ID, TurnID: a.TurnID, Tool: a.Tool, Status: a.Status, Summary: a.Summary, Diff: a.Diff,
		Reason: a.Reason, Result: a.Result, ExpiresAt: exp,
		Undoable: a.Status == ActionApplied && a.Before != nil && time.Now().Before(a.ExpiresAt)}
}

// apply runs or dismisses an action waiting for the owner's click. Held under
// the conversation lock: a turn must not be writing while the owner applies.
func (h *Handler) apply(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := h.authorize(w, r)
	if !ok {
		return
	}
	var body struct {
		ActionID string `json:"actionId"`
		Decision string `json:"decision"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.ActionID == "" ||
		(body.Decision != "apply" && body.Decision != "dismiss") {
		http.Error(w, "actionId and decision (apply|dismiss) are required", http.StatusBadRequest)
		return
	}
	if h.d.Writes == nil {
		if body.Decision == "apply" {
			http.Error(w, "the assistant cannot change servers right now", http.StatusConflict)
			return
		}
	}
	release, busy := h.reserve(sc)
	if busy {
		http.Error(w, "a reply is being written — try again when it finishes", http.StatusConflict)
		return
	}
	defer release()
	wr := h.d.Writes
	if wr == nil { // dismiss while writes are switched off
		wr = &Writes{Store: h.d.Actions}
	}
	a, err := wr.Decide(r.Context(), sc, body.ActionID, body.Decision == "apply")
	if err == ErrActionGone {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		log.Printf("assistant: apply %s: %v", body.ActionID, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(viewOf(a))
}

// undo reverts one turn's applied actions ("Undo turn"). Works even when
// writes are switched off — undo only restores.
func (h *Handler) undo(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := h.authorize(w, r)
	if !ok {
		return
	}
	var body struct {
		TurnID string `json:"turnId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.TurnID == "" {
		http.Error(w, "turnId is required", http.StatusBadRequest)
		return
	}
	if h.d.Actions == nil {
		http.Error(w, "nothing to undo", http.StatusConflict)
		return
	}
	release, busy := h.reserve(sc)
	if busy {
		http.Error(w, "a reply is being written — try again when it finishes", http.StatusConflict)
		return
	}
	defer release()
	wr := h.d.Writes
	if wr == nil {
		wr = &Writes{API: h.undoAPI(), Store: h.d.Actions, Tools: toolMap(WriteToolset())}
	}
	if wr.API == nil {
		http.Error(w, "undo is unavailable right now", http.StatusServiceUnavailable)
		return
	}
	out, err := wr.UndoTurn(r.Context(), sc, body.TurnID)
	if err == ErrActionGone {
		http.Error(w, "nothing in this turn can be undone", http.StatusConflict)
		return
	}
	if err != nil {
		log.Printf("assistant: undo turn %s: %v", body.TurnID, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"results": out})
}

// undoAPI: the write surface for undo while writes are switched off. API is
// the same *api.Service in production; a read-only fake in tests has no write
// methods, and then undo reports failure instead of panicking.
func (h *Handler) undoAPI() WriteAPI {
	if wa, ok := h.d.API.(WriteAPI); ok {
		return wa
	}
	return nil
}

func toolMap(ts []WriteTool) map[string]WriteTool {
	m := make(map[string]WriteTool, len(ts))
	for _, t := range ts {
		m[t.Spec.Name] = t
	}
	return m
}
