package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Recorded 2026-09-24: GET /v2/project/59ZceYlU/version?loaders=["neoforge"]&
// game_versions=["1.21.1"], the three newest builds. Pixelmon's newest two are
// betas, so an unpinned install resolves to 9.3.16 — the projectnova case this
// list exists for.
const pixelmonNeoforge1211 = `[{"id":"tY57GRtu","name":"Pixelmon 9.4.1","version_number":"9.4.1","version_type":"beta","loaders":["neoforge"],"game_versions":["1.21.1"],"date_published":"2026-09-17T08:34:26.795223Z","dependencies":[],"files":[{"filename":"Pixelmon-1.21.1-9.4.1-universal.jar"}]},{"id":"owlznbWf","name":"Pixelmon 9.4.0","version_number":"9.4.0","version_type":"beta","loaders":["neoforge"],"game_versions":["1.21.1"],"date_published":"2026-08-17T15:39:01.880753Z","dependencies":[],"files":[{"filename":"Pixelmon-1.21.1-9.4.0-universal.jar"}]},{"id":"LqFrsWa8","name":"Pixelmon 9.3.16","version_number":"9.3.16","version_type":"release","loaders":["neoforge"],"game_versions":["1.21.1"],"date_published":"2026-05-05T10:22:11.042171Z","dependencies":[],"files":[{"filename":"Pixelmon-1.21.1-9.3.16-universal.jar"}]}]`

func TestModrinthProjectVersionsListsPrereleasesNewestFirst(t *testing.T) {
	up, _ := buildServer(t, map[string]string{
		`/v2/project/59ZceYlU/version|["neoforge"]|["1.21.1"]`: pixelmonNeoforge1211,
	})
	list, err := newModrinth(up.URL).ProjectVersions(context.Background(), "59ZceYlU", "NEOFORGE", "1.21.1")
	if err != nil {
		t.Fatal(err)
	}
	if list.Partial {
		t.Error("Modrinth's version list is never partial")
	}
	got := list.Versions
	want := []ModVersion{
		{ID: "tY57GRtu", Number: "9.4.1", Type: "beta", Published: time.Date(2026, 9, 17, 8, 34, 26, 795223000, time.UTC)},
		{ID: "owlznbWf", Number: "9.4.0", Type: "beta", Published: time.Date(2026, 8, 17, 15, 39, 1, 880753000, time.UTC)},
		{ID: "LqFrsWa8", Number: "9.3.16", Type: "release", Published: time.Date(2026, 5, 5, 10, 22, 11, 42171000, time.UTC)},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d versions, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].ID != want[i].ID || got[i].Number != want[i].Number || got[i].Type != want[i].Type || !got[i].Published.Equal(want[i].Published) {
			t.Errorf("version %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A pin by id overrides itzg's own compatibility checks, so the list must be
// asked for THIS server's loader and Minecraft version — the query, not the
// caller, is what keeps a build for another version off it.
func TestModrinthProjectVersionsAsksForThisServersLoaderAndVersion(t *testing.T) {
	up, _ := buildServer(t, map[string]string{
		`/v2/project/59ZceYlU/version|["neoforge"]|["1.21.1"]`: pixelmonNeoforge1211,
	})
	if _, err := newModrinth(up.URL).ProjectVersions(context.Background(), "59ZceYlU", "FORGE", "1.20.2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a query for another loader/version must not reach the neoforge 1.21.1 list; err = %v", err)
	}
}

// Service refuses without asking when there is no exact version to ask about.
func TestServiceProjectVersionsUncheckable(t *testing.T) {
	s := NewWithModrinthBase("http://127.0.0.1:1", "", "")
	for _, mc := range []string{"", "LATEST"} {
		if _, err := s.ProjectVersions(context.Background(), "modrinth", "59ZceYlU", "NEOFORGE", mc); !errors.Is(err, ErrUncheckable) {
			t.Errorf("mc %q: err = %v, want ErrUncheckable", mc, err)
		}
	}
}

// cfFilesServer answers /v1/mods/389487/files from files, paged the way CF
// pages (index/pageSize, pagination.totalCount), and one file by id. It records
// each files query so a test can assert what was asked.
func cfFilesServer(t *testing.T, files []string) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const base = "/v1/mods/389487/files"
		if r.URL.Path == base {
			asked = append(asked, r.URL.RawQuery)
			idx, _ := strconv.Atoi(r.URL.Query().Get("index"))
			end := idx + 50
			if end > len(files) {
				end = len(files)
			}
			page := []string{}
			if idx < len(files) {
				page = files[idx:end]
			}
			fmt.Fprintf(w, `{"data":[%s],"pagination":{"index":%d,"pageSize":50,"resultCount":%d,"totalCount":%d}}`, strings.Join(page, ","), idx, len(page), len(files))
			return
		}
		if id, ok := strings.CutPrefix(r.URL.Path, base+"/"); ok {
			for _, f := range files {
				if strings.Contains(f, `"id":`+id+`,`) {
					fmt.Fprintf(w, `{"data":%s}`, f)
					return
				}
			}
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

func cfFileJSON(id int, name, loader string, releaseType int, date string) string {
	return fmt.Sprintf(`{"id":%d,"modId":389487,"displayName":%q,"gameVersions":["1.21.1",%q],"releaseType":%d,"fileDate":%q}`, id, name, loader, releaseType, date)
}

// The same per-file predicate as ProjectInstallable (a NeoForge server does
// not get the Forge file), FileReleaseType mapped to Modrinth's words, newest
// first by fileDate whatever order CF sends, and the loader asked for upstream.
func TestCurseForgeProjectVersionsFiltersSortsAndMapsReleaseType(t *testing.T) {
	srv, asked := cfFilesServer(t, []string{
		cfFileJSON(6998, "Mod 1.8", "NeoForge", 9, "2026-07-01T00:00:00Z"),
		cfFileJSON(7001, "Mod 2.0-beta", "NeoForge", 2, "2026-09-01T00:00:00Z"),
		cfFileJSON(7000, "Mod 1.9 Forge", "Forge", 1, "2026-08-02T00:00:00Z"),
		cfFileJSON(6999, "Mod 1.9", "NeoForge", 1, "2026-08-01T00:00:00Z"),
	})
	list, err := newCurseForge(srv.URL, "k").ProjectVersions(context.Background(), "389487", "NEOFORGE", "1.21.1")
	if err != nil {
		t.Fatal(err)
	}
	var ids, types []string
	for _, v := range list.Versions {
		ids = append(ids, v.ID)
		types = append(types, v.Type)
	}
	if !reflect.DeepEqual(ids, []string{"7001", "6999", "6998"}) {
		t.Errorf("ids = %v (Forge file dropped, newest first)", ids)
	}
	if !reflect.DeepEqual(types, []string{"beta", "release", ""}) {
		t.Errorf("types = %v (an undocumented releaseType must claim nothing)", types)
	}
	if list.Partial {
		t.Error("4 files of 4 read: not partial")
	}
	if len(*asked) != 1 || !strings.Contains((*asked)[0], "modLoaderType=6") || !strings.Contains((*asked)[0], "gameVersion=1.21.1") {
		t.Errorf("queries = %v", *asked)
	}
}

// Review I1: the files endpoint pages at 50, and a project with many files
// for one version must not be presented as complete.
func TestCurseForgeProjectVersionsPagesAndReportsPartial(t *testing.T) {
	var files []string
	for i := 0; i < 230; i++ {
		files = append(files, cfFileJSON(10000+i, fmt.Sprintf("Mod %d", i), "NeoForge", 1, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(-i)*time.Hour).Format(time.RFC3339)))
	}
	srv, asked := cfFilesServer(t, files)
	list, err := newCurseForge(srv.URL, "k").ProjectVersions(context.Background(), "389487", "NEOFORGE", "1.21.1")
	if err != nil {
		t.Fatal(err)
	}
	if len(*asked) != cfVersionPages || len(list.Versions) != cfVersionPages*50 || !list.Partial {
		t.Fatalf("pages=%d versions=%d partial=%v", len(*asked), len(list.Versions), list.Partial)
	}
}

// Review I1/I2: a pin is checked against the one file it names — exact however
// many files the project has — and only a numeric file id is a CF pin.
func TestCurseForgePinFits(t *testing.T) {
	var files []string
	for i := 0; i < 120; i++ { // the pinned file is far outside the first page
		files = append(files, cfFileJSON(20000+i, fmt.Sprintf("Mod %d", i), "NeoForge", 1, "2026-01-01T00:00:00Z"))
	}
	files = append(files, cfFileJSON(30000, "Mod Forge", "Forge", 1, "2026-01-01T00:00:00Z"))
	srv, _ := cfFilesServer(t, files)
	c := newCurseForge(srv.URL, "k")
	ctx := context.Background()
	cases := []struct {
		spec string
		want error
	}{
		{"20119", nil},                     // old, fits
		{"30000", ErrPinNotABuild},         // Forge file on a NeoForge server
		{"99999", ErrPinNotABuild},         // no such file
		{"Mod 1", ErrCFFileIDRequired},     // display name is not a pin
		{"mod-1.jar", ErrCFFileIDRequired}, // nor a file name
	}
	for _, tc := range cases {
		if _, err := c.PinFits(ctx, "389487", tc.spec, "NEOFORGE", "1.21.1"); !errors.Is(err, tc.want) {
			t.Errorf("pin %q: err = %v, want %v", tc.spec, err, tc.want)
		}
	}
}

func TestModrinthPinFits(t *testing.T) {
	up, _ := buildServer(t, map[string]string{
		`/v2/project/59ZceYlU/version|["neoforge"]|["1.21.1"]`: pixelmonNeoforge1211,
	})
	m := newModrinth(up.URL)
	for spec, want := range map[string]error{
		"tY57GRtu": nil, "9.3.16": nil, // id, number
		"beta": nil, "release": nil, // itzg's documented channel forms
		"KhZuM1q9": ErrPinNotABuild, // a Pixelmon build for Forge 1.20.2
		"alpha":    ErrPinNotABuild, // a channel with no build of that type here
	} {
		if _, err := m.PinFits(context.Background(), "59ZceYlU", spec, "NEOFORGE", "1.21.1"); !errors.Is(err, want) {
			t.Errorf("pin %q: err = %v, want %v", spec, err, want)
		}
	}
}

func TestCurseForgeProjectVersionsNeedsNumericID(t *testing.T) {
	c := newCurseForge("http://127.0.0.1:1", "k")
	if _, err := c.PinFits(context.Background(), "jei", "1", "FORGE", "1.20.1"); !errors.Is(err, ErrCFNumericIDRequired) {
		t.Fatalf("PinFits err = %v, want ErrCFNumericIDRequired", err)
	}
	if _, err := c.ProjectVersions(context.Background(), "jei", "FORGE", "1.20.1"); !errors.Is(err, ErrCFNumericIDRequired) {
		t.Fatalf("err = %v, want ErrCFNumericIDRequired", err)
	}
}

// The build PinFits returns carries the number the panel shows for the pin.
func TestPinFitsReturnsTheBuildsNumber(t *testing.T) {
	up, _ := buildServer(t, map[string]string{
		`/v2/project/59ZceYlU/version|["neoforge"]|["1.21.1"]`: pixelmonNeoforge1211,
	})
	for spec, want := range map[string]string{"tY57GRtu": "9.4.1", "9.3.16": "9.3.16", "beta": "beta"} {
		v, err := newModrinth(up.URL).PinFits(context.Background(), "59ZceYlU", spec, "NEOFORGE", "1.21.1")
		if err != nil || v.Number != want {
			t.Errorf("pin %q: number %q, err %v; want %q", spec, v.Number, err, want)
		}
	}
	srv, _ := cfFilesServer(t, []string{cfFileJSON(20001, "Mod 2.0-beta", "NeoForge", 2, "2026-09-01T00:00:00Z")})
	v, err := newCurseForge(srv.URL, "k").PinFits(context.Background(), "389487", "20001", "NEOFORGE", "1.21.1")
	if err != nil || v.Number != "Mod 2.0-beta" || v.Type != "beta" {
		t.Errorf("cf pin: %+v, %v", v, err)
	}
}
