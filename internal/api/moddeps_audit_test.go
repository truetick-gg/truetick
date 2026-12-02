package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// cancelingMods is fakeMods whose caller goes away mid-add: the caller's
// context is cancelled when the add reaches cancelOn — failing that upsert,
// the way a pgx Exec fails on a dead context, or after a stamp — so the test
// sees what the handler records once the request is gone.
type cancelingMods struct {
	*fakeMods
	cancel      context.CancelFunc
	failUpsert  string // project id whose upsert dies with the caller
	cancelStamp string // project id whose stamp outlives the caller
}

func (f *cancelingMods) UpsertServerMod(ctx context.Context, m store.ServerMod) error {
	if m.ProjectID == f.failUpsert {
		f.cancel()
		return ctx.Err()
	}
	return f.fakeMods.UpsertServerMod(ctx, m)
}

func (f *cancelingMods) SetServerModInstallState(ctx context.Context, serverID, source, projectID, state string) (string, bool, error) {
	prev, found, err := f.fakeMods.SetServerModInstallState(ctx, serverID, source, projectID, state)
	if projectID == f.cancelStamp {
		f.cancel()
	}
	return prev, found, err
}

func cancelingSvc(t *testing.T, fm *cancelingMods) (*Service, *fakeAuditStore) {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{"fab": fabricServer("fab")}}
	cat := &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, cat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &modsFolderRouter{})
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)
	return svc, as
}

// The likeliest reason the project's own upsert fails after its dependency's
// went through is that the caller's context died between them. The dependency
// row is committed all the same, and "whatever was written still reaches the
// node and the timeline" — so its audit row cannot ride on that dead context:
// a pgx Exec fails on one instantly, recordAuditFor swallows the error, and
// the row the owner never clicked is left without the record that explains it.
func TestInterruptedAddAuditsWhatItWroteAfterTheCallerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(ownerCtx("a"))
	defer cancel()
	fm := &cancelingMods{fakeMods: newFakeMods(), cancel: cancel, failUpsert: "MAIN0001"}
	svc, as := cancelingSvc(t, fm)

	_, err := svc.AddServerMod(ctx, &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("want Internal, got %v (%v)", status.Code(err), err)
	}
	if ctx.Err() == nil {
		t.Fatal("setup: the caller's context must be dead by the time the handler audits")
	}
	if mods := fm.mods["fab"]; len(mods) != 1 || mods[0].ProjectID != "DEP00001" {
		t.Fatalf("mods = %+v, want the dependency written", mods)
	}
	if len(as.inserted) != 1 || !strings.Contains(as.inserted[0].Detail, "added as a dependency of Main") {
		t.Fatalf("audit = %+v, want the written dependency on record", as.inserted)
	}
}

// The same on the success path: every row is committed by the time the audit
// runs, so a caller that stops waiting during the stamp must not take the
// records with it — the project's own row and the dependency's alike.
func TestAddAuditsEveryRowAfterTheCallerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(ownerCtx("a"))
	defer cancel()
	fm := &cancelingMods{fakeMods: newFakeMods(), cancel: cancel, cancelStamp: "MAIN0001"}
	svc, as := cancelingSvc(t, fm)

	if _, err := svc.AddServerMod(ctx, &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("setup: the caller's context must be dead by the time the handler audits")
	}
	if len(as.inserted) != 2 {
		t.Fatalf("audit = %+v, want the project's row and its dependency's", as.inserted)
	}
	joined := as.inserted[0].Detail + "\n" + as.inserted[1].Detail
	for _, w := range []string{"modrinth MAIN0001", "DEP00001 (Title of DEP00001) — added as a dependency of Main"} {
		if !strings.Contains(joined, w) {
			t.Errorf("audit details %q should contain %q", joined, w)
		}
	}
}
