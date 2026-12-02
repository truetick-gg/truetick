import { describe, expect, it, vi } from "vitest";
import { useReducer } from "react";
import { render, screen, fireEvent, within } from "@testing-library/react";
import { GuidedView } from "@/components/createServer/GuidedView";
import { draftReducer, initialDraft, derive } from "@/lib/serverDraft";
import { planEstimate } from "@/lib/createServer";
import type { Region } from "@/lib/api";

vi.mock("@/app/actions", () => ({
  searchModpacksAction: async () => ({ hits: [] }),
  getModpackVersionsAction: async () => ({ versions: [] }),
}));

const cap = { coresUsable: 4, coresUsed: 0, ramUsableMb: 16384, ramUsedMb: 0, activeServers: 0, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };
const na: Region = { region: "na", label: "North America", available: true, capacity: cap, freeAvailable: true };
const eu: Region = { region: "eu", label: "Europe", available: true, capacity: cap, freeAvailable: false };

function Harness({ regions = [na, eu], ramMax = 16384, initialModpack }: { regions?: Region[]; ramMax?: number; initialModpack?: { slug: string; platform: string } }) {
  const [draft, dispatch] = useReducer(draftReducer, undefined, () => initialDraft({ regions, ramMax, defaultVersion: "26.3", initialModpack: !!initialModpack }));
  const x = derive(draft, { cap, regions, accountCap: 0, count: 0, grantHours: 20, discountBps: 0 });
  return (
    <GuidedView draft={draft} x={x} dispatch={dispatch} cfEnabled={false} vopts={["LATEST", "26.3", "1.21.11"]}
      ramOpts={[2048, 4096, 6144, 8192]} grantHours={20} discountBps={0} initialModpack={initialModpack}
      onModpackSelect={sel => dispatch({ type: "modpack", sel })}
      footer={<button type="submit" disabled={!x.canCreate}>Craft server</button>} />
  );
}
const slot = (caption: RegExp) => screen.getByRole("button", { name: caption });

describe("GuidedView", () => {
  it("renders nine slots and a recipe book", () => {
    render(<Harness />);
    for (const c of [/^game:/i, /^version:/i, /^world:/i, /^rules:/i, /^who:/i, /^name:/i, /^region:/i, /^power:/i, /^uptime:/i]) expect(slot(c)).toBeInTheDocument();
    expect(screen.getByRole("group", { name: /recipes/i })).toBeInTheDocument();
  });

  it("a recipe fills slots; editing one marks the recipe modified", () => {
    render(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: /creative build/i }));
    expect(slot(/^world:/i)).toHaveTextContent("Superflat");
    expect(slot(/^rules:/i)).toHaveTextContent("Creative · Peaceful");
    fireEvent.click(slot(/^world:/i));
    fireEvent.click(within(screen.getByRole("region", { name: /world options/i })).getByRole("button", { name: /amplified/i }));
    expect(screen.getByRole("button", { name: /creative build/i })).toHaveTextContent("modified");
  });

  it("slot buttons toggle one panel with aria-expanded", () => {
    render(<Harness />);
    fireEvent.click(slot(/^rules:/i));
    expect(slot(/^rules:/i)).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(slot(/^region:/i));
    expect(slot(/^rules:/i)).toHaveAttribute("aria-expanded", "false");
    expect(screen.getAllByRole("region")).toHaveLength(1);
  });

  it("hardcore locks the other difficulties", () => {
    render(<Harness />);
    fireEvent.click(slot(/^rules:/i));
    const panel = screen.getByRole("region", { name: /rules options/i });
    const toggle = within(panel).getByRole("button", { name: /^hardcore/i });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    fireEvent.click(toggle);
    // Stable name — state is aria-pressed, not a label that flips Off/On.
    expect(within(panel).getByRole("button", { name: /^hardcore/i })).toHaveAttribute("aria-pressed", "true");
    expect(within(panel).getByRole("button", { name: /^hard$/i })).toHaveAttribute("aria-pressed", "true");
    expect(within(panel).getByRole("button", { name: /^peaceful$/i })).toBeDisabled();
  });

  it("name is needed and gates the craft button", () => {
    render(<Harness />);
    expect(screen.getByRole("button", { name: /craft server/i })).toBeDisabled();
    expect(screen.getByText("Name your server first.")).toBeInTheDocument();
    fireEvent.click(slot(/^name:/i));
    fireEvent.change(screen.getByLabelText(/server name/i), { target: { value: "castle" } });
    expect(screen.getByRole("button", { name: /craft server/i })).not.toBeDisabled();
    expect(slot(/^name:/i)).toHaveTextContent("castle");
  });

  it("only the notice/block-reason lines are a live region, not the whole card", () => {
    const { container } = render(<Harness />);
    const live = container.querySelectorAll("[aria-live]");
    expect(live).toHaveLength(1);
    expect(live[0]).toHaveTextContent("Name your server first.");
    expect(live[0]).not.toHaveTextContent(/\/mo/);
  });

  it("Free locks game and power; the panel explains why", () => {
    render(<Harness />);
    fireEvent.click(slot(/^uptime:/i));
    fireEvent.click(within(screen.getByRole("region", { name: /uptime options/i })).getByRole("button", { name: /^free/i }));
    expect(slot(/^game:/i)).toHaveAccessibleName(/locked/i);
    fireEvent.click(slot(/^game:/i));
    expect(screen.getByText(/Free runs plugin servers only/)).toBeInTheDocument();
  });

  it("uptime options show real prices from planEstimate", () => {
    render(<Harness />);
    fireEvent.click(slot(/^uptime:/i));
    const panel = screen.getByRole("region", { name: /uptime options/i });
    expect(within(panel).getByRole("button", { name: /always on/i })).toHaveTextContent("$12/mo"); // 4 GB × FLAT_PER_GB_MO $3
  });

  // Final review C1: a metered price without its "~5 h/day" assumption reads
  // as a flat monthly quote.
  it("uptime options carry each estimate's assumption (detail)", () => {
    render(<Harness />);
    fireEvent.click(slot(/^uptime:/i));
    const panel = screen.getByRole("region", { name: /uptime options/i });
    const metered = planEstimate("metered", 4, 20, 0).detail;
    expect(metered).toMatch(/h\/day/);
    expect(within(panel).getByRole("button", { name: /when you play/i })).toHaveTextContent(metered);
    expect(within(panel).getByRole("button", { name: /always on/i })).toHaveTextContent(planEstimate("flat", 4, 20, 0).detail);
  });

  it("Network recipe locks world/rules and sets Always on", () => {
    render(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: /^network/i }));
    expect(slot(/^world:/i)).toHaveAccessibleName(/locked/i);
    expect(slot(/^uptime:/i)).toHaveTextContent("Always on");
  });

  it("a modpack deep-link opens the version slot with the picker prefilled", () => {
    render(<Harness initialModpack={{ slug: "atm10", platform: "modrinth" }} />);
    expect(slot(/^version:/i)).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByDisplayValue("atm10")).toBeInTheDocument();
  });

  it("one region renders as an informational chip, not a button", () => {
    render(<Harness regions={[na]} />);
    fireEvent.click(slot(/^region:/i));
    const panel = screen.getByRole("region", { name: /region options/i });
    expect(within(panel).queryByRole("button")).toBeNull();
    expect(within(panel).getByText("North America")).toBeInTheDocument();
  });
});
