import { render, screen, fireEvent, waitFor, act } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import fs from "node:fs";
import path from "node:path";

vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

import { ImportWorld } from "@/components/ImportWorld";
import { ConfirmProvider } from "@/components/ui";

function renderImport() {
  return render(
    <ConfirmProvider>
      <ImportWorld id="s1" blocked={false} />
    </ConfirmProvider>,
  );
}

// The 512 MB archive cap is real (the control plane enforces it; MAX_BYTES
// mirrors it), but it is not the only way in: SFTP (Settings → SFTP access)
// has no such cap, and a modded server routinely weighs gigabytes. Until
// 2026-09 the panel named only the archive route.
describe("ImportWorld", () => {
  it("names SFTP as the way in for servers over the archive cap, with the how-to", () => {
    renderImport();
    const link = screen.getByRole("link", { name: /sftp/i });
    expect(link.getAttribute("href")).toBe("/help/manage-files#sftp-access");
  });

  it("points an over-cap archive at SFTP instead of just refusing it", () => {
    const { container } = renderImport();
    const big = new File(["x"], "world.zip", { type: "application/zip" });
    Object.defineProperty(big, "size", { value: 600 * 1024 * 1024 });
    const input = container.querySelector('input[type="file"]') as HTMLInputElement;
    fireEvent.change(input, { target: { files: [big] } });
    fireEvent.click(screen.getByRole("button", { name: /import world/i }));
    expect(screen.getByText(/over the 512 MB limit/i).textContent).toMatch(/SFTP/);
  });
});

// R-N4 B7b: the control-plane saves the server's files first ("Before world
// import", 72 hours), so the dialog no longer says the current world is
// permanently overwritten — and an import whose snapshot outlasts the request
// shows as started, not as a failure and not as done.
describe("ImportWorld with the safety snapshot", () => {
  it("tells the truth about the snapshot and shows a long import as started", async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ pending: true, found: [], active: "" }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    try {
      const { container } = renderImport();
      const file = new File(["PK"], "world.zip", { type: "application/zip" });
      fireEvent.change(container.querySelector('input[type="file"]') as HTMLInputElement, { target: { files: [file] } });
      fireEvent.click(screen.getByRole("button", { name: /import world/i }));
      await waitFor(() => expect(screen.getByText(/saved first as a “Before world import” backup, kept for 72 hours/)).toBeInTheDocument());
      expect(screen.queryByText(/permanently/i)).toBeNull();
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: /replace & import/i }));
      });
      await waitFor(() => expect(screen.getByText(/^Import started/)).toBeInTheDocument());
      expect(fetchMock).toHaveBeenCalledTimes(1);
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

// The help article behind this control kept the old error text and offered
// trimming and re-packing as the only way past the cap after the panel had
// started naming SFTP. It has to say what the panel says.
describe("help: Import an existing world", () => {
  const md = fs.readFileSync(path.join(process.cwd(), "content", "help", "import-world.md"), "utf8");

  it("quotes the over-cap error exactly as the panel prints it", () => {
    const { container } = renderImport();
    const big = new File(["x"], "world.zip", { type: "application/zip" });
    Object.defineProperty(big, "size", { value: 600 * 1024 * 1024 });
    fireEvent.change(container.querySelector('input[type="file"]') as HTMLInputElement, { target: { files: [big] } });
    fireEvent.click(screen.getByRole("button", { name: /import world/i }));
    const shown = screen.getByText(/over the 512 MB limit/i).textContent ?? "";
    expect(shown.length).toBeGreaterThan(0);
    expect(md.replace(/\*/g, "").replace(/\s+/g, " ")).toContain(shown);
  });

  it("names SFTP, with the how-to link, in every paragraph that names the 512 MB cap", () => {
    const capped = md.split(/\n\s*\n/).filter(p => /512\s*MB/i.test(p));
    expect(capped.length).toBeGreaterThan(0);
    for (const p of capped) expect(p, p.slice(0, 90)).toContain("(/help/manage-files#sftp-access)");
  });
});
