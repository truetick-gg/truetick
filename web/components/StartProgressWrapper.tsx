"use client";

import { useRef } from "react";
import { StartProgress } from "./StartProgress";

export function StartProgressWrapper({
  state,
  startupPhase,
  startupPercent,
}: {
  state: string;
  startupPhase?: string;
  startupPercent?: number;
}) {
  const startedAtRef = useRef<number | null>(null);

  if (state === "starting") {
    if (startedAtRef.current === null) {
      startedAtRef.current = Date.now();
    }
  } else {
    startedAtRef.current = null;
  }

  if (state !== "starting") return null;

  return (
    <StartProgress
      phase={startupPhase ?? "starting"}
      percent={startupPercent ?? 0}
      startedAt={startedAtRef.current!}
    />
  );
}
