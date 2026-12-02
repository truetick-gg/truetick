// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach } from "vitest";
import fs from "fs";
import path from "path";
import { createElement } from "react";
import { render } from "@testing-library/react";
import { earnCopyGuard } from "../lib/earn-copy";
import EarnPage from "../app/(marketing)/earn/page";
import { EarnCreditsCard } from "../components/earn/EarnCreditsCard";
import {
  enabledKinds,
  cheapestEnabledRateMicros,
  capRemainingMicros,
  capRemainingLine,
  submissionClosedReason,
  isSubmissionClosed,
  monthlyLeftLine,
} from "../lib/earnUtils";

// Same mocking convention as test/autotopup-action.test.ts / checkout-action.test.ts:
// mock @/lib/api entirely so this file never touches a real fetch, and assert
// the action's own gating + gRPC-code -> copy mapping. vi.mock calls are
// hoisted above every import in this file, including the ones above.
vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));
vi.mock("@/lib/api", () => ({
  submitContribution: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));
vi.mock("@/lib/analytics", () => ({ trackServerEvent: vi.fn() }));
vi.mock("@/lib/paddle", () => ({ isPaddleConfigured: vi.fn(() => true) }));
vi.mock("@/lib/motd", () => ({ validateMotd: vi.fn(() => null) }));
vi.mock("@/lib/hostname", () => ({ parseLabel: vi.fn((s: string) => s), serverHostname: vi.fn((l: string) => l) }));

import { submitContributionAction } from "@/app/actions";
import { submitContribution, ApiError } from "@/lib/api";

describe("earn page copy", () => {
  it("never promises unlimited free hosting", () => {
    expect(() => earnCopyGuard("Earn free hosting forever")).toThrow();
  });
  it("never promises a review turnaround we do not measure", () => {
    expect(() => earnCopyGuard("Reviewed within 24 hours")).toThrow();
  });
  it("never calls the program or ourselves an epithet instead of showing the mechanism", () => {
    expect(() => earnCopyGuard("Our honest earn program pays fairly")).toThrow();
  });
  it("never claims an unbounded or absent limit by any of the usual synonyms", () => {
    expect(() => earnCopyGuard("Uncapped rewards for every submission")).toThrow();
    expect(() => earnCopyGuard("There is no limit on how much you can earn")).toThrow();
    expect(() => earnCopyGuard("Credit that pays for hosting for life")).toThrow();
    expect(() => earnCopyGuard("Limitless hosting credit for creators")).toThrow();
    expect(() => earnCopyGuard("Earn credits forever, no cap")).toThrow();
  });
  it("allows copy that names the caps", () => {
    expect(earnCopyGuard("Up to $60 per month, program cap $300/mo")).toBe(true);
  });
});

// A guard only protects what it is actually pointed at — earnCopyGuard tested
// only against example strings above would say nothing about the copy the
// page actually ships. Read the real source files (same convention as
// test/mspt-honesty.test.ts) and run the guard over them directly.
describe("the shipped earn page/form copy passes the guard", () => {
  const read = (p: string) => fs.readFileSync(path.join(process.cwd(), p), "utf8");

  it("app/dashboard/earn/page.tsx", () => {
    expect(() => earnCopyGuard(read("app/dashboard/earn/page.tsx"))).not.toThrow();
  });
  it("components/earn/SubmitForm.tsx", () => {
    expect(() => earnCopyGuard(read("components/earn/SubmitForm.tsx"))).not.toThrow();
  });
  // The wallet page's Earn card is guarded by RENDERING it, not by scanning
  // wallet/page.tsx. Scanning the whole file pointed a literal-string net at
  // a page whose comments legitimately use the words it forbids: it already
  // forced two accurate comments there ("forever" about a polling loop,
  // "honest" about a signal) to be reworded to appease a test about copy they
  // are not, and every future comment using "honest" — a word the project's
  // own CLAUDE.md leans on — would have failed this test next. Rendering the
  // card checks exactly the words a customer reads.
  it("components/earn/EarnCreditsCard.tsx — rendered text on the wallet page", () => {
    const { container } = render(createElement(EarnCreditsCard));
    expect(container.textContent).toBeTruthy();
    expect(() => earnCopyGuard(container.textContent ?? "")).not.toThrow();
  });

  it("app/(marketing)/earn/page.tsx — the public, pre-signup rules page", () => {
    expect(() => earnCopyGuard(read("app/(marketing)/earn/page.tsx"))).not.toThrow();
  });

  // Fix round 2, Task 10 review: the file-scan checks above read comments as
  // readily as copy, which is why round 1's own doc-comment ("free hosting
  // forever", quoted to describe what the guard rejects) and round 2's own
  // doc-comment ("no limit at all") both tripped the guard on themselves —
  // and why earnUtils.ts, which carries the REAL client-facing DISCLOSURE_TEXT
  // string, can never be added to the file-scan list: its own honest
  // documentation contains "no limit", "unlimited", and "honest" describing
  // what the -1 sentinels must never be read as.
  //
  // /earn is a plain sync server component with no data fetching, so it can
  // be rendered directly. Running the guard over container.textContent checks
  // exactly what a visitor reads — including copy assembled from lib/pricing.ts
  // constants at runtime, which a source-file scan never sees — and ignores
  // comments entirely, so describing a forbidden phrase in a comment (the
  // mistake made twice already) no longer self-trips.
  it("app/(marketing)/earn/page.tsx — rendered text a visitor actually reads", () => {
    const { container } = render(createElement(EarnPage));
    expect(container.textContent).toBeTruthy();
    expect(() => earnCopyGuard(container.textContent ?? "")).not.toThrow();
  });
});

// Pure display/eligibility logic for the Earn page. These functions are the
// honesty invariant for this feature: -1 is a config sentinel ("off"), never
// a number to do arithmetic with and show to a user.
describe("enabledKinds", () => {
  it("lists only kinds with a positive rate, each labeled with its amount", () => {
    const kinds = enabledKinds({ postMicros: 5_000_000, videoMicros: 20_000_000, modpackMicros: 10_000_000 });
    expect(kinds.map((k) => k.kind)).toEqual(["post", "video", "modpack"]);
    expect(kinds.find((k) => k.kind === "post")!.label).toContain("$5.00");
  });
  it("drops a kind whose rate is switched off (-1) or zero", () => {
    const kinds = enabledKinds({ postMicros: 5_000_000, videoMicros: -1, modpackMicros: 0 });
    expect(kinds.map((k) => k.kind)).toEqual(["post"]);
  });
  it("returns an empty list when every kind is switched off", () => {
    expect(enabledKinds({ postMicros: -1, videoMicros: -1, modpackMicros: 0 })).toEqual([]);
  });
});

describe("cheapestEnabledRateMicros", () => {
  it("returns the smallest positive rate", () => {
    expect(cheapestEnabledRateMicros({ postMicros: 5_000_000, videoMicros: 20_000_000, modpackMicros: 10_000_000 })).toBe(5_000_000);
  });
  it("ignores switched-off (-1) and zero rates", () => {
    expect(cheapestEnabledRateMicros({ postMicros: -1, videoMicros: 20_000_000, modpackMicros: 0 })).toBe(20_000_000);
  });
  it("returns 0 when nothing is enabled", () => {
    expect(cheapestEnabledRateMicros({ postMicros: -1, videoMicros: -1, modpackMicros: 0 })).toBe(0);
  });
});

describe("capRemainingMicros", () => {
  it("computes headroom under a real cap", () => {
    expect(capRemainingMicros({ accountCapMicros: 300_000_000, accountUsedMicros: 250_000_000 })).toBe(50_000_000);
  });
  it("clamps to 0 rather than going negative when already over the cap", () => {
    expect(capRemainingMicros({ accountCapMicros: 300_000_000, accountUsedMicros: 310_000_000 })).toBe(0);
  });
  it("returns null when the cap sentinel (-1) means submissions are closed, never a negative number", () => {
    expect(capRemainingMicros({ accountCapMicros: -1, accountUsedMicros: 0 })).toBeNull();
  });
});

describe("capRemainingLine", () => {
  it("names both the remaining amount and the cap", () => {
    expect(capRemainingLine({ accountCapMicros: 300_000_000, accountUsedMicros: 250_000_000 })).toBe(
      "$50.00 left of your $300.00 monthly cap",
    );
  });
  it("is blank when the cap is off (-1) — nothing honest to show", () => {
    expect(capRemainingLine({ accountCapMicros: -1, accountUsedMicros: 0 })).toBe("");
  });
});

describe("submissionClosedReason / isSubmissionClosed", () => {
  const open = {
    postMicros: 5_000_000, videoMicros: 20_000_000, modpackMicros: 10_000_000,
    accountCapMicros: 300_000_000, accountUsedMicros: 0,
    programPaused: false, monthlySubmissionsLeft: 3,
  };

  it("open program with headroom -> not closed", () => {
    expect(submissionClosedReason(open)).toBeNull();
    expect(isSubmissionClosed(open)).toBe(false);
  });

  it("programPaused closes regardless of the account's own headroom", () => {
    const s = { ...open, programPaused: true };
    expect(submissionClosedReason(s)).toBeTruthy();
    expect(isSubmissionClosed(s)).toBe(true);
  });

  it("accountCapMicros < 0 closes even though programPaused is false", () => {
    const s = { ...open, accountCapMicros: -1 };
    expect(submissionClosedReason(s)).toBeTruthy();
    expect(isSubmissionClosed(s)).toBe(true);
  });

  it("no kind enabled closes even with a healthy account cap", () => {
    const s = { ...open, postMicros: -1, videoMicros: -1, modpackMicros: 0 };
    expect(submissionClosedReason(s)).toBeTruthy();
  });

  it("remaining cap smaller than the cheapest enabled rate closes, without a fabricated negative balance", () => {
    // remaining = 300 - 297 = $3, cheapest enabled = $5 (post) -> closed
    const s = { ...open, accountUsedMicros: 297_000_000 };
    expect(submissionClosedReason(s)).toBeTruthy();
  });

  it("monthlySubmissionsLeft === 0 closes for the month", () => {
    const s = { ...open, monthlySubmissionsLeft: 0 };
    expect(submissionClosedReason(s)).toBeTruthy();
  });

  it("monthlySubmissionsLeft === -1 (no monthly limit) never closes on its own", () => {
    const s = { ...open, monthlySubmissionsLeft: -1 };
    expect(submissionClosedReason(s)).toBeNull();
  });
});

describe("monthlyLeftLine", () => {
  it("-1 reads as no limit, never '-1 left'", () => {
    expect(monthlyLeftLine(-1)).toBe("No monthly submission limit");
  });
  it("0 is singular-safe and explicit", () => {
    expect(monthlyLeftLine(0)).toBe("0 submissions left this month");
  });
  it("1 is singular", () => {
    expect(monthlyLeftLine(1)).toBe("1 submission left this month");
  });
  it("plural for >1", () => {
    expect(monthlyLeftLine(5)).toBe("5 submissions left this month");
  });
});

// --- submitContributionAction -------------------------------------------

function fd(fields: Record<string, string>): FormData {
  const f = new FormData();
  for (const [k, v] of Object.entries(fields)) f.set(k, v);
  return f;
}

describe("submitContributionAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("refuses without calling the api when the kind is missing or unrecognized", async () => {
    const r = await submitContributionAction("", fd({ kind: "tweet", url: "https://x.test/a", disclosure: "on" }));
    expect(r).toBe("Pick a submission type");
    expect(submitContribution).not.toHaveBeenCalled();
  });

  it("refuses without calling the api when the disclosure box is unchecked", async () => {
    const r = await submitContributionAction("", fd({ kind: "post", url: "https://x.test/a" }));
    expect(r).toBe("Confirm the disclosure is in your content");
    expect(submitContribution).not.toHaveBeenCalled();
  });

  it("refuses without calling the api when the url is blank", async () => {
    const r = await submitContributionAction("", fd({ kind: "post", url: "   ", disclosure: "on" }));
    expect(r).toBe("Paste the link");
    expect(submitContribution).not.toHaveBeenCalled();
  });

  it("refuses without calling the api when the url has no http(s) scheme", async () => {
    const r = await submitContributionAction("", fd({ kind: "post", url: "ftp://x.test/a", disclosure: "on" }));
    expect(r).toBe("Link must start with http:// or https://");
    expect(submitContribution).not.toHaveBeenCalled();
  });

  it("happy path: submits with the session's own account and the form's actual disclosure answer", async () => {
    (submitContribution as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "c1", kind: "post", url: "https://x.test/a", note: "", status: "pending", rewardMicros: 5_000_000, rejectReason: "", createdAtUnix: 1,
    });
    const r = await submitContributionAction("", fd({ kind: "post", url: "https://x.test/a", note: "hi", disclosure: "on" }));
    expect(r).toBe("Submitted for review");
    expect(submitContribution).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "post", "https://x.test/a", "hi", true);
  });

  it("maps AlreadyExists (409) to a duplicate-link message", async () => {
    (submitContribution as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(409, "this link was already submitted"));
    const r = await submitContributionAction("", fd({ kind: "post", url: "https://x.test/a", disclosure: "on" }));
    expect(r).toBe("This link was already submitted");
  });

  it("maps ResourceExhausted (429) to the backend's own honest cause, not a generic line", async () => {
    // grpc-gateway error bodies are JSON {"code":N,"message":"..."} (see
    // apiMessage() in actions.ts) — the real SubmitContribution refusal names
    // WHICH cap is exhausted, and that is what the user should read.
    (submitContribution as ReturnType<typeof vi.fn>).mockRejectedValue(
      new ApiError(429, JSON.stringify({ code: 8, message: "not enough of your monthly cap left for this reward" })),
    );
    const r = await submitContributionAction("", fd({ kind: "post", url: "https://x.test/a", disclosure: "on" }));
    expect(r).toBe("not enough of your monthly cap left for this reward");
  });

  it("maps InvalidArgument (400) to the backend's own message", async () => {
    (submitContribution as ReturnType<typeof vi.fn>).mockRejectedValue(
      new ApiError(400, JSON.stringify({ code: 3, message: "unknown contribution kind" })),
    );
    const r = await submitContributionAction("", fd({ kind: "post", url: "https://x.test/a", disclosure: "on" }));
    expect(r).toBe("unknown contribution kind");
  });

  it("falls back to a generic 400/429 message when the error body isn't the expected JSON shape", async () => {
    (submitContribution as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(429, "not valid json"));
    const r = await submitContributionAction("", fd({ kind: "post", url: "https://x.test/a", disclosure: "on" }));
    expect(r).toBe("Check the link and the type, then try again");
  });

  it("maps PermissionDenied (403) to a not-allowed message", async () => {
    (submitContribution as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(403, "not a member"));
    const r = await submitContributionAction("", fd({ kind: "post", url: "https://x.test/a", disclosure: "on" }));
    expect(r).toBe("Not allowed for this account");
  });

  it("falls back to a generic message on an unrecognized failure", async () => {
    (submitContribution as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("boom"));
    const r = await submitContributionAction("", fd({ kind: "post", url: "https://x.test/a", disclosure: "on" }));
    expect(r).toBe("Could not submit");
  });
});
