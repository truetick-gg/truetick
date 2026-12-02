package api

import (
	"context"
	"errors"
	"os"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// A server deleted, or renamed away, after ownServer found it and before the
// properties write reached the store: the UPDATE matches no row, and the store
// answers pgx.ErrNoRows. That is NotFound — what the same call answers a
// moment later — not "internal error" (2026-09-23 review of B08's fix, M7).
// DeleteServer and RenameServer hold the lifecycle lock; these three writers
// stopped taking it, so the window is real. CreateServer and the world-import
// activation still write under that lock, where a delete cannot land.

// rowGoneBeforeWrite makes fc's next properties write find the row gone.
func rowGoneBeforeWrite(fc *fakeCache) {
	fc.beforePropsWrite = func(id string) { delete(fc.m, id) }
}

func TestSetPropertiesOnARowGoneBeforeTheWriteIsNotFound(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	rowGoneBeforeWrite(fc)
	s := playersSvc(fc, &fakeRouter{})

	_, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"difficulty": "hard"},
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("err = %v, want NotFound — the server was deleted between the ownership check and the write", err)
	}
}

func TestSetWhitelistEnforcedOnARowGoneBeforeTheWriteIsNotFound(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	rowGoneBeforeWrite(fc)
	fr := &playersRouter{}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("RCON %q sent for a server whose row is gone", cmd)
		return "", nil
	}
	s := playersSvc(fc, fr)

	_, err := s.SetWhitelistEnforced(ownerCtx("acct"), &pb.SetWhitelistEnforcedRequest{Id: "s1", Enforced: true})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("err = %v, want NotFound — the server was deleted between the ownership check and the write", err)
	}
}

// Only the missing row is NotFound: any other failure of the write stays an
// internal error, for all three writers.
func TestPropertiesWriteFailureOtherThanAMissingRowIsInternal(t *testing.T) {
	calls := map[string]func(s *Service) error{
		"SetServerProperties": func(s *Service) error {
			_, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{Id: "s1", Properties: map[string]string{"difficulty": "hard"}})
			return err
		},
		"SetWhitelistEnforced": func(s *Service) error {
			_, err := s.SetWhitelistEnforced(ownerCtx("acct"), &pb.SetWhitelistEnforcedRequest{Id: "s1", Enforced: true})
			return err
		},
		"SetActiveWorld": func(s *Service) error {
			_, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "smp"})
			return err
		},
	}
	for name, call := range calls {
		fc := newFakeCache()
		fc.put("s1", "acct", "hibernated")
		fc.setPropsErr = errors.New("connection reset by peer")
		fr := &worldsRouter{}
		fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
			if path == "smp/level.dat" {
				return []byte("NBT"), false, nil
			}
			return nil, false, os.ErrNotExist
		}
		if err := call(worldsSvc(fc, fr)); status.Code(err) != codes.Internal {
			t.Errorf("%s: err = %v, want Internal — only a missing row is NotFound", name, err)
		}
	}
}

func TestSetActiveWorldOnARowGoneBeforeTheWriteIsNotFound(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	rowGoneBeforeWrite(fc)
	fr := &worldsRouter{}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if path == "smp/level.dat" {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}
	s := worldsSvc(fc, fr)

	_, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "smp"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("err = %v, want NotFound — the server was deleted between the ownership check and the write", err)
	}
}
