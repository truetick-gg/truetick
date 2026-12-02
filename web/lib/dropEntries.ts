"use client";

// Turning a dropped (or picked) FOLDER into the flat list of uploads the file
// manager already knows how to send.
//
// The panel could never do this before: Chrome hands a dropped directory to
// `dataTransfer.files` as a pseudo-File of size 0, which the upload loop then
// POSTed as a request body — the browser cannot read a directory as a stream,
// so it tore the request down below HTTP and the owner was told "Upload
// failed", as if the network had blinked. Nothing was ever going to work
// there; folder upload simply did not exist (found 2026-08-21, still true when
// a customer hit it again on 2026-09-06).
//
// The server side already supports this: files.WriteStream creates missing
// parent directories (owned by the game uid), and the upload handler takes a
// nested `path`. So the whole job is here — walk the tree, keep each file's
// directory prefix, and let the existing one-POST-per-file loop do the rest.

export interface UploadItem {
  file: File;
  /** Directory prefix relative to the folder being uploaded INTO. "" means the
   *  file lands directly in the current folder. Never absolute, never carries
   *  a ".." segment — see safeSegment. */
  dir: string;
}

/** Refuse a drop bigger than this many files. The upload rail is one HTTP
 *  request per file, in sequence (a shape that is deliberate — see
 *  useFileUpload.ts's header comment on the 10 MiB truncation incident), so a
 *  10k-file world folder would crawl for hours. Import takes an archive of the
 *  whole thing in one request instead. */
export const MAX_UPLOAD_FILES = 500;

/** …and bigger than this in total, for the same reason with different units. */
export const MAX_UPLOAD_BYTES = 1024 * 1024 * 1024;

// A single path segment we are willing to build a server path out of. The
// node's own jail (CleanRel) is the authority and rejects traversal there too;
// this is the panel refusing to even ASK for something that would climb out of
// the folder the owner dropped onto.
function safeSegment(name: string): boolean {
  return name !== "" && name !== "." && name !== ".."
    && !name.includes("/") && !name.includes("\\") && !name.includes("\0");
}

function joinDir(parent: string, name: string): string | null {
  if (!safeSegment(name)) return null;
  return parent ? `${parent}/${name}` : name;
}

function entryFile(entry: FileSystemFileEntry): Promise<File | null> {
  return new Promise(resolve => entry.file(f => resolve(f), () => resolve(null)));
}

// readEntries hands back a BOUNDED batch (Chrome: 100) and signals the end
// only by returning an empty array, so a folder has to be read in a loop. A
// single call looks like it works — right up to the first folder with more
// than a hundred entries, where the tail vanishes silently under a "done"
// message.
function readAll(dir: FileSystemDirectoryEntry): Promise<FileSystemEntry[]> {
  const reader = dir.createReader();
  const all: FileSystemEntry[] = [];
  return new Promise(resolve => {
    const next = () => reader.readEntries(
      batch => {
        if (batch.length === 0) { resolve(all); return; }
        all.push(...batch);
        next();
      },
      // A directory we cannot read yields what we already have rather than
      // failing the whole drop: the owner gets the files that ARE readable,
      // and the count in the final message tells the truth about it.
      () => resolve(all),
    );
    next();
  });
}

async function walk(entry: FileSystemEntry, dir: string, out: UploadItem[]): Promise<void> {
  if (entry.isFile) {
    const file = await entryFile(entry as FileSystemFileEntry);
    if (file) out.push({ file, dir });
    return;
  }
  if (!entry.isDirectory) return;
  const next = joinDir(dir, entry.name);
  if (next === null) return; // unsafe segment → the whole subtree is dropped
  for (const child of await readAll(entry as FileSystemDirectoryEntry)) {
    await walk(child, next, out);
  }
}

/** Walks whatever was dropped. Returns [] when the browser exposes no entries,
 *  which is the caller's signal to fall back to `dataTransfer.files`. */
export async function collectDropItems(items: DataTransferItemList | null): Promise<UploadItem[]> {
  if (!items) return [];
  // Read the entries SYNCHRONOUSLY. A DataTransferItemList is emptied the
  // moment the drop handler returns, so an entry fetched after the first
  // `await` below is already gone — this loop runs before any of them.
  const entries: FileSystemEntry[] = [];
  for (const item of Array.from(items)) {
    const entry = typeof item.webkitGetAsEntry === "function" ? item.webkitGetAsEntry() : null;
    if (entry) entries.push(entry);
  }
  const out: UploadItem[] = [];
  for (const entry of entries) await walk(entry, "", out);
  return out;
}

/** The picker's half of the same job: <input webkitdirectory> reports the tree
 *  through webkitRelativePath ("MyPlugin/lang/en.yml"), and a plain multi-file
 *  pick leaves it empty. */
export function itemsFromFileList(list: FileList | null): UploadItem[] {
  if (!list) return [];
  const out: UploadItem[] = [];
  for (const file of Array.from(list)) {
    const rel = (file as File & { webkitRelativePath?: string }).webkitRelativePath ?? "";
    const segments = rel ? rel.split("/").slice(0, -1) : [];
    let dir = "";
    let ok = true;
    for (const segment of segments) {
      const joined = joinDir(dir, segment);
      if (joined === null) { ok = false; break; }
      dir = joined;
    }
    if (ok) out.push({ file, dir });
  }
  return out;
}

/** The refusal that has to happen BEFORE the first byte: a message when this
 *  drop is too big for a per-file rail, null when it is fine. It names the
 *  limit and the tool that does handle that size, because "too large" without
 *  either reads as a fault rather than a wrong tool. */
export function overUploadLimit(
  items: UploadItem[],
  maxBytes: number = MAX_UPLOAD_BYTES,
): string | null {
  if (items.length > MAX_UPLOAD_FILES) {
    return `That folder has ${items.length} files, and this upload takes up to ${MAX_UPLOAD_FILES} at a time.`
      + " For a whole server or world, use Import instead.";
  }
  const total = items.reduce((sum, i) => sum + i.file.size, 0);
  if (total > maxBytes) {
    return `That folder is ${Math.round(total / (1024 * 1024))} MB, and this upload takes up to`
      + ` ${Math.round(maxBytes / (1024 * 1024))} MB at a time.`
      + " For a whole server or world, use Import instead.";
  }
  return null;
}
