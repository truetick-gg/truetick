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

// A modpack whose install FAILED will not finish on its own: "add it once the
// pack is installed" would leave the owner waiting for nothing. The refusal
// says the install failed and that retrying it comes first — the panel shows
// a Retry install button on the server's page in exactly this state.
func TestModpackInstallFailedRefusalSaysToRetry(t *testing.T) {
	cat := &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}
	srv := store.Server{ID: "mp", AccountID: "a", Type: "FABRIC", Version: "1.21.1", State: "install_failed", ModpackPlatform: "MODRINTH"}
	svc := depSvc(t, cat, srv, &modsFolderRouter{})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "mp", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	for _, want := range []string{"modpack install failed", "Retry install", "Main"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q should contain %q", msg, want)
		}
	}
	for _, wrong := range []string{"isn't installed yet", "once it is"} {
		if strings.Contains(msg, wrong) {
			t.Errorf("refusal %q promises the install will finish (%q); a failed one won't", msg, wrong)
		}
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "mp"); len(mods) != 0 {
		t.Fatalf("nothing may be written, got %+v", mods)
	}
}

// noBuildCatalog answers the compatibility gate with ErrIncompatible and
// scripts the build history the refusal quotes (depCatalog.history).
type noBuildCatalog struct{ depCatalog }

func (f *noBuildCatalog) ProjectInstallable(context.Context, string, string, string, string) error {
	return catalog.ErrIncompatible
}

// The two noBuildRefusal sentences no other test reads: a history of
// pre-releases only, and one whose newest stable build is also its newest
// build — "(pre-releases reach …)" would then repeat the same version as if
// it were news.
func TestNoBuildRefusalSentences(t *testing.T) {
	for _, tc := range []struct {
		name string
		h    catalog.BuildHistory
		want string
	}{
		{
			"pre-releases only",
			catalog.BuildHistory{Builds: 2, NewestAny: "1.21.4"},
			"Dynmap exists but has no build for Paper 1.21.11. It has only pre-release Paper builds, the newest for Minecraft 1.21.4; installing it would stop this server from starting",
		},
		{
			"newest stable is the newest build",
			catalog.BuildHistory{Builds: 2, NewestStable: "1.21.8", NewestAny: "1.21.8"},
			"Dynmap exists but has no build for Paper 1.21.11. Its newest stable Paper build is for Minecraft 1.21.8; installing it would stop this server from starting",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat := &noBuildCatalog{depCatalog{history: map[string]catalog.BuildHistory{"fRQREgAc": tc.h}}}
			svc := compatSvc(t, cat, store.Server{ID: "pp", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pp", Source: "modrinth", ProjectId: "fRQREgAc", Name: "Dynmap"})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
			}
			if got := status.Convert(err).Message(); got != tc.want {
				t.Errorf("refusal\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}
