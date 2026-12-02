import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { CreateServerForm } from "@/components/CreateServerForm";
import type { Region } from "@/lib/api";

// createServerAction is a vi.fn (not a plain async stub) so the form-submission
// tests below can inspect the real FormData React 19's form-action machinery
// builds from the DOM — this is the regression coverage for the hidden-ramMb
// fix (a disabled range input is excluded from FormData; see CreateServerForm).
const createServerAction = vi.hoisted(() => vi.fn(async (_prev: unknown, _form: FormData) => ""));
vi.mock("@/app/actions", () => ({
  createServerAction,
  searchModpacksAction: async () => ({ hits: [] }),
  getModpackVersionsAction: async () => ({ versions: [] }),
  // FIX 1.3 (free-funnel review): CreateServerForm now fetches waitlist
  // status unconditionally on mount, not just after a pool-full error — see
  // test/free-waitlist-ui.test.tsx for the dedicated waitlist-CTA coverage.
  waitlistStatusAction: async () => ({ onList: false, position: 0, region: "na" }),
  joinFreeWaitlistAction: async () => ({}),
}));

const cap = { coresUsable: 4, coresUsed: 0, ramUsableMb: 16384, ramUsedMb: 0, activeServers: 0, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };
const capFull = { ...cap, coresUsed: 4 }; // node at capacity

// Region fixtures
const regionNA: Region = { region: "na", label: "North America", available: true, capacity: cap, freeAvailable: true };
const regionEU: Region = { region: "eu", label: "Europe", available: true, capacity: cap, freeAvailable: true };
const regionUnavailable: Region = { region: "ap", label: "Asia Pacific", available: false, capacity: cap, freeAvailable: false };
const regionAtCap: Region = { region: "sa", label: "South America", available: true, capacity: capFull, freeAvailable: false };
// A region that IS available/has capacity but has NOT opted into the free pool
// (freeAvailable: false) — distinct from regionUnavailable/regionAtCap, which
// are blocked for reasons unrelated to the free tier.
const regionNoFree: Region = { region: "sa", label: "South America", available: true, capacity: cap, freeAvailable: false };

// The two-pane redesign presents plan/type as cards with names + blurbs rather
// than one-line chips. These helpers select the card buttons by the stable,
// unique bit of their accessible name so the tests don't couple to full copy.
const freeCard = () => screen.getByRole("button", { name: /h\/mo/i }); // Free plan card blurb ("… h/mo …")
const modsType = () => screen.getByRole("button", { name: /mods/i });   // "Mods" server-type card
const modpackType = () => screen.getByRole("button", { name: /modpack/i });
const proxyType = () => screen.getByRole("button", { name: /proxy/i });
// Reveal the collapsed "World & advanced" disclosure (seed/world-type/generator/MOTD).
const openAdvanced = () => fireEvent.click(screen.getByRole("button", { name: /world & advanced/i }));

describe("CreateServerForm", () => {
  beforeEach(() => createServerAction.mockClear());

  it("plugins mode shows Paper types, no modpack picker", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    expect(screen.getByText("Paper")).toBeTruthy();
    expect(screen.queryByPlaceholderText("Search packs…")).toBeNull();
  });

  it("mods mode offers loaders", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.click(modsType());
    expect(screen.getByText("Fabric")).toBeTruthy();
    expect(screen.getByText("NeoForge")).toBeTruthy();
  });

  it("modpack mode shows the picker and blocks low RAM", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.click(modpackType());
    expect(screen.getByPlaceholderText("Search packs…")).toBeTruthy();
    // RAM slider: change to 2048 MB — should disable Create for modded
    const ramSlider = container.querySelector('input[type="range"]') as HTMLInputElement;
    fireEvent.change(ramSlider, { target: { value: "2048" } });
    const btn = screen.getByRole("button", { name: /create server/i }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
  });

  // task-15, live QA 2026-08-15: proxy (VELOCITY) mode used to inherit the
  // modded-core 4096MB floor and its "Modded servers need at least 4 GB"
  // copy just because `mode !== "plugins"` — the API's own floor for
  // VELOCITY is 2048MB (internal/api/service.go's errProxyRAM), and the
  // modded 4096MB floor explicitly does NOT apply to it
  // (service_test.go). The false floor blocked a real create on a node
  // that only had 0.5 core free: 2048MB fits (0.5 core), 4096MB doesn't (1.0).
  it("proxy mode does not inherit the modded 4 GB floor — a 2 GB proxy is creatable", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "survival" } });
    fireEvent.click(proxyType());
    const ramSlider = container.querySelector('input[type="range"]') as HTMLInputElement;
    fireEvent.change(ramSlider, { target: { value: "2048" } });
    expect(screen.queryByText(/4096|modded servers/i)).toBeNull();
    const btn = screen.getByRole("button", { name: /create server/i }) as HTMLButtonElement;
    expect(btn.disabled).toBe(false);
  });

  it("proxy mode shows proxy-specific copy, never the mod-loader picker", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.click(proxyType());
    expect(screen.getByText(/creates a Velocity/i)).toBeTruthy();
    expect(screen.queryByLabelText(/Mod loader/i)).toBeNull();
  });

  // Task 9 audit (network-config-ownership, fix round 2): the exact same stale
  // sentence fixed in network-manager.test.tsx ("Task 9 audit" test above it)
  // was duplicated here, in the Create-server → Proxy flow's own helper text —
  // "Each backend needs Velocity forwarding enabled in its own config
  // (velocity-support)" told the owner to do by hand what the arc (task 8) now
  // writes for them. Fixed in CreateServerForm.tsx but never pinned by a test;
  // pinning it here closes that gap.
  it("proxy mode's helper text names the real requirement (Paper/Purpur), not manual velocity-support setup", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.click(proxyType());
    expect(screen.getByText(/Paper or Purpur/i)).toBeTruthy();
    expect(screen.queryByText(/velocity-support/i)).toBeNull();
  });

  it("shows metered and flat plan cards", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    expect(screen.getByText("Metered")).toBeTruthy();
    expect(screen.getByText("Flat 24/7")).toBeTruthy();
  });

  it("previews the normalized public address as you type", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} domain="truetick.gg" regions={[regionNA]} />);
    fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "My Server!" } });
    // The normalized address now appears both in the hostname hint and the live
    // summary panel — either presence proves the preview works.
    expect(screen.getAllByText("my-server.truetick.gg").length).toBeGreaterThan(0);
  });

  it("disables Create when node is at capacity and shows at-capacity chip", () => {
    render(<CreateServerForm cap={capFull} cfEnabled={false} regions={[regionAtCap]} />);
    const btn = screen.getByRole("button", { name: /create server/i }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    // "at capacity" / "we don't oversell" now appear in both the region-picker
    // hint and the prominent gate banner beside Create — assert presence, not count.
    expect(screen.getAllByText(/at capacity/i).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/we don't oversell/i).length).toBeGreaterThan(0);
  });

  it("disables Create when hostname is invalid", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "ab" } });
    const btn = screen.getByRole("button", { name: /create server/i }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
  });

  it("enables Create when hostname valid, capacity available, RAM ok", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "survival" } });
    const btn = screen.getByRole("button", { name: /create server/i }) as HTMLButtonElement;
    expect(btn.disabled).toBe(false);
  });

  it("shows account cap warning when at limit", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} count={5} accountCap={5} regions={[regionNA]} />);
    expect(screen.getByText(/server limit reached/i)).toBeTruthy();
    const btn = screen.getByRole("button", { name: /create server/i }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
  });

  it("shows the world-type section with the SkyFactory example for modpacks", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.click(modpackType());
    openAdvanced(); // seed/world-type/generator now live behind the disclosure
    // levelType and levelSeed are always shown (all modes); levelType label is "World type"
    expect(screen.getByLabelText(/World type/i)).toBeInTheDocument();
    // generatorSettings (modpack-only) — identified by its unique placeholder
    expect(screen.getByPlaceholderText(/Topography-Preset/)).toBeInTheDocument();
    // SkyFactory hint text visible
    expect(screen.getByText(/Topography-Preset/)).toBeInTheDocument();
  });

  it("shows seed and world-type inputs for plugins mode (not just modded)", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    openAdvanced();
    // default mode is plugins — seed and world type must be present once expanded
    expect(screen.getByLabelText(/Seed/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/World type/i)).toBeInTheDocument();
  });

  it("links the pre-tuned configs guide in plugins mode", () => {
    // plugins mode is the default render in this file's other tests
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    const link = screen.getByRole("link", { name: /what we change/i });
    expect(link).toHaveAttribute("href", "/guides/pre-tuned-server-configs");
  });

  // ── Region picker tests ────────────────────────────────────────────────────

  it("one available region → informational chip (span, not button) with its label, hidden region = that region", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    // Should render the region label (in the chip; the summary panel echoes it too)
    expect(screen.getAllByText("North America").length).toBeGreaterThan(0);
    // The chip should be a <span>, not a <button> (informational, not clickable)
    const regionChips = container.querySelectorAll(".preset");
    const naChip = Array.from(regionChips).find(el => el.textContent?.includes("North America"));
    expect(naChip).toBeTruthy();
    expect(naChip!.tagName.toLowerCase()).toBe("span");
    // Hidden input carries the region
    const hidden = container.querySelector('input[name="region"]') as HTMLInputElement;
    expect(hidden).toBeTruthy();
    expect(hidden.value).toBe("na");
  });

  it("two available regions → two preset buttons; clicking second switches selection + hidden input updates", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA, regionEU]} />);
    // Both region buttons should be present (scoped to buttons — the summary
    // panel also renders the selected region's label as text).
    const naBtn = () => screen.getByRole("button", { name: /north america/i });
    const euBtn = () => screen.getByRole("button", { name: /europe/i });
    expect(naBtn()).toBeTruthy();
    expect(euBtn()).toBeTruthy();
    // First (na) starts selected
    const hidden = container.querySelector('input[name="region"]') as HTMLInputElement;
    expect(hidden.value).toBe("na");
    // Click Europe
    fireEvent.click(euBtn());
    expect(hidden.value).toBe("eu");
    // NA button loses "on", EU button gains "on"
    expect(naBtn().className).not.toMatch(/\bon\b/);
    expect(euBtn().className).toMatch(/\bon\b/);
  });

  it("unavailable region → rendered disabled with unavailable text, not selectable", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA, regionUnavailable]} />);
    // AP region should be visible
    expect(screen.getByText(/Asia Pacific/)).toBeTruthy();
    // Should be disabled
    const apBtn = Array.from(container.querySelectorAll("button")).find(
      el => el.textContent?.includes("Asia Pacific")
    ) as HTMLButtonElement | undefined;
    expect(apBtn).toBeTruthy();
    expect(apBtn!.disabled).toBe(true);
    // Should have "unavailable" hint
    expect(screen.getByText(/unavailable/i)).toBeTruthy();
    // Clicking it doesn't change region from na
    const hidden = container.querySelector('input[name="region"]') as HTMLInputElement;
    expect(hidden.value).toBe("na");
    fireEvent.click(apBtn!);
    expect(hidden.value).toBe("na"); // unchanged
  });

  it("single region with available:false → informational chip has 'temporarily unavailable', no 'on' class", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionUnavailable]} />);
    // Should still render the label
    expect(screen.getByText(/Asia Pacific/)).toBeTruthy();
    // The chip is a span (informational, not clickable)
    const regionChips = container.querySelectorAll(".preset");
    const apChip = Array.from(regionChips).find(el => el.textContent?.includes("Asia Pacific"));
    expect(apChip).toBeTruthy();
    expect(apChip!.tagName.toLowerCase()).toBe("span");
    // Should NOT have the "on" active class
    expect(apChip!.className).not.toMatch(/\bon\b/);
    // Should show "temporarily unavailable" text
    expect(apChip!.textContent).toMatch(/temporarily unavailable/i);
  });

  it("region at-capacity for chosen RAM → disabled with at-capacity hint", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA, regionAtCap]} />);
    // South America (capFull) should appear
    expect(screen.getByText(/South America/)).toBeTruthy();
    const saBtn = Array.from(container.querySelectorAll("button")).find(
      el => el.textContent?.includes("South America")
    ) as HTMLButtonElement | undefined;
    expect(saBtn).toBeTruthy();
    expect(saBtn!.disabled).toBe(true);
    // Should have at-capacity hint in the label or nearby
    expect(saBtn!.textContent).toMatch(/at capacity/i);
  });

  // ── Free-tier card (Task 10) ────────────────────────────────────────────────

  it("Free card renders with the REAL grant hours from the usage fetch", () => {
    // regionNA has freeAvailable: true — a region has actually opted into the
    // free pool, so the card is allowed to render.
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    expect(screen.getByText(/20 h\/mo, then it sleeps until the 1st\. Plugins, 2 GB\./)).toBeTruthy();
  });

  it("Free card is absent when the usage fetch failed (grantHours null)", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={null} />);
    expect(screen.queryByRole("button", { name: /h\/mo/i })).toBeNull();
  });

  it("Free card is absent when grantHours is omitted (same fail-soft default)", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    expect(screen.queryByRole("button", { name: /h\/mo/i })).toBeNull();
  });

  it("Free card is absent when grantHours is real but NO region has opted into the free pool (honestly-inert ship state)", () => {
    // This is the shipped-default case: freePoolCores=0 on every node means
    // every region's freeAvailable is false, even though the config-default
    // grant hours still comes back non-null from GetFreeUsage. The card must
    // not render — there is nowhere Free is actually offered.
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNoFree]} grantHours={20} />);
    expect(screen.queryByRole("button", { name: /h\/mo/i })).toBeNull();
  });

  it("selecting Free pins RAM to 2048 (disabled) with the honest caption", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    fireEvent.click(freeCard());
    const ramSlider = container.querySelector('input[type="range"]') as HTMLInputElement;
    expect(ramSlider.value).toBe("2048");
    expect(ramSlider.disabled).toBe(true);
    expect(screen.getByText("Free plan is fixed at 2 GB")).toBeTruthy();
  });

  it("selecting Free disables Mods/Modpack type cards with an honest hint, forces plugins mode", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    // Start in mods mode, then switch to Free — mode must be forced back to plugins.
    fireEvent.click(modsType());
    expect(screen.getByText("Fabric")).toBeTruthy();
    fireEvent.click(freeCard());
    expect(screen.queryByText("Fabric")).toBeNull(); // back in plugins mode
    expect((modsType() as HTMLButtonElement).disabled).toBe(true);
    expect((modpackType() as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText(/Mods need 4 GB, which is a paid plan/)).toBeTruthy();
    // Clicking the disabled Mods card must not switch mode
    fireEvent.click(modsType());
    expect(screen.queryByText("Fabric")).toBeNull();
  });

  it("selecting Free disables a region without freeAvailable, with an honest hint", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA, regionNoFree]} grantHours={20} />);
    fireEvent.click(freeCard());
    const saBtn = Array.from(container.querySelectorAll("button")).find(
      el => el.textContent?.includes("South America")
    ) as HTMLButtonElement | undefined;
    expect(saBtn).toBeTruthy();
    expect(saBtn!.disabled).toBe(true);
    expect(saBtn!.textContent).toMatch(/Free isn't available in this region yet/);
    // NA (freeAvailable: true) stays clickable
    const naBtn = screen.getByRole("button", { name: /north america/i }) as HTMLButtonElement;
    expect(naBtn.disabled).toBe(false);
  });

  it("switching away from Free restores the normal RAM slider and type cards", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    fireEvent.click(freeCard());
    fireEvent.click(screen.getByText("Metered"));
    const ramSlider = container.querySelector('input[type="range"]') as HTMLInputElement;
    expect(ramSlider.disabled).toBe(false);
    expect((modsType() as HTMLButtonElement).disabled).toBe(false);
    expect(screen.queryByText("Free plan is fixed at 2 GB")).toBeNull();
  });

  it("Free plan estimate line shows $0.00 with the real grant hours, not a hardcoded number", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={7} />);
    fireEvent.click(freeCard());
    expect(screen.getByText(/\$0\.00 — 7 free hours per month, then it sleeps until the 1st/)).toBeTruthy();
  });

  // ── Form submission — hidden ramMb vs disabled slider (Task 10 fix round 1) ──
  // A disabled <input> is EXCLUDED from FormData. The RAM range input used to
  // carry name="ramMb" directly AND disabled={isFree} — so every Free submit
  // sent no ramMb at all, and the server action's own free gate rejected it
  // with "Free plan is fixed at 2048 MB RAM" even though the UI showed 2048.
  // Fix: an always-enabled hidden input now carries ramMb; the visible range
  // lost its `name` (it's presentational only while disabled).
  describe("submission carries ramMb", () => {
    it("Free plan submit: FormData has ramMb=2048 and plan=free (the regression case)", async () => {
      render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
      fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "survival" } });
      fireEvent.click(freeCard());
      fireEvent.click(screen.getByRole("button", { name: /create server/i }));
      await waitFor(() => expect(createServerAction).toHaveBeenCalled());
      const form = createServerAction.mock.calls[0][1] as FormData;
      expect(form.get("ramMb")).toBe("2048");
      expect(form.get("plan")).toBe("free");
    });

    it("non-free submit still carries the slider's chosen RAM value", async () => {
      const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
      fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "survival" } });
      const ramSlider = container.querySelector('input[type="range"]') as HTMLInputElement;
      fireEvent.change(ramSlider, { target: { value: "8192" } });
      fireEvent.click(screen.getByRole("button", { name: /create server/i }));
      await waitFor(() => expect(createServerAction).toHaveBeenCalled());
      const form = createServerAction.mock.calls[0][1] as FormData;
      expect(form.get("ramMb")).toBe("8192");
      expect(form.get("plan")).toBe("metered");
    });
  });
});
