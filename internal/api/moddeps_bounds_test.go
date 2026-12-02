package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
)

// walkCatalog is depCatalog that keeps every upstream question the dependency
// walk asks — ProjectInfo, ProjectBuild and BuildHistory about anything but
// the project being added (asked about outside the walk too) — in order.
type walkCatalog struct {
	depCatalog
	adding string
	asked  []string // "<call> <ref>"
}

func (c *walkCatalog) note(call, ref string) {
	if ref != c.adding {
		c.asked = append(c.asked, call+" "+ref)
	}
}

func (c *walkCatalog) ProjectInfo(ctx context.Context, platform, ref string) (catalog.ProjectInfo, error) {
	c.note("info", ref)
	return c.depCatalog.ProjectInfo(ctx, platform, ref)
}

func (c *walkCatalog) ProjectBuild(ctx context.Context, platform, ref, versionSpec, serverType, mcVersion string) (catalog.Build, error) {
	c.note("build", ref)
	return c.depCatalog.ProjectBuild(ctx, platform, ref, versionSpec, serverType, mcVersion)
}

func (c *walkCatalog) BuildHistory(ctx context.Context, platform, ref, serverType string) (catalog.BuildHistory, error) {
	c.note("history", ref)
	return c.depCatalog.BuildHistory(ctx, platform, ref, serverType)
}

func addMain(t *testing.T, cat *walkCatalog) (*Service, error) {
	t.Helper()
	cat.adding = "MAIN0001"
	svc := depSvc(t, cat, fabricServer("fab"), &modsFolderRouter{})
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
	return svc, err
}

// api-04. A caller's project_id has to pass validModRef (L-19) because rows
// are joined into itzg's MODRINTH_PROJECTS with ",": "a,b" is two manifest
// entries. A dependency row is written under the id the UPSTREAM answered
// with, and that id went into the row unchecked — an answer carrying
// "P7dR8mSH,otherproj" (a compromised or misconfigured upstream, a bad base
// URL) injected an entry the owner never asked for. Such an answer is not one
// the gate can use: the add is refused as unverifiable, nothing is written,
// and the id is never sent upstream again.
func TestDependencyUnderAMalformedUpstreamIdIsRefused(t *testing.T) {
	cat := &walkCatalog{depCatalog: depCatalog{
		builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")},
		infos: map[string]catalog.ProjectInfo{
			"DEP00001": {ProjectIdentity: catalog.ProjectIdentity{ID: "P7dR8mSH,otherproj", Slug: "fabric-api"}, Title: "Fabric API"},
		},
	}}
	svc, err := addMain(t, cat)
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v (%v)", status.Code(err), err)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 0 {
		t.Fatalf("an add whose dependency came back under a malformed id wrote %+v", mods)
	}
	for _, q := range cat.asked {
		if strings.Contains(q, ",") {
			t.Errorf("the malformed id went back upstream: %q (asked %q)", q, cat.asked)
		}
	}
}

// The same for the requirement's own id, which is upstream text too (the
// requiring build's dependency list): it is refused before any lookup.
func TestRequirementUnderAMalformedIdIsRefusedBeforeAnyLookup(t *testing.T) {
	cat := &walkCatalog{depCatalog: depCatalog{
		builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001,evil")},
	}}
	svc, err := addMain(t, cat)
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v (%v)", status.Code(err), err)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 0 {
		t.Fatalf("an add whose requirement had a malformed id wrote %+v", mods)
	}
	if len(cat.asked) != 0 {
		t.Errorf("a malformed requirement id was looked up: %q", cat.asked)
	}
}

// api-05. maxDependencyRows bounds what an add WRITES, but every requirement
// costs a lookup before it can be skipped, and a skipped one — client-side,
// already installed, another loader's — counts toward nothing. One build
// declaring a few hundred client-only libraries drove as many sequential
// upstream calls from the control plane's one IP, stopped only by the gate's
// 8 s deadline — the shared Modrinth rate limit every customer's search,
// browse and add depend on. The walk now has a lookup budget, and past it the
// add is refused whole, like past the row bound.
func TestDependencyWalkHasALookupBudget(t *testing.T) {
	var ids []string
	infos := map[string]catalog.ProjectInfo{}
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("CLI%05d", i)
		ids = append(ids, id)
		infos[id] = catalog.ProjectInfo{ProjectIdentity: catalog.ProjectIdentity{ID: id, Slug: strings.ToLower(id)}, Title: "Client lib " + id, ClientOnly: true}
	}
	cat := &walkCatalog{depCatalog: depCatalog{
		builds: map[string]catalog.Build{"MAIN0001": needs(ids...)},
		infos:  infos,
	}}
	svc, err := addMain(t, cat)
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	for _, want := range []string{"Main", "more requirements than the catalog checks in one go", "nothing was added", "upload the .jar files yourself"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q should contain %q", msg, want)
		}
	}
	if len(cat.asked) > maxDependencyLookups {
		t.Errorf("the walk asked upstream %d times, over its budget of %d", len(cat.asked), maxDependencyLookups)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 0 {
		t.Fatalf("a refused add wrote %+v", mods)
	}
}

// The budget sits above anything the row bound lets through: a tree of
// maxDependencyRows written dependencies — two lookups each — still goes in.
func TestDependencyTreeAtTheRowBoundFitsTheLookupBudget(t *testing.T) {
	var ids []string
	for i := 0; i < maxDependencyRows; i++ {
		ids = append(ids, fmt.Sprintf("DEP%05d", i))
	}
	cat := &walkCatalog{depCatalog: depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs(ids...)}}}
	svc, err := addMain(t, cat)
	if err != nil {
		t.Fatalf("a tree of %d dependencies was refused: %v", maxDependencyRows, err)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != maxDependencyRows+1 {
		t.Fatalf("wrote %d rows, want the project and its %d dependencies", len(mods), maxDependencyRows)
	}
}
