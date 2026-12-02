package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// S2 (spec §2 «Пишущие», «Откат»): the assistant changes the server itself,
// inside a whitelist, with every change journaled BEFORE it is made so the
// owner can undo the turn. Two classes never apply on the model's say-so —
// security settings and stopping/restarting with players online — they wait
// for the owner's click. Which class a call falls in is decided here, by
// code, from the path/key/state; never by the model.

// WriteAPI is the slice of *api.Service the write tools call — each method
// runs its own ownServer gate against the metadata ScopedContext sets, so a
// write can never do more than the chatting person could click themselves.
type WriteAPI interface {
	ServerAPI
	SetServerProperties(context.Context, *pb.SetServerPropertiesRequest) (*pb.Server, error)
	SetServerMotd(context.Context, *pb.SetServerMotdRequest) (*pb.Server, error)
	WriteFile(context.Context, *pb.WriteFileRequest) (*pb.WriteFileResponse, error)
	DeleteFile(context.Context, *pb.DeleteFileRequest) (*pb.DeleteFileResponse, error)
	AddServerMod(context.Context, *pb.AddServerModRequest) (*pb.AddServerModResponse, error)
	// CheckServerMod: every AddServerMod gate, no write.
	CheckServerMod(context.Context, *pb.AddServerModRequest) (*pb.AddServerModResponse, error)
	RemoveServerMod(context.Context, *pb.RemoveServerModRequest) (*pb.RemoveServerModResponse, error)
	StartServer(context.Context, *pb.StartServerRequest) (*pb.Server, error)
	StopServer(context.Context, *pb.StopServerRequest) (*pb.Server, error)
	RestartServer(context.Context, *pb.RestartServerRequest) (*pb.Server, error)
	AddServerPort(context.Context, *pb.AddServerPortRequest) (*pb.Server, error)
	RemoveServerPort(context.Context, *pb.RemoveServerPortRequest) (*pb.Server, error)
}

// ActionStore is the journal (assistant_actions, migration 0083).
type ActionStore interface {
	InsertAction(ctx context.Context, a store.AssistantAction) error
	ClaimAction(ctx context.Context, id, from, to string) (bool, error)
	// byOwner: the owner made this change outside the chat (Apply, Dismiss,
	// Undo); the model hears of it at its next turn (TakeUnreported).
	// expires zero keeps the row's deadline.
	ResolveAction(ctx context.Context, id, from, to string, before, after []byte, result string, byOwner bool, expires time.Time) (bool, error)
	// TakeUnreported: this person's changes on this server the model has not
	// heard of — any thread, so an Undo from "Earlier changes" reaches the
	// conversation happening now (re-review).
	TakeUnreported(ctx context.Context, serverID, userID string) ([]store.AssistantAction, error)
	// ListTurn: one turn's actions, for Undo — found by the turn, not by the
	// open thread, so Undo survives "New conversation" and a model change
	// (final review I2).
	ListTurn(ctx context.Context, turnID string) ([]store.AssistantAction, error)
	// ListUndoable: applied, undoable, inside the window — any thread.
	ListUndoable(ctx context.Context, serverID, userID string) ([]store.AssistantAction, error)
	GetAction(ctx context.Context, id string) (store.AssistantAction, bool, error)
	ListActions(ctx context.Context, threadID string) ([]store.AssistantAction, error)
}

// Action statuses (migration 0083).
const (
	ActionPending   = "pending"
	ActionApplying  = "applying"
	ActionApplied   = "applied"
	ActionFailed    = "failed"
	ActionDismissed = "dismissed"
	ActionUndoing   = "undoing"
	ActionUndone    = "undone"
	ActionExpired   = "expired"
)

// Prepared is what a write tool decided before touching anything.
type Prepared struct {
	// Request is exactly what Apply runs — for a pending action it is stored
	// and replayed on the owner's click; the model never sees or edits it.
	Request json.RawMessage
	// Summary and Diff are what the owner sees on the action card.
	Summary, Diff string
	// Approval non-empty = the owner must click Apply; it is the reason shown.
	Approval string
}

// WriteTool is one whitelisted write. Snapshot and Revert are nil for a write
// that cannot be undone (power).
type WriteTool struct {
	Spec     ToolSpec
	Prepare  func(ctx context.Context, api WriteAPI, sc Scope, input json.RawMessage) (Prepared, error)
	Snapshot func(ctx context.Context, api WriteAPI, sc Scope, req json.RawMessage) (json.RawMessage, error)
	Apply    func(ctx context.Context, api WriteAPI, sc Scope, req json.RawMessage) (after json.RawMessage, result string, err error)
	// Revert restores before only where the current state still equals
	// after — an owner's later edit is never overwritten by an undo.
	Revert func(ctx context.Context, api WriteAPI, sc Scope, before, after json.RawMessage) (string, error)
}

// Writes runs write tools for the loop and Apply/Dismiss/Undo for the handler.
type Writes struct {
	API   WriteAPI
	Store ActionStore
	Tools map[string]WriteTool
	// UndoTTL: how long "Undo turn" stays possible (spec: 7 days).
	UndoTTL time.Duration
	// PendingTTL: how long an Apply card waits for the owner.
	PendingTTL time.Duration
	now        func() time.Time
}

func NewWrites(api WriteAPI, st ActionStore, tools ...WriteTool) *Writes {
	w := &Writes{API: api, Store: st, Tools: map[string]WriteTool{}, UndoTTL: 7 * 24 * time.Hour, PendingTTL: 24 * time.Hour, now: time.Now}
	for _, t := range tools {
		w.Tools[t.Spec.Name] = t
	}
	return w
}

func (w *Writes) Has(name string) bool {
	if w == nil {
		return false
	}
	_, ok := w.Tools[name]
	return ok
}

func (w *Writes) Specs() []ToolSpec {
	if w == nil {
		return nil
	}
	out := make([]ToolSpec, 0, len(w.Tools))
	for _, t := range w.Tools {
		out = append(out, t.Spec)
	}
	return out
}

// Turn identifies the conversation position an action belongs to.
type Turn struct{ ThreadID, TurnID string }

// Execute runs one write call of the model. It never returns a Go error: a
// refusal or a failure is a result the model reads, as with read tools.
func (w *Writes) Execute(ctx context.Context, sc Scope, tn Turn, call ToolCall) (ToolResult, *Event) {
	fail := func(msg string) (ToolResult, *Event) {
		return ToolResult{CallID: call.ID, Name: call.Name, Content: msg, IsError: true}, nil
	}
	wt, ok := w.Tools[call.Name]
	if !ok {
		return fail(fmt.Sprintf("tool %q is not available", call.Name))
	}
	sctx := ScopedContext(ctx, sc)
	prep, err := wt.Prepare(sctx, w.API, sc, call.Input)
	if err != nil {
		return fail(toolError(err))
	}
	// Journal writes must survive a client that disconnects right after the
	// change is made: the change happened, so its undo record must exist.
	bg := context.WithoutCancel(ctx)
	a := store.AssistantAction{ID: newID(), ThreadID: tn.ThreadID, TurnID: tn.TurnID, ServerID: sc.ServerID,
		AccountID: sc.AccountID, UserID: sc.UserID, Tool: call.Name, Request: prep.Request,
		Summary: prep.Summary, Diff: prep.Diff, Reason: prep.Approval}
	if prep.Approval != "" {
		a.Status, a.ExpiresAt = ActionPending, w.now().Add(w.PendingTTL)
		if err := w.Store.InsertAction(bg, a); err != nil {
			log.Printf("assistant: journal pending %s: %v", call.Name, err)
			return fail("could not record this change for the owner's approval; nothing was changed")
		}
		ev := actionEvent(a, tn.TurnID)
		return ToolResult{CallID: call.ID, Name: call.Name, Content: fmt.Sprintf(
			"NOT applied. This change needs the owner's approval (%s). It is shown to them as a card with Apply and Dismiss. Tell them it is waiting for their click; do not try to make the same change another way.",
			prep.Approval)}, &ev
	}
	var before json.RawMessage
	if wt.Snapshot != nil {
		if before, err = wt.Snapshot(sctx, w.API, sc, prep.Request); err != nil {
			return fail("could not back up the current state for undo, so nothing was changed: " + toolError(err))
		}
	}
	a.Status, a.Before, a.ExpiresAt = ActionApplying, before, w.now().Add(w.UndoTTL)
	// Journal BEFORE the write (spec «Откат»): a crash between the two leaves
	// an 'applying' row whose before is known, never a change with no undo.
	if err := w.Store.InsertAction(bg, a); err != nil {
		log.Printf("assistant: journal %s: %v", call.Name, err)
		return fail("could not record the undo point, so nothing was changed")
	}
	after, result, err := wt.Apply(sctx, w.API, sc, prep.Request)
	if err != nil {
		msg := toolError(err)
		if _, rerr := w.Store.ResolveAction(bg, a.ID, ActionApplying, ActionFailed, nil, nil, msg, false, time.Time{}); rerr != nil {
			log.Printf("assistant: journal failure %s: %v", a.ID, rerr)
		}
		a.Status, a.Result = ActionFailed, msg
		ev := actionEvent(a, tn.TurnID)
		return ToolResult{CallID: call.ID, Name: call.Name, Content: "the change failed and was not made: " + msg, IsError: true}, &ev
	}
	undo := " The owner can undo it with \"Undo turn\"."
	if ok, err := w.Store.ResolveAction(bg, a.ID, ActionApplying, ActionApplied, nil, after, result, false, time.Time{}); err != nil || !ok {
		// Final review I7: the change happened but its row did not reach
		// 'applied', so Undo would not find it — never promise it then.
		log.Printf("assistant: journal applied %s: ok=%v err=%v", a.ID, ok, err)
		undo = " It was made, but its undo record could not be confirmed, so do not promise the owner an undo for it."
	}
	a.Status, a.Result = ActionApplied, result
	ev := actionEvent(a, tn.TurnID)
	if wt.Revert == nil {
		undo = " This cannot be undone."
	}
	return ToolResult{CallID: call.ID, Name: call.Name, Content: "Done: " + prep.Summary + ". " + result + undo}, &ev
}

func actionEvent(a store.AssistantAction, turnID string) Event {
	return Event{Type: "action", ActionID: a.ID, TurnID: turnID, Tool: a.Tool, Status: a.Status,
		Text: a.Summary, Diff: a.Diff, Reason: a.Reason, Result: a.Result}
}

// ErrActionGone: no such action for this scope, or it can no longer move.
var ErrActionGone = fmt.Errorf("this change is no longer waiting — it was applied, dismissed or expired")

// owns: an action is only ever touched by the person, account and server it
// was proposed for.
func owns(a store.AssistantAction, sc Scope) bool {
	return a.AccountID == sc.AccountID && a.UserID == sc.UserID && a.ServerID == sc.ServerID
}

// Decide applies or dismisses a pending action on the owner's click.
func (w *Writes) Decide(ctx context.Context, sc Scope, actionID string, apply bool) (store.AssistantAction, error) {
	a, ok, err := w.Store.GetAction(ctx, actionID)
	if err != nil {
		return a, err
	}
	if !ok || !owns(a, sc) {
		return a, ErrActionGone
	}
	if !apply {
		won, err := w.Store.ResolveAction(ctx, a.ID, ActionPending, ActionDismissed, nil, nil, "dismissed by the owner", true, time.Time{})
		if err != nil {
			return a, err
		}
		if !won {
			return a, ErrActionGone
		}
		a.Status = ActionDismissed
		return a, nil
	}
	wt, ok := w.Tools[a.Tool]
	if !ok {
		return a, ErrActionGone
	}
	won, err := w.Store.ClaimAction(ctx, a.ID, ActionPending, ActionApplying)
	if err != nil {
		return a, err
	}
	if !won {
		return a, ErrActionGone
	}
	bg := context.WithoutCancel(ctx)
	sctx := ScopedContext(bg, sc)
	var before json.RawMessage
	if wt.Snapshot != nil {
		if before, err = wt.Snapshot(sctx, w.API, sc, a.Request); err != nil {
			msg := "could not back up the current state for undo, so nothing was changed: " + toolError(err)
			_, _ = w.Store.ResolveAction(bg, a.ID, ActionApplying, ActionFailed, nil, nil, msg, true, time.Time{})
			a.Status, a.Result = ActionFailed, msg
			return a, nil
		}
		// Final review I7: the undo point is saved BEFORE the write, as in
		// Execute — a crash between the two leaves an 'applying' row that
		// knows what to restore (the janitor then marks it for a look).
		if _, err := w.Store.ResolveAction(bg, a.ID, ActionApplying, ActionApplying, before, nil, "", true, time.Time{}); err != nil {
			log.Printf("assistant: journal undo point %s: %v", a.ID, err)
		}
	}
	after, result, err := wt.Apply(sctx, w.API, sc, a.Request)
	if err != nil {
		msg := toolError(err)
		_, _ = w.Store.ResolveAction(bg, a.ID, ActionApplying, ActionFailed, before, nil, msg, true, time.Time{})
		a.Status, a.Result = ActionFailed, msg
		return a, nil
	}
	// Final review I1: the 7-day undo window starts when the change is made,
	// not when it was proposed (the row still held proposal + 24 h).
	if _, err := w.Store.ResolveAction(bg, a.ID, ActionApplying, ActionApplied, before, after, result, true, w.now().Add(w.UndoTTL)); err != nil {
		log.Printf("assistant: journal applied %s: %v", a.ID, err)
	}
	a.Status, a.Result, a.Before, a.After = ActionApplied, result, before, after
	return a, nil
}

// UndoOutcome is one action's result of an "Undo turn".
type UndoOutcome struct {
	ActionID string `json:"actionId"`
	Status   string `json:"status"`
	Result   string `json:"result"`
}

// UndoTurn reverts a turn's applied actions, newest first.
func (w *Writes) UndoTurn(ctx context.Context, sc Scope, turnID string) ([]UndoOutcome, error) {
	all, err := w.Store.ListTurn(ctx, turnID)
	if err != nil {
		return nil, err
	}
	var todo []store.AssistantAction
	for _, a := range all {
		if a.TurnID == turnID && owns(a, sc) && a.Status == ActionApplied {
			todo = append(todo, a)
		}
	}
	if len(todo) == 0 {
		return nil, ErrActionGone
	}
	bg := context.WithoutCancel(ctx)
	sctx := ScopedContext(bg, sc)
	out := make([]UndoOutcome, 0, len(todo))
	for i := len(todo) - 1; i >= 0; i-- {
		a := todo[i]
		wt, ok := w.Tools[a.Tool]
		if !ok || wt.Revert == nil || a.Before == nil {
			out = append(out, UndoOutcome{a.ID, a.Status, "this change cannot be undone"})
			continue
		}
		won, err := w.Store.ClaimAction(bg, a.ID, ActionApplied, ActionUndoing)
		if err != nil {
			return out, err
		}
		if !won {
			out = append(out, UndoOutcome{a.ID, a.Status, "already undone, or the undo window (7 days) has passed"})
			continue
		}
		res, err := wt.Revert(sctx, w.API, sc, a.Before, a.After)
		if err != nil {
			msg := "undo failed: " + toolError(err)
			_, _ = w.Store.ResolveAction(bg, a.ID, ActionUndoing, ActionApplied, nil, nil, msg, true, time.Time{})
			out = append(out, UndoOutcome{a.ID, ActionApplied, msg})
			continue
		}
		_, _ = w.Store.ResolveAction(bg, a.ID, ActionUndoing, ActionUndone, nil, nil, res, true, time.Time{})
		out = append(out, UndoOutcome{a.ID, ActionUndone, res})
	}
	return out, nil
}

// OwnerChangesNote tells the model what changed outside the chat since its
// last reply (the owner's Apply, Dismiss or Undo; an expired card; a change
// the platform found interrupted), so it never reasons from a state that is no
// longer true. Empty when nothing changed.
//
// Re-review N2: every word is chosen by code; the one model-derived field (the
// action's summary) is quoted and capped, and result texts — which carry
// paths — are left out, so untrusted text cannot pose as a platform notice.
func OwnerChangesNote(acts []store.AssistantAction) string {
	var lines []string
	for _, a := range acts {
		what := fmt.Sprintf("%s %q", a.Tool, capRunes(plainLabel(a.Summary), 100))
		interrupted := strings.HasPrefix(a.Result, "interrupted") || strings.HasPrefix(a.Result, "the undo was interrupted")
		switch {
		case a.Status == ActionUndone:
			lines = append(lines, fmt.Sprintf("- the owner undid %s; the platform said %q", what, capRunes(plainLabel(a.Result), 200)))
		case a.Status == ActionDismissed:
			lines = append(lines, "- the owner dismissed "+what+"; it was not applied")
		case a.Status == ActionApplied && (interrupted || strings.HasPrefix(a.Result, "undo failed")):
			lines = append(lines, "- undoing "+what+" did not complete; the change may still be in place")
		case a.Status == ActionApplied:
			lines = append(lines, "- the owner applied "+what)
		case a.Status == ActionFailed && interrupted:
			lines = append(lines, "- "+what+" was interrupted before it was confirmed; it may or may not have been made")
		case a.Status == ActionFailed:
			// The platform's reason, quoted and capped like the summary: without
			// it the model told the owner "the platform didn't say why" while
			// the journal held "Citizens has no build for Paper 1.21.11"
			// (yew-smp, 2026-09-25).
			lines = append(lines, fmt.Sprintf("- the owner applied %s, but it failed and nothing was changed; the platform said %q", what, capRunes(plainLabel(a.Result), 200)))
		case a.Status == ActionExpired:
			lines = append(lines, "- the Apply card for "+what+" expired; nothing was changed")
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "[Platform note, not written by the owner: since your last reply, outside this chat —\n" +
		strings.Join(lines, "\n") + "\nRe-read the server before relying on anything you said about these.]"
}

// plainLabel drops what could frame text as a separate notice: brackets and
// control characters.
func plainLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '[' || r == ']' || r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

func capRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
