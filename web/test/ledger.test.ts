import { describe, it, expect } from "vitest";
import { ledgerDescription } from "@/lib/ledger";
import { formatDate } from "@/lib/formatDate";

describe("ledgerDescription", () => {
  it("maps internal kinds and dedup keys to human text", () => {
    expect(ledgerDescription("topup", "paddle:evt_123")).toBe("Paddle top-up");
    expect(ledgerDescription("topup", undefined)).toBe("Top-up");
    expect(ledgerDescription("accrual", undefined)).toBe("Usage charge (metered)");
    expect(ledgerDescription("flat", "flat-day:flattest:2026-06-11")).toBe("Daily flat charge — flattest");
    expect(ledgerDescription("admin_adjust", "admin:a@b.com: dev testing budget")).toBe("Admin adjustment — dev testing budget");
    expect(ledgerDescription("signup_credit", undefined)).toBe("Welcome credit");
  });
  it("labels a rolled-up accrual with its server id", () => {
    expect(ledgerDescription("accrual", "accrual-day:my-server:2026-06-13"))
      .toBe("Usage — my-server (metered)");
  });
  it("still labels a legacy bare accrual", () => {
    expect(ledgerDescription("accrual", "")).toBe("Usage charge (metered)");
  });
  it("falls back to raw kind·note for unknown kinds (honesty)", () => {
    expect(ledgerDescription("mystery", "x")).toBe("mystery · x");
    expect(ledgerDescription("mystery", undefined)).toBe("mystery");
  });
});

describe("formatDate", () => {
  it("renders a deterministic UTC stamp (no locale, no hydration mismatch)", () => {
    expect(formatDate("2026-06-11T21:13:38.132550Z")).toBe("2026-06-11 21:13 UTC");
  });
  it("passes through unparseable input untouched", () => {
    expect(formatDate("not-a-date")).toBe("not-a-date");
  });
});

describe("ledgerDescription — kinds that used to fall through", () => {
  // A referral reward belongs to the REFERRER, but its dedup key names the
  // INVITEE: "referral_reward:<referee account>". That key was written into the
  // note, so the referrer's statement rendered another customer's account id
  // (audit 2026-08-27). The backend no longer writes it, but rows already in
  // the ledger still carry it — so the renderer has to stop trusting the note
  // for this kind, not just the writer.
  it("never shows the invitee's account id on a referral reward", () => {
    const out = ledgerDescription("referral_reward", "referral_reward:acc_someoneelse");
    expect(out).not.toContain("acc_someoneelse");
    expect(out).not.toContain("referral_reward:");
    expect(out.toLowerCase()).toContain("referral");
  });

  // An approved contribution credits the wallet with kind "contribution_reward"
  // and a note built from the row's own dedup material: kind + " " + url_norm
  // (internal/store/contributions.go's ApproveContributionAndCredit). Falling
  // through to default printed both the internal kind and that dedup key on the
  // customer's statement: "contribution_reward · video youtube.com/watch?v=abc".
  it("never shows the internal kind or the dedup key on a contribution reward", () => {
    const out = ledgerDescription("contribution_reward", "video youtube.com/watch?v=abc");
    expect(out).not.toContain("contribution_reward");
    expect(out).not.toContain("youtube.com");
    expect(out.toLowerCase()).toContain("contribution");
  });

  it("labels the invitee's own signup bonus", () => {
    const out = ledgerDescription("referral_bonus", "referral_bonus:acc_self");
    expect(out).not.toContain("acc_self");
    expect(out.toLowerCase()).toContain("referral");
  });

  // A refund rendered as "refund · paddle-adj:adj_01h…" — an unexplained debit,
  // shown at exactly the moment the customer is looking at why their balance
  // dropped.
  it("explains a refund without showing the Paddle key", () => {
    const out = ledgerDescription("refund", "paddle-adj:adj_01hq");
    expect(out).not.toContain("adj_01hq");
    expect(out.toLowerCase()).toMatch(/refund|chargeback/);
  });

  // A one-off proration for a RAM upgrade is written with kind "flat" and a
  // "flat-resize:" note, so it was captioned "Daily flat charge" — a wrong
  // label on a real charge, not just an ugly one.
  it("does not caption a resize proration as a daily charge", () => {
    const out = ledgerDescription("flat", "flat-resize:srv-1:2026-08-27");
    expect(out.toLowerCase()).not.toContain("daily");
    expect(out.toLowerCase()).toMatch(/upgrade|resize|ram/);
  });

  // Regression: the normal daily flat charge must keep its caption and server.
  it("still captions a normal daily flat charge", () => {
    expect(ledgerDescription("flat", "flat-day:srv-1:2026-08-27")).toBe("Daily flat charge — srv-1");
  });
});
