import { describe, it, expect } from "vitest";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { adminEntryHref, canSeeAdminArea, canOpenAdminShell } from "@/lib/session";

// Reviewer reaches the admin SHELL (otherwise they could not open the queue),
// so what keeps them out of every other admin page is that each such page
// calls requireStaff() itself — canSeeAdminArea("reviewer") is false, so that
// call 404s. This test pins the property for entry points that exist today AND
// for any admin one added later: forget the gate, fail here.
//
// route.ts is scanned alongside page.tsx. Nothing under app/dashboard/admin is
// a route handler today, but a handler is an entry point the shell admits just
// the same, and a scan that only knew about pages would have let the first one
// ship ungated — silently, by the very test written to prevent that.
const ADMIN_DIR = join(process.cwd(), "app", "dashboard", "admin");
const ENTRY_POINTS = new Set(["page.tsx", "route.ts"]);
const SHELL_GATED = new Set(["contributions/page.tsx"]);

function entries(dir: string, prefix = ""): string[] {
  return readdirSync(dir).flatMap((entry) => {
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) return entries(full, `${prefix}${entry}/`);
    return ENTRY_POINTS.has(entry) ? [`${prefix}${entry}`] : [];
  });
}

describe("admin page gates", () => {
  const found = entries(ADMIN_DIR);

  it("finds the admin pages at all", () => {
    expect(found.length).toBeGreaterThan(4);
    expect(found).toContain("contributions/page.tsx");
  });

  it.each(found)("%s carries the right gate", (rel) => {
    const src = readFileSync(join(ADMIN_DIR, rel), "utf8");
    if (SHELL_GATED.has(rel)) {
      expect(src).toContain("requireAdminShell()");
    } else {
      expect(src).toContain("requireStaff()");
      expect(src).not.toContain("requireAdminShell()");
    }
  });
});

// The gates above prove each page refuses who it must. They did not prove the
// converse the reviewer role depends on: that the account menu's "Admin" entry
// sends each role to a page it is ALLOWED to open. That gap shipped — the entry
// was a hard-coded /dashboard/admin (Overview, requireStaff) and a reviewer
// clicked straight into a 404 (prod, 2026-09-21). This ties the two together:
// resolve every role's entry to its page file and check that file's gate admits
// that role.
describe("admin entry link lands on a page the role can open", () => {
  const admits: Record<string, (role: string) => boolean> = {
    "requireStaff()": canSeeAdminArea,
    "requireAdminShell()": canOpenAdminShell,
  };

  it.each(["admin", "staff", "reviewer"])("%s", (role) => {
    const href = adminEntryHref(role);
    expect(href).not.toBeNull();
    const rel = href!.replace(/^\/dashboard\/admin\/?/, "");
    const file = join(ADMIN_DIR, rel, "page.tsx");
    const src = readFileSync(file, "utf8");
    const gate = Object.keys(admits).find((g) => src.includes(g));
    expect(gate, `${file} carries no known admin gate`).toBeDefined();
    expect(admits[gate!](role), `${role}'s Admin entry ${href} is gated by ${gate}, which refuses ${role}`).toBe(true);
  });
});
