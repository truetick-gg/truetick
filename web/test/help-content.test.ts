import { describe, it, expect } from "vitest";
import { listDocs, getDoc } from "@/lib/content";

describe("help collection", () => {
  it("lists help docs", () => {
    const docs = listDocs("help");
    expect(docs.length).toBeGreaterThan(0);
    expect(docs.map(d => d.slug)).toContain("import-world");
  });

  it("carries category and panelPath through the loader", () => {
    const doc = getDoc("help", "import-world");
    expect(doc).not.toBeNull();
    expect(doc!.category).toBe("Configure");
    expect(doc!.panelPath).toBe("Server → Configure → Settings → Version & world");
    expect(doc!.html).toContain("<h2");
  });

  it("gives every help doc the frontmatter the index and article need", () => {
    for (const d of listDocs("help")) {
      expect(d.title, `${d.slug}: title`).toBeTruthy();
      expect(d.description, `${d.slug}: description`).toBeTruthy();
      expect(d.category, `${d.slug}: category`).toBeTruthy();
      expect(d.panelPath, `${d.slug}: panelPath`).toBeTruthy();
    }
  });

  // Rule 5 + the exaroton incident: "per-second" metering never existed —
  // the meter ticks every 60s. A help article repeating it would reinstall
  // the false claim that already lived 15 days on /compare/exaroton.
  it("never claims per-second billing", () => {
    for (const d of listDocs("help")) {
      const html = getDoc("help", d.slug)!.html.toLowerCase();
      expect(html, `${d.slug}`).not.toMatch(/per-second|per second (metering|billing)|gb-seconds/);
    }
  });
});
