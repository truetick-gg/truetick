package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Recorded 2026-09-23: GET /v2/project/<id>/version?loaders=["paper","spigot","bukkit"]
// with NO game_versions filter, trimmed to the fields the catalog reads.
const (
	// Dynmap (fRQREgAc), 2 of 10: the newest build (3.7-beta-8, a beta, up to
	// 1.21.4) and the newest release (3.5-spigot, up to 1.19.4). The same
	// query WITH game_versions=["1.21.11"] answered [].
	dynmapPaperHistory = `[{"id":"ImNNT17B","name":"Dynmap® 3.7-beta-8 for Spigot/Paper 1.10-1.21.4","version_number":"3.7-beta-8","version_type":"beta","loaders":["paper","spigot"],"game_versions":["1.13","1.13.1","1.13.2","1.14","1.14.1","1.14.2","1.14.3","1.14.4","1.15","1.15.1","1.15.2","1.16","1.16.1","1.16.2","1.16.3","1.16.4","1.16.5","1.17","1.17.1","1.18","1.18.1","1.18.2","1.19","1.19.1","1.19.2","1.19.3","1.19.4","1.20","1.20.1","1.20.2","1.20.3","1.20.4","1.20.5","1.20.6","1.21","1.21.1","1.21.2","1.21.3","1.21.4"],"dependencies":[],"files":[{"filename":"Dynmap-3.7-beta-8-spigot.jar"}]},{"id":"YsFoYsPV","name":"v3.5 for Spigot/Paper 1.10-1.19.4","version_number":"3.5-spigot","version_type":"release","loaders":["paper","spigot"],"game_versions":["1.10.2","1.11","1.11.1","1.11.2","1.12","1.12.1","1.12.2","1.13","1.13.1","1.13.2","1.14","1.14.1","1.14.2","1.14.3","1.14.4","1.15","1.15.1","1.15.2","1.16","1.16.1","1.16.2","1.16.3","1.16.4","1.16.5","1.17","1.17.1","1.18","1.18.1","1.18.2","1.19","1.19.1","1.19.2","1.19.3","1.19.4"],"dependencies":[],"files":[{"filename":"Dynmap-3.5-spigot.jar"}]}]`
	// ItemSwapper (RPOSBQgq), 2 of 2: stable builds only, newest for 1.21.8.
	itemSwapperPaperHistory = `[{"id":"E7jCNr0p","name":"Plugin 0.2.1 for Spigot/Paper servers","version_number":"0.2.1","version_type":"release","loaders":["bukkit","paper","purpur","spigot"],"game_versions":["1.18","1.18.1","1.18.2","1.19","1.19.1","1.19.2","1.19.3","1.19.4","1.20","1.20.1","1.20.2","1.20.3","1.20.4","1.20.5","1.20.6","1.21","1.21.1","1.21.2","1.21.3","1.21.4","1.21.5","1.21.6","1.21.7","1.21.8"],"dependencies":[],"files":[{"filename":"itemswapperplugin-0.2.1-SNAPSHOT.jar"}]},{"id":"ydbCLkJa","name":"Plugin 0.1.0 for Spigot/Paper servers","version_number":"plugin-0.1.0","version_type":"release","loaders":["bukkit","paper","purpur","spigot"],"game_versions":["1.19","1.19.1","1.19.2","1.19.3"],"dependencies":[],"files":[{"filename":"itemswapperplugin-0.0.1-SNAPSHOT.jar"}]}]`
)

// historyServer answers the loaders-only /version query. A request that still
// carries game_versions is the exact-version question ProjectInstallable
// already asked, not this one, and is failed loudly.
func historyServer(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("game_versions") != "" {
			t.Errorf("history query must not filter by game version: %s", r.URL.RawQuery)
		}
		if got := r.URL.Query().Get("loaders"); got != `["paper","spigot","bukkit"]` {
			t.Errorf("loaders = %q, want the PAPER loader set", got)
		}
		switch r.URL.Path {
		case "/v2/project/fRQREgAc/version":
			w.Write([]byte(dynmapPaperHistory))
		case "/v2/project/RPOSBQgq/version":
			w.Write([]byte(itemSwapperPaperHistory))
		case "/v2/project/P7dR8mSH/version":
			// Fabric API has no Paper build for any version (recorded: []).
			w.Write([]byte(`[]`))
		case "/v2/project/boom/version":
			w.WriteHeader(500)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// cnt-06. After "no build for PAPER 1.21.11" the owner's real question is what
// the project DOES have, and the answer is one query away: the same /version
// call without the game_versions filter.
func TestModrinthBuildHistory(t *testing.T) {
	up, _ := historyServer(t)
	m := newModrinth(up.URL)
	ctx := context.Background()

	for _, tc := range []struct {
		ref  string
		want BuildHistory
	}{
		// Stable builds stop at 1.19.4; pre-releases reach 1.21.4. Both matter:
		// the catalog installs stable builds only (itzg's versionType=release).
		{"fRQREgAc", BuildHistory{Builds: 2, NewestStable: "1.19.4", NewestAny: "1.21.4"}},
		{"RPOSBQgq", BuildHistory{Builds: 2, NewestStable: "1.21.8", NewestAny: "1.21.8"}},
		// Exists, but nothing at all for this server type.
		{"P7dR8mSH", BuildHistory{}},
	} {
		got, err := m.BuildHistory(ctx, tc.ref, "PAPER")
		if err != nil {
			t.Fatalf("%s: %v", tc.ref, err)
		}
		if got != tc.want {
			t.Errorf("%s: history = %+v, want %+v", tc.ref, got, tc.want)
		}
	}

	if _, err := m.BuildHistory(ctx, "nope", "PAPER"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: want ErrNotFound, got %v", err)
	}
	if _, err := m.BuildHistory(ctx, "boom", "PAPER"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("upstream 500: want a transport error, got %v", err)
	}
	// No loader model, no question to ask: an error, not a claim of zero builds.
	if _, err := m.BuildHistory(ctx, "fRQREgAc", "VELOCITY"); err == nil {
		t.Error("VELOCITY: want an error — there is no loader set to ask about")
	}
}

// Only full releases name a Minecraft version a person can pick: snapshots,
// pre-releases and release candidates (both the 1.x and the 26.x spellings)
// are skipped, and the comparison is numeric — 1.21.10 is newer than 1.21.9,
// and 26.1 is newer than any 1.x.
func TestNewestReleaseVersion(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{[]string{"1.21.9", "1.21.10", "1.21.4"}, "1.21.10"},
		{[]string{"1.21.11", "26.1", "1.21"}, "26.1"},
		{[]string{"26.1", "26.1.2", "26.3-rc-1", "26.4-snapshot-1"}, "26.1.2"},
		{[]string{"1.21.5-pre1", "24w14a", "b1.7.3", "1.20.1"}, "1.20.1"},
		{[]string{"24w14a"}, ""},
		{nil, ""},
	} {
		if got := newestRelease(tc.in); got != tc.want {
			t.Errorf("newestRelease(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestServiceBuildHistoryCaches(t *testing.T) {
	up, calls := historyServer(t)
	s := testService(t, up.URL)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := s.BuildHistory(ctx, "modrinth", "fRQREgAc", "PAPER"); err != nil {
			t.Fatal(err)
		}
	}
	if *calls != 1 {
		t.Errorf("upstream calls = %d, want 1 (cached)", *calls)
	}
}

// CurseForge's files endpoint only pages the newest 50 files without a
// version filter, so "newest supported" would be a guess about the rest. It
// answers with an error — no claim — and the caller keeps its plain sentence.
func TestCurseForgeBuildHistoryMakesNoClaim(t *testing.T) {
	c := newCurseForge("http://unused.invalid", "k")
	if _, err := c.BuildHistory(context.Background(), "31043", "PAPER"); err == nil {
		t.Fatal("want an error (not modelled), got a history")
	}
}
