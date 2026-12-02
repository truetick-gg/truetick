import { describe, it, expect } from "vitest";
import { downloadUrl, entryNameError } from "./files";

// The file browser's prompts (New Folder / Rename / Copy) ask for a NAME and
// then join it onto the current folder as a PATH. Without validation a name
// carrying a separator or a line break becomes a directory tree: on prod
// (firsmp, 2026-07-27) a pasted Skript body created
// scripts/hazelffa.sk/<script text as a folder name>, and the owner's script
// silently did not exist.
describe("entryNameError", () => {
  it("accepts ordinary names", () => {
    for (const ok of ["hazelffa.sk", "My Plugin (1).jar", "конфиг.yml", "paper-global.yml"]) {
      expect(entryNameError(ok)).toBeNull();
    }
  });
  it("rejects a pasted multi-line script", () => {
    const pasted = "hazelffa.sk\nevery 15 seconds:\n    loop blocks between a and b:";
    expect(entryNameError(pasted)).toMatch(/line break/i);
  });
  it("rejects a name containing a path separator", () => {
    expect(entryNameError("scripts/hazelffa.sk")).toMatch(/\//);
    expect(entryNameError("scripts\\hazelffa.sk")).toMatch(/\//);
  });
  it("rejects empty and dot names", () => {
    expect(entryNameError("")).not.toBeNull();
    expect(entryNameError("   ")).not.toBeNull();
    expect(entryNameError(".")).not.toBeNull();
    expect(entryNameError("..")).not.toBeNull();
  });
});

describe("downloadUrl", () => {
  it("builds an encoded path query", () => {
    expect(downloadUrl("srv1", "logs/latest.log")).toBe(
      "/dashboard/servers/srv1/files/download?path=logs%2Flatest.log",
    );
  });
  it("handles the root-level file", () => {
    expect(downloadUrl("srv1", "server.properties")).toBe(
      "/dashboard/servers/srv1/files/download?path=server.properties",
    );
  });
});
