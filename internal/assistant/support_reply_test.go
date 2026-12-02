package assistant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"mchost/internal/assistant"
	"mchost/internal/assistant/assistanttest"
	"mchost/internal/store"
)

type sentMail struct{ to, replyTo, subject, body string }

type fakeMailer struct {
	mu   sync.Mutex
	sent []sentMail
	err  error
}

func (f *fakeMailer) SendReplyTo(to, replyTo, subject, textBody, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, sentMail{to, replyTo, subject, textBody})
	return nil
}

// replyFixture: thread t1 of owner-1 on srv, escalated or not; admin-1 is a
// platform admin, staff-1 is not.
func replyFixture(escalated bool, mail *fakeMailer) (*repo, http.Handler) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	rp.Messages["t1"] = []assistant.StoredMessage{
		{ThreadID: "t1", Seq: 0, Role: "user", Display: []assistant.Event{{Type: "user", Text: "why is my server lagging"}}},
		{ThreadID: "t1", Seq: 1, Role: "assistant", Display: []assistant.Event{{Type: "text", Text: "TPS was 20."}}},
	}
	rp.escalated["t1"] = escalated
	users := fakeUsers{
		"owner-1": {ID: "owner-1", Email: "owner@example.com"},
		"admin-1": {ID: "admin-1", Role: "admin"},
		"staff-1": {ID: "staff-1", Role: "staff"},
	}
	d := testDepsWithSupport(rp, members{"owner-1": "owner"}, &fakeSupport{}, users)
	d.Admins = users
	if mail != nil {
		d.SupportMail, d.SupportEmail = mail, "support@truetick.gg"
	}
	d.PanelURL = "https://truetick.gg"
	mux := http.NewServeMux()
	assistant.NewHandler(d).Register(mux)
	return rp, mux
}

func adminReq(method, path, user, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("x-api-key", "svc")
	r.Header.Set("X-User-Id", user)
	return r
}

func TestAdminReplySavesEmailsAndShowsInDrawer(t *testing.T) {
	mail := &fakeMailer{}
	rp, h := replyFixture(true, mail)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, adminReq("POST", "/v1/admin/assistant/threads/t1/reply", "admin-1", `{"text":"  Lower view-distance to 10.  "}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, body=%s", rec.Code, rec.Body)
	}
	var out struct {
		Emailed        bool   `json:"emailed"`
		EmailError     string `json:"emailError"`
		VisibleToOwner bool   `json:"visibleToOwner"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.Emailed || out.EmailError != "" || !out.VisibleToOwner {
		t.Fatalf("response = %+v", out)
	}
	msgs, _ := rp.ListMessages(context.Background(), "t1")
	last := msgs[len(msgs)-1]
	if last.Seq != 2 || last.Role != assistant.RoleSupport || len(last.Raw) != 0 ||
		len(last.Display) != 1 || last.Display[0].Type != "support" || last.Display[0].Text != "Lower view-distance to 10." {
		t.Fatalf("stored = %+v", last)
	}
	if len(mail.sent) != 1 {
		t.Fatalf("mails = %d, want 1", len(mail.sent))
	}
	m := mail.sent[0]
	if m.to != "owner@example.com" || m.replyTo != "support@truetick.gg" ||
		!strings.Contains(m.body, "Lower view-distance to 10.") || !strings.Contains(m.body, "/dashboard/servers/srv") {
		t.Fatalf("mail = %+v", m)
	}
	// The owner's drawer (GET /thread) now carries the reply.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, threadReq("owner-1"))
	if !strings.Contains(rec.Body.String(), `"type":"support"`) {
		t.Fatalf("drawer lacks the reply: %s", rec.Body)
	}
}

// The drawer promises support reads a conversation only once it is sent to a
// human: an unescalated thread is a 404 for reads and replies alike, and a
// non-admin never learns the route exists.
func TestAdminThreadRoutesNeedAdminAndEscalation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		escalated bool
		user      string
		want      int
	}{
		{"staff", true, "staff-1", http.StatusNotFound},
		{"owner", true, "owner-1", http.StatusNotFound},
		{"not escalated", false, "admin-1", http.StatusNotFound},
		{"admin", true, "admin-1", http.StatusOK},
	} {
		mail := &fakeMailer{}
		rp, h := replyFixture(tc.escalated, mail)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, adminReq("GET", "/v1/admin/assistant/threads/t1", tc.user, ""))
		if rec.Code != tc.want {
			t.Errorf("%s: GET code = %d, want %d", tc.name, rec.Code, tc.want)
		}
		if tc.want == http.StatusOK && (!strings.Contains(rec.Body.String(), "owner@example.com") || !strings.Contains(rec.Body.String(), "TPS was 20.")) {
			t.Errorf("%s: GET body = %s", tc.name, rec.Body)
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, adminReq("POST", "/v1/admin/assistant/threads/t1/reply", tc.user, `{"text":"hi"}`))
		if rec.Code != tc.want {
			t.Errorf("%s: reply code = %d, want %d", tc.name, rec.Code, tc.want)
		}
		msgs, _ := rp.ListMessages(context.Background(), "t1")
		if wrote := len(msgs) == 3; wrote != (tc.want == http.StatusOK) || (tc.want != http.StatusOK && len(mail.sent) > 0) {
			t.Errorf("%s: messages = %d, mails = %d", tc.name, len(msgs), len(mail.sent))
		}
	}
}

func TestAdminReplyWithoutMailIsSavedAndSaysSo(t *testing.T) {
	for name, mail := range map[string]*fakeMailer{"no mailer": nil, "send fails": {err: fmt.Errorf("smtp down")}} {
		rp, h := replyFixture(true, mail)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, adminReq("POST", "/v1/admin/assistant/threads/t1/reply", "admin-1", `{"text":"hi"}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: code = %d", name, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"emailed":false`) || strings.Contains(rec.Body.String(), `"emailError":""`) {
			t.Errorf("%s: body = %s", name, rec.Body)
		}
		if msgs, _ := rp.ListMessages(context.Background(), "t1"); len(msgs) != 3 {
			t.Errorf("%s: reply not saved", name)
		}
	}
}

// The owner started a new conversation after escalating: the reply still
// lands in the escalated thread and reaches them by email, and neither the
// email nor the admin is told it is in the assistant.
func TestAdminReplyToAHiddenThreadPromisesEmailOnly(t *testing.T) {
	mail := &fakeMailer{}
	rp, h := replyFixture(true, mail)
	_ = rp.Close(context.Background(), "t1", "owner-1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, adminReq("GET", "/v1/admin/assistant/threads/t1", "admin-1", ""))
	if !strings.Contains(rec.Body.String(), `"closed":true`) || !strings.Contains(rec.Body.String(), `"visibleToOwner":false`) {
		t.Fatalf("GET = %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, adminReq("POST", "/v1/admin/assistant/threads/t1/reply", "admin-1", `{"text":"hi"}`))
	if !strings.Contains(rec.Body.String(), `"visibleToOwner":false`) || !strings.Contains(rec.Body.String(), `"emailed":true`) {
		t.Fatalf("reply = %s", rec.Body)
	}
	if len(mail.sent) != 1 || strings.Contains(mail.sent[0].body, "assistant on your server's page") || strings.Contains(mail.sent[0].body, "/dashboard/servers/") {
		t.Fatalf("hidden-thread email points at the drawer: %+v", mail.sent)
	}
}

// A user row removed by manual account deletion must not lock the transcript.
func TestAdminThreadOfADeletedOwnerStillOpens(t *testing.T) {
	rp, _ := replyFixture(true, nil)
	users := fakeUsers{"admin-1": {ID: "admin-1", Role: "admin"}}
	d := testDepsWithSupport(rp, members{"owner-1": "owner"}, &fakeSupport{}, users)
	d.Admins = users
	mux := http.NewServeMux()
	assistant.NewHandler(d).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, adminReq("GET", "/v1/admin/assistant/threads/t1", "admin-1", ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ownerEmail":""`) {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, adminReq("GET", "/v1/admin/assistant/threads/nope", "admin-1", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown thread: code = %d, want 404", rec.Code)
	}
}

func TestAdminReplyRejectsEmptyAndHuge(t *testing.T) {
	_, h := replyFixture(true, &fakeMailer{})
	for _, body := range []string{`{"text":"   "}`, `{}`, `{"text":"` + strings.Repeat("x", 5001) + `"}`} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, adminReq("POST", "/v1/admin/assistant/threads/t1/reply", "admin-1", body))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %.20s…: code = %d, want 400", body, rec.Code)
		}
	}
}

// A support reply is not provider history; the model reads it inside the
// owner's next message, once.
func TestSupportReplyReachesTheModelInTheNextUserMessageOnce(t *testing.T) {
	st := assistanttest.NewStore()
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "ok", Stop: assistant.StopEnd}, {Text: "ok", Stop: assistant.StopEnd}}}
	l := &assistant.Loop{Provider: p, Tools: assistant.NewRegistry(ownAPI{}), Store: st,
		Prices: map[string]assistant.Prices{"fake-model": {}}, System: "s", MaxToolCalls: 5}
	ctx := context.Background()
	user, _ := p.UserText("why lag")
	asst, _ := p.AssistantText("TPS 20")
	for _, m := range []assistant.StoredMessage{
		{ThreadID: "t", Seq: 0, Role: "user", Raw: user, Display: []assistant.Event{{Type: "user", Text: "why lag"}}},
		{ThreadID: "t", Seq: 1, Role: "assistant", Raw: asst, Display: []assistant.Event{{Type: "text", Text: "TPS 20"}}},
		{ThreadID: "t", Seq: 2, Role: assistant.RoleSupport, Display: []assistant.Event{{Type: "support", Text: "Remove the duplicate PuzzlesLib."}}},
	} {
		if err := st.AppendMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	in := assistant.TurnInput{Scope: assistant.Scope{AccountID: "acc", UserID: "u", ServerID: "srv"}, ThreadID: "t", UserText: "done, still lags", BudgetMicros: 1 << 40}
	if err := l.RunTurn(ctx, in, func(assistant.Event) {}); err != nil {
		t.Fatal(err)
	}
	h := p.Requests[0].History
	if len(h) != 3 {
		t.Fatalf("history = %d messages, want 3 (support reply is not its own message)", len(h))
	}
	first := string(h[2])
	if !strings.Contains(first, "Remove the duplicate PuzzlesLib.") || !strings.Contains(first, "done, still lags") {
		t.Fatalf("next user message = %s", first)
	}
	msgs, _ := st.ListMessages(ctx, "t")
	if msgs[3].Seq != 3 || msgs[3].Display[0].Text != "done, still lags" {
		t.Fatalf("stored user turn = %+v (seq must follow the reply, display shows only what the owner typed)", msgs[3])
	}
	in.UserText = "thanks"
	if err := l.RunTurn(ctx, in, func(assistant.Event) {}); err != nil {
		t.Fatal(err)
	}
	h = p.Requests[1].History
	if last := string(h[len(h)-1]); strings.Contains(last, "PuzzlesLib") {
		t.Fatalf("support note repeated: %s", last)
	}
}
