"use client";
import { useEffect, useState } from "react";
import type { SortDir } from "./adminTableSort";

export type AdminTablePrefs<F extends string> = { sortKey: string; sortDir: SortDir; filter: F };

export function useAdminTablePrefs<F extends string>(storageKey: string, defaults: AdminTablePrefs<F>) {
  const [prefs, setPrefs] = useState<AdminTablePrefs<F>>(() => readPrefs(storageKey, defaults));

  useEffect(() => {
    writePrefs(storageKey, prefs);
  }, [storageKey, prefs]);

  function setSort(key: string) {
    setPrefs((p) =>
      p.sortKey === key ? { ...p, sortDir: p.sortDir === "asc" ? "desc" : "asc" } : { ...p, sortKey: key, sortDir: "asc" },
    );
  }
  function setFilter(filter: F) {
    setPrefs((p) => ({ ...p, filter }));
  }

  return { sortKey: prefs.sortKey, sortDir: prefs.sortDir, filter: prefs.filter, setSort, setFilter };
}

function readPrefs<F extends string>(storageKey: string, defaults: AdminTablePrefs<F>): AdminTablePrefs<F> {
  if (typeof window === "undefined") return defaults;
  try {
    const raw = window.localStorage.getItem(storageKey);
    if (!raw) return defaults;
    const parsed = JSON.parse(raw);
    if (
      typeof parsed !== "object" ||
      parsed === null ||
      typeof parsed.sortKey !== "string" ||
      (parsed.sortDir !== "asc" && parsed.sortDir !== "desc") ||
      typeof parsed.filter !== "string"
    ) {
      return defaults;
    }
    return { sortKey: parsed.sortKey, sortDir: parsed.sortDir, filter: parsed.filter as F };
  } catch {
    return defaults;
  }
}

function writePrefs<F extends string>(storageKey: string, prefs: AdminTablePrefs<F>) {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(storageKey, JSON.stringify(prefs));
  } catch {
    // private browsing / disabled storage / quota — persistence is a nicety, never fatal
  }
}
