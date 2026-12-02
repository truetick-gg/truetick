package api

import (
	"context"
	"testing"

	"mchost/internal/catalog"
	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
)

// A jar is recognised by its slug only when what follows the slug is a
// version — digits, optionally after loader or "mc" tokens — or nothing but
// loader tokens. "fabric-api-base-0.4.31+….jar" is a module OF Fabric API,
// not Fabric API: the mod id "fabric-api" that Chunky requires is the full
// jar's alone. Reading the module as the dependency skipped the row, and
// Chunky still could not start — with an "ok" stamp on it.
func TestJarLooksLikeNeedsAVersionAfterTheSlug(t *testing.T) {
	for _, tc := range []struct {
		slug, jar string
		want      bool
	}{
		// The slug, then a version.
		{"fabric-api", "fabric-api-0.92.2+1.20.1.jar", true},
		{"fabric-api", "Fabric-API-0.92.2+1.20.1.JAR", true},
		{"cloth-config", "cloth-config-15.0.140-fabric.jar", true},
		{"multiverse-core", "multiverse-core-5.8.1.jar", true},
		// Loader or "mc" tokens, then a version.
		{"chunky", "chunky-fabric-1.4.23.jar", true},
		{"chunky", "Chunky-Bukkit-1.4.40.jar", true},
		{"worldedit", "worldedit-bukkit-7.3.16.jar", true},
		{"fastasyncworldedit", "FastAsyncWorldEdit-Paper-2.15.4.jar", true},
		{"geckolib", "geckolib-neoforge-1.21.1-4.7.jar", true},
		{"squaremap", "squaremap-paper-mc1.21.4-1.3.4.jar", true},
		{"puzzleslib", "PuzzlesLib-v21.1.30-1.21.1-Fabric.jar", true},
		// Loader tokens and nothing else, or the slug alone.
		{"geyser", "Geyser-Spigot.jar", true},
		{"protocollib", "ProtocolLib.jar", true},
		// Another project whose name the slug leads.
		{"fabric-api", "fabric-api-base-0.4.31+1802ada577.jar", false},
		{"fabric-api", "fabric-api-lookup-api-v1-1.6.36+67f9824077.jar", false},
		{"fabric-api", "fabric-apiary-2.0.jar", false},
		{"chunky", "chunky-border-1.2.23.jar", false},
		{"chunky", "chunky-vanilla-1.0.jar", false},
		{"fabric-api", "lithium-fabric-0.15.1.jar", false},
	} {
		if got := jarLooksLike([]string{tc.jar}, tc.slug, nil); got != tc.want {
			t.Errorf("jarLooksLike(%q, slug %q) = %v, want %v", tc.jar, tc.slug, got, tc.want)
		}
	}
	// An exact file name of one of the project's builds counts whatever it is.
	if !jarLooksLike([]string{"RoughlyEnoughItems-12.1.785-fabric.jar"}, "rei", []string{"roughlyenoughitems-12.1.785-fabric.jar"}) {
		t.Error("a recorded file name, any case, must count")
	}
}

// End to end: Fabric API's module jar in mods/ is not Fabric API, so adding
// Chunky still writes the Fabric API row.
func TestFabricAPIModuleJarIsNotFabricAPI(t *testing.T) {
	up, _ := modrinthReplay(t, chunkyRoutes())
	fr := &modsFolderRouter{listing: map[string][]cluster.FileEntry{"mods": {{Name: "fabric-api-base-0.4.31+1802ada577.jar"}}}}
	svc := depSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"), fr)
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := modRow(t, svc, "fab", "P7dR8mSH"); !ok {
		mods, _ := svc.mods.ListServerMods(context.Background(), "fab")
		t.Fatalf("Fabric API not written next to a module jar: %+v", mods)
	}
}
