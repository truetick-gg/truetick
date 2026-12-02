// Single source for the plugin/mod tab label and item noun, derived from a
// server's TYPE. Mirrors internal/diag.TabName (tab label: PAPER/PURPUR say
// "Plugins", everything else says "Mods" — internal/diag/diag.go) and
// internal/catalog.InstallKind (item noun: "plugin" for PAPER/PURPUR, "mod"
// for FORGE/NEOFORGE/FABRIC — internal/catalog/catalog.go). Both of those
// Go functions' own doc comments describe this exact split and its history;
// this file is the TypeScript-side counterpart, and is the only place on
// this side of the language boundary allowed to compute it.
//
// Before this file existed, the split was FOUR separate inline copies on the
// TS side (web/app/dashboard/servers/[id]/page.tsx twice, ModsManager.tsx
// once, and ModCatalog.tsx's own `noun` — predating this feature by two
// weeks, 2026-08-10) and modVerdictLabel's `wrong_kind` branch had no copy at
// all — it hardcoded "plugin" — which is exactly how a FABRIC/FORGE/NEOFORGE
// owner ended up reading "this project is not a plugin for this server"
// about a mod, on a server whose panel has no Plugins tab. On the Go side
// the same split drifted three times in the 24 hours before that: five
// internal/diag suggestions hardcoded "Mods" (fixed 2026-08-23, internal/diag),
// then the mod-verdict Discord alert's tab name (fixed with diag.TabName),
// then that alert's item noun (fixed with catalog.InstallKind). One export
// per language, used at every call site that needs the split, is the only
// thing that has actually stopped the recurrence — a per-instance fix leaves
// the next author free to write the next copy wrong, which is what happened
// four times in a row on the TS side alone.
//
// ModCatalog.tsx was not caught by the review that created this file — it
// surfaced only from a deliberate repo-wide grep afterward, because it
// computed the same value ("mods" for every non-PAPER/PURPUR type) and so
// broke nothing observably. That is precisely why the sentence above ("the
// only place... allowed to compute it") is written as a rule and not a
// description: an inline copy that happens to agree today is still a copy,
// and it is the one the next author edits without knowing this file exists.
export type ModKind = {
  tab: "Plugins" | "Mods";
  singular: "plugin" | "mod";
  plural: "plugins" | "mods";
};

export function modKindFor(serverType: string | undefined): ModKind {
  if (serverType === "PAPER" || serverType === "PURPUR") {
    return { tab: "Plugins", singular: "plugin", plural: "plugins" };
  }
  return { tab: "Mods", singular: "mod", plural: "mods" };
}
