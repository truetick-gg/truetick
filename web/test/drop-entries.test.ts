import { describe, it, expect } from "vitest";

import {
  collectDropItems,
  itemsFromFileList,
  overUploadLimit,
  MAX_UPLOAD_FILES,
  type UploadItem,
} from "@/lib/dropEntries";

function fakeFile(name: string, size = 4): File {
  return new File(["x".repeat(size)], name);
}

function fileEntry(name: string, file: File = fakeFile(name)) {
  return { isFile: true, isDirectory: false, name, file: (cb: (f: File) => void) => cb(file) };
}

// A directory whose reader behaves like a real one: readEntries hands back a
// BOUNDED batch and signals the end only with an empty array. Chrome caps the
// batch at 100, and a walker that calls readEntries once silently keeps the
// first 100 children of every folder — the whole tail of a plugin folder gone,
// with a "done" message on top of it. Every test below goes through this
// reader, so that trap can never pass unnoticed.
function dirEntry(name: string, children: unknown[]) {
  return {
    isFile: false,
    isDirectory: true,
    name,
    createReader: () => {
      let i = 0;
      return {
        readEntries: (cb: (e: unknown[]) => void) => {
          const batch = children.slice(i, i + 100);
          i += batch.length;
          cb(batch);
        },
      };
    },
  };
}

function dropped(entries: unknown[]): DataTransferItemList {
  return entries.map(e => ({ kind: "file", webkitGetAsEntry: () => e })) as unknown as DataTransferItemList;
}

// Sorted for stable comparison — the walk order across sibling folders is the
// browser's business, not a promise this module makes.
function shape(items: UploadItem[]): string[] {
  return items.map(i => (i.dir ? `${i.dir}/${i.file.name}` : i.file.name)).sort();
}

describe("collectDropItems", () => {
  it("keeps the dropped folder's structure, so a plugin folder lands as a folder and not as a heap of loose files", async () => {
    const items = await collectDropItems(dropped([
      dirEntry("MyPlugin", [
        fileEntry("config.yml"),
        dirEntry("lang", [fileEntry("en.yml"), fileEntry("de.yml")]),
      ]),
    ]));

    expect(shape(items)).toEqual([
      "MyPlugin/config.yml",
      "MyPlugin/lang/de.yml",
      "MyPlugin/lang/en.yml",
    ]);
  });

  it("reads a folder to the end, not just the first readEntries batch", async () => {
    const many = Array.from({ length: 150 }, (_, i) => fileEntry(`f${i}.yml`));
    const items = await collectDropItems(dropped([dirEntry("big", many)]));

    expect(items).toHaveLength(150);
    expect(shape(items)).toContain("big/f149.yml");
  });

  it("a plain file dropped next to a folder lands in the target folder itself", async () => {
    const items = await collectDropItems(dropped([
      fileEntry("server.properties"),
      dirEntry("plugins", [fileEntry("a.jar")]),
    ]));

    expect(shape(items)).toEqual(["plugins/a.jar", "server.properties"]);
    expect(items.find(i => i.file.name === "server.properties")?.dir).toBe("");
  });

  it("an empty folder contributes nothing and does not hang the walk", async () => {
    const items = await collectDropItems(dropped([
      dirEntry("empty", []),
      fileEntry("kept.txt"),
    ]));

    expect(shape(items)).toEqual(["kept.txt"]);
  });

  it("drops any segment that could climb out of the target folder", async () => {
    const items = await collectDropItems(dropped([
      dirEntry("..", [fileEntry("escape.txt")]),
      dirEntry("ok", [fileEntry("kept.txt")]),
    ]));

    expect(shape(items)).toEqual(["ok/kept.txt"]);
  });

  it("returns nothing when the browser gives no entries, so the caller can fall back to the plain file list", async () => {
    expect(await collectDropItems(null)).toEqual([]);
    expect(await collectDropItems(dropped([]))).toEqual([]);
  });
});

describe("itemsFromFileList", () => {
  it("uses webkitRelativePath, which is how the folder picker reports structure", () => {
    const a = fakeFile("en.yml");
    Object.defineProperty(a, "webkitRelativePath", { value: "MyPlugin/lang/en.yml" });
    const b = fakeFile("loose.txt");

    const items = itemsFromFileList([a, b] as unknown as FileList);

    expect(items).toEqual([
      { file: a, dir: "MyPlugin/lang" },
      { file: b, dir: "" },
    ]);
  });
});

describe("overUploadLimit", () => {
  function items(n: number, bytes = 1): UploadItem[] {
    return Array.from({ length: n }, (_, i) => ({ file: fakeFile(`f${i}`, bytes), dir: "" }));
  }

  it("passes an ordinary folder", () => {
    expect(overUploadLimit(items(20))).toBeNull();
  });

  // The refusal is honest about WHY: this rail is one request per file, so a
  // world folder is the wrong tool, not a failure. It has to say so before the
  // first byte goes up rather than after twenty minutes of uploading.
  it("refuses too many files and names the alternative", () => {
    const msg = overUploadLimit(items(MAX_UPLOAD_FILES + 1));
    expect(msg).toMatch(String(MAX_UPLOAD_FILES));
    expect(msg).toMatch(/import/i);
  });

  it("refuses a folder that is too big in total, even when the file count is small", () => {
    const msg = overUploadLimit([{ file: fakeFile("world.mca", 10), dir: "" }], 1);
    expect(msg).toMatch(/import/i);
  });
});
