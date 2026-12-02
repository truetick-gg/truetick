import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({ redirectIfSession: vi.fn(async () => undefined) }));
vi.mock("@/app/actions", () => ({ signup: vi.fn() }));
vi.mock("@/lib/analytics-script", () => ({ UmamiScript: () => <i data-testid="umami" /> }));

import Signup from "@/app/signup/page";

// Review M1: /signup?next=/invite?token=… would hand the invite token to the
// page-view tracker (and the tracker, once loaded, follows the client-side
// redirect to /invite?token=…). The invite page itself is noindex for exactly
// this token; signup is still counted server-side (trackServerEvent).
describe("/signup — analytics and invite tokens", () => {
  it("loads the tracker on a plain signup", async () => {
    render((await Signup({ searchParams: Promise.resolve({}) })) as any);
    expect(screen.queryByTestId("umami")).not.toBeNull();
  });

  it("skips the tracker when next carries an invite token", async () => {
    render((await Signup({ searchParams: Promise.resolve({ next: "/invite?token=abc" }) })) as any);
    expect(screen.queryByTestId("umami")).toBeNull();
  });
});
