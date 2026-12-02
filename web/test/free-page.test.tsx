import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import fs from "fs";
import path from "path";

// getFreeAvailability is fetched server-side (server-only boundary) — mock it
// like admin-overview.test.tsx mocks getRegions/getCapacity. Two free-enabled
// regions plus a disabled one, unsorted, to prove the page renders EVERY
// free-enabled region (NA-awareness fix) and honestly omits the disabled one.
vi.mock("@/lib/api", () => ({
  getFreeAvailability: async () => ({
    regions: [
      { region: "na", freeSlotsTotal: 2, freeSlotsOpen: 2, wakeSlots: 2 },
      { region: "ap", freeSlotsTotal: 0, freeSlotsOpen: 0, wakeSlots: 0 },
      { region: "eu", freeSlotsTotal: 6, freeSlotsOpen: 3, wakeSlots: 2 },
    ],
  }),
}));

import FreePage, { metadata } from "@/app/(marketing)/free/page";
import { freeJsonLd } from "@/lib/jsonld";
import { FREE_FAQ } from "@/lib/faq-data";

// The free plan ended on 2026-11-05 (lib/pricing FREE_PLAN_ENDED). These tests
// cover the free plan's code path, which stays in place: run it with the
// switch off. The ended state is test/free-plan-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), FREE_PLAN_ENDED: false }));

// The kick text WakeDenyMessage (internal/proxy/denytext.go) returns for
// lifecycle.ErrFreePoolBusy: the first `msg = "…"` after that case label.
function freePoolBusyKick(): string {
  const file = path.join(process.cwd(), "..", "internal", "proxy", "denytext.go");
  const src = fs.readFileSync(file, "utf8");
  const at = src.indexOf("lifecycle.ErrFreePoolBusy):");
  expect(at, `the ErrFreePoolBusy case is gone from ${file} — re-aim this parse`).toBeGreaterThan(-1);
  const m = /\bmsg\s*=\s*"((?:[^"\\]|\\.)*)"/.exec(src.slice(at));
  expect(m, `no msg literal after the ErrFreePoolBusy case in ${file}`).not.toBeNull();
  return JSON.parse(`"${m![1]}"`);
}

describe("/free metadata", () => {
  it("targets 'free minecraft server hosting' with a canonical URL", () => {
    expect(metadata.alternates?.canonical).toBe("/free");
    expect(String(metadata.title).toLowerCase()).toContain("free");
    expect(String(metadata.description).toLowerCase()).toMatch(/free minecraft server hosting|free minecraft hosting/);
  });
});

describe("/free page", () => {
  it("renders live availability for EVERY free-enabled region (EU and NA), omitting disabled regions", async () => {
    render(await FreePage());
    expect(screen.getAllByText(/3 of 6 free servers open/i).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/2 of 2 free servers open/i).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/up to 2 awake at once/i).length).toBeGreaterThan(1);
    // the disabled region never renders a line
    expect(screen.queryByText(/AP/)).toBeNull();
    // "Claim a free server" appears twice by design (hero availability card +
    // closing CTA band) — both must point at the real claim URL.
    const ctas = screen.getAllByRole("link", { name: /claim a free server/i });
    expect(ctas.length).toBeGreaterThan(0);
    for (const cta of ctas) expect(cta.getAttribute("href")).toBe("/signup?intent=free");
  });

  it("renders bounded facts: 20 hours, 2 GB, no card; never claims a region is paid-only", async () => {
    render(await FreePage());
    expect(screen.getAllByText(/20/).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/2 GB/i).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/\bEU\b/).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/no card/i).length).toBeGreaterThan(0);
  });

  it("renders the moat strip (why ours doesn't lag)", async () => {
    render(await FreePage());
    expect(screen.getByRole("heading", { level: 3, name:/no queue/i })).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 3, name:/dedicated cpu/i })).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 3, name:/no ads/i })).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 3, name:/live tps/i })).toBeInTheDocument();
  });

  it("states the honest negative: mods need 4 GB, which is paid", async () => {
    render(await FreePage());
    expect(screen.getAllByText(/4 GB/i).length).toBeGreaterThan(0);
  });

  it("renders 'two kinds of free' (Aternos vs us) without claiming superiority on free-ness", async () => {
    render(await FreePage());
    expect(screen.getAllByText(/aternos/i).length).toBeGreaterThan(0);
    expect(screen.getByText(/two kinds of free/i)).toBeInTheDocument();
  });

  it("renders the free FAQ (same source as the FAQPage JSON-LD)", async () => {
    render(await FreePage());
    expect(screen.getByText(FREE_FAQ[0].q)).toBeInTheDocument();
  });

  it("honesty: never claims unlimited or a guaranteed wake slot, no fabricated rating/uptime numbers", async () => {
    const { container } = render(await FreePage());
    const text = (container.textContent || "").toLowerCase();
    expect(text).not.toContain("unlimited");
    // "guaranteed" must not appear on /free: wake-slot availability is a real,
    // shared-pool cap, never a guarantee (existence can exceed wake
    // concurrency) — see FreeAvailability's "Up to N can be awake at once"
    // copy, which deliberately avoids the word.
    expect(text).not.toContain("guaranteed");
    expect(text).not.toMatch(/\d+(\.\d+)?%\s*uptime/);
    expect(text).not.toContain("★");
  });

  // internal/api/freereaper.go: a hibernated free server nobody has started
  // for 30 days is backed up and removed, after one warning email at 27 days.
  // The page lists the free tier's caps "with no asterisks", and its
  // conversion band promised "come back next month" — so the rule belongs in
  // both places, stated with the reaper's numbers (typed here by hand, not
  // imported: claims-sentinel pins the constants to the Go source).
  it("lists the 30-day removal rule among the caps, and never says 'come back next month'", async () => {
    const { container } = render(await FreePage());
    const text = (container.textContent ?? "").replace(/\s+/g, " ");
    expect(text).toContain("nobody wakes for 30 days is backed up and removed");
    expect(text).toContain("warning at 27 days");
    // Removal waits for the warning (freeReapDue: warned at least 3 days earlier).
    expect(text).toContain("removal waits at least 3 days after that email");
    expect(text).not.toMatch(/come back next month/i);
    expect(text).not.toMatch(/nothing is deleted/i);
    const caps = Array.from(container.querySelectorAll(".incl-row.neg")).map((r) => r.textContent ?? "");
    expect(caps.some((c) => /30 days/.test(c) && /removed/.test(c)), caps.join(" | ")).toBe(true);
  });

  it("the FAQ says what happens when the hours run out — including that the sleep counts toward the 30 days", () => {
    const a = FREE_FAQ.find((f) => /free hours run out/i.test(f.q))!.a;
    expect(a).not.toMatch(/nothing is deleted/i);
    expect(a).toContain("nobody wakes for 30 days is backed up and removed");
    expect(a).toContain("warning at 27 days");
    expect(a).toContain("removal waits at least 3 days after that email");
    expect(a).toMatch(/from its last start/);
  });

  // A quotation is a claim about what players see (hard rule 10). The page and
  // its FAQ quoted the busy-pool kick as "free pool is busy — try again soon"
  // and "busy, try again soon"; the kick internal/proxy/denytext.go actually
  // sends for lifecycle.ErrFreePoolBusy says neither. Read it from the Go
  // source so a reworded kick turns this red instead of leaving a stale quote.
  it("quotes the busy-pool kick word for word, as WakeDenyMessage sends it", async () => {
    const kick = freePoolBusyKick();
    // Straight quotes open and close alike, so pair them within one paragraph
    // (where they balance), never across the page: the odd pieces of a split
    // are the quoted ones.
    const busyQuotes = (s: string) => s.split(/["“”]/).filter((q, i) => i % 2 === 1 && /\bbusy\b/i.test(q));
    const { container } = render(await FreePage());
    const found = [
      ...Array.from(container.querySelectorAll("p")).flatMap((p) => busyQuotes(p.textContent ?? "")),
      ...FREE_FAQ.flatMap((f) => busyQuotes(f.a)),
    ];
    expect(found.length, "the page quotes the kick; if it stopped, re-aim or drop this test").toBeGreaterThan(0);
    for (const q of found) expect(q).toBe(kick);
  });

  it("counts a free pool only with the live numbers — never in words of its own", async () => {
    // A region's pool size is operator config (freeSlotsTotal), read live;
    // this mock has pools of 2 and 6. "Both taken?" assumed a pool of two —
    // true of the EU canary, false of NA's pool of four on 2026-09-22.
    const { container } = render(await FreePage());
    const COUNTED = /\b(?:both|either|two|three|four|five|six|seven|eight|nine|ten|\d+)\s+(?:(?:free\s+)?(?:servers?|slots?)\s+)?(?:are\s+)?(?:taken|full|gone|claimed|busy)\b/i;
    expect((container.textContent ?? "").match(COUNTED)?.[0]).toBeUndefined();
  });
});

describe("freeJsonLd()", () => {
  it("has a bounded, zero-price free Offer and no fabricated rating", () => {
    const ld = freeJsonLd();
    const svc = ld["@graph"].find((n: any) => n["@type"] === "Service") as any;
    expect(svc.offers[0].price).toBe("0.00");
    expect(JSON.stringify(ld)).not.toContain("aggregateRating");
  });
});
