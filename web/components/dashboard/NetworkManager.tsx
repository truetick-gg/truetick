"use client";
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import Link from "next/link";
import { createNetworkAction, attachServerAction, detachServerAction, deleteNetworkAction, attachProxyAction, setNetworkAuthModeAction, restartServerAction, startServerAction } from "@/app/actions";
import { useConfirm } from "@/components/ui/Confirm";
import { IconTrash } from "@/components/icons";
import { formatDate } from "@/lib/formatDate";

// A backend already attached to this network, as much as the panel needs to render.
// networkPort is the port the proxy dials (through 172.17.0.1) to reach this
// backend — the arc renders this into the proxy's own [servers] section
// itself (task 8: the owner no longer edits velocity.toml by hand), shown
// here only so the number is traceable, not as instructions to act on.
//
// lastActiveAt is this backend's OWN last successful start (Server.lastActiveAt,
// the same field the region below reads for its proxy). A backend needs it for
// the same reason the proxy does: the auth mode is one value the proxy and
// every backend must agree on (design spec §5 — PaperMC's own rule), and each
// side only renders its half on its own next start. Without it the panel asked
// for a proxy restart alone, which produces the exact half-applied network the
// arc exists to remove (spec §1: the player is kicked at login and the
// backend's log is clean). Absent = never started, which is not a claim about
// a change happening "after" anything.
export type AttachedBackend = {
  id: string;
  hostname: string;
  state: string;
  private_: boolean;
  networkPort: number;
  lastActiveAt?: string;
};

// One proxy's region within a multi-region network (spec 2026-08-15): a
// network now has at most one proxy PER NODE (Network.proxy_server_ids), and
// each region carries only the backends that live on THAT proxy's node — a
// backend is only ever reachable through the proxy on its own node (spec
// §4). `current` marks the region whose proxy this page is rendered on;
// task 12 (panel) is the first consumer of the full membership list — before
// it, the panel only ever knew about the single proxy it was viewing.
// Wiring state (task 8, design spec §4.2a): "applied" is never a stored
// fact — WatchServers is push-only, there is no ack channel from the agent
// (superseded brief's configAppliedAt/configError never existed and never
// will). The panel derives everything from two real numbers instead:
//   - lastActiveAt: THIS proxy's own last successful start (Server.lastActiveAt,
//     stamped on the running transition) — absent means never started.
//   - state/startError/startErrorSummary/startErrorSuggestion: the SAME
//     fields StartFailure already reads and shows elsewhere on this server's
//     page — reused here verbatim, not reinterpreted, so a failed last start
//     is shown with the existing diagnosis rather than an invented one.
// "Unapplied changes" is then computed by the caller (see `stale` below)
// from configChangedAt (network-wide) vs. THIS proxy's own lastActiveAt —
// never a per-region flag the backend hands us, because the backend cannot
// know a per-region answer either (design spec §4.2b: config_changed_at is
// one column per NETWORK, not per proxy).
// `unavailable` is the third state between "started" and "never started": the
// caller could not read this proxy at all (its server list failed to load, or
// simply didn't contain it — buildNetworkRegions). Every other field is then
// meaningless, INCLUDING the empty backends list, so the card says so instead
// of rendering "Not started yet"/"No backends attached yet" — which are claims
// about the past of a proxy that may have been running for weeks.
export type NetworkRegion = {
  proxyId: string;
  hostname: string;
  nodeLabel: string;
  backends: AttachedBackend[];
  current: boolean;
  lastActiveAt?: string;
  // bakedAt is this proxy's FIRST successful start. Equal to lastActiveAt
  // means it has started exactly once — SetServerState stamps both from one
  // now() on the first running transition and moves only last_active_at after
  // that (internal/store/query.sql). See `startedOnlyOnce` below for why that
  // is the question worth asking about a proxy.
  bakedAt?: string;
  state?: string;
  startError?: string;
  startErrorSummary?: string;
  startErrorSuggestion?: string;
  unavailable?: boolean;
};

// A server the owner could attach: their own, same node as the proxy, not yet networked.
export type CandidateServer = {
  id: string;
  hostname: string;
};

// A proxy the owner could attach as a NEW region of this network (task 16):
// their own VELOCITY server, on the flat plan (metered is refused server-side
// — spec §4.2, a sleeping proxy would take the region's routing down with
// it), not a member of any network, and on a node this network doesn't
// already have a proxy on. nodeLabel is shown so the owner can tell two
// same-hostname-prefix proxies in different regions apart.
export type CandidateProxy = {
  id: string;
  hostname: string;
  nodeLabel: string;
};

// NetworkManager is the "Network" tab on a VELOCITY proxy. It surfaces the
// network RPCs (create / attach / detach / delete) through the account-scoped
// server actions — a client component that never touches lib/api directly
// (panel-security: the API key stays server-side).
//
// Revalidation: the actions revalidate the *backend* server's page, not this
// proxy page, so after each successful action we router.refresh() to re-pull
// this page's server-rendered member list rather than keep optimistic local
// state (the authoritative list lives in the RSC parent). Deferred Minor from
// task-2 review, resolved here.
export function NetworkManager({
  proxyServerId,
  proxyHostname,
  networkId,
  regions,
  candidateServers,
  sameNodeHint,
  candidateProxies = [],
  // Diagnostic signals for an empty candidateProxies select (task 16 step 4):
  // an unexplained empty control sends the owner to support instead of
  // acting — same class as the backend-attach refusal fixed earlier. Default
  // false/false so a caller that doesn't pass real data gets the safest,
  // most generic honest reason rather than a specific (possibly wrong) one.
  hasFlatProxy = false,
  hasFreeFlatProxy = false,
  attachProxy = attachProxyAction,
  // "" default = mode not known, so neither toggle is rendered as active.
  // This used to default to "premium", mirroring the DB column's own default
  // (migration 0067) — but the column's default is what a NEW row gets, not
  // what an unfed prop means here, and painting Premium as the live mode from
  // no data is a claim (final review, Minor 7; lib/api's toNetwork and the
  // server page were the other two layers of the same substitution).
  authMode = "",
  // "" default means "unknown" — see `hasConfigChangedAt` below, which
  // refuses to claim staleness rather than guess from a missing timestamp.
  configChangedAt = "",
  setAuthMode = setNetworkAuthModeAction,
}: {
  proxyServerId: string;
  proxyHostname: string;
  networkId: string | null;
  // Every region (one proxy per node) of the network this proxy belongs to —
  // this is the panel's first honest view of the WHOLE network, not just the
  // proxy being viewed. Empty when networkId is null.
  regions: NetworkRegion[];
  candidateServers: CandidateServer[];
  // When true, candidateServers is empty only because none share the proxy's node.
  sameNodeHint: boolean;
  // Owned VELOCITY servers eligible to become a new region of this network.
  candidateProxies?: CandidateProxy[];
  // True if the owner has ANY VELOCITY server on the flat plan (regardless of
  // network membership) — false is the "no flat proxy at all" refusal reason.
  hasFlatProxy?: boolean;
  // True if at least one of those flat proxies isn't already a member of some
  // network — false (with hasFlatProxy true) is the "all in networks" reason.
  // The remaining case (both true, candidateProxies still empty) means every
  // free flat proxy's node already has a proxy in THIS network.
  hasFreeFlatProxy?: boolean;
  attachProxy?: (networkId: string, serverId: string) => Promise<{ error?: string }>;
  // Network.authMode (task 7) — "premium" | "offline", one value for the
  // whole network (design spec §5).
  authMode?: string;
  // Network.configChangedAt (task 7/8) — when the network's DESIRED config
  // (auth mode, membership, a member's port/name) last changed. Compared
  // per-region against that region's own lastActiveAt below; never read as a
  // per-network "applied" bit on its own.
  configChangedAt?: string;
  setAuthMode?: (networkId: string, proxyServerId: string, mode: string) => Promise<{ error?: string }>;
}) {
  const router = useRouter();
  const [pending, start] = useTransition();
  const [msg, setMsg] = useState("");
  const [pick, setPick] = useState(candidateServers[0]?.id ?? "");
  const [proxyPick, setProxyPick] = useState(candidateProxies[0]?.id ?? "");
  const [makePrivate, setMakePrivate] = useState(true);
  const confirm = useConfirm();

  function run(fn: () => Promise<{ error?: string }>, ok: string) {
    setMsg("");
    start(async () => {
      const r = await fn();
      if (r.error) setMsg(r.error);
      else {
        setMsg(ok);
        router.refresh();
      }
    });
  }

  if (!networkId) {
    return (
      <div className="mono" style={{ display: "grid", gap: 10, maxWidth: 560 }}>
        <p className="fs-sm" style={{ color: "var(--text-mute)"}}>
          A network lets players hop between this proxy and its backend servers in one session.
          Create the network, then attach your backend servers (they must run on the same node as this proxy).
        </p>
        <p className="fs-xs" style={{ color: "var(--text-mute)"}}>
          Each backend needs to run Paper or Purpur, the only core family that reads the Velocity forwarding
          config. truetick writes that config and its secret onto each backend the next time it starts; there&apos;s
          nothing to edit by hand.
        </p>
        <div>
          <button className="btn" disabled={pending} onClick={() => run(() => createNetworkAction(proxyServerId), "Network created")}>
            Create network
          </button>
        </div>
        {msg && <span className="fs-xs">{msg}</span>}
      </div>
    );
  }

  // hasConfigChangedAt guards against claiming staleness from a missing
  // timestamp: configChangedAt defaults to "" for a caller that hasn't
  // started passing it (honesty invariant — no data means no claim, never a
  // guessed "changed"). In production the column is NOT NULL (migration
  // 0068), so this only ever matters for an older/partial caller.
  const hasConfigChangedAt = !!configChangedAt && !isNaN(new Date(configChangedAt).getTime());

  // changedAfter is the one staleness rule, used for a proxy and for a backend
  // alike (design spec §4.2a): the network's desired config moved later than
  // THIS server's own last successful start. A server that never started
  // (`lastActiveAt` absent) has no prior start for anything to have changed
  // after — no claim, not a guessed one.
  const changedAfter = (lastActiveAt?: string) =>
    hasConfigChangedAt && !!lastActiveAt && new Date(configChangedAt) > new Date(lastActiveAt);

  // startedOnlyOnce is the second staleness rule, and it exists because
  // changedAfter is structurally blind to the commonest case (live-QA fix
  // wave 2, C1). A proxy's network wiring is spliced into the velocity.toml
  // the IMAGE downloads; we never create that file ourselves (design spec
  // §3.3b), so the render is a no-op on the first start and the wiring lands
  // on the second. Create the proxy, create the network on it, attach a
  // backend, start it — the order the panel offers first — and the config
  // changed BEFORE the only start there has been, so changedAfter is false and
  // the tab said nothing at all. Meanwhile the backend renders its own half on
  // its own start and begins demanding a Velocity handshake, while the proxy
  // still runs the stock file: the player does not reach the backend at all.
  //
  // It is answered with data already on the wire: baked_at and last_active_at
  // are stamped from the same now() in the same UPDATE on the first running
  // transition, and only last_active_at moves after that
  // (internal/store/query.sql, SetServerState). Equal timestamps therefore
  // mean "this server has started exactly once".
  //
  // Where it can be wrong, and in which direction: a first start that fetched
  // velocity.toml but died before reaching `running` leaves the file there for
  // the NEXT attempt to splice, so the wiring can already be live while the
  // stamps still read "started once". That is a false "restart it", never a
  // false "everything is applied" — the direction design spec §4.2b requires
  // of this whole model. The wording below is chosen to stay true in that case
  // too: it states the count we measured and the rule that follows from it,
  // not a claim about what is in the file right now.
  //
  // Proxies only. A backend's render DOES create config/paper-global.yml when
  // it is missing (design spec §3.3b), so a backend's first start applies its
  // half and this rule would be false for it.
  const startedOnlyOnce = (bakedAt?: string, lastActiveAt?: string) => {
    if (!bakedAt || !lastActiveAt) return false;
    const b = new Date(bakedAt).getTime();
    const l = new Date(lastActiveAt).getTime();
    return !isNaN(b) && !isNaN(l) && b === l;
  };

  return (
    <div className="mono" style={{ display: "grid", gap: 14, maxWidth: 620 }}>
      <div>
        <div className="fs-sm" style={{ marginBottom: 6, color: "var(--text-mute)" }}>Regions in this network</div>
        <p className="fs-xs" style={{ color: "var(--text-mute)", margin: "0 0 6px" }}>
          A backend&apos;s proxy address only dials from its own region&apos;s proxy. The port is unique per node, not across the network, so the same number can show up in more than one region and mean a different server there. It&apos;s listed so you can trace the number; each proxy&apos;s own config is written for you.
        </p>
        <ul style={{ listStyle: "none", padding: 0, display: "grid", gap: 8 }}>
          {regions.map((r) => (
            <li key={r.proxyId} className="gtile" style={{ display: "grid", gap: 6 }}>
              <div>
                {r.hostname}{" "}
                <span className="fs-xs" style={{ color: "var(--text-mute)"}}>
                  {r.nodeLabel ? `· ${r.nodeLabel}` : ""}
                  {r.current ? " · this proxy" : ""}
                </span>
              </div>
              {/* Unknown, not empty (final review I7): the caller couldn't read
                  this proxy at all, so its backends list and every wiring fact
                  below would be a claim built from a failed fetch. Say that
                  instead — "Not started yet" about a proxy that has been up for
                  weeks is the fabrication, not the missing data. */}
              {r.unavailable ? (
                <p className="fs-xs" style={{ color: "var(--text-mute)", margin: 0 }}>
                  We couldn&apos;t load this region right now, so nothing is shown for it. That says nothing about its proxy or its backends. Reload to try again.
                </p>
              ) : (
              <>
              {r.backends.length === 0 ? (
                <p className="fs-xs" style={{ color: "var(--text-mute)", margin: 0 }}>No backends attached yet.</p>
              ) : (
                <ul style={{ listStyle: "none", padding: 0, margin: 0, display: "grid", gap: 4 }}>
                  {r.backends.map((b) => (
                    <li key={b.id} style={{ display: "grid", gap: 2, fontSize: 12.5 }}>
                      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 10 }}>
                        <span>
                          {b.hostname}{" "}
                          <span className="fs-xs" style={{ color: "var(--text-mute)"}}>
                            · {b.state} · {b.private_ ? "private" : "public"} · proxy address <code>172.17.0.1:{b.networkPort}</code>
                          </span>
                        </span>
                        <button className="btn btn-ghost" disabled={pending} onClick={() => run(() => detachServerAction(networkId, b.id), "Detached")}>
                          Detach
                        </button>
                      </div>
                      {/* A backend's own staleness line (final review C3). The
                          auth mode is ONE value the proxy and every backend
                          have to carry identically (design spec §5, PaperMC's
                          rule), and each side renders its half on its own next
                          start — so a panel that only ever offered "Restart
                          this proxy" was walking the owner into the desync
                          this arc exists to remove. Same rule as the proxy
                          above, same wording shape, and the same refusal to
                          claim anything about a server that never started. */}
                      {changedAfter(b.lastActiveAt) && (
                        <div className="fs-xs" style={{ color: "var(--text-mute)"}}>
                          Network configuration changed after this backend last started.
                          {b.state === "running" ? (
                            <>
                              {" "}
                              <button
                                className="btn btn-ghost"
                                aria-label={`Restart ${b.hostname}`}
                                disabled={pending}
                                onClick={() => run(() => restartServerAction(b.id), "Restarted")}
                              >
                                Restart
                              </button>
                            </>
                          ) : (
                            // Not running: its config is written on the
                            // pre-start step of its own next boot (design spec
                            // §4.1), which for a sleeping backend is the same
                            // event as the next join. No button to offer.
                            " Its config is written the next time it starts."
                          )}
                        </div>
                      )}
                    </li>
                  ))}
                </ul>
              )}
              {(() => {
                // Wiring state (task 8, design spec §4.2a) — derived, not
                // stored. failed takes priority over stale: a failed last
                // start already tells the owner exactly what to do (retry),
                // and we cannot know whether that failed attempt would have
                // resolved the staleness anyway.
                const failed = r.state === "start_failed" || (r.state === "hibernated" && !!r.startError);
                // Important from review: a proxy that has NEVER started has
                // no prior start for the config to have changed "after" —
                // "Not started yet" already covers that state honestly.
                // config_changed_at is set to now() when the network row is
                // created, so without this guard every freshly-created
                // never-started region would show both lines at once,
                // contradicting itself.
                // firstStart takes priority over changedAfter when both
                // hold: it is the stronger statement (the wiring has not been
                // written at all, not "an older version of it is live"), and
                // the two would otherwise print two restart prompts for one
                // restart. `failed` still outranks both — its retry button IS
                // the start that writes the wiring.
                const firstStart = !failed && startedOnlyOnce(r.bakedAt, r.lastActiveAt);
                const stale = !failed && (firstStart || changedAfter(r.lastActiveAt));
                return (
                  <div className="fs-xs" style={{ color: "var(--text-mute)", display: "grid", gap: 4 }}>
                    <div>{r.lastActiveAt ? `Last started ${formatDate(r.lastActiveAt)}` : "Not started yet"}</div>
                    {stale && (
                      <div>
                        {firstStart
                          ? "This proxy has only started once, and its first start is the one that fetches its config file. The network wiring is written on the start after that."
                          : "Network configuration changed after this proxy last started."}
                        {/* No button when it isn't running: the firstStart
                            sentence already says the wiring lands on the next
                            start, and starting the proxy is what the owner
                            does from its own page. */}
                        {r.state === "running" && (
                          <>
                            {" "}
                            <button
                              className="btn btn-ghost"
                              disabled={pending}
                              onClick={() => run(() => restartServerAction(r.proxyId), "Restarted")}
                            >
                              Restart this proxy
                            </button>
                          </>
                        )}
                      </div>
                    )}
                    {failed && (
                      <div style={{ color: "var(--bad)" }}>
                        <div>
                          This proxy&apos;s last start failed.
                          {r.startErrorSummary ? ` ${r.startErrorSummary}` : ""}
                          {r.startErrorSuggestion ? ` ${r.startErrorSuggestion}` : ""}
                        </div>
                        {r.startError && (
                          <details style={{ marginTop: 4 }}>
                            <summary style={{ cursor: "pointer" }}>Show log</summary>
                            <pre className="fs-2xs" style={{ whiteSpace: "pre-wrap", maxHeight: 160, overflow: "auto" }}>{r.startError}</pre>
                          </details>
                        )}
                        <button
                          className="btn btn-ghost"
                          disabled={pending}
                          style={{ marginTop: 4 }}
                          onClick={() => run(() => startServerAction(r.proxyId), "Retrying")}
                        >
                          Retry start
                        </button>
                      </div>
                    )}
                  </div>
                );
              })()}
              </>
              )}
            </li>
          ))}
        </ul>
      </div>

      <div style={{ display: "grid", gap: 8 }}>
        <div className="fs-sm" style={{ color: "var(--text-mute)" }}>Authentication mode</div>
        <p className="fs-xs" style={{ color: "var(--text-mute)", margin: 0 }}>
          Applies to every proxy and backend in this network. PaperMC requires them to match.
        </p>
        <div style={{ display: "flex", gap: 8 }}>
          {(["premium", "offline"] as const).map((m) => (
            <button
              key={m}
              type="button"
              className={"btn" + (authMode === m ? "" : " btn-ghost")}
              aria-pressed={authMode === m}
              disabled={pending}
              onClick={async () => {
                if (m === authMode) return;
                // The mode lands on BOTH sides of every pair in the network
                // (design spec §5: velocity.toml online-mode and each
                // backend's proxies.velocity.online-mode must be equal —
                // PaperMC's own rule), and each side renders its half on its
                // own next start. Naming only the proxy restart, which the
                // staleness lines above will start asking for the moment this
                // returns, walks the owner straight into the half-applied
                // network this arc exists to remove. Counted from the regions
                // this component was handed — real membership, not an estimate.
                const runningBackends = regions.reduce(
                  (n, r) => n + r.backends.filter((b) => b.state === "running").length,
                  0,
                );
                const ok = await confirm({
                  tone: "danger",
                  title: "Change authentication mode",
                  body: `Switch this network to ${m === "premium" ? "Premium" : "Offline"} mode.`,
                  consequences: [
                    "Every player gets a different player UUID: premium and offline derive it differently for the same username.",
                    "Inventories, homes, permissions and economy are tied to that UUID, so they will stop matching the players who own them (the data isn't deleted, it will just look empty to them).",
                    "The proxy and every backend have to carry the same value, and each one only picks up the new mode on its own next start.",
                    runningBackends > 0
                      ? `${runningBackends} ${runningBackends === 1 ? "backend is" : "backends are"} running now: restart ${runningBackends === 1 ? "it" : "them"} too, not just the proxies. A player landing on one that still has the old mode is kicked at login.`
                      : "No backend in this network is running right now, so each one picks up the new mode the next time it starts.",
                  ],
                  requireText: proxyHostname,
                  confirmLabel: "Change mode",
                });
                if (!ok) return;
                run(() => setAuthMode(networkId, proxyServerId, m), `Mode set to ${m}`);
              }}
            >
              {m === "premium" ? "Premium" : "Offline"}
            </button>
          ))}
        </div>
      </div>

      <div style={{ display: "grid", gap: 8 }}>
        <div className="fs-sm" style={{ color: "var(--text-mute)" }}>Add a region</div>
        {candidateProxies.length === 0 ? (
          <p className="fs-xs" style={{ color: "var(--text-mute)"}}>
            {!hasFlatProxy
              ? "No eligible proxies. Growing a network into a new region needs one of your VELOCITY servers on the flat plan (a metered proxy can sleep and take the region down with it)."
              : !hasFreeFlatProxy
              ? "All your flat proxies are already in a network."
              : "Every node with one of your flat proxies already has a proxy in this network."}
          </p>
        ) : (
          <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
            <select className="field" value={proxyPick} onChange={(e) => setProxyPick(e.target.value)} disabled={pending} aria-label="Proxy to add">
              {candidateProxies.map((c) => (
                <option key={c.id} value={c.id}>{c.hostname} · {c.nodeLabel}</option>
              ))}
            </select>
            <button className="btn" disabled={pending || !proxyPick} onClick={() => run(() => attachProxy(networkId, proxyPick), "Region added")}>
              Add region
            </button>
          </div>
        )}
      </div>

      <div style={{ display: "grid", gap: 8 }}>
        <div className="fs-sm" style={{ color: "var(--text-mute)" }}>Attach a backend</div>
        {candidateServers.length === 0 ? (
          <p className="fs-xs" style={{ color: "var(--text-mute)"}}>
            {sameNodeHint
              ? "No eligible servers. Backends must run on the same node as this proxy."
              : "No other servers of yours are available to attach."}
          </p>
        ) : (
          <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
            <select className="field" value={pick} onChange={(e) => setPick(e.target.value)} disabled={pending} aria-label="Server to attach">
              {candidateServers.map((c) => (
                <option key={c.id} value={c.id}>{c.hostname}</option>
              ))}
            </select>
            <label className="fs-xs" style={{ display: "flex", alignItems: "center", gap: 4 }}>
              <input type="checkbox" checked={makePrivate} onChange={(e) => setMakePrivate(e.target.checked)} disabled={pending} />
              private (join only via proxy)
            </label>
            <button className="btn" disabled={pending || !pick} onClick={() => run(() => attachServerAction(networkId, pick, makePrivate), "Attached")}>
              Attach
            </button>
          </div>
        )}
      </div>

      {/* Honesty invariant (multi-region networks, 2026-08-15): neither claim
          is cosmetic copy — both trace to the T1 spike journal (§1a, §5). */}
      <div className="gtile fs-xs" style={{ color: "var(--text-mute)", display: "grid", gap: 4 }}>
        <div>Player data (inventory, economy, permissions) does not travel between regions; it stays in the region it was created in.</div>
        <div>
          Want it to follow players anyway? <Link href="/guides/cross-region-player-data" style={{ color: "var(--grass-bright)" }}>Sync it yourself</Link> with a plugin and your own database.
        </div>
        <div>Cross-region transfer is available to clients 1.20.5+, the same as the servers in this network themselves.</div>
      </div>

      <div style={{ borderTop: "1px solid var(--line)", paddingTop: 10 }}>
        {/* btn-danger, not `danger`: bare `.danger` is the danger-ZONE
            container (app/styles/components.css — 22px padding, its own brown
            surface and border, meant for the boxes in Settings → Danger), so
            on a button it painted a large brown block instead of a red-outlined
            button. `.btn-danger` (app/styles/primitives.css) is the button
            variant, and the one every other destructive button here uses. */}
        <button
          className="btn btn-danger"
          disabled={pending}
          onClick={async () => {
            // Deleting the network detaches EVERY region's proxy and EVERY
            // backend in one shot — ports are released and reallocated on
            // the next attach (final review #4, 2026-08-16). Task 8: the
            // owner no longer edits velocity.toml by hand, so the old copy
            // here ("wiring will need to be redone") became a false
            // instruction — the arc re-renders it on that proxy's next
            // start, same "stale until next start" model as the wiring-state
            // section above, not a manual chore. regions already carries the
            // network's full membership (every proxy this page knows about,
            // each with its own backends list), so both counts below are
            // real data, not an estimate.
            const backendCount = regions.reduce((n, r) => n + r.backends.length, 0);
            const ok = await confirm({
              tone: "danger",
              icon: <IconTrash size={16} />,
              title: "Delete network",
              body: "Permanently delete this network. This cannot be undone.",
              consequences: [
                `${regions.length} ${regions.length === 1 ? "region" : "regions"} (and ${regions.length === 1 ? "its proxy" : "their proxies"}) will be detached from the network`,
                `${backendCount} ${backendCount === 1 ? "backend" : "backends"} will be detached; their ports are freed for reuse. A running proxy keeps them in its already-loaded config until its next start`,
              ],
              requireText: proxyHostname,
              confirmLabel: "Delete network",
            });
            if (!ok) return;
            run(() => deleteNetworkAction(networkId), "Network deleted");
          }}
        >
          Delete network
        </button>
      </div>

      {msg && <span className="fs-xs">{msg}</span>}
    </div>
  );
}
