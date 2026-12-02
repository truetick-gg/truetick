import { describe, it, expect, vi } from "vitest";
import { render } from "@testing-library/react";
import { AuthForm } from "@/components/AuthForm";

const noop = vi.fn(async () => "");

describe("AuthForm referral code", () => {
  it("forwards ?ref code to signup", async () => {
    render(<AuthForm mode="signup" action={noop} referralCode="ABC123XY" />);
    const hidden = document.querySelector('input[name="referral_code"]') as HTMLInputElement;
    expect(hidden?.value).toBe("ABC123XY");
  });

  it("renders an empty hidden field when no referral code is present", () => {
    render(<AuthForm mode="signup" action={noop} />);
    const hidden = document.querySelector('input[name="referral_code"]') as HTMLInputElement;
    expect(hidden?.value).toBe("");
  });

  it("login mode does not render a referral hidden field", () => {
    render(<AuthForm mode="login" action={noop} referralCode="ABC123XY" />);
    const hidden = document.querySelector('input[name="referral_code"]');
    expect(hidden).toBeNull();
  });
});

// Task A4: /free CTAs link to /signup?intent=free — the signup page threads
// that query param through to the form so the signup() action can emit
// signup-from-free (see test/signup-action.test.ts for the action-level track).
describe("AuthForm intent field", () => {
  it("forwards ?intent=free to signup", async () => {
    render(<AuthForm mode="signup" action={noop} intent="free" />);
    const hidden = document.querySelector('input[name="intent"]') as HTMLInputElement;
    expect(hidden?.value).toBe("free");
  });

  it("renders an empty hidden field when no intent is present", () => {
    render(<AuthForm mode="signup" action={noop} />);
    const hidden = document.querySelector('input[name="intent"]') as HTMLInputElement;
    expect(hidden?.value).toBe("");
  });

  it("login mode does not render an intent hidden field", () => {
    render(<AuthForm mode="login" action={noop} intent="free" />);
    const hidden = document.querySelector('input[name="intent"]');
    expect(hidden).toBeNull();
  });
});

// FIX 1 (free-funnel review): /free's "Join the waitlist" CTAs link here with
// ?intent=free&waitlist=1 — the signup page threads that second param through
// the same way intent is threaded, so signup() can actually enroll the fresh
// account on the free waitlist (see test/signup-action.test.ts for the
// action-level auto-join assertions).
describe("AuthForm waitlist field", () => {
  it("forwards ?waitlist=1 to signup", async () => {
    render(<AuthForm mode="signup" action={noop} intent="free" waitlist="1" />);
    const hidden = document.querySelector('input[name="waitlist"]') as HTMLInputElement;
    expect(hidden?.value).toBe("1");
  });

  it("renders an empty hidden field when no waitlist param is present", () => {
    render(<AuthForm mode="signup" action={noop} />);
    const hidden = document.querySelector('input[name="waitlist"]') as HTMLInputElement;
    expect(hidden?.value).toBe("");
  });

  it("login mode does not render a waitlist hidden field", () => {
    render(<AuthForm mode="login" action={noop} intent="free" waitlist="1" />);
    const hidden = document.querySelector('input[name="waitlist"]');
    expect(hidden).toBeNull();
  });
});
