import { describe, it, expect } from "vitest";
import { freeSlotsFor, fits, cpusForRam, type Capacity } from "@/lib/capacity";

const cap: Capacity = { coresUsable: 5, coresUsed: 1, ramUsableMb: 12288, ramUsedMb: 2048, activeServers: 1, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };

describe("freeSlotsFor", () => {
  it("is the min of CPU slots and RAM slots for the chosen tier", () => {
    expect(freeSlotsFor(cap, 2048)).toBe(4);  // cores: 4, ram: floor(10240/2048)=5 -> 4
    expect(freeSlotsFor(cap, 8192)).toBe(1);  // ram-bound: floor(10240/8192)=1
  });
  it("never goes negative", () => {
    expect(freeSlotsFor({ ...cap, ramUsedMb: 12288 }, 2048)).toBe(0);
  });
  it("is float-safe with fractional cpusPerServer", () => {
    // 0.7 - 0.1 = 0.5999999999999999 in IEEE 754; /0.2 = 2.9999999999999996 —
    // a bare Math.floor would say 2 slots, the 1e-9 epsilon restores 3.
    expect(freeSlotsFor({ coresUsable: 0.7, coresUsed: 0.1, ramUsableMb: 12288, ramUsedMb: 0, activeServers: 0, cpusPerServer: 0.2, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] }, 2048)).toBe(3);
  });
});

const tierBase: Capacity = {
  coresUsable: 2, coresUsed: 1, ramUsableMb: 1 << 20, ramUsedMb: 0,
  activeServers: 2, cpusPerServer: 1, maxServersPerAccount: 5,
  diskFreeMb: 0, diskTotalMb: 0,
  cpuTiers: [ { ramMb: 2048, cpus: 0.5 }, { ramMb: 4096, cpus: 1.0 } ],
};

describe("cpu tiers", () => {
  it("cpusForRam round-ups to the tier", () => {
    expect(cpusForRam(tierBase, 2048)).toBe(0.5);
    expect(cpusForRam(tierBase, 3072)).toBe(1.0); // between → round up
    expect(cpusForRam(tierBase, 999999)).toBe(1.0); // over-top → top tier
  });
  it("fits uses the selected tier cost, not a flat per-server cost", () => {
    // 1.0 used, 1.0 free. A 2GB server costs 0.5 → fits.
    expect(fits(tierBase, 2048)).toBe(true);
  });
  it("cpusForRam falls back to cpusPerServer when no tiers", () => {
    expect(cpusForRam({ ...tierBase, cpuTiers: [] }, 2048)).toBe(1);
  });
});
