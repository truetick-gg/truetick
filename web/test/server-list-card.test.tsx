import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";

vi.mock("@/lib/server-icon", async (orig) => ({
  ...(await orig<typeof import("@/lib/server-icon")>()),
  convertToIconPng: vi.fn(),
}));

import { ServerListCard } from "@/components/server/ServerListCard";
import { convertToIconPng } from "@/lib/server-icon";

// Same fixtures as internal/servericon's Go tests. Resolved from the vitest
// cwd (web/), not import.meta.url: vitest rewrites that to a vite /@fs/ URL
// on Windows and the path comes out doubled (test/server-icon.test.ts hit
// this first; this file follows the same fix).
const fx = (name: string) =>
  new Uint8Array(readFileSync(join(process.cwd(), "..", "internal", "servericon", "testdata", name)));

function stubFetch(download: () => Response, upload: () => Response = () => new Response(null, { status: 204 })) {
  const f = vi.fn(async (url: string, init?: RequestInit) =>
    init?.method === "POST" ? upload() : download());
  vi.stubGlobal("fetch", f);
  return f;
}

const props = { id: "s1", motd: "", running: false, onRestart: vi.fn() };

beforeEach(() => {
  vi.unstubAllGlobals();
  vi.mocked(convertToIconPng).mockReset();
});

describe("ServerListCard — current icon status", () => {
  it("404 → no icon yet", async () => {
    stubFetch(() => new Response("not found", { status: 404 }));
    render(<ServerListCard {...props} />);
    expect(await screen.findByText(/No icon yet, so the server list shows the default one\./)).toBeTruthy();
  });

  it("a WebP named server-icon.png is called out by format", async () => {
    stubFetch(() => new Response(fx("webp-as-png.png"), { status: 200 }));
    render(<ServerListCard {...props} />);
    expect(await screen.findByText(/server-icon\.png is a WebP file, not a PNG/)).toBeTruthy();
    expect(screen.queryByAltText("Server icon")).toBeNull(); // preview shows the default, not the unreadable file
  });

  it("a 128×128 PNG reports its size", async () => {
    stubFetch(() => new Response(fx("png-128.png"), { status: 200 }));
    render(<ServerListCard {...props} />);
    expect(await screen.findByText(/server-icon\.png is 128×128\. Minecraft only reads 64×64/)).toBeTruthy();
  });

  it("a valid icon shows in the preview", async () => {
    stubFetch(() => new Response(fx("ok-64.png"), { status: 200 }));
    render(<ServerListCard {...props} />);
    const img = (await screen.findByAltText("Server icon")) as HTMLImageElement;
    expect(img.src.startsWith("data:image/png;base64,")).toBe(true);
  });

  it("a failed read claims nothing", async () => {
    const f = stubFetch(() => new Response("node unavailable", { status: 503 }));
    render(<ServerListCard {...props} />);
    await waitFor(() => expect(f).toHaveBeenCalled());
    expect(screen.queryByText(/No icon yet/)).toBeNull();
    expect(screen.queryByText(/server-icon\.png is/)).toBeNull();
    // A read failure means the panel doesn't know what players see — it must
    // not claim "Default icon" (that's only true for "absent"/"bad").
    await screen.findByRole("img", { name: "Icon unknown" });
    expect(screen.queryByRole("img", { name: "Default icon" })).toBeNull();
  });
});

describe("ServerListCard — upload", () => {
  const pick = () => {
    const input = screen.getByLabelText(/choose image/i) as HTMLInputElement;
    fireEvent.change(input, { target: { files: [new File(["x"], "banner.webp", { type: "image/webp" })] } });
  };

  it("converts, offers Fit/Fill for a non-square picture, saves, and says it shows while asleep", async () => {
    const f = stubFetch(() => new Response("not found", { status: 404 }));
    vi.mocked(convertToIconPng).mockResolvedValue({ png: fx("ok-64.png"), srcW: 1920, srcH: 1080 });
    render(<ServerListCard {...props} />);
    await screen.findByText(/No icon yet/);
    pick();
    expect(await screen.findByRole("button", { name: "Fit" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Fill" }));
    await waitFor(() => expect(vi.mocked(convertToIconPng)).toHaveBeenLastCalledWith(expect.any(File), "fill"));
    fireEvent.click(screen.getByRole("button", { name: /save icon/i }));
    expect(await screen.findByText("Saved.")).toBeTruthy();
    const post = f.mock.calls.find(([, init]) => init?.method === "POST");
    expect(post?.[0]).toBe("/dashboard/servers/s1/server-icon");
  });

  it("running server: saved copy points at a restart and the button restarts", async () => {
    stubFetch(() => new Response("not found", { status: 404 }));
    vi.mocked(convertToIconPng).mockResolvedValue({ png: fx("ok-64.png"), srcW: 64, srcH: 64 });
    const onRestart = vi.fn();
    render(<ServerListCard {...props} running onRestart={onRestart} />);
    await screen.findByText(/No icon yet/);
    pick();
    const saveBtn = await screen.findByRole("button", { name: /save icon/i });
    expect(screen.queryByRole("button", { name: "Fit" })).toBeNull(); // square picture: no Fit/Fill toggle
    fireEvent.click(saveBtn);
    expect(await screen.findByText("Saved. Players see it after a restart.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Restart now" }));
    expect(onRestart).toHaveBeenCalled();
  });

  it("an undecodable file shows an honest error", async () => {
    stubFetch(() => new Response("not found", { status: 404 }));
    vi.mocked(convertToIconPng).mockRejectedValue(new Error("decode"));
    render(<ServerListCard {...props} />);
    await screen.findByText(/No icon yet/);
    pick();
    expect(await screen.findByText("Couldn't read this image. Try a PNG or JPG.")).toBeTruthy();
  });

  it("an upstream rejection is shown verbatim", async () => {
    stubFetch(() => new Response("not found", { status: 404 }), () => new Response("icon must be a 64x64 PNG: not a PNG file", { status: 400 }));
    vi.mocked(convertToIconPng).mockResolvedValue({ png: fx("ok-64.png"), srcW: 64, srcH: 64 });
    render(<ServerListCard {...props} />);
    await screen.findByText(/No icon yet/);
    pick();
    fireEvent.click(await screen.findByRole("button", { name: /save icon/i }));
    expect(await screen.findByText(/icon must be a 64x64 PNG/)).toBeTruthy();
  });
});

describe("ServerListCard — MOTD preview", () => {
  it("renders both lines and explains the tooltip for a two-line MOTD", async () => {
    stubFetch(() => new Response("not found", { status: 404 }));
    render(<ServerListCard {...props} motd={String.raw`§aLine one\nLine two`} />);
    expect(await screen.findByText("Line one")).toBeTruthy();
    expect(screen.getByText("Line two")).toBeTruthy();
    expect(screen.getByText(/both lines stay and the sleep notice moves to the player-count tooltip/)).toBeTruthy();
  });

  it("one-line MOTD: line 2 is the sleep notice", async () => {
    stubFetch(() => new Response("not found", { status: 404 }));
    render(<ServerListCard {...props} motd="Solo" />);
    expect(await screen.findByText(/line 2 shows a sleep notice/)).toBeTruthy();
  });

  it("empty MOTD says so instead of inventing Paper's default", async () => {
    stubFetch(() => new Response("not found", { status: 404 }));
    render(<ServerListCard {...props} />);
    expect(await screen.findByText("No description set")).toBeTruthy();
  });
});

// Review round 1 (B22): a dead session's read used to come back as a 307 to
// /login that fetch() follows, and the login page's HTML then read as
// "server-icon.png is not a PNG". The middleware now answers such a read with
// 401; independently of that, a redirected response is never the icon.
describe("ServerListCard — a redirected read", () => {
  it("claims nothing about the icon", async () => {
    const f = stubFetch(() => {
      const res = new Response("<!DOCTYPE html><html><body>Sign in</body></html>", { status: 200, headers: { "content-type": "text/html" } });
      Object.defineProperty(res, "redirected", { value: true });
      return res;
    });
    render(<ServerListCard {...props} />);
    await waitFor(() => expect(f).toHaveBeenCalled());
    await screen.findByRole("img", { name: "Icon unknown" });
    expect(screen.queryByText(/server-icon\.png is/)).toBeNull();
  });
});
