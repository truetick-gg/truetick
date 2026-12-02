// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/headers", () => ({
  headers: vi.fn(async () =>
    new Headers({ "user-agent": "test-ua", host: "truetick.gg", "x-forwarded-for": "1.2.3.4" })),
}));
// next/script renders an async-loaded <script>; in jsdom just substitute a plain one
vi.mock("next/script", () => ({
  default: (props: Record<string, unknown>) => <script {...props} />,
}));

import { UmamiScript } from "@/lib/analytics-script";
import { trackServerEvent } from "@/lib/analytics";

describe("UmamiScript", () => {
  afterEach(() => vi.unstubAllEnvs());

  it("renders nothing without NEXT_PUBLIC_UMAMI_WEBSITE_ID", () => {
    vi.stubEnv("NEXT_PUBLIC_UMAMI_WEBSITE_ID", "");
    const { container } = render(<UmamiScript />);
    expect(container.querySelector("script")).toBeNull();
  });

  it("renders the first-party script tag when the id is set", () => {
    vi.stubEnv("NEXT_PUBLIC_UMAMI_WEBSITE_ID", "abc-123");
    const { container } = render(<UmamiScript />);
    const s = container.querySelector("script");
    expect(s?.getAttribute("src")).toBe("/t.js");
    expect(s?.getAttribute("data-website-id")).toBe("abc-123");
  });
});

describe("trackServerEvent", () => {
  beforeEach(() => vi.stubGlobal("fetch", vi.fn(async () => new Response("ok"))));
  afterEach(() => { vi.unstubAllGlobals(); vi.unstubAllEnvs(); });

  it("no-ops without website id", async () => {
    vi.stubEnv("NEXT_PUBLIC_UMAMI_WEBSITE_ID", "");
    await trackServerEvent("signup");
    expect(fetch).not.toHaveBeenCalled();
  });

  it("posts the event with forwarded UA and hostname", async () => {
    vi.stubEnv("NEXT_PUBLIC_UMAMI_WEBSITE_ID", "abc-123");
    await trackServerEvent("signup");
    expect(fetch).toHaveBeenCalledTimes(1);
    const [url, init] = vi.mocked(fetch).mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe("http://127.0.0.1:3001/api/send");
    const body = JSON.parse(String(init.body));
    expect(body.type).toBe("event");
    expect(body.payload.name).toBe("signup");
    expect(body.payload.website).toBe("abc-123");
    expect(body.payload.hostname).toBe("truetick.gg");
    expect((init.headers as Record<string, string>)["User-Agent"]).toBe("test-ua");
  });

  it("never throws when umami is down", async () => {
    vi.stubEnv("NEXT_PUBLIC_UMAMI_WEBSITE_ID", "abc-123");
    vi.stubGlobal("fetch", vi.fn(async () => { throw new Error("ECONNREFUSED"); }));
    await expect(trackServerEvent("signup")).resolves.toBeUndefined();
  });

  it("puts the url param in payload.url", async () => {
    vi.stubEnv("NEXT_PUBLIC_UMAMI_WEBSITE_ID", "abc-123");
    await trackServerEvent("topup", "/wallet");
    const [, init] = vi.mocked(fetch).mock.calls[0] as unknown as [string, RequestInit];
    const body = JSON.parse(String(init.body));
    expect(body.payload.url).toBe("/wallet");
  });
});
