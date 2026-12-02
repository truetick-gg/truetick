import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { VersionChange } from "@/components/VersionChange";

vi.mock("@/app/actions", () => ({ updateServerVersionAction: async () => ({}) }));

// "how do i change the server's java version" — asked in Discord, answered
// three different wrong ways, and nobody could check: the panel never named a
// Java version anywhere. This is the answer, placed in Settings → Core &
// version, which is exactly where the customer was told to look and found
// nothing.
//
// The value is NOT computed here. It arrives from the API, where it comes out
// of provision.JavaRuntimeForVersion — the same function that picks the
// container image tag. A TypeScript copy of that mapping would be a second
// truth about which JRE a server got, and it would need editing on every
// Minecraft release.
describe("VersionChange Java line", () => {
  const base = {
    id: "s1", type: "PAPER", version: "1.21.11",
    blocked: false, modpackManaged: false,
  };

  it("names the Java release the server runs on", () => {
    render(<VersionChange {...base} javaRuntime="25" />);
    expect(screen.getByText(/Java 25/)).toBeTruthy();
  });

  it("explains that Java follows the Minecraft version rather than being its own setting", () => {
    render(<VersionChange {...base} javaRuntime="25" />);
    // The customer's actual question was how to CHANGE it. Naming the version
    // without saying why there is no control for it just moves the question.
    expect(screen.getByText(/isn't a separate setting/i)).toBeTruthy();
  });

  it("says nothing when the server does not run a JVM image", () => {
    // PUMPKIN is a Rust server; VELOCITY runs a different image whose JRE this
    // mapping says nothing about. The API sends "" for both, and an invented
    // Java version is worse than no line at all.
    render(<VersionChange {...base} type="PUMPKIN" javaRuntime="" />);
    expect(screen.queryByText(/Java/)).toBeNull();
  });

  it("says nothing when the field is absent (older API response)", () => {
    render(<VersionChange {...base} />);
    expect(screen.queryByText(/Java/)).toBeNull();
  });
});
