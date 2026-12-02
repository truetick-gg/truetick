// What the control-plane reports after a world import (api.ImportedWorlds).
// `activated` is set only when the import had to repoint level-name; `active`
// always names the world the server will boot next. `pending` alone means the
// import was still running when the control-plane answered (see IMPORT_PENDING).
export type ImportedWorlds = { activated?: string; found: string[]; active: string; pending?: boolean };

// IMPORT_PENDING is the line for an import that was still running when the
// control-plane answered (R-N4 B7b): it saves the server's current files first
// — "Before world import" — and on a large server that outlasts the request.
// Nothing about the worlds is settled yet, so it names none.
export const IMPORT_PENDING =
  "Import started. The server's current files are saved first, which takes a few minutes on a large server. The server can be started once it finishes; the Audit tab shows how it ended.";

// importResultMessage turns that report into the line the owner reads.
//
// The panel used to say "World imported — start the server to load it." for
// every 2xx, which was false whenever the archive's world folder was not the
// one level-name points at: the server started and generated a fresh world
// beside the imported one, and the owner had no way to tell from the panel
// (essenceevents, 2026-08-25 — three hours of deleting world/ by hand). Each
// branch here says only what happened.
export function importResultMessage(r: ImportedWorlds): string {
  if (r.activated) {
    return `Imported. Active world set to "${r.activated}". Start the server to load it.`;
  }
  if (r.found.length === 0) {
    // "at the top level", not "in the archive": the scan reads the data
    // root only, so a world nested one folder deep (MyServer/world/) is
    // there and simply not where a server boots from.
    return "Imported, but no world folder turned up at the top level. Check the Files tab to see what arrived.";
  }
  if (r.found.includes(r.active)) {
    return "World imported. Start the server to load it.";
  }
  return `Imported ${r.found.length} worlds (${r.found.join(", ")}). This server still boots "${r.active}". Pick the one you want in Worlds, then start.`;
}

// importMessageFromBody is what the panel actually calls: it owns the parse,
// so an unreadable body cannot surface as a failed import. By the time this
// runs the control-plane has already answered 2xx — the archive is extracted
// and level-name is settled. Claiming failure there would send the owner back
// to re-upload the whole archive for nothing.
//
// The fallback deliberately does NOT say the world will load: we could not
// read which world the server will boot, so it points at the one screen that
// always knows.
export function importMessageFromBody(raw: string): string {
  try {
    const parsed = JSON.parse(raw) as ImportedWorlds;
    if (parsed && parsed.pending === true) return IMPORT_PENDING;
    if (parsed && Array.isArray(parsed.found) && typeof parsed.active === "string") {
      return importResultMessage(parsed);
    }
  } catch {
    // fall through to the honest, content-free line
  }
  return "Imported. Open the Worlds tab to see which world the server will load, then start.";
}
