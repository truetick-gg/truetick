import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { CustomDomains } from "@/components/server/CustomDomains";

vi.mock("@/app/actions", () => ({
  addServerDomainAction: vi.fn(async () => ({})),
  removeServerDomainAction: vi.fn(async () => ({})),
}));

import { addServerDomainAction } from "@/app/actions";

const setup = { cnameTarget: "s1.truetick.gg", aRecordIp: "203.0.113.20" };

describe("CustomDomains", () => {
  it("refuses free plans with a plain explanation", () => {
    render(<CustomDomains id="s1" plan="free" setup={setup} domains={[]} />);
    expect(screen.getByText(/paid plan/i)).toBeTruthy();
  });

  it("refuses an unrecognised plan value the same as free (allowlist, not a blocklist)", () => {
    render(<CustomDomains id="s1" plan="trial" setup={setup} domains={[]} />);
    expect(screen.getByText(/paid plan/i)).toBeTruthy();
  });

  it("shows the exact record to create, using the setup RPC's own target", () => {
    render(<CustomDomains id="s1" plan="flat" setup={setup} domains={[]} />);
    // cnameTarget backs both the CNAME and SRV rows, so it can legitimately
    // appear more than once — assert presence, not a single instance.
    expect(screen.getAllByText("s1.truetick.gg").length).toBeGreaterThan(0);
    expect(screen.getByText("203.0.113.20")).toBeTruthy();
  });

  it("omits the CNAME/SRV rows when cnameTarget is empty, without a placeholder", () => {
    render(<CustomDomains id="s1" plan="flat" setup={{ cnameTarget: "", aRecordIp: "203.0.113.20" }} domains={[]} />);
    expect(screen.queryByText(/for a subdomain/i)).toBeNull();
    expect(screen.queryByText(/_minecraft\._tcp/i)).toBeNull();
    expect(screen.getByText("203.0.113.20")).toBeTruthy();
  });

  it("omits the A row when aRecordIp is empty, without a placeholder", () => {
    render(<CustomDomains id="s1" plan="flat" setup={{ cnameTarget: "s1.truetick.gg", aRecordIp: "" }} domains={[]} />);
    expect(screen.queryByText(/for a root domain \(its apex/i)).toBeNull();
    expect(screen.getAllByText("s1.truetick.gg").length).toBeGreaterThan(0);
  });

  // Regression guard for the exact failure Correction A exists to prevent:
  // when the RPC hands back NO usable target at all (fetch failure fallback
  // in page.tsx, or a legitimate backend state — no public domain configured,
  // or the server's node isn't in the active registry), the section must say
  // so plainly rather than render any of the CNAME/A/SRV copy with an empty
  // value standing in for the target.
  it("shows the honest fallback and renders none of the CNAME/A/SRV copy when both setup fields are empty", () => {
    render(<CustomDomains id="s1" plan="flat" setup={{ cnameTarget: "", aRecordIp: "" }} domains={[]} />);
    expect(screen.getByText(/setup details aren.t available/i)).toBeTruthy();
    expect(screen.queryByText(/for a subdomain/i)).toBeNull();
    expect(screen.queryByText(/for a root domain \(its apex/i)).toBeNull();
    expect(screen.queryByText(/_minecraft\._tcp/i)).toBeNull();
    expect(screen.queryByRole("button", { name: /^copy /i })).toBeNull();
  });

  it("shows a verified domain as working", () => {
    render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "verified", lastError: "", lastCheckedAt: "2026-09-08T10:00:00Z" }]} />,
    );
    expect(screen.getByText(/mc\.clan\.com/)).toBeTruthy();
    expect(screen.getByText(/working/i)).toBeTruthy();
  });

  // lastCheckedAt renders as an absolute, formatted date — never relative
  // ("2 hours ago"), which would itself smuggle in duration language.
  it("renders lastCheckedAt as an absolute formatted date, not the raw ISO string", () => {
    render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "verified", lastError: "", lastCheckedAt: "2026-09-08T10:00:00Z" }]} />,
    );
    expect(screen.queryByText(/2026-09-08T10:00:00Z/)).toBeNull();
    expect(screen.getByText(/Sep 8, 2026, 10:00 UTC/)).toBeTruthy();
  });

  // The honest failure text says what we actually saw, not "error".
  it("explains a failed check in terms of what was observed (not_pointing_at_us)", () => {
    render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "failed", lastError: "not_pointing_at_us", lastCheckedAt: "2026-09-08T10:00:00Z" }]} />,
    );
    expect(screen.getByText(/does not point at us/i)).toBeTruthy();
  });

  it("explains nxdomain and resolve_timeout distinctly", () => {
    const { unmount } = render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "failed", lastError: "nxdomain", lastCheckedAt: "" }]} />,
    );
    expect(screen.getByText(/could not find this domain in dns/i)).toBeTruthy();
    unmount();

    render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "failed", lastError: "resolve_timeout", lastCheckedAt: "" }]} />,
    );
    expect(screen.getByText(/could not reach dns/i)).toBeTruthy();
  });

  // An unrecognised machine code must render something non-committal, never a
  // guess at the reason and never the raw code dumped at the customer.
  it("renders a non-committal line for an unrecognised error code", () => {
    render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "failed", lastError: "some_future_code", lastCheckedAt: "" }]} />,
    );
    expect(screen.queryByText(/some_future_code/)).toBeNull();
    expect(screen.queryByText(/does not point at us/i)).toBeNull();
    expect(screen.queryByText(/could not find this domain in dns/i)).toBeNull();
    expect(screen.getByText(/could not verify/i)).toBeTruthy();
  });

  // No invented durations anywhere in this section (project hard rule 5): we do
  // not control the customer's zone TTL and must not promise one.
  it("never promises how long propagation takes", () => {
    const { container } = render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "pending", lastError: "", lastCheckedAt: "" }]} />,
    );
    expect(container.textContent).not.toMatch(/\b\d+\s*(minute|hour|min|hr)\b/i);
    expect(container.textContent?.toLowerCase()).not.toContain("propagat");
  });

  it("flags an apex domain and points at the A/SRV rows instead of a CNAME", () => {
    render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "clan.com", state: "pending", lastError: "", lastCheckedAt: "" }]} />,
    );
    expect(screen.getByText(/this is a root domain/i)).toBeTruthy();
  });

  it("does not flag a proper subdomain as an apex", () => {
    render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "verified", lastError: "", lastCheckedAt: "" }]} />,
    );
    expect(screen.queryByText(/this is a root domain/i)).toBeNull();
  });

  it("calls the add action with the trimmed domain typed into the form", async () => {
    render(<CustomDomains id="s1" plan="flat" setup={setup} domains={[]} />);
    const input = screen.getByLabelText("Domain");
    fireEvent.change(input, { target: { value: "  mc.clan.com  " } });
    fireEvent.click(screen.getByRole("button", { name: /add domain/i }));
    await waitFor(() => expect(addServerDomainAction).toHaveBeenCalledWith("s1", "mc.clan.com"));
  });

  it("shows a remove control for each claimed domain", () => {
    render(
      <CustomDomains id="s1" plan="flat" setup={setup}
        domains={[{ domain: "mc.clan.com", state: "verified", lastError: "", lastCheckedAt: "" }]} />,
    );
    expect(screen.getByRole("button", { name: /remove/i })).toBeTruthy();
  });
});
