package provision

import (
	"path/filepath"
	"strings"

	"mchost/internal/store"
)

// Perf-preset stamps. The value is a record of what was ACTUALLY applied,
// which is why the backfill gets its own: a v2 stamp on a backfilled server
// would claim property defaults and seeded files it doesn't have.
//
//	v1     — Paper/Purpur, born before 2026-08-01 (files + Aikar)
//	v2     — any JVM core: Aikar + property defaults + files (Paper family)
//	v2-jvm — backfill of existing servers: Aikar only
//
// Design: docs/superpowers/specs/2026-08-01-jvm-perf-preset-v2-design.md.
const (
	PresetV1    = "v1"
	PresetV2    = "v2"
	PresetV2JVM = "v2-jvm"
)

// jvmCore reports whether typ runs its world on a JVM — i.e. whether JVM
// flags and server.properties tuning mean anything for it at all. The
// authoritative set of valid types is internal/api's validServerTypes
// (service.go:122); TestEveryValidServerTypeHasAPresetDecision there is the
// bridge that fails when a new type is added to the API and forgotten here.
//
// PUMPKIN is a Rust core: no JVM, no flags. VELOCITY is a proxy with no world
// of its own — BuildEnv returns proxyEnv (env.go:83-88) long before the preset
// is read, so a stamp on it would be a stamp that does nothing. Empty type
// defaults to Paper downstream and counts as JVM.
func jvmCore(typ string) bool {
	switch strings.ToUpper(typ) {
	case "PAPER", "PURPUR", "VANILLA", "FORGE", "NEOFORGE", "FABRIC", "":
		return true
	}
	return false
}

// seedsFileConfigs reports whether a stamp carries the file-seed half of a
// preset. v2-jvm deliberately does not: those servers were created before the
// preset existed, their config files already belong to the admin, and
// Provision() runs again on a node-to-node move (internal/cluster/router.go:208)
// — seeding there would resurrect a file the admin deleted, which the v1 design
// forbids.
func seedsFileConfigs(preset string) bool {
	return preset == PresetV1 || preset == PresetV2
}

// PresetForNewServer returns the perf-preset version a NEW server is born with:
// PresetV2 for every JVM core, "" for Pumpkin and proxies. Modpacks run on
// Forge/NeoForge/Fabric and are JVM, so they are stamped too — unlike under v1,
// which excluded them.
func PresetForNewServer(typ string) string {
	if !jvmCore(typ) {
		return ""
	}
	return PresetV2
}

// presetPropsV2 — половина пресета v2, живущая в server.properties. Это
// ДЕФОЛТЫ при создании, а не потолок: ключи лежат в реестре
// internal/serverprops, видны и правятся в панели, и клиент может вернуть
// стоковое значение в любой момент.
//
//	sync-chunk-writes=false — снимает синхронный fsync при записи чанков ТАМ,
//	  ГДЕ ключ вообще живой: VANILLA/FABRIC/FORGE/NEOFORGE. На PAPER и PURPUR
//	  он no-op, и мы ставим его там только ради единообразия пресета — доки
//	  Paper про этот ключ: «Has no effect on Paper by default, unless the
//	  corresponding system property is also set to true»
//	  (docs.papermc.io/paper/reference/server-properties), а сам system
//	  property Paper.enable-sync-chunk-writes по умолчанию unset
//	  (docs.papermc.io/paper/reference/system-properties) и мы его нигде не
//	  выставляем (греп по репозиторию, 2026-08-02). Purpur — «built on top of
//	  Paper» (README PurpurMC/Purpur); своего утверждения про этот ключ у
//	  Purpur мы не нашли, так что это ВЫВЕДЕНИЕ из форк-отношения.
//	  Игроку не виден. Цена — только на не-Paper ядрах: при нечистом
//	  завершении (docker stop даёт 30 с, internal/lifecycle/engine.go:455)
//	  свежие чанки можно потерять; на Paper/Purpur наш дефолт этого риска не
//	  вносит, потому что синхронной записи там и не было.
//	simulation-distance=6 — радиус в чанках, ЗА которым сущности, блоки и
//	  жидкости не обновляются вовсе (ченджлог Mojang к Java 1.18; у игры 10).
//	  НЕ «сколько чанков внутри реально тикает»: цитата доказывает обратное
//	  направление, а внутри радиуса тикает не всё — entity-activation-range
//	  этого же пресета глушит AI уже с 24 блоков. Радиус ограничивает
//	  площадь, которая МОЖЕТ тикать, и потолок растёт как её квадрат.
//	  ЕДИНСТВЕННЫЙ видимый игроку ключ пресета: дальше 6 чанков мобы
//	  перестают двигаться и быть видимыми (PaperMC server-properties),
//	  фермы и схемы стоят; исключение, на которое есть источник, — сущности
//	  в спавн-чанках. Версионный пол: ключ появился в 1.18 (тот же ченджлог
//	  Mojang — «There's also a new simulation-distance property in the
//	  dedicated server properties»), а форма создания предлагает КАЖДЫЙ релиз
//	  из манифеста Mojang (internal/mcversions фильтрует только
//	  Type=="release"; статический фоллбэк в web/lib/minecraft.ts доходит до
//	  1.16.5) — на до-1.18 версиях этот дефолт не делает ничего.
//	  Формулировки — /guides/pre-tuned-server-configs.
//
// view-distance сюда не входит намеренно — см. ADR и /guides/pre-tuned-server-configs.
var presetPropsV2 = map[string]string{
	"sync-chunk-writes":   "false",
	"simulation-distance": "6",
}

// PresetProps returns the server.properties defaults a preset stamp carries, as
// a fresh map the caller may write into. Only PresetV2 carries any: v1 predates
// this half, and v2-jvm marks a server that already existed when the preset
// arrived — retrofitting props onto a live world is exactly what the design
// refuses to do.
func PresetProps(preset string) map[string]string {
	if preset != PresetV2 {
		return nil
	}
	out := make(map[string]string, len(presetPropsV2))
	for k, v := range presetPropsV2 {
		out[k] = v
	}
	return out
}

// paperFamilyPlain reports a plain (non-modpack) Paper-family server: Paper,
// Purpur, or empty type (which defaults to Paper downstream). Shared by the
// preset seed and the proxy-protocol patch.
//
// The empty type is DELIBERATELY counted as Paper here and DELIBERATELY not
// counted as Paper by networkBackendConfigEligible (networkconfig.go), which
// rejects it — the two disagree on purpose, and the whole-branch review's M2
// asked for the reason to be written down where the divergence lives:
//
//   - here, guessing wrong costs a perf preset flag or a PROXY-protocol header
//     applied to a server that turned out not to be Paper. The blast radius is
//     one setting, visible in that server's own behaviour;
//   - there, guessing wrong costs online-mode=false written onto a backend
//     whose forwarding section does not exist, i.e. a server that believes
//     whoever shows up (design §3.3a). The spec chose fail-closed for exactly
//     that asymmetry, and acceptsTransfersEligible (transfers.go) already used
//     the same convention for its own empty-type case.
//
// So this is not an inconsistency to be smoothed over: the same unknown input
// is classified by the cost of being wrong about it, and each function names
// its own cost.
func paperFamilyPlain(typ, modpackPlatform string) bool {
	if modpackPlatform != "" {
		return false
	}
	switch strings.ToUpper(typ) {
	case "PAPER", "PURPUR", "":
		return true
	}
	return false
}

// PaperFamilyPlain is the exported form of paperFamilyPlain, for callers
// outside this package that must answer the exact same "is this server
// eligible for the Paper-only bundle" question the installer answers — e.g.
// internal/api's SetBedrockCrossplay RPC gate. Do not reimplement this
// predicate at the call site: a second copy is how the RPC gate and the
// installer's bedrockBundleEnabled (bedrock.go) diverged the first time.
func PaperFamilyPlain(typ, modpackPlatform string) bool {
	return paperFamilyPlain(typ, modpackPlatform)
}

// Seed files are MINIMAL — only the tuned keys; the server merges every other
// default on first boot and rewrites the file (dropping these comments; the
// public guide page is the durable explainer). Values are the live-validated
// set from docs/reports/2026-06-23-elmsmp-performance-report.md minus
// spawn-limits (a default must not visibly change mob density), plus
// connection-throttle=-1 (wake-on-join reconnect crowds).
const presetSpigotYML = `# TrueTick performance preset v1 — seeded once at server creation.
# This file is yours: any edit you make sticks, we never rewrite it.
# What & why: https://truetick.gg/guides/pre-tuned-server-configs
world-settings:
  default:
    entity-activation-range:
      animals: 24
      monsters: 24
      villagers: 16
      misc: 8
      water: 8
      tick-inactive-villagers: false
    merge-radius:
      item: 3.0
`

const presetBukkitYML = `# TrueTick performance preset v1 — seeded once at server creation.
# connection-throttle is disabled so players reconnecting to a waking
# server aren't rejected with "Connection throttled!".
settings:
  connection-throttle: -1
`

const presetPaperWorldYML = `# TrueTick performance preset v1 — seeded once at server creation.
# This file is yours: any edit you make sticks, we never rewrite it.
# What & why: https://truetick.gg/guides/pre-tuned-server-configs
misc:
  redstone-implementation: ALTERNATE_CURRENT
  update-pathfinding-on-block-update: false
collisions:
  max-entity-collisions: 2
tick-rates:
  container-update: 3
  grass-spread: 4
  behavior:
    villager:
      validatenearbypoi: 60
  sensor:
    villager:
      secondarypoisensor: 100
`

// DAB is Purpur's biggest entity-AI lever; set explicitly so the preset does
// not depend on upstream defaults (the guide page promises a deterministic set).
const presetPurpurYML = `# TrueTick performance preset v1 — seeded once at server creation.
# This file is yours: any edit you make sticks, we never rewrite it.
world-settings:
  default:
    dab:
      enabled: true
`

// presetFiles maps relative data-dir paths to seed contents for srv.
func presetFiles(srv store.Server) map[string]string {
	files := map[string]string{
		"spigot.yml": presetSpigotYML,
		"bukkit.yml": presetBukkitYML,
		filepath.Join("config", "paper-world-defaults.yml"): presetPaperWorldYML,
	}
	if strings.ToUpper(srv.Type) == "PURPUR" {
		files["purpur.yml"] = presetPurpurYML
	}
	return files
}

// writePresetSeed drops the perf-preset seed files into a NEW server's data
// dir. Two gates keep it seed-once: only servers stamped with a preset get
// files at all (a legacy server must not get seeded by a reprovision), and an
// existing file is never touched — after creation the configs belong to the
// admin, and a file the admin deleted must not resurrect. Deliberately called
// from Provision() only, never EnsureCurrent().
//
// Provision re-runs on a node-to-node move or a reprovision over a data dir the
// tenant has had write access to all along, so every seed goes through the jail
// (os.OpenRoot, jailfs.go): the pre-jail os.Stat called a DANGLING symlink "not
// found" and the seed was then written, and chowned, straight through it
// (sec-01). seedOwned refuses any link that leaves the data dir and never
// writes through an existing entry.
func writePresetSeed(srv store.Server, dataDir string) error {
	if !seedsFileConfigs(srv.PerfPreset) || !paperFamilyPlain(srv.Type, srv.ModpackPlatform) {
		return nil
	}
	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()
	// Seeds are written by us as root but belong to the game uid: Paper
	// rewrites these configs on boot, and a root-owned config/ directory also
	// blocks it from creating the rest of its config tree (the 2026-07-29
	// titanevents class). seedOwned hands the file and every directory it
	// creates to the data dir's owner.
	owner := j.ownerOf(".")
	for rel, content := range presetFiles(srv) {
		if err := j.seedOwned(filepath.ToSlash(rel), []byte(content), 0o644, owner); err != nil {
			return err
		}
	}
	return nil
}
