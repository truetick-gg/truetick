import { describe, expect, it, vi } from "vitest";

// Console.tsx imports @/app/actions, which pulls in next/headers (server-only).
// Mock it the same way test/console.test.tsx does so this pure-function unit
// test doesn't need a server component context.
vi.mock("@/app/actions", () => ({ runCommandAction: vi.fn(), getServerLogsAction: vi.fn() }));

import { consoleNotice } from "@/components/Console";

describe("consoleNotice", () => {
  it("says nothing when the command reached the server console", () => {
    expect(consoleNotice("console")).toBe("");
  });

  it("explains an RCON delivery, because a plugin reply may never show up", () => {
    const n = consoleNotice("rcon");
    expect(n).toContain("RCON");
    expect(n).toContain("Restart");
  });

  it("treats an unknown delivery as RCON — never as success", () => {
    expect(consoleNotice("")).toBe(consoleNotice("rcon"));
  });

  it("pins the rule as 'anything that is not console', not three specific strings", () => {
    expect(consoleNotice("some-new-mode")).toBe(consoleNotice("rcon"));
  });
});
