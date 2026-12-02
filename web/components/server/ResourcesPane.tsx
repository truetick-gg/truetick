"use client";

// Resources card: self-service RAM resize (spec 2026-07-13, ADR-0045).
// Honesty: every number shown comes from GetResizeQuote (config-backed) —
// no client-side price constants.
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { getResizeQuoteAction, resizeServerAction } from "@/app/actions";
import type { ResizeQuote } from "@/lib/api";
import { ramOptions } from "@/lib/createServer";
import { discountPercentLabel } from "@/lib/pricing";
import { Button, useConfirm } from "@/components/ui";

function usd(micros: number, dp = 2): string {
  return `$${(micros / 1e6).toFixed(dp)}`;
}

// The tier's own number (config cpuTiers), never rounded: toFixed(1) printed a
// 0.25-core tier as 0.3. A whole number keeps one decimal, as before (1.0).
function cores(n: number): string {
  const exact = String(Number(n.toFixed(3)));
  return exact.includes(".") ? exact : n.toFixed(1);
}

// state is the server's state as the page last saw it. It decides the restart
// line: ResizeServerRam restarts a running server, refuses a starting or
// stopping one, and hands any other state the new size on its next start
// (internal/api/resize.go). The page's state lags the server by up to one
// refresh, so "starting" is often a server that is already up. The warning
// therefore stays for running, starting, stopping and a missing state —
// "nothing restarts" while players get kicked is the worse lie (2026-09-23
// review of B08, M3).
const MAY_RESTART = new Set(["running", "starting", "stopping"]);

export function ResourcesPane({ id, ramMb, plan, maxRamMb, state }: { id: string; ramMb: number; plan: string; maxRamMb: number; state?: string }) {
  const router = useRouter();
  const confirm = useConfirm();
  const [target, setTarget] = useState(ramMb);
  const [quote, setQuote] = useState<ResizeQuote | null>(null);
  const [err, setErr] = useState<string | null>(null);
  // Two transitions: fetching a price is not resizing. With one, the button
  // read "Resizing…" while only the quote was loading.
  const [quoting, startQuote] = useTransition();
  const [applying, startApply] = useTransition();
  const pending = quoting || applying;
  if (plan === "free") return null;

  const opts = ramOptions(maxRamMb);
  const options = opts.includes(ramMb) ? opts : [...opts, ramMb].sort((a, b) => a - b);
  const unchanged = target === ramMb;
  const downsizeFlat = plan === "flat" && target < ramMb;
  const canApply = !pending && !unchanged && !!quote && quote.allowed && quote.fits;

  function pick(v: number) {
    setTarget(v);
    setQuote(null);
    setErr(null);
    if (v === ramMb) return;
    startQuote(async () => {
      const r = await getResizeQuoteAction(id, v);
      if (r.error) setErr(r.error);
      else setQuote(r.quote ?? null);
    });
  }

  async function apply() {
    if (!quote) return;
    const consequences = [
      !state || MAY_RESTART.has(state)
        ? "The server restarts now. Players are disconnected for about a minute."
        : "Applies on next start. Nothing restarts now.",
    ];
    if (quote.prorationMicros > 0) consequences.push(`Charged now for the rest of today: ${usd(quote.prorationMicros)}`);
    if (downsizeFlat) consequences.push("No refund for today. Tomorrow bills at the new size.");
    const ok = await confirm({
      title: "Resize server?",
      body: `${ramMb / 1024} GB → ${target / 1024} GB`,
      consequences,
      confirmLabel: "Resize",
      busyLabel: "Resizing…",
    });
    if (!ok) return;
    const expectedProrationMicros = quote.prorationMicros; // always a number when quote is loaded — the shown price
    startApply(async () => {
      const r = await resizeServerAction(id, target, expectedProrationMicros);
      if (r.error) {
        setErr(r.error);
        // Price may have changed (or something else drifted) between quote
        // and apply — re-fetch so the pane shows fresh numbers next to the
        // verbatim error rather than a stale quote.
        const q = await getResizeQuoteAction(id, target);
        setQuote(q.quote ?? null);
      } else {
        setQuote(null);
        setErr(null);
        router.refresh();
      }
    });
  }

  return (
    <div style={{ maxWidth: 540 }}>
      <div className="divlabel">RAM</div>
      <p className="mono" style={{ color: "var(--text-mute)", marginBottom: 8 }}>
        Current: {ramMb / 1024} GB
      </p>
      <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
        <select
          className="field"
          value={target}
          disabled={pending}
          onChange={(e) => pick(Number(e.target.value))}
          aria-label="RAM"
        >
          {options.map((v) => (
            <option key={v} value={v}>{v / 1024} GB</option>
          ))}
        </select>
        <Button disabled={!canApply} busy={applying} busyLabel="Resizing…" onClick={apply}>
          Resize
        </Button>
      </div>
      {quote && (
        <div className="mono" style={{ marginTop: 10, display: "grid", gap: 4 }}>
          <span>
            New price: {plan === "flat" ? `${usd(quote.dailyMicros)}/day` : `${usd(quote.hourlyMicros, 3)}/hr while running`}
            {quote.cpuCores > 0 ? ` · ${cores(quote.cpuCores)} CPU cores` : ""}
          </span>
          {quote.discountBps > 0 && (
            <span style={{ color: "var(--text-mute)" }}>
              Includes your {discountPercentLabel(quote.discountBps)}% partner discount · list {plan === "flat" ? `${usd(quote.listDailyMicros)}/day` : `${usd(quote.listHourlyMicros, 3)}/hr`}
            </span>
          )}
          {quote.prorationMicros > 0 && <span>Charged now for the rest of today: {usd(quote.prorationMicros)}</span>}
          {downsizeFlat && <span>No refund for today. Tomorrow bills at the new size.</span>}
          {!quote.allowed && quote.reason && <span className="field-hint bad">{quote.reason}</span>}
          {quote.allowed && !quote.fits && (
            <span className="field-hint bad">This node can&apos;t fit that size right now. Try a smaller size or contact support.</span>
          )}
        </div>
      )}
      {err && <p className="field-hint bad" style={{ marginTop: 10 }}>{err}</p>}
      {pending && <p className="mono" style={{ color: "var(--text-mute)", marginTop: 8 }}>Working…</p>}
    </div>
  );
}
