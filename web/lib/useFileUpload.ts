"use client";
import { useRef, useState } from "react";
import { uploadUrl, isArchiveName, humanSize, type FileEntryLike, type LoadResult } from "@/lib/files";
import { itemsFromFileList, overUploadLimit, type UploadItem } from "@/lib/dropEntries";
import { useConfirm } from "@/components/ui";

interface UseFileUploadArgs {
  id: string;
  /** Current folder — every uploaded file lands here, joined with its own
   *  (unmodified) name; there is no rename-on-upload. */
  path: string;
  /** The CURRENT folder's full listing (not `visibleEntries`, the
   *  filtered/sorted one FileList renders) — collision detection has to see
   *  every name actually on disk, not just whatever a filter happens to be
   *  showing right now. Same reasoning as useFileMutations' takenNames/
   *  dirNames and useFileDeletion's entries: a filter hides rows, it does
   *  not free the name. Only `.name` is read here, so the narrower
   *  FileEntryLike (lib/files.ts) is enough — this hook has no reason to
   *  know about the fuller FileEntry from the server-only-adjacent lib/api
   *  module.
   */
  entries: FileEntryLike[];
  /** Reloads the current folder and reports `done` (or a cancelled/failed
   *  variant of it) through the caller's own status line. Owned by
   *  FileBrowser (load()/reloadThenReport()) — see the comment on
   *  LoadResult (lib/files.ts) for what each outcome means. */
  reloadThenReport: (done: string) => Promise<LoadResult>;
  setMsg: (msg: string) => void;
  /** True when some OTHER mutation (a folder delete's measurement, a bulk
   *  delete, a rename/copy/create's action+reload tail) is in flight —
   *  FileBrowser's `bulkBusy || deleteBusy || mutationBusy`, deliberately
   *  NOT including this hook's own `uploading` (that guard already lives
   *  below and doubles as this hook's busy-label). Whole-branch review,
   *  Important 1: the drop zone (FileList's onDrop) is one entry point into
   *  uploadFiles, but not the only one — and disabling what RENDERS is not
   *  itself the guarantee, the same argument useFileDeletion.ts's del()
   *  already makes for its own `if (deleteBusy || bulkBusy) return;`. So
   *  this hook refuses to START a new upload while blocked, in code, not
   *  only in whatever the caller happened to leave enabled. Defaults to
   *  false so a caller that never passes it (none besides FileBrowser do)
   *  keeps behaving exactly as before. */
  blocked?: boolean;
  /** "Unpack after upload" (2026-09-07-extract-archive, Task 7): a CHAIN in
   *  this client, not a second server endpoint — after a successful upload,
   *  call the exact same extract RPC the row menu's "Extract here"
   *  (lib/useFileMutations.ts's extractHere) already calls. Only fires when
   *  the whole queue was exactly one non-folder file whose name is an
   *  archive (isArchiveName, lib/files.ts) — a folder upload (even one whose
   *  lone file happens to be an archive: the folder walk/webkitdirectory
   *  picker never hands back `dir: ""` for anything, see dropEntries.ts) and
   *  a multi-file pick are both, by design, simply not "an archive" this
   *  checkbox could mean. Defaults to false so a caller that never passes it
   *  keeps behaving exactly as before. */
  extractAfter?: boolean;
  /** The RPC itself, injected the same way `reloadThenReport` is (a test
   *  seam, and the same reason extractHere takes the imported
   *  extractArchiveAction directly rather than this hook importing it on its
   *  own) — FileBrowser.tsx passes `extractArchiveAction` (app/actions.ts).
   *  Only ever called when `extractAfter` is true and the single-archive
   *  condition above holds. */
  extractArchive?: (id: string, path: string, dest: string) => Promise<
    { ok: true; files: number; dirs: number; bytes: number } | { ok: false; error: string; timedOut?: true }
  >;
}

// Upload (picked or dropped) — a pure move out of FileBrowser.tsx (S2b-2b
// Task 4): every comment below explains behavior a caller depends on,
// carried over from where it used to live, not new reasoning written for
// the move itself.
//
// This is the ORIGIN of the "ask before you replace something" pattern the
// rest of this slice generalised onto the four name inputs (S2b-2b Tasks
// 1-2, lib/useFileMutations.ts's confirmOverwrite) — it already asked
// "Overwrite X?" (tone: "danger") per colliding file before this slice
// touched anything, and it has to come out of this move asking exactly the
// same question, in exactly the same words, the same way.
//
// Two properties are load-bearing here:
//  - Declining one file's overwrite skips ONLY that file (`continue`, not a
//    `return`) — the rest of the queue still uploads. That already held
//    before the move.
//  - The declined files are NAMED in the final message, and the "uploaded"
//    count reflects only what actually went up the wire. This did NOT hold
//    before this task: the loop already skipped a declined file correctly,
//    but the summary always read "Uploaded N files" for the original N
//    picked/dropped — counting a file the owner explicitly said not to
//    touch as if it had been uploaded. A silent partial success reads as a
//    full one; fixed here (S2b-2b Task 4, Step 2) rather than carried over
//    unchanged, with a test (web/test/use-file-upload.test.ts) pinning both
//    properties down together.
//
// Not touched by this move, and not to be touched by any future edit here
// without reading the incident first: the request shape. Each file is its
// own POST (`fetch(uploadUrl(...), { method: "POST", body: f })`), one at a
// time, never batched into a single multipart body — this project's own
// upload-route middleware truncates a request body at 10 MiB
// (web/test/file-upload-route.test.ts), and this per-file, sequential shape
// is what keeps any single upload under that ceiling regardless of how many
// files are in the queue. Changing the chunking, the limit, or the request
// shape is a known incident area, not a detail to tidy up in passing.
export function useFileUpload({
  id, path, entries, reloadThenReport, setMsg, blocked = false, extractAfter = false, extractArchive,
}: UseFileUploadArgs) {
  const confirm = useConfirm();
  // Doubles as the busy flag (`!!uploading` disables Upload/New File/New
  // Folder — see FileBrowser.tsx) AND the label the Upload button shows
  // mid-upload ("Uploading 2/5: world.zip…"), the same dual role it had
  // before the move.
  const [uploading, setUploading] = useState<string | null>(null);
  // Mirrors `id` for the per-file progress label below to read AFTER an
  // owner switches servers mid-upload — whole-branch review round 6 (Minor):
  // this hook's OWN state (`uploading`) is not reset by a switch (FileBrowser
  // is never unmounted — ServerSections keeps one instance mounted, only
  // changing `id`), so an upload started on server A kept announcing A's
  // file names under server B's toolbar after a switch. `reloadThenReport`'s
  // OWN final report is already id-guarded (it goes through
  // useFileListing.ts's commitLoad, which now checks first, round 6 H2) —
  // this per-file label runs OUTSIDE that path, on every iteration of the
  // loop, so it needs its own guard.
  const idRef = useRef(id);
  idRef.current = id;

  // Takes either the walked items of a dropped/picked FOLDER (lib/dropEntries)
  // or a plain FileList — which is the same thing with every `dir` at "", so
  // the flat case keeps behaving exactly as it always did.
  //
  // `globalThis.FileList` is the DOM type (file input / drag-drop payload) —
  // qualified explicitly for the same reason FileBrowser.tsx qualifies it:
  // this file has no FileList COMPONENT import of its own to collide with,
  // but keeping the qualifier here too means the bare name can never be
  // quietly shadowed by a future edit that adds one.
  async function uploadFiles(input: globalThis.FileList | UploadItem[] | null) {
    const items = Array.isArray(input) ? input : itemsFromFileList(input);
    if (items.length === 0 || uploading || blocked) return;
    // Refused before the first byte rather than after twenty minutes of
    // uploading: this rail is one request per file (see the header comment),
    // so past a certain size it is the wrong tool, and the message says which
    // one is the right one.
    const tooBig = overUploadLimit(items);
    if (tooBig) { setMsg(tooBig); return; }
    const forId = id; // the id THIS upload was started for, not whatever id is current when a step resolves
    const existing = new Set(entries.map(e => e.name));
    // Names declined at the per-file "Overwrite X?" prompt — reported by
    // name in the final message (see the header comment above) rather than
    // silently subtracted out of the count.
    const skipped: string[] = [];
    // Counted as each upload actually SUCCEEDS, not derived at the end from
    // `files.length - skipped.length` — a mid-queue failure (whole-branch
    // review, Important 6) means the loop stops before every non-skipped
    // file was even attempted, so that derived count would overclaim.
    let uploadedCount = 0;
    let failure: { name: string; reason: string } | null = null;
    // Collision decisions are made per TOP-LEVEL name — the folder that was
    // dropped, or a loose file's own name — never per nested file. Two
    // reasons, and the second is the honest one: a folder of 200 files would
    // otherwise be 200 modals, and `entries` lists only the CURRENT folder, so
    // the panel has not looked inside an existing folder and must not imply
    // that it has. The prompt says same-named files inside will be replaced
    // instead of claiming anything about what is actually in there.
    const asked = new Set<string>();
    const declined = new Set<string>();
    // The whole loop (and the reload after it) lives in the SAME try/finally
    // that clears `uploading` (whole-branch review, Important 3) — matching
    // useFileMutations.ts's withBusy and useFileDeletion.ts's del()/
    // bulkDelete(), which already wrap their own reload the same way. Before
    // this, `uploading` was released to null BEFORE the reload ran: the
    // panel read as fully interactive, with `entries` still holding the
    // PRE-upload listing, for the whole span of the reload. A New File typed
    // into that window can no longer silently truncate a file that just
    // finished uploading — CreateFile (S2b-2c) and Mkdir (whole-branch
    // review I1) both refuse a taken name server-side now, so the worst case
    // is a spurious 409 against a name the owner cannot yet see in the
    // (stale) listing. The guard still earns its keep: without it, the panel
    // would let the owner start a create/rename/delete against entries that
    // don't yet reflect what the upload just did, inviting exactly that kind
    // of confusing refusal (or a mutation that targets the wrong version of
    // a row) instead of preventing it.
    try {
      for (let i = 0; i < items.length; i++) {
        const { file: f, dir } = items[i];
        const top = dir ? dir.split("/")[0] : f.name;
        if (!asked.has(top)) {
          asked.add(top);
          if (existing.has(top)) {
            const ok = await confirm(dir
              ? {
                tone: "danger",
                title: `Merge into ${top}?`,
                body: "A folder with this name is already here. Files inside it with the same names will be replaced.",
                confirmLabel: "Merge",
              }
              : {
                tone: "danger",
                title: `Overwrite ${top}?`,
                body: "A file with this name already exists in this folder.",
                confirmLabel: "Overwrite",
              });
            // Skips only THIS name — the loop moves on. For a folder that
            // means its whole subtree, named once in the final message; that
            // message is what used to silently absorb a decline.
            if (!ok) { declined.add(top); skipped.push(top); }
          }
        }
        if (declined.has(top)) continue;
        const rel = dir ? `${dir}/${f.name}` : f.name;
        // Guarded (whole-branch review round 6, Minor): see this hook's own
        // `idRef` doc comment above — a switch mid-upload must not keep
        // announcing this server's file names under a DIFFERENT server's
        // toolbar.
        if (forId === idRef.current) setUploading(`Uploading ${i + 1}/${items.length}: ${rel}…`);
        try {
          // The subfolder rides in the PATH and the name stays a single
          // segment: the control plane refuses a filename that contains a
          // separator (SanitizeUploadName), while the node creates the missing
          // parent directories for the path (files.WriteStream) owned by the
          // game uid. The tree is built server-side, by the code that already
          // knows how to own it.
          const res = await fetch(uploadUrl(id, [path, dir].filter(Boolean).join("/"), f.name), { method: "POST", body: f });
          if (!res.ok) { failure = { name: rel, reason: (await res.text()) || "Upload failed" }; break; }
        } catch { failure = { name: rel, reason: "Upload failed" }; break; }
        uploadedCount++;
      }

      // Truthful label for the window between the last network call and the
      // reload actually landing: "Uploading N/M: name…" would claim a
      // request that already finished (or, for a mid-queue failure, one
      // that never started at all for the files after it).
      setUploading("Refreshing…");

      if (failure) {
        // Whole-branch review, Important 6: this used to `setMsg(...)` and
        // `return` here, skipping the reload entirely. Drop ten files, have
        // #7 fail on quota, and the owner saw only the failure while the six
        // files that DID land on disk stayed invisible — worse, re-dropping
        // the same set wouldn't even ask "Overwrite X?" for those six,
        // because `existing` above came from the never-refreshed listing.
        // reloadThenReport both reports what actually happened (how many
        // went up, and the failure) AND refreshes the listing, the same
        // path every other mutation in this codebase already reports
        // through.
        await reloadThenReport(
          `Uploaded ${uploadedCount} of ${items.length}. Failed on ${failure.name}: ${failure.reason}`
          + (skipped.length ? ` Skipped: ${skipped.join(", ")}.` : ""),
        );
        return;
      }

      const uploadMsg = skipped.length === 0
        ? `Uploaded ${items.length} file${items.length > 1 ? "s" : ""}`
        : `Uploaded ${uploadedCount} of ${items.length}. Skipped: ${skipped.join(", ")}`;

      // Unpack after upload (2026-09-07-extract-archive, Task 7): a CHAIN in
      // this client onto the exact same extract RPC "Extract here" already
      // calls — see extractArchive's own doc comment above for why this is
      // not a second endpoint. Only the single-archive shape qualifies:
      // `items.length === 1` and `skipped.length === 0` together mean this
      // one file was neither part of a multi-pick nor declined at the
      // "Overwrite X?" prompt, so `uploadedCount` is exactly 1 here (a
      // mid-queue/only-file failure already returned above); `dir === ""`
      // rules out a folder upload (even a folder whose lone file happens to
      // be an archive never carries an empty dir — see dropEntries.ts).
      const soleItem = items.length === 1 && skipped.length === 0 ? items[0] : null;
      if (extractAfter && extractArchive && soleItem && soleItem.dir === "" && isArchiveName(soleItem.file.name)) {
        const archivePath = path ? `${path}/${soleItem.file.name}` : soleItem.file.name;
        if (forId === idRef.current) setUploading(`Extracting ${soleItem.file.name}…`);
        const r = await extractArchive(id, archivePath, path);
        // Both facts, always (task brief, "decisions already made"): the
        // upload already succeeded by the time this runs, so a failed
        // extract is not "failed" — the archive is already on disk and only
        // the extract step needs retrying. The server's own refusal text is
        // surfaced verbatim (honesty-invariant / panel-security) — never
        // replaced with panel wording — the same rule extractHere's own
        // failure branch follows for the identical RPC.
        //
        // `r.timedOut` (review fallout, 2026-09-07): a timeout is not a
        // failure claim to prefix — `r.error` here is lib/api.ts's own
        // "Request timed out — the operation may still be running" (the
        // panel's 120s abort; the node's own budget is 10 min, five times
        // that, so the extract is very likely still going). Prepending
        // "Extract failed: " to it reads as "failed ... may still be
        // running" in one sentence — self-contradicting, on an operation
        // with no rollback where the archive is already on disk either way.
        // `uploadMsg` below still states the first fact (the upload landed);
        // this branch states the second (what's known about the extract)
        // without claiming an outcome nobody has actually observed yet.
        const extractMsg = r.ok
          ? `Extracted ${r.files} file${r.files === 1 ? "" : "s"} (${humanSize(r.bytes)})`
          : r.timedOut ? r.error : `Extract failed: ${r.error}`;
        if (forId === idRef.current) setUploading("Refreshing…");
        // Same ordering rule as every other mutation (see reloadThenReport in
        // FileBrowser.tsx): a message set before load() runs never survives
        // load()'s own msg reset, so the reload has to happen first. One
        // reload covers both the uploaded file and whatever the extract just
        // wrote.
        await reloadThenReport(`${uploadMsg}. ${extractMsg}`);
        return;
      }

      // Same ordering rule as every other mutation (see reloadThenReport in
      // FileBrowser.tsx): a message set before load() runs never survives
      // load()'s own msg reset, so the reload has to happen first.
      await reloadThenReport(uploadMsg);
    } finally {
      setUploading(null);
    }
  }

  return { uploadFiles, uploading };
}
