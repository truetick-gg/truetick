// Package serverprops is the single source of truth for the user-editable
// Minecraft server.properties exposed in the panel: each property's key, its
// itzg container env var, its type, and its validation rule. BuildEnv emits the
// env from this table; the API validates against it. Adding a property here
// (and to managedEnvKeys via EnvKeys) is the only change needed.
package serverprops

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type Kind int

const (
	KindBool Kind = iota
	KindInt
	KindEnum
	KindText
)

type Prop struct {
	Key    string // server.properties name; also the map key and UI id
	Env    string // itzg env var
	Kind   Kind
	Min    int      // KindInt: inclusive min
	IntMax int      // KindInt: inclusive max
	Enum   []string // KindEnum: allowed tokens (itzg-accepted)
	MaxLen int      // KindText: max length
}

// Props is the full editable set, grouped logically (Core / Spawning & world /
// Access). Order here drives nothing — the UI groups explicitly.
var Props = []Prop{
	// Core gameplay
	{Key: "gamemode", Env: "MODE", Kind: KindEnum, Enum: []string{"survival", "creative", "adventure", "spectator"}},
	{Key: "difficulty", Env: "DIFFICULTY", Kind: KindEnum, Enum: []string{"peaceful", "easy", "normal", "hard"}},
	{Key: "hardcore", Env: "HARDCORE", Kind: KindBool},
	{Key: "pvp", Env: "PVP", Kind: KindBool},
	{Key: "max-players", Env: "MAX_PLAYERS", Kind: KindInt, Min: 1, IntMax: 200},
	{Key: "view-distance", Env: "VIEW_DISTANCE", Kind: KindInt, Min: 3, IntMax: 32},
	{Key: "simulation-distance", Env: "SIMULATION_DISTANCE", Kind: KindInt, Min: 3, IntMax: 32},
	{Key: "spawn-protection", Env: "SPAWN_PROTECTION", Kind: KindInt, Min: 0, IntMax: 64},
	{Key: "allow-nether", Env: "ALLOW_NETHER", Kind: KindBool},
	{Key: "allow-flight", Env: "ALLOW_FLIGHT", Kind: KindBool},
	// Spawning & world
	{Key: "spawn-monsters", Env: "SPAWN_MONSTERS", Kind: KindBool},
	{Key: "spawn-animals", Env: "SPAWN_ANIMALS", Kind: KindBool},
	{Key: "spawn-npcs", Env: "SPAWN_NPCS", Kind: KindBool},
	{Key: "generate-structures", Env: "GENERATE_STRUCTURES", Kind: KindBool},
	{Key: "enable-command-block", Env: "ENABLE_COMMAND_BLOCK", Kind: KindBool},
	{Key: "force-gamemode", Env: "FORCE_GAMEMODE", Kind: KindBool},
	{Key: "level-name", Env: "LEVEL", Kind: KindText, MaxLen: 64},
	{Key: "level-seed", Env: "SEED", Kind: KindText, MaxLen: 128},
	{Key: "level-type", Env: "LEVEL_TYPE", Kind: KindText, MaxLen: 64},
	{Key: "generator-settings", Env: "GENERATOR_SETTINGS", Kind: KindText, MaxLen: 1024},
	// Performance. Не геймплейные ключи: клиенту их видно в панели, но игрок в
	// игре разницы не замечает. sync-chunk-writes=false убирает синхронный
	// fsync при записи чанков ТАМ, ГДЕ ключ живой: VANILLA/FABRIC/FORGE/
	// NEOFORGE. На PAPER и PURPUR он no-op — доки Paper: «Has no effect on
	// Paper by default, unless the corresponding system property is also set
	// to true», а Paper.enable-sync-chunk-writes по умолчанию unset и мы его
	// нигде не выставляем. Про PURPUR это ВЫВЕДЕНИЕ из «built on top of
	// Paper» (README PurpurMC/Purpur), своего утверждения у Purpur нет.
	// Поэтому и цена — только на не-Paper ядрах: при
	// нечистом завершении (docker stop даёт 30 с,
	// internal/lifecycle/engine.go:455) свежие чанки можно потерять.
	// Развёрнуто, со ссылками: internal/provision/preset.go (presetPropsV2).
	{Key: "sync-chunk-writes", Env: "SYNC_CHUNK_WRITES", Kind: KindBool},
	// Access
	{Key: "white-list", Env: "ENABLE_WHITELIST", Kind: KindBool},
	{Key: "online-mode", Env: "ONLINE_MODE", Kind: KindBool},
	// Отключает запись IP игрока в лог сервера. Ключ ванильный, не Paper-
	// специфика: docs.papermc.io/paper/reference/server-properties (прочитано
	// 2026-08-15) — «Whether player IP addresses should be logged by the
	// server. This does not impact the ability of plugins to log the IP
	// addresses of players». Env LOG_IPS — маппинг itzg оттуда же
	// (docker-minecraft-server.readthedocs.io, страница server-properties).
	//
	// Чего ключ НЕ делает — иначе копия в панели пообещает лишнего: строка
	// логина продолжает нести координаты входа (это другая часть той же
	// ванильной строки), плагины по-прежнему могут логировать IP сами (прямая
	// оговорка доки Paper выше), а уже записанные логи не переписываются.
	{Key: "log-ips", Env: "LOG_IPS", Kind: KindBool},
	// Resource pack
	{Key: "resource-pack", Env: "RESOURCE_PACK", Kind: KindText, MaxLen: 2048},
	{Key: "resource-pack-sha1", Env: "RESOURCE_PACK_SHA1", Kind: KindText, MaxLen: 40},
	{Key: "require-resource-pack", Env: "RESOURCE_PACK_ENFORCE", Kind: KindBool},
}

var byKey = func() map[string]Prop {
	m := make(map[string]Prop, len(Props))
	for _, p := range Props {
		m[p.Key] = p
	}
	return m
}()

// Lookup returns the descriptor for a property key.
func Lookup(key string) (Prop, bool) { p, ok := byKey[key]; return p, ok }

// EnvKeys returns every itzg env var this package can emit (for managedEnvKeys).
func EnvKeys() []string {
	out := make([]string, len(Props))
	for i, p := range Props {
		out[i] = p.Env
	}
	return out
}

// Validate checks a full property map (CreateServer): every key must be known
// and its value valid for its kind. Empty values are rejected (a full map omits
// a key to leave a property at its default rather than sending "").
func Validate(props map[string]string) error {
	for k, v := range props {
		if err := validateOne(k, v, false); err != nil {
			return err
		}
	}
	return nil
}

// ValidatePatch checks a partial update (SetServerProperties): the same rules
// as Validate, except that "" is allowed for a known key — it clears that key
// (see Merge) — unless the key is in noClear.
func ValidatePatch(patch map[string]string) error {
	for k, v := range patch {
		if err := validateOne(k, v, true); err != nil {
			return err
		}
	}
	return nil
}

// Merge applies patch to stored and returns the result as a new map; stored is
// never written to. A key with a value sets it, a key with "" is removed, and a
// key patch does not mention keeps its stored value.
//
// Merge is the whole-map form of the patch rule. The API does not write its
// result: a whole map carries every key the caller read, so a key another
// writer changed after that read goes back to the old value. It writes Split's
// key-level form instead, which the store applies to the row as it is at write
// time (2026-09-23 review of B08, I1).
func Merge(stored, patch map[string]string) map[string]string {
	out := make(map[string]string, len(stored)+len(patch))
	for k, v := range stored {
		out[k] = v
	}
	for k, v := range patch {
		if v == "" {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

// Split turns a patch into the two halves the store writes key by key: set
// holds every key with a value, clear every key sent as "" (sorted). Applying
// them to a stored map gives exactly Merge(stored, patch); a key the patch does
// not mention is in neither, so the store never touches it.
func Split(patch map[string]string) (set map[string]string, clear []string) {
	set = make(map[string]string, len(patch))
	for k, v := range patch {
		if v == "" {
			clear = append(clear, k)
		} else {
			set[k] = v
		}
	}
	sort.Strings(clear)
	return set, clear
}

// noClear lists keys a patch may set but not clear, with the reason. Clearing
// a key only stops the platform setting it (itzg leaves server.properties
// alone), so for level-name the server keeps loading the same world while the
// API falls back to "world" — and the world guards that read it (Worlds'
// delete, the file guard, reset, hardcore) then point at the wrong folder.
var noClear = map[string]string{
	"level-name": "it selects the active world — switch worlds with SetActiveWorld",
}

func validateOne(k, v string, emptyClears bool) error {
	p, ok := byKey[k]
	if !ok {
		return fmt.Errorf("unknown property %q", k)
	}
	if v == "" {
		if why, refused := noClear[k]; refused && emptyClears {
			return fmt.Errorf("property %q cannot be cleared: %s", k, why)
		}
		if emptyClears {
			return nil
		}
		return fmt.Errorf("property %q has empty value", k)
	}
	switch p.Kind {
	case KindBool:
		if v != "true" && v != "false" {
			return fmt.Errorf("property %q must be true or false", k)
		}
	case KindInt:
		n, err := strconv.Atoi(v)
		if err != nil || n < p.Min || n > p.IntMax {
			return fmt.Errorf("property %q must be an integer in [%d,%d]", k, p.Min, p.IntMax)
		}
	case KindEnum:
		ok := false
		for _, e := range p.Enum {
			if v == e {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("property %q must be one of %s", k, strings.Join(p.Enum, ", "))
		}
	case KindText:
		if len(v) > p.MaxLen || strings.ContainsAny(v, "\n\r") {
			return fmt.Errorf("property %q is too long or has newlines", k)
		}
		// level-name becomes a directory segment under the server's data dir
		// (provision.ResetWorld deletes it, hardcore.go patches level.dat in
		// it, world-import points it at a folder). A separator or a "."/".."
		// segment would let a tenant escape that dir — level-name=".." then a
		// world reset RemoveAll'd the whole data root, "../victim" a sibling
		// tenant's dir. Confine it to a single folder name here, for Validate
		// and ValidatePatch alike. They are not the only gate: between them
		// they cover CreateServer, SetServerProperties and
		// ActivateImportedWorld, while SetActiveWorld writes level-name through
		// internal/api's validWorldName instead — the two together cover
		// every level-name writer. Other KindText props (level-type, seed,
		// resource-pack, …) are never used as a path.
		if k == "level-name" && PathLikeLevelName(v) {
			return fmt.Errorf("property %q must be a single folder name (no separators, not \".\" or \"..\")", k)
		}
	}
	return nil
}

// PathLikeLevelName reports whether a level-name cannot be used as one folder
// under a server's data dir: it contains a path separator or is "." or "..".
// Validate refuses such a value on write; provision.ResetWorld and the API's
// ResetServerWorld refuse it again on use, because a row stored before Validate
// checked this can still carry one. Such a row keeps its value through the
// API's SetServerProperties when a patch leaves level-name out or sends it back
// unchanged — neither is a write of it, and refusing them would block every
// unrelated setting. "" is not path-like: callers default it to "world".
func PathLikeLevelName(v string) bool {
	return strings.ContainsAny(v, `/\`) || v == "." || v == ".."
}
