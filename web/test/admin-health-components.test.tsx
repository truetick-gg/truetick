import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { HealthStrip } from "@/components/admin/HealthStrip";
import { AttentionPanel } from "@/components/admin/AttentionPanel";

const cap = (o: any) => ({ activeServers: 0, coresUsed: 0, coresUsable: 8, ramUsedMb: 0, ramUsableMb: 60000, diskFreeMb: 100000, diskTotalMb: 466000, cpusPerServer: 1, maxServersPerAccount: 5, cpuTiers: [], ...o });

describe("HealthStrip", () => {
  it("shows a pill per region with disk% and marks a down region", () => {
    render(<HealthStrip regions={[
      { region: "na", label: "NA", available: true, freeAvailable: false, capacity: cap({ coresUsed: 4 }) },
      { region: "eu", label: "EU", available: false, freeAvailable: false, capacity: cap({}) },
    ]} />);
    expect(screen.getByText(/NA/)).toBeTruthy();
    expect(screen.getByText(/cores 50%/)).toBeTruthy();
    expect(screen.getByText(/EU/)).toBeTruthy();
    expect(screen.getByText(/down/)).toBeTruthy();
  });

  it("omits disk% when there's no disk capacity data (diskTotalMb === 0)", () => {
    render(<HealthStrip regions={[
      { region: "na", label: "NA", available: true, freeAvailable: false, capacity: cap({ diskTotalMb: 0, diskFreeMb: 0 }) },
    ]} />);
    expect(screen.queryByText(/disk/)).toBeNull();
  });

  it("omits cores%/RAM% when there's no capacity data (coresUsable === 0, ramUsableMb === 0)", () => {
    render(<HealthStrip regions={[
      { region: "na", label: "NA", available: true, freeAvailable: false, capacity: cap({ coresUsable: 0, coresUsed: 0, ramUsableMb: 0, ramUsedMb: 0 }) },
    ]} />);
    expect(screen.queryByText(/cores 0%/)).toBeNull();
    expect(screen.queryByText(/RAM 0%/)).toBeNull();
  });

  it("still shows a genuine 0% utilization when capacity data exists (coresUsed:0, coresUsable:8)", () => {
    render(<HealthStrip regions={[
      { region: "na", label: "NA", available: true, freeAvailable: false, capacity: cap({ coresUsed: 0, coresUsable: 8 }) },
    ]} />);
    expect(screen.getByText(/cores 0%/)).toBeTruthy();
  });
});

describe("AttentionPanel", () => {
  it("renders All clear when empty", () => {
    render(<AttentionPanel items={[]} />);
    expect(screen.getByText(/All clear/)).toBeTruthy();
  });
  it("renders each item with its label", () => {
    render(<AttentionPanel items={[{ kind: "offender", severity: "warn", href: "/x", label: "slow", detail: "TPS 12.4" }]} />);
    expect(screen.getByText("slow")).toBeTruthy();
    expect(screen.getByText(/TPS 12.4/)).toBeTruthy();
  });
});
