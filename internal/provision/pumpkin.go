package provision

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"mchost/internal/store"
)

const (
	// pumpkinUID/GID: their image runs as USER 2613:2613 (their Dockerfile),
	// NOT itzg's 1000. A root-owned data dir means the server cannot write the
	// world and dies on boot — the same silent-until-boot class as the
	// 2026-07-20 server.properties incident, except nothing self-heals it here:
	// unlike itzg, their image never chowns the mount at runtime.
	pumpkinUID = 2613
	pumpkinGID = 2613

	// pumpkinConfigFile is the ONE config Pumpkin reads, from its workdir
	// (pumpkin-config/src/lib.rs: get_path -> "pumpkin.toml").
	pumpkinConfigFile = "pumpkin.toml"
)

// pumpkinSeed renders the initial pumpkin.toml. Deliberately minimal: Pumpkin
// merges whatever we write over its own defaults and rewrites the file, so
// every key here is one we actually mean to differ from stock.
//
//   - RCON is OFF by default in Pumpkin (networking/rcon.rs) — without this the
//     panel would have no TPS/MSPT/player source at all.
//   - view/simulation distance are STARTING values chosen for a 1-core budget,
//     not measured optima; they are meant to be re-tuned once we have numbers.
//   - autosave_ticks is written explicitly even though the current upstream
//     default is the same 6000, because that default has already betrayed us
//     once. Under sha-faf8c50 LevelConfig derived Default (so Default::default
//     gave autosave_ticks = 0 = "autosave disabled", per its own doc comment)
//     while the serde default was 6000; the file Pumpkin generated on first
//     boot therefore carried a literal 0, and both community servers ran from
//     2026-07-26 to 2026-09-05 with NO autosave — the world only ever reached
//     disk through our PreStop save-all. Upstream fixed the Default impl in the
//     0.1.0-dev+26.2-26.45 release (crates/pumpkin-config/src/world.rs, with
//     tests), but a value we depend on belongs in the seed, not in someone
//     else's default. Seeding only part of [world] is safe: the missing keys
//     (chunk, lighting) are filled in by Pumpkin's own merge — verified on
//     dev-dedic 2026-09-05 against sha-8d0d0d3, which booted and rewrote the
//     file with [world.chunk] intact and autosave_ticks = 6000 preserved.
//     Seed-once means EXISTING servers keep whatever their file says today;
//     the two live ones need the value fixed on the box.
func pumpkinSeed(srv store.Server, cfg Config) string {
	motd := srv.Motd
	if motd == "" {
		motd = "Pumpkin"
	}
	return fmt.Sprintf(`# Seeded once by the control-plane; edit freely — we never overwrite it, except
# [networking.rcon] password: on every start we set it back to this server's own
# RCON password, because the panel's console and live stats log in with it.
white_list = false

[networking.java]
address = "0.0.0.0:25565"
motd = %q
max_players = 50
view_distance = 10
simulation_distance = 6

[networking.rcon]
enabled = true
address = "0.0.0.0:25575"
password = %q

[world]
autosave_ticks = 6000
`, motd, cfg.RconPassword)
}

// pumpkinOwner is who every file we write for Pumpkin must belong to: the uid
// their image runs as. Windows dev boxes cannot chown at all (see
// chownSupported); there the files still land, un-chowned — ownership is a
// prod-only concern and the boxes are Linux. Unlike the jail's other writers,
// which inherit the owner of what they replace, Pumpkin's is FIXED, so it has
// no natural "owner unknown" no-op and must ask chownSupported explicitly.
func pumpkinOwner() jailOwner {
	return jailOwner{uid: pumpkinUID, gid: pumpkinGID, have: chownSupported()}
}

// writePumpkinConfigSeed drops pumpkin.toml into a PUMPKIN server's data dir
// and hands the dir + file to the uid their image runs as. cfg.RconPassword is
// the server's own RCON password (Provisioner.serverCfg), never the node-wide
// one (api-01).
//
// Seed-once, like writeGeyserConfigSeed/writePresetSeed: the file belongs to
// the server's operators the moment it exists (and Pumpkin itself rewrites it,
// merged with defaults, on every boot), so a second write would silently revert
// their settings. The one exception is the RCON password, which EnsureCurrent
// keeps in sync (syncPumpkinRconPassword).
//
// Every access goes through the jail (os.OpenRoot, jailfs.go), like the B01
// writers: a pumpkin.toml or data dir a tenant turned into a symlink out of
// their data dir is refused, not followed, and the write lands through an
// unpredictable temp name + rename, so a crash never leaves half a config.
func writePumpkinConfigSeed(srv store.Server, cfg Config, dataDir string) error {
	if srv.Type != "PUMPKIN" {
		return nil
	}
	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()
	if exists, err := j.exists(pumpkinConfigFile); err != nil || exists {
		return err
	}
	o := pumpkinOwner()
	if err := j.writeOwnedAtomic(pumpkinConfigFile, []byte(pumpkinSeed(srv, cfg)), 0o644, o); err != nil {
		return err
	}
	// The data dir itself, not just the file: the server writes the world,
	// player data and its own rewritten config into it.
	return o.adopt(j, ".")
}

// syncPumpkinRconPassword keeps the RCON password in an EXISTING pumpkin.toml
// equal to the server's own (api-01). Pumpkin reads its RCON password from that
// file, not from the env, and the file is seed-once — so without this step a
// server seeded with the node-wide password (every Pumpkin server before
// per-server passwords) would keep it forever, and one whose RCON port changed
// (a re-provision, a move to another node) would keep a password the dialer no
// longer derives. EnsureCurrent calls it before every start, while the
// container is stopped.
//
// Only that one value is edited (restampRconPassword); a missing data dir or
// pumpkin.toml is nothing to sync — seeding is Provision's job, and without the
// file Pumpkin runs on its own defaults exactly as before.
func syncPumpkinRconPassword(srv store.Server, password, dataDir string) error {
	if srv.Type != "PUMPKIN" {
		return nil
	}
	j, err := openJail(dataDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer j.close()
	b, err := j.readFile(pumpkinConfigFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	out, changed := restampRconPassword(b, password)
	if !changed {
		return nil
	}
	return j.writeOwnedAtomic(pumpkinConfigFile, out, 0o644, pumpkinOwner())
}

// restampRconPassword returns content with the value of the password key in its
// [networking.rcon] table replaced by password, and whether anything changed.
//
// It is a one-line, value-only edit: the key, the spacing, the quote style, a
// trailing comment and every other line stay byte for byte, because pumpkin.toml
// is the community's file. Anything it cannot replace with certainty — no such
// table or key, a multi-line or unterminated string, a password that would need
// escaping — is left alone. RCON then keeps whatever password the file has,
// which is safer than a guess that could stop Pumpkin from parsing its config.
func restampRconPassword(content []byte, password string) ([]byte, bool) {
	if !tomlSafeBare(password) {
		return content, false
	}
	lines := strings.SplitAfter(string(content), "\n")
	inRcon := false
	for i, line := range lines {
		body := strings.TrimRight(line, "\r\n")
		trimmed := strings.TrimSpace(body)
		if strings.HasPrefix(trimmed, "[") {
			inRcon = tomlTableName(trimmed) == "networking.rcon"
			continue
		}
		if !inRcon || !isTomlKey(trimmed, "password") {
			continue
		}
		start, end, ok := tomlOneLineStringValue(body)
		if !ok || body[start+1:end] == password {
			return content, false
		}
		quote := body[start : start+1]
		lines[i] = body[:start] + quote + password + quote + body[end+1:] + line[len(body):]
		return []byte(strings.Join(lines, "")), true
	}
	return content, false
}

// tomlTableName returns the dotted name of a [table] header line, with the
// whitespace TOML allows around its parts removed ("[ networking.rcon ] # c" ->
// "networking.rcon"). An array-of-tables header ([[...]]) is never the rcon
// table and yields "".
func tomlTableName(header string) string {
	if strings.HasPrefix(header, "[[") {
		return ""
	}
	end := strings.IndexByte(header, ']')
	if end < 0 {
		return ""
	}
	parts := strings.Split(header[1:end], ".")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ".")
}

// isTomlKey reports whether a trimmed line assigns key (`key = ...`), and not a
// longer key that merely starts with it.
func isTomlKey(line, key string) bool {
	rest, ok := strings.CutPrefix(line, key)
	return ok && strings.HasPrefix(strings.TrimLeft(rest, " \t"), "=")
}

// tomlOneLineStringValue finds the string value of a `key = "value"` line: the
// byte offsets of its opening and closing quote. ok is false for anything but a
// complete one-line basic ("...") or literal ('...') string.
func tomlOneLineStringValue(line string) (start, end int, ok bool) {
	eq := strings.IndexByte(line, '=')
	if eq < 0 {
		return 0, 0, false
	}
	start = eq + 1
	for start < len(line) && (line[start] == ' ' || line[start] == '\t') {
		start++
	}
	if start >= len(line) || (line[start] != '"' && line[start] != '\'') {
		return 0, 0, false
	}
	q := line[start]
	if strings.HasPrefix(line[start:], strings.Repeat(string(q), 3)) {
		return 0, 0, false // multi-line string
	}
	for i := start + 1; i < len(line); i++ {
		if q == '"' && line[i] == '\\' {
			i++ // an escaped character, never the closing quote
			continue
		}
		if line[i] == q {
			return start, i, true
		}
	}
	return 0, 0, false // unterminated
}

// tomlSafeBare reports whether s can go between either kind of TOML quote as
// is: letters, digits, '-' and '_' only. Every derived password is hex.
func tomlSafeBare(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
