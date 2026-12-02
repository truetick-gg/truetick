import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { CreateServerForm } from "@/components/CreateServerForm";
import type { Region } from "@/lib/api";

// Task B6: free-create rejected with errFreePoolFull offers a "Join the
// waitlist" CTA instead of a dead error. Mirrors create-form.test.tsx's
// harness — createServerAction (and the B3 waitlist actions) are vi.fn
// mocks so the tests can drive a REAL render→submit→FormData flow (React
// 19's form-action machinery), never a hand-built FormData (project lesson:
// a hand-built FormData hid a disabled-input drop that a real submit would
// have caught).
const createServerAction = vi.hoisted(() => vi.fn(async (_prev: unknown, _form: FormData) => ""));
const joinFreeWaitlistAction = vi.hoisted(() => vi.fn(async (_region: string) => ({}) as { error?: string }));
const waitlistStatusAction = vi.hoisted(() =>
  vi.fn(async () => ({ onList: false, position: 0, region: "na" }))
);
vi.mock("@/app/actions", () => ({
  createServerAction,
  joinFreeWaitlistAction,
  waitlistStatusAction,
  searchModpacksAction: async () => ({ hits: [] }),
  getModpackVersionsAction: async () => ({ versions: [] }),
}));

const cap = { coresUsable: 4, coresUsed: 0, ramUsableMb: 16384, ramUsedMb: 0, activeServers: 0, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };
const regionNA: Region = { region: "na", label: "North America", available: true, capacity: cap, freeAvailable: true };
const regionEU: Region = { region: "eu", label: "Europe", available: true, capacity: cap, freeAvailable: true };

// Exact friendly copy createServerAction returns for the two branches under
// test (web/app/actions.ts) — errFreePoolFull's copy deliberately keeps the
// "free pool is full" fragment (matched by CreateServerForm); the region
// copy is a different rejection (not a waitlist case) and must NOT match it.
const POOL_FULL_MSG = "The free pool is full right now. Join the waitlist and we'll email you when a slot opens.";
const REGION_UNAVAILABLE_MSG = "Free isn't available in this region yet. Pick another region.";

async function submitFreeCreate() {
  fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "survival" } });
  // The Free plan card — its blurb ("{n} h/mo, then it sleeps until the 1st…")
  // is the stable, unique bit of its accessible name.
  fireEvent.click(screen.getByRole("button", { name: /h\/mo/i }));
  fireEvent.click(screen.getByRole("button", { name: /create server/i }));
  await waitFor(() => expect(createServerAction).toHaveBeenCalled());
}

describe("CreateServerForm — free-pool-full waitlist CTA (Task B6)", () => {
  beforeEach(() => {
    // resetAllMocks (not mockClear) — mockClear only wipes call history, it
    // does NOT drain queued .mockResolvedValueOnce() values, so a value left
    // unconsumed by one test (e.g. because the component under test unmounted
    // before consuming it) leaks into the next test's first call. reset also
    // wipes the default implementation set below, so it's re-established
    // every test.
    createServerAction.mockReset();
    joinFreeWaitlistAction.mockReset();
    waitlistStatusAction.mockReset();
    waitlistStatusAction.mockResolvedValue({ onList: false, position: 0, region: "na" });
  });

  it("errFreePoolFull → renders a 'Join the waitlist' button, not just error text", async () => {
    createServerAction.mockResolvedValueOnce(POOL_FULL_MSG);
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    await submitFreeCreate();
    expect(await screen.findByRole("button", { name: /join the waitlist/i })).toBeTruthy();
  });

  it("errFreeRegionUnavailable → stays a plain message, no waitlist button (distinct from pool-full)", async () => {
    createServerAction.mockResolvedValueOnce(REGION_UNAVAILABLE_MSG);
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    await submitFreeCreate();
    expect(await screen.findByText(REGION_UNAVAILABLE_MSG)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /join the waitlist/i })).toBeNull();
  });

  it("clicking 'Join the waitlist' calls joinFreeWaitlistAction with the selected region, then shows the real position and region", async () => {
    createServerAction.mockResolvedValueOnce(POOL_FULL_MSG);
    joinFreeWaitlistAction.mockResolvedValueOnce({});
    // Deterministic two-call sequence for waitlistStatusAction, consumed in
    // order by the component's two call sites: (1) the pre-check useEffect
    // that fires the instant poolFull becomes true — MUST resolve
    // onList:false here, or it flips the button straight to "position N" and
    // unmounts it before the fireEvent.click below ever runs; (2) the
    // post-join re-fetch, which supplies the real position. A single
    // persistent .mockResolvedValue({onList:true,...}) here previously raced
    // both call sites against each other and could starve joinFreeWaitlistAction
    // of ever being called.
    waitlistStatusAction.mockResolvedValueOnce({ onList: false, position: 0, region: "na" });
    waitlistStatusAction.mockResolvedValueOnce({ onList: true, position: 3, region: "na" });
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    await submitFreeCreate();
    const joinBtn = await screen.findByRole("button", { name: /join the waitlist/i });
    fireEvent.click(joinBtn);
    await waitFor(() => expect(joinFreeWaitlistAction).toHaveBeenCalledWith("na"));
    // Scope the region assertion to the confirmation paragraph's own element
    // (not a plain screen.findByText(/North America/i)) — the region picker
    // above it ALSO renders a "North America" chip, so an unscoped text
    // query matches two elements.
    const confirmation = await screen.findByText(/position 3/i);
    expect(confirmation.textContent).toMatch(/north america/i);
    expect(screen.queryByRole("button", { name: /join the waitlist/i })).toBeNull();
  });

  it("account already on the waitlist → shows the position and region immediately, no join button offered", async () => {
    createServerAction.mockResolvedValueOnce(POOL_FULL_MSG);
    waitlistStatusAction.mockResolvedValue({ onList: true, position: 5, region: "na" });
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    await submitFreeCreate();
    const confirmation = await screen.findByText(/position 5/i);
    expect(confirmation.textContent).toMatch(/north america/i);
    expect(screen.queryByRole("button", { name: /join the waitlist/i })).toBeNull();
  });

  it("reselecting a different region after the pool-full error still joins & confirms against the region that was actually full", async () => {
    // Regression for the honesty gap: an account that hit NA-full, then
    // browsed the region picker over to EU before clicking Join, must still
    // join (and see a confirmation for) NA — not wherever the picker
    // currently points.
    createServerAction.mockResolvedValueOnce(POOL_FULL_MSG);
    joinFreeWaitlistAction.mockResolvedValueOnce({});
    waitlistStatusAction.mockResolvedValueOnce({ onList: false, position: 0, region: "na" });
    waitlistStatusAction.mockResolvedValueOnce({ onList: true, position: 7, region: "na" });
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA, regionEU]} grantHours={20} />);
    await submitFreeCreate();
    await screen.findByRole("button", { name: /join the waitlist/i });
    fireEvent.click(screen.getByRole("button", { name: /Europe/i }));
    const joinBtn = await screen.findByRole("button", { name: /join the waitlist/i });
    fireEvent.click(joinBtn);
    await waitFor(() => expect(joinFreeWaitlistAction).toHaveBeenCalledWith("na"));
    const confirmation = await screen.findByText(/position 7/i);
    expect(confirmation.textContent).toMatch(/north america/i);
  });

  it("shows the waitlist confirmation on mount when the account is already on the list — no create attempt needed first (FIX 1.3)", async () => {
    // Regression for FIX 1: a signup that auto-joined the waitlist redirects
    // straight to this form — the confirmation must appear on its own,
    // without the user ever hitting a pool-full create error first.
    waitlistStatusAction.mockResolvedValue({ onList: true, position: 2, region: "eu" });
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionEU]} grantHours={20} />);
    const confirmation = await screen.findByText(/position 2/i);
    expect(confirmation.textContent).toMatch(/europe/i);
    expect(createServerAction).not.toHaveBeenCalled();
  });

  it("does NOT show a waitlist confirmation on mount when the account is not on the list", async () => {
    waitlistStatusAction.mockResolvedValue({ onList: false, position: 0, region: "eu" });
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionEU]} grantHours={20} />);
    await waitFor(() => expect(waitlistStatusAction).toHaveBeenCalled());
    expect(screen.queryByText(/you're on the waitlist/i)).toBeNull();
  });

  it("joinFreeWaitlistAction failure surfaces its error without crashing", async () => {
    createServerAction.mockResolvedValueOnce(POOL_FULL_MSG);
    joinFreeWaitlistAction.mockResolvedValueOnce({ error: "Could not join the waitlist" });
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} grantHours={20} />);
    await submitFreeCreate();
    const joinBtn = await screen.findByRole("button", { name: /join the waitlist/i });
    fireEvent.click(joinBtn);
    expect(await screen.findByText("Could not join the waitlist")).toBeTruthy();
  });
});
