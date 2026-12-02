import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

import { verifyNotice } from "@/lib/verify-notice";
import { AuthForm } from "@/components/AuthForm";
import { VerifiedNotice } from "@/components/VerifiedNotice";

const searchParams = vi.hoisted(() => ({ current: new URLSearchParams() }));
vi.mock("next/navigation", () => ({ useSearchParams: () => searchParams.current }));

// Second half of the "nothing happened" report: even when /verify worked, the
// user landed on a bare login form with no word about it — the ?verified=1 flag
// the route has always set was read by nobody.

describe("verifyNotice (query flag → user-visible outcome)", () => {
  it("reports success for ?verified=1", () => {
    expect(verifyNotice({ verified: "1" })).toEqual({ kind: "good", text: expect.stringMatching(/verified/i) });
  });

  it("reports failure for ?verify=failed", () => {
    expect(verifyNotice({ verify: "failed" })?.kind).toBe("bad");
  });

  it("stays silent on a plain visit", () => {
    expect(verifyNotice({})).toBeNull();
    expect(verifyNotice({ verified: "0" })).toBeNull();
    expect(verifyNotice({ verify: "something-else" })).toBeNull();
  });

  it("tolerates repeated params (string[])", () => {
    expect(verifyNotice({ verified: ["1", "1"] })?.kind).toBe("good");
  });

  // Honesty: the route bounces here on ANY verifyEmail failure, transport
  // hiccups included — so the copy must not assert the link was expired.
  it("does not claim to know WHY verification failed", () => {
    const text = verifyNotice({ verify: "failed" })!.text;
    expect(text).toMatch(/may have expired/i);
    expect(text).not.toMatch(/\b(is|was) (invalid|expired)\b/i);
  });
});

describe("AuthForm surfaces the notice", () => {
  const noop = async () => "";

  it("renders the success notice above the login form", () => {
    render(<AuthForm mode="login" action={noop} notice={{ kind: "good", text: "Email verified." }} />);
    expect(screen.getByRole("status")).toHaveTextContent("Email verified.");
  });

  it("renders the failure notice", () => {
    render(<AuthForm mode="login" action={noop} notice={{ kind: "bad", text: "That link didn't work." }} />);
    expect(screen.getByRole("status")).toHaveTextContent("That link didn't work.");
  });

  it("renders no notice region without one", () => {
    render(<AuthForm mode="login" action={noop} />);
    expect(screen.queryByRole("status")).toBeNull();
  });
});

// The logged-in half: /verify now lands on /dashboard?verified=1.
describe("VerifiedNotice (dashboard)", () => {
  it("confirms the verification on ?verified=1", () => {
    searchParams.current = new URLSearchParams("verified=1");
    render(<VerifiedNotice />);
    expect(screen.getByRole("status")).toHaveTextContent(/verified/i);
  });

  it("renders nothing on a normal dashboard visit", () => {
    searchParams.current = new URLSearchParams("");
    const { container } = render(<VerifiedNotice />);
    expect(container).toBeEmptyDOMElement();
  });
});
