package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/serverprops"
)

func authPluginFile(lower string) bool {
	for _, d := range authPluginDirs {
		if strings.HasPrefix(lower, "plugins/"+d+"/") {
			return true
		}
	}
	return false
}

// commandRunnerDirs: plugins whose YAML runs console commands — menus,
// events, custom commands, mobs, NPCs, quests (lowercase plugins/<dir>/). A
// write there is code like a Skript script (ADR-0104 review I3). A list, so
// consoleMarkers below catches the plugins it does not name.
var commandRunnerDirs = []string{"deluxemenus", "commandpanels", "chestcommands", "conditionalevents", "mycommand",
	"mythicmobs", "executableitems", "betonquest", "citizens", "customcommands",
	// Reward and kit lists run as console with no marker (re-review I3c).
	"essentials", "crazycrates", "excellentcrates", "votingplugin", "jobs", "quests", "advancedachievements", "zmenu"}

// consoleMarkers: text that makes a plugin config dispatch a console command
// (lowercased). Added lines carrying one need the owner's click wherever the
// file lives.
var consoleMarkers = []string{"[console]", "console_command", "console-command", "consolecommand",
	"execute console command", "dispatchcommand", "run-as-console", "as-console", "asconsole"}

// codeFile: the file is code the owner must read before it runs — a Skript
// script or a command-running plugin's config. Its card shows the change
// unmasked and uncut (review I1: a masked "secret:" option or a cut diff hid
// the code being approved).
func codeFile(lower string) bool {
	if path.Ext(lower) == skriptExt {
		return true
	}
	for _, d := range commandRunnerDirs {
		if strings.HasPrefix(lower, "plugins/"+d+"/") {
			return true
		}
	}
	return false
}

// skriptReloadNote: an undone script stays loaded until Skript reloads it
// (review M9) — the undo result says so instead of implying it is gone.
func skriptReloadNote(p string) string {
	if path.Ext(strings.ToLower(p)) != skriptExt {
		return ""
	}
	return " Skript keeps running the assistant's version until the script is reloaded (sk reload " + strings.TrimSuffix(path.Base(p), path.Ext(p)) + ")."
}

// playerCommand: a player placeholder next to a command that grants rights or
// items — what a reward/kit line looks like in plugins that run their lists as
// console without a marker (re-review I3c). escapedText: a YAML/JSON escape or
// a line continuation can spell a marker the plain-text check never sees
// (re-review I3b). Heuristics on the ADDED lines; the folder list above is the
// sure part.
var (
	playerPlaceholder = regexp.MustCompile(`(?i)%player(_name)?%|\{player\}|\{username\}|<player>|%p%`)
	grantingCommand   = regexp.MustCompile(`(?i)(^|[\s/'"\-:])(op|deop|lp|luckperms|pex|give|gamemode|gm|eco|sudo|execute|whitelist|ban|kill)\b`)
	escapedText       = regexp.MustCompile(`\\[uUx0-9]|\\$`)
)

// codeHint is why added lines make an ordinary config file code, or "".
func codeHint(lower string, added []string) string {
	text := strings.Join(added, "\n")
	if m := consoleMarker(text); m != "" {
		return "it adds a console command (" + m + ")"
	}
	for _, l := range added {
		if playerPlaceholder.MatchString(l) && grantingCommand.MatchString(l) {
			return "it adds a command that runs for players"
		}
		if strings.HasPrefix(lower, "plugins/") && escapedText.MatchString(l) {
			return "it adds escaped text a plugin decodes before running it"
		}
	}
	return ""
}

// consoleMarker returns the first console marker in text, or "".
func consoleMarker(text string) string {
	lower := strings.ToLower(text)
	for _, m := range consoleMarkers {
		if strings.Contains(lower, m) {
			return m
		}
	}
	return ""
}

// MaxConfigBytes caps a config file the assistant writes or backs up for undo
// (spec: 256 KiB — a design cap, not a measurement). The backup lives in the
// journal row, so an unbounded file would be an unbounded row.
const MaxConfigBytes = 256 << 10

// securityProps are server.properties keys whose change is not made safe by
// undo: online-mode=false lets anyone join under anyone's name before the
// owner notices, and undoing the file afterwards does not undo that (spec §1).
var securityProps = map[string]bool{
	"online-mode": true, "white-list": true, "enforce-whitelist": true, "enforce-secure-profile": true,
	"enable-rcon": true, "rcon.password": true, "rcon.port": true, "server-port": true, "server-ip": true,
	// Final review I4: not undoable in effect (a hardcore death), or they send
	// every joining player somewhere (resource packs), or they hand command
	// blocks to anyone with creative.
	"hardcore": true, "resource-pack": true, "require-resource-pack": true, "resource-pack-sha1": true,
	"resource-pack-prompt": true, "resource-pack-id": true, "enable-command-block": true,
}

func securityProp(k string) bool {
	l := strings.ToLower(k)
	return securityProps[l] || strings.Contains(l, "password") || strings.Contains(l, "secret") || strings.Contains(l, "token")
}

// configExts: text configs only (spec §2).
var configExts = map[string]bool{".yml": true, ".yaml": true, ".properties": true, ".json": true, ".toml": true, ".conf": true, ".txt": true}

// skriptExt: Skript scripts (ADR-0104). Writable, but a script is code — it
// runs console commands, gives items, ops players — so every write of one
// waits for the owner's click, like run_command.
const skriptExt = ".sk"

// securityFiles need the owner's click (spec §1): who is op/whitelisted/
// banned, permissions, auth, and files that carry the proxy secret.
var securityFiles = map[string]bool{
	"ops.json": true, "whitelist.json": true, "banned-players.json": true, "banned-ips.json": true,
	"permissions.yml": true, "velocity.toml": true,
	// commands.yml aliases can make any name run stop or op (assistant
	// re-review 2026-10-08).
	"commands.yml": true,
	// Final review I4: spigot.yml carries settings.bungeecord and
	// settings.restart-script (a shell script /restart runs); legacy paper.yml
	// carries velocity-support and its secret.
	"spigot.yml": true, "paper.yml": true,
}

// authPluginDirs: login and permission plugins whose config decides who can
// log in or what they may do (lowercase plugins/<dir>/). A list, so the UI
// copy says "the ones it recognises", not "all".
var authPluginDirs = []string{"authme", "luckperms", "nlogin", "librelogin", "loginsecurity", "fastlogin",
	"groupmanager", "permissionsex", "ultrapermissions", "jpremium", "openlogin"}

// neverWriteDirs: first path segments the assistant never writes under.
var neverWriteDirs = map[string]bool{"logs": true, "crash-reports": true, "libraries": true, "versions": true, "cache": true, "backups": true}

// configPath decides, from the path alone, whether the assistant may write
// it and whether the owner must approve. Returns the cleaned relative path.
func configPath(p, levelName string) (clean, approval string, err error) {
	clean = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(p, "\\", "/")), "/")
	if clean == "" || clean == "." || strings.Contains(p, "..") {
		return "", "", fmt.Errorf("path %q is not a file inside the server's folder", p)
	}
	// Re-review N2: a path ends up in the owner's card and in the platform
	// note the model reads later; control characters and brackets have no
	// business in a config path.
	if strings.ContainsAny(clean, "[]\"`") || strings.IndexFunc(clean, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", "", fmt.Errorf("path %q contains characters a config path does not use", p)
	}
	base := strings.ToLower(path.Base(clean))
	first := strings.ToLower(strings.SplitN(clean, "/", 2)[0])
	lower := strings.ToLower(clean)
	switch {
	case base == "forwarding.secret":
		return "", "", fmt.Errorf("%s is the proxy-forwarding secret; the assistant never touches it", clean)
	case base == "server.properties":
		return "", "", fmt.Errorf("server.properties is rewritten from the panel's settings on every start; use set_properties instead")
	case strings.HasPrefix(base, ".rcon-cli"), strings.HasSuffix(base, ".jar"):
		return "", "", fmt.Errorf("%s is not a config file the assistant may write", clean)
	case strings.HasPrefix(first, "world"), strings.HasSuffix(first, "_nether"), strings.HasSuffix(first, "_the_end"), neverWriteDirs[first],
		// Final review M2: a server whose level-name is not "world".
		levelName != "" && strings.TrimSuffix(strings.TrimSuffix(first, "_nether"), "_the_end") == strings.ToLower(levelName):
		return "", "", fmt.Errorf("%s is inside world data or platform-managed files; the assistant only writes plugin and server configs", clean)
	case !configExts[path.Ext(base)] && path.Ext(base) != skriptExt:
		return "", "", fmt.Errorf("%s is not a text config (.yml .yaml .properties .json .toml .conf .txt) or a Skript script (.sk)", clean)
	}
	switch {
	case path.Ext(base) == skriptExt:
		return clean, "a Skript script is code: it can run console commands, give items and change permissions", nil
	case codeFile(lower):
		return clean, "this plugin's config runs console commands", nil
	case securityFiles[base]:
		return clean, "it changes who can join or who has operator/permission rights", nil
	case authPluginFile(lower):
		return clean, "it changes login or permission settings", nil
	case lower == "config/paper-global.yml":
		return clean, "this file carries the proxy secret and global security settings", nil
	}
	return clean, "", nil
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func textOK(b []byte) bool { return utf8.Valid(b) && !strings.ContainsRune(string(b), 0) }

func notFound(err error) bool { return status.Code(err) == codes.NotFound }

// readConfig reads a whole text file for the journal. exists=false when the
// file is absent.
func readConfig(ctx context.Context, api WriteAPI, sc Scope, p string) (content []byte, exists bool, err error) {
	r, err := api.ReadFile(ctx, &pb.ReadFileRequest{Id: sc.ServerID, Path: p})
	if err != nil {
		if notFound(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if r.Truncated || len(r.Content) > MaxConfigBytes {
		return nil, true, fmt.Errorf("%s is larger than %d KiB, too large to back up for undo", p, MaxConfigBytes>>10)
	}
	if !textOK(r.Content) {
		return nil, true, fmt.Errorf("%s is not a text file", p)
	}
	return r.Content, true, nil
}

// maxDiffBytes caps the card's diff (design cap, not a measurement).
const maxDiffBytes = 4000

// changedRegion returns the removed and added lines of the one region where
// old and new differ.
func changedRegion(old, new string) (removed, added []string) {
	a, b := strings.Split(old, "\n"), strings.Split(new, "\n")
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	j, k := len(a), len(b)
	for j > i && k > i && a[j-1] == b[k-1] {
		j--
		k--
	}
	return a[i:j], b[i:k]
}

// diffLines is a minimal line diff for the owner's card: removed then added
// lines of the changed region. Not a patch format — a reading aid. redact
// masks secret values; code files pass false so the owner reads exactly what
// will run. shortened reports that the diff was cut at maxDiffBytes.
func diffLines(old, new string, redact bool) (d string, shortened bool) {
	removed, added := changedRegion(old, new)
	mask := func(l string) string {
		if redact {
			return redactSecrets(l)
		}
		return l
	}
	var sb strings.Builder
	// Final review C1: redact each line BEFORE its "- "/"+ " prefix — the
	// secret-line pattern is anchored at the line start, so a prefixed line
	// never matched and real passwords reached the card, the SSE stream and
	// the 30-day transcript.
	for _, l := range removed {
		sb.WriteString("- " + mask(l) + "\n")
	}
	for _, l := range added {
		sb.WriteString("+ " + mask(l) + "\n")
	}
	d = sb.String()
	if len(d) > maxDiffBytes {
		// Final review I6: a cut inside a multi-byte rune made Postgres reject
		// the journal row (invalid UTF-8), failing every edit of a long
		// localised config.
		n := maxDiffBytes
		for n > 0 && !utf8.RuneStart(d[n]) {
			n--
		}
		return d[:n] + "\n[diff shortened]", true
	}
	return d, false
}

// ── set_properties ──────────────────────────────────────────────────────────

type propsReq struct {
	Properties map[string]string `json:"properties"`
	Idle       *int32            `json:"idleTimeoutMinutes,omitempty"`
}

type propsState struct {
	Properties map[string]*string `json:"properties"` // nil = key absent
	Idle       *int32             `json:"idleTimeoutMinutes,omitempty"`
}

func setProperties() WriteTool {
	return WriteTool{
		Spec: spec("set_properties", "Change server.properties keys of THIS server that the panel manages (and optionally its idle-sleep timeout). Only the listed keys change; an empty value removes a key. Takes effect on the next start or restart. level-name is never changed here. Security keys (online-mode, white-list, hardcore, resource packs, command blocks) and a LONGER idle timeout are not applied by you: they go to the owner as an Apply card.",
			ToolSpec{Properties: map[string]any{
				"changes": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
					"key": map[string]any{"type": "string"}, "value": map[string]any{"type": "string"}}, "required": []string{"key", "value"}, "additionalProperties": false}},
				"idleTimeoutMinutes": map[string]any{"type": "integer", "description": "minutes of no players before the server sleeps, 0 = platform default; omit to keep"},
			}, Required: []string{"changes"}}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			var p struct {
				Changes []struct{ Key, Value string } `json:"changes"`
				Idle    *int32                        `json:"idleTimeoutMinutes"`
			}
			if err := json.Unmarshal(in, &p); err != nil {
				return Prepared{}, fmt.Errorf("changes must be a list of {key, value}")
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return Prepared{}, err
			}
			req := propsReq{Properties: map[string]string{}}
			var lines, sensitive []string
			for _, c := range p.Changes {
				k := strings.TrimSpace(c.Key)
				if k == "" {
					return Prepared{}, fmt.Errorf("a change has an empty key")
				}
				if strings.EqualFold(k, "online-mode") && srv.NetworkId != "" {
					return Prepared{}, fmt.Errorf("online-mode of a server in a network is set by the network, not per server")
				}
				// Final review I4: level-name moves the world folder — a
				// value like "plugins" would make the next start generate a
				// world inside it. Worlds are managed in the Worlds tab.
				if strings.EqualFold(k, "level-name") {
					return Prepared{}, fmt.Errorf("level-name is not changed by the assistant; the owner switches worlds in the Worlds tab")
				}
				// Final review M3: only keys the panel manages; an unknown one
				// would become a card that fails on the owner's click.
				if _, known := serverprops.Lookup(k); !known {
					return Prepared{}, fmt.Errorf("%s is not a setting the panel manages", k)
				}
				cur, had := srv.Properties[k]
				if had && cur == c.Value || !had && c.Value == "" {
					continue
				}
				req.Properties[k] = c.Value
				shown := func(v string, present bool) string {
					if !present {
						return "(not set)"
					}
					if securityProp(k) && (strings.Contains(strings.ToLower(k), "password") || strings.Contains(strings.ToLower(k), "secret") || strings.Contains(strings.ToLower(k), "token")) {
						return "<redacted>"
					}
					return v
				}
				lines = append(lines, fmt.Sprintf("%s: %s → %s", k, shown(cur, had), shown(c.Value, c.Value != "")))
				if securityProp(k) {
					sensitive = append(sensitive, "it changes a security setting ("+k+")")
				}
			}
			if p.Idle != nil {
				if *p.Idle < 0 || *p.Idle > 1440 {
					return Prepared{}, fmt.Errorf("idleTimeoutMinutes must be between 0 and 1440")
				}
				if *p.Idle != srv.IdleTimeoutMinutes {
					req.Idle = p.Idle
					lines = append(lines, fmt.Sprintf("idle sleep timeout: %d → %d min", srv.IdleTimeoutMinutes, *p.Idle))
					// Final review M1: a longer timeout keeps an empty metered
					// server running, and billing, for longer (0 = the
					// platform default, so any explicit value above it is
					// longer too).
					// Re-review: 0 is the platform default (a length this tool
					// does not know), so only a strict decrease between two
					// explicit values is known to be shorter.
					if !(*p.Idle > 0 && srv.IdleTimeoutMinutes > 0 && *p.Idle < srv.IdleTimeoutMinutes) {
						sensitive = append(sensitive, "a longer idle-sleep timeout keeps an empty server running, and billing, for longer")
					}
				}
			}
			if len(lines) == 0 {
				return Prepared{}, fmt.Errorf("nothing to change: every value is already set that way")
			}
			sort.Strings(lines)
			b, _ := json.Marshal(req)
			prep := Prepared{Request: b, Summary: fmt.Sprintf("Change %d server setting(s)", len(lines)), Diff: strings.Join(lines, "\n")}
			if len(sensitive) > 0 {
				prep.Approval = strings.Join(sensitive, "; ")
			}
			return prep, nil
		},
		Snapshot: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, error) {
			var req propsReq
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return nil, err
			}
			st := propsState{Properties: map[string]*string{}}
			for k := range req.Properties {
				if v, ok := srv.Properties[k]; ok {
					v := v
					st.Properties[k] = &v
				} else {
					st.Properties[k] = nil
				}
			}
			if req.Idle != nil {
				v := srv.IdleTimeoutMinutes
				st.Idle = &v
			}
			return json.Marshal(st)
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var req propsReq
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, "", err
			}
			if _, err := api.SetServerProperties(ctx, &pb.SetServerPropertiesRequest{Id: sc.ServerID, Properties: req.Properties, IdleTimeoutMinutes: req.Idle}); err != nil {
				return nil, "", err
			}
			return raw, "Saved; server.properties changes take effect on the next start or restart.", nil
		},
		Revert: func(ctx context.Context, api WriteAPI, sc Scope, beforeRaw, afterRaw json.RawMessage) (string, error) {
			var before propsState
			var after propsReq
			if err := json.Unmarshal(beforeRaw, &before); err != nil {
				return "", err
			}
			if err := json.Unmarshal(afterRaw, &after); err != nil {
				return "", err
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			restore := map[string]string{}
			var kept []string
			for k, wrote := range after.Properties {
				cur, had := srv.Properties[k]
				if (wrote == "" && had) || (wrote != "" && cur != wrote) {
					kept = append(kept, k) // changed since — the owner's value wins
					continue
				}
				if b := before.Properties[k]; b != nil {
					restore[k] = *b
				} else {
					restore[k] = "" // was absent: remove again
				}
			}
			var idle *int32
			if after.Idle != nil && before.Idle != nil {
				if srv.IdleTimeoutMinutes == *after.Idle {
					idle = before.Idle
				} else {
					kept = append(kept, "idle sleep timeout")
				}
			}
			if len(restore) > 0 || idle != nil {
				if _, err := api.SetServerProperties(ctx, &pb.SetServerPropertiesRequest{Id: sc.ServerID, Properties: restore, IdleTimeoutMinutes: idle}); err != nil {
					return "", err
				}
			}
			return keptNote("Settings restored; they take effect on the next start or restart.", kept), nil
		},
	}
}

func keptNote(done string, kept []string) string {
	if len(kept) == 0 {
		return done
	}
	sort.Strings(kept)
	return done + " Left as they are now, because they were changed again after the assistant: " + strings.Join(kept, ", ") + "."
}

// ── write_config / edit_config ──────────────────────────────────────────────

type fileReq struct {
	Path string `json:"path"`
	// BaseSHA / BaseExists: the file as it was when proposed. A whole-file
	// write refuses to land on anything else (final review I3: an approved
	// card rewrote ops/whitelist/bans over entries the server added since).
	BaseSHA    string `json:"baseSha,omitempty"`
	BaseExists bool   `json:"baseExists,omitempty"`
	// BaseKnown: BaseSHA/BaseExists were recorded (always, for write_config) —
	// so "the file did not exist" is checked too (re-review: a proposed
	// whitelist.json the server created meanwhile was overwritten).
	BaseKnown bool   `json:"baseKnown,omitempty"`
	Content   string `json:"content,omitempty"` // write_config: the whole new file
	Find      string `json:"find,omitempty"`    // edit_config: exact text to replace
	Replace   string `json:"replace,omitempty"`
}

type fileState struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Content string `json:"content,omitempty"`
	SHA     string `json:"sha,omitempty"` // after: hash of what the assistant wrote
}

// newContent computes the file the request produces from the current one.
func (r fileReq) newContent(cur []byte, exists bool) ([]byte, error) {
	if r.Find == "" {
		if r.BaseKnown {
			if exists != r.BaseExists || (exists && sha(cur) != r.BaseSHA) {
				return nil, fmt.Errorf("%s changed since this change was proposed, so it was not written; ask again", r.Path)
			}
		}
		return []byte(r.Content), nil
	}
	if !exists {
		return nil, fmt.Errorf("%s does not exist; use write_config to create it", r.Path)
	}
	n := strings.Count(string(cur), r.Find)
	if n == 0 {
		return nil, fmt.Errorf("the text to replace was not found in %s (it may have changed); read the file again", r.Path)
	}
	if n > 1 {
		return nil, fmt.Errorf("the text to replace appears %d times in %s; include more surrounding lines so it matches once", n, r.Path)
	}
	return []byte(strings.Replace(string(cur), r.Find, r.Replace, 1)), nil
}

const redactedMarker = "<redacted>"

func fileTool(name, desc string, props map[string]any, required []string, parse func(json.RawMessage) (fileReq, error)) WriteTool {
	return WriteTool{
		Spec: spec(name, desc, ToolSpec{Properties: props, Required: required}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			req, err := parse(in)
			if err != nil {
				return Prepared{}, err
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return Prepared{}, err
			}
			clean, approval, err := configPath(req.Path, srv.Properties["level-name"])
			if err != nil {
				return Prepared{}, err
			}
			req.Path = clean
			// read_file shows secrets as <redacted>; writing that back would
			// replace a real password with the marker.
			if strings.Contains(req.Content, redactedMarker) || strings.Contains(req.Find, redactedMarker) || strings.Contains(req.Replace, redactedMarker) {
				return Prepared{}, fmt.Errorf("the text contains %s: you saw a masked copy, and writing it back would destroy the real secret. Edit only the lines you need with edit_config, without the masked ones", redactedMarker)
			}
			cur, exists, err := readConfig(ctx, api, sc, clean)
			if err != nil {
				return Prepared{}, err
			}
			next, err := req.newContent(cur, exists)
			if err != nil {
				return Prepared{}, err
			}
			if len(next) > MaxConfigBytes || !textOK(next) {
				return Prepared{}, fmt.Errorf("the new file must be text and at most %d KiB", MaxConfigBytes>>10)
			}
			if exists && string(next) == string(cur) {
				return Prepared{}, fmt.Errorf("nothing to change: %s already has this content", clean)
			}
			if req.Find == "" {
				req.BaseKnown, req.BaseExists = true, exists
				if exists {
					req.BaseSHA = sha(cur)
				}
			}
			lowerClean := strings.ToLower(clean)
			code := codeFile(lowerClean)
			removed, added := changedRegion(string(cur), string(next))
			if approval == "" {
				if h := codeHint(lowerClean, added); h != "" {
					approval, code = h, true
				}
			}
			// Re-review minor 1: a code file's card is unmasked, so a change
			// touching a password line (MySQL in BetonQuest/Citizens) would put
			// the real secret on the card, the stream and the transcript.
			if code && path.Ext(lowerClean) != skriptExt {
				for _, l := range append(removed, added...) {
					if secretLine.MatchString(l) {
						return Prepared{}, fmt.Errorf("this change to %s touches a password or token line; the owner changes that in the panel's file manager", clean)
					}
				}
			}
			diff, shortened := diffLines(string(cur), string(next), !code)
			if code && shortened {
				return Prepared{}, fmt.Errorf("this change to %s is too large to show in full on the owner's card; make it in smaller edits with edit_config", clean)
			}
			b, _ := json.Marshal(req)
			summary := "Edit " + clean
			if !exists {
				summary = "Create " + clean
			}
			return Prepared{Request: b, Summary: summary, Diff: diff, Approval: approvalFor(approval, clean)}, nil
		},
		Snapshot: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, error) {
			var req fileReq
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			cur, exists, err := readConfig(ctx, api, sc, req.Path)
			if err != nil {
				return nil, err
			}
			return json.Marshal(fileState{Path: req.Path, Exists: exists, Content: string(cur)})
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var req fileReq
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, "", err
			}
			// Recomputed at apply time: for an Apply card the file may have
			// changed since the proposal, and an edit must land on what is
			// there now or not at all.
			cur, exists, err := readConfig(ctx, api, sc, req.Path)
			if err != nil {
				return nil, "", err
			}
			next, err := req.newContent(cur, exists)
			if err != nil {
				return nil, "", err
			}
			if _, err := api.WriteFile(ctx, &pb.WriteFileRequest{Id: sc.ServerID, Path: req.Path, Content: next}); err != nil {
				return nil, "", err
			}
			after, _ := json.Marshal(fileState{Path: req.Path, Exists: true, SHA: sha(next)})
			return after, "Saved; most plugins read their config on start, so it usually takes effect after a restart (some have a reload command).", nil
		},
		Revert: func(ctx context.Context, api WriteAPI, sc Scope, beforeRaw, afterRaw json.RawMessage) (string, error) {
			var before, after fileState
			if err := json.Unmarshal(beforeRaw, &before); err != nil {
				return "", err
			}
			if err := json.Unmarshal(afterRaw, &after); err != nil {
				return "", err
			}
			r, err := api.ReadFile(ctx, &pb.ReadFileRequest{Id: sc.ServerID, Path: after.Path})
			if err != nil && !notFound(err) {
				return "", err
			}
			if err != nil || sha(r.Content) != after.SHA {
				return after.Path + " was changed again after the assistant wrote it, so it was left as it is now.", nil
			}
			if !before.Exists {
				if _, err := api.DeleteFile(ctx, &pb.DeleteFileRequest{Id: sc.ServerID, Path: after.Path}); err != nil {
					return "", err
				}
				return after.Path + " did not exist before; the assistant's new file was removed." + skriptReloadNote(after.Path), nil
			}
			if _, err := api.WriteFile(ctx, &pb.WriteFileRequest{Id: sc.ServerID, Path: after.Path, Content: []byte(before.Content)}); err != nil {
				return "", err
			}
			return after.Path + " restored." + skriptReloadNote(after.Path), nil
		},
	}
}

func approvalFor(reason, p string) string {
	if reason == "" {
		return ""
	}
	return p + ": " + reason
}

func writeConfig() WriteTool {
	return fileTool("write_config", "Create a text config file of THIS server, or replace one whole. Prefer edit_config for changing part of an existing file. Never for world data, jars or server.properties. Also Skript scripts (.sk). Files that control ops, whitelist, bans, permissions or auth, and every Skript script, go to the owner as an Apply card.",
		map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, []string{"path", "content"},
		func(in json.RawMessage) (fileReq, error) {
			var r fileReq
			if err := json.Unmarshal(in, &r); err != nil || r.Path == "" {
				return r, fmt.Errorf("path and content are required")
			}
			r.Find, r.Replace = "", ""
			return r, nil
		})
}

func editConfig() WriteTool {
	return fileTool("edit_config", "Replace one exact piece of text in an existing config file of THIS server. find must match exactly once (copy it from read_file, including indentation). Also Skript scripts (.sk). Files that control ops, whitelist, bans, permissions or auth, and every Skript script, go to the owner as an Apply card.",
		map[string]any{"path": map[string]any{"type": "string"}, "find": map[string]any{"type": "string"}, "replace": map[string]any{"type": "string"}}, []string{"path", "find", "replace"},
		func(in json.RawMessage) (fileReq, error) {
			var r fileReq
			if err := json.Unmarshal(in, &r); err != nil || r.Path == "" || r.Find == "" {
				return r, fmt.Errorf("path and find are required")
			}
			r.Content = ""
			return r, nil
		})
}

// ── add_mod / remove_mod ────────────────────────────────────────────────────

type modReq struct {
	Source      string `json:"source"`
	ProjectID   string `json:"projectId"`
	Name        string `json:"name,omitempty"`
	VersionSpec string `json:"versionSpec,omitempty"`
}

func catalogSource(s string) bool { return s == "modrinth" || s == "curseforge" }

// versionToken: empty, or a short id of letters, digits and . _ + -.
func versionToken(v string) bool {
	if len(v) > 64 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._+-", c)) {
			return false
		}
	}
	return true
}

func findMod(ctx context.Context, api WriteAPI, sc Scope, source, id string) (*pb.ServerMod, error) {
	r, err := api.ListServerMods(ctx, &pb.ListServerModsRequest{Id: sc.ServerID})
	if err != nil {
		return nil, err
	}
	for _, m := range r.Mods {
		if m.Source == source && m.ProjectId == id {
			return m, nil
		}
	}
	return nil, nil
}

func addMod() WriteTool {
	return WriteTool{
		// No versionSpec in the schema: the catalog installs the latest version
		// compatible with the server, and on the live stand the model filled
		// that optional field with fragments of its own tool-call markup, turn
		// after turn. The field stays in modReq for remove_mod's undo.
		Spec: spec("add_mod", "Propose installing a plugin or mod from the Modrinth/CurseForge catalog on THIS server (use search_projects first for its projectId). It always goes to the owner as an Apply card. The latest version compatible with this server is installed, on the next start or restart.",
			ToolSpec{Properties: map[string]any{
				"source":    map[string]any{"type": "string", "enum": []string{"modrinth", "curseforge"}},
				"projectId": map[string]any{"type": "string"},
				"name":      map[string]any{"type": "string"},
			}, Required: []string{"source", "projectId", "name"}}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			var r modReq
			if err := json.Unmarshal(in, &r); err != nil || !catalogSource(r.Source) || r.ProjectID == "" {
				return Prepared{}, fmt.Errorf("source (modrinth|curseforge) and projectId are required")
			}
			// Live stand 2026-09-24: the model once put a fragment of its own
			// tool-call markup into versionSpec. A version is a short token;
			// anything else is refused rather than installed on a card whose
			// owner never saw it.
			r.VersionSpec = strings.TrimSpace(r.VersionSpec)
			// Re-review N2: the name is shown on the card and in the platform
			// note; keep it a short plain label.
			r.Name = strings.TrimSpace(r.Name)
			if r.Name == "" || len(r.Name) > 80 || strings.ContainsAny(r.Name, "[]\"`") || strings.IndexFunc(r.Name, func(c rune) bool { return c < 0x20 || c == 0x7f }) >= 0 {
				return Prepared{}, fmt.Errorf("name must be the plugin's plain display name (at most 80 characters)")
			}
			if !versionToken(r.VersionSpec) || !versionToken(r.ProjectID) {
				return Prepared{}, fmt.Errorf("projectId and versionSpec must be plain ids (letters, digits, . _ + -); leave versionSpec empty for the latest compatible version")
			}
			if m, err := findMod(ctx, api, sc, r.Source, r.ProjectID); err != nil {
				return Prepared{}, err
			} else if m != nil {
				return Prepared{}, fmt.Errorf("%s is already installed", m.Name)
			}
			// The platform's own install gate, before a card is shown: a plugin
			// with no build for this server, a client-only mod or a duplicate
			// is refused here with the platform's reason, instead of after the
			// owner's Apply click (yew-smp, 2026-09-25).
			if _, err := api.CheckServerMod(ctx, &pb.AddServerModRequest{Id: sc.ServerID, Source: r.Source, ProjectId: r.ProjectID, Name: r.Name}); err != nil {
				return Prepared{}, err
			}
			b, _ := json.Marshal(r)
			// Final review I5: a plugin is third-party code that runs with
			// access to the whole server folder, secrets included; undo
			// removes the jar, not what it already did. The owner clicks.
			version := "latest compatible version"
			if r.VersionSpec != "" {
				version = "version " + r.VersionSpec
			}
			return Prepared{Request: b, Summary: fmt.Sprintf("Install %s (%s, %s)", r.Name, r.Source, version),
				Approval: "it installs third-party code that runs with access to all of the server's files"}, nil
		},
		Snapshot: func(context.Context, WriteAPI, Scope, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"present":false}`), nil
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var r modReq
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, "", err
			}
			if _, err := api.AddServerMod(ctx, &pb.AddServerModRequest{Id: sc.ServerID, Source: r.Source, ProjectId: r.ProjectID, Name: r.Name, VersionSpec: r.VersionSpec}); err != nil {
				return nil, "", err
			}
			return raw, "Added; it installs on the next start or restart.", nil
		},
		Revert: func(ctx context.Context, api WriteAPI, sc Scope, _, afterRaw json.RawMessage) (string, error) {
			var r modReq
			if err := json.Unmarshal(afterRaw, &r); err != nil {
				return "", err
			}
			m, err := findMod(ctx, api, sc, r.Source, r.ProjectID)
			if err != nil {
				return "", err
			}
			if m == nil {
				return r.Name + " is already gone.", nil
			}
			if _, err := api.RemoveServerMod(ctx, &pb.RemoveServerModRequest{Id: sc.ServerID, Source: r.Source, ProjectId: r.ProjectID}); err != nil {
				return "", err
			}
			return r.Name + " removed from the list; its file leaves the disk on the next start or restart.", nil
		},
	}
}

func removeMod() WriteTool {
	return WriteTool{
		Spec: spec("remove_mod", "Remove a catalog plugin or mod (Modrinth/CurseForge) from THIS server — see list_mods. Uploaded jars cannot be removed by you: they are deleted for good, so the owner does that in Plugins.",
			ToolSpec{Properties: map[string]any{
				"source":    map[string]any{"type": "string", "enum": []string{"modrinth", "curseforge"}},
				"projectId": map[string]any{"type": "string"},
			}, Required: []string{"source", "projectId"}}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			var r modReq
			if err := json.Unmarshal(in, &r); err != nil || r.ProjectID == "" {
				return Prepared{}, fmt.Errorf("source and projectId are required")
			}
			if !catalogSource(r.Source) {
				return Prepared{}, fmt.Errorf("only catalog plugins can be removed by the assistant; an uploaded jar is deleted for good, so the owner removes it in Plugins")
			}
			m, err := findMod(ctx, api, sc, r.Source, r.ProjectID)
			if err != nil {
				return Prepared{}, err
			}
			if m == nil {
				return Prepared{}, fmt.Errorf("%s %s is not installed", r.Source, r.ProjectID)
			}
			b, _ := json.Marshal(modReq{Source: m.Source, ProjectID: m.ProjectId, Name: m.Name, VersionSpec: m.VersionSpec})
			return Prepared{Request: b, Summary: "Remove " + m.Name}, nil
		},
		Snapshot: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, error) {
			return raw, nil // the request already holds name + version to reinstall
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var r modReq
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, "", err
			}
			if _, err := api.RemoveServerMod(ctx, &pb.RemoveServerModRequest{Id: sc.ServerID, Source: r.Source, ProjectId: r.ProjectID}); err != nil {
				return nil, "", err
			}
			return raw, "Removed from the list; the jar leaves the disk on the next start or restart.", nil
		},
		Revert: func(ctx context.Context, api WriteAPI, sc Scope, beforeRaw, _ json.RawMessage) (string, error) {
			var r modReq
			if err := json.Unmarshal(beforeRaw, &r); err != nil {
				return "", err
			}
			if m, err := findMod(ctx, api, sc, r.Source, r.ProjectID); err != nil {
				return "", err
			} else if m != nil {
				return r.Name + " is already back.", nil
			}
			if _, err := api.AddServerMod(ctx, &pb.AddServerModRequest{Id: sc.ServerID, Source: r.Source, ProjectId: r.ProjectID, Name: r.Name, VersionSpec: r.VersionSpec}); err != nil {
				return "", err
			}
			return r.Name + " added back; it installs on the next start or restart.", nil
		},
	}
}

// ── set_motd ────────────────────────────────────────────────────────────────

func setMotd() WriteTool {
	type motd struct {
		Motd string `json:"motd"`
	}
	return WriteTool{
		Spec: spec("set_motd", "Set the MOTD players see in the server list (use \\n for a second line). Empty = the platform default.",
			ToolSpec{Properties: map[string]any{"motd": map[string]any{"type": "string"}}, Required: []string{"motd"}}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			var r motd
			if err := json.Unmarshal(in, &r); err != nil {
				return Prepared{}, fmt.Errorf("motd is required")
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return Prepared{}, err
			}
			if srv.Motd == r.Motd {
				return Prepared{}, fmt.Errorf("the MOTD is already that")
			}
			b, _ := json.Marshal(r)
			return Prepared{Request: b, Summary: "Change the MOTD", Diff: "- " + srv.Motd + "\n+ " + r.Motd}, nil
		},
		Snapshot: func(ctx context.Context, api WriteAPI, sc Scope, _ json.RawMessage) (json.RawMessage, error) {
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return nil, err
			}
			return json.Marshal(motd{Motd: srv.Motd})
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var r motd
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, "", err
			}
			if _, err := api.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: sc.ServerID, Motd: r.Motd}); err != nil {
				return nil, "", err
			}
			return raw, "Saved.", nil
		},
		Revert: func(ctx context.Context, api WriteAPI, sc Scope, beforeRaw, afterRaw json.RawMessage) (string, error) {
			var before, after motd
			_ = json.Unmarshal(beforeRaw, &before)
			_ = json.Unmarshal(afterRaw, &after)
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			if srv.Motd != after.Motd {
				return "The MOTD was changed again after the assistant, so it was left as it is now.", nil
			}
			if _, err := api.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: sc.ServerID, Motd: before.Motd}); err != nil {
				return "", err
			}
			return "MOTD restored.", nil
		},
	}
}

// ── power ───────────────────────────────────────────────────────────────────

// errPlayersUnknown: a stop/restart where who is online could not be read
// goes to the owner, never through on a guess.
var errPlayersUnknown = errors.New("players unknown")

func onlinePlayers(ctx context.Context, api WriteAPI, sc Scope) (int32, error) {
	m, err := api.GetServerMetrics(ctx, &pb.GetServerMetricsRequest{Id: sc.ServerID})
	// Final review C2: Players is only filled from a live sample; without one
	// (asleep sampler, RCON down, stale stats) it reads 0 and no error — a
	// stop on that 0 would disconnect everyone on a guess.
	if err != nil || !m.Live {
		return 0, errPlayersUnknown
	}
	return m.Players, nil
}

func power() WriteTool {
	type req struct {
		Action string `json:"action"`
	}
	return WriteTool{
		Spec: spec("power", "Start, stop or restart THIS server — for example to apply config or plugin changes. A stop or restart while players are online is not done by you: it goes to the owner as an Apply card. Cannot be undone.",
			ToolSpec{Properties: map[string]any{"action": map[string]any{"type": "string", "enum": []string{"start", "stop", "restart"}}}, Required: []string{"action"}}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			var r req
			if err := json.Unmarshal(in, &r); err != nil {
				return Prepared{}, fmt.Errorf("action must be start, stop or restart")
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return Prepared{}, err
			}
			running := srv.State == "running"
			b, _ := json.Marshal(r)
			switch r.Action {
			case "start":
				if running || srv.State == "starting" {
					return Prepared{}, fmt.Errorf("the server is already %s", srv.State)
				}
				return Prepared{Request: b, Summary: "Start the server"}, nil
			case "stop", "restart":
				if !running {
					return Prepared{}, fmt.Errorf("the server is %s, not running", srv.State)
				}
				prep := Prepared{Request: b, Summary: strings.ToUpper(r.Action[:1]) + r.Action[1:] + " the server"}
				n, err := onlinePlayers(ctx, api, sc)
				switch {
				case err != nil:
					prep.Approval = "who is online could not be read, and a " + r.Action + " disconnects everyone"
				case n > 0:
					prep.Approval = fmt.Sprintf("%d player(s) online would be disconnected", n)
				}
				return prep, nil
			}
			return Prepared{}, fmt.Errorf("action must be start, stop or restart")
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var r req
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, "", err
			}
			var err error
			switch r.Action {
			case "start":
				_, err = api.StartServer(ctx, &pb.StartServerRequest{Id: sc.ServerID})
			case "stop":
				_, err = api.StopServer(ctx, &pb.StopServerRequest{Id: sc.ServerID})
			case "restart":
				_, err = api.RestartServer(ctx, &pb.RestartServerRequest{Id: sc.ServerID})
			default:
				err = fmt.Errorf("unknown action %q", r.Action)
			}
			if err != nil {
				return nil, "", err
			}
			return raw, "Requested; it takes a little while — check get_server for the state.", nil
		},
	}
}

// WriteToolset is the S2 whitelist (spec §2 «Пишущие»). Deleting files,
// worlds or backups, billing, members and moving the server are outside it
// for good (spec §1). A mutating console command exists only as run_command,
// which the owner approves command by command (ADR-0104 changes spec §1 there).
func WriteToolset() []WriteTool {
	return []WriteTool{setProperties(), writeConfig(), editConfig(), addMod(), removeMod(), setMotd(), power(), addPort(), removePort(), runCommand()}
}
