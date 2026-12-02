import { describe, it, expect } from "vitest";
import fs from "node:fs";
import path from "node:path";

// fix round 1, I5: pins page.tsx's OWN wiring of ServerSettings' canRename
// prop. A component-level test (server-settings.test.tsx's "Server name tab
// visibility" suite) only proves ServerSettings gates correctly on whatever
// canRename it is GIVEN — it cannot catch page.tsx handing it the wrong
// source. The reviewer demonstrated exactly that gap: reverting
// page.tsx:511 from `canRename={s.renameAvailable}` back to
// `canRename={isOwner}` left the whole suite green, because isOwner and
// renameAvailable agree on every case the component-level tests construct.
// They diverge in exactly the case fix round 1 exists for: an owner with
// serverRenameOwnerEnabled off, where isOwner is true but renameAvailable is
// false — the defect I2's own binding ruling calls out ("with the owner flag
// off, an owner must not see a control that can only answer 'isn't available
// yet'"). A source-text assertion is the only thing that pins the WIRING
// itself, same idiom as server-settings-props.test.tsx.
describe("page.tsx wires ServerSettings' canRename from renameAvailable, not isOwner", () => {
  const src = fs.readFileSync(
    path.join(process.cwd(), "app", "dashboard", "servers", "[id]", "page.tsx"),
    "utf8",
  );

  it("passes canRename={s.renameAvailable}", () => {
    expect(src).toMatch(/canRename=\{s\.renameAvailable\}/);
  });

  it("never passes canRename={isOwner} (the reverted-and-still-green regression)", () => {
    expect(src).not.toMatch(/canRename=\{isOwner\}/);
  });
});

// fix round 2, N4: same reasoning as the canRename pin above — a component
// test on RenameServerCard/ServerSettings can only prove the COOLDOWN gate
// works correctly on whatever cooldownApplies it is given; it cannot catch
// page.tsx computing that value wrong. RenameServer's own cooldown check
// exempts platform admins only (internal/api/rename.go's !admin check,
// fix round 1, I2) — session.role !== "admin" is the panel's existing
// platform-admin notion (same predicate ownsOrAdmin/the admin fallback in
// this file already use), never memberRole/isOwner.
describe("page.tsx wires ServerSettings' cooldownApplies from session.role, not memberRole/isOwner", () => {
  const src = fs.readFileSync(
    path.join(process.cwd(), "app", "dashboard", "servers", "[id]", "page.tsx"),
    "utf8",
  );

  it('passes cooldownApplies={session.role !== "admin"}', () => {
    expect(src).toMatch(/cooldownApplies=\{session\.role !== "admin"\}/);
  });
});
