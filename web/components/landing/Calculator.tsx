"use client";
import { useState } from "react";
import { RATE_PER_GB_HR, computeBill } from "@/lib/pricing";

export function Calculator() {
  const [ram, setRam] = useState(4);
  const [hours, setHours] = useState(5);
  const { metered, flat, savePct } = computeBill(ram, hours);
  const usd = (n: number) => "$" + n.toFixed(2);
  const max = Math.max(metered, flat);
  // Same rule as /minecraft-server-cost's scenarios: at equal cost, flat wins
  // (no per-hour accounting to think about). The flat bar is OUR flat plan —
  // lib/pricing FLAT_PER_GB_MO, the rate the pricing table sells — so it is
  // named as ours and drawn neutral, never in the error colour.
  const flatWins = metered >= flat;
  return (
    <div className="calc">
      <div className="calc-controls">
        <div className="ctrl">
          <div className="ctrl-top"><label htmlFor="calc-ram">Server memory</label><span className="val">{ram} GB</span></div>
          <input id="calc-ram" type="range" min={2} max={16} step={1} value={ram} onChange={e => setRam(+e.target.value)} />
        </div>
        <div className="ctrl">
          <div className="ctrl-top"><label htmlFor="calc-hours">Active hours per day</label><span className="val">{hours} h</span></div>
          <input id="calc-hours" type="range" min={1} max={24} step={1} value={hours} onChange={e => setHours(+e.target.value)} />
        </div>
        <p className="mono calc-note fs-xs" style={{ color: "var(--text-mute)" }}>Estimate · 1 GB active hour = ${RATE_PER_GB_HR.toFixed(3)}.</p>
      </div>
      <div className="calc-out">
        {/* The headline is the cheaper plan's bill — with flat cheaper it used to
            still headline the metered figure (live QA 2026-09-24). */}
        <div className="mono fs-sm" style={{ color: "var(--text-dim)" }}>{flatWins ? "Flat" : "Metered"} · your monthly bill</div>
        <div className="big" style={{ marginTop: 10 }}>{usd(flatWins ? flat : metered)}<span className="cur"> /mo</span></div>
        {savePct > 0 && <div className="save-badge"><span className="grass-cube" style={{ ["--s" as any]: "18px" }} /> {savePct}% saved vs flat</div>}
        <div className="calc-cmp">
          <div className="calc-bar"><div className="lab"><span>TrueTick metered</span><span>{usd(metered)}</span></div><div className="track"><div className="fill" style={{ width: `${metered / max * 100}%`, background: "var(--grass)" }} /></div></div>
          <div className="calc-bar"><div className="lab"><span>TrueTick Flat 24/7</span><span>{usd(flat)}</span></div><div className="track"><div className="fill" style={{ width: `${flat / max * 100}%`, background: "var(--text-mute)" }} /></div></div>
          {flatWins ? (
            <p className="mono" style={{ marginTop: 16, fontSize: 12.5, color: "var(--warn)" }}>
              At {hours} h/day, flat is cheaper.
            </p>
          ) : null}
          {/* Flat is carried through signup to the create form (?plan=flat);
              metered is the form's default, so it needs no parameter. */}
          <a href={flatWins ? `/signup?next=${encodeURIComponent("/dashboard/servers/new?plan=flat")}` : "/signup"} className="btn btn-primary" style={{ marginTop: flatWins ? 12 : 22, justifyContent: "center" }}>
            {flatWins ? "Start with flat" : "Start with metered"}
          </a>
        </div>
      </div>
    </div>
  );
}
