// Client-safe file helpers. lib/api.ts is server-only so we declare a local
// structural type compatible with FileEntry (same shape, no import required).
// modTime is optional here (unlike the server's FileEntry, where it is always
// present): a couple of call sites — and the pre-existing test fixtures in
// files.test.ts — build entries without it, and "not reported" (optional,
// treated as 0) is exactly the "unknown" case sortEntries already has to
// handle for real data.
export type FileEntryLike = { name: string; isDir: boolean; size: number; modTime?: number };

export type SortKey = "name" | "size" | "modified";
export type SortDir = "asc" | "desc";

// Why load() (FileBrowser.tsx) did or did not refresh the listing. These
// non-"ok" cases are NOT interchangeable: "failed" means the fetch errored and
// load() has already put that error where the owner will see it — a caller
// must not overwrite it, since a stale list must not be reported as current —
// "cancelled" means the owner declined an unsaved-changes prompt and nothing
// was said yet, and "superseded" (whole-branch review, Critical C2) means the
// SERVER changed under this call while its fetch was in flight (ServerSections
// keeps one FileBrowser/useFileListing instance mounted across a switch) — the
// listing this call fetched belongs to a server that is no longer current, so
// useFileListing.ts discards the write silently and sets no message: the new
// server's own load() call is the one responsible for reporting anything.
// Folded into "failed" it would read as this server's OWN fetch failing (and
// might overwrite `msg`); folded into "cancelled" it would claim the owner
// was asked and declined, which never happened. Shared with
// useFileMutations.ts (lib/useFileMutations.ts): newFile() needs to tell "the
// reload proceeded" apart from "the owner just asked to KEEP their unsaved
// edits" before deciding whether to hand the editor over to the file it just
// created.
export type LoadResult = "ok" | "cancelled" | "failed" | "superseded";

// Validates a single entry NAME typed into the file browser's prompts (New
// Folder / Rename / Copy). Returns null when the name is usable, otherwise the
// message to show the owner.
//
// The prompts join the name onto the current folder, so anything path-shaped is
// taken literally by the API: a separator silently writes somewhere else, and a
// line break turns a paste into a directory tree. Prod evidence (firsmp,
// 2026-07-27): a pasted Skript body created
// scripts/hazelffa.sk/<script text as a folder name>, so the owner believed
// they had written a script while the file did not exist. The control-plane
// rejects control characters too (files.CleanRel); this check exists so the
// owner gets a specific message instead of a generic 400, and so a separator —
// legal in a path but not in a name — is caught at all.
export function entryNameError(name: string): string | null {
  if (/[\r\n\t]/.test(name)) {
    return "Name can't contain line breaks or tabs. Paste file contents into the editor, not into the name.";
  }
  // eslint-disable-next-line no-control-regex
  if (/[\x00-\x1f\x7f]/.test(name)) return "Name can't contain control characters.";
  const trimmed = name.trim();
  if (!trimmed) return "Name can't be empty.";
  if (trimmed.includes("/") || trimmed.includes("\\")) {
    return "Name can't contain / or \\. Create the folder first, then open it.";
  }
  if (trimmed === "." || trimmed === "..") return 'Name can\'t be "." or "..".';
  return null;
}

// Answers a DIFFERENT question than entryNameError: that one asks "is this
// even a name?" (rejects path separators, control characters, empty). This
// asks "is this name free in this folder?" — deliberately not folded into
// entryNameError, because the two checks need different inputs (this one
// needs the listing) and different callers (rename/copy want to OFFER an
// overwrite, not refuse one — Task 2 — so they must be able to call
// entryNameError without dragging this along).
//
// Backend context, current as of whole-branch review I1 (which closed
// Mkdir's half of a gap that used to be true of both): CreateFile and Mkdir
// now BOTH refuse a taken final path server-side — CreateFile via its
// O_CREATE|O_EXCL open, Mkdir via the mkdir(2) syscall's own EEXIST
// (internal/files.FileStore.{Create,Mkdir}, S2b-2c / I1) — neither is a
// pre-flight Stat (re-review Minor 1: an earlier version of this comment
// claimed one, which would be TOCTOU-prone; the actual mechanism is the
// creating syscall itself refusing, so there is no gap between "checked"
// and "created" for a second writer to land in). Both return the same
// files.ErrDestinationExists -> AlreadyExists (409) sentinel Copy/Rename
// already used, which createFileAction/mkdirAction (app/actions.ts) surface
// as the API's own destinationExistsText instead of a generic
// "Could not create"/"Could not create folder". Write is the one call left
// that still overwrites a same-kind entry (a file replacing a file) in place
// with no server-side refusal for that shape — Save's deliberate job
// (FileEditor.tsx), not a gap.
//
// So this live check is no longer the ONLY defense for create/mkdir the way
// it used to be for Mkdir specifically — the server backstops both now, the
// same way it always backstopped Create — but it still earns its keep: it
// answers before a round trip, off the same listing snapshot the panel
// already has, and it is the only place that can refuse BEFORE the
// create/mkdir dialog is even confirmed, which no server-side guard can do.
//
// The message names what is actually in the way (a FILE or a FOLDER can
// equally occupy the name — collision does not care which) and what
// confirming would have done ("already exists here"), the same way
// uploadFiles' pre-existing "Overwrite X?" confirm names the file it is
// about to replace.
export function nameTakenError(name: string, taken: ReadonlySet<string>): string | null {
  const trimmed = name.trim();
  if (!trimmed) return null; // empty is entryNameError's concern, not ours
  return taken.has(trimmed)
    ? `A file or folder named "${trimmed}" already exists here.`
    : null;
}

// Gates FileBrowser's "Extract here" row-menu item (2026-09-07-extract-archive,
// Task 6) to the archive formats ExtractArchive actually accepts —
// internal/backup's sniffArchive knows zip, tar.gz and plain tar, and
// offering the item on anything else would promise an operation guaranteed
// to fail server-side with badArchiveText. This is a client-side UX gate
// only: the server itself sniffs the archive's actual magic bytes
// (sniffArchive, internal/backup/backup.go), not
// its name — so this is deliberately case-insensitive, unlike the rest of
// this file's name handling: an uploaded archive's name comes straight from
// whatever the customer's own host called it (`archive-<ISO8601>Z.tar.gz` is
// the shape the design doc's own incident traced back to a foreign panel's
// export), never typed through entryNameError, and a wrong guess here only
// costs an owner the menu item, not a false accept the server would refuse.
export function isArchiveName(name: string): boolean {
  return /\.(zip|tar\.gz|tgz|tar)$/i.test(name);
}

// A file's last modification time, unix seconds. 0 means the owning node did
// not report one — reachable whenever the control plane is newer than an
// agent — and renders as a dash. Never guess a date for it: "—" is the honest
// answer, today's date is a lie about a file nobody looked at.
export function formatMtime(sec: number): string {
  if (!sec || sec <= 0) return "—";
  const d = new Date(sec * 1000);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")} ${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

// The same instant formatMtime renders, stated in UTC, for the row's `title`.
// formatMtime prints in the VIEWER's timezone with nothing on screen saying
// so, so two people looking at one file see two different times and neither
// matches what the node's own logs say — "why does this differ from the server
// log" is answered here rather than by spending a column on it. Returns
// undefined for an unknown time, on the same `<= 0` threshold formatMtime uses:
// no reported time is not a time, and a tooltip claiming 1970 is worse than no
// tooltip.
export function mtimeTitle(sec: number): string | undefined {
  if (!sec || sec <= 0) return undefined;
  return `${new Date(sec * 1000).toISOString().replace(/\.\d{3}Z$/, "Z")} (UTC)`;
}

export function humanSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  // Picking the tier from the raw byte count and rounding separately for
  // display can disagree at a power-of-1024 seam: 1024**2 - 1 bytes is
  // 1023.999... KB — under the 1 MB byte threshold, so it takes the KB
  // branch — but toFixed(1) rounds the DISPLAYED number up to "1024.0",
  // printing "1024.0 KB" instead of "1.0 MB". So the tier is chosen from the
  // value that will actually be PRINTED: promote to the next unit whenever
  // rounding it to one decimal would reach 1024. A server's data directory
  // does not reach a terabyte, so GB is the last tier — once there, a value
  // has nowhere further to go and prints as-is however large it gets.
  const units = ["KB", "MB", "GB"] as const;
  let value = bytes / 1024;
  let unit = 0;
  while (unit < units.length - 1 && Number(value.toFixed(1)) >= 1024) {
    value /= 1024;
    unit++;
  }
  return `${value.toFixed(1)} ${units[unit]}`;
}

// Structural mirror of lib/api.ts's PathStat (which is server-only). `truncated`
// means the node's walk stopped early, so every count is a LOWER BOUND.
export type PathStatLike = { files: number; dirs: number; bytes: number; truncated: boolean };

function countPhrase(s: PathStatLike): string {
  const files = `${s.files} file${s.files === 1 ? "" : "s"}`;
  const dirs = s.dirs > 0 ? `, ${s.dirs} folder${s.dirs === 1 ? "" : "s"}` : "";
  return `${files}${dirs}, ${humanSize(s.bytes)}`;
}

// The whole body of the folder-delete dialog, from a real measurement — or
// from the honest absence of one (`stat === null`). It returns the FULL text,
// including the closing "This cannot be undone.", precisely so no caller has
// to compose sentences around numbers it does not understand.
//
// The first version of this was a one-liner that prefixed "more than " onto
// the file count: `more than 0 files, 1 folder, 0 B — all of it.` Two defects
// in one line. "more than" does not distribute over a comma list in English,
// so the folder count and the byte size read as exact. And the backend's
// statWalk (internal/files/files.go) aborts the ENTIRE walk at the first
// subdirectory it cannot open — so a 40 GB world whose first subdirectory is
// unreadable measures {files: 0, dirs: 1, bytes: 0, truncated: true}, and that
// line told the owner the folder was empty at the exact moment they were about
// to destroy it irreversibly.
//
// So the hedge is not a prefix. It is the first sentence, it names what the
// numbers are ("counted before the walk stopped… not a total"), and the
// numbers never appear without it.
//
// `subject` names what was being measured — "this folder" (the default, for
// a single folder) or a bulk caller's own noun phrase ("the selection"). It
// is threaded in as a prepositional-phrase target ("measure ${subject}",
// "inside", "counted or not") rather than a pronoun ("it"/"they"), on
// purpose: a pronoun would need subject-verb agreement that differs between
// "this folder contains" and "these 3 folders contain", and getting that
// wrong reads as broken grammar at exactly the moment the owner needs to
// trust the number in front of them. One function, one hedge, so a bulk
// delete's "could not measure" can never drift from a single delete's.
export function folderDeleteBody(stat: PathStatLike | null, subject = "this folder"): string {
  if (!stat) {
    // No measurement is not permission to guess a number. It is also not
    // automatically permanent: S1 answers a node whose agent predates the
    // StatPath RPC with "this node is updating, try again shortly", and the
    // transport can simply have failed — waiting beats deleting blind.
    return `We could not measure ${subject}, so we cannot say what is inside. ` +
      "That can pass on its own: if the node is mid-update, try again shortly. " +
      "Deleting removes everything inside. This cannot be undone.";
  }
  if (stat.truncated) {
    return `We could not finish measuring ${subject}. ` +
      `Counted before the walk stopped: ${countPhrase(stat)}. That is how far we got, not a total, ` +
      "and what is inside may be far larger. " +
      // The comma is load-bearing: "everything counted or not" (no comma)
      // parses as "everything counted-or-not" — a category — rather than
      // "everything, counted or not" — everything, whether or not it got
      // counted — which is the reassurance this sentence exists to deny.
      "Deleting removes everything, counted or not. This cannot be undone.";
  }
  return `${countPhrase(stat)}, all of it. This cannot be undone.`;
}

// Names the selected entries so a destructive confirm dialog shows what it is
// actually about to destroy, rather than only an aggregate count — load-
// bearing specifically because bulk selection survives a filter change: an
// owner can select a folder, then type a filter that hides it, and without
// this the confirm dialog would never once show that folder's name.
// Truncates past `max`: a dialog is not the place to enumerate hundreds of
// names, but "+12 more" still discloses the SCALE honestly rather than
// silently dropping them.
export function selectionNames(names: string[], max = 5): string {
  if (names.length <= max) return names.join(", ");
  return `${names.slice(0, max).join(", ")}, +${names.length - max} more`;
}

// One entry as bulkDeleteGate needs it: enough to tell a file from a folder
// and to know a file's already-known size without a StatPath round trip.
export type BulkSelectableEntry = { name: string; isDir: boolean; size: number };

// The outcome of measuring one selected folder — `stat: null` means the
// measurement failed (an error, or the transport itself rejected); the
// caller never distinguishes those two, and neither does this.
export type BulkStatResult = { name: string; stat: PathStatLike | null };

export type BulkDeleteGate = {
  /** How many selected entries were actually resolved against the current listing (files + folders). */
  count: number;
  /** Sum across the whole selection, or null if any selected folder's measurement failed. */
  sum: PathStatLike | null;
  /** Full confirm-dialog body — names the selection, then reuses folderDeleteBody's wording for the measured (or unmeasured/truncated) sum. */
  body: string;
  /** The word the owner must type when the gate fires: the folder's own name for a single-folder selection, otherwise "delete". Undefined when a plain confirm is enough. */
  requireText: string | undefined;
};

// The measure -> sum -> gate decision for a bulk delete, as a pure function
// of what was selected and what StatPath returned for each selected FOLDER
// (a selected file needs no measurement — its size is already in `entries`).
// Kept here, next to folderDeleteBody/isDangerousFolder, rather than inline
// in FileBrowser, so the arithmetic gets a direct unit test: a component test
// can only reach it through a rendered dialog's text, which is exactly how an
// under-counting bug (dirs summed from StatPath's nested count, but never the
// selected folders themselves) shipped past six passing component tests.
//
// `entries`/`selected` are resolved together (not just a pre-filtered list)
// so the caller can pass the exact same two values it used to decide WHICH
// folders to measure — the resulting selEntries here must be the identical
// set `statResults` was actually computed for, or the sum silently drifts
// from what was measured.
export function bulkDeleteGate(
  entries: BulkSelectableEntry[],
  selected: Set<string>,
  levelName: string | null | undefined,
  statResults: BulkStatResult[],
): BulkDeleteGate {
  const selEntries = entries.filter(e => selected.has(e.name));
  const dirEntries = selEntries.filter(e => e.isDir);
  const fileEntries = selEntries.filter(e => !e.isDir);
  const anyDangerous = dirEntries.some(e => isDangerousFolder(e.name, levelName));

  // A PRECONDITION, checked, rather than a convention the caller happens to
  // honour: the reduce below sums `statResults` while `dirEntries` is
  // re-derived from (entries, selected) — nothing ties one to the other. The
  // caller freezes a snapshot so they cannot disagree today, which makes this
  // latent rather than live; the failure it prevents is an UNDER-COUNT in the
  // dialog for an irreversible recursive delete (a measurement missing for a
  // selected folder simply contributes nothing) with the sum still presented
  // as a finished measurement, because nothing in the arithmetic notices. A
  // mismatch is not a smaller number — it is not knowing, so it takes the
  // same branch as a failed measurement, which is stricter, never laxer.
  // Correspondence is by NAME (unique within one folder listing) and both
  // ways, so neither a missing result nor a stale extra one can slip through;
  // order is irrelevant.
  const dirNames = new Set(dirEntries.map(e => e.name));
  const measuredNames = new Set(statResults.map(r => r.name));
  const measurementsCoverSelection =
    statResults.length === dirEntries.length &&
    dirEntries.every(e => measuredNames.has(e.name)) &&
    statResults.every(r => dirNames.has(r.name));
  const anyFailed = !measurementsCoverSelection || statResults.some(r => !r.stat);

  let sum: PathStatLike | null = null;
  if (!anyFailed) {
    sum = {
      files: statResults.reduce((a, r) => a + r.stat!.files, 0) + fileEntries.length,
      // statWalk never counts the root of its own walk (see folderDeleteBody's
      // doc comment above) — `stat.dirs` is strictly what's NESTED inside a
      // selected folder. Each selected folder is ALSO, itself, one folder
      // about to be destroyed, so it has to be added on top of the nested
      // count here, the same way a selected FILE is added on top via
      // fileEntries.length just above. Omitting this undercounts: two
      // selected folders containing one subdirectory between them summed to
      // "1 folder" while three directories were actually about to go.
      dirs: statResults.reduce((a, r) => a + r.stat!.dirs, 0) + dirEntries.length,
      bytes: statResults.reduce((a, r) => a + r.stat!.bytes, 0) + fileEntries.reduce((a, e) => a + e.size, 0),
      truncated: statResults.some(r => r.stat!.truncated),
    };
  }

  // A selection of exactly one folder is the SAME act as deleting it from its
  // row menu, which has always asked for that folder's name — so it asks for
  // the name here too. The generic "delete" is only right when there is no
  // single name to ask for (a mixed or multi-entry selection); for one folder
  // it is strictly weaker than the path sitting next to it, and it is the word
  // a bulk-deleting owner types reflexively, whereas the folder's own name is
  // the one that makes them look at what they actually picked.
  const soleFolder = selEntries.length === 1 && dirEntries.length === 1 ? dirEntries[0].name : undefined;

  return {
    count: selEntries.length,
    sum,
    body: `Selected: ${selectionNames(selEntries.map(e => e.name))}. ${folderDeleteBody(sum, "the selection")}`,
    requireText: needsTypedConfirmation(sum, anyDangerous) ? (soleFolder ?? "delete") : undefined,
  };
}

// The single OR-chain that decides whether an irreversible delete demands
// TYPED confirmation rather than a plain click-through. Shared by the
// single-folder dialog (del(), FileBrowser.tsx) and the bulk dialog
// (bulkDeleteGate above) so a changed threshold or a new trigger is one
// edit with one test, not two call sites that can silently diverge — this
// is exactly the rule an irreversible delete's safety rests on.
//
// `stat === null` (measurement failed or was never taken) triggers it same
// as a dangerous name or an oversized/truncated walk: not measuring is a
// reason to be STRICTER, never laxer.
export function needsTypedConfirmation(stat: PathStatLike | null, dangerous: boolean): boolean {
  return !stat || dangerous || stat.files > 1000 || stat.truncated;
}

// Folders whose loss ends the server, not just a file: the world, and
// everything that makes it behave the way the owner configured it. Deleting
// these asks for the name to be typed, no matter how small they measure.
const DANGEROUS = /^(world|world_nether|world_the_end|plugins|mods|config|configs)$/i;

// A hardcoded list only protects servers whose world is called "world". Set
// level-name=smp and the folder that IS the server is "smp" — and a lightly
// played world sits well under the 1000-file threshold, so it would otherwise
// get the plain one-click dialog. `levelName` comes from the server's own
// server.properties; blank means we don't know it, which must not turn the
// suffix forms into a match on "_nether".
export function isDangerousFolder(name: string, levelName?: string | null): boolean {
  if (DANGEROUS.test(name)) return true;
  const level = (levelName ?? "").trim().toLowerCase();
  if (!level) return false;
  const n = name.toLowerCase();
  return n === level || n === `${level}_nether` || n === `${level}_the_end`;
}

// Folders sort first under every key: a directory has no size and (here) no
// reported mod time, so interleaving it with files by either column would be
// noise, not information — the one thing a directory can be meaningfully
// ranked by is its name, which is what the "name" key already does.
//
// Within "modified", an unknown mod time is not a timestamp — it is the node
// not having reported one — so it is pinned to the END of its group in BOTH
// directions, by an explicit branch rather than by reversing the ascending
// order for desc: reversing would put unknowns at the TOP of a newest-first
// sort instead. Sorting it as a real value would let an unreported file
// float to the top of a newest-first list and read as the most recently
// touched file in the folder — the opposite of true.
//
// "Unknown" is `<= 0`, matching formatMtime's threshold exactly (both live
// here in this file). A negative value is not a real mod time either — if
// the two disagreed, a negative value would render as "—" (formatMtime) but
// sort as an ancient real timestamp, which is the same lie in a different
// place: a file the UI admits it knows nothing about would still claim a
// definite position on the newest/oldest axis.
export function sortEntries<T extends FileEntryLike>(
  entries: T[],
  key: SortKey = "name",
  dir: SortDir = "asc",
): T[] {
  const mul = dir === "asc" ? 1 : -1;
  const byName = (a: T, b: T) => a.name.localeCompare(b.name, undefined, { sensitivity: "base" });
  const unknownMtime = (v: number) => v <= 0;
  return [...entries].sort((a, b) => {
    if (a.isDir !== b.isDir) return a.isDir ? -1 : 1;
    switch (key) {
      case "size":
        return (a.size - b.size) * mul || byName(a, b);
      case "modified": {
        const av = a.modTime ?? 0;
        const bv = b.modTime ?? 0;
        const aUnknown = unknownMtime(av);
        const bUnknown = unknownMtime(bv);
        if (aUnknown && bUnknown) return byName(a, b);
        if (aUnknown) return 1;   // unknown always last…
        if (bUnknown) return -1;  // …regardless of `dir`.
        return (av - bv) * mul || byName(a, b);
      }
      case "name":
      default:
        return byName(a, b) * mul;
    }
  });
}

// Builds the panel upload-route URL for a file picked/dropped into `path`
// (the current folder, "" = data root). path and filename are query-encoded
// (URLSearchParams) so spaces and unicode names round-trip intact.
export function uploadUrl(id: string, path: string, filename: string): string {
  const qs = new URLSearchParams({ path, filename });
  return `/dashboard/servers/${encodeURIComponent(id)}/files/upload?${qs.toString()}`;
}

// Builds the panel download-route URL for a specific file at `path`.
// path is query-encoded (URLSearchParams) so spaces and unicode names round-trip intact.
export function downloadUrl(id: string, path: string): string {
  const qs = new URLSearchParams({ path });
  return `/dashboard/servers/${id}/files/download?${qs.toString()}`;
}
