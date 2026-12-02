package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// modrinthReplay serves recorded Modrinth answers to the REAL catalog client, so
// a test exercises the decoding and the gate together instead of trusting a
// hand-written fake about what Modrinth says. Keys are
// "<path>" for project lookups and "<path>|<loaders>|<game_versions>" for
// /version queries (either filter may be empty). Anything unrecorded is 404,
// and every request is counted.
func modrinthReplay(t *testing.T, routes map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if strings.HasSuffix(key, "/version") {
			key += "|" + r.URL.Query().Get("loaders") + "|" + r.URL.Query().Get("game_versions")
		}
		asked = append(asked, key)
		body, ok := routes[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

// replaySvc wires a Service to the real catalog, pointed at a replay server.
func replaySvc(t *testing.T, modrinthBase string, srv store.Server) *Service {
	t.Helper()
	return compatSvc(t, catalog.NewWithModrinthBase(modrinthBase, "", ""), srv)
}

// Recorded 2026-09-23 from api.modrinth.com, trimmed to the fields the catalog
// reads (a version list keeps only its newest entries; the count kept is noted).
const (
	// GET /v2/project/AANobbMI
	recSodiumProject = `{"id":"AANobbMI","slug":"sodium","title":"Sodium","project_type":"mod","server_side":"unsupported","client_side":"required","loaders":["fabric","neoforge","quilt"]}`
	// GET /v2/project/AANobbMI/version?loaders=["fabric"]&game_versions=["1.21.1"] — 1 of 22
	recSodiumFabric1211 = `[{"id":"SMxNOGZ6","name":"Sodium 0.8.13 for Fabric 1.21.1","version_number":"mc1.21.1-0.8.13-fabric","version_type":"release","loaders":["fabric"],"game_versions":["1.21.1"],"dependencies":[],"files":[{"filename":"sodium-fabric-0.8.13+mc1.21.1.jar"}]}]`
)

// cnt-07, the add-time half. Sodium HAS Fabric builds for 1.21.1, so the
// compatibility gate passes it; what it lacks is a server side — Modrinth
// lists it server_side "unsupported". The add must say that, in the project's
// own name, and write nothing.
func TestClientOnlyModRefused(t *testing.T) {
	up, _ := modrinthReplay(t, map[string]string{
		"/v2/project/AANobbMI":                               recSodiumProject,
		`/v2/project/AANobbMI/version|["fabric"]|["1.21.1"]`: recSodiumFabric1211,
	})
	svc := replaySvc(t, up.URL, store.Server{ID: "fab", AccountID: "a", Type: "FABRIC", Version: "1.21.1", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "AANobbMI", Name: "Sodium"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	for _, want := range []string{"Sodium", "client-side"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q should contain %q", msg, want)
		}
	}
	// Not the no-build sentence: Sodium has Fabric builds for 1.21.1, and a
	// version change would not fix this.
	if strings.Contains(msg, "no build") || strings.Contains(msg, "AANobbMI") {
		t.Errorf("refusal must name the project, not claim a missing build or show its id: %q", msg)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 0 {
		t.Fatalf("refused mod must not be persisted, got %+v", mods)
	}
	if got := svc.cache.(*fakeCache).repushed; len(got) != 0 {
		t.Errorf("a refused add pushed a spec: %v", got)
	}
}

// infoCatalog scripts ProjectInfo on top of compatCatalog.
type infoCatalog struct {
	compatCatalog
	info      catalog.ProjectInfo
	infoErr   error
	infoCalls []string // "<platform>|<ref>"
}

func (f *infoCatalog) ProjectInfo(_ context.Context, platform, ref string) (catalog.ProjectInfo, error) {
	f.infoCalls = append(f.infoCalls, platform+"|"+ref)
	return f.info, f.infoErr
}

// Fail-closed, like every other question the gate asks: not knowing whether a
// mod runs server-side is not permission to add it. A project that is gone is
// NotFound, a blip is Unavailable — the same split the compatibility gate
// makes, because only one of them is worth a retry.
func TestClientOnlyCheckFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want codes.Code
	}{
		{"upstream down", errors.New("modrinth /v2/project/x: status 503"), codes.Unavailable},
		{"project gone", catalog.ErrNotFound, codes.NotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat := &infoCatalog{infoErr: tc.err}
			svc := compatSvc(t, cat, store.Server{ID: "f2", AccountID: "a", Type: "FORGE", Version: "1.20.1", State: "hibernated"})
			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "f2", Source: "modrinth", ProjectId: "NNAgCjsB", Name: "Entity Culling"})
			if status.Code(err) != tc.want {
				t.Fatalf("want %v, got %v (%v)", tc.want, status.Code(err), err)
			}
			if mods, _ := svc.mods.ListServerMods(context.Background(), "f2"); len(mods) != 0 {
				t.Fatalf("unverified mod must not be persisted, got %+v", mods)
			}
		})
	}
}

// A plugin server never needs the question — the loader check already keeps
// mods out — so it must not spend an upstream call (or a failure mode) on it.
func TestClientOnlyCheckSkippedOnPluginServers(t *testing.T) {
	cat := &infoCatalog{infoErr: errors.New("must not be asked")}
	svc := compatSvc(t, cat, store.Server{ID: "p1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p1", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
		t.Fatalf("plugin add: %v", err)
	}
	if len(cat.infoCalls) != 0 {
		t.Errorf("ProjectInfo asked on a plugin server: %v", cat.infoCalls)
	}
}

// Recorded 2026-09-23, trimmed as above.
const (
	// GET /v2/project/fRQREgAc/version?loaders=["paper","spigot","bukkit"] — 2
	// of 10: the newest build (a beta, up to 1.21.4) and the newest release
	// (up to 1.19.4). With game_versions=["1.21.11"] the answer was [].
	recDynmapPaperHistory = `[{"id":"ImNNT17B","name":"Dynmap® 3.7-beta-8 for Spigot/Paper 1.10-1.21.4","version_number":"3.7-beta-8","version_type":"beta","loaders":["paper","spigot"],"game_versions":["1.13","1.13.1","1.13.2","1.14","1.14.1","1.14.2","1.14.3","1.14.4","1.15","1.15.1","1.15.2","1.16","1.16.1","1.16.2","1.16.3","1.16.4","1.16.5","1.17","1.17.1","1.18","1.18.1","1.18.2","1.19","1.19.1","1.19.2","1.19.3","1.19.4","1.20","1.20.1","1.20.2","1.20.3","1.20.4","1.20.5","1.20.6","1.21","1.21.1","1.21.2","1.21.3","1.21.4"],"dependencies":[],"files":[{"filename":"Dynmap-3.7-beta-8-spigot.jar"}]},{"id":"YsFoYsPV","name":"v3.5 for Spigot/Paper 1.10-1.19.4","version_number":"3.5-spigot","version_type":"release","loaders":["paper","spigot"],"game_versions":["1.10.2","1.11","1.11.1","1.11.2","1.12","1.12.1","1.12.2","1.13","1.13.1","1.13.2","1.14","1.14.1","1.14.2","1.14.3","1.14.4","1.15","1.15.1","1.15.2","1.16","1.16.1","1.16.2","1.16.3","1.16.4","1.16.5","1.17","1.17.1","1.18","1.18.1","1.18.2","1.19","1.19.1","1.19.2","1.19.3","1.19.4"],"dependencies":[],"files":[{"filename":"Dynmap-3.5-spigot.jar"}]}]`
)

// cnt-06. Searching "dynmap" on a PAPER 1.21.11 server listed five of its
// add-ons and not Dynmap itself, and the refusal an add got read
// "fRQREgAc has no build for PAPER 1.21.11": an id nobody has seen, and no
// word about what the project does have. Dynmap exists on Modrinth; its newest
// STABLE Paper build is for 1.19.4 and its pre-releases reach 1.21.4 (the
// recorded answers above). The refusal says exactly that, in its own name.
func TestNoBuildMessageNamesProject(t *testing.T) {
	up, asked := modrinthReplay(t, map[string]string{
		`/v2/project/fRQREgAc/version|["paper","spigot","bukkit"]|["1.21.11"]`: `[]`,
		`/v2/project/fRQREgAc/version|["paper","spigot","bukkit"]|`:            recDynmapPaperHistory,
	})
	svc := replaySvc(t, up.URL, store.Server{ID: "pp", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pp", Source: "modrinth", ProjectId: "fRQREgAc", Name: "Dynmap®"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	for _, want := range []string{"Dynmap®", "Paper 1.21.11", "1.19.4", "1.21.4", "would stop this server from starting"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q should contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "fRQREgAc") || strings.Contains(msg, "PAPER") {
		t.Errorf("refusal must name the project and the core the way a person does, not by id or enum: %q", msg)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "pp"); len(mods) != 0 {
		t.Fatalf("refused mod must not be persisted, got %+v", mods)
	}
	if len(*asked) != 2 {
		t.Errorf("upstream asked %v, want the exact-version query then the history query", *asked)
	}
}

// A project that exists but has nothing at all for this core — Fabric API on a
// Paper server (both recorded answers were []): "exists but has no build for
// Paper 1.21.8" would suggest another Minecraft version might do. None would.
func TestNoBuildMessageWhenTheCoreHasNoBuildAtAll(t *testing.T) {
	up, _ := modrinthReplay(t, map[string]string{
		`/v2/project/P7dR8mSH/version|["paper","spigot","bukkit"]|["1.21.8"]`: `[]`,
		`/v2/project/P7dR8mSH/version|["paper","spigot","bukkit"]|`:           `[]`,
	})
	svc := replaySvc(t, up.URL, store.Server{ID: "pq", AccountID: "a", Type: "PAPER", Version: "1.21.8", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pq", Source: "modrinth", ProjectId: "P7dR8mSH", Name: "Fabric API"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	for _, want := range []string{"Fabric API", "Paper", "any Minecraft version"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q should contain %q", msg, want)
		}
	}
}

// The history is an embellishment, not a precondition: when it cannot be read
// the refusal still goes out, in the plain form, and still by name.
func TestNoBuildMessageFallsBackWhenHistoryIsUnavailable(t *testing.T) {
	cat := &compatCatalog{err: catalog.ErrIncompatible} // fakeCatalog.BuildHistory answers an error
	svc := compatSvc(t, cat, store.Server{ID: "pr", AccountID: "a", Type: "PURPUR", Version: "1.21.11", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pr", Source: "modrinth", ProjectId: "l6YH9Als", Name: "spark"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	if !strings.Contains(msg, "spark has no build for Purpur 1.21.11") {
		t.Errorf("plain refusal expected, by name: %q", msg)
	}
}

// Every refusal a person reads names the project the way the panel showed it
// (the request's name), not by its base62 id — and the core the way a person
// says it. CurseForge's numeric-id refusal keeps the ref on purpose: the id's
// format is what it is about.
func TestRefusalsNameTheProject(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		source string
		want   []string
	}{
		{"pre-release only", catalog.ErrPrereleaseOnly, "modrinth", []string{"Emotecraft", "Paper 1.21.11"}},
		{"wrong kind", catalog.ErrWrongProjectKind, "curseforge", []string{"Emotecraft", "CurseForge", "Paper server"}},
		{"not found", catalog.ErrNotFound, "modrinth", []string{"Emotecraft", "Modrinth"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat := &compatCatalog{fakeCatalog: fakeCatalog{cfEnabled: true}, err: tc.err}
			svc := compatSvc(t, cat, store.Server{ID: "pn", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pn", Source: tc.source, ProjectId: "4927301", Name: "Emotecraft"})
			if err == nil {
				t.Fatal("want a refusal")
			}
			msg := status.Convert(err).Message()
			for _, w := range tc.want {
				if !strings.Contains(msg, w) {
					t.Errorf("refusal %q should contain %q", msg, w)
				}
			}
			if strings.Contains(msg, "4927301") || strings.Contains(msg, "PAPER") {
				t.Errorf("refusal shows the id or the enum instead of names: %q", msg)
			}
		})
	}

	// Crossplay's refusal too.
	svc := compatSvc(t, &compatCatalog{}, store.Server{ID: "px", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", BedrockCrossplay: true})
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "px", Source: "modrinth", ProjectId: "wKkoqHrH", Name: "Geyser"})
	if msg := status.Convert(err).Message(); !strings.Contains(msg, "Geyser") || strings.Contains(msg, "wKkoqHrH") {
		t.Errorf("crossplay refusal should name Geyser, not its id: %q", msg)
	}
}

// The identity gate asks its own question — which names does this project go
// by? — whenever the server already has another row from the same source, and
// a project that is not there comes back from it first. Its refusal has to
// name the project the same way the compatibility gate's does: "4927301 was
// not found on curseforge" is the id and the enum again.
func TestRefusalsNameTheProjectWhenTheServerHasOtherRows(t *testing.T) {
	for _, tc := range []struct {
		source string
		label  string
	}{
		{"modrinth", "Modrinth"},
		{"curseforge", "CurseForge"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			cat := &aliasCatalog{identErr: catalog.ErrNotFound}
			cat.cfEnabled = true
			svc := compatSvc(t, cat, store.Server{ID: "pn", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
			svc.mods.(*fakeMods).mods["pn"] = []store.ServerMod{{ServerID: "pn", Source: tc.source, ProjectID: "238222", Name: "Other"}}

			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pn", Source: tc.source, ProjectId: "4927301", Name: "Emotecraft"})
			if status.Code(err) != codes.NotFound {
				t.Fatalf("want NotFound, got %v (%v)", status.Code(err), err)
			}
			if len(cat.identCalls) != 1 {
				t.Fatalf("identity asked %v, want the identity gate to be the one refusing", cat.identCalls)
			}
			msg := status.Convert(err).Message()
			if want := "Emotecraft was not found on " + tc.label; !strings.Contains(msg, want) {
				t.Errorf("refusal %q should contain %q", msg, want)
			}
			if strings.Contains(msg, "4927301") {
				t.Errorf("refusal shows the id instead of the name: %q", msg)
			}
		})
	}
}
