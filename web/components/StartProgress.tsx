"use client";
import { useEffect, useState } from "react";
import { IconCheck, IconReload, IconChevronRight } from "@/components/icons";
import { isChimeMuted, setChimeMuted, unlockChime } from "@/lib/readyChime";

const STEPS = [
  { key: "starting", label: "Starting" },
  { key: "loading_mods", label: "Mods" },
  { key: "generating_world", label: "World" },
  { key: "ready", label: "Ready" },
];

function idx(phase: string) {
  const i = STEPS.findIndex((s) => s.key === phase);
  return i < 0 ? 0 : i;
}

function phaseLabel(phase: string, percent: number) {
  if (phase === "loading_mods") return "Loading plugins / mods…";
  if (phase === "generating_world") return `Generating world… ${Math.round(percent)}%`;
  if (phase === "ready") return "Ready. Connecting metrics agent…";
  return "Booting the JVM…"; // starting / unknown
}

// Boot stepper shown inside the status dashboard while a server is starting.
// All values are real: phase + percent come from the control-plane, elapsed from
// the wrapper's start timestamp. The numeric progress bar is shown ONLY during
// world generation — the one phase with a real percent — so we never imply
// measured progress we don't have (honesty invariant). No fabricated ETA either.
export function StartProgress({ phase, percent, startedAt }: { phase: string; percent: number; startedAt: number }) {
  // Tick once a second so the elapsed counter advances between server refreshes.
  const [, force] = useState(0);
  useEffect(() => {
    const t = setInterval(() => force((n) => n + 1), 1000);
    return () => clearInterval(t);
  }, []);

  // Mute for the ready chime (ReadyChime). Read after mount: localStorage is
  // not there during SSR.
  const [muted, setMuted] = useState(false);
  useEffect(() => setMuted(isChimeMuted()), []);
  const toggleSound = () => {
    const next = !muted;
    setChimeMuted(next);
    setMuted(next);
    if (!next) unlockChime();
  };

  const cur = idx(phase);
  const elapsed = Math.max(0, Math.round((Date.now() - startedAt) / 1000));

  return (
    <div className="boot">
      <ol className="boot-steps">
        {STEPS.map((s, i) => (
          <li key={s.key} className={"boot-step" + (i < cur ? " done" : i === cur ? " cur" : "")}>
            <span className="bs-dot">
              {i < cur ? <IconCheck size={15} /> : i === cur ? <IconReload size={15} /> : <IconChevronRight size={14} />}
            </span>
            <span className="bs-label">{s.label}</span>
          </li>
        ))}
      </ol>
      {phase === "generating_world" && (
        <div className="boot-bar" role="progressbar" aria-valuenow={percent} aria-valuemin={0} aria-valuemax={100}>
          <i style={{ width: `${percent}%` }} />
        </div>
      )}
      <div className="boot-foot">
        <span className="bf-phase">{phaseLabel(phase, percent)}</span>
        <span className="bf-elapsed">elapsed {elapsed}s</span>
        <button type="button" className={"bf-sound" + (muted ? "" : " on")} onClick={toggleSound}
          title={muted ? "Play a sound when the server is ready" : "Don't play a sound when the server is ready"}>
          {muted ? "Sound off" : "Sound on"}
        </button>
      </div>
    </div>
  );
}
