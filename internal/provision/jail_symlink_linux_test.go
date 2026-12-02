//go:build linux

// Symlink-jail acceptance tests (finding sec-01 / rest:sec-01, batch B01).
//
// The game container runs as uid 1000 with /data bind-mounted writable, and a
// tenant's own jar executes arbitrary code there — so a tenant can plant a
// symlink at any of the fixed paths this package's root-owned writers/readers
// touch on every start and wake. Before the jail, those os.ReadFile/os.WriteFile/
// os.MkdirAll calls followed such a symlink out of <dataRoot>/<id>, into another
// tenant's dir or the control-plane/agent filesystem (docker.sock, .env.prod).
//
// These are linux-only: they plant real symlinks (needs no privilege on Linux,
// needs admin on Windows) and the prod/agent boxes are Linux. Run them with:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  env GOFLAGS=-p=2 go test -count=1 ./internal/provision/ -run TestJail -v
//
// Against the pre-jail code every escape row FAILS (the writer follows the
// symlink and the external canary is read or overwritten); with the jail they
// pass because os.Root refuses any component that escapes the data dir.
package provision

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	"mchost/internal/store"
)

const jailCanary = "SECRET_CANARY_DO_NOT_EXFILTRATE"

// jailDirs makes an isolated data dir plus a sibling "outside" dir that stands
// in for another tenant / the control-plane filesystem. Both live under one
// t.TempDir() so nothing leaks into the real tree.
func jailDirs(t *testing.T) (dataDir, outside string) {
	t.Helper()
	base := t.TempDir()
	dataDir = filepath.Join(base, "attacker")
	outside = filepath.Join(base, "outside")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	return dataDir, outside
}

// symlink creates target<-link and fails the test if it cannot.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

// writeFile writes content to path (creating parents) and fails the test on error.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// dataDirContains reports whether any regular file anywhere under dataDir holds
// the canary — i.e. a secret from outside the jail was copied in.
func dataDirContains(t *testing.T, dataDir, needle string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(dataDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		// Read the target of the link, not through it: we only care about
		// regular files that actually live inside the jail.
		fi, lerr := os.Lstat(p)
		if lerr != nil || fi.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr == nil && strings.Contains(string(b), needle) {
			found = true
		}
		return nil
	})
	return found
}

const (
	paperManifestJSON  = `{"files":["paper-1.21.11-132.jar"],"minecraftVersion":"1.21.11","build":132,"customDownloadUrl":null}`
	purpurManifestJSON = `{"files":["purpur-1.21.11-2345.jar"],"minecraftVersion":"1.21.11","build":"2345","customDownloadUrl":null}`
)

// TestJailRefusesSymlinkEscapes is the table the acceptance criteria asks for: a
// symlink on every fixed path this batch jails, and on a parent component, must
// be refused with nothing read from or written outside the data dir. Each row
// exercises one writer/reader; `escaped` reports whether the op FOLLOWED the
// link out of the jail (the vulnerability — a correct impl returns false).
func TestJailRefusesSymlinkEscapes(t *testing.T) {
	paper := store.Server{Type: "PAPER", Version: "1.21.11"}
	purpur := store.Server{Type: "PURPUR", Version: "1.21.11"}
	proxyCfg := Config{ProxyProtocolToBackend: true}

	cases := []struct {
		name string
		// plant sets up the trap and returns an external file whose bytes must
		// stay intact after the op (or "" when there is none to check).
		plant func(t *testing.T, dataDir, outside string) (external string)
		// escaped runs the root-side op and reports whether it escaped the jail.
		escaped func(dataDir string) bool
		// absent lists paths (relative to outside) that the op would create if
		// its write followed the link; none may exist afterwards. The op's error
		// alone is no proof: run as a non-root uid (CI), the jailed Lchown can
		// fail AFTER an escaping write and still make the op return an error.
		absent []string
		// leak returns out-of-jail content, beyond jailCanary, that must never
		// be copied into the data dir (nil when jailCanary already covers it).
		leak func(t *testing.T) string
	}{
		{
			name: "accepts-transfers: server.properties -> relative ../ escape",
			plant: func(t *testing.T, dataDir, outside string) string {
				secret := filepath.Join(outside, "secret.txt")
				writeFile(t, secret, "level-name="+jailCanary+"\n")
				symlink(t, filepath.Join("..", "outside", "secret.txt"), filepath.Join(dataDir, "server.properties"))
				return secret
			},
			escaped: func(dataDir string) bool { return writeAcceptsTransfers(paper, dataDir) == nil },
		},
		{
			name: "accepts-transfers: server.properties -> /proc/self/environ (absolute)",
			plant: func(t *testing.T, dataDir, outside string) string {
				symlink(t, "/proc/self/environ", filepath.Join(dataDir, "server.properties"))
				return ""
			},
			escaped: func(dataDir string) bool { return writeAcceptsTransfers(paper, dataDir) == nil },
			leak:    environNeedle,
		},
		{
			name: "proxy-protocol: .mchost-patches parent dir -> escape",
			plant: func(t *testing.T, dataDir, outside string) string {
				victimDir := filepath.Join(outside, "victimplugins")
				if err := os.MkdirAll(victimDir, 0o755); err != nil {
					t.Fatal(err)
				}
				symlink(t, victimDir, filepath.Join(dataDir, ".mchost-patches"))
				return ""
			},
			escaped: func(dataDir string) bool { return writeProxyProtocolPatch(proxyCfg, paper, dataDir) == nil },
			absent:  []string{filepath.Join("victimplugins", "proxy-protocol.json")},
		},
		{
			name: "proxy-protocol: .mchost-patches/proxy-protocol.json final component -> escape",
			plant: func(t *testing.T, dataDir, outside string) string {
				// A REAL patch dir inside; only the final component is booby-trapped.
				if err := os.MkdirAll(filepath.Join(dataDir, ".mchost-patches"), 0o755); err != nil {
					t.Fatal(err)
				}
				symlink(t, filepath.Join("..", "..", "outside", "pp.json"), filepath.Join(dataDir, ".mchost-patches", "proxy-protocol.json"))
				return ""
			},
			escaped: func(dataDir string) bool { return writeProxyProtocolPatch(proxyCfg, paper, dataDir) == nil },
			absent:  []string{"pp.json"},
		},
		{
			name: "read-level-name: server.properties -> escape",
			plant: func(t *testing.T, dataDir, outside string) string {
				secret := filepath.Join(outside, "server.properties")
				writeFile(t, secret, "level-name="+jailCanary+"\n")
				symlink(t, secret, filepath.Join(dataDir, "server.properties"))
				return secret
			},
			escaped: func(dataDir string) bool {
				got, err := ReadLevelName(dataDir)
				return err == nil || got == jailCanary
			},
		},
		{
			name: "read-installed paper: .papermc-manifest.json -> relative ../ escape",
			plant: func(t *testing.T, dataDir, outside string) string {
				// Real jar inside so the ONLY gate is whether the manifest read is jailed.
				writeFile(t, filepath.Join(dataDir, "paper-1.21.11-132.jar"), "jar")
				writeFile(t, filepath.Join(outside, "manifest.json"), paperManifestJSON)
				symlink(t, filepath.Join("..", "outside", "manifest.json"), filepath.Join(dataDir, ".papermc-manifest.json"))
				return ""
			},
			escaped: func(dataDir string) bool { return ReadInstalled(dataDir, paper, "1.21.11") != nil },
		},
		{
			name: "read-installed purpur: .purpur-manifest.json -> escape",
			plant: func(t *testing.T, dataDir, outside string) string {
				writeFile(t, filepath.Join(dataDir, "purpur-1.21.11-2345.jar"), "jar")
				writeFile(t, filepath.Join(outside, "pmanifest.json"), purpurManifestJSON)
				symlink(t, filepath.Join("..", "outside", "pmanifest.json"), filepath.Join(dataDir, ".purpur-manifest.json"))
				return ""
			},
			escaped: func(dataDir string) bool { return ReadInstalled(dataDir, purpur, "1.21.11") != nil },
		},
		{
			name: "read-installed paper: jar Stat path -> escape",
			plant: func(t *testing.T, dataDir, outside string) string {
				// Real manifest inside; the jar it names is a symlink escaping the jail.
				writeFile(t, filepath.Join(dataDir, ".papermc-manifest.json"), paperManifestJSON)
				writeFile(t, filepath.Join(outside, "realjar"), "jar")
				symlink(t, filepath.Join("..", "outside", "realjar"), filepath.Join(dataDir, "paper-1.21.11-132.jar"))
				return ""
			},
			escaped: func(dataDir string) bool { return ReadInstalled(dataDir, paper, "1.21.11") != nil },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, outside := jailDirs(t)
			external := tc.plant(t, dataDir, outside)
			before := snapshotTree(t, outside)
			if tc.escaped(dataDir) {
				t.Fatal("op followed the symlink out of the jail instead of refusing it")
			}
			if dataDirContains(t, dataDir, jailCanary) {
				t.Fatal("an out-of-jail secret was copied into the data dir")
			}
			if external != "" {
				if b, err := os.ReadFile(external); err != nil || !strings.Contains(string(b), jailCanary) {
					t.Fatalf("the external file was disturbed: err=%v", err)
				}
			}
			for _, rel := range tc.absent {
				if _, err := os.Lstat(filepath.Join(outside, rel)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the op created %s outside the data dir (lstat err=%v)", rel, err)
				}
			}
			if diff := diffTrees(before, snapshotTree(t, outside)); diff != "" {
				t.Fatalf("the op changed the tree outside the data dir:\n%s", diff)
			}
			if tc.leak != nil {
				if needle := tc.leak(t); dataDirContains(t, dataDir, needle) {
					t.Fatalf("out-of-jail content %q was copied into the data dir", needle)
				}
			}
		})
	}
}

// environNeedle returns the longest entry of this process's /proc/self/environ,
// for the row that links server.properties there. That file serves the
// exec-time environment block, which os.Setenv/t.Setenv never rewrite (checked
// on golang:1.25 with cgo on and off), so jailCanary can never appear in it and
// the copy-in check above is vacuous for that row. An entry the kernel really
// serves at that path is the honest needle.
func environNeedle(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("/proc/self/environ")
	if err != nil {
		t.Fatalf("read /proc/self/environ: %v", err)
	}
	needle := ""
	for _, kv := range strings.Split(string(b), "\x00") {
		if len(kv) > len(needle) {
			needle = kv
		}
	}
	if needle == "" {
		t.Fatal("/proc/self/environ is empty: no needle for the copy-in check")
	}
	return needle
}

// treeEntry is everything observable about one entry under a directory: type
// and permission bits, owner, and the bytes of a regular file or the target of
// a symlink.
type treeEntry struct {
	mode     os.FileMode
	uid, gid uint32
	content  string
}

// snapshotTree records every entry under dir without following symlinks, so a
// before/after comparison catches anything an op created, removed, rewrote,
// chmod'ed or chown'ed outside the data dir. The acceptance criterion is
// "nothing outside dataDir changed", which an op's error alone cannot prove.
func snapshotTree(t *testing.T, dir string) map[string]treeEntry {
	t.Helper()
	out := map[string]treeEntry{}
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		e := treeEntry{mode: fi.Mode()}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			e.uid, e.gid = st.Uid, st.Gid
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			if e.content, err = os.Readlink(p); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.content = string(b)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		out[rel] = e
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", dir, err)
	}
	return out
}

// diffTrees describes how after differs from before, one sorted line per
// created, removed or changed entry ("" when the trees are identical).
func diffTrees(before, after map[string]treeEntry) string {
	var lines []string
	for p, a := range after {
		b, ok := before[p]
		switch {
		case !ok:
			lines = append(lines, "created "+p)
		case a != b:
			lines = append(lines, fmt.Sprintf("changed %s: %+v -> %+v", p, b, a))
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			lines = append(lines, "removed "+p)
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// TestJailAcceptsTransfersIgnoresSymlinkedTempName: the pre-jail writer used a
// PREDICTABLE temp name (server.properties.tmp), so a tenant could plant it as a
// symlink and have our root write go through it. The jail now uses an
// unpredictable O_EXCL temp name, so a planted server.properties.tmp is simply
// ignored. server.properties itself is a normal (attacker-authored) file here so
// the writer proceeds to the temp+rename step; the external file must be left
// untouched. This asserts a different invariant from the escape table above
// (unpredictable temp, not path confinement), so it stays a separate case.
func TestJailAcceptsTransfersIgnoresSymlinkedTempName(t *testing.T) {
	dataDir, outside := jailDirs(t)
	victim := filepath.Join(outside, "victim.jar")
	writeFile(t, victim, jailCanary)
	writeFile(t, filepath.Join(dataDir, "server.properties"), "motd=hi\naccepts-transfers=false\n")
	symlink(t, victim, filepath.Join(dataDir, "server.properties.tmp"))

	if err := writeAcceptsTransfers(store.Server{Type: "PAPER", Version: "1.21.11"}, dataDir); err != nil {
		t.Fatalf("writeAcceptsTransfers: %v", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != jailCanary {
		t.Fatalf("the writer wrote through the predictable temp-name symlink into an out-of-jail file:\n%s", b)
	}
	// The real properties file inside the jail did get the flag.
	b, err := os.ReadFile(filepath.Join(dataDir, "server.properties"))
	if err != nil || !strings.Contains(string(b), "accepts-transfers=true") {
		t.Fatalf("in-jail server.properties not updated: err=%v content=%q", err, b)
	}
}

// TestJailFollowsInDirSymlink is the counterpart of the escape table: a symlink
// that resolves WITHIN the data dir must still be followed, so a tenant's own
// in-dir link keeps working and the jail is confinement, not a blanket
// symlink ban.
func TestJailFollowsInDirSymlink(t *testing.T) {
	dataDir, _ := jailDirs(t)
	writeFile(t, filepath.Join(dataDir, "real.properties"), "motd=hi\naccepts-transfers=false\n")
	symlink(t, "real.properties", filepath.Join(dataDir, "server.properties"))

	if err := writeAcceptsTransfers(store.Server{Type: "PAPER", Version: "1.21.11"}, dataDir); err != nil {
		t.Fatalf("writeAcceptsTransfers refused an in-jail symlink: %v", err)
	}
	// The write lands inside the jail (rename replaces the link with a regular
	// file carrying the enforced flag).
	b, err := os.ReadFile(filepath.Join(dataDir, "server.properties"))
	if err != nil || !strings.Contains(string(b), "accepts-transfers=true") {
		t.Fatalf("in-jail symlinked properties not updated: err=%v content=%q", err, b)
	}
}
