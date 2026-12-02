package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// ErrNameTaken is returned by RenameServer when the target name is another
// server's primary name or hold — a hold even once expired, until the sweep
// releases it (ADR-0083).
var ErrNameTaken = errors.New("server name is taken")

// RenameParams describes one rename (ADR-0083). The new hostname is built by
// the caller (the store does not know the domain); the new alias list is NOT —
// RenameServer builds it inside its transaction from the row it locked
// (RenamedAliases), so a caller's snapshot can never write back an alias the
// hold sweep released in the meantime (final review C1).
type RenameParams struct {
	OldID, NewID string
	NewHostname  string
	HoldUntil    time.Time
	Now          time.Time
}

// RenamedAliases is the alias rule of a rename: every alias stays, the new
// primary is dropped if it was one (a return into an own hold), and the old
// primary is added — the held name. RenameServer applies it to the row it
// locked; it is exported for the test fakes that stand in for the store.
func RenamedAliases(srv Server, newHostname string) []string {
	out := make([]string, 0, len(srv.HostnameAliases)+1)
	for _, a := range srv.HostnameAliases {
		if !strings.EqualFold(a, newHostname) {
			out = append(out, a)
		}
	}
	if srv.Hostname != "" && !slices.Contains(out, srv.Hostname) {
		out = append(out, srv.Hostname)
	}
	return out
}

// SplitAliasesByLabel separates the aliases whose FIRST label is name — a
// released former primary and any legacy per-node alias built from it — from
// the rest. The hold sweep deletes the DNS records of drop; ReleaseNameHold
// writes keep.
func SplitAliasesByLabel(aliases []string, name string) (keep, drop []string) {
	for _, a := range aliases {
		first, _, _ := strings.Cut(a, ".")
		if strings.EqualFold(first, name) {
			drop = append(drop, a)
		} else {
			keep = append(keep, a)
		}
	}
	return keep, drop
}

// RenameServer re-keys a server from OldID to NewID in ONE transaction — the
// commit point of a rename (spec §5). Everything a reader can see flips
// together: the row (and its FK children, via ON UPDATE CASCADE), the history
// columns, today's billing keys, and the namespace (primary renamed, old name
// held until HoldUntil).
//
// The server row is locked FIRST and the new alias list is built from it
// (final review C1): ReleaseNameHold takes the same lock first, so a hold
// release and a rename of its holder serialize, and whichever commits second
// sees what the first wrote.
//
// The target name may be free or this server's OWN hold, live or expired
// (returning to an old name). Another server's hold is ErrNameTaken even once
// expired: only the sweep frees it, after it has stripped the holder's aliases
// and DNS (spec §4). A concurrent CreateServer that inserted the name after our
// check surfaces as ErrNameTaken too — via servers_pkey on the row UPDATE, and a
// concurrent rename-away's hold via server_names_pkey on the primary rename.
//
// If OldID no longer exists (raced with another rename or a delete), this
// returns pgx.ErrNoRows directly — no dedicated sentinel for that case.
func (s *Store) RenameServer(ctx context.Context, p RenameParams) (Server, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Server{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	locked, err := q.GetServerForUpdate(ctx, p.OldID)
	if err != nil {
		return Server{}, err
	}
	aliases := RenamedAliases(toServer(locked), p.NewHostname)

	cur, err := q.GetServerNameForUpdate(ctx, p.NewID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return Server{}, err
	case cur.Kind == "hold" && cur.ServerID == p.OldID:
		if err := q.DeleteServerName(ctx, p.NewID); err != nil {
			return Server{}, err
		}
	default:
		return Server{}, ErrNameTaken
	}

	// History a deleted server left under the new name moves aside first, so it
	// neither collides (server_tick_minutes PK) nor becomes this server's past.
	archived := p.NewID + "~gone-" + p.Now.UTC().Format("20060102T150405")
	if err := rekeyHistory(ctx, q, p.NewID, archived, p.Now); err != nil {
		return Server{}, err
	}

	r, err := q.RenameServerRow(ctx, sqlc.RenameServerRowParams{
		OldID:           p.OldID,
		NewID:           p.NewID,
		Hostname:        p.NewHostname,
		Container:       "mc_" + p.NewID,
		HostnameAliases: aliasesOrEmpty(aliases),
		RenamedAt:       pgtype.Timestamptz{Time: p.Now, Valid: true},
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Server{}, ErrNameTaken
		}
		return Server{}, err
	}
	rows, err := q.RenamePrimaryName(ctx, sqlc.RenamePrimaryNameParams{NewName: p.NewID, ServerID: p.NewID})
	if err != nil {
		if isUniqueViolation(err) {
			return Server{}, ErrNameTaken
		}
		return Server{}, err
	}
	if rows == 0 {
		// Rollout window: this server has no primary row yet (created before
		// migration 0079's backfill reached it). Insert one rather than leave
		// the server nameless.
		if err := q.InsertPrimaryName(ctx, p.NewID); err != nil {
			if isUniqueViolation(err) {
				return Server{}, ErrNameTaken
			}
			return Server{}, err
		}
	}
	if err := q.InsertHoldName(ctx, sqlc.InsertHoldNameParams{
		Name: p.OldID, ServerID: p.NewID,
		ExpiresAt: pgtype.Timestamptz{Time: p.HoldUntil, Valid: true},
	}); err != nil {
		return Server{}, err
	}
	if err := rekeyHistory(ctx, q, p.OldID, p.NewID, p.Now); err != nil {
		return Server{}, err
	}
	if err := q.ClearBackupPaths(ctx, p.NewID); err != nil {
		return Server{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// rekeyHistory moves every non-FK reference from one id to another, plus the
// two billing keys of the rename's UTC day. Past days' keys stay: nothing
// re-checks them, and financial history is not rewritten without need.
func rekeyHistory(ctx context.Context, q *sqlc.Queries, from, to string, now time.Time) error {
	if err := q.RekeyServerAudit(ctx, sqlc.RekeyServerAuditParams{FromID: from, ToID: to}); err != nil {
		return err
	}
	if err := q.RekeyServerEvents(ctx, sqlc.RekeyServerEventsParams{FromID: from, ToID: to}); err != nil {
		return err
	}
	if err := q.RekeyServerDiagnostics(ctx, sqlc.RekeyServerDiagnosticsParams{FromID: from, ToID: to}); err != nil {
		return err
	}
	if err := q.RekeyServerPlayerSamples(ctx, sqlc.RekeyServerPlayerSamplesParams{FromID: from, ToID: to}); err != nil {
		return err
	}
	if err := q.RekeyServerTickMinutes(ctx, sqlc.RekeyServerTickMinutesParams{FromID: from, ToID: to}); err != nil {
		return err
	}
	if err := q.RekeyAssistantThreadsServer(ctx, sqlc.RekeyAssistantThreadsServerParams{FromID: from, ToID: to}); err != nil {
		return err
	}
	if err := q.RekeyAssistantActionsServer(ctx, sqlc.RekeyAssistantActionsServerParams{FromID: from, ToID: to}); err != nil {
		return err
	}
	if err := q.RekeyNotifications(ctx, sqlc.RekeyNotificationsParams{FromID: pgtype.Text{String: from, Valid: true}, ToID: pgtype.Text{String: to, Valid: true}}); err != nil {
		return err
	}
	if err := q.RekeyGuildBrokenDedup(ctx, sqlc.RekeyGuildBrokenDedupParams{OldID: from, NewID: to}); err != nil {
		return err
	}
	if err := q.RekeyPendingInviteScopes(ctx, sqlc.RekeyPendingInviteScopesParams{FromID: from, ToID: to}); err != nil {
		return err
	}
	if err := q.RekeyLedgerServer(ctx, sqlc.RekeyLedgerServerParams{FromID: pgtype.Text{String: from, Valid: true}, ToID: pgtype.Text{String: to, Valid: true}}); err != nil {
		return err
	}
	day := now.UTC().Format("2006-01-02")
	if err := q.RekeyWebhookEvent(ctx, sqlc.RekeyWebhookEventParams{FromEvent: "flat-day:" + from + ":" + day, ToEvent: "flat-day:" + to + ":" + day}); err != nil {
		return err
	}
	for _, kind := range []string{"flat-day", "accrual-day"} {
		if err := q.RekeyLedgerNote(ctx, sqlc.RekeyLedgerNoteParams{
			FromNote: pgtype.Text{String: kind + ":" + from + ":" + day, Valid: true},
			ToNote:   pgtype.Text{String: kind + ":" + to + ":" + day, Valid: true},
		}); err != nil {
			return err
		}
	}
	return nil
}

// NameHold is a former server name still reserved for it (ADR-0083).
type NameHold struct {
	Name, ServerID string
	ExpiresAt      time.Time
}

func (s *Store) ListLiveNameHolds(ctx context.Context, serverID string) ([]NameHold, error) {
	rows, err := s.q.ListLiveHolds(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]NameHold, 0, len(rows))
	for _, r := range rows {
		out = append(out, NameHold{Name: r.Name, ServerID: r.ServerID, ExpiresAt: r.ExpiresAt.Time})
	}
	return out, nil
}

func (s *Store) ListExpiredNameHolds(ctx context.Context) ([]NameHold, error) {
	rows, err := s.q.ListExpiredHolds(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]NameHold, 0, len(rows))
	for _, r := range rows {
		out = append(out, NameHold{Name: r.Name, ServerID: r.ServerID, ExpiresAt: r.ExpiresAt.Time})
	}
	return out, nil
}

// ReleaseNameHold frees an expired hold (ADR-0083, spec §7) — the only way a
// hold row is ever deleted (a server delete cascades its holds away with it).
// In ONE transaction it locks serverID's row, re-checks that name is still an
// EXPIRED hold of serverID, drops every alias whose first label is name, and
// deletes the hold row. The server then stops answering to the name in the
// same commit that makes the name free: one name can never answer for a
// server without being reserved for it (final review C1 — before, the alias
// drop and the row delete were two writes a rename could land between).
//
// released=false (nil error) means the hold was not released and nothing
// changed: serverID is gone (renamed or deleted since the caller listed the
// hold — a rename re-keys the hold by cascade, and the next sweep finds it
// under the new id), or name is no longer an expired hold of serverID (a
// return-to-own-hold rename made it the primary). srv is the row after the
// release, for the caller to re-index; it carries no CustomDomains.
func (s *Store) ReleaseNameHold(ctx context.Context, name, serverID string) (released bool, srv Server, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, Server{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	row, err := q.GetServerForUpdate(ctx, serverID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, Server{}, nil
	}
	if err != nil {
		return false, Server{}, err
	}
	if _, err := q.LockExpiredHoldOf(ctx, sqlc.LockExpiredHoldOfParams{Name: name, ServerID: serverID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, Server{}, nil
		}
		return false, Server{}, err
	}
	keep, drop := SplitAliasesByLabel(row.HostnameAliases, name)
	if len(drop) > 0 {
		if row, err = q.UpdateServerHostname(ctx, sqlc.UpdateServerHostnameParams{ID: serverID, Hostname: row.Hostname, HostnameAliases: aliasesOrEmpty(keep)}); err != nil {
			return false, Server{}, err
		}
	}
	if err := q.DeleteServerName(ctx, name); err != nil {
		return false, Server{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, Server{}, err
	}
	return true, toServer(row), nil
}

func (s *Store) BackfillPrimaryNames(ctx context.Context) (int64, error) {
	return s.q.BackfillPrimaryNames(ctx)
}

// IsFormerPrimaryHostname reports whether host has the shape of a former
// primary hostname of srv: "<label>.<parent>", where parent is srv.Hostname's
// parent domain and label is a single DNS label other than srv.ID. Legacy
// per-node aliases carry a dotted label ("x.eu2" under the apex) and custom
// domains live in server_domains, so neither can match (ADR-0083, spec §7).
//
// It is a SHAPE test and cannot tell "this server's former name" from
// "another server's live primary under the same apex": both are
// "<label>.truetick.gg". Accepted (Task 8 review, spec-accepted trade-off —
// the shape is what survives the sweep without a database read). The one
// visible consequence: a voice_host an owner pointed at ANOTHER server's
// hostname (with this server's port) is rewritten to this server's hostname
// on its next start (provision/voicechat.go).
func IsFormerPrimaryHostname(srv Server, host string) bool {
	dot := strings.IndexByte(srv.Hostname, '.')
	if dot < 0 {
		return false // bare id: no domain configured, nothing to hold
	}
	parent := strings.ToLower(srv.Hostname[dot:])
	// host may come from an owner-typed field (e.g. simple-voice-chat's
	// voice_host): trim one trailing "." so the FQDN form of the same name
	// still matches the shape check below.
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if !strings.HasSuffix(h, parent) {
		return false
	}
	label := strings.TrimSuffix(h, parent)
	return label != "" && !strings.Contains(label, ".") && label != strings.ToLower(srv.ID)
}

// HeldHostnames returns srv's aliases that are former primaries — the names a
// rename left holding for this server.
func HeldHostnames(srv Server) []string {
	var out []string
	for _, a := range srv.HostnameAliases {
		if a != "" && IsFormerPrimaryHostname(srv, a) {
			out = append(out, a)
		}
	}
	return out
}

// LookupName reports who holds name: kind "" = free.
func (s *Store) LookupName(ctx context.Context, name string) (string, string, time.Time, error) {
	r, err := s.q.GetServerName(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", time.Time{}, nil
	}
	if err != nil {
		return "", "", time.Time{}, err
	}
	return r.ServerID, r.Kind, r.ExpiresAt.Time, nil
}

// ErrRenameIntentConflict is returned by InsertRenameIntent when either name
// already belongs to ANOTHER rename's intent: old_id renaming to a different
// name, or a different server renaming to new_id.
var ErrRenameIntentConflict = errors.New("another rename intent holds one of these names")

// RenameIntent is one rename that has started and is not settled yet
// (ADR-0083, Task 16b): written before the node step, deleted on a definitive
// outcome. What survives a restart is exactly the set of renames whose node
// and database may disagree.
// NodeID and AccountID say where and whose: the settler compares them with the
// server rows before it acts, so an intent the database has moved past is
// dropped instead of acted on.
type RenameIntent struct {
	OldID, NewID, NodeID, AccountID string
	StartedAt                       time.Time
}

// InsertRenameIntent records that accountID's oldID -> newID is about to touch
// nodeID. The SAME pair written again is success (it takes the new node,
// account and start time); any other overlap is ErrRenameIntentConflict.
func (s *Store) InsertRenameIntent(ctx context.Context, oldID, newID, nodeID, accountID string) error {
	n, err := s.q.InsertRenameIntent(ctx, sqlc.InsertRenameIntentParams{OldID: oldID, NewID: newID, NodeID: nodeID, AccountID: accountID})
	if err != nil {
		if isUniqueViolation(err) {
			return ErrRenameIntentConflict
		}
		return err
	}
	if n == 0 {
		return ErrRenameIntentConflict
	}
	return nil
}

// DeleteRenameIntent removes the intent of the pair oldID -> newID; an absent
// one is not an error. It names the pair, not just oldID: a delete retried
// after a lost acknowledgement must not remove a newer rename's intent.
func (s *Store) DeleteRenameIntent(ctx context.Context, oldID, newID string) error {
	return s.q.DeleteRenameIntent(ctx, sqlc.DeleteRenameIntentParams{OldID: oldID, NewID: newID})
}

// ListRenameIntents returns every unsettled rename, oldest first.
func (s *Store) ListRenameIntents(ctx context.Context) ([]RenameIntent, error) {
	rows, err := s.q.ListRenameIntents(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]RenameIntent, 0, len(rows))
	for _, r := range rows {
		out = append(out, RenameIntent{OldID: r.OldID, NewID: r.NewID, NodeID: r.NodeID, AccountID: r.AccountID, StartedAt: r.StartedAt.Time})
	}
	return out, nil
}

// FindServer reads the servers row id and tells an absent row (false, nil)
// from a failed read (err). registry.Cache.GetServer folds every error into
// "absent", which is not good enough for a decision that renames files on a
// node (Task 16b fix round 1).
func (s *Store) FindServer(ctx context.Context, id string) (Server, bool, error) {
	srv, err := s.GetServer(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Server{}, false, nil
	}
	if err != nil {
		return Server{}, false, err
	}
	return srv, true, nil
}

// WaitServerRowSettled blocks until no transaction key-locks the servers row
// id — a rename's UPDATE of servers.id holds FOR UPDATE on it until its
// COMMIT or rollback — then returns. An absent row returns at once. It runs
// in its own short transaction (Begin → the FOR KEY SHARE read → Commit), so
// the lock it takes is gone when it returns; ctx bounds the wait.
//
// api.RenameServer runs it for both ids before re-reading the namespace to
// settle a commit whose call errored (ADR-0083, spec §5 "Удержание"): a
// cancelled COMMIT can still land after a plain read, and that read would
// have answered "not committed".
func (s *Store) WaitServerRowSettled(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) // no-op after Commit
	if err := s.q.WithTx(tx).WaitServerRowSettled(ctx, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
