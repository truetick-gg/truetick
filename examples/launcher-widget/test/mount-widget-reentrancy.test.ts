import { describe, it, expect, afterEach, vi } from "vitest";
import { mountWidget } from "../src/widget";

afterEach(() => {
  vi.unstubAllGlobals();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
});

describe("mountWidget re-entrancy", () => {
  it("fetches device/start once even when Sign in is clicked twice before it resolves", async () => {
    localStorage.clear();

    // Never resolves — simulates device/start staying pending while the user double-clicks.
    const fetchMock = vi.fn((_input: RequestInfo | URL, _init?: RequestInit) => new Promise<Response>(() => {}));
    vi.stubGlobal("fetch", fetchMock);

    const el = document.createElement("div");
    mountWidget(el, { clientId: "demo-client", openUrl: () => {} });

    const button = el.querySelector("button");
    expect(button).not.toBeNull();
    expect(button?.textContent).toBe("Sign in with TrueTick");

    button?.click();
    button?.click();

    // Let any queued microtasks (the synchronous part of signIn/signInWithDevice up to their
    // first await) run before asserting.
    await Promise.resolve();
    await Promise.resolve();

    const deviceStartCalls = fetchMock.mock.calls.filter(([url]) => String(url).includes("/device/start"));
    expect(deviceStartCalls.length).toBe(1);
  });
});
