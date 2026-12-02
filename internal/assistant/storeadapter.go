package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"mchost/internal/store"
)

// storeAdapter bridges ThreadRepo/ThreadStore to *store.Store: it translates
// []Event to/from the JSONB display column and rolls up usage into the
// calendar-month key the store keys spend by.
type storeAdapter struct{ s *store.Store }

func NewStoreAdapter(s *store.Store) ThreadRepo { return storeAdapter{s} }

func monthKey() string { return time.Now().UTC().Format("2006-01") }

func (a storeAdapter) ListMessages(ctx context.Context, id string) ([]StoredMessage, error) {
	rows, err := a.s.ListAssistantMessages(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]StoredMessage, 0, len(rows))
	for _, r := range rows {
		var d []Event
		// Fix round 1, finding 3: a bad row's decode error must not vanish —
		// the loop's dangling-tool repair reads Display, so silently treating
		// a corrupt display as "no events" disables that repair and every
		// later turn on the thread 400s with no visible cause.
		if err := json.Unmarshal(r.Display, &d); err != nil {
			return nil, fmt.Errorf("assistant: display of %s/%d: %w", r.ThreadID, r.Seq, err)
		}
		out = append(out, StoredMessage{ThreadID: r.ThreadID, Seq: r.Seq, Role: r.Role, Raw: json.RawMessage(r.Raw), Display: d,
			Usage: Usage{InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CacheWriteTokens: r.CacheWriteTokens, CacheReadTokens: r.CacheReadTokens},
			Cost:  r.CostMicros})
	}
	return out, nil
}

func (a storeAdapter) AppendMessage(ctx context.Context, m StoredMessage) error {
	d, err := json.Marshal(m.Display)
	if err != nil {
		return err
	}
	return a.s.AppendAssistantMessage(ctx, store.AssistantMessage{ThreadID: m.ThreadID, Seq: m.Seq, Role: m.Role, Raw: string(m.Raw),
		Display: d, InputTokens: m.Usage.InputTokens, OutputTokens: m.Usage.OutputTokens, CacheWriteTokens: m.Usage.CacheWriteTokens,
		CacheReadTokens: m.Usage.CacheReadTokens, CostMicros: m.Cost})
}

func (a storeAdapter) AddUsage(ctx context.Context, acc string, u Usage, cost int64, turns int32) error {
	return a.s.AddAssistantUsage(ctx, acc, monthKey(), u.InputTokens, u.OutputTokens, u.CacheWriteTokens, u.CacheReadTokens, cost, turns)
}

func (a storeAdapter) MonthCost(ctx context.Context, acc string) (int64, error) {
	return a.s.AssistantMonthCost(ctx, acc, monthKey())
}

// NewPlatformSpend reads the month's model spend of all accounts together.
func NewPlatformSpend(s *store.Store) PlatformSpend { return storeAdapter{s} }

func (a storeAdapter) PlatformMonthCost(ctx context.Context) (int64, error) {
	return a.s.AssistantPlatformMonthCost(ctx, monthKey())
}

func (a storeAdapter) LatestOpen(ctx context.Context, srv, user string) (store.AssistantThread, bool, error) {
	return a.s.LatestOpenAssistantThread(ctx, srv, user)
}

func (a storeAdapter) Create(ctx context.Context, t store.AssistantThread) error {
	return a.s.CreateAssistantThread(ctx, t)
}

func (a storeAdapter) Close(ctx context.Context, id, user string) error {
	return a.s.CloseAssistantThread(ctx, id, user)
}

func (a storeAdapter) Delete(ctx context.Context, id, user string) error {
	return a.s.DeleteAssistantThread(ctx, id, user)
}

func (a storeAdapter) MonthConsumption(ctx context.Context, acc string) (int64, error) {
	return a.s.MonthConsumption(ctx, acc)
}

func (a storeAdapter) MarkEscalated(ctx context.Context, id string) error {
	return a.s.MarkAssistantThreadEscalated(ctx, id)
}

func (a storeAdapter) SetSolved(ctx context.Context, id, user string, v bool) error {
	return a.s.SetAssistantThreadSolved(ctx, id, user, v)
}

func (a storeAdapter) Get(ctx context.Context, id string) (store.AssistantThread, bool, error) {
	return a.s.GetAssistantThread(ctx, id)
}

func (a storeAdapter) AdminList(ctx context.Context, limit int32) ([]store.AssistantThreadRow, error) {
	return a.s.AdminListAssistantThreads(ctx, limit)
}

// ActionStore (S2) over *store.Store.
type actionAdapter struct{ s *store.Store }

func NewActionStore(s *store.Store) ActionStore { return actionAdapter{s} }

func (a actionAdapter) InsertAction(ctx context.Context, x store.AssistantAction) error {
	return a.s.InsertAssistantAction(ctx, x)
}
func (a actionAdapter) ClaimAction(ctx context.Context, id, from, to string) (bool, error) {
	return a.s.ClaimAssistantAction(ctx, id, from, to)
}
func (a actionAdapter) ResolveAction(ctx context.Context, id, from, to string, before, after []byte, result string, byOwner bool, expires time.Time) (bool, error) {
	return a.s.ResolveAssistantAction(ctx, id, from, to, before, after, result, byOwner, expires)
}
func (a actionAdapter) ListTurn(ctx context.Context, turnID string) ([]store.AssistantAction, error) {
	return a.s.ListAssistantTurnActions(ctx, turnID)
}
func (a actionAdapter) ListUndoable(ctx context.Context, serverID, userID string) ([]store.AssistantAction, error) {
	return a.s.ListUndoableAssistantActions(ctx, serverID, userID)
}
func (a actionAdapter) TakeUnreported(ctx context.Context, serverID, userID string) ([]store.AssistantAction, error) {
	return a.s.TakeUnreportedAssistantActions(ctx, serverID, userID)
}
func (a actionAdapter) GetAction(ctx context.Context, id string) (store.AssistantAction, bool, error) {
	return a.s.GetAssistantAction(ctx, id)
}
func (a actionAdapter) ListActions(ctx context.Context, threadID string) ([]store.AssistantAction, error) {
	return a.s.ListAssistantActions(ctx, threadID)
}
