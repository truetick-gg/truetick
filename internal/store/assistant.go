package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// ErrAssistantSeqTaken: another writer already appended at this position of
// the thread. The handler serializes turns per thread; this is the backstop
// that keeps two racing writers from interleaving one history.
var ErrAssistantSeqTaken = errors.New("assistant message seq already taken")

type AssistantThread struct {
	ID, ServerID, AccountID, UserID, Provider, Model string
	CreatedAt, LastAt                                time.Time
	EscalatedAt                                      *time.Time
	ClosedAt                                         *time.Time
	Solved                                           *bool
}

type AssistantMessage struct {
	ThreadID                                                                 string
	Seq                                                                      int32
	Role                                                                     string
	Raw                                                                      string
	Display                                                                  []byte
	InputTokens, OutputTokens, CacheWriteTokens, CacheReadTokens, CostMicros int64
	CreatedAt                                                                time.Time
}

type AssistantThreadRow struct {
	AssistantThread
	CostMicros int64
	Messages   int32
}

func threadFromRow(r sqlc.AssistantThread) AssistantThread {
	t := AssistantThread{ID: r.ID, ServerID: r.ServerID, AccountID: r.AccountID, UserID: r.UserID,
		Provider: r.Provider, Model: r.Model, CreatedAt: r.CreatedAt.Time, LastAt: r.LastAt.Time}
	if r.EscalatedAt.Valid {
		v := r.EscalatedAt.Time
		t.EscalatedAt = &v
	}
	if r.ClosedAt.Valid {
		v := r.ClosedAt.Time
		t.ClosedAt = &v
	}
	if r.Solved.Valid {
		v := r.Solved.Bool
		t.Solved = &v
	}
	return t
}

func (s *Store) CreateAssistantThread(ctx context.Context, t AssistantThread) error {
	return s.q.CreateAssistantThread(ctx, sqlc.CreateAssistantThreadParams{ID: t.ID, ServerID: t.ServerID,
		AccountID: t.AccountID, UserID: t.UserID, Provider: t.Provider, Model: t.Model})
}

func (s *Store) LatestOpenAssistantThread(ctx context.Context, serverID, userID string) (AssistantThread, bool, error) {
	r, err := s.q.LatestOpenAssistantThread(ctx, sqlc.LatestOpenAssistantThreadParams{ServerID: serverID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return AssistantThread{}, false, nil
	}
	if err != nil {
		return AssistantThread{}, false, err
	}
	return threadFromRow(r), true, nil
}

// GetAssistantThread reads one thread by id for the admin support view; the
// caller decides who may see it.
func (s *Store) GetAssistantThread(ctx context.Context, id string) (AssistantThread, bool, error) {
	r, err := s.q.GetAssistantThread(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return AssistantThread{}, false, nil
	}
	if err != nil {
		return AssistantThread{}, false, err
	}
	return threadFromRow(r), true, nil
}

func (s *Store) CloseAssistantThread(ctx context.Context, id, userID string) error {
	return s.q.CloseAssistantThread(ctx, sqlc.CloseAssistantThreadParams{ID: id, UserID: userID})
}

func (s *Store) ListAssistantMessages(ctx context.Context, threadID string) ([]AssistantMessage, error) {
	rows, err := s.q.ListAssistantMessages(ctx, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]AssistantMessage, 0, len(rows))
	for _, r := range rows {
		out = append(out, AssistantMessage{ThreadID: r.ThreadID, Seq: r.Seq, Role: r.Role, Raw: r.Raw, Display: r.Display,
			InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CacheWriteTokens: r.CacheWriteTokens,
			CacheReadTokens: r.CacheReadTokens, CostMicros: r.CostMicros, CreatedAt: r.CreatedAt.Time})
	}
	return out, nil
}

func (s *Store) AppendAssistantMessage(ctx context.Context, m AssistantMessage) error {
	display := m.Display
	if len(display) == 0 {
		display = []byte("[]")
	}
	err := s.q.AppendAssistantMessage(ctx, sqlc.AppendAssistantMessageParams{ThreadID: m.ThreadID, Seq: m.Seq, Role: m.Role,
		Raw: m.Raw, Display: display, InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
		CacheWriteTokens: m.CacheWriteTokens, CacheReadTokens: m.CacheReadTokens, CostMicros: m.CostMicros})
	if isUniqueViolation(err) {
		return ErrAssistantSeqTaken
	}
	if err != nil {
		return err
	}
	return s.q.TouchAssistantThread(ctx, m.ThreadID)
}

func (s *Store) AddAssistantUsage(ctx context.Context, accountID, monthKey string, in, out, cw, cr, costMicros int64, turns int32) error {
	return s.q.AddAssistantUsage(ctx, sqlc.AddAssistantUsageParams{AccountID: accountID, MonthKey: monthKey,
		InputTokens: in, OutputTokens: out, CacheWriteTokens: cw, CacheReadTokens: cr, CostMicros: costMicros, Turns: turns})
}

func (s *Store) AssistantMonthCost(ctx context.Context, accountID, monthKey string) (int64, error) {
	return s.q.AssistantMonthCost(ctx, sqlc.AssistantMonthCostParams{AccountID: accountID, MonthKey: monthKey})
}

func (s *Store) AssistantPlatformMonthCost(ctx context.Context, monthKey string) (int64, error) {
	return s.q.AssistantPlatformMonthCost(ctx, monthKey)
}

func (s *Store) MarkAssistantThreadEscalated(ctx context.Context, id string) error {
	return s.q.MarkAssistantThreadEscalated(ctx, id)
}

func (s *Store) SetAssistantThreadSolved(ctx context.Context, id, userID string, solved bool) error {
	return s.q.SetAssistantThreadSolved(ctx, sqlc.SetAssistantThreadSolvedParams{ID: id, UserID: userID,
		Solved: pgtype.Bool{Bool: solved, Valid: true}})
}

func (s *Store) DeleteAssistantThreadsIdleSince(ctx context.Context, before time.Time) (int64, error) {
	return s.q.DeleteAssistantThreadsIdleSince(ctx, pgtype.Timestamptz{Time: before, Valid: true})
}

func (s *Store) DeleteAssistantThread(ctx context.Context, id, userID string) error {
	return s.q.DeleteAssistantThread(ctx, sqlc.DeleteAssistantThreadParams{ID: id, UserID: userID})
}

// MonthConsumption is this calendar month's accrual + flat charges (UTC), the
// base the assistant's budget is a share of. Unlike MonthSpend, flat counts.
func (s *Store) MonthConsumption(ctx context.Context, accountID string) (int64, error) {
	return s.q.MonthConsumption(ctx, accountID)
}

func (s *Store) AdminListAssistantThreads(ctx context.Context, limit int32) ([]AssistantThreadRow, error) {
	rows, err := s.q.AdminListAssistantThreads(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]AssistantThreadRow, 0, len(rows))
	for _, r := range rows {
		t := threadFromRow(sqlc.AssistantThread{ID: r.ID, ServerID: r.ServerID, AccountID: r.AccountID, UserID: r.UserID,
			Provider: r.Provider, Model: r.Model, CreatedAt: r.CreatedAt, LastAt: r.LastAt, ClosedAt: r.ClosedAt,
			EscalatedAt: r.EscalatedAt, Solved: r.Solved})
		out = append(out, AssistantThreadRow{AssistantThread: t, CostMicros: r.CostMicros, Messages: r.Messages})
	}
	return out, nil
}

// AssistantAction is one write the assistant made or proposed (S2, migration
// 0083): the undo journal and the owner-approval queue in one table.
type AssistantAction struct {
	ID, ThreadID, TurnID, ServerID, AccountID, UserID, Tool, Status string
	Request, Before, After                                          []byte
	Summary, Diff, Reason, Result                                   string
	CreatedAt, ExpiresAt                                            time.Time
	ResolvedAt                                                      *time.Time
}

func actionFromRow(r sqlc.AssistantAction) AssistantAction {
	a := AssistantAction{ID: r.ID, ThreadID: r.ThreadID, TurnID: r.TurnID, ServerID: r.ServerID, AccountID: r.AccountID,
		UserID: r.UserID, Tool: r.Tool, Status: r.Status, Request: r.Request, Before: r.Before, After: r.After,
		Summary: r.Summary, Diff: r.Diff, Reason: r.Reason, Result: r.Result, CreatedAt: r.CreatedAt.Time, ExpiresAt: r.ExpiresAt.Time}
	if r.ResolvedAt.Valid {
		v := r.ResolvedAt.Time
		a.ResolvedAt = &v
	}
	return a
}

func (s *Store) InsertAssistantAction(ctx context.Context, a AssistantAction) error {
	return s.q.InsertAssistantAction(ctx, sqlc.InsertAssistantActionParams{ID: a.ID, ThreadID: a.ThreadID, TurnID: a.TurnID,
		ServerID: a.ServerID, AccountID: a.AccountID, UserID: a.UserID, Tool: a.Tool, Status: a.Status, Request: a.Request,
		Before: a.Before, Summary: a.Summary, Diff: a.Diff, Reason: a.Reason,
		ExpiresAt: pgtype.Timestamptz{Time: a.ExpiresAt, Valid: true}})
}

// ClaimAssistantAction moves an unexpired action from one status to another and
// reports whether this caller won it — the guard against a double Apply/Undo.
func (s *Store) ClaimAssistantAction(ctx context.Context, id, from, to string) (bool, error) {
	n, err := s.q.ClaimAssistantAction(ctx, sqlc.ClaimAssistantActionParams{ID: id, FromStatus: from, Status: to})
	return n == 1, err
}

// ResolveAssistantAction records the outcome of a claimed action. before/after
// nil keep what the row already has.
// byOwner marks the change as made outside the chat, so the model hears of it
// at the start of its next turn.
// expires zero keeps the row's deadline.
func (s *Store) ResolveAssistantAction(ctx context.Context, id, from, to string, before, after []byte, result string, byOwner bool, expires time.Time) (bool, error) {
	p := sqlc.ResolveAssistantActionParams{ID: id, FromStatus: from, Status: to, Before: before, After: after, Result: result, ByOwner: byOwner}
	if !expires.IsZero() {
		p.ExpiresAt = pgtype.Timestamptz{Time: expires, Valid: true}
	}
	n, err := s.q.ResolveAssistantAction(ctx, p)
	return n == 1, err
}

func (s *Store) ListAssistantTurnActions(ctx context.Context, turnID string) ([]AssistantAction, error) {
	rows, err := s.q.ListAssistantTurnActions(ctx, turnID)
	if err != nil {
		return nil, err
	}
	out := make([]AssistantAction, 0, len(rows))
	for _, r := range rows {
		out = append(out, actionFromRow(r))
	}
	return out, nil
}

func (s *Store) ListUndoableAssistantActions(ctx context.Context, serverID, userID string) ([]AssistantAction, error) {
	rows, err := s.q.ListUndoableAssistantActions(ctx, sqlc.ListUndoableAssistantActionsParams{ServerID: serverID, UserID: userID})
	if err != nil {
		return nil, err
	}
	out := make([]AssistantAction, 0, len(rows))
	for _, r := range rows {
		out = append(out, actionFromRow(r))
	}
	return out, nil
}

// SettleStuckAssistantActions ends applying/undoing rows nothing is running.
func (s *Store) SettleStuckAssistantActions(ctx context.Context) (int64, error) {
	return s.q.SettleStuckAssistantActions(ctx)
}

// TakeUnreportedAssistantActions returns what the model has not heard about
// yet and marks it heard.
func (s *Store) TakeUnreportedAssistantActions(ctx context.Context, serverID, userID string) ([]AssistantAction, error) {
	rows, err := s.q.TakeUnreportedAssistantActions(ctx, sqlc.TakeUnreportedAssistantActionsParams{ServerID: serverID, UserID: userID})
	if err != nil {
		return nil, err
	}
	out := make([]AssistantAction, 0, len(rows))
	for _, r := range rows {
		out = append(out, actionFromRow(r))
	}
	return out, nil
}

func (s *Store) GetAssistantAction(ctx context.Context, id string) (AssistantAction, bool, error) {
	r, err := s.q.GetAssistantAction(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return AssistantAction{}, false, nil
	}
	if err != nil {
		return AssistantAction{}, false, err
	}
	return actionFromRow(r), true, nil
}

func (s *Store) ListAssistantActions(ctx context.Context, threadID string) ([]AssistantAction, error) {
	rows, err := s.q.ListAssistantActions(ctx, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]AssistantAction, 0, len(rows))
	for _, r := range rows {
		out = append(out, actionFromRow(r))
	}
	return out, nil
}

// ExpireAssistantActions marks pending approvals past their deadline expired.
func (s *Store) ExpireAssistantActions(ctx context.Context) (int64, error) {
	return s.q.ExpireAssistantActions(ctx)
}
