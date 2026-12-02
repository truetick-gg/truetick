import { describe, it, expect } from "vitest";
import { renderHook, act } from "@testing-library/react";
import { changedValues, computeDirty, resetKey, useDirtyModel } from "@/components/server/useDirtyModel";

describe("dirty model", () => {
  const saved = { motd: "hi", "online-mode": "true", hardcore: "false" };

  it("computeDirty lists changed keys only", () => {
    expect(computeDirty(saved, { ...saved, motd: "yo" })).toEqual(["motd"]);
    expect(computeDirty(saved, saved)).toEqual([]);
  });

  it("computeDirty returns empty array when nothing changed", () => {
    expect(computeDirty(saved, { ...saved })).toEqual([]);
  });

  it("computeDirty lists multiple changed keys", () => {
    const result = computeDirty(saved, {
      ...saved,
      motd: "yo",
      hardcore: "true",
    });
    expect(result).toContain("motd");
    expect(result).toContain("hardcore");
    expect(result).not.toContain("online-mode");
  });

  it("resetKey reverts one key to saved", () => {
    const vals = { ...saved, hardcore: "true" };
    expect(resetKey(saved, vals, "hardcore").hardcore).toBe("false");
  });

  it("resetKey does not mutate other keys", () => {
    const vals = { ...saved, motd: "changed", hardcore: "true" };
    const result = resetKey(saved, vals, "hardcore");
    expect(result.motd).toBe("changed");
    expect(result["online-mode"]).toBe("true");
    expect(result.hardcore).toBe("false");
  });

  it("resetKey returns new object (immutable)", () => {
    const vals = { ...saved, hardcore: "true" };
    const result = resetKey(saved, vals, "hardcore");
    expect(result).not.toBe(vals);
  });
});

// The Settings save payload: SetServerProperties merges what it is sent into the
// stored map, so the form must send what the owner changed and nothing else — a
// key sent from the page-load snapshot overwrites what the Players or Worlds tab
// stored since (review 2026-09-22, srv-01 / comm-11).
describe("changedValues", () => {
  const saved = { difficulty: "easy", "white-list": "false", pvp: "false", motd: "hi" };
  const keys = ["difficulty", "white-list", "pvp"];

  it("carries only the listed keys whose value changed", () => {
    expect(changedValues(saved, { ...saved, difficulty: "hard" }, keys)).toEqual({ difficulty: "hard" });
  });

  it("carries a field set back to default as an empty string, so the key is cleared", () => {
    expect(changedValues(saved, { ...saved, pvp: "" }, keys)).toEqual({ pvp: "" });
  });

  it("leaves out changed keys that are not in the list", () => {
    expect(changedValues(saved, { ...saved, motd: "yo" }, keys)).toEqual({});
  });
});

describe("useDirtyModel hook", () => {
  const seed = { motd: "hi", "online-mode": "true" };

  it("set marks a key dirty; full commit clears dirt without discarding values", () => {
    const { result } = renderHook(() => useDirtyModel(seed));
    act(() => result.current.set("motd", "yo"));
    expect(result.current.dirty).toEqual(["motd"]);
    // full success: advance saved to current vals
    act(() => result.current.commit({ ...result.current.vals }));
    expect(result.current.dirty).toEqual([]);
    expect(result.current.vals.motd).toBe("yo");
  });

  it("partial commit keeps unsaved edits for the field that did NOT persist", () => {
    const { result } = renderHook(() => useDirtyModel(seed));
    // user edits two fields
    act(() => {
      result.current.set("motd", "yo");
      result.current.set("online-mode", "false");
    });
    expect(result.current.dirty.sort()).toEqual(["motd", "online-mode"]);
    // only motd persisted (online-mode action failed) → advance saved for motd only
    act(() => result.current.commit({ ...result.current.saved, motd: "yo" }));
    // motd is now clean, but the failed field keeps the user's edit and stays dirty
    expect(result.current.dirty).toEqual(["online-mode"]);
    expect(result.current.vals["online-mode"]).toBe("false");
  });
});
