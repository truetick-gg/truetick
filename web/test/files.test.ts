import { describe, it, expect } from "vitest";
import { humanSize, sortEntries, uploadUrl, folderDeleteBody, isDangerousFolder, formatMtime, mtimeTitle, bulkDeleteGate, selectionNames, needsTypedConfirmation, isArchiveName } from "@/lib/files";

describe("humanSize", () => {
  it("humanizes bytes", () => {
    expect(humanSize(512)).toBe("512 B");
    expect(humanSize(2048)).toBe("2.0 KB");
    expect(humanSize(12_345_678)).toBe("11.8 MB");
  });

  it("stays in MB comfortably below the 1 GiB boundary", () => {
    // 999 MB — ~25 MB from the seam, so this alone cannot see an off-by-one
    // at the boundary itself. Kept as a coarse sanity check; the seam tests
    // below are what actually prove the boundary is right.
    expect(humanSize(999 * 1024 * 1024)).toBe("999.0 MB");
  });

  it("switches to a GB tier at and above 1 GiB", () => {
    // Before this tier, a folder-delete dialog's headline number — the exact
    // thing it exists to make legible before an irreversible delete — could
    // render as "40960.0 MB" for a 40 GB world. Five-digit MB is not
    // something a person sizes up at a glance.
    expect(humanSize(1024 * 1024 * 1024)).toBe("1.0 GB");
    expect(humanSize(40 * 1024 * 1024 * 1024)).toBe("40.0 GB");
  });

  // Tier selection on raw bytes and display rounding to one decimal can
  // disagree right at a power-of-1024 boundary: 1024**2 - 1 bytes is
  // 1023.999... KB, which is still < the 1 MB byte threshold so it takes the
  // KB branch — but .toFixed(1) rounds the DISPLAYED number up to "1024.0",
  // printing "1024.0 KB" instead of "1.0 MB". The same failure recurs one
  // tier up at the GB boundary, which is exactly the unreadable number the
  // GB tier was added to eliminate — a fix that closes the symptom at one
  // boundary while leaving it at the next is not actually fixed. The tier
  // must be picked from the ROUNDED value, not the raw byte count.
  it("promotes to the next unit whenever the rounded value would print as 1024, not just when raw bytes cross the tier threshold", () => {
    expect(humanSize(1024 ** 2 - 1)).toBe("1.0 MB"); // NOT "1024.0 KB"
    expect(humanSize(1024 ** 3 - 1)).toBe("1.0 GB"); // NOT "1024.0 MB"
    // A hair further below the GB seam, the rounded MB value is 1023.9 —
    // genuinely short of 1024 — so this must NOT be promoted. Promoting
    // everything near the seam (rather than only what rounding demands)
    // would just move the same bug to a different set of inputs.
    expect(humanSize(1024 ** 3 - 52429)).toBe("1023.9 MB");
  });

  it("never prints a number that starts with '1024.', at any input straddling either seam", () => {
    const seams = [1024 ** 2, 1024 ** 3];
    for (const seam of seams) {
      for (const delta of [-5, -2, -1, 0, 1, 2, 5]) {
        const out = humanSize(seam + delta);
        expect(out.startsWith("1024.")).toBe(false);
      }
    }
  });
});

describe("sortEntries", () => {
  function f(name: string, size: number, modTime = 0) {
    return { name, isDir: false, size, modTime };
  }
  function d(name: string) {
    return { name, isDir: true, size: 0, modTime: 0 };
  }

  it("sorts dirs first, then alphabetically (case-insensitive)", () => {
    const out = sortEntries([
      { name: "b.txt", isDir: false, size: 1 },
      { name: "world", isDir: true, size: 0 },
      { name: "A.txt", isDir: false, size: 1 },
      { name: "config", isDir: true, size: 0 },
    ]);
    expect(out.map(e => e.name)).toEqual(["config", "world", "A.txt", "b.txt"]);
  });

  it("keeps folders first no matter which column sorts", () => {
    // A folder has no meaningful size and (here) no reported mod time;
    // interleaving folders with files turns the list into noise whichever
    // column is picked.
    const es = [f("b.txt", 10), d("zeta"), f("a.txt", 20), d("alpha")];
    for (const key of ["name", "size", "modified"] as const) {
      const out = sortEntries(es, key, "asc");
      expect(out.slice(0, 2).every(e => e.isDir)).toBe(true);
    }
  });

  it("sorts by size, both directions", () => {
    const es = [f("mid.txt", 100), f("small.txt", 10), f("big.txt", 1000)];
    expect(sortEntries(es, "size", "asc").map(e => e.name))
      .toEqual(["small.txt", "mid.txt", "big.txt"]);
    expect(sortEntries(es, "size", "desc").map(e => e.name))
      .toEqual(["big.txt", "mid.txt", "small.txt"]);
  });

  it("sorts by modified, both directions", () => {
    const es = [f("mid.txt", 1, 2000), f("old.txt", 1, 1000), f("new.txt", 1, 3000)];
    expect(sortEntries(es, "modified", "asc").map(e => e.name))
      .toEqual(["old.txt", "mid.txt", "new.txt"]);
    expect(sortEntries(es, "modified", "desc").map(e => e.name))
      .toEqual(["new.txt", "mid.txt", "old.txt"]);
  });

  it("puts unknown mod times last, not first, when sorting by modified", () => {
    // 0 means "the node did not report a time", not "the oldest file in the
    // folder". Sorting it as a real value would let an unreported file float
    // to the top of a newest-first (desc) sort and read as the most recently
    // touched file — the opposite of the truth. Checked in BOTH directions:
    // an implementation that treats 0 as the smallest number would pass
    // ascending (0 legitimately sorts first there) but fail descending.
    const es = [f("unknown.txt", 1, 0), f("old.txt", 1, 1000), f("new.txt", 1, 3000)];
    expect(sortEntries(es, "modified", "asc").at(-1)?.name).toBe("unknown.txt");
    expect(sortEntries(es, "modified", "desc").at(-1)?.name).toBe("unknown.txt");
  });

  // formatMtime (below) treats any sec <= 0 as unknown and renders "—". If
  // the comparator only special-cased exactly 0, a negative value would
  // display as "—" (admitting we know nothing) while sorting as an ancient
  // real timestamp (claiming a definite position on the newest/oldest axis)
  // — the same lie formatMtime exists to avoid, told by the other half of
  // the same feature.
  it("treats a negative mod time as unknown too, matching formatMtime's <= 0 threshold", () => {
    const es = [f("negative.txt", 1, -5), f("old.txt", 1, 1000), f("new.txt", 1, 3000)];
    expect(sortEntries(es, "modified", "asc").at(-1)?.name).toBe("negative.txt");
    expect(sortEntries(es, "modified", "desc").at(-1)?.name).toBe("negative.txt");
  });
});

describe("folderDeleteBody", () => {
  it("states a finished measurement as the total it is", () => {
    const body = folderDeleteBody({ files: 4, dirs: 1, bytes: 2048, truncated: false });
    expect(body).toContain("4 files, 1 folder, 2.0 KB");
    expect(body).toContain("all of it");
    expect(body).toContain("cannot be undone");
    // The hedges belong to the truncated branch only — attaching them to a
    // complete measurement would train owners to distrust every count.
    expect(body).not.toMatch(/could not finish|may be far larger/i);
  });

  it("says folder, singular, for exactly one, and drops the clause at zero", () => {
    expect(folderDeleteBody({ files: 1, dirs: 1, bytes: 10, truncated: false })).toContain("1 file, 1 folder,");
    expect(folderDeleteBody({ files: 2, dirs: 0, bytes: 10, truncated: false })).toContain("2 files, 10 B");
  });

  // The reason this function exists. The old copy prefixed "more than " onto
  // the file count of a comma list: "more than 0 files, 1 folder, 0 B — all of
  // it." "more than" does not distribute over a comma list in English, so the
  // folder count and the size read as exact, and at zero the whole line reads
  // as "this folder is empty" — at the exact moment the owner is about to
  // destroy it irreversibly. And zero is REACHABLE: the backend's statWalk
  // aborts the ENTIRE walk at the first unreadable subdirectory, so a 40 GB
  // world whose first subdirectory cannot be opened returns
  // {files: 0, dirs: 1, bytes: 0, truncated: true}.
  it("never lets a lower bound read as a total, even when everything it counted is zero", () => {
    const body = folderDeleteBody({ files: 0, dirs: 1, bytes: 0, truncated: true });
    // The disclaimer is its own sentence and comes FIRST — a reader who stops
    // after one sentence still knows the numbers are not to be trusted.
    expect(body.startsWith("We could not finish measuring this folder.")).toBe(true);
    // The numbers never appear without the sentence that says what they are.
    expect(body.indexOf("0 files")).toBeGreaterThan(body.indexOf("stopped"));
    expect(body).toContain("not a total");
    expect(body).toMatch(/may be far larger/);
    // Pinned WITH the comma: "everything counted or not" (no comma) parses
    // as a category ("everything counted-or-not") instead of "everything,
    // whether or not it got counted" — the opposite reassurance. A bare
    // toContain("counted or not") would not have caught that regression.
    expect(body).toContain("everything, counted or not.");
    // No reading of this says the folder is empty or holds only what we saw.
    expect(body).not.toMatch(/empty|nothing/i);
    // And specifically not the ambiguous prefix this replaced.
    expect(body).not.toMatch(/more than/i);
  });

  it("hedges a truncated walk the same way when the numbers are large", () => {
    const body = folderDeleteBody({ files: 100000, dirs: 12, bytes: 5e9, truncated: true });
    expect(body.startsWith("We could not finish measuring this folder.")).toBe(true);
    expect(body).toContain("100000 files, 12 folders");
    expect(body).toContain("not a total");
  });

  it("does not invent a count when there was no measurement at all, and says the failure can pass", () => {
    const body = folderDeleteBody(null);
    expect(body).toMatch(/could not measure/i);
    expect(body).not.toMatch(/\d+ files/);
    // S1 distinguishes a node whose agent predates the StatPath RPC
    // ("this node is updating, try again shortly"). Waiting a minute is
    // better advice than typing the name and deleting blind.
    expect(body).toMatch(/again shortly/i);
    expect(body).toContain("cannot be undone");
  });
});

describe("needsTypedConfirmation", () => {
  // The single OR-chain that gates typed confirmation for BOTH del() and
  // bulkDeleteGate. Each trigger tested in isolation (the others held at
  // their harmless value) so a broken threshold or a dropped trigger can't
  // hide behind a different one firing instead — plus the negative case,
  // without which an "always true" implementation would pass every trigger
  // test above it.
  const safe = { files: 1, dirs: 0, bytes: 1, truncated: false };

  it("requires confirmation when the folder could not be measured at all", () => {
    expect(needsTypedConfirmation(null, false)).toBe(true);
  });

  it("requires confirmation for a dangerous folder regardless of how small it measures", () => {
    expect(needsTypedConfirmation(safe, true)).toBe(true);
  });

  it("requires confirmation once the file count exceeds 1000", () => {
    expect(needsTypedConfirmation({ ...safe, files: 1001 }, false)).toBe(true);
  });

  it("requires confirmation when the walk was truncated", () => {
    expect(needsTypedConfirmation({ ...safe, truncated: true }, false)).toBe(true);
  });

  it("does not require confirmation for a small, safe, fully-measured, non-dangerous folder", () => {
    expect(needsTypedConfirmation(safe, false)).toBe(false);
  });
});

describe("isDangerousFolder", () => {
  it("covers the folders that ARE the server", () => {
    for (const n of ["world", "world_nether", "world_the_end", "plugins", "mods", "config", "configs"]) {
      expect(isDangerousFolder(n)).toBe(true);
    }
    expect(isDangerousFolder("WORLD")).toBe(true);
    expect(isDangerousFolder("notes")).toBe(false);
    expect(isDangerousFolder("logs")).toBe(false);
  });

  // A hardcoded name list only protects servers whose level-name is the
  // default. Set level-name=smp and the folder that IS the world is called
  // "smp" — and a lightly played world sits under the 1000-file threshold, so
  // it would get the plain one-click dialog.
  it("treats the server's own level-name and its dimension folders as dangerous", () => {
    expect(isDangerousFolder("smp", "smp")).toBe(true);
    expect(isDangerousFolder("smp_nether", "smp")).toBe(true);
    expect(isDangerousFolder("smp_the_end", "smp")).toBe(true);
    expect(isDangerousFolder("SMP_Nether", "smp")).toBe(true);
    expect(isDangerousFolder("smp", undefined)).toBe(false);
    expect(isDangerousFolder("notes", "smp")).toBe(false);
  });

  it("does not let a blank level-name make ordinary folders dangerous", () => {
    // level-name unset/blank must not turn "" into a matching prefix and make
    // a folder literally named "_nether" (or every folder) the world.
    expect(isDangerousFolder("_nether", "")).toBe(false);
    expect(isDangerousFolder("_nether", "   ")).toBe(false);
    expect(isDangerousFolder("notes", "")).toBe(false);
  });
});

// Gates FileBrowser's "Extract here" row-menu item (2026-09-07-extract-archive,
// Task 6) — review finding: the integration test (file-extract.test.tsx) only
// ever exercises one accepted name (a .tar.gz) and one rejected one
// (server.properties), so it proves the menu item is WIRED to this predicate
// without proving anything about the predicate's own shape. Narrowing the
// regex to ".tar.gz" only, or dropping its case-insensitive flag, passes that
// whole suite untouched — these tests exist specifically to pin the
// extensions and the case behavior the integration test never touches.
describe("isArchiveName", () => {
  it("accepts all four archive extensions the server extracts", () => {
    expect(isArchiveName("backup.zip")).toBe(true);
    expect(isArchiveName("backup.tar.gz")).toBe(true);
    expect(isArchiveName("backup.tgz")).toBe(true);
    expect(isArchiveName("backup.tar")).toBe(true);
  });

  // Case-insensitive on purpose (lib/files.ts's own comment): the server
  // sniffs the archive's magic bytes, not its name, so this is a client-side
  // UX gate only — a wrong guess here costs the owner the menu item, never a
  // false accept the server would go on to refuse. An uploaded archive's name
  // comes straight from whatever the customer's own host called it, never
  // typed through entryNameError, so it can arrive in any case.
  it("is case-insensitive", () => {
    expect(isArchiveName("BACKUP.ZIP")).toBe(true);
    expect(isArchiveName("Backup.Tar.Gz")).toBe(true);
    expect(isArchiveName("backup.TGZ")).toBe(true);
    expect(isArchiveName("BACKUP.TAR")).toBe(true);
  });

  it("requires the extension at the END of the name, not merely present in it", () => {
    expect(isArchiveName("backup.zip.bak")).toBe(false);
    expect(isArchiveName("backup.tar.gz.part")).toBe(false);
    expect(isArchiveName("notazip.zipper")).toBe(false);
    expect(isArchiveName("backup.tar.bak")).toBe(false);
    expect(isArchiveName("guitar")).toBe(false);
  });

  it("rejects names with no archive extension at all", () => {
    expect(isArchiveName("server.properties")).toBe(false);
    expect(isArchiveName("plugins")).toBe(false);
    expect(isArchiveName("world.dat")).toBe(false);
  });
});

describe("bulkDeleteGate", () => {
  const entries = [
    { name: "notes", isDir: true, size: 0 },
    { name: "backups", isDir: true, size: 0 },
    { name: "world", isDir: true, size: 0 },
    { name: "readme.txt", isDir: false, size: 120 },
    { name: "todo.txt", isDir: false, size: 30 },
  ];

  // The bug a component test alone let through: a selected folder's `dirs`
  // came SOLELY from summing stat.dirs (nested content), never adding the
  // selected folders themselves — so two folders with one nested subdir
  // between them rendered "1 folder" while three were actually being
  // destroyed. This is the direct, fast-to-run proof the arithmetic is
  // right; a rendered-dialog assertion can only ever exercise it indirectly.
  it("sums measured folder contents AND counts each selected folder itself, not just what's nested inside it", () => {
    const gate = bulkDeleteGate(
      entries,
      new Set(["notes", "backups"]),
      undefined,
      [
        { name: "notes", stat: { files: 3, dirs: 1, bytes: 300, truncated: false } },
        { name: "backups", stat: { files: 5, dirs: 0, bytes: 700, truncated: false } },
      ],
    );
    // 1 dir nested under notes + notes and backups themselves = 3.
    expect(gate.sum).toEqual({ files: 8, dirs: 3, bytes: 1000, truncated: false });
  });

  it("adds directly selected files without measuring them", () => {
    const gate = bulkDeleteGate(entries, new Set(["readme.txt", "todo.txt"]), undefined, []);
    expect(gate.sum).toEqual({ files: 2, dirs: 0, bytes: 150, truncated: false });
    expect(gate.count).toBe(2);
  });

  it("collapses the whole sum to null when any selected folder's measurement failed", () => {
    // Not "excludes the failed folder from the total" — the WHOLE selection
    // moves to the unmeasured branch, even though "notes" measured fine.
    const gate = bulkDeleteGate(
      entries,
      new Set(["notes", "backups"]),
      undefined,
      [
        { name: "notes", stat: { files: 3, dirs: 0, bytes: 300, truncated: false } },
        { name: "backups", stat: null },
      ],
    );
    expect(gate.sum).toBeNull();
    expect(gate.requireText).toBe("delete");
  });

  // The gate re-derives WHICH folders are being deleted from (entries,
  // selected), then reduces over a statResults array it never matches to
  // them. Today the caller freezes a snapshot so the two cannot disagree —
  // which makes this latent, not live. But the failure mode is an UNDER-COUNT
  // in the dialog for an irreversible recursive delete, with anyFailed
  // staying false so nothing hedges the number: exactly the reading
  // folderDeleteBody exists to prevent. A precondition makes it structurally
  // unreachable instead of conventionally avoided.
  it("refuses to sum measurements that do not cover every selected folder", () => {
    const gate = bulkDeleteGate(
      entries,
      new Set(["notes", "backups"]),
      undefined,
      // backups was never measured — its contents would silently vanish from
      // the total while the dialog still read as a finished measurement.
      [{ name: "notes", stat: { files: 3, dirs: 0, bytes: 300, truncated: false } }],
    );
    expect(gate.sum).toBeNull();
    expect(gate.body).toMatch(/could not measure the selection/i);
    expect(gate.requireText).toBe("delete");
  });

  it("refuses to sum a measurement of something that is not in the selection", () => {
    // The mirror: a stale result left over from a previous selection would
    // inflate the total with a folder nobody is deleting.
    const gate = bulkDeleteGate(
      entries,
      new Set(["notes"]),
      undefined,
      [
        { name: "notes", stat: { files: 3, dirs: 0, bytes: 300, truncated: false } },
        { name: "backups", stat: { files: 5, dirs: 0, bytes: 700, truncated: false } },
      ],
    );
    expect(gate.sum).toBeNull();
    expect(gate.requireText).toBe("notes");
  });

  it("still measures when the results cover the same folders in a different order", () => {
    // The precondition is about correspondence, not about array order — a
    // Promise.all that resolved out of order must not be treated as a
    // mismatch.
    const gate = bulkDeleteGate(
      entries,
      new Set(["notes", "backups"]),
      undefined,
      [
        { name: "backups", stat: { files: 5, dirs: 0, bytes: 700, truncated: false } },
        { name: "notes", stat: { files: 3, dirs: 0, bytes: 300, truncated: false } },
      ],
    );
    expect(gate.sum).toEqual({ files: 8, dirs: 2, bytes: 1000, truncated: false });
  });

  it("makes the whole sum a lower bound when any measured folder was truncated", () => {
    const gate = bulkDeleteGate(
      entries,
      new Set(["notes", "backups"]),
      undefined,
      [
        { name: "notes", stat: { files: 3, dirs: 0, bytes: 300, truncated: false } },
        { name: "backups", stat: { files: 5, dirs: 0, bytes: 700, truncated: true } },
      ],
    );
    expect(gate.sum?.truncated).toBe(true);
  });

  it("requires typed confirmation when the selection includes a dangerous folder", () => {
    const gate = bulkDeleteGate(entries, new Set(["world", "readme.txt"]), undefined, [
      { name: "world", stat: { files: 1, dirs: 0, bytes: 10, truncated: false } },
    ]);
    expect(gate.requireText).toBe("delete");
  });

  // The generic word is right for a MIXED selection — there is no single name
  // to ask for. For exactly one folder there is, and it is strictly stronger:
  // "delete" is what a bulk-deleting owner types reflexively, while the
  // folder's own name is the one word that forces them to look at what they
  // actually picked. It must also not depend on the door they came through —
  // del()'s row-menu dialog has always asked for the name, so the same folder
  // demanding a weaker word under "Delete selected" is the gate contradicting
  // itself.
  it("asks for the folder's own name when the selection is exactly one folder", () => {
    const gate = bulkDeleteGate(entries, new Set(["world"]), undefined, [
      { name: "world", stat: { files: 1, dirs: 0, bytes: 10, truncated: false } },
    ]);
    expect(gate.requireText).toBe("world");
  });

  it("asks for the level-name folder's own name too, not just the hardcoded ones", () => {
    const gate = bulkDeleteGate(
      [...entries, { name: "smp", isDir: true, size: 0 }],
      new Set(["smp"]),
      "smp",
      [{ name: "smp", stat: { files: 2, dirs: 0, bytes: 20, truncated: false } }],
    );
    expect(gate.requireText).toBe("smp");
  });

  it("requires typed confirmation once the sum exceeds 1000 files, independent of the dangerous-name and truncated checks", () => {
    const gate = bulkDeleteGate(entries, new Set(["notes"]), undefined, [
      { name: "notes", stat: { files: 1500, dirs: 0, bytes: 10, truncated: false } },
    ]);
    expect(gate.requireText).toBe("notes");
  });

  it("does not require confirmation text for a small, safe, fully-measured selection", () => {
    const gate = bulkDeleteGate(entries, new Set(["readme.txt"]), undefined, []);
    expect(gate.requireText).toBeUndefined();
  });

  it("names the selection in the dialog body, and reuses folderDeleteBody's own wording for the sum", () => {
    const gate = bulkDeleteGate(entries, new Set(["readme.txt", "todo.txt"]), undefined, []);
    expect(gate.body).toContain("Selected: readme.txt, todo.txt.");
    expect(gate.body).toContain("all of it");
  });

  it("names the unmeasured selection generically, not as a single folder, when a measurement failed", () => {
    // folderDeleteBody's singular default ("this folder") would actively
    // mislead here: the dialog would read as if only ONE folder couldn't be
    // measured, when the whole sum — including any folder that measured
    // fine — has collapsed to unknown.
    const gate = bulkDeleteGate(entries, new Set(["notes"]), undefined, [{ name: "notes", stat: null }]);
    expect(gate.body).toMatch(/could not measure the selection/i);
  });
});

describe("selectionNames", () => {
  it("joins a short list as-is", () => {
    expect(selectionNames(["a", "b", "c"])).toBe("a, b, c");
  });

  it("truncates past the default max and discloses the remainder honestly, rather than dropping it silently", () => {
    expect(selectionNames(["a", "b", "c", "d", "e", "f", "g"])).toBe("a, b, c, d, e, +2 more");
  });

  it("does not truncate exactly at the max", () => {
    expect(selectionNames(["a", "b", "c", "d", "e"])).toBe("a, b, c, d, e");
  });
});

describe("formatMtime", () => {
  it("renders an unknown mod time as a dash, not a date", () => {
    // 0 means the owning node did not report one — reachable on a mixed
    // fleet, since the control plane rolls out before the agents.
    expect(formatMtime(0)).toBe("—");
  });

  it("renders a known mod time as a readable date", () => {
    const out = formatMtime(1700000000);
    expect(out).not.toBe("—");
    expect(out).toMatch(/2023/);
  });
});

describe("mtimeTitle", () => {
  it("states the same instant in UTC, so a row can be reconciled with a server log", () => {
    // formatMtime renders in the VIEWER's timezone with nothing on screen
    // saying so — two people looking at the same file see different times,
    // and neither matches the node's own logs.
    expect(mtimeTitle(1700000000)).toBe("2023-11-14T22:13:20Z (UTC)");
  });

  it("has nothing to say about an unknown mod time", () => {
    // Same rule as formatMtime's dash: no reported time is not a time. A
    // tooltip claiming 1970 would be worse than no tooltip.
    expect(mtimeTitle(0)).toBeUndefined();
    expect(mtimeTitle(-5)).toBeUndefined();
  });
});

describe("uploadUrl", () => {
  it("query-encodes path and filename", () => {
    expect(uploadUrl("s1", "world/datapacks", "my pack.zip"))
      .toBe("/dashboard/servers/s1/files/upload?path=world%2Fdatapacks&filename=my+pack.zip");
  });
  it("handles the root folder (empty path)", () => {
    expect(uploadUrl("s1", "", "ops.json"))
      .toBe("/dashboard/servers/s1/files/upload?path=&filename=ops.json");
  });
});
