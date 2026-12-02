"use client";
import { useState, useCallback, useMemo } from "react";

// ---------------------------------------------------------------------------
// Pure helpers — TDD'd in web/test/server/useDirtyModel.test.ts
// ---------------------------------------------------------------------------

/** Returns the keys where vals differs from saved. */
export function computeDirty<T extends Record<string, unknown>>(
  saved: T,
  vals: T,
): string[] {
  return Object.keys(vals).filter((k) => vals[k] !== saved[k]);
}

/**
 * The save payload for a partial-update RPC: `{key: value}` for each of `keys`
 * whose value differs from saved — "" included, which the API reads as "clear
 * this key". A key that did not change is left out, so the server keeps what
 * it has stored rather than the value this form loaded with.
 */
export function changedValues<T extends Record<string, unknown>>(
  saved: T,
  vals: T,
  keys: readonly string[],
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const k of keys) {
    if (vals[k] !== saved[k]) out[k] = String(vals[k] ?? "");
  }
  return out;
}

/** Reverts one key in vals back to its saved value. */
export function resetKey<T extends Record<string, unknown>>(
  saved: T,
  vals: T,
  key: keyof T,
): T {
  return { ...vals, [key]: saved[key] };
}

// ---------------------------------------------------------------------------
// Hook
// ---------------------------------------------------------------------------

export interface DirtyModel<T extends Record<string, unknown>> {
  vals: T;
  saved: T;
  dirty: string[];
  set(key: keyof T, val: T[keyof T]): void;
  reset(key: keyof T): void;
  discardAll(): void;
  /**
   * Advance the saved baseline to `nextSaved` (only the keys that actually
   * persisted). Does NOT touch `vals`, so on a partial save the fields that
   * failed keep the user's unsaved edits and stay dirty; the fields that
   * succeeded become non-dirty (saved === vals). On full success this clears
   * all dirt without discarding anything.
   */
  commit(nextSaved: T): void;
}

export function useDirtyModel<T extends Record<string, unknown>>(
  initialSaved: T,
): DirtyModel<T> {
  const [saved, setSaved] = useState<T>(initialSaved);
  const [vals, setVals] = useState<T>(initialSaved);

  const dirty = useMemo(() => computeDirty(saved, vals), [saved, vals]);

  const set = useCallback((key: keyof T, val: T[keyof T]) => {
    setVals((prev) => ({ ...prev, [key]: val }));
  }, []);

  const reset = useCallback(
    (key: keyof T) => {
      setVals((prev) => resetKey(saved, prev, key));
    },
    [saved],
  );

  const discardAll = useCallback(() => {
    setVals(saved);
  }, [saved]);

  const commit = useCallback((nextSaved: T) => {
    // Only advance the saved baseline. vals is left intact so a partial save
    // never silently discards the user's unsaved edits for fields that failed.
    setSaved(nextSaved);
  }, []);

  return { vals, saved, dirty, set, reset, discardAll, commit };
}
