"use client";
import { useCallback, useEffect, useState } from "react";

export type CreateMode = "classic" | "guided";
const KEY = "tt.createMode";

// Remembered per browser (a per-viewer convenience — spec 2026-09-22 §3
// decision 2). Classic until mounted, so SSR and first paint always match;
// storage that throws (private window, blocked site data) just means "not
// remembered".
export function useCreateMode(): [CreateMode, (m: CreateMode) => void] {
  const [mode, setMode] = useState<CreateMode>("classic");
  useEffect(() => {
    try { if (localStorage.getItem(KEY) === "guided") setMode("guided"); } catch { /* не помним */ }
  }, []);
  const set = useCallback((m: CreateMode) => {
    setMode(m);
    try { localStorage.setItem(KEY, m); } catch { /* не помним */ }
  }, []);
  return [mode, set];
}

export function ModeSwitch({ mode, onChange }: { mode: CreateMode; onChange: (m: CreateMode) => void }) {
  return (
    <div className="mode-switch" role="radiogroup" aria-label="Create mode">
      {(["guided", "classic"] as const).map(m => (
        <button key={m} type="button" role="radio" aria-checked={mode === m} className={`mode-switch-opt${mode === m ? " on" : ""}`} onClick={() => onChange(m)}>
          {m === "guided" ? "Guided" : "Classic"}
        </button>
      ))}
    </div>
  );
}
