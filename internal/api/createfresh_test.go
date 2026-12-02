package api

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func newCreateFreshSvc() (*Service, *fakeCache, *fakeRouter) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	return svc, fc, fr
}

// CreateServer is the one caller of the fresh path: a brand-new server must be
// provisioned through router.ProvisionFresh, which moves anything already under
// its id on the node aside instead of booting the server on it (orphaned data
// dirs, prod audit 2026-09-23).
func TestCreateServerProvisionsOnTheFreshPath(t *testing.T) {
	svc, _, fr := newCreateFreshSvc()
	got, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, AccountId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if fr.provisionedFresh != "s1" {
		t.Fatalf("CreateServer did not take the fresh path (fresh=%q, any=%q): a new server must never take a leftover data dir as its own", fr.provisionedFresh, fr.provisioned)
	}
	if got.Addr != "127.0.0.1:25600" {
		t.Fatalf("addr = %q, want the one the fresh provision returned", got.Addr)
	}
}

// Server ids become the first DNS label of <id>.<domain> and a directory on the
// node. Rename has required a DNS label since ADR-0083; create checked only
// files.ValidateServerID and lower case, so a raw REST create could use an id
// with dots — `firsmp.pre-move-20260724`, the shape of an ops copy's
// directory — and adopt that copy. Refused before anything is persisted or
// provisioned.
func TestCreateServerRefusesIDsThatAreNotDNSLabels(t *testing.T) {
	for _, id := range []string{
		"firsmp.pre-move-20260724",
		"a.b",
		"my_server",
		"-lead",
		"trail-",
		"with space",
		strings.Repeat("a", 64),
		"Cedarffa",
	} {
		t.Run(id, func(t *testing.T) {
			svc, fc, fr := newCreateFreshSvc()
			_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: id, Hostname: "h", Container: "c", RamMb: 4096, AccountId: "a"})
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("id %q: code = %v (%v), want InvalidArgument", id, status.Code(err), err)
			}
			if _, ok := fc.m[id]; ok {
				t.Fatalf("id %q was persisted", id)
			}
			if fr.provisioned != "" || fr.provisionedFresh != "" {
				t.Fatalf("id %q was provisioned (fresh=%q, any=%q)", id, fr.provisionedFresh, fr.provisioned)
			}
		})
	}
}

// The refusal says what rename's says, word for word: the panel shows both, and
// a name rule that reads differently in two places reads as two rules.
func TestCreateServerLabelRefusalUsesTheRenameWording(t *testing.T) {
	svc, _, _ := newCreateFreshSvc()
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: "firsmp.pre-move-20260724", Hostname: "h", Container: "c", RamMb: 4096, AccountId: "a"})
	const want = "Use 1–63 lower-case letters, digits and hyphens, not starting or ending with a hyphen."
	if got := status.Convert(err).Message(); got != want {
		t.Fatalf("message = %q, want rename's %q", got, want)
	}
}

// The longest valid label still creates: 63 characters is the DNS limit, not
// one under it.
func TestCreateServerAcceptsA63CharacterLabel(t *testing.T) {
	svc, fc, _ := newCreateFreshSvc()
	id := strings.Repeat("a", 63)
	if _, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: id, Hostname: "h", Container: "c", RamMb: 4096, AccountId: "a"}); err != nil {
		t.Fatalf("63-char id: %v", err)
	}
	if _, ok := fc.m[id]; !ok {
		t.Fatal("63-char id was not persisted")
	}
}
