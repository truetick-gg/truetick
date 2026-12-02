package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// loadReportFixture reads testdata/packets-26.3-excerpt.json: a trimmed copy
// of the generated/reports/packets.json that Mojang's own data generator
// (net.minecraft.data.Main --reports) writes for the 26.3 server jar
// (server.jar sha1 33680f5f2ac32864d6d7cf5e56a705fdb3e05f4c, run 2026-09-23).
// It keeps every packet name the limbo uses, in EVERY state/direction where
// that name exists — keep_alive, disconnect and transfer live in both the
// configuration and play states, hello in both login directions — so a
// packetTable row pointing at the wrong state or direction resolves to a
// different number and fails the literal table below.
func loadReportFixture(t *testing.T) packetsReport {
	t.Helper()
	b, err := os.ReadFile("testdata/packets-26.3-excerpt.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	rep, err := parsePacketsReport(b)
	if err != nil {
		t.Fatalf("parsePacketsReport: %v", err)
	}
	return rep
}

// TestResolveReportPacketIDsFor26_3 pins packetTable's Mojang packet names
// against the first-party 26.3 report. The wanted ids are read by hand off the
// real report, not computed: if a row names the wrong packet, state or
// direction, its id comes out different here.
func TestResolveReportPacketIDsFor26_3(t *testing.T) {
	rep := loadReportFixture(t)
	want := map[string]int{
		"LoginSuccess":        2,
		"CfgSelectKnownPacks": 15,
		"CfgRegistryData":     7,
		"CfgFinish":           3,
		"PlayLogin":           50,
		"PlayGameEvent":       39,
		"PlayChunkCenter":     96,
		"PlayChunkData":       46,
		"PlaySyncPos":         73,
		"PlayTitle":           116,
		"PlaySubtitle":        114,
		"PlayActionBar":       89,
		"PlayBossBar":         9,
		"PlayKeepAlive":       45,
		"PlaySound":           119,
		"PlayDisconnect":      32,
		"PlayTransfer":        132,
		"SbLoginStart":        0,
		"SbLoginAck":          3,
		"SbCfgKnownPacks":     7,
		"SbCfgFinishAck":      3,
		"SbPlayKeepAlive":     28,
	}
	if len(want) != len(packetTable) {
		t.Fatalf("test table covers %d fields, packetTable has %d — add the new field here", len(want), len(packetTable))
	}
	for _, ref := range packetTable {
		got, err := resolveReportPacketID(rep, ref)
		if err != nil {
			t.Errorf("%s: %v", ref.Field, err)
			continue
		}
		if got != want[ref.Field] {
			t.Errorf("%s (%s %s %s) = %d, want %d", ref.Field, ref.State, ref.Direction, ref.MojangName, got, want[ref.Field])
		}
	}
}

// TestResolveReportPacketIDMissingNameFailsLoudly: a report that lacks a
// packet the limbo needs must fail with the missing name AND the names that
// are present, never fall back to a guess.
func TestResolveReportPacketIDMissingNameFailsLoudly(t *testing.T) {
	rep, err := parsePacketsReport([]byte(`{"play":{"clientbound":{"minecraft:bundle_delimiter":{"protocol_id":0}}}}`))
	if err != nil {
		t.Fatalf("parsePacketsReport: %v", err)
	}
	ref := packetRef{Field: "PlayLogin", State: "play", Direction: "toClient", MojangName: "minecraft:login"}
	_, err = resolveReportPacketID(rep, ref)
	if err == nil {
		t.Fatal("resolveReportPacketID succeeded on a report without minecraft:login")
	}
	if !strings.Contains(err.Error(), "minecraft:login") || !strings.Contains(err.Error(), "minecraft:bundle_delimiter") {
		t.Fatalf("error must name the missing packet and list the available ones, got: %v", err)
	}
}

// TestParsePacketsReportRejectsEntryWithoutID: an entry with no protocol_id
// is a report-format change, not a packet with id 0.
func TestParsePacketsReportRejectsEntryWithoutID(t *testing.T) {
	_, err := parsePacketsReport([]byte(`{"play":{"clientbound":{"minecraft:login":{}}}}`))
	if err == nil {
		t.Fatal("parsePacketsReport accepted an entry without protocol_id")
	}
}

// fakeJar builds an in-memory zip holding version.json with the given body,
// the way Mojang's server jar carries it at its root.
func fakeJar(t *testing.T, versionJSON string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if versionJSON != "" {
		w, err := zw.Create("version.json")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(versionJSON)); err != nil {
			t.Fatal(err)
		}
	}
	w, err := zw.Create("META-INF/MANIFEST.MF")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("Manifest-Version: 1.0\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha1Hex(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

// pistonFixture serves a fake piston-meta manifest, one version json and one
// server jar, wired together by sha1 the way Mojang's real endpoints are.
type pistonFixture struct {
	srv         *httptest.Server
	jar         []byte
	versionJSON []byte
	jarSHA1     string // what the version json CLAIMS the jar's sha1 is
	vjSHA1      string // what the manifest CLAIMS the version json's sha1 is
}

func newPistonFixture(t *testing.T, mcVersion string, jar []byte) *pistonFixture {
	t.Helper()
	f := &pistonFixture{jar: jar, jarSHA1: sha1Hex(jar)}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		m := map[string]any{
			"latest": map[string]string{"release": mcVersion},
			"versions": []map[string]string{{
				"id": mcVersion, "type": "release",
				"url":  f.srv.URL + "/v1/packages/" + f.vjSHA1 + "/" + mcVersion + ".json",
				"sha1": f.vjSHA1,
			}},
		}
		_ = json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("/v1/packages/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(f.versionJSON) })
	mux.HandleFunc("/v1/objects/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(f.jar) })
	f.setJarSHA1(f.jarSHA1)
	return f
}

// setJarSHA1 rewrites the version json to claim sha, and re-points the
// manifest at the new version json's true sha1.
func (f *pistonFixture) setJarSHA1(sha string) {
	f.jarSHA1 = sha
	f.versionJSON = []byte(fmt.Sprintf(`{"id":"x","downloads":{"server":{"sha1":%q,"size":%d,"url":%q}}}`,
		sha, len(f.jar), f.srv.URL+"/v1/objects/"+sha+"/server.jar"))
	f.vjSHA1 = sha1Hex(f.versionJSON)
}

func TestFetchServerJarVerifiesChecksumsAndProtocol(t *testing.T) {
	jar := fakeJar(t, `{"id":"26.3","protocol_version":777}`)

	t.Run("happy path returns the cached jar", func(t *testing.T) {
		f := newPistonFixture(t, "26.3", jar)
		path, err := fetchServerJar(http.DefaultClient, t.TempDir(), f.srv.URL+"/manifest.json", "26.3", sha1Hex(jar), 777)
		if err != nil {
			t.Fatalf("fetchServerJar: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, jar) {
			t.Fatalf("jar on disk at %s does not match the served jar (err=%v)", path, err)
		}
	})

	// Each refusal is checked for its reason, not just for "an error": a test
	// that accepts any error also passes when the download itself breaks.
	refused := func(t *testing.T, err error, reason string) {
		t.Helper()
		if err == nil {
			t.Fatalf("fetchServerJar succeeded, want a refusal mentioning %q", reason)
		}
		if !strings.Contains(err.Error(), reason) {
			t.Fatalf("refused for the wrong reason: want %q in %v", reason, err)
		}
	}

	t.Run("jar bytes that do not hash to the version json's sha1 are refused", func(t *testing.T) {
		f := newPistonFixture(t, "26.3", jar)
		f.setJarSHA1(strings.Repeat("ab", 20))
		_, err := fetchServerJar(http.DefaultClient, t.TempDir(), f.srv.URL+"/manifest.json", "26.3", "", 777)
		refused(t, err, "version json says "+strings.Repeat("ab", 20))
	})

	t.Run("a pinned sha1 that differs from Mojang's is refused", func(t *testing.T) {
		f := newPistonFixture(t, "26.3", jar)
		_, err := fetchServerJar(http.DefaultClient, t.TempDir(), f.srv.URL+"/manifest.json", "26.3", strings.Repeat("cd", 20), 777)
		refused(t, err, "versionTable pins "+strings.Repeat("cd", 20))
	})

	t.Run("a jar reporting another protocol is refused", func(t *testing.T) {
		f := newPistonFixture(t, "26.3", jar)
		_, err := fetchServerJar(http.DefaultClient, t.TempDir(), f.srv.URL+"/manifest.json", "26.3", sha1Hex(jar), 776)
		refused(t, err, "speaks protocol 777, not 776")
	})

	t.Run("a version missing from the manifest is refused", func(t *testing.T) {
		f := newPistonFixture(t, "26.3", jar)
		_, err := fetchServerJar(http.DefaultClient, t.TempDir(), f.srv.URL+"/manifest.json", "26.4", "", 778)
		refused(t, err, `"26.4" is not in Mojang's manifest`)
	})
}

// TestVanillaSourcedProtocolsArePinned: every protocol whose packet ids come
// from the vanilla report must carry the server jar sha1 it was generated
// from, so a re-run can only ever reproduce the same first-party input.
func TestVanillaSourcedProtocolsArePinned(t *testing.T) {
	for proto, vi := range versionTable {
		if vi.Source != sourceVanillaReport {
			continue
		}
		if len(vi.ServerJarSHA1) != 40 {
			t.Errorf("protocol %d (%s): vanilla-sourced but ServerJarSHA1 %q is not a sha1", proto, vi.MCVersion, vi.ServerJarSHA1)
		}
	}
	for _, proto := range []int{775, 776, 777} {
		if vi, ok := versionTable[proto]; !ok || vi.Source != sourceVanillaReport {
			t.Errorf("protocol %d must be generated from the vanilla report (Mojang's own jar; minecraft-data lags the releases)", proto)
		}
	}
}

// TestCaptureImageRunsTheFleetJRE: the capture server must boot on the JRE the
// fleet gives that version — 26.x needs Java 25, and itzg's floating :latest
// tag is not a promise of that.
func TestCaptureImageRunsTheFleetJRE(t *testing.T) {
	cases := map[string]string{
		"26.1.2":  "itzg/minecraft-server:java25",
		"26.3":    "itzg/minecraft-server:java25",
		"1.21.11": "itzg/minecraft-server:java25",
		"1.21.4":  "itzg/minecraft-server:java21",
		"1.20.6":  "itzg/minecraft-server:java21",
	}
	for v, want := range cases {
		if got := captureImage(v); got != want {
			t.Errorf("captureImage(%q) = %q, want %q", v, got, want)
		}
	}
}
