import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: () => undefined })) }));
vi.mock("@/components/AcceptInvite", () => ({ AcceptInvite: () => null }));

import InvitePage from "@/app/invite/page";

// UI/UX wave 1 (D): a logged-out invitee used to get bare /login and /signup
// links — after authenticating they landed on /dashboard with the token gone.
describe("/invite — logged out", () => {
  it("log in and sign up both come back to this invite", async () => {
    render((await InvitePage({ searchParams: Promise.resolve({ token: "tok123" }) })) as any);
    const back = encodeURIComponent("/invite?token=tok123");
    expect(screen.getByRole("link", { name: "Log in" })).toHaveAttribute("href", `/login?next=${back}`);
    expect(screen.getByRole("link", { name: "Sign up" })).toHaveAttribute("href", `/signup?next=${back}`);
  });
});
