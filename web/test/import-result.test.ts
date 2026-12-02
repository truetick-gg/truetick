import { describe, it, expect } from "vitest";
import { importResultMessage, importMessageFromBody, IMPORT_PENDING } from "@/lib/importResult";

// The old panel said "World imported — start the server to load it." for every
// successful import. That sentence was false whenever the archive's world
// folder was not the one level-name points at: the server started and
// generated a brand new world instead (essenceevents, 2026-08-25). Each branch
// below has to say only what actually happened.
describe("importResultMessage", () => {
  it("names the world the import activated", () => {
    const msg = importResultMessage({
      activated: "The Harpy Express",
      found: ["The Harpy Express"],
      active: "The Harpy Express",
    });
    expect(msg).toContain("The Harpy Express");
    expect(msg).toMatch(/start/i);
  });

  it("keeps the plain wording when the archive already matched level-name", () => {
    const msg = importResultMessage({ found: ["world"], active: "world" });
    expect(msg).toMatch(/^World imported/);
    expect(msg).not.toMatch(/active world set/i);
  });

  it("sends the owner to Worlds when the archive brought several worlds", () => {
    const msg = importResultMessage({ found: ["lobby", "minigames"], active: "world" });
    expect(msg).toMatch(/Worlds/);
    expect(msg).toContain("lobby");
    expect(msg).toContain("minigames");
    // Must not promise a load that will not happen.
    expect(msg).not.toMatch(/start the server to load it/i);
  });

  it("says so when the archive carried no world at all", () => {
    const msg = importResultMessage({ found: [], active: "world" });
    expect(msg).toMatch(/no world/i);
    expect(msg).not.toMatch(/start the server to load it/i);
  });
});

// importMessageFromBody guards the seam the component sits on: the success
// line is derived from a response body, and a body that will not parse must
// not be reported as a failed import. The import already happened — telling
// the owner it failed sends them to re-upload 512 MB for nothing, and is the
// same class of false claim this whole change removes.
describe("importMessageFromBody", () => {
  it("uses the report when the body parses", () => {
    const msg = importMessageFromBody(
      JSON.stringify({ activated: "Voyage", found: ["Voyage"], active: "Voyage" }),
    );
    expect(msg).toContain("Voyage");
  });

  it("still reports success when the body is unreadable", () => {
    const msg = importMessageFromBody("<html>502 Bad Gateway</html>");
    expect(msg).toMatch(/^Imported/);
    expect(msg).toMatch(/Worlds/);
    // Must not claim the world will load — we could not read which one will.
    expect(msg).not.toMatch(/start the server to load it/i);
  });

  it("still reports success when the body is empty", () => {
    expect(importMessageFromBody("")).toMatch(/^Imported/);
  });

  // R-N4 B7b: the import saves the server's files first, and on a large server
  // that outlasts the request — the control-plane then answers pending, with
  // nothing settled about the worlds yet. The line says it started, names no
  // world, and does not claim it is done.
  it("says an import still running has started, and nothing more", () => {
    const msg = importMessageFromBody(JSON.stringify({ pending: true, found: [], active: "" }));
    expect(msg).toBe(IMPORT_PENDING);
    expect(msg).toMatch(/^Import started/);
    expect(msg).toMatch(/Audit tab/);
    expect(msg).not.toMatch(/imported\.|active world set|start the server to load it/i);
  });
});
