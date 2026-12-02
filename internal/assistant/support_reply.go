package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"mchost/internal/email"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// SupportMailer sends the customer a copy of a support reply with Reply-To
// set to the support inbox, so their answer lands with us, not at noreply@.
// email.SMTPMailer satisfies it.
type SupportMailer interface {
	SendReplyTo(to, replyTo, subject, textBody, htmlBody string) error
}

// RoleSupport marks a reply a human from support wrote into an escalated
// thread. Its Raw is empty: it never enters the provider history as its own
// message (a second user message in a row, or an assistant message the model
// did not write, would change what the model replays). The loop hands it to
// the model inside the owner's next message instead — see supportNote.
const RoleSupport = "support"

// supportReplyMax mirrors supportMax: the same cap the owner's escalation
// note lives under, and a reply longer than that belongs in a call.
const supportReplyMax = 5000

// supportNote is what the model reads, ahead of the owner's next message,
// about support replies written since its last answer.
func supportNote(replies []string) string {
	if len(replies) == 0 {
		return ""
	}
	return "[Platform note] TrueTick support (a human on the hosting's staff) replied to the owner in this conversation since your last answer:\n\n" +
		strings.Join(replies, "\n\n---\n\n") +
		"\n\nTake it into account. Do not contradict it without new measurements; if you disagree, say what you measured."
}

// adminUser passes only platform admins (service key, then role) and fails
// closed to 404 like adminThreads, so the routes' existence never leaks.
func (h *Handler) adminUser(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	if !keyOK(r.Header.Get("x-api-key"), h.d.APIKey) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return store.User{}, false
	}
	u, err := h.d.Admins.GetUserByID(r.Context(), r.Header.Get("X-User-Id"))
	if err != nil || u.Role != "admin" {
		http.Error(w, "not found", http.StatusNotFound)
		return store.User{}, false
	}
	return u, true
}

// escalatedThread loads the thread named in the path. Only an ESCALATED thread
// is served: the drawer promises "our support team reads one when you send it
// to a human", so a conversation the owner never sent stays unread.
func (h *Handler) escalatedThread(w http.ResponseWriter, r *http.Request) (store.AssistantThread, bool) {
	t, found, err := h.d.Threads.Get(r.Context(), r.PathValue("tid"))
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return store.AssistantThread{}, false
	}
	if !found || t.EscalatedAt == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return store.AssistantThread{}, false
	}
	return t, true
}

// visibleToOwner: the owner's drawer shows this thread. GET /thread shows it
// only while it is their latest open thread on the server, written by the
// configured model, and the server still belongs to the thread's account with
// the owner still a member of it (an ownership transfer hides it). A reply to
// a hidden thread reaches the owner by email only, and the email says so.
func (h *Handler) visibleToOwner(ctx context.Context, t store.AssistantThread) (bool, error) {
	open, ok, err := h.d.Threads.LatestOpen(ctx, t.ServerID, t.UserID)
	if err != nil {
		return false, err
	}
	if !ok || open.ID != t.ID || !sameModel(t, h.d.NewLoop()) {
		return false, nil
	}
	role, err := h.d.Members.Membership(ctx, t.AccountID, t.UserID)
	if err != nil || role == "" {
		return false, err
	}
	sc := Scope{AccountID: t.AccountID, UserID: t.UserID, ServerID: t.ServerID}
	if _, err := h.d.API.GetServer(ScopedContext(ctx, sc), &pb.GetServerRequest{Id: t.ServerID}); err != nil {
		return false, nil // NotFound = the server left this account; any error = not provably visible
	}
	return true, nil
}

// adminThread returns one escalated conversation as the owner saw it, plus
// who to reply to and whether a reply would show in their drawer.
func (h *Handler) adminThread(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminUser(w, r); !ok {
		return
	}
	t, ok := h.escalatedThread(w, r)
	if !ok {
		return
	}
	msgs, err := h.d.Threads.ListMessages(r.Context(), t.ID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// A deleted owner (manual account deletion) must not lock the transcript
	// away: the page shows no address and the reply reports the mail failure.
	ownerEmail := ""
	if owner, err := h.d.Users.GetUserByID(r.Context(), t.UserID); err == nil {
		ownerEmail = owner.Email
	}
	visible, err := h.visibleToOwner(r.Context(), t)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	events := []Event{}
	for _, m := range msgs {
		events = append(events, m.Display...)
	}
	resp := map[string]any{
		"id": t.ID, "serverId": t.ServerID, "accountId": t.AccountID, "userId": t.UserID, "ownerEmail": ownerEmail,
		"model": t.Model, "createdAt": t.CreatedAt.UTC().Format(time.RFC3339), "escalatedAt": t.EscalatedAt.UTC().Format(time.RFC3339),
		"closed": t.ClosedAt != nil, "visibleToOwner": visible, "solved": t.Solved, "events": events,
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(resp)
}

// adminReply writes a support reply into an escalated thread and emails the
// owner a copy. The thread row is written first: it is what the admin page and
// the drawer read back, and a mail failure is reported, not hidden.
func (h *Handler) adminReply(w http.ResponseWriter, r *http.Request) {
	admin, ok := h.adminUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEscalateBody)).Decode(&body); err != nil {
		http.Error(w, "text is required", http.StatusBadRequest)
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		http.Error(w, "text is required", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(text) > supportReplyMax {
		http.Error(w, "reply is too long", http.StatusBadRequest)
		return
	}
	t, ok := h.escalatedThread(w, r)
	if !ok {
		return
	}
	if err := h.appendSupportReply(r.Context(), t, text); err == errBusy {
		http.Error(w, "the assistant is writing a reply in this conversation — try again in a moment", http.StatusConflict)
		return
	} else if err != nil {
		log.Printf("assistant: support reply thread=%s: %v", t.ID, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	log.Printf("assistant: support reply thread=%s server=%s by admin=%s", t.ID, t.ServerID, admin.ID)

	visible, err := h.visibleToOwner(r.Context(), t)
	if err != nil {
		log.Printf("assistant: support reply visibility thread=%s: %v", t.ID, err)
	}
	emailed, mailErr := false, ""
	owner, err := h.d.Users.GetUserByID(r.Context(), t.UserID)
	switch {
	case err != nil || owner.Email == "":
		mailErr = "the owner's email address could not be read"
	case h.d.SupportMail == nil || h.d.SupportEmail == "":
		mailErr = "email is not configured on this control plane"
	default:
		// The email points at the drawer only when the drawer shows the reply.
		url := ""
		if visible && h.d.PanelURL != "" {
			url = strings.TrimRight(h.d.PanelURL, "/") + "/dashboard/servers/" + t.ServerID
		}
		subject, textBody := email.SupportReplyContent(t.ServerID, text, url)
		if err := h.d.SupportMail.SendReplyTo(owner.Email, h.d.SupportEmail, subject, textBody, ""); err != nil {
			log.Printf("assistant: support reply mail thread=%s: %v", t.ID, err)
			mailErr = "sending failed"
		} else {
			emailed = true
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"emailed": emailed, "emailError": mailErr, "visibleToOwner": visible})
}

var errBusy = errors.New("conversation busy")

// adminThreadURL is the admin page of one thread, for the escalation email.
func (h *Handler) adminThreadURL(threadID string) string {
	if h.d.PanelURL == "" {
		return ""
	}
	return strings.TrimRight(h.d.PanelURL, "/") + "/dashboard/admin/assistant/" + threadID
}

// appendSupportReply appends at max(seq)+1 under the same per-conversation
// lock as a turn, and releases it before any mail is sent: a slow SMTP server
// must not 409 the owner's next message.
func (h *Handler) appendSupportReply(ctx context.Context, t store.AssistantThread, text string) error {
	release, busy := h.reserve(Scope{ServerID: t.ServerID, UserID: t.UserID})
	if busy {
		return errBusy
	}
	defer release()
	msgs, err := h.d.Threads.ListMessages(ctx, t.ID)
	if err != nil {
		return err
	}
	seq := int32(0)
	if n := len(msgs); n > 0 {
		seq = msgs[n-1].Seq + 1
	}
	return h.d.Threads.AppendMessage(ctx, StoredMessage{ThreadID: t.ID, Seq: seq, Role: RoleSupport,
		Display: []Event{{Type: "support", Text: text}}})
}
