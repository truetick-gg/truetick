import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

// Task 8 (network-config-ownership): the arc now renders every network
// member's server.properties online-mode itself, and it renders it as `false`
// in BOTH auth modes — that value is the condition for modern forwarding (the
// proxy does the authenticating), not one half of the premium/offline toggle.
// The matching rule PaperMC actually imposes binds velocity.toml's online-mode
// to each backend's proxies.velocity.online-mode in paper-global.yml;
// server.properties is not part of it (design spec §5 table).
//
// (Final review, Minor 8: this comment used to say a member's
// server.properties online-mode "must equal Network.authMode" — wrong, and
// wrong in the direction that makes an offline network look like it should
// carry online-mode=true on its backends.)
//
// The per-server toggle that used to let an owner set it by hand is the
// footgun the spec calls out — "two handles on one property is a class the
// previous arc fixed six times" — so a network member's toggle must be
// visibly locked, not just silently overwritten on save.
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  setServerMotdAction: vi.fn(async () => ({})),
  setServerPropertiesAction: vi.fn(async () => ({})),
  setServerAlertWebhookAction: vi.fn(async () => ({})),
  restartServerAction: vi.fn(async () => ({})),
  setPublicStatusAction: vi.fn(async () => ({})),
  setWakeOnJoinAction: vi.fn(async () => ({})),
  enableSftpAction: vi.fn(async () => ({})),
  rotateSftpPasswordAction: vi.fn(async () => ({})),
  disableSftpAction: vi.fn(async () => ({})),
  // ChangeRegionCard's own action — mocked here too since ServerSettings now
  // renders it directly (Region tab) rather than the page body.
  changeServerRegionAction: vi.fn(async () => ({})),
  // RenameServerCard's own actions (ADR-0083) — same reason as above: the
  // Server name tab renders the real card, so its actions need a mock.
  renameServerAction: vi.fn(async () => ({})),
  checkServerNameAction: vi.fn(async () => ({ available: true, reason: "" })),
  // ResourcesPane's own actions — the Resources tab renders the real pane.
  getResizeQuoteAction: vi.fn(async () => ({
    quote: {
      ramMb: 8192, cpuCores: 1, hourlyMicros: 96000, dailyMicros: 800000,
      prorationMicros: 0, fits: true, allowed: true,
      listHourlyMicros: 96000, listDailyMicros: 800000, listProrationMicros: 0, discountBps: 0,
    },
  })),
  resizeServerAction: vi.fn(async () => ({})),
}));

import { ServerSettings, type ServerSettingsProps } from "@/components/server/ServerSettings";
import { ConfirmProvider } from "@/components/ui";
import * as actions from "@/app/actions";

// GeneralPane now always renders ServerListCard, which fetches
// server-icon.png's status on mount. Every test in this file renders
// ServerSettings (directly or via a pane switch), so stub fetch globally —
// otherwise that mount-time fetch hits the real (unmocked) network with a
// relative URL and its eventual rejection updates state outside act().
beforeEach(() => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response("not found", { status: 404 })));
});
afterEach(() => {
  vi.unstubAllGlobals();
});

const baseProps: ServerSettingsProps = {
  id: "s1",
  hostname: "b1.example",
  running: false,
  state: "hibernated",
  motd: "",
  properties: {},
  idleTimeoutMinutes: 0,
  alertWebhookUrl: "",
  type: "PAPER",
  version: "1.21.1",
  versions: [],
  blocked: false,
  modpackManaged: false,
  publicSlug: "",
  publicStatusEnabled: false,
  publicShowAddress: false,
  publicBaseUrl: "https://truetick.gg",
  wakeOnJoin: true,
  plan: "flat",
  ramMb: 2048,
  maxRamMb: 16384,
  ports: [],
  sftpEnabled: false,
  domains: [],
  domainSetup: { cnameTarget: "", aRecordIp: "" },
  bedrockEnabled: false,
  bedrockPort: null,
  bedrockPendingRestart: false,
  externalBackendEnabled: false,
  externalBackendAddress: "",
  javaRuntime: "21",
  // develop's hardcore arc (ADR-0068) made this prop required: the active
  // world's REAL flag, null when the page's worlds fetch failed. null here
  // keeps these online-mode cases free of the hardcore hint they don't test;
  // the combined case below sets it explicitly.
  worldHardcore: null,
  // Region control (ADR-0079) — empty by default, same fail-soft shape
  // page.tsx hands a non-owner or a failed ListServerMoveRegions read. The
  // Region tab visibility suite below overrides these explicitly; every other
  // test in this file is unaffected because an empty list hides the tab.
  currentRegion: "",
  regions: [],
  moveSizeMb: 0,
  // Rename (ADR-0083) — canRename false by default, same idiom as Region's
  // fail-soft empty list above: the Rename tab visibility suite below
  // overrides it explicitly, every other test in this file is unaffected.
  canRename: false,
  renaming: false,
  nextRenameAt: "",
  previousNames: [],
  renameHoldUntil: "",
  renameNextIfNow: "",
  cooldownApplies: true,
};

function openProperties() {
  fireEvent.click(screen.getByRole("button", { name: /^properties$/i }));
}

describe("ServerSettings — online-mode ownership (task 8)", () => {
  it("a normal (non-network) server keeps the online-mode toggle editable", () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} /></ConfirmProvider>);
    openProperties();
    const field = screen.getByLabelText(/online mode/i) as HTMLSelectElement;
    expect(field.disabled).toBe(false);
    expect(screen.queryByText(/managed by the network/i)).toBeNull();
  });

  it("disables the per-server online-mode toggle for a network member, with the reason", () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} networkId="net-1" /></ConfirmProvider>);
    openProperties();
    const field = screen.getByLabelText(/online mode/i) as HTMLSelectElement;
    expect(field.disabled).toBe(true);
    expect(screen.getByText(/managed by the network/i)).toBeTruthy();
  });

  it("does not direct a network member to a Settings → Network tab that doesn't exist for backends", () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} networkId="net-1" /></ConfirmProvider>);
    openProperties();
    // A backend in a network does not have the Network tab (only proxies do).
    // The hint must not send the user to an inaccessible UI path.
    expect(screen.queryByText(/Settings → Network/i)).toBeNull();
  });

  it("does not flag a network-managed online-mode=false as DANGER — it's the required safe value, not a footgun", () => {
    render(
      <ConfirmProvider>
        <ServerSettings {...baseProps} networkId="net-1" properties={{ "online-mode": "false" }} />
      </ConfirmProvider>,
    );
    openProperties();
    // DANGER_WHEN flags online-mode=false with a "DANGER" pill next to the label.
    expect(screen.queryByText(/^DANGER$/)).toBeNull();
  });

  // Final review, Minor 9: the assertion above passes just as happily if the
  // DANGER pill is deleted from PropRow altogether, or if DANGER_WHEN loses its
  // online-mode entry — it would then be measuring nothing. This is its
  // positive control: the same value on a server that ISN'T in a network still
  // gets flagged, because there it IS a choice the owner made.
  it("still flags online-mode=false as DANGER on a server that is not in a network", () => {
    render(
      <ConfirmProvider>
        <ServerSettings {...baseProps} properties={{ "online-mode": "false" }} />
      </ConfirmProvider>,
    );
    openProperties();
    expect(screen.getByText(/^DANGER$/)).toBeTruthy();
  });

  // Rebase onto develop: this branch's network ownership and develop's
  // hardcore arc (ADR-0068) both land in PropertiesPane, and both decide what
  // a Properties row looks like. They own DIFFERENT fields, and a merge that
  // quietly widened either one would be invisible in the passing tests above:
  // suppressing DANGER for the whole ROW rather than for online-mode alone
  // would hide a genuinely hardcore world, and dropping `worldHardcore` from
  // the network path would take the world's real flag off a member's page.
  // This pins both halves on the one server that has both properties.
  it("keeps hardcore's DANGER flag and world hint on a network member, while online-mode loses its flag", () => {
    render(
      <ConfirmProvider>
        <ServerSettings
          {...baseProps}
          networkId="net-1"
          worldHardcore
          properties={{ hardcore: "true", "online-mode": "false" }}
        />
      </ConfirmProvider>,
    );
    openProperties();

    // Exactly one DANGER pill on the page, and it belongs to Hardcore —
    // online-mode's is gone because the network renders that value itself.
    const flags = screen.getAllByText(/^DANGER$/);
    expect(flags).toHaveLength(1);
    expect(flags[0].parentElement?.textContent).toMatch(/Hardcore/);

    // develop's half: the hint still reports the world's REAL flag.
    expect(screen.getByText(/This world is hardcore\./)).toBeTruthy();

    // This branch's half: only online-mode is locked, hardcore stays editable.
    expect((screen.getByLabelText(/online mode/i) as HTMLSelectElement).disabled).toBe(true);
    expect((screen.getByLabelText(/^hardcore$/i) as HTMLSelectElement).disabled).toBe(false);
  });
});

// Custom domains (2026-09-08-custom-domains): a network member (ADR-0050)
// routes by port, not hostname, so a custom domain could never reach it — the
// whole section is hidden, same idiom as the Bedrock tab, not shown-with-a-
// reason like External backend.
describe("ServerSettings — Custom domains tab visibility", () => {
  it("shows the Custom domains tab for a normal server and hides it for a network member", async () => {
    const { unmount } = render(<ConfirmProvider><ServerSettings {...baseProps} /></ConfirmProvider>);
    expect(screen.getByRole("button", { name: /custom domains/i })).toBeTruthy();
    unmount();

    render(<ConfirmProvider><ServerSettings {...baseProps} networkId="net-1" /></ConfirmProvider>);
    // ServerListCard's own mount-time icon-status fetch (unrelated to this
    // assertion) is still in flight here; await it so its state update lands
    // inside act() instead of racing this test's teardown.
    await waitFor(() => expect(screen.queryByRole("button", { name: /custom domains/i })).toBeNull());
  });
});

// Region control (ADR-0079): the owner rejected ChangeRegionCard living in the
// page body above the metrics strip on a running server — two permanently
// disabled buttons occupying the most valuable space on the page for the
// normal (running) case. It now lives in its own Settings tab instead of
// inside Resources, deliberately: Resources is hidden for free-plan servers
// (SET_TABS above), while a region change stays available on every plan —
// folding it into Resources would hide the feature from exactly the owners
// with the fewest other options.
//
// page.tsx's fetch is already owner-gated and fails soft to regions: [] for
// both a non-owner and a failed read, so regions.length alone is the single
// condition that has to hide the tab for either case — same idiom as the
// Custom domains suite right above.
describe("ServerSettings — Region tab visibility", () => {
  const regions = [
    { region: "na", label: "North America", eligible: false, reason: "this server is already in NA" },
    { region: "eu", label: "Europe", eligible: true, reason: "" },
  ];

  it("shows the Region tab and renders the card when there are regions to move to", () => {
    render(
      <ConfirmProvider>
        <ServerSettings {...baseProps} currentRegion="na" regions={regions} moveSizeMb={512} />
      </ConfirmProvider>,
    );
    const tab = screen.getByRole("button", { name: /^region$/i });
    fireEvent.click(tab);
    expect(screen.getByTestId("change-region")).toBeInTheDocument();
    // The card's own region buttons render inside the pane, confirming real
    // data (not just an empty shell) made it across the prop boundary.
    expect(screen.getByRole("button", { name: "Europe" })).toBeInTheDocument();
  });

  it("hides the Region tab entirely when the list is empty", async () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} /></ConfirmProvider>);
    // Same as above: let ServerListCard's mount-time fetch settle inside act().
    await waitFor(() => expect(screen.queryByRole("button", { name: /^region$/i })).toBeNull());
  });
});

// Rename (ADR-0083, task 19, fix round B): the tab is gated on
// canRename — page.tsx wires this from server.renameAvailable, the exact
// role+flag gate RenameServer itself enforces — NEVER from isOwner alone.
// With the owner flag off, an owner must not see a control that only
// answers "isn't available yet" (the defect this suite guards against).
describe("ServerSettings — Server name tab visibility", () => {
  it("shows the Server name tab and renders the card when canRename is true", () => {
    render(
      <ConfirmProvider>
        <ServerSettings {...baseProps} canRename hostname="maple.truetick.gg" />
      </ConfirmProvider>,
    );
    const tab = screen.getByRole("button", { name: /^server name$/i });
    fireEvent.click(tab);
    expect(screen.getByTestId("rename-server")).toBeInTheDocument();
  });

  it("hides the Server name tab entirely when canRename is false (renameAvailable=false)", async () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} canRename={false} /></ConfirmProvider>);
    await waitFor(() => expect(screen.queryByRole("button", { name: /^server name$/i })).toBeNull());
  });

  // fix round 1, M10: "Old addresses" is visible to every member who can see
  // the server, independent of whether THEY can rename it — it moved outside
  // the canRename-gated pane specifically so a canRename=false owner (the
  // common case: the owner flag defaults off) still sees it.
  it("M10: shows old addresses even when canRename is false", () => {
    render(
      <ConfirmProvider>
        <ServerSettings
          {...baseProps}
          canRename={false}
          hostname="quince.truetick.gg"
          previousNames={[{ name: "maple", expiresAt: "2026-10-21T08:00:00Z" }]}
        />
      </ConfirmProvider>,
    );
    expect(screen.getByTestId("old-addresses")).toBeInTheDocument();
    expect(screen.getByText(/maple\.truetick\.gg still works until Oct 21, 2026/)).toBeTruthy();
  });

  it("says nothing about old addresses when there aren't any", () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} canRename={false} previousNames={[]} /></ConfirmProvider>);
    expect(screen.queryByTestId("old-addresses")).toBeNull();
  });

  // fix round 2, N4: pins ServerSettings' own `inNetwork = !!networkId ||
  // !!networkPort` wiring into RenameServerCard — mirrors RenameServer's own
  // OR on NetworkID/NetworkPort (fix round 1, I3). A network member can have
  // only a node-local edge port and no networkId override; the card must
  // still see it as "in a network".
  it("N4: treats the server as in-network from networkPort alone, with no networkId", () => {
    render(
      <ConfirmProvider>
        <ServerSettings {...baseProps} canRename networkPort={32300} />
      </ConfirmProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: /^server name$/i }));
    expect(screen.getByText("Servers in a network can't be renamed yet.")).toBeTruthy();
  });

  it("N4: does not treat the server as in-network when neither networkId nor networkPort is set", () => {
    render(
      <ConfirmProvider>
        <ServerSettings {...baseProps} canRename />
      </ConfirmProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: /^server name$/i }));
    expect(screen.queryByText("Servers in a network can't be renamed yet.")).toBeNull();
  });
});

// Review round 1 (B22): handleRestartNow awaited restartServerAction with
// neither a transition nor a try, so a probe blip became an unhandled rejection
// and a "Restart now" that silently did nothing; the action's own { error }
// answers (at capacity, a node move) were dropped too. Every outcome that is
// not a restart now says why, next to the control. Since the power-actions
// outage fix the action ANSWERS { error: SESSION_CHECK_MESSAGE } when the probe
// gets no answer (it used to throw SessionCheckUnavailable); the component's
// catch for a thrown digest stays as a defence.
describe("ServerSettings — Restart now reports what stopped it", () => {
  beforeEach(async () => {
    const { restartServerAction } = await import("@/app/actions");
    vi.mocked(restartServerAction).mockClear(); // call counts below are per test
  });

  async function restartNow() {
    render(<ConfirmProvider><ServerSettings {...baseProps} running state="running" /></ConfirmProvider>);
    fireEvent.click(screen.getByRole("button", { name: /restart now/i }));
    fireEvent.click(await screen.findByRole("button", { name: /^restart$/i }));
  }

  it("a session check that got no answer (the action answers the session-check error): says so", async () => {
    const { restartServerAction } = await import("@/app/actions");
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    vi.mocked(restartServerAction).mockResolvedValueOnce({ error: SESSION_CHECK_MESSAGE });
    await restartNow();
    expect(await screen.findByRole("alert")).toHaveTextContent(SESSION_CHECK_MESSAGE);
  });

  it("the action's own refusal is shown, not dropped", async () => {
    const { restartServerAction } = await import("@/app/actions");
    vi.mocked(restartServerAction).mockResolvedValueOnce({ error: "At capacity — we don't oversell. Try again shortly." });
    await restartNow();
    expect(await screen.findByRole("alert")).toHaveTextContent("At capacity — we don't oversell. Try again shortly.");
  });

  // The request itself failed: the restart may or may not have gone through,
  // so the message claims neither.
  it("any other failure says the restart couldn't be confirmed", async () => {
    const { restartServerAction } = await import("@/app/actions");
    vi.mocked(restartServerAction).mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await restartNow();
    expect(await screen.findByRole("alert")).toHaveTextContent(/couldn.t confirm the restart/i);
  });

  // A definitive verdict (password changed elsewhere): the action redirects,
  // and Next rejects the call with its redirect error while it navigates to
  // /login. No "couldn't confirm" flash on the way out, nothing unhandled.
  it("a session that just ended (Next's redirect) shows no restart message", async () => {
    const { restartServerAction } = await import("@/app/actions");
    vi.mocked(restartServerAction).mockRejectedValueOnce(
      Object.assign(new Error("NEXT_REDIRECT"), { digest: "NEXT_REDIRECT;replace;/login;307;" }),
    );
    await restartNow();
    await waitFor(() => expect(restartServerAction).toHaveBeenCalledTimes(1));
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("a later restart that goes through clears the message", async () => {
    const { restartServerAction } = await import("@/app/actions");
    vi.mocked(restartServerAction).mockResolvedValueOnce({ error: "Could not restart — try again in a moment" });
    await restartNow();
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not restart — try again in a moment");
    fireEvent.click(screen.getByRole("button", { name: /restart now/i }));
    fireEvent.click(await screen.findByRole("button", { name: /^restart$/i }));
    await waitFor(() => expect(screen.queryByText("Could not restart — try again in a moment")).toBeNull());
    expect(restartServerAction).toHaveBeenCalledTimes(2);
  });
});

describe("ServerSettings — server list card placement", () => {
  it("the icon lives next to the MOTD in General, not under Version & world", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("not found", { status: 404 })));
    render(<ConfirmProvider><ServerSettings {...baseProps} /></ConfirmProvider>);
    expect(screen.getByText("Server list")).toBeTruthy();
    expect(screen.getByLabelText(/choose image/i)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /^version & world$/i }));
    expect(screen.queryByText("Server icon")).toBeNull();
    vi.unstubAllGlobals();
  });
});

// Save sends what the owner changed and nothing else (review 2026-09-22,
// srv-01 / comm-11). SetServerProperties merges the map it is sent into the
// stored one, so a key sent from the page-load snapshot would overwrite what
// another tab stored since: Players' whitelist toggle, Worlds' active world.
describe("ServerSettings — Save sends only what changed", () => {
  const setProps = actions.setServerPropertiesAction as ReturnType<typeof vi.fn>;
  beforeEach(() => setProps.mockClear());

  async function save() {
    fireEvent.click(screen.getByRole("button", { name: /save settings/i }));
    await waitFor(() => expect(setProps).toHaveBeenCalledTimes(1));
  }

  it("sends the one property that changed — not the whitelist or anything else from the page-load snapshot", async () => {
    render(
      <ConfirmProvider>
        <ServerSettings
          {...baseProps}
          properties={{ difficulty: "easy", "white-list": "false", pvp: "false" }}
          idleTimeoutMinutes={15}
        />
      </ConfirmProvider>,
    );
    openProperties();
    fireEvent.change(screen.getByLabelText(/^difficulty$/i), { target: { value: "hard" } });
    await save();
    expect(setProps).toHaveBeenCalledWith("s1", { difficulty: "hard" }, null);
  });

  it("sends an empty value for a field set back to default, so the stored key is cleared", async () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} properties={{ pvp: "false" }} /></ConfirmProvider>);
    openProperties();
    fireEvent.change(screen.getByLabelText(/^pvp$/i), { target: { value: "" } });
    await save();
    expect(setProps).toHaveBeenCalledWith("s1", { pvp: "" }, null);
  });

  it("sends the sleep timer when it is the only change, and no properties", async () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} properties={{ pvp: "false" }} idleTimeoutMinutes={15} /></ConfirmProvider>);
    openProperties();
    fireEvent.change(screen.getByLabelText(/^hibernate after n minutes empty$/i), { target: { value: "30" } });
    await save();
    expect(setProps).toHaveBeenCalledWith("s1", {}, 30);
  });
});

// ResourcesPane picks its restart line from the server's state (ResizeServerRam
// restarts only a running server), so ServerSettings has to hand the state down
// — otherwise a sleeping server's owner reads "players are disconnected".
describe("ServerSettings — the Resources tab knows the server's state", () => {
  async function openResizeDialog(state: string, running: boolean) {
    render(<ConfirmProvider><ServerSettings {...baseProps} state={state} running={running} ramMb={4096} /></ConfirmProvider>);
    fireEvent.click(screen.getByRole("button", { name: /^resources$/i }));
    fireEvent.change(screen.getByRole("combobox", { name: /^ram$/i }), { target: { value: "8192" } });
    await screen.findByText(/\$0\.80\/day/);
    // The price can paint a beat before the quote transition settles; wait for
    // the button to be clickable rather than racing it (a CI flake, 2026-09-25).
    await waitFor(() => expect(screen.getByRole("button", { name: /^resize$/i })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: /^resize$/i }));
    await screen.findByText("Resize server?");
  }

  it("while the price is being fetched the button still says Resize, not Resizing…", async () => {
    let release!: () => void;
    vi.mocked(actions.getResizeQuoteAction).mockImplementationOnce(() => new Promise((r) => {
      release = () => r({ quote: {
        ramMb: 8192, cpuCores: 1, hourlyMicros: 96000, dailyMicros: 800000,
        prorationMicros: 0, fits: true, allowed: true,
        listHourlyMicros: 96000, listDailyMicros: 800000, listProrationMicros: 0, discountBps: 0,
      } });
    }));
    render(<ConfirmProvider><ServerSettings {...baseProps} state="running" running ramMb={4096} /></ConfirmProvider>);
    fireEvent.click(screen.getByRole("button", { name: /^resources$/i }));
    fireEvent.change(screen.getByRole("combobox", { name: /^ram$/i }), { target: { value: "8192" } });
    try {
      const btn = await screen.findByRole("button", { name: /^resize$/i });
      expect(btn).toBeDisabled();
      expect(screen.queryByText("Resizing…")).toBeNull();
    } finally {
      // React 19 entangles pending async transitions: one left hanging would
      // keep the next test's pane pending too.
      release();
    }
    await waitFor(() => expect(screen.getByRole("button", { name: /^resize$/i })).toBeEnabled());
  });

  it("a sleeping server's resize dialog says nothing restarts now", async () => {
    await openResizeDialog("hibernated", false);
    expect(screen.getByText("Applies on next start. Nothing restarts now.")).toBeInTheDocument();
  });

  it("a running server's resize dialog warns about the restart", async () => {
    await openResizeDialog("running", true);
    expect(screen.getByText(/The server restarts now\. Players are disconnected/)).toBeInTheDocument();
  });
});

// Honesty sweep 2026-10-08: alerts apply on save (the webhook is re-read on
// every stats poll), so the Alerts pane must not tell the owner of a running
// server to restart for them — that sent owners to kick players for nothing.
describe("ServerSettings — Alerts apply on save", () => {
  it("shows no restart banner on Alerts and says alerts apply now after saving", async () => {
    render(<ConfirmProvider><ServerSettings {...baseProps} running state="running" /></ConfirmProvider>);
    fireEvent.click(screen.getByRole("button", { name: /^alerts$/i }));
    expect(screen.queryByText(/changes apply on the next restart/i)).toBeNull();
    expect(screen.getByText(/alerts apply as soon as you save/i)).toBeTruthy();
    fireEvent.click(screen.getByRole("switch", { name: /discord webhook alerts/i }));
    fireEvent.change(screen.getByLabelText(/discord webhook url/i), { target: { value: "https://discord.com/api/webhooks/1/x" } });
    fireEvent.click(screen.getByRole("button", { name: /^save/i }));
    await waitFor(() => expect(screen.getByText("Saved. Alerts apply now")).toBeTruthy());
    expect(actions.setServerAlertWebhookAction).toHaveBeenCalled();
  });
});
