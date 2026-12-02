package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

var pixelmonBuilds = []catalog.ModVersion{
	{ID: "tY57GRtu", Number: "9.4.1", Type: "beta", Published: time.Unix(1790000000, 0)},
	{ID: "LqFrsWa8", Number: "9.3.16", Type: "release"},
}

func versionsSvc(t *testing.T, cat *compatCatalog) *Service {
	t.Helper()
	return compatSvc(t, cat, store.Server{ID: "pn", AccountID: "a", Type: "NEOFORGE", Version: "1.21.1", State: "hibernated"})
}

func TestListModVersionsMapsTheCatalogAnswer(t *testing.T) {
	cat := &compatCatalog{}
	cat.versions = pixelmonBuilds
	resp, err := versionsSvc(t, cat).ListModVersions(ownerCtx("a"), &pb.ListModVersionsRequest{Id: "pn", Source: "modrinth", ProjectId: "59ZceYlU"})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Versions) != 2 {
		t.Fatalf("versions = %+v", resp.Versions)
	}
	v := resp.Versions[0]
	if v.Id != "tY57GRtu" || v.Number != "9.4.1" || v.VersionType != "beta" || v.PublishedUnix != 1790000000 {
		t.Errorf("first = %+v", v)
	}
	// A zero time is "unknown", not the epoch.
	if resp.Versions[1].PublishedUnix != 0 {
		t.Errorf("unknown date must travel as 0, got %d", resp.Versions[1].PublishedUnix)
	}
}

// Another account's server id answers exactly like a missing one.
func TestListModVersionsIsScopedToTheAccount(t *testing.T) {
	cat := &compatCatalog{}
	cat.versions = pixelmonBuilds
	_, err := versionsSvc(t, cat).ListModVersions(ownerCtx("b"), &pb.ListModVersionsRequest{Id: "pn", Source: "modrinth", ProjectId: "59ZceYlU"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for a foreign server, got %v", err)
	}
}

func TestListModVersionsValidatesInput(t *testing.T) {
	svc := versionsSvc(t, &compatCatalog{})
	cases := []struct {
		req  *pb.ListModVersionsRequest
		code codes.Code
	}{
		{&pb.ListModVersionsRequest{Id: "pn", Source: "hangar", ProjectId: "x"}, codes.InvalidArgument},
		{&pb.ListModVersionsRequest{Id: "pn", Source: "modrinth", ProjectId: "a/../b"}, codes.InvalidArgument},
		{&pb.ListModVersionsRequest{Id: "pn", Source: "curseforge", ProjectId: "389487"}, codes.FailedPrecondition}, // CF off in this fake
	}
	for _, c := range cases {
		if _, err := svc.ListModVersions(ownerCtx("a"), c.req); status.Code(err) != c.code {
			t.Errorf("%+v: got %v, want %v", c.req, status.Code(err), c.code)
		}
	}
}

func TestListModVersionsNeedsAnExactVersion(t *testing.T) {
	svc := compatSvc(t, &compatCatalog{}, store.Server{ID: "l", AccountID: "a", Type: "FABRIC", Version: "LATEST", State: "hibernated"})
	_, err := svc.ListModVersions(ownerCtx("a"), &pb.ListModVersionsRequest{Id: "l", Source: "modrinth", ProjectId: "sodium"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
}

// A partial upstream list reaches the panel as partial.
func TestListModVersionsCarriesPartial(t *testing.T) {
	cat := &partialCatalog{}
	resp, err := compatSvc(t, cat, store.Server{ID: "pn", AccountID: "a", Type: "NEOFORGE", Version: "1.21.1", State: "hibernated"}).
		ListModVersions(ownerCtx("a"), &pb.ListModVersionsRequest{Id: "pn", Source: "modrinth", ProjectId: "x"})
	if err != nil || !resp.Partial || len(resp.Versions) != 1 {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
}

type partialCatalog struct{ fakeCatalog }

func (p *partialCatalog) ProjectVersions(context.Context, string, string, string, string) (catalog.VersionList, error) {
	return catalog.VersionList{Versions: []catalog.ModVersion{{ID: "1"}}, Partial: true}, nil
}

// A CurseForge pin that is not a file id gets its own sentence, not "no build".
func TestAddServerModCFPinNeedsFileID(t *testing.T) {
	cat := &cfPinCatalog{}
	cat.cfEnabled = true
	svc := compatSvc(t, cat, store.Server{ID: "pn", AccountID: "a", Type: "NEOFORGE", Version: "1.21.1", State: "hibernated"})
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pn", Source: "curseforge", ProjectId: "238222", VersionSpec: "jei-15.20.jar"})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "file id") {
		t.Fatalf("got %v", err)
	}
}

type cfPinCatalog struct{ fakeCatalog }

func (c *cfPinCatalog) PinFits(context.Context, string, string, string, string, string) (catalog.ModVersion, error) {
	return catalog.ModVersion{}, catalog.ErrCFFileIDRequired
}

func TestListModVersionsUpstreamFailureIsTryAgain(t *testing.T) {
	cat := &compatCatalog{}
	cat.versionsErr = errors.New("modrinth 502")
	_, err := versionsSvc(t, cat).ListModVersions(ownerCtx("a"), &pb.ListModVersionsRequest{Id: "pn", Source: "modrinth", ProjectId: "59ZceYlU"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v", err)
	}
}

// projectnova, 2026-09-24: a pin is how a customer gets the beta that fixes
// their bug. The pin is stored as given and itzg installs exactly that build.
func TestAddServerModPinsAListedBuild(t *testing.T) {
	cat := &compatCatalog{}
	cat.versions = pixelmonBuilds
	svc := versionsSvc(t, cat)
	for _, spec := range []string{"tY57GRtu", "9.3.16"} { // by id, and by number
		if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pn", Source: "modrinth", ProjectId: "59ZceYlU", Name: "Pixelmon", VersionSpec: spec}); err != nil {
			t.Fatalf("pin %q rejected: %v", spec, err)
		}
		mods, _ := svc.mods.ListServerMods(context.Background(), "pn")
		if len(mods) != 1 || mods[0].VersionSpec != spec {
			t.Fatalf("after pin %q: mods = %+v", spec, mods)
		}
	}
}

// A pin by id overrides itzg's own loader/version checks, so a pin that is not
// one of this server's builds would install a jar that stops the start. Refused,
// and nothing written.
func TestAddServerModRefusesAPinThatIsNotABuildOfThisServer(t *testing.T) {
	cat := &compatCatalog{}
	cat.versions = pixelmonBuilds
	svc := versionsSvc(t, cat)
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pn", Source: "modrinth", ProjectId: "59ZceYlU", Name: "Pixelmon", VersionSpec: "KhZuM1q9"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
	// Names the pin and the server; does not claim the server would fail to
	// start — a build for a nearby version might run.
	if msg := status.Convert(err).Message(); !strings.Contains(msg, "KhZuM1q9") || !strings.Contains(msg, "NeoForge 1.21.1") || strings.Contains(msg, "stop this server") {
		t.Errorf("refusal should name the pin and the server: %q", msg)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "pn"); len(mods) != 0 {
		t.Fatalf("refused pin must not be persisted: %+v", mods)
	}
}

// Not knowing the builds is not permission to pin one.
func TestAddServerModPinFailsClosedWhenVersionsCannotBeRead(t *testing.T) {
	cat := &compatCatalog{}
	cat.versionsErr = errors.New("modrinth timeout")
	svc := versionsSvc(t, cat)
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pn", Source: "modrinth", ProjectId: "59ZceYlU", VersionSpec: "tY57GRtu"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v", err)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "pn"); len(mods) != 0 {
		t.Fatalf("mods = %+v", mods)
	}
}

// The pinned build's version number is stored with the pin and listed back, so
// the panel can say "pinned to 9.4.1" instead of a build id.
func TestAddServerModRecordsThePinsVersionLabel(t *testing.T) {
	cat := &compatCatalog{}
	cat.versions = pixelmonBuilds
	svc := versionsSvc(t, cat)
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pn", Source: "modrinth", ProjectId: "59ZceYlU", Name: "Pixelmon", VersionSpec: "tY57GRtu"}); err != nil {
		t.Fatal(err)
	}
	resp, err := svc.ListServerMods(ownerCtx("a"), &pb.ListServerModsRequest{Id: "pn"})
	if err != nil || len(resp.Mods) != 1 || resp.Mods[0].VersionLabel != "9.4.1" || resp.Mods[0].VersionSpec != "tY57GRtu" {
		t.Fatalf("mods = %+v, err = %v", resp.GetMods(), err)
	}
	// unpinning clears the label with the pin
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pn", Source: "modrinth", ProjectId: "59ZceYlU", Name: "Pixelmon"}); err != nil {
		t.Fatal(err)
	}
	resp, _ = svc.ListServerMods(ownerCtx("a"), &pb.ListServerModsRequest{Id: "pn"})
	if resp.Mods[0].VersionLabel != "" {
		t.Fatalf("label after unpin = %q", resp.Mods[0].VersionLabel)
	}
}
