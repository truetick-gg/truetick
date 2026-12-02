import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

vi.mock("@/app/actions", () => ({
  approveAppDeviceAction: vi.fn(),
  denyAppDeviceAction: vi.fn(),
}));

import { AppConsentPanel } from "@/components/AppConsentPanel";
import { approveAppDeviceAction, denyAppDeviceAction } from "@/app/actions";

const grant = {
  clientId: "dev-demo",
  clientName: "Demo Launcher",
  homepageUrl: "https://demo.example.com",
  scopes: ["servers:list", "some:future:scope"],
};

describe("AppConsentPanel (ADR-0084)", () => {
  it("shows the title, signed-in-as line, homepage link and the code", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    expect(screen.getByText("Sign in to Demo Launcher")).toBeInTheDocument();
    expect(screen.getByText(/signed in as me@x\.com/i)).toBeInTheDocument();
    expect(screen.getByText(/code: abcd-1234/i)).toBeInTheDocument();
    const link = screen.getByRole("link", { name: /demo\.example\.com/i });
    expect(link).toHaveAttribute("href", "https://demo.example.com");
    expect(link).toHaveAttribute("rel", expect.stringContaining("noopener"));
  });

  it("maps a known scope to its human sentence and shows an unknown scope's raw string (never hidden)", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    expect(screen.getByText(/see the servers you own or were invited to/i)).toBeInTheDocument();
    expect(screen.getByText("some:future:scope")).toBeInTheDocument();
  });

  // Fix round 1 item 3: WhoAmI (email) is reachable by every app token
  // regardless of scopes, and ListMyServers returns far more than "status and
  // a join address" — both must be named, not just servers:list's old text.
  it("always names email visibility, independent of the granted scopes", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={{ ...grant, scopes: [] }} email="me@x.com" />);
    expect(screen.getByText("See your email address")).toBeInTheDocument();
  });

  it("names the full set of server fields ListMyServers actually returns", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    const line = screen.getByText(/see the servers you own or were invited to/i);
    for (const field of ["status", "software", "version", "region", "players online", "your role"]) {
      expect(line.textContent).toMatch(new RegExp(field, "i"));
    }
  });

  // Final review C1: MyServer no longer carries the owning account's name
  // (it was the owner's signup email) — the consent copy must not promise it.
  it("does not claim the app sees who owns the servers", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    const line = screen.getByText(/see the servers you own or were invited to/i);
    expect(line.textContent).not.toMatch(/owning account|account.s name/i);
  });

  // Final review M9 (RFC 8628 §5.4): a phisher can start a flow with a real
  // launcher's public client_id and send the victim the code — the screen
  // must tell the user to continue only if they started it themselves.
  it("warns the user to continue only if they started this sign-in themselves", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    expect(screen.getByText(/only continue if you started signing in to demo launcher yourself just now/i)).toBeInTheDocument();
  });

  it("refuses to render a non-http(s) homepage as a clickable link (SSRF/XSS guard)", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={{ ...grant, homepageUrl: "javascript:alert(1)" }} email="me@x.com" />);
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("states the true-by-construction limits", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    expect(screen.getByText(/will not be able to start, stop, change or delete servers, or see billing/i)).toBeInTheDocument();
  });

  it("footer points to Profile -> Integrations -> Connected apps", () => {
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    expect(screen.getByText(/revoke access any time in profile/i)).toBeInTheDocument();
  });

  it("Allow calls approveAppDeviceAction(code) and shows the success state", async () => {
    (approveAppDeviceAction as ReturnType<typeof vi.fn>).mockResolvedValue({});
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    fireEvent.click(screen.getByRole("button", { name: /^allow$/i }));
    await waitFor(() => expect(screen.getByText(/you.re signed in\. return to demo launcher\./i)).toBeInTheDocument());
    expect(approveAppDeviceAction).toHaveBeenCalledWith("ABCD-1234");
  });

  it("Deny calls denyAppDeviceAction(code) and shows the denied state", async () => {
    (denyAppDeviceAction as ReturnType<typeof vi.fn>).mockResolvedValue({});
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    fireEvent.click(screen.getByRole("button", { name: /^deny$/i }));
    await waitFor(() => expect(screen.getByText(/access denied\. you can close this tab\./i)).toBeInTheDocument());
    expect(denyAppDeviceAction).toHaveBeenCalledWith("ABCD-1234");
  });

  it("surfaces the action's error message on failure", async () => {
    (approveAppDeviceAction as ReturnType<typeof vi.fn>).mockResolvedValue({ error: "Could not sign in — the code may be invalid or expired" });
    render(<AppConsentPanel code="ABCD-1234" grant={grant} email="me@x.com" />);
    fireEvent.click(screen.getByRole("button", { name: /^allow$/i }));
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(/could not sign in/i));
  });
});
