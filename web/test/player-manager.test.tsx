import { render, screen, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { PlayerManager, PLAYERS_POLL_MS } from "@/components/server/PlayerManager";
import type { PlayerLists } from "@/lib/api";

const SEED: PlayerLists = {
  whitelist: [
    { uuid: "aaa", name: "Alice" },
    { uuid: "bbb", name: "Bob" },
  ],
  ops: [{ uuid: "ccc", name: "Charlie", level: 4, bypassesPlayerLimit: false }],
  banned: [],
  bannedIps: [],
  online: ["Dave"],
  whitelistEnforced: false,
  running: true,
  onlineCount: 1,
  onlineCountKnown: true,
};

const SEED_OFFLINE: PlayerLists = {
  ...SEED,
  online: [],
  running: false,
  onlineCount: 0,
  onlineCountKnown: false,
};

vi.mock("@/app/actions", () => ({
  getServerPlayersAction: vi.fn(async () => ({ lists: SEED })),
  setWhitelistEntryAction: vi.fn(async () => ({ lists: SEED })),
  setOpEntryAction: vi.fn(async () => ({ lists: SEED })),
  setBanEntryAction: vi.fn(async () => ({ lists: SEED })),
  setIpBanEntryAction: vi.fn(async () => ({ lists: SEED })),
  setWhitelistEnforcedAction: vi.fn(async () => ({ lists: SEED })),
  kickPlayerAction: vi.fn(async () => ({ lists: SEED })),
}));

// Import after mock so module is already replaced
import * as actions from "@/app/actions";

beforeEach(() => {
  vi.clearAllMocks();
  (actions.getServerPlayersAction as ReturnType<typeof vi.fn>).mockResolvedValue({ lists: SEED });
});

describe("PlayerManager", () => {
  it("renders whitelist names and op after load", async () => {
    await act(async () => {
      render(<PlayerManager id="srv1" running={true} />);
    });
    // Whitelist section has Alice and Bob
    const aliceEls = screen.getAllByText("Alice");
    expect(aliceEls.length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText("Bob").length).toBeGreaterThanOrEqual(1);
    // Ops section has Charlie
    expect(screen.getAllByText("Charlie").length).toBeGreaterThanOrEqual(1);
  });

  it("calls setWhitelistEntryAction(id, name, true) when adding a whitelist entry", async () => {
    const afterAdd: PlayerLists = {
      ...SEED,
      whitelist: [...SEED.whitelist, { uuid: "eee", name: "Eve" }],
    };
    (actions.setWhitelistEntryAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ lists: afterAdd });

    await act(async () => {
      render(<PlayerManager id="srv1" running={true} />);
    });

    // The whitelist add field is labelled "Player name" for the whitelist section specifically
    // There are multiple "Player name" inputs — the first belongs to Whitelist players section
    const wlInput = screen.getAllByPlaceholderText(/player name/i)[0];
    fireEvent.change(wlInput, { target: { value: "Eve" } });

    const addBtn = screen.getByRole("button", { name: /add to whitelist/i });
    await act(async () => {
      fireEvent.click(addBtn);
    });

    expect(actions.setWhitelistEntryAction).toHaveBeenCalledWith("srv1", "Eve", true);
    expect(screen.getAllByText("Eve").length).toBeGreaterThanOrEqual(1);
  });

  it("shows honest-empty online section when running=false", async () => {
    (actions.getServerPlayersAction as ReturnType<typeof vi.fn>).mockResolvedValue({ lists: SEED_OFFLINE });

    await act(async () => {
      render(<PlayerManager id="srv1" running={false} />);
    });

    expect(screen.getByText(/start the server to see who/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /kick/i })).toBeNull();
  });

  it("honesty invariant: running=false prop wins over stale lists.running=true (no kick buttons shown)", async () => {
    // Simulate stale snapshot: lists say running=true with an online player,
    // but the authoritative prop says running=false (server has since stopped).
    const staleRunning: PlayerLists = {
      ...SEED,
      running: true,
      online: ["StalePlayer"],
    };
    (actions.getServerPlayersAction as ReturnType<typeof vi.fn>).mockResolvedValue({ lists: staleRunning });

    await act(async () => {
      render(<PlayerManager id="srv1" running={false} />);
    });

    // Must show the honest-offline message, not kick buttons
    expect(screen.getByText(/start the server to see who/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /kick/i })).toBeNull();
  });

  // Regression: the online list used to load once on mount and then freeze. The
  // page's LivePoller refreshes server components every 4s, so the metrics tile
  // kept counting up while this tab still showed the page-load snapshot — two
  // different player counts on one screen (observed live: tile 63, tab "15 online").
  it("refreshes the online list on a poll tick without a remount", async () => {
    vi.useFakeTimers();
    try {
      const before: PlayerLists = { ...SEED, online: ["Dave"], onlineCount: 1, onlineCountKnown: true };
      const after: PlayerLists = { ...SEED, online: ["Dave", "Erin"], onlineCount: 2, onlineCountKnown: true };
      (actions.getServerPlayersAction as ReturnType<typeof vi.fn>)
        .mockResolvedValueOnce({ lists: before })
        .mockResolvedValue({ lists: after });

      await act(async () => {
        render(<PlayerManager id="srv1" running={true} />);
      });

      expect(screen.getByText("Dave")).toBeTruthy();
      expect(screen.queryByText("Erin")).toBeNull();
      expect(screen.getByText(/1 online/)).toBeTruthy();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(PLAYERS_POLL_MS);
      });

      expect(screen.getByText("Erin")).toBeTruthy();
      expect(screen.getByText(/2 online/)).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });

  // A sleeping server has no RCON to poll: GetServerPlayers would still re-read
  // whitelist/ops/bans off disk every tick for nothing. Honest-empty is static.
  it("does not poll while the server is not running", async () => {
    vi.useFakeTimers();
    try {
      (actions.getServerPlayersAction as ReturnType<typeof vi.fn>).mockResolvedValue({ lists: SEED_OFFLINE });

      await act(async () => {
        render(<PlayerManager id="srv1" running={false} />);
      });
      expect(actions.getServerPlayersAction).toHaveBeenCalledTimes(1);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(PLAYERS_POLL_MS * 3);
      });

      expect(actions.getServerPlayersAction).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  // Tabs keep every panel mounted (hidden via display:none) so console history and
  // unsaved edits survive a tab switch — see components/ui/Tabs.tsx. This component
  // is therefore alive on every tab, and an unguarded poll dials RCON every 5s for
  // a pane nobody is looking at. Caught on DEV: the poll ticked on the Settings tab.
  it("pauses polling while its tab panel is hidden", async () => {
    let fire!: (entries: { isIntersecting: boolean }[]) => void;
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(cb: (e: { isIntersecting: boolean }[]) => void) { fire = cb; }
        observe() {}
        disconnect() {}
      },
    );
    vi.useFakeTimers();
    try {
      await act(async () => {
        render(<PlayerManager id="srv1" running={true} />);
      });
      expect(actions.getServerPlayersAction).toHaveBeenCalledTimes(1); // initial load

      // Switched to another tab: Tabs sets hidden → panel stops intersecting.
      await act(async () => { fire([{ isIntersecting: false }]); });
      await act(async () => { await vi.advanceTimersByTimeAsync(PLAYERS_POLL_MS * 3); });
      expect(actions.getServerPlayersAction).toHaveBeenCalledTimes(1); // still only the initial load

      // Back on the Players tab → polling resumes.
      await act(async () => { fire([{ isIntersecting: true }]); });
      await act(async () => { await vi.advanceTimersByTimeAsync(PLAYERS_POLL_MS); });
      expect(actions.getServerPlayersAction).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
      vi.unstubAllGlobals();
    }
  });

  it("stops polling after unmount (no setState on a dead component)", async () => {
    vi.useFakeTimers();
    try {
      let unmount!: () => void;
      await act(async () => {
        ({ unmount } = render(<PlayerManager id="srv1" running={true} />));
      });
      expect(actions.getServerPlayersAction).toHaveBeenCalledTimes(1);

      unmount();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(PLAYERS_POLL_MS * 3);
      });

      expect(actions.getServerPlayersAction).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("calls setWhitelistEntryAction(id, name, false) when removing a whitelist entry", async () => {
    const afterRemove: PlayerLists = {
      ...SEED,
      whitelist: [{ uuid: "bbb", name: "Bob" }],
    };
    (actions.setWhitelistEntryAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ lists: afterRemove });

    await act(async () => {
      render(<PlayerManager id="srv1" running={true} />);
    });

    // There should be a "Remove Alice" aria-label button
    const removeAlice = screen.getByRole("button", { name: /remove alice/i });
    await act(async () => {
      fireEvent.click(removeAlice);
    });

    expect(actions.setWhitelistEntryAction).toHaveBeenCalledWith("srv1", "Alice", false);
    // After update only Bob remains in whitelist; Alice should not appear in any span text
    const whitelist = screen.getAllByText("Bob");
    expect(whitelist.length).toBeGreaterThanOrEqual(1);
    // No "Remove Alice" button anymore
    expect(screen.queryByRole("button", { name: /remove alice/i })).toBeNull();
  });
});

// The tab header used to read `lists.online.length`, which is not the online count:
// a server can truncate its own /list. On prod one did — 63 claimed, 14 named plus a
// literal "..." marker — and the panel showed a permanent "15 online" (14 + marker)
// next to a tile reading 63. The header must report the count the server claims, and
// say plainly when it named fewer players than that (ADR-0048).
describe("PlayerManager online count", () => {
  it("reports the server's claimed count, not the number of names it sent", async () => {
    const truncated: PlayerLists = {
      ...SEED,
      online: ["bot", "bot2", "bot3"],
      onlineCount: 63,
      onlineCountKnown: true,
    };
    (actions.getServerPlayersAction as ReturnType<typeof vi.fn>).mockResolvedValue({ lists: truncated });

    await act(async () => {
      render(<PlayerManager id="srv1" running={true} />);
    });

    expect(screen.getByText(/63 online/)).toBeTruthy();
    // "3 online" would be len(online); note /63 online/ contains "3 online", so assert
    // on the exact subtitle rather than a substring that both readings satisfy.
    expect(screen.queryByText(/^3 online$/)).toBeNull(); // never the length of the names array
    expect(screen.getByText(/named only 3/i)).toBeTruthy(); // the gap is stated, not hidden
  });

  it("says nothing about a count the server never claimed", async () => {
    // RCON answered nothing (or without a count): a zero here would be fabricated.
    const noClaim: PlayerLists = { ...SEED, online: [], onlineCount: 0, onlineCountKnown: false };
    (actions.getServerPlayersAction as ReturnType<typeof vi.fn>).mockResolvedValue({ lists: noClaim });

    await act(async () => {
      render(<PlayerManager id="srv1" running={true} />);
    });

    expect(screen.queryByText(/0 online/)).toBeNull();
    expect(screen.getByText(/player count unavailable/i)).toBeTruthy();
  });

  it("does not nag about truncation when the server named everyone it claimed", async () => {
    const full: PlayerLists = { ...SEED, online: ["Dave", "Erin"], onlineCount: 2, onlineCountKnown: true };
    (actions.getServerPlayersAction as ReturnType<typeof vi.fn>).mockResolvedValue({ lists: full });

    await act(async () => {
      render(<PlayerManager id="srv1" running={true} />);
    });

    expect(screen.getByText(/2 online/)).toBeTruthy();
    expect(screen.queryByText(/named only/i)).toBeNull();
  });
});
