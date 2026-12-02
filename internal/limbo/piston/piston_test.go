package piston

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// manifestFixture is a trimmed copy of Mojang's version_manifest_v2.json as
// fetched 2026-09-23 (the newest snapshot, the newest release, and one older
// release — same field set as the real file).
const manifestFixture = `{
  "latest": {"release": "26.3", "snapshot": "26.4-snapshot-1"},
  "versions": [
    {"id": "26.4-snapshot-1", "type": "snapshot", "url": "https://piston-meta.mojang.com/v1/packages/38de33cff6c65a518a24aa4b8198f7e3673ebd08/26.4-snapshot-1.json", "time": "2026-09-22T13:38:53+00:00", "releaseTime": "2026-09-22T13:38:53+00:00", "sha1": "38de33cff6c65a518a24aa4b8198f7e3673ebd08", "complianceLevel": 1},
    {"id": "26.3", "type": "release", "url": "https://piston-meta.mojang.com/v1/packages/bc098d111a72e9f6178801544a42099bdfbb0cf2/26.3.json", "time": "2026-09-15T11:23:02+00:00", "releaseTime": "2026-09-15T11:23:02+00:00", "sha1": "bc098d111a72e9f6178801544a42099bdfbb0cf2", "complianceLevel": 1},
    {"id": "26.2", "type": "release", "url": "https://piston-meta.mojang.com/v1/packages/33c420747ce582e48dff1d8c5d8e67e5bb6257c9/26.2.json", "time": "2026-06-16T12:03:33+00:00", "releaseTime": "2026-06-16T12:03:33+00:00", "sha1": "33c420747ce582e48dff1d8c5d8e67e5bb6257c9", "complianceLevel": 1}
  ]
}`

func TestParseManifestAndFind(t *testing.T) {
	m, err := ParseManifest([]byte(manifestFixture))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Latest.Release != "26.3" {
		t.Fatalf("latest release = %q, want 26.3 (not the newer snapshot)", m.Latest.Release)
	}
	v, ok := m.Find("26.3")
	if !ok {
		t.Fatal("Find(26.3) not found")
	}
	if v.SHA1 != "bc098d111a72e9f6178801544a42099bdfbb0cf2" || !strings.HasSuffix(v.URL, "/26.3.json") || v.Type != "release" {
		t.Fatalf("Find(26.3) = %+v", v)
	}
	if _, ok := m.Find("26.9"); ok {
		t.Fatal("Find(26.9) must not be found")
	}
}

func TestParseManifestWithoutLatestReleaseFails(t *testing.T) {
	if _, err := ParseManifest([]byte(`{"latest":{},"versions":[]}`)); err == nil {
		t.Fatal("a manifest naming no latest release must be an error")
	}
}

// TestServerDownloadChecksTheVersionJSON: the version json must hash to the
// sha1 the manifest lists for it before its server download is trusted.
func TestServerDownloadChecksTheVersionJSON(t *testing.T) {
	vj := []byte(`{"id":"26.3","downloads":{"server":{"sha1":"33680f5f2ac32864d6d7cf5e56a705fdb3e05f4c","size":62294556,"url":"https://piston-data.mojang.com/v1/objects/33680f5f2ac32864d6d7cf5e56a705fdb3e05f4c/server.jar"}}}`)
	v := Version{ID: "26.3", SHA1: SHA1Hex(vj)}

	sha, url, err := ServerDownload(v, vj)
	if err != nil {
		t.Fatalf("ServerDownload: %v", err)
	}
	if sha != "33680f5f2ac32864d6d7cf5e56a705fdb3e05f4c" || !strings.HasSuffix(url, "/server.jar") {
		t.Fatalf("ServerDownload = %s, %s", sha, url)
	}

	tampered := bytes.Replace(vj, []byte("33680f5f"), []byte("00000000"), 1)
	if _, _, err := ServerDownload(v, tampered); err == nil || !strings.Contains(err.Error(), "sha1") {
		t.Fatalf("a version json that does not match the manifest's sha1 must be refused, got %v", err)
	}

	noServer := []byte(`{"id":"26.3","downloads":{"client":{"sha1":"x","url":"y"}}}`)
	if _, _, err := ServerDownload(Version{ID: "26.3", SHA1: SHA1Hex(noServer)}, noServer); err == nil {
		t.Fatal("a version json without a server download must be an error")
	}
}

// jar builds an in-memory zip holding version.json with body, the way Mojang's
// server jar carries it at its root.
func jar(t *testing.T, versionJSON string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if versionJSON != "" {
		w, err := zw.Create("version.json")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(versionJSON))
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

func TestJarProtocol(t *testing.T) {
	proto, id, err := JarProtocol(jar(t, `{"id":"26.3","name":"26.3","protocol_version":777,"stable":true}`))
	if err != nil {
		t.Fatalf("JarProtocol: %v", err)
	}
	if proto != 777 || id != "26.3" {
		t.Fatalf("got (%d, %q), want (777, \"26.3\")", proto, id)
	}
	if _, _, err := JarProtocol(jar(t, "")); err == nil {
		t.Fatal("a jar without version.json must be an error")
	}
	if _, _, err := JarProtocol(jar(t, `{"id":"26.3"}`)); err == nil {
		t.Fatal("a version.json without protocol_version must be an error, not protocol 0")
	}
}
