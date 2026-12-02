import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(() => undefined) })) }));
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => { throw new Error(`redirect:${to}`); }),
  useSearchParams: () => new URLSearchParams(),
  useRouter: () => ({ refresh: vi.fn() }),
}));
vi.mock("@/lib/session", () => ({ redirectIfSession: vi.fn(async () => {}), readSession: vi.fn(() => null), COOKIE: "session" }));
vi.mock("@/app/actions", () => ({ login: vi.fn(), signup: vi.fn() }));
vi.mock("@/lib/analytics-script", () => ({ UmamiScript: () => null }));

import { AuthShell } from "@/components/AuthShell";
import { AuthForm } from "@/components/AuthForm";
import NotFound from "@/app/not-found";
import { authContextLine } from "@/lib/auth-context";

// Public-pages pass, 2026-09-26: the pages without the site nav (login, 404,
// invite, reset…) had drifted from the rest of the site.
describe("system pages", () => {
  it("wear the TrueTick mark, not the decorative grass cube", () => {
    const { container } = render(<AuthShell>x</AuthShell>);
    const brand = screen.getByRole("link", { name: /truetick/i });
    expect(brand.querySelector("svg")).toBeTruthy();
    expect(container.querySelector(".grass-cube")).toBeNull();
  });

  it("404 offers Home, not the internal word 'Landing'", () => {
    render(<NotFound />);
    expect(screen.getByRole("link", { name: "Home" })).toHaveAttribute("href", "/");
    expect(screen.queryByRole("link", { name: /landing/i })).toBeNull();
  });
});

describe("login says why when it guards a flow", () => {
  it("device sign-in (CLI or an app) and invites get a line; ordinary logins don't", () => {
    expect(authContextLine("/dashboard/cli-auth?code=ABCD-EFGH")).toMatch(/continue a device sign-in/i);
    expect(authContextLine("/dashboard/cli-auth")).toMatch(/continue a device sign-in/i);
    expect(authContextLine("/invite?token=t1")).toMatch(/accept your invite/i);
    expect(authContextLine("/dashboard")).toBeNull();
    expect(authContextLine(undefined)).toBeNull();
  });

  // Review 2026-09-26: a device code can be started by anyone and sent as a
  // link, so first-party copy must never tell the visitor THEY started it.
  it("never asserts who started the device sign-in, and tells them to check", () => {
    for (const mode of ["login", "signup"] as const) {
      const line = authContextLine("/dashboard/cli-auth?code=ABCD-EFGH", mode)!;
      expect(line).not.toMatch(/sign-in you (just )?started|you've started/i);
      expect(line).toMatch(/only approve it if you started it yourself/i);
      expect(line).not.toMatch(/waiting|next screen/i);
    }
  });

  it("speaks the mode it sits under", () => {
    expect(authContextLine("/invite?token=t1", "login")).toMatch(/^Log in/);
    expect(authContextLine("/invite?token=t1", "signup")).toMatch(/^Create an account/);
  });

  it("AuthForm prints it under the heading, in both modes", () => {
    const { unmount } = render(<AuthForm mode="login" action={vi.fn() as never} next="/dashboard/cli-auth?code=ABCD-EFGH" />);
    expect(screen.getByText(/^Log in to continue a device sign-in/)).toBeTruthy();
    unmount();
    render(<AuthForm mode="signup" action={vi.fn() as never} next="/dashboard/cli-auth?code=ABCD-EFGH" />);
    expect(screen.getByText(/^Create an account to continue a device sign-in/)).toBeTruthy();
  });
});
