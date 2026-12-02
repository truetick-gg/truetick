import type { ReactNode } from "react";
import Link from "next/link";
import { GrassCube } from "@/components/ui";
import { isProxyType } from "@/lib/minecraft";
import { FREE_REAP_AFTER_DAYS, FREE_REAP_WARN_DAYS, FREE_REAP_WARN_LEAD_DAYS } from "@/lib/free-reap";

// Honest hero for the hibernated state — five variants keyed by bake/funding/
// free-tier exhaustion (ADR-0018 pregen, ADR-0020 balance gate, free-tier
// grant). Core rules:
// - An unbaked server is ALREADY usable when funded (Start/join work — the
//   first boot just does more), so it must never read as a blocking setup step.
//   "Unbaked" (baked_at NULL) means only that no boot has succeeded yet: the
//   background pre-bake is conditional (bake.go BakeNext skips unfunded,
//   unverified and over-quota servers and waits while the node has <= 1 free
//   slot) and a world can be imported before the first boot, so the copy says
//   "not booted yet" and never that a world is being prepared.
// - No autonomous-completion promises ("finishes on its own"): the pregen worker
//   runs only on the control node (BakeNext in cmd/controlplane/main.go), so an
//   agent-region (EU) server may never be picked up — the copy stays true by
//   crediting the first boot, whoever triggers it.
// - No variant says how long a start or a wake takes, for any core. The
//   sleeping variants used to end "it boots in seconds" and the never-booted
//   one "After the first boot it wakes in seconds", with only a proxy gated
//   out: docs/ops/fleet.md's measured wakes (16.78 s, 19.5 s) are plain
//   servers that already had worlds, while a large modpack takes minutes
//   (lifecycle's 10-minute modded start window). One hero serves every core,
//   so it names the way back in, not a time (final review copy:F9).
// - freeExhausted (this month's free-plan awake-hour grant is used up) is
//   checked AFTER the bake/funding variants above (an unbaked/unfunded server
//   has more urgent context to show) but BEFORE the generic sleeping
//   fallback. Copy mirrors the already-shipped honest wording for this same
//   fact elsewhere (internal/proxy/proxy.go wake-denial message, the
//   grant-exhausted email in internal/email/freetier.go, the Discord embed in
//   internal/discordbot/render.go): no top-up promise (topping up the wallet
//   does not restore free-plan hours — only switching plan or the 1st does),
//   and the wake is join-qualified ("the next join after that"), never an
//   unconditional autonomous restart. Where it no longer mirrors them: it
//   states the free-tier reaper's 30-day rule instead of calling the world
//   safe (final review copy:F11) — the email and the Discord embed still make
//   that promise and are internal/'s to correct.
// - wakeOnJoin (per-server flag, default true) gates every join-wakes-it
//   promise in this component: when false, a join no longer wakes a sleeping
//   server (the proxy kicks with an honest message instead), so the copy
//   must never tell a player to just join — only a manual Start (panel/
//   operator) works. Defaults to true so existing callers/tests that don't
//   pass it keep the current (accurate, wake-on-by-default) copy.
// - serverType gates the never-booted variant below, with its sentence about
//   the first boot generating a world: a VELOCITY proxy has no world at all
//   (task-15, live QA 2026-08-15 — baked_at is generic, set on ANY server's
//   first successful start, so a fresh proxy reads !baked exactly like a
//   fresh game server and inherited a promise about world generation that
//   doesn't apply to it). A proxy skips straight to the freeExhausted/
//   generic-sleeping copy below — same honest "it's asleep, Start or a join
//   wakes it" story every other server gets, with no invented timing claim
//   (we have no measured proxy boot time to put there instead).
// - No variant states how long a first boot takes. The unbaked+unfunded
//   ("Wallet is empty") variant used to end in "the very first boot takes a
//   few minutes", the never-booted one in "that takes a few minutes, once",
//   while the create form said "~a minute" and the landing CTA "in a
//   minute" — three numbers, none traced to a measurement. develop has no
//   first-boot measurement (docs/ops/fleet.md's 16.78 s and 19.5 s are
//   wake-path smokes of servers that already had worlds; the one Velocity
//   reading is `Done (0.8s)`), so the honest state is no number until one
//   is measured. Don't swap in "a few seconds" either.
// - compact (ADR-0072) asks for the ONE-ROW form. Only the generic
//   "Sleeping - costs nothing" variant honours it: on a healthy sleeping server
//   that sentence was the third place within ~400px saying the same thing (the
//   status chip and the server bar's cost line already say it), so it is pure
//   height. The four variants above it carry facts that appear nowhere else on
//   the page - an empty wallet, a failed first boot, a server that has never
//   booted, an exhausted free grant - and keep their full hero regardless. A branch
//   inside this component rather than two components on purpose: the
//   exceptional copy must not be able to drift from the generic one, and the
//   page must not have to re-derive which variant it is about to get in order
//   to decide how to wrap it.
// - plan decides what the generic variant may claim about MONEY. "Costs
//   nothing" / "doesn't bill" is true of metered (billed per active GB-hour)
//   and of free (a stopped server burns none of the monthly grant). Flat is
//   billed differently — internal/billing/flat.go charges only servers in
//   state 'running', once per UTC day (dedup key flat-day:<id>:<day>), a
//   mid-day start paying the whole day. So for flat both halves are true and
//   both are said: a day it stays stopped isn't charged, and stopping doesn't
//   refund a day already charged. (This copy used to call flat a fixed
//   monthly amount that stopping can't lower — backwards: stopping for whole
//   days is the one way a flat owner pays less.) It deliberately does not
//   say "today is already charged if it ran today": the biller samples
//   running servers hourly, so a run shorter than that can go unbilled and
//   the sentence would overstate. Defaults to metered, mirroring every
//   caller's `plan ?? "metered"` — which also keeps the metered copy
//   byte-identical for callers that pass no plan.
export function HibernatedHero({ baked, funded, startError, addr, freeExhausted, wakeOnJoin = true, serverType, compact = false, plan = "metered" }: {
  baked: boolean; funded: boolean; startError?: string; addr: string; freeExhausted?: boolean; wakeOnJoin?: boolean; serverType?: string; compact?: boolean; plan?: string;
}) {
  // Only the money sentence changes; the state word stays "Sleeping" so the
  // hero agrees with the StatusChip a few pixels above it.
  const flatBilling = plan === "flat";
  const flatMoney = "Flat is billed per UTC day it runs; stopping doesn't refund a day already charged.";
  const idleTitle = flatBilling ? "Sleeping: a day it stays stopped isn't charged" : "Sleeping: costs nothing";
  const idleBody = flatBilling
    ? (wakeOnJoin
        ? `${flatMoney} Start it (or a player joining wakes it), and live metrics appear here once it's running.`
        : `${flatMoney} Start it, and live metrics appear here once it's running.`)
    : (wakeOnJoin
        ? "A sleeping server doesn't bill. Start it (or a player joining wakes it), and live metrics appear here once it's running."
        : "A sleeping server doesn't bill. Start it, and live metrics appear here once it's running.");
  const idleBodyShort = flatBilling
    ? (wakeOnJoin
        ? `${flatMoney} Start it (or a player joining wakes it).`
        : `${flatMoney} Start it.`)
    : (wakeOnJoin
        ? "A sleeping server doesn't bill. Start it (or a player joining wakes it)."
        : "A sleeping server doesn't bill. Start it.");
  const proxy = isProxyType(serverType);
  // In compact mode the page renders this component bare, so a full hero has to
  // supply the card the page used to wrap it in.
  const shell = (node: ReactNode) => (compact ? <div className="dash"><div className="dash-body">{node}</div></div> : node);
  // The unbaked variants name the join path only when a join actually wakes
  // this server — same wakeOnJoin rule as every other promise in here.
  const joinAt = wakeOnJoin ? ` or join at ${addr}` : "";
  if (!baked && !funded) {
    return shell(
      <div className="rest">
        <GrassCube size={46} />
        <h4>Wallet is empty: top up to play</h4>
        <p>
          Your server can&apos;t start or wake without funds. Top up, then press Start{joinAt}.
        </p>
        {/* The way out of this state — it used to be named with nothing to
            click (UI/UX audit 2026-09-23). funded=false only when the wallet
            was actually read (owner-only; see lib/startHint.ts for the admin
            case), so a member never gets a link to a wallet page they can't open. */}
        <Link href="/dashboard/wallet" className="btn btn-primary" style={{ marginTop: 14 }}>Top up</Link>
      </div>
    );
  }
  if (!baked && startError) {
    return shell(
      <div className="rest">
        <GrassCube size={46} />
        <h4>First boot hit a snag</h4>
        <p>Details and a retry button are below.</p>
      </div>
    );
  }
  if (!baked && !proxy) {
    return shell(
      <div className="rest">
        <GrassCube size={46} />
        <h4>Sleeping: not booted yet</h4>
        <p>
          You don&apos;t have to wait for anything: press Start{joinAt} now. The first boot also
          generates the world if the server doesn&apos;t have one yet.
        </p>
      </div>
    );
  }
  if (freeExhausted) {
    // No promise that the world is kept: the free-tier reaper
    // (lib/free-reap.ts) backs up and removes a free server nobody wakes for
    // 30 days, counted from its last start — and this server can't be
    // started before the 1st, so the sleep it is in right now counts toward
    // them.
    // Removal waits for the warning email (lib/free-reap.ts, freeReapDue).
    const reap = `A free server nobody wakes for ${FREE_REAP_AFTER_DAYS} days is backed up and removed, and this sleep counts toward them. We email a warning at ${FREE_REAP_WARN_DAYS} days, and removal waits at least ${FREE_REAP_WARN_LEAD_DAYS} days after that email.`;
    return shell(
      <div className="rest">
        <GrassCube size={46} />
        <h4>Free hours used up for this month</h4>
        <p>
          {wakeOnJoin
            ? `They reset on the 1st, and the next join after that wakes it up. To keep playing sooner, switch to a paid plan in the panel. ${reap}`
            : `They reset on the 1st. Start it from here after that. To keep playing sooner, switch to a paid plan in the panel. ${reap}`}
        </p>
      </div>
    );
  }
  if (compact) {
    return (
      <div className="srv-idle">
        <span className="si-dot" aria-hidden="true" />
        <span className="si-t">{idleTitle}.</span>
        <span className="si-d">{idleBodyShort}</span>
      </div>
    );
  }
  return (
    <div className="rest">
      <GrassCube size={46} />
      <h4>{idleTitle}</h4>
      <p>{idleBody}</p>
    </div>
  );
}
