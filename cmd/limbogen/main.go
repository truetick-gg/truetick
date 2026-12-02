// Command limbogen fetches authoritative per-version Minecraft protocol and
// registry data and emits internal/limbo/gen: a packet id table and pre-framed
// configuration-state packet blobs for the wake-limbo synthetic dimension
// (internal/limbo). This is a `buf generate`-class dev-machine tool — it needs
// network access, Docker, and (for protocols 775+) a Java 25 runtime, and is
// run by hand whenever a new Minecraft protocol version needs support, not by
// CI. Adding a protocol captures only that protocol and carries every other one
// over unchanged (existing.go):
//
//	go run ./cmd/limbogen -out internal/limbo/gen -protocols 778
//
// A new protocol can change packet LAYOUTS, not just ids (26.x changed four).
// Before promoting it in gen.Supported, add it there locally, dump what the
// engine sends and decode it with Mojang's own codecs (codeccheck.go):
//
//	LIMBO_WIRE_DUMP=<dir> go test ./internal/limbo -run TestWalkEverySupportedProtocol -count=1
//	go run ./cmd/limbogen -codeccheck <dir> -protocols 778
//
// Sources, per protocol (versionTable says which one each protocol uses):
//   - Packet ids, 766..774: PrismarineJS/minecraft-data's
//     data/pc/<mcdataVer>/protocol.json (packetTable's MCName column).
//   - Packet ids, 775+: Mojang's own server jar, sha1-verified against
//     piston-meta and pinned in versionTable, run through its own data
//     generator (--reports -> packets.json; packetTable's MojangName column).
//     minecraft-data lags the releases — on 2026-09-23 it had 26.1 but not
//     26.2 or 26.3 — while the jar exists the day a version ships (vanilla.go).
//   - Registries: CAPTURED from a real Paper server of each version (capture.go):
//     limbogen boots it in Docker, walks its configuration phase as a client
//     that knows no packs, and records the Registry Data packets verbatim.
//
// All downloads are cached on disk under -cache so repeat runs are fast and
// (once warm) work offline — except Mojang's version manifest, which is read
// fresh every run.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// pinnedProtocol is the one protocol version wake-limbo's live QA (Task E8)
// is gated on. limbogen treats it specially: if fetching/converting it
// fails, the whole run is BLOCKED (nonzero exit) rather than silently
// dropping it like any other version.
const pinnedProtocol = 769

// ---------------------------------------------------------------------------
// Version table
// ---------------------------------------------------------------------------

// idSource says where a protocol's packet ids come from.
type idSource int

const (
	// sourceMinecraftData: PrismarineJS/minecraft-data's pc/<MCDataVer>/protocol.json.
	sourceMinecraftData idSource = iota
	// sourceVanillaReport: the data-generator report of Mojang's own server jar
	// (vanilla.go), for 775 on: minecraft-data lags the releases, the jar does
	// not.
	sourceVanillaReport
)

// versionInfo pins one protocol number to what is needed to build it: the
// Minecraft version (the Paper server limbogen boots for the capture, and the
// Mojang version id for vanilla-sourced ids), where the packet ids come from,
// and — per source — the minecraft-data directory that holds protocol.json
// (usually the same string as MCVersion, but minecraft-data does not keep a
// pc/<dir> for every patch release) or the sha1 of the Mojang server jar the
// ids were generated from.
type versionInfo struct {
	MCVersion     string
	Source        idSource
	MCDataVer     string // sourceMinecraftData only
	ServerJarSHA1 string // sourceVanillaReport only: piston-data server.jar sha1
}

// versionTable maps protocol number -> versionInfo.
//
// 766..774 were hand-reviewed from PrismarineJS/minecraft-data's
// data/pc/common/protocolVersions.json (protocol number -> Minecraft version)
// cross-referenced with data/dataPaths.json (Minecraft version -> the pc/<dir>
// that actually holds protocol.json for it), both fetched 2026-07-14. 766
// (1.20.5) is the first protocol with the configuration state / network-NBT
// registries wake-limbo needs.
//
// 775..777 are Mojang's year-numbered releases. minecraft-data lags them: its
// data/dataPaths.json had pc/26.1 (775) but nothing for 26.2 or 26.3 on
// 2026-09-23, so these take their ids from Mojang's own jar instead (for 775,
// cross-checked: all 22 packetTable ids equal minecraft-data's pc/26.1). Their
// protocol numbers were read out of each release's own server jar
// (version.json protocol_version, 2026-09-23) and every jar sha1 below matches
// the one in Mojang's version json; limbogen re-checks all of that on every run
// (fetchServerJar), so a wrong row here fails loudly instead of generating a
// mislabeled table.
//
// Where one protocol number covers more than one Minecraft release (e.g. 768
// covers both 1.21.2 and 1.21.3, 775 covers 26.1, 26.1.1 and 26.1.2),
// MCVersion points at the later patch; the packet ids and network-synced
// registries are wire-identical within one protocol number by definition
// (26.1 and 26.1.2's reports give identical ids for every packetTable field).
// For 775 that is also the only choice: Paper has no plain "26.1" build.
var versionTable = map[int]versionInfo{
	766: {MCVersion: "1.20.6", MCDataVer: "1.20.5"}, // 1.20.5 & 1.20.6; minecraft-data has no pc/1.20.6, protocol.json lives under pc/1.20.5
	767: {MCVersion: "1.21.1", MCDataVer: "1.21.1"}, // 1.21 & 1.21.1
	768: {MCVersion: "1.21.3", MCDataVer: "1.21.3"}, // 1.21.2 & 1.21.3; minecraft-data has no pc/1.21.2
	769: {MCVersion: "1.21.4", MCDataVer: "1.21.4"}, // pinned QA protocol (Task E8)
	770: {MCVersion: "1.21.5", MCDataVer: "1.21.5"}, // "Happy Ghast" update
	771: {MCVersion: "1.21.6", MCDataVer: "1.21.6"},
	772: {MCVersion: "1.21.8", MCDataVer: "1.21.8"},  // 1.21.7 & 1.21.8; minecraft-data has no pc/1.21.7
	773: {MCVersion: "1.21.10", MCDataVer: "1.21.9"}, // 1.21.9 & 1.21.10; minecraft-data has no pc/1.21.10, protocol.json lives under pc/1.21.9
	774: {MCVersion: "1.21.11", MCDataVer: "1.21.11"},
	775: {MCVersion: "26.1.2", Source: sourceVanillaReport, ServerJarSHA1: "97ccd4c0ed3f81bbb7bfacddd1090b0c56f9bc51"}, // 26.1, 26.1.1 & 26.1.2
	776: {MCVersion: "26.2", Source: sourceVanillaReport, ServerJarSHA1: "823e2250d24b3ddac457a60c92a6a941943fcd6a"},
	777: {MCVersion: "26.3", Source: sourceVanillaReport, ServerJarSHA1: "33680f5f2ac32864d6d7cf5e56a705fdb3e05f4c"}, // Paper: alpha builds only as of 2026-09-23
}

// defaultProtocols is the full set limbogen knows how to build, in ascending
// order; it is the default for -protocols. Running with it re-captures every
// protocol — which reorders bytes in blobs that already passed live QA (see
// existing.go) — so to add a protocol, pass just that one.
var defaultProtocols = []int{766, 767, 768, 769, 770, 771, 772, 773, 774, 775, 776, 777}

// ---------------------------------------------------------------------------
// Packet id table
// ---------------------------------------------------------------------------

// packetRef names one gen.PacketIDs field and where to find its id: state
// ("login"/"configuration"/"play"), direction ("toClient"/"toServer"), the
// packet's name in a minecraft-data protocol.json mapper (MCName), and its
// name in Mojang's own data-generator report (MojangName).
type packetRef struct {
	Field      string
	State      string
	Direction  string
	MCName     string
	MojangName string
}

// packetTable is OUR PacketIDs field -> the packet's name in each source.
//
// MCName was verified by hand against protocol.json for every minecraft-data
// protocol in versionTable (766..774): none of these names drift across that
// range. MojangName is the vanilla report's name; checked 2026-09-23 against
// the reports of 1.21.11 (where it reproduces every id in the committed 774
// table), 26.1, 26.1.2, 26.2 and 26.3. If a future protocol renames or drops a
// packet, resolution fails loudly with the list of names that ARE present
// rather than guessing.
//
// Field order here is the field order emitted into PacketIDs (gen.go) and
// ids_gen.go's map literal.
var packetTable = []packetRef{
	// clientbound
	{"LoginSuccess", "login", "toClient", "success", "minecraft:login_finished"},
	{"CfgSelectKnownPacks", "configuration", "toClient", "select_known_packs", "minecraft:select_known_packs"},
	{"CfgRegistryData", "configuration", "toClient", "registry_data", "minecraft:registry_data"},
	{"CfgFinish", "configuration", "toClient", "finish_configuration", "minecraft:finish_configuration"},
	{"PlayLogin", "play", "toClient", "login", "minecraft:login"},
	{"PlayGameEvent", "play", "toClient", "game_state_change", "minecraft:game_event"},
	{"PlayChunkCenter", "play", "toClient", "update_view_position", "minecraft:set_chunk_cache_center"}, // wiki "Set Center Chunk"; mcdata kept the older name
	{"PlayChunkData", "play", "toClient", "map_chunk", "minecraft:level_chunk_with_light"},              // wiki "Chunk Data and Update Light"
	{"PlaySyncPos", "play", "toClient", "position", "minecraft:player_position"},                        // wiki "Synchronize Player Position"
	{"PlayTitle", "play", "toClient", "set_title_text", "minecraft:set_title_text"},
	{"PlaySubtitle", "play", "toClient", "set_title_subtitle", "minecraft:set_subtitle_text"},
	{"PlayActionBar", "play", "toClient", "action_bar", "minecraft:set_action_bar_text"},
	{"PlayBossBar", "play", "toClient", "boss_bar", "minecraft:boss_event"},
	{"PlayKeepAlive", "play", "toClient", "keep_alive", "minecraft:keep_alive"},
	{"PlaySound", "play", "toClient", "sound_effect", "minecraft:sound"},
	{"PlayDisconnect", "play", "toClient", "kick_disconnect", "minecraft:disconnect"}, // play-state disconnect, not login/configuration's own
	{"PlayTransfer", "play", "toClient", "transfer", "minecraft:transfer"},
	// serverbound
	{"SbLoginStart", "login", "toServer", "login_start", "minecraft:hello"},
	{"SbLoginAck", "login", "toServer", "login_acknowledged", "minecraft:login_acknowledged"},
	{"SbCfgKnownPacks", "configuration", "toServer", "select_known_packs", "minecraft:select_known_packs"},
	{"SbCfgFinishAck", "configuration", "toServer", "finish_configuration", "minecraft:finish_configuration"},
	{"SbPlayKeepAlive", "play", "toServer", "keep_alive", "minecraft:keep_alive"},
}

// fieldIndex maps a PacketIDs field name to its position in packetTable (and
// therefore in a resolved []int of ids), built once at init.
var fieldIndex = func() map[string]int {
	m := make(map[string]int, len(packetTable))
	for i, ref := range packetTable {
		m[ref.Field] = i
	}
	return m
}()

// ---------------------------------------------------------------------------
// Registry list
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// HTTP + cache
// ---------------------------------------------------------------------------

// fetchCached GETs rawURL, caching the response body on disk under cacheDir
// (mirroring the URL's host+path) so repeat runs never re-download. Retries
// transient failures a couple of times before giving up.
func fetchCached(client *http.Client, cacheDir, rawURL string) ([]byte, error) {
	cp, err := cachePathFor(cacheDir, rawURL)
	if err != nil {
		return nil, err
	}
	if b, err := os.ReadFile(cp); err == nil {
		return b, nil
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 400 * time.Millisecond)
		}
		b, err := doFetch(client, rawURL)
		if err == nil {
			if mkErr := os.MkdirAll(filepath.Dir(cp), 0o755); mkErr != nil {
				return nil, mkErr
			}
			if wErr := os.WriteFile(cp, b, 0o644); wErr != nil {
				return nil, wErr
			}
			return b, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func cachePathFor(cacheDir, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("parse url %q: %w", rawURL, err)
	}
	rel := u.Path
	if u.RawQuery != "" {
		rel += "__" + strings.NewReplacer("&", "_", "=", "-").Replace(u.RawQuery)
	}
	// A "host:port" is not a valid directory name on Windows.
	host := strings.ReplaceAll(u.Host, ":", "_")
	return filepath.Join(cacheDir, filepath.FromSlash(host+rel)), nil
}

func doFetch(client *http.Client, rawURL string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mchost-limbogen (cmd/limbogen; wake-limbo Plan 2 Task E2)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", rawURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("GET %s: read body: %w", rawURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d: %s", rawURL, resp.StatusCode, truncate(string(body), 300))
	}
	return body, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---------------------------------------------------------------------------
// Packet id resolution
// ---------------------------------------------------------------------------

// resolveIDs returns every packetTable field's id for proto, in packetTable
// order, from the source versionTable assigns it.
func resolveIDs(client *http.Client, cacheDir, javaBin string, proto int, vi versionInfo) ([]int, error) {
	switch vi.Source {
	case sourceVanillaReport:
		return vanillaPacketIDs(client, cacheDir, javaBin, proto, vi)
	case sourceMinecraftData:
		protoJSON, err := fetchProtocolJSON(client, cacheDir, vi.MCDataVer)
		if err != nil {
			return nil, err
		}
		ids := make([]int, len(packetTable))
		for i, ref := range packetTable {
			id, err := resolvePacketID(protoJSON, ref)
			if err != nil {
				return nil, err
			}
			ids[i] = id
		}
		return ids, nil
	default:
		return nil, fmt.Errorf("protocol %d: unknown id source %d", proto, vi.Source)
	}
}

// minecraft-data protocol.json:

func fetchProtocolJSON(client *http.Client, cacheDir, mcdataVer string) (map[string]interface{}, error) {
	u := fmt.Sprintf("https://raw.githubusercontent.com/PrismarineJS/minecraft-data/master/data/pc/%s/protocol.json", mcdataVer)
	b, err := fetchCached(client, cacheDir, u)
	if err != nil {
		return nil, fmt.Errorf("fetch protocol.json for pc/%s: %w", mcdataVer, err)
	}
	var d map[string]interface{}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("parse protocol.json for pc/%s: %w", mcdataVer, err)
	}
	return d, nil
}

// resolvePacketID looks up ref's packet id in protoJSON. On failure the
// error names every packet available in that state+direction's mapper, so a
// missing name fails loudly instead of guessing.
func resolvePacketID(protoJSON map[string]interface{}, ref packetRef) (int, error) {
	mapper, avail, err := packetMapper(protoJSON, ref.State, ref.Direction)
	if err != nil {
		return 0, fmt.Errorf("field %s (%s.%s): %w", ref.Field, ref.State, ref.Direction, err)
	}
	for hexID, name := range mapper {
		if name != ref.MCName {
			continue
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(hexID, "0x"), 16, 32)
		if err != nil {
			return 0, fmt.Errorf("field %s: bad hex id %q for mcdata name %q: %w", ref.Field, hexID, ref.MCName, err)
		}
		return int(id), nil
	}
	return 0, fmt.Errorf("field %s: mcdata packet name %q not found in %s.%s; available names: %s",
		ref.Field, ref.MCName, ref.State, ref.Direction, strings.Join(avail, ", "))
}

// packetMapper navigates protocol.json's <state>.<direction>.types.packet
// shape (a mapper-typed "name" field followed by a switch-typed "params"
// field) and returns the hex-id -> mcdata-name table plus a sorted list of
// every name present, for use in error messages.
func packetMapper(protoJSON map[string]interface{}, state, direction string) (map[string]string, []string, error) {
	get := func(v interface{}, key string) (interface{}, error) {
		m, ok := v.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("expected a JSON object, got %T", v)
		}
		child, ok := m[key]
		if !ok {
			return nil, fmt.Errorf("missing key %q", key)
		}
		return child, nil
	}
	stateV, err := get(protoJSON, state)
	if err != nil {
		return nil, nil, fmt.Errorf("state %q: %w", state, err)
	}
	dirV, err := get(stateV, direction)
	if err != nil {
		return nil, nil, fmt.Errorf("direction %q: %w", direction, err)
	}
	typesV, err := get(dirV, "types")
	if err != nil {
		return nil, nil, err
	}
	packetV, err := get(typesV, "packet")
	if err != nil {
		return nil, nil, err
	}
	packetArr, ok := packetV.([]interface{})
	if !ok || len(packetArr) != 2 {
		return nil, nil, fmt.Errorf("types.packet: unexpected shape %#v", packetV)
	}
	fields, ok := packetArr[1].([]interface{})
	if !ok || len(fields) == 0 {
		return nil, nil, fmt.Errorf("types.packet fields: unexpected shape %#v", packetArr[1])
	}
	nameField, ok := fields[0].(map[string]interface{})
	if !ok {
		return nil, nil, fmt.Errorf("types.packet name field: unexpected shape %#v", fields[0])
	}
	typeArr, ok := nameField["type"].([]interface{})
	if !ok || len(typeArr) != 2 {
		return nil, nil, fmt.Errorf("name field type: unexpected shape %#v", nameField["type"])
	}
	mapperDef, ok := typeArr[1].(map[string]interface{})
	if !ok {
		return nil, nil, fmt.Errorf("mapper def: unexpected shape %#v", typeArr[1])
	}
	mappingsV, ok := mapperDef["mappings"].(map[string]interface{})
	if !ok {
		return nil, nil, fmt.Errorf("mapper mappings: unexpected shape %#v", mapperDef["mappings"])
	}
	mapper := make(map[string]string, len(mappingsV))
	avail := make([]string, 0, len(mappingsV))
	for hexID, name := range mappingsV {
		nameStr, _ := name.(string)
		mapper[hexID] = nameStr
		avail = append(avail, nameStr)
	}
	sort.Strings(avail)
	return mapper, avail, nil
}

// ---------------------------------------------------------------------------
// Registry fetch + conversion (misode/mcmeta)
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Orchestration + emission
// ---------------------------------------------------------------------------

type protoResult struct {
	Proto        int
	IDs          []int // aligned with packetTable order
	DimTypeIndex int
	Pre          []byte // config packets before Select Known Packs (brand, feature flags)
	Post         []byte // config packets after it (registry data, update tags)
}

func main() {
	outDir := flag.String("out", "internal/limbo/gen", "output directory for the generated gen package")
	protocolsFlag := flag.String("protocols", defaultProtocolsCSV(), "comma-separated protocol numbers to (re)generate; every other protocol already in -out is carried over unchanged")
	cacheDir := flag.String("cache", filepath.Join(os.TempDir(), "mchost-limbogen-cache"), "download cache directory")
	fresh := flag.Bool("fresh", false, "emit ONLY this run's protocols, dropping every other protocol already generated in -out")
	javaBin := flag.String("java", "java", "Java runtime for the vanilla data generator (protocols 775+ need Java 25)")
	codecCheck := flag.String("codeccheck", "", "instead of generating: decode the wire dumps in this directory (internal/limbo TestWalkEverySupportedProtocol with LIMBO_WIRE_DUMP) with each protocol's own server jar codecs; defaults to every 775+ protocol")
	flag.Parse()

	protocols, err := parseProtocols(*protocolsFlag)
	if err != nil {
		log.Fatalf("limbogen: -protocols: %v", err)
	}

	client := &http.Client{Timeout: 5 * time.Minute} // a server jar is ~60 MB

	if *codecCheck != "" {
		protocolsSet := false
		flag.Visit(func(f *flag.Flag) { protocolsSet = protocolsSet || f.Name == "protocols" })
		if !protocolsSet {
			protocols = protocols[:0]
			for _, p := range defaultProtocols {
				if codecCheckable(p) == nil {
					protocols = append(protocols, p)
				}
			}
		}
		if !runCodecCheck(client, *cacheDir, *javaBin, *codecCheck, protocols) {
			log.Fatal("limbogen: codeccheck FAILED")
		}
		return
	}

	// Read what is already generated BEFORE capturing anything: a -out that
	// cannot be carried over should fail in a second, not after minutes of
	// Paper boots.
	var existing []protoResult
	if !*fresh {
		existing, err = readGenerated(*outDir)
		if err != nil {
			log.Fatalf("limbogen: BLOCKED — cannot carry over the protocols already in %s (pass -fresh to regenerate from scratch): %v", *outDir, err)
		}
	}

	built := buildAll(client, *cacheDir, *javaBin, protocols)

	if len(built) == 0 {
		log.Fatal("limbogen: BLOCKED — no protocols succeeded, nothing to emit")
	}
	results := built
	if !*fresh {
		results = mergeResults(existing, built)
	}
	if err := checkPinned(results); err != nil {
		log.Fatalf("limbogen: BLOCKED — %v; see errors above", err)
	}

	sort.Slice(results, func(i, j int) bool { return results[i].Proto < results[j].Proto })

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		log.Fatalf("limbogen: mkdir %s: %v", *outDir, err)
	}
	if err := cleanStaleBlobs(*outDir, results); err != nil {
		log.Fatalf("limbogen: %v", err)
	}
	for _, r := range results {
		for name, data := range map[string][]byte{
			fmt.Sprintf("config_pre_%d.bin", r.Proto):  r.Pre,
			fmt.Sprintf("config_post_%d.bin", r.Proto): r.Post,
		} {
			path := filepath.Join(*outDir, name)
			if err := os.WriteFile(path, data, 0o644); err != nil {
				log.Fatalf("limbogen: write %s: %v", path, err)
			}
		}
	}
	if err := emitIDsGen(*outDir, results); err != nil {
		log.Fatalf("limbogen: emit ids_gen.go: %v", err)
	}
	if err := emitGen(*outDir, results); err != nil {
		log.Fatalf("limbogen: emit gen.go: %v", err)
	}
	log.Printf("limbogen: built %d/%d requested protocols, emitted %d protocols to %s", len(built), len(protocols), len(results), *outDir)
}

// buildAll resolves packet ids and builds the registry blob for every
// requested protocol, logging and dropping (rather than aborting) any
// non-pinned protocol that fails — main() enforces that the pinned protocol
// must be in the emitted set. A dropped protocol that was generated before is
// carried over from -out unchanged, not deleted.
func buildAll(client *http.Client, cacheDir, javaBin string, protocols []int) []protoResult {
	var results []protoResult
	for _, proto := range protocols {
		vi, ok := versionTable[proto]
		if !ok {
			logDrop(proto, fmt.Errorf("protocol %d is not in versionTable", proto))
			continue
		}
		ids, err := resolveIDs(client, cacheDir, javaBin, proto, vi)
		if err != nil {
			logDrop(proto, err)
			continue
		}
		// Registry payload: captured from a live server of this version. See
		// capture.go for why deriving it from data files was abandoned.
		cids := capIDs{
			LoginSuccess:        ids[fieldIndex["LoginSuccess"]],
			SbLoginAck:          ids[fieldIndex["SbLoginAck"]],
			CfgSelectKnownPacks: ids[fieldIndex["CfgSelectKnownPacks"]],
			SbCfgKnownPacks:     ids[fieldIndex["SbCfgKnownPacks"]],
			CfgRegistryData:     ids[fieldIndex["CfgRegistryData"]],
			CfgFinish:           ids[fieldIndex["CfgFinish"]],
		}
		name, addr, err := bootServer(vi.MCVersion, capturePort)
		if err != nil {
			stopServer(name)
			logDrop(proto, err)
			continue
		}
		cr, err := captureRegistries(addr, proto, cids)
		stopServer(name)
		if err != nil {
			logDrop(proto, err)
			continue
		}
		results = append(results, protoResult{Proto: proto, IDs: ids, DimTypeIndex: cr.DimTypeIndex, Pre: cr.Pre, Post: cr.Post})
		log.Printf("limbogen: protocol %d (%s): captured live config phase — %d registries, pre %d B, post %d B, dimTypeIndex=%d",
			proto, vi.MCVersion, len(cr.Registries), len(cr.Pre), len(cr.Post), cr.DimTypeIndex)
	}
	return results
}

// logDrop reports proto's failure. The pinned protocol failing is fatal
// (BLOCKED); anything else is left out of this run's build with a loud log
// line, per the task-E2 brief — and, unless -fresh, whatever was generated for
// it before is carried over rather than deleted.
func logDrop(proto int, err error) {
	if proto == pinnedProtocol {
		log.Fatalf("limbogen: BLOCKED — pinned protocol %d failed: %v", proto, err)
	}
	log.Printf("limbogen: protocol %d: NOT BUILT (tables already generated for it are kept, unless -fresh) — %v", proto, err)
}

func defaultProtocolsCSV() string {
	parts := make([]string, len(defaultProtocols))
	for i, p := range defaultProtocols {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ",")
}

func parseProtocols(csv string) ([]int, error) {
	parts := strings.Split(csv, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("invalid protocol number %q: %w", p, err)
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no protocols requested")
	}
	return out, nil
}

// cleanStaleBlobs removes any config blob in outDir left over from a previous
// run that requested a different -protocols set (or an older blob layout), so
// the directory never carries a blob with no matching ids_gen.go/gen.go entry.
func cleanStaleBlobs(outDir string, results []protoResult) error {
	keep := make(map[string]bool, len(results)*2)
	for _, r := range results {
		keep[fmt.Sprintf("config_pre_%d.bin", r.Proto)] = true
		keep[fmt.Sprintf("config_post_%d.bin", r.Proto)] = true
	}
	var existing []string
	for _, pat := range []string{"registry_*.bin", "config_pre_*.bin", "config_post_*.bin"} {
		found, err := filepath.Glob(filepath.Join(outDir, pat))
		if err != nil {
			return fmt.Errorf("glob stale blobs: %w", err)
		}
		existing = append(existing, found...)
	}
	for _, path := range existing {
		if keep[filepath.Base(path)] {
			continue
		}
		log.Printf("limbogen: removing stale %s (not in this run's protocol set)", path)
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove stale blob %s: %w", path, err)
		}
	}
	return nil
}

func writeFormatted(path string, src []byte) error {
	formatted, err := format.Source(src)
	if err != nil {
		return fmt.Errorf("gofmt %s: %w\n--- generated source ---\n%s", path, err, src)
	}
	return os.WriteFile(path, formatted, 0o644)
}

func emitIDsGen(outDir string, results []protoResult) error {
	var buf bytes.Buffer
	buf.WriteString("// Code generated by cmd/limbogen. DO NOT EDIT.\n\n")
	buf.WriteString("package gen\n\n")
	buf.WriteString("// packetIDsByProtocol maps protocol number -> PacketIDs, resolved through\n")
	buf.WriteString("// cmd/limbogen's packetTable from the source its versionTable gives each\n")
	buf.WriteString("// protocol: minecraft-data's protocol.json (766..774), or the data-generator\n")
	buf.WriteString("// report of Mojang's own sha1-pinned server jar (775 onward). Add a protocol\n")
	buf.WriteString("// (every other one is carried over unchanged) with:\n")
	buf.WriteString("//\n")
	buf.WriteString("//\tgo run ./cmd/limbogen -out internal/limbo/gen -protocols <N>\n")
	buf.WriteString("var packetIDsByProtocol = map[int]PacketIDs{\n")
	for _, r := range results {
		fmt.Fprintf(&buf, "\t%d: {\n", r.Proto)
		for i, ref := range packetTable {
			fmt.Fprintf(&buf, "\t\t%s: %d,\n", ref.Field, r.IDs[i])
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n")
	return writeFormatted(filepath.Join(outDir, "ids_gen.go"), buf.Bytes())
}

func emitGen(outDir string, results []protoResult) error {
	var buf bytes.Buffer
	buf.WriteString("// Code generated by cmd/limbogen. DO NOT EDIT.\n\n")
	buf.WriteString("package gen\n\n")
	buf.WriteString("import (\n\t\"embed\"\n\t\"fmt\"\n)\n\n")
	buf.WriteString("//go:embed config_pre_*.bin config_post_*.bin\n")
	buf.WriteString("var configBlobs embed.FS\n\n")
	buf.WriteString(packetIDsStructSource())
	buf.WriteString("\n")
	buf.WriteString("// The supported-protocol set is NOT generated: it lives in the hand-owned\n")
	buf.WriteString("// supported.go, so a codegen re-run never silently demotes a protocol that\n")
	buf.WriteString("// QA promoted. Regenerating this file leaves that decision untouched.\n\n")
	buf.WriteString("// dimTypeIndexByProtocol maps protocol number -> the sorted-by-identifier\n")
	buf.WriteString("// index of minecraft:the_end within that protocol's dimension_type registry.\n")
	buf.WriteString("var dimTypeIndexByProtocol = map[int]int{\n")
	for _, r := range results {
		fmt.Fprintf(&buf, "\t%d: %d,\n", r.Proto, r.DimTypeIndex)
	}
	buf.WriteString("}\n\n")
	buf.WriteString(apiFuncsSource())
	return writeFormatted(filepath.Join(outDir, "gen.go"), buf.Bytes())
}

func packetIDsStructSource() string {
	return `// PacketIDs holds the wake-limbo engine's packet ids for one protocol
// version: enough of the login/configuration/play packet space to run a
// synthetic limbo dimension without a real Paper/Purpur server backing it.
// Field names are part of the internal/limbo/gen contract (task-E2-brief.md)
// — do not rename without updating every caller.
type PacketIDs struct {
	// clientbound
	LoginSuccess, CfgSelectKnownPacks, CfgRegistryData, CfgFinish             int
	PlayLogin, PlayGameEvent, PlayChunkCenter, PlayChunkData, PlaySyncPos     int
	PlayTitle, PlaySubtitle, PlayActionBar, PlayBossBar, PlayKeepAlive        int
	PlaySound, PlayDisconnect, PlayTransfer                                  int
	// serverbound
	SbLoginStart, SbLoginAck, SbCfgKnownPacks, SbCfgFinishAck, SbPlayKeepAlive int
}
`
}

func apiFuncsSource() string {
	return `// IDs returns the packet id table for proto, and false if proto was not
// generated at all.
func IDs(proto int) (PacketIDs, bool) {
	ids, ok := packetIDsByProtocol[proto]
	return ids, ok
}

// ConfigPre returns the pre-framed configuration-state packets a real server of
// this version sends BEFORE Select Known Packs (server brand, feature flags),
// ready to be written to the wire verbatim. Returns nil if proto was not
// generated.
func ConfigPre(proto int) []byte { return configBlob("config_pre_%d.bin", proto) }

// ConfigPost returns the pre-framed configuration-state packets a real server
// sends AFTER the client answers Select Known Packs and before Finish
// Configuration: every Registry Data packet, then Update Tags. A client that
// never receives these cannot finish building its registries.
func ConfigPost(proto int) []byte { return configBlob("config_post_%d.bin", proto) }

// RegistryBlob is the earlier name for ConfigPost, from when the blob held only
// Registry Data packets. It now returns the whole post-known-packs half of the
// captured config stream (registry data AND update tags) — the registry packets
// are still in there, first. Kept so the tests that pin this name keep pinning.
func RegistryBlob(proto int) []byte { return ConfigPost(proto) }

func configBlob(pattern string, proto int) []byte {
	b, err := configBlobs.ReadFile(fmt.Sprintf(pattern, proto))
	if err != nil {
		return nil
	}
	return b
}

// DimTypeIndex returns the 0-based, sorted-by-identifier index of
// minecraft:the_end within proto's dimension_type registry, or -1 if proto
// was not generated.
func DimTypeIndex(proto int) int {
	idx, ok := dimTypeIndexByProtocol[proto]
	if !ok {
		return -1
	}
	return idx
}
`
}
