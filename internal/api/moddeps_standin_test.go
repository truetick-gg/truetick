package api

import (
	"context"
	"testing"

	"mchost/internal/catalog"
	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// Recorded 2026-09-23 from api.modrinth.com, trimmed to the fields the catalog
// reads; a version list keeps only its newest entries (count kept noted).
const (
	// GET /v2/project/DKY9btbd
	recWorldGuardProject = `{"id":"DKY9btbd","slug":"worldguard","title":"WorldGuard","project_type":"mod","server_side":"required","client_side":"unsupported"}`
	// GET /v2/project/DKY9btbd/version?loaders=["paper","spigot","bukkit"]&game_versions=["1.21.4"] — 2 of 2
	recWorldGuardPaper1214 = `[{"id":"f9NoeotB","name":"WorldGuard 7.0.13 (MC 1.21.4)","version_number":"7.0.13","version_type":"release","loaders":["bukkit","paper","spigot"],"game_versions":["1.21.4"],"dependencies":[{"version_id":null,"project_id":"1u6JkXh5","file_name":null,"dependency_type":"required"}],"files":[{"filename":"worldguard-bukkit-7.0.13-dist.jar"}]},{"id":"S1KKDczu","name":"WorldGuard 7.0.13 beta 2 (MC 1.21.4)","version_number":"7.0.13-beta-2","version_type":"beta","loaders":["bukkit","paper","spigot"],"game_versions":["1.21.4"],"dependencies":[{"version_id":null,"project_id":"1u6JkXh5","file_name":null,"dependency_type":"required"}],"files":[{"filename":"worldguard-bukkit-7.0.13-beta-2-dist.jar"}]}]`
	// GET /v2/project/1u6JkXh5
	recWorldEditProject = `{"id":"1u6JkXh5","slug":"worldedit","title":"WorldEdit","project_type":"mod","server_side":"unknown","client_side":"unknown"}`
	// GET /v2/project/1u6JkXh5/version?loaders=["paper","spigot","bukkit"]&game_versions=["1.21.4"] — 2 of 31
	recWorldEditPaper1214 = `[{"id":"LuxQFdjH","name":"WorldEdit 7.4.6 Beta 1 (Bukkit for 1.21.4-26.3)","version_number":"7.4.6-beta-01","version_type":"beta","loaders":["bukkit","folia","paper","spigot"],"game_versions":["1.21.4","1.21.5","1.21.6","1.21.7","1.21.8","1.21.9","1.21.10","1.21.11","26.1","26.1.1","26.1.2","26.2","26.3"],"dependencies":[],"files":[{"filename":"worldedit-bukkit-7.4.6-beta-01.jar"}]},{"id":"F5ea2ov3","name":"WorldEdit 7.4.5 (Bukkit for 1.21.4-26.2)","version_number":"7.4.5","version_type":"release","loaders":["bukkit","folia","paper","spigot"],"game_versions":["1.21.4","1.21.5","1.21.6","1.21.7","1.21.8","1.21.9","1.21.10","1.21.11","26.1","26.1.1","26.1.2","26.2"],"dependencies":[],"files":[{"filename":"worldedit-bukkit-7.4.5.jar"}]}]`

	// FastAsyncWorldEdit's jar for Paper, as Modrinth lists its 2.15.4 file.
	faweJar = "FastAsyncWorldEdit-Paper-2.15.4.jar"
)

// worldGuardRoutes is WorldGuard on a PAPER 1.21.4 server, WorldEdit included.
func worldGuardRoutes() map[string]string {
	return map[string]string{
		"/v2/project/DKY9btbd": recWorldGuardProject,
		`/v2/project/DKY9btbd/version|["paper","spigot","bukkit"]|["1.21.4"]`: recWorldGuardPaper1214,
		"/v2/project/1u6JkXh5": recWorldEditProject,
		`/v2/project/1u6JkXh5/version|["paper","spigot","bukkit"]|["1.21.4"]`: recWorldEditPaper1214,
	}
}

// WorldGuard requires WorldEdit (1u6JkXh5), and on Paper that requirement is
// met by FastAsyncWorldEdit too: FAWE's plugin.yml declares
// `provides: [ WorldEdit ]` with WorldEdit's own main class, and
// `loadbefore: [ WorldGuard, PlotSquared ]` so that WorldGuard runs on it. The
// gate compared ids, slugs and file names only, so on a server running FAWE
// an add of WorldGuard also wrote a real WorldEdit row: two plugins claiming
// one name and one set of classes at the next start — the duplicate the gate
// exists to never write — recorded as "added as a dependency of WorldGuard".
// Present as a row (under either name) or as a jar the next start will still
// find, FAWE is WorldEdit; gone (a removed row's jar) or on a mod loader, it
// is not.
func TestFAWEStandsInForWorldEdit(t *testing.T) {
	paper := func() store.Server {
		return store.Server{ID: "wg", AccountID: "a", Type: "PAPER", Version: "1.21.4", State: "hibernated"}
	}
	add := func(t *testing.T, svc *Service) {
		t.Helper()
		if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "wg", Source: "modrinth", ProjectId: "DKY9btbd", Name: "WorldGuard"}); err != nil {
			t.Fatalf("add WorldGuard: %v", err)
		}
	}
	folder := func(jars ...string) map[string][]cluster.FileEntry {
		var es []cluster.FileEntry
		for _, j := range jars {
			es = append(es, cluster.FileEntry{Name: j})
		}
		return map[string][]cluster.FileEntry{"plugins": es}
	}
	router := func(manifest string, jars ...string) *manifestRouter {
		return &manifestRouter{agentShapedRouter: agentShapedRouter{modsFolderRouter: modsFolderRouter{listing: folder(jars...)}, statErr: map[string]error{}}, manifest: manifest}
	}

	for _, tc := range []struct {
		name string
		row  string // a FAWE row under this ref, or none
	}{
		{"FAWE as a row", "z4HZZnLr"},
		{"FAWE as a row under its slug", "fastasyncworldedit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up, _ := modrinthReplay(t, worldGuardRoutes())
			svc := depSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), paper(), router(""))
			svc.mods.(*fakeMods).mods["wg"] = []store.ServerMod{{ServerID: "wg", Source: "modrinth", ProjectID: tc.row, Name: "FastAsyncWorldEdit", InstallState: store.ModStateOK}}
			add(t, svc)
			if _, ok := modRow(t, svc, "wg", "1u6JkXh5"); ok {
				mods, _ := svc.mods.ListServerMods(context.Background(), "wg")
				t.Fatalf("WorldEdit written next to FAWE: %+v", mods)
			}
			if mods, _ := svc.mods.ListServerMods(context.Background(), "wg"); len(mods) != 2 {
				t.Fatalf("mods = %+v, want FAWE and WorldGuard", mods)
			}
		})
	}

	t.Run("FAWE only as a jar", func(t *testing.T) {
		up, _ := modrinthReplay(t, worldGuardRoutes())
		svc := depSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), paper(), router("", faweJar))
		add(t, svc)
		if mods, _ := svc.mods.ListServerMods(context.Background(), "wg"); len(mods) != 1 || mods[0].ProjectID != "DKY9btbd" {
			t.Fatalf("mods = %+v, want WorldGuard alone — FAWE's jar is in plugins/", mods)
		}
	})

	// The same jar with no row, listed in itzg's manifest: the next start
	// deletes it, so it meets nothing.
	t.Run("FAWE jar left by a removed row", func(t *testing.T) {
		up, _ := modrinthReplay(t, worldGuardRoutes())
		svc := depSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), paper(), router(`{"files":["plugins/`+faweJar+`"],"projects":["z4HZZnLr"]}`, faweJar))
		add(t, svc)
		we, ok := modRow(t, svc, "wg", "1u6JkXh5")
		if !ok || we.Name != "WorldEdit" {
			mods, _ := svc.mods.ListServerMods(context.Background(), "wg")
			t.Fatalf("WorldEdit not written although FAWE's jar is about to be swept: %+v", mods)
		}
	})

	t.Run("neither", func(t *testing.T) {
		up, _ := modrinthReplay(t, worldGuardRoutes())
		svc := depSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), paper(), router(""))
		add(t, svc)
		if _, ok := modRow(t, svc, "wg", "1u6JkXh5"); !ok {
			mods, _ := svc.mods.ListServerMods(context.Background(), "wg")
			t.Fatalf("WorldEdit not written for WorldGuard: %+v", mods)
		}
	})

	// FAWE is a Bukkit-family plugin: its jar in a Fabric server's mods/ is
	// nothing Fabric loads, so it meets no Fabric requirement for WorldEdit.
	t.Run("a FAWE jar on a mod loader", func(t *testing.T) {
		cat := &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("1u6JkXh5")}}
		fr := &manifestRouter{agentShapedRouter: agentShapedRouter{modsFolderRouter: modsFolderRouter{listing: map[string][]cluster.FileEntry{"mods": {{Name: faweJar}}}}, statErr: map[string]error{}}}
		svc := depSvc(t, cat, fabricServer("fab"), fr)
		if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
			t.Fatal(err)
		}
		if _, ok := modRow(t, svc, "fab", "1u6JkXh5"); !ok {
			t.Fatal("a Bukkit plugin's jar in mods/ must not stand in for a Fabric requirement")
		}
	})
}
