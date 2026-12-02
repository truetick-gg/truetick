import fs from "node:fs";
import path from "node:path";
import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// The six auth pages (/login, /signup, /forgot, /reset, /invite,
// /verify-email-change) plus 404 and the root error boundary rendered a bare
// form or a bare paragraph on the body grid, with no nav — /invite without a
// token and 404 had no brand link either, a dead end. AuthShell is the one
// centered .block card they now share: brand link on top, Help · Status
// underneath, so every one of them has a way out.
vi.mock("server-only", () => ({}));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(() => undefined) })) }));
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => { throw new Error(`redirect:${to}`); }),
  useSearchParams: () => new URLSearchParams(),
  // The root error boundary's "Try again" refreshes the route (useRefreshRetry).
  useRouter: () => ({ refresh: vi.fn() }),
}));
vi.mock("@/lib/session", () => ({
  redirectIfSession: vi.fn(async () => {}),
  readSession: vi.fn(() => null),
  COOKIE: "session",
}));
vi.mock("@/app/actions", () => ({
  login: vi.fn(), signup: vi.fn(), requestReset: vi.fn(), resetPasswordAction: vi.fn(),
  confirmEmailChangeAction: vi.fn(async () => ({ error: "Link expired" })),
  acceptInviteAction: vi.fn(),
}));
vi.mock("@/lib/analytics-script", () => ({ UmamiScript: () => null }));

import { AuthShell } from "@/components/AuthShell";
import { AuthForm } from "@/components/AuthForm";
import NotFound from "@/app/not-found";
import ErrorPage from "@/app/error";
import InvitePage from "@/app/invite/page";
import ResetPage from "@/app/reset/page";
import ForgotPage from "@/app/forgot/page";
import VerifyEmailChangePage from "@/app/verify-email-change/page";

const noop = vi.fn(async () => "");
const noParams = Promise.resolve({} as Record<string, string | string[] | undefined>);
const inCard = (el: Element | null) => el?.closest(".auth-card.block") ?? null;

describe("AuthShell", () => {
  it("is a centered .block card with the brand link on top and Help · Status underneath", () => {
    const { container } = render(<AuthShell><p>hello</p></AuthShell>);
    const main = container.querySelector("main.auth-wrap") as HTMLElement;
    expect(main).not.toBeNull();
    const card = main.querySelector(".auth-card.block") as HTMLElement;
    expect(card).not.toBeNull();
    expect(card.textContent).toContain("hello");
    expect(card.querySelector("a.brand")?.getAttribute("href")).toBe("/");
    expect(screen.getByRole("link", { name: "Help" })).toHaveAttribute("href", "/help");
    expect(screen.getByRole("link", { name: "Status" })).toHaveAttribute("href", "/status");
  });

  it("carries its layout in components.css, not inline", () => {
    const css = fs.readFileSync(path.join(process.cwd(), "app", "styles", "components.css"), "utf8");
    expect(css).toMatch(/^\.auth-wrap\s*\{[^}]*max-width/m);
    expect(css).toMatch(/^\.auth-card\s*\{[^}]*padding/m);
  });
});

describe("auth and utility pages render inside AuthShell", () => {
  it("AuthForm (signup) — heading, form and the invited notice all in the card", () => {
    render(<AuthForm mode="signup" action={noop} referralCode="ABC123XY" />);
    expect(inCard(screen.getByRole("heading", { level: 1, name: /sign up/i }))).not.toBeNull();
    expect(inCard(screen.getByLabelText(/email/i))).not.toBeNull();
    expect(inCard(screen.getByText(/you were invited/i))).not.toBeNull();
    // The brand link the old bare layout carried is still there, still home.
    expect(screen.getByRole("link", { name: /truetick/i })).toHaveAttribute("href", "/");
  });

  it("404", () => {
    render(<NotFound />);
    expect(inCard(screen.getByRole("heading", { level: 1 }))).not.toBeNull();
    expect(inCard(screen.getByRole("link", { name: /dashboard/i }))).not.toBeNull();
  });

  it("root error boundary", () => {
    render(<ErrorPage error={Object.assign(new Error("x"), { digest: "d1" })} reset={() => {}} />);
    expect(inCard(screen.getByRole("heading", { level: 1, name: /something broke/i }))).not.toBeNull();
    expect(inCard(screen.getByRole("button", { name: /try again/i }))).not.toBeNull();
  });

  it("/invite without a token", async () => {
    render(await InvitePage({ searchParams: noParams }));
    expect(inCard(screen.getByRole("heading", { level: 1, name: /invalid invite link/i }))).not.toBeNull();
    // The dead end is gone: brand link home plus the Help/Status foot.
    expect(screen.getByRole("link", { name: /truetick/i })).toHaveAttribute("href", "/");
  });

  it("/invite, logged out", async () => {
    render(await InvitePage({ searchParams: Promise.resolve({ token: "t1" }) }));
    expect(inCard(screen.getByRole("heading", { level: 1, name: /you.ve been invited/i }))).not.toBeNull();
    expect(inCard(screen.getByRole("link", { name: /log in/i }))).not.toBeNull();
  });

  it("/reset without a token", async () => {
    render(await ResetPage({ searchParams: noParams }));
    expect(inCard(screen.getByRole("heading", { level: 1, name: /invalid reset link/i }))).not.toBeNull();
  });

  it("/reset with a token", async () => {
    render(await ResetPage({ searchParams: Promise.resolve({ token: "t1" }) }));
    expect(inCard(screen.getByRole("heading", { level: 1, name: /reset your password/i }))).not.toBeNull();
  });

  it("/forgot", async () => {
    render(await ForgotPage());
    expect(inCard(screen.getByRole("heading", { level: 1, name: /forgot your password/i }))).not.toBeNull();
    expect(inCard(screen.getByLabelText(/email/i))).not.toBeNull();
  });

  it("/verify-email-change", async () => {
    render(await VerifyEmailChangePage({ searchParams: Promise.resolve({ token: "t1" }) }));
    expect(inCard(screen.getByRole("heading", { level: 1, name: /confirmation failed/i }))).not.toBeNull();
  });
});
