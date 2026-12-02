import { describe, it, expect } from "vitest";
// Next's own vendored path-to-regexp — the same engine that compiles
// middleware `config.matcher` sources at build time.
import { pathToRegexp } from "next/dist/compiled/path-to-regexp";
import { config } from "../middleware";

const matches = (path: string) =>
  (config.matcher as string[]).some((src) => pathToRegexp(src).test(path));

// Middleware body-cloning applies Next's experimental
// middlewareClientMaxBodySize (default 10 MiB) to every matched request and
// SILENTLY truncates larger bodies (elmsmp axyronac incident: 14.5 MB jar →
// 10.48 MB on disk). Big-body API routes must therefore NOT be matched — they
// carry their own requireSession() gate, and the control-plane enforces the
// real size caps (512 MB files / 100 MB mods / 512 MB import).
describe("middleware matcher", () => {
  it("still gates dashboard pages and auth pages", () => {
    expect(matches("/dashboard")).toBe(true);
    expect(matches("/dashboard/wallet")).toBe(true);
    expect(matches("/dashboard/servers/abc")).toBe(true);
    expect(matches("/dashboard/servers/abc/files")).toBe(true);
    expect(matches("/dashboard/members")).toBe(true);
    expect(matches("/login")).toBe(true);
    expect(matches("/signup")).toBe(true);
  });

  it("does NOT match the big-body upload/import API routes (10 MiB clone cap)", () => {
    expect(matches("/dashboard/servers/abc/files/upload")).toBe(false);
    expect(matches("/dashboard/servers/abc/mods/upload")).toBe(false);
    expect(matches("/dashboard/servers/abc/import")).toBe(false);
    // trailing-slash variants stay excluded too
    expect(matches("/dashboard/servers/abc/files/upload/")).toBe(false);
  });

  it("keeps small-body API routes matched (≤10 MiB is fine)", () => {
    // server-icon uploads are capped at 1 MB by the control-plane
    expect(matches("/dashboard/servers/abc/server-icon")).toBe(true);
  });

  it("does not match public pages", () => {
    expect(matches("/")).toBe(false);
    expect(matches("/pricing")).toBe(false);
    expect(matches("/free")).toBe(false);
  });
});
