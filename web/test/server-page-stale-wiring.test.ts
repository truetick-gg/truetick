import { describe, it, expect } from "vitest";
import { readFileSync } from "fs";
import { join } from "path";

const src = readFileSync(
  join(__dirname, "..", "app/dashboard/servers/[id]/page.tsx"),
  "utf8"
);

describe("server page — stale fallback wiring", () => {
  it("reads the server for the page through getServerForView", () => {
    expect(src).toContain("await getServerForView(id, callerOf(session))");
    expect(src).not.toContain("s = await getServer(id, callerOf(session))");
  });

  it("keeps the admin fallback on the uncached getServer", () => {
    expect(src).toContain(
      "await getServer(id, { account: owner, userId: session.userId })"
    );
  });

  it("renders StaleNotice inside the sticky ServerBar", () => {
    expect(src).toContain(
      "notice={staleSince ? <StaleNotice staleSince={staleSince} /> : null}"
    );
    expect(src).not.toMatch(
      /\{staleSince \? <StaleNotice[^\n]*\n\s*(\{\/\*[\s\S]*?\*\/\}\s*)?<ServerBar/
    );
  });
});
