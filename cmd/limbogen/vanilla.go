package main

// First-party packet ids: Mojang's own server jar, run through its own data
// generator.
//
// minecraft-data (the source for protocols 766..774) lags Mojang's releases —
// on 2026-09-23 it had pc/26.1 but nothing for 26.2 or 26.3 — so from protocol
// 775 (26.1) on the packet ids come from the vanilla server jar, which exists
// the day a version ships. Every such jar ships a
// data generator; `--reports` writes generated/reports/packets.json, which maps
// each state/direction's packet names (minecraft:login, minecraft:keep_alive,
// ...) to the ids that exact jar speaks. The jar is fetched from Mojang's own
// piston-meta manifest and checked three ways before anything is read from it:
// the version json against the manifest's sha1, the jar against the version
// json's sha1 (and against the sha1 pinned in versionTable), and the protocol
// number inside the jar's version.json against the protocol being generated.
//
// The report exists only in newer jars — the 1.20.6 data generator does not
// write packets.json — which is why the older protocols keep their
// minecraft-data source.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"mchost/internal/limbo/piston"
)

// pistonManifestURL is Mojang's launcher manifest: every Minecraft version id,
// with the url and sha1 of its version json.
const pistonManifestURL = piston.ManifestURL

// packetsReport is generated/reports/packets.json:
// state ("login"/"configuration"/"play") -> direction ("clientbound"/
// "serverbound") -> packet name ("minecraft:login") -> {protocol_id}.
type packetsReport map[string]map[string]map[string]reportEntry

type reportEntry struct {
	ProtocolID *int `json:"protocol_id"`
}

// parsePacketsReport decodes packets.json. An entry without protocol_id is a
// change in the report's format, so it is an error rather than packet id 0.
func parsePacketsReport(b []byte) (packetsReport, error) {
	var rep packetsReport
	if err := json.Unmarshal(b, &rep); err != nil {
		return nil, fmt.Errorf("parse packets.json: %w", err)
	}
	for state, dirs := range rep {
		for dir, packets := range dirs {
			for name, e := range packets {
				if e.ProtocolID == nil {
					return nil, fmt.Errorf("packets.json: %s %s %s has no protocol_id", state, dir, name)
				}
			}
		}
	}
	return rep, nil
}

// reportDirection maps packetTable's minecraft-data direction names onto the
// report's.
var reportDirection = map[string]string{"toClient": "clientbound", "toServer": "serverbound"}

// resolveReportPacketID looks up ref's packet id in a vanilla report. A missing
// name fails with every name that IS present in that state and direction, so a
// Mojang rename surfaces as a readable error instead of a guess.
func resolveReportPacketID(rep packetsReport, ref packetRef) (int, error) {
	dir, ok := reportDirection[ref.Direction]
	if !ok {
		return 0, fmt.Errorf("field %s: unknown direction %q", ref.Field, ref.Direction)
	}
	packets := rep[ref.State][dir]
	if e, ok := packets[ref.MojangName]; ok {
		return *e.ProtocolID, nil
	}
	avail := make([]string, 0, len(packets))
	for name := range packets {
		avail = append(avail, name)
	}
	sort.Strings(avail)
	return 0, fmt.Errorf("field %s: packet %q not found in the report's %s %s; available: %s",
		ref.Field, ref.MojangName, ref.State, dir, strings.Join(avail, ", "))
}

// fetchServerJar downloads mcVersion's server jar through Mojang's manifest and
// returns its path in the download cache, after checking: the version json's
// sha1 against the manifest, the jar's sha1 against the version json, the
// jar's sha1 against pinnedSHA1 (when set), and the jar's own protocol number
// against wantProto.
//
// The manifest itself is fetched fresh on every run — it is the one file that
// changes over time. Version jsons and jars live at sha1-addressed urls, so
// caching them forever is safe.
func fetchServerJar(client *http.Client, cacheDir, manifestURL, mcVersion, pinnedSHA1 string, wantProto int) (string, error) {
	mb, err := doFetch(client, manifestURL)
	if err != nil {
		return "", fmt.Errorf("fetch version manifest: %w", err)
	}
	manifest, err := piston.ParseManifest(mb)
	if err != nil {
		return "", err
	}
	v, ok := manifest.Find(mcVersion)
	if !ok {
		return "", fmt.Errorf("version %q is not in Mojang's manifest", mcVersion)
	}

	vjb, err := fetchCached(client, cacheDir, v.URL)
	if err != nil {
		return "", fmt.Errorf("fetch %s version json: %w", mcVersion, err)
	}
	jarSHA1, jarURL, err := piston.ServerDownload(v, vjb)
	if err != nil {
		return "", err
	}
	if pinnedSHA1 != "" && jarSHA1 != pinnedSHA1 {
		return "", fmt.Errorf("%s server jar is %s per Mojang, but versionTable pins %s", mcVersion, jarSHA1, pinnedSHA1)
	}

	jar, err := fetchCached(client, cacheDir, jarURL)
	if err != nil {
		return "", fmt.Errorf("fetch %s server jar: %w", mcVersion, err)
	}
	if got := piston.SHA1Hex(jar); got != jarSHA1 {
		return "", fmt.Errorf("%s server jar sha1 %s, version json says %s", mcVersion, got, jarSHA1)
	}
	proto, id, err := piston.JarProtocol(jar)
	if err != nil {
		return "", fmt.Errorf("%s: %w", mcVersion, err)
	}
	if proto != wantProto {
		return "", fmt.Errorf("%s server jar (version.json id %q) speaks protocol %d, not %d", mcVersion, id, proto, wantProto)
	}
	return cachePathFor(cacheDir, jarURL)
}

// runDataGenerator runs the jar's own data generator with --reports inside
// workDir (the bundler unpacks its libraries next to it) and returns the path
// of generated/reports/packets.json. A report already present in workDir is
// reused: workDir is keyed by the jar's sha1, so it can only hold that jar's
// output.
func runDataGenerator(javaBin, jarPath, workDir string) (string, error) {
	report := filepath.Join(workDir, "generated", "reports", "packets.json")
	if _, err := os.Stat(report); err == nil {
		return report, nil
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return "", err
	}
	absJar, err := filepath.Abs(jarPath)
	if err != nil {
		return "", err
	}
	cmd := exec.Command(javaBin, "-DbundlerMainClass=net.minecraft.data.Main", "-jar", absJar, "--reports")
	cmd.Dir = workDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("data generator (%s --reports) failed: %v: %s", absJar, err, tail(out, 600))
	}
	if _, err := os.Stat(report); err != nil {
		return "", fmt.Errorf("data generator ran but wrote no packets.json (this jar predates the packets report?): %s", tail(out, 300))
	}
	return report, nil
}

// vanillaPacketIDs resolves every packetTable field for one protocol from the
// vanilla server jar's own report, in packetTable order.
func vanillaPacketIDs(client *http.Client, cacheDir, javaBin string, proto int, vi versionInfo) ([]int, error) {
	if len(vi.ServerJarSHA1) != 40 {
		// The pin is what makes a re-run reproduce the same first-party input,
		// and it keys the data-generator work dir below.
		return nil, fmt.Errorf("%s: versionTable must pin the server jar sha1 for a vanilla-sourced protocol", vi.MCVersion)
	}
	jarPath, err := fetchServerJar(client, cacheDir, pistonManifestURL, vi.MCVersion, vi.ServerJarSHA1, proto)
	if err != nil {
		return nil, err
	}
	reportPath, err := runDataGenerator(javaBin, jarPath, filepath.Join(cacheDir, "datagen", vi.ServerJarSHA1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", vi.MCVersion, err)
	}
	b, err := os.ReadFile(reportPath)
	if err != nil {
		return nil, err
	}
	rep, err := parsePacketsReport(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", vi.MCVersion, err)
	}
	ids := make([]int, len(packetTable))
	for i, ref := range packetTable {
		id, err := resolveReportPacketID(rep, ref)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", vi.MCVersion, err)
		}
		ids[i] = id
	}
	return ids, nil
}
