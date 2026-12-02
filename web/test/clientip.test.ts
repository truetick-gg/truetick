import { describe, it, expect, afterEach, vi } from "vitest";

// Mock next/headers so we can drive the header values per test.
let headerStore: Record<string, string | undefined> = {};
vi.mock("next/headers", () => ({
  headers: async () => ({
    get: (name: string) => headerStore[name.toLowerCase()] ?? null,
  }),
}));

import { clientIp } from "../lib/clientip";

function setHeaders(h: Record<string, string | undefined>) {
  headerStore = {};
  for (const [k, v] of Object.entries(h)) headerStore[k.toLowerCase()] = v;
}

describe("clientIp", () => {
  const savedHops = process.env.XFF_TRUSTED_HOPS;

  afterEach(() => {
    if (savedHops === undefined) delete process.env.XFF_TRUSTED_HOPS;
    else process.env.XFF_TRUSTED_HOPS = savedHops;
    setHeaders({});
  });

  it("default (1 hop) returns the rightmost XFF entry", async () => {
    delete process.env.XFF_TRUSTED_HOPS;
    setHeaders({ "x-forwarded-for": "1.1.1.1, 2.2.2.2, 3.3.3.3" });
    expect(await clientIp()).toBe("3.3.3.3");
  });

  it("XFF_TRUSTED_HOPS=2 returns the second-from-right entry", async () => {
    process.env.XFF_TRUSTED_HOPS = "2";
    setHeaders({ "x-forwarded-for": "1.1.1.1, 2.2.2.2, 3.3.3.3" });
    expect(await clientIp()).toBe("2.2.2.2");
  });

  it("invalid XFF_TRUSTED_HOPS falls back to 1 (rightmost)", async () => {
    process.env.XFF_TRUSTED_HOPS = "not-a-number";
    setHeaders({ "x-forwarded-for": "1.1.1.1, 2.2.2.2" });
    expect(await clientIp()).toBe("2.2.2.2");
  });

  it("zero/negative XFF_TRUSTED_HOPS falls back to 1 (rightmost)", async () => {
    process.env.XFF_TRUSTED_HOPS = "0";
    setHeaders({ "x-forwarded-for": "1.1.1.1, 2.2.2.2" });
    expect(await clientIp()).toBe("2.2.2.2");
  });

  it("list shorter than trusted hops falls back to x-real-ip", async () => {
    process.env.XFF_TRUSTED_HOPS = "3";
    setHeaders({ "x-forwarded-for": "1.1.1.1, 2.2.2.2", "x-real-ip": "9.9.9.9" });
    expect(await clientIp()).toBe("9.9.9.9");
  });

  it("list shorter than trusted hops with no x-real-ip falls back to 'local'", async () => {
    process.env.XFF_TRUSTED_HOPS = "5";
    setHeaders({ "x-forwarded-for": "1.1.1.1" });
    expect(await clientIp()).toBe("local");
  });

  it("absent XFF falls back to x-real-ip", async () => {
    delete process.env.XFF_TRUSTED_HOPS;
    setHeaders({ "x-real-ip": "9.9.9.9" });
    expect(await clientIp()).toBe("9.9.9.9");
  });

  it("absent XFF and x-real-ip falls back to 'local'", async () => {
    delete process.env.XFF_TRUSTED_HOPS;
    setHeaders({});
    expect(await clientIp()).toBe("local");
  });

  it("trims whitespace around the selected entry", async () => {
    delete process.env.XFF_TRUSTED_HOPS;
    setHeaders({ "x-forwarded-for": "1.1.1.1 ,  2.2.2.2  " });
    expect(await clientIp()).toBe("2.2.2.2");
  });
});
