import { render, screen, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { AuditLog } from "@/components/server/AuditLog";
import type { AuditEntry } from "@/lib/api";

const ENTRY_POWER: AuditEntry = {
  accountId: "acc1", userId: "u1", action: "power.start", detail: "", createdAt: "2026-06-25T10:00:00Z",
};
const ENTRY_WORLD: AuditEntry = {
  accountId: "acc1", userId: "", action: "world.set_active", detail: "world_nether", createdAt: "2026-06-25T11:00:00Z",
};
const ENTRY_SETTINGS: AuditEntry = {
  accountId: "acc1", userId: "u1", action: "settings.update_motd", detail: "Hello World", createdAt: "2026-06-25T12:00:00Z",
};
const ENTRY_FILE: AuditEntry = {
  accountId: "acc1", userId: "u1", action: "file.delete", detail: "world/region/r.0.0.mca", createdAt: "2026-06-25T13:00:00Z",
};
const ENTRY_MODS: AuditEntry = {
  accountId: "acc1", userId: "u1", action: "mods.remove", detail: "upload plugins/Foo.jar", createdAt: "2026-06-25T14:00:00Z",
};
const ENTRY_NETWORK: AuditEntry = {
  accountId: "acc1", userId: "", action: "network.detach_on_move", detail: "moved to na-2", createdAt: "2026-06-25T15:00:00Z",
};

vi.mock("@/app/actions", () => ({
  listServerAuditAction: vi.fn(async () => ({ entries: [ENTRY_POWER, ENTRY_WORLD, ENTRY_SETTINGS] })),
}));

import * as actions from "@/app/actions";

beforeEach(() => {
  vi.clearAllMocks();
  (actions.listServerAuditAction as ReturnType<typeof vi.fn>).mockResolvedValue({
    entries: [ENTRY_POWER, ENTRY_WORLD, ENTRY_SETTINGS],
  });
});

describe("AuditLog", () => {
  it("renders audit entries showing action and detail", async () => {
    await act(async () => {
      render(<AuditLog id="srv1" />);
    });

    expect(screen.getByText("power.start")).toBeTruthy();
    expect(screen.getByText("world.set_active")).toBeTruthy();
    expect(screen.getByText("settings.update_motd")).toBeTruthy();
    // Detail column
    expect(screen.getByText("world_nether")).toBeTruthy();
    expect(screen.getByText("Hello World")).toBeTruthy();
  });

  it("category filter 'world' shows only world.* entries", async () => {
    await act(async () => {
      render(<AuditLog id="srv1" />);
    });

    // All entries visible before filter
    expect(screen.getByText("power.start")).toBeTruthy();
    expect(screen.getByText("world.set_active")).toBeTruthy();

    // Select "world" in the category filter
    const select = screen.getByRole("combobox");
    await act(async () => {
      fireEvent.change(select, { target: { value: "world" } });
    });

    // Only world.* entries remain
    expect(screen.queryByText("power.start")).toBeNull();
    expect(screen.getByText("world.set_active")).toBeTruthy();
    expect(screen.queryByText("settings.update_motd")).toBeNull();
  });

  it("category filter 'file' shows only file.* entries", async () => {
    (actions.listServerAuditAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      entries: [ENTRY_POWER, ENTRY_FILE],
    });

    await act(async () => {
      render(<AuditLog id="srv1" />);
    });

    // Both entries visible before filter
    expect(screen.getByText("power.start")).toBeTruthy();
    expect(screen.getByText("file.delete")).toBeTruthy();

    // Select "Files" in the category filter
    const select = screen.getByRole("combobox");
    await act(async () => {
      fireEvent.change(select, { target: { value: "file" } });
    });

    // Only file.* entries remain
    expect(screen.queryByText("power.start")).toBeNull();
    expect(screen.getByText("file.delete")).toBeTruthy();
  });

  // Removing an uploaded mod deletes the jar off the data volume for good. The
  // category list is hardcoded, so without its own row a mods.* entry is only
  // reachable under "All categories" — invisible to anyone filtering the
  // timeline for what removed a plugin.
  it("category filter 'mods' shows only mods.* entries", async () => {
    (actions.listServerAuditAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      entries: [ENTRY_POWER, ENTRY_MODS],
    });

    await act(async () => {
      render(<AuditLog id="srv1" />);
    });

    expect(screen.getByText("power.start")).toBeTruthy();
    expect(screen.getByText("mods.remove")).toBeTruthy();

    const select = screen.getByRole("combobox");
    await act(async () => {
      fireEvent.change(select, { target: { value: "mods" } });
    });

    expect(screen.queryByText("power.start")).toBeNull();
    expect(screen.getByText("mods.remove")).toBeTruthy();
  });

  // network.detach_on_move (fleet moves detaching a network member, task 14)
  // used to have no row of its own — like mods.* before it, it was only
  // reachable under "All categories" with the generic fallback icon.
  it("category filter 'network' shows only network.* entries", async () => {
    (actions.listServerAuditAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      entries: [ENTRY_POWER, ENTRY_NETWORK],
    });

    await act(async () => {
      render(<AuditLog id="srv1" />);
    });

    expect(screen.getByText("power.start")).toBeTruthy();
    expect(screen.getByText("network.detach_on_move")).toBeTruthy();

    const select = screen.getByRole("combobox");
    await act(async () => {
      fireEvent.change(select, { target: { value: "network" } });
    });

    expect(screen.queryByText("power.start")).toBeNull();
    expect(screen.getByText("network.detach_on_move")).toBeTruthy();
  });

  it("shows Empty state when there are no entries", async () => {
    (actions.listServerAuditAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ entries: [] });

    await act(async () => {
      render(<AuditLog id="srv1" />);
    });

    expect(screen.getByText(/no activity/i)).toBeTruthy();
  });

  it("Refresh button re-fetches entries", async () => {
    await act(async () => {
      render(<AuditLog id="srv1" />);
    });

    expect(actions.listServerAuditAction).toHaveBeenCalledTimes(1);

    const refreshBtn = screen.getByRole("button", { name: /refresh/i });
    await act(async () => {
      fireEvent.click(refreshBtn);
    });

    expect(actions.listServerAuditAction).toHaveBeenCalledTimes(2);
  });
});
