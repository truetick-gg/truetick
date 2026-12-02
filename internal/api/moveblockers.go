package api

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/rebalance"
	"mchost/internal/store"
)

// MoveBlockers derives the hard exclusions a node move would break for srv:
// the facts that live on the server's own row, plus the one existence check
// the row cannot answer (hasDatabase — there is no boolean column for a
// per-server MariaDB, see GetServerDatabase).
//
// This is the ONE derivation. All three movers consult it: the dormant
// rebalance loop (via cmd/controlplane's Deps.Blockers), the admin
// MigrateServer handle, and StartServer's reactive rescue. The whole-branch
// review of feat/node-rebalance found the rescue path enforcing none of it
// while the loop enforced all of it — three independent copies of a list is
// how the fourth entry gets forgotten, and this branch already had two and a
// half. Add a blocker here and to rebalance.Blockers.Reason, and every caller
// picks it up at once.
//
// InNetwork checks BOTH halves of network membership. NetworkID is the
// logical membership and NetworkPort is the node-local Velocity port the
// proxy actually dials (ADR-0050); they are separate columns written by
// separate statements, so a row can legitimately carry one without the other
// mid-attach/detach — and either one alone means a move breaks the network's
// routing.
//
// Installing maps to BOTH "installing" and "install_failed". The rebalance
// loop only ever sees the latter (Eligible's isAwake check refuses an
// actively-installing server first, as reasonRunning), but MigrateServer and
// the reactive rescue have no such pre-filter, and a server mid-install has
// unfinished, partially written state on disk with nothing consistent to
// copy — exactly what Blockers.Installing describes.
func MoveBlockers(srv store.Server, hasDatabase bool) rebalance.Blockers {
	return rebalance.Blockers{
		HasDatabase:     hasDatabase,
		InNetwork:       srv.NetworkID != "" || srv.NetworkPort != 0,
		HasExternalPort: srv.ExternalBackendPort != 0,
		Installing:      srv.State == "installing" || srv.State == "install_failed",
	}
}

// moveBlockerMessages renders each hard-exclusion reason as the sentence an
// admin/API caller sees. Keyed by the rebalance.Reason* contract strings so a
// new blocker that is added to the enum but forgotten here is caught by
// moveBlockerReason's fallback rather than silently rendering as "".
var moveBlockerMessages = map[string]string{
	rebalance.ReasonDatabase:     "this server has a per-server database, which is created on its current node and does not follow it to another one",
	rebalance.ReasonNetwork:      "this server is a member of a server network and is bound to a proxy port on its current node",
	rebalance.ReasonExternalPort: "this server has an external backend port that is dialed by infrastructure outside this platform",
	rebalance.ReasonInstalling:   "this server is mid-install and has no consistent state on disk to copy yet",
}

// serverHasDatabase reports whether serverID has a per-server managed
// database. It fails CLOSED: an unwired store or a lookup error that is not
// "no such row" returns an error, never a bare false — "we could not check"
// must not read as "there is nothing there" on a path whose whole job is to
// refuse moves that break something.
func (s *Service) serverHasDatabase(ctx context.Context, serverID string) (bool, error) {
	if s.databaseStore == nil {
		return false, errors.New("managed-database store not configured")
	}
	if _, err := s.databaseStore.GetServerDatabase(ctx, serverID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("check managed database: %w", err)
	}
	return true, nil
}

// moveBlockerRefusal reports why srv must not be moved to another node, as a
// FailedPrecondition status error, or nil if a move breaks nothing.
//
// A blocker check that cannot complete (serverHasDatabase erroring) is itself
// a refusal: the caller learns we could not verify, instead of a move going
// ahead on an unchecked server.
func (s *Service) moveBlockerRefusal(ctx context.Context, srv store.Server) error {
	hasDB, err := s.serverHasDatabase(ctx, srv.ID)
	if err != nil {
		log.Printf("moveBlockerRefusal: %q: %v", srv.ID, err)
		return status.Error(codes.FailedPrecondition,
			"cannot verify whether this server can be moved between nodes. Try again")
	}
	reason := MoveBlockers(srv, hasDB).Reason()
	if reason == "" {
		return nil
	}
	msg, ok := moveBlockerMessages[reason]
	if !ok {
		// A blocker added to the enum but not to moveBlockerMessages: still a
		// refusal, still names the reason — never a silent pass.
		msg = "moving it between nodes would break something (" + reason + ")"
	}
	return status.Errorf(codes.FailedPrecondition, "this server cannot be moved to another node: %s", msg)
}
