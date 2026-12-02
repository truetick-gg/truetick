import { describe, it, expect } from "vitest";
import { backupKindLabel } from "@/lib/backupKind";

// Each backup row says which path took it (R-N4 B1, ADR-0089 D05). A row from
// before kinds were recorded ("legacy", or an older API with no kind at all)
// gets no label: which path took it is not known, and guessing would be a
// claim the platform cannot back.
describe("backupKindLabel", () => {
  it("names each recorded kind", () => {
    expect(backupKindLabel("auto")).toBe("Daily");
    expect(backupKindLabel("manual")).toBe("Manual");
    expect(backupKindLabel("scheduled")).toBe("Scheduled");
    expect(backupKindLabel("adopted")).toBe("Recovered");
    expect(backupKindLabel("reaped")).toBe("Final");
  });
  it("says which operation a pre-op snapshot was taken before", () => {
    expect(backupKindLabel("preop", "version-change")).toBe("Before version change");
    // R-N4 B7: the snapshots a world reset and a world deletion take.
    expect(backupKindLabel("preop", "world-reset")).toBe("Before world reset");
    expect(backupKindLabel("preop", "world-deletion")).toBe("Before world deletion");
    expect(backupKindLabel("preop", "reset-world")).toBe("Before reset world");
    expect(backupKindLabel("preop")).toBe("Before a change");
  });
  it("labels nothing it cannot back", () => {
    expect(backupKindLabel("legacy")).toBeNull();
    expect(backupKindLabel(undefined)).toBeNull();
    expect(backupKindLabel("")).toBeNull();
    expect(backupKindLabel("something-new")).toBeNull();
  });
});
