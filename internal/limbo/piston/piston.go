// Package piston reads Mojang's own release metadata: the launcher's version
// manifest on piston-meta, each version's json, and the version.json inside a
// server jar from piston-data. It is the first-party answer to "what is the
// newest Minecraft release" and "which protocol does it speak", shared by
// cmd/limbogen (building the wake-limbo tables) and cmd/limbofresh (noticing
// that a newer release than the limbo speaks is out).
//
// It only parses and verifies bytes; fetching them is the caller's (limbogen
// caches downloads, limbofresh does not).
package piston

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ManifestURL is Mojang's launcher manifest: the newest release and snapshot,
// and every version id with the url and sha1 of its version json.
const ManifestURL = "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json"

// Manifest is version_manifest_v2.json.
type Manifest struct {
	Latest struct {
		Release  string `json:"release"`
		Snapshot string `json:"snapshot"`
	} `json:"latest"`
	Versions []Version `json:"versions"`
}

// Version is one manifest entry.
type Version struct {
	ID   string `json:"id"`
	Type string `json:"type"` // "release", "snapshot", ...
	URL  string `json:"url"`  // the version json
	SHA1 string `json:"sha1"` // of the version json
}

// ParseManifest decodes the manifest. One that names no latest release is an
// error: nothing downstream can be decided from it.
func ParseManifest(b []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse version manifest: %w", err)
	}
	if m.Latest.Release == "" {
		return Manifest{}, errors.New("version manifest names no latest release")
	}
	return m, nil
}

// Find returns the entry for version id.
func (m Manifest) Find(id string) (Version, bool) {
	for _, v := range m.Versions {
		if v.ID == id {
			return v, true
		}
	}
	return Version{}, false
}

// ServerDownload checks that versionJSON is the one the manifest entry v lists
// (by sha1) and returns its server jar's sha1 and url.
func ServerDownload(v Version, versionJSON []byte) (sha1Hex, url string, err error) {
	if got := SHA1Hex(versionJSON); got != v.SHA1 {
		return "", "", fmt.Errorf("%s version json sha1 %s, manifest says %s", v.ID, got, v.SHA1)
	}
	var vj struct {
		Downloads struct {
			Server struct {
				SHA1 string `json:"sha1"`
				URL  string `json:"url"`
			} `json:"server"`
		} `json:"downloads"`
	}
	if err := json.Unmarshal(versionJSON, &vj); err != nil {
		return "", "", fmt.Errorf("parse %s version json: %w", v.ID, err)
	}
	srv := vj.Downloads.Server
	if srv.URL == "" || srv.SHA1 == "" {
		return "", "", fmt.Errorf("%s version json has no server download", v.ID)
	}
	return srv.SHA1, srv.URL, nil
}

// JarProtocol reads version.json from a Minecraft server jar (Mojang's bundler
// jar carries it at its root) and returns its protocol_version and id.
func JarProtocol(jar []byte) (int, string, error) {
	zr, err := zip.NewReader(bytes.NewReader(jar), int64(len(jar)))
	if err != nil {
		return 0, "", fmt.Errorf("open server jar: %w", err)
	}
	f, err := zr.Open("version.json")
	if err != nil {
		return 0, "", fmt.Errorf("server jar has no version.json: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return 0, "", fmt.Errorf("read version.json: %w", err)
	}
	var v struct {
		ID              string `json:"id"`
		ProtocolVersion *int   `json:"protocol_version"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return 0, "", fmt.Errorf("parse version.json: %w", err)
	}
	if v.ProtocolVersion == nil {
		return 0, "", fmt.Errorf("version.json of %q has no protocol_version", v.ID)
	}
	return *v.ProtocolVersion, v.ID, nil
}

// SHA1Hex is the lowercase hex sha1 of b, the form Mojang's metadata uses.
func SHA1Hex(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}
