import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { BuildInfo } from "@/components/server/BuildInfo";

// Honesty invariant (Task 5): installed_build is read from itzg's manifest on
// the owning node's disk; latest_build is "" whenever the vendor did not
// answer. update_available may only be true when BOTH numbers are real, and
// an unknown latest must never render as "up to date" — these tests exercise
// the actual rendered markup, not a mocked action, so a regression in the
// component itself (not just the api mapper) fails here.
describe("BuildInfo", () => {
  it("renders nothing when installedBuild is empty (never baked / custom jar / unsupported type)", () => {
    const { container } = render(<BuildInfo build={{ installedBuild: "", latestBuild: "", updateAvailable: false }} />);
    expect(container.textContent).toBe("");
  });

  it("renders nothing when build is undefined (fetch failed — fail-soft, not a guess)", () => {
    const { container } = render(<BuildInfo />);
    expect(container.textContent).toBe("");
  });

  it("renders the installed build with no freshness claim when the vendor is unknown", () => {
    render(<BuildInfo build={{ installedBuild: "132", latestBuild: "", updateAvailable: false }} />);
    expect(screen.getByText(/Paper build 132/)).toBeTruthy();
    expect(screen.queryByText(/Update available/)).toBeNull();
    // Must never claim freshness in either direction when latestBuild is unknown.
    expect(screen.queryByText(/up to date/i)).toBeNull();
  });

  it("renders the update-available line only when both numbers are real and differ", () => {
    render(<BuildInfo build={{ installedBuild: "132", latestBuild: "141", updateAvailable: true }} />);
    expect(screen.getByText(/Paper build 132/)).toBeTruthy();
    expect(screen.getByText(/Update available: 141/)).toBeTruthy();
  });

  it("shows the restart-applies caption alongside a real build number", () => {
    render(<BuildInfo build={{ installedBuild: "132", latestBuild: "", updateAvailable: false }} />);
    expect(screen.getByText(/Build updates apply when you start or restart the server/)).toBeTruthy();
  });

  // internal/provision.ReadInstalled learned the Purpur manifest (readPurpurInstalled)
  // and started returning a real Build for PURPUR servers too — the label must not
  // stay hardcoded to "Paper" once that happens (2026-07 whole-branch review finding:
  // a Purpur server rendered "Paper build 2568" directly under a PURPUR tile).
  it("labels a Purpur server's build as Purpur, not Paper", () => {
    render(<BuildInfo build={{ installedBuild: "2568", latestBuild: "", updateAvailable: false }} type="PURPUR" />);
    expect(screen.getByText(/Purpur build 2568/)).toBeTruthy();
    expect(screen.queryByText(/Paper build/)).toBeNull();
  });

  it("still labels a Paper server as Paper when type is explicit", () => {
    render(<BuildInfo build={{ installedBuild: "132", latestBuild: "", updateAvailable: false }} type="PAPER" />);
    expect(screen.getByText(/Paper build 132/)).toBeTruthy();
  });

  it("defaults to the Paper label when type is omitted (legacy callers)", () => {
    render(<BuildInfo build={{ installedBuild: "132", latestBuild: "", updateAvailable: false }} />);
    expect(screen.getByText(/Paper build 132/)).toBeTruthy();
  });
});
