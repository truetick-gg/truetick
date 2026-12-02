import { describe, it, expect, beforeEach, vi } from "vitest";
import { renderHook, act } from "@testing-library/react";
import { useAdminTablePrefs } from "@/lib/useAdminTablePrefs";

const KEY = "admin.test.tablePrefs";
const defaults = { sortKey: "lastActive", sortDir: "desc" as const, filter: "all" as "all" | "running" };

beforeEach(() => window.localStorage.clear());

describe("useAdminTablePrefs", () => {
  it("starts from defaults when nothing is stored", () => {
    const { result } = renderHook(() => useAdminTablePrefs(KEY, defaults));
    expect(result.current.sortKey).toBe("lastActive");
    expect(result.current.sortDir).toBe("desc");
    expect(result.current.filter).toBe("all");
  });

  it("setSort on a new column sets it ascending; clicking the same column again flips direction", () => {
    const { result } = renderHook(() => useAdminTablePrefs(KEY, defaults));
    act(() => result.current.setSort("hostname"));
    expect(result.current.sortKey).toBe("hostname");
    expect(result.current.sortDir).toBe("asc");
    act(() => result.current.setSort("hostname"));
    expect(result.current.sortDir).toBe("desc");
    act(() => result.current.setSort("hostname"));
    expect(result.current.sortDir).toBe("asc");
  });

  it("persists sort and filter across remounts under the same storage key", () => {
    const { result, unmount } = renderHook(() => useAdminTablePrefs(KEY, defaults));
    act(() => {
      result.current.setSort("hostname");
      result.current.setFilter("running");
    });
    unmount();
    const { result: second } = renderHook(() => useAdminTablePrefs(KEY, defaults));
    expect(second.current.sortKey).toBe("hostname");
    expect(second.current.sortDir).toBe("asc");
    expect(second.current.filter).toBe("running");
  });

  it("does not leak state across different storage keys", () => {
    const { result: a } = renderHook(() => useAdminTablePrefs(KEY, defaults));
    act(() => a.current.setSort("hostname"));
    const { result: b } = renderHook(() => useAdminTablePrefs("admin.other.tablePrefs", defaults));
    expect(b.current.sortKey).toBe("lastActive");
  });

  it("falls back to defaults on corrupt JSON in storage", () => {
    window.localStorage.setItem(KEY, "{not json");
    const { result } = renderHook(() => useAdminTablePrefs(KEY, defaults));
    expect(result.current.sortKey).toBe("lastActive");
    expect(result.current.sortDir).toBe("desc");
    expect(result.current.filter).toBe("all");
  });

  it("falls back to defaults on a well-formed but wrong-shaped stored value", () => {
    window.localStorage.setItem(KEY, JSON.stringify({ sortKey: 5, sortDir: "sideways" }));
    const { result } = renderHook(() => useAdminTablePrefs(KEY, defaults));
    expect(result.current.sortKey).toBe("lastActive");
  });

  it("never throws when localStorage.setItem throws (private browsing / quota)", () => {
    const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("quota exceeded");
    });
    const { result } = renderHook(() => useAdminTablePrefs(KEY, defaults));
    expect(() => act(() => result.current.setSort("hostname"))).not.toThrow();
    expect(result.current.sortKey).toBe("hostname"); // in-memory state still updates
    spy.mockRestore();
  });
});
