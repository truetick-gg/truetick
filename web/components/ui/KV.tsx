"use client";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { IconButton } from "./IconButton";
import { IconCopy, IconCheck } from "@/components/icons";

export function KV({ children }: { children: ReactNode }) {
  return <div className="kv">{children}</div>;
}

export function KVRow({
  k,
  v,
  copy,
  copyValue,
}: {
  k: string;
  v: string;
  copy?: boolean;
  /** When set, this value is copied instead of `v` (useful for truncated display values). */
  copyValue?: string;
}) {
  const [copied, setCopied] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => () => { if (timer.current) clearTimeout(timer.current); }, []);

  async function doCopy() {
    try { await navigator.clipboard.writeText(copyValue ?? v); } catch { return; }
    setCopied(true);
    if (timer.current) clearTimeout(timer.current);
    timer.current = setTimeout(() => setCopied(false), 1500);
  }

  return (
    <div className="kv-row">
      <span className="k">{k}</span>
      <span className="v">{v}</span>
      {copy && (
        <IconButton
          className="copy"
          label={`Copy ${k}`}
          icon={copied ? <IconCheck size={16} /> : <IconCopy size={16} />}
          onClick={doCopy}
        />
      )}
    </div>
  );
}
