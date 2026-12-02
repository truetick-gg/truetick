import { describe, it, expect } from "vitest";
import { NextRequest } from "next/server";
import { middleware } from "../middleware";
import { COOKIE, SESSION_TTL_MS } from "../lib/session-edge";

// Self-hosted standalone Next derives req.url's origin from the internal bind
// address (localhost:3000), not the public Host header — and the edge runtime
// rejects relative Location values (TypeError: Invalid URL). The redirect
// origin must come from the proxy headers (Host / X-Forwarded-Proto) instead.

function token(issuedAt: number): string {
  const payload = Buffer.from(JSON.stringify({ a: "acc", e: "e@x", r: "user", v: false, s: 0, u: "uid1", m: "owner", t: issuedAt })).toString("base64url");
  return `${payload}.unverified-signature`; // middleware never verifies the signature (edge has no node crypto)
}

function make(path: string, opts: { host?: string; proto?: string; cookie?: "fresh" | "stale" | "garbage" } = {}) {
  const headers = new Headers();
  if (opts.host) headers.set("host", opts.host);
  if (opts.proto) headers.set("x-forwarded-proto", opts.proto);
  const req = new NextRequest(`http://localhost:3000${path}`, { headers });
  if (opts.cookie === "fresh") req.cookies.set(COOKIE, token(Date.now()));
  if (opts.cookie === "stale") req.cookies.set(COOKIE, token(Date.now() - SESSION_TTL_MS - 60_000));
  if (opts.cookie === "garbage") req.cookies.set(COOKIE, "present");
  return req;
}

function deletesCookie(res: Response): boolean {
  const sc = res.headers.get("set-cookie") ?? "";
  return sc.includes(`${COOKIE}=`) && /max-age=0|expires=Thu, 01 Jan 1970/i.test(sc);
}

describe("middleware redirects behind a reverse proxy", () => {
  it("sends unauthenticated /dashboard to /login on the public origin", () => {
    const res = middleware(make("/dashboard", { host: "truetick.gg", proto: "https" }));
    expect(res.status).toBe(307);
    // ADR-0084: carries a return-to path (safeNext-validated on the /login
    // side) so post-login lands back where the user was headed.
    expect(res.headers.get("location")).toBe("https://truetick.gg/login?next=%2Fdashboard");
  });

  it("does NOT bounce /login to /dashboard even with a fresh-looking cookie (loop fix)", () => {
    const res = middleware(make("/login", { host: "truetick.gg", proto: "https", cookie: "fresh" }));
    expect(res.headers.get("location")).toBeNull();
  });

  it("uses the request origin in dev (no forwarded headers)", () => {
    const res = middleware(make("/dashboard", { host: "localhost:3000" }));
    expect(res.headers.get("location")).toBe("http://localhost:3000/login?next=%2Fdashboard");
  });

  it("passes authenticated /dashboard through", () => {
    const res = middleware(make("/dashboard", { host: "truetick.gg", cookie: "fresh" }));
    expect(res.headers.get("location")).toBeNull();
  });

  it("never redirects to an untrusted Host (open-redirect hardening)", () => {
    const res = middleware(make("/dashboard", { host: "evil.example", proto: "https" }));
    expect(res.headers.get("location")).toBe("https://truetick.gg/login?next=%2Fdashboard");
  });
});

describe("expired-session loop breaking (ERR_TOO_MANY_REDIRECTS regression)", () => {
  // A >24h cookie used to ping-pong: requireSession() bounced /dashboard to
  // /login while the presence-only middleware bounced /login back. An expired
  // or garbage cookie must be treated as absent AND dropped from the browser.

  it("expired cookie on /dashboard: redirect to /login and delete the cookie", () => {
    const res = middleware(make("/dashboard", { host: "truetick.gg", proto: "https", cookie: "stale" }));
    expect(res.headers.get("location")).toBe("https://truetick.gg/login?next=%2Fdashboard");
    expect(deletesCookie(res)).toBe(true);
  });

  it("expired cookie on /login: render login (no redirect), delete the cookie", () => {
    const res = middleware(make("/login", { host: "truetick.gg", proto: "https", cookie: "stale" }));
    expect(res.headers.get("location")).toBeNull();
    expect(deletesCookie(res)).toBe(true);
  });

  it("garbage cookie behaves like no cookie", () => {
    const res = middleware(make("/login", { host: "truetick.gg", proto: "https", cookie: "garbage" }));
    expect(res.headers.get("location")).toBeNull();
    expect(deletesCookie(res)).toBe(true);
  });

  it("fresh cookie is never deleted", () => {
    const res = middleware(make("/dashboard", { host: "truetick.gg", cookie: "fresh" }));
    expect(res.headers.get("set-cookie")).toBeNull();
  });
});

// Review round 1 (B22): authorizeServerRoute answers page script with 401
// when a verdict ends the session, but a MISSING or EXPIRED cookie never got
// that far: this middleware redirected it to /login first, and fetch()
// follows a redirect. The icon card then read the login page's HTML as
// "server-icon.png … not a PNG", and its POST was re-sent to /login, whose
// 200 read as "Saved". Everything under /dashboard/servers/<id>/ is a raw
// route handler (no page lives there), so page script gets the same readable
// 401 there; a navigation (a download link) still goes to /login.
describe("raw server routes without a live cookie", () => {
  function req(path: string, headers: Record<string, string>, opts: { method?: string; cookie?: "stale" } = {}) {
    const r = new NextRequest(`http://localhost:3000${path}`, {
      method: opts.method ?? "GET",
      headers: { host: "truetick.gg", "x-forwarded-proto": "https", ...headers },
    });
    if (opts.cookie === "stale") r.cookies.set(COOKIE, token(Date.now() - SESSION_TTL_MS - 60_000));
    return r;
  }
  const FETCH = { "sec-fetch-site": "same-origin", "sec-fetch-mode": "cors", "sec-fetch-dest": "empty", accept: "*/*" };
  const LINK = { "sec-fetch-site": "same-origin", "sec-fetch-mode": "navigate", "sec-fetch-dest": "document", accept: "text/html,*/*;q=0.8" };

  it("the icon card's read with an expired cookie gets 401 with a readable reason, and the cookie is dropped", async () => {
    const { SESSION_ENDED_MESSAGE } = await import("../lib/session-check");
    const res = middleware(req("/dashboard/servers/s1/files/download?path=server-icon.png", FETCH, { cookie: "stale" }));
    expect(res.status).toBe(401);
    expect(res.headers.get("location")).toBeNull();
    expect(await res.text()).toBe(SESSION_ENDED_MESSAGE);
    expect(deletesCookie(res)).toBe(true);
  });

  it.each([
    ["the icon upload (POST)", "/dashboard/servers/s1/server-icon", "POST"],
    ["a diagnostics run (POST)", "/dashboard/servers/s1/diagnostics", "POST"],
    ["the diagnostics list", "/dashboard/servers/s1/diagnostics", "GET"],
    ["tick history", "/dashboard/servers/s1/tick-history?hours=24", "GET"],
  ])("%s with no cookie gets 401, not a redirect fetch() would follow", (_name, path, method) => {
    const res = middleware(req(path, FETCH, { method }));
    expect(res.status).toBe(401);
    expect(res.headers.get("location")).toBeNull();
  });

  it("a download link (a navigation) still goes to /login", () => {
    const res = middleware(req("/dashboard/servers/s1/backups/b1/download", LINK, { cookie: "stale" }));
    expect(res.status).toBe(307);
    // the link comes back after login (?next=, feat/app-signin)
    expect(res.headers.get("location")).toBe(`https://truetick.gg/login?next=${encodeURIComponent("/dashboard/servers/s1/backups/b1/download")}`);
  });

  // Safari before 16.4 sends no Fetch Metadata: a link asks for HTML, fetch() does not.
  it("without Fetch Metadata, a GET asking for HTML is a link; one asking for */* is script", () => {
    expect(middleware(req("/dashboard/servers/s1/files/download?path=a.txt", { accept: "text/html" })).status).toBe(307);
    expect(middleware(req("/dashboard/servers/s1/files/download?path=a.txt", { accept: "*/*" })).status).toBe(401);
  });

  // Pages keep the redirect: the App Router's own fetch (RSC) follows it to
  // /login and renders the login page.
  it("the server page itself, and other dashboard pages, still redirect", () => {
    for (const path of ["/dashboard/servers/s1", "/dashboard/servers/new", "/dashboard/wallet"]) {
      const res = middleware(req(path, { ...FETCH, rsc: "1" }));
      expect(res.status).toBe(307);
      expect(res.headers.get("location")).toBe(`https://truetick.gg/login?next=${encodeURIComponent(path)}`);
    }
  });

  it("a fresh cookie passes through to the route", () => {
    const r = req("/dashboard/servers/s1/tick-history?hours=24", FETCH);
    r.cookies.set(COOKIE, token(Date.now()));
    const res = middleware(r);
    expect(res.status).toBe(200);
    expect(res.headers.get("location")).toBeNull();
  });
});
