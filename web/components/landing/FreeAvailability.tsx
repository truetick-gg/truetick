// The honesty anchor of /free — the ONE place on the page that shows real,
// live numbers instead of bounded marketing facts. Server component (no
// client state): the page passes in EVERY free-enabled region (freeSlotsTotal
// > 0) resolved server-side from getFreeAvailability(); the browser never
// fetches this itself. All four numbers per region (open/total existence,
// wake cap) come straight from the RPC — regions the operator hasn't opted in
// are honestly omitted, never guessed (rule 5).
//
// Existence vs wake, stated plainly (scale-up spec): freeSlotsTotal/
// freeSlotsOpen is the EXISTENCE cap — how many free servers can exist / are
// unclaimed right now. wakeSlots is a separate number — how many of those can
// be AWAKE at once, sharing that region's wake pool. Existence can exceed
// wake concurrency once the operator raises free_existence_factor above 1
// (today it's 1 everywhere, so the numbers line up — the copy must stay
// honest in both worlds, so they're never collapsed or called "guaranteed").
//
// States:
//  - no free-enabled regions -> plain "not available yet", no CTA implying
//    availability.
//  - any region with an open slot -> primary Claim CTA.
//  - every region full -> waitlist CTA, same button position, no dead end.

export type FreeRegionSlots = {
  code: string;
  freeSlotsTotal: number;
  freeSlotsOpen: number;
  wakeSlots: number;
};

// Region code → short display label. Codes are operator-assigned (nodes
// table); anything unknown renders uppercased rather than inventing a name.
function regionLabel(code: string): string {
  return code.toUpperCase();
}

// unavailable: the pool could not be read (the page's short-timeout fetch
// failed). Its own state — "not available yet" would be a claim about the pool.
export function FreeAvailability({ regions, unavailable = false }: { regions: FreeRegionSlots[]; unavailable?: boolean }) {
  if (unavailable) {
    return (
      <div className="dash">
        <div className="dash-head">
          <span className="title">Free pool</span>
        </div>
        <div className="dash-body">
          <div className="stat" style={{ width: "100%" }}>
            <div className="k">Availability</div>
            <div className="v" style={{ fontSize: 19, lineHeight: 1.3 }}>Can&apos;t check right now</div>
          </div>
          <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginTop: 16 }}>
            Live free-pool numbers aren't available right now. Sign up and the create form shows what&apos;s open in each region, or check back in a minute.
          </p>
          <div className="hero-cta" style={{ marginTop: 18 }}>
            <a href="/signup?intent=free" className="btn btn-primary btn-lg">Sign up to check</a>
          </div>
        </div>
      </div>
    );
  }
  if (regions.length === 0) {
    return (
      <div className="dash">
        <div className="dash-head">
          <span className="title">Free pool</span>
        </div>
        <div className="dash-body">
          <div className="stat" data-tone="warn" style={{ width: "100%" }}>
            <div className="k">Availability</div>
            <div className="v" style={{ fontSize: 19, lineHeight: 1.3 }}>Free is not available yet</div>
          </div>
          <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginTop: 16 }}>
            No region currently has a free pool open. Check back later, or see the metered/flat
            plans that are available everywhere.
          </p>
          <div className="hero-cta" style={{ marginTop: 18 }}>
            <a href="/pricing" className="btn btn-lg">See paid plans</a>
          </div>
        </div>
      </div>
    );
  }

  const anyOpen = regions.some((r) => r.freeSlotsOpen > 0);
  return (
    <div className="dash">
      <div className="dash-head">
        <span className="title">Free pool</span>
        <span className="meta"><span className="chip"><span className="dot dot-good" />live</span></span>
      </div>
      <div className="dash-body">
        {regions.map((r) => (
          <div key={r.code} className="stat" data-tone={r.freeSlotsOpen > 0 ? "good" : "warn"} style={{ width: "100%", marginBottom: 10 }}>
            <div className="k">{regionLabel(r.code)}</div>
            {/* Plain text (no nested element) so the whole sentence is one text
                node — React Testing Library's getByText only concatenates an
                element's OWN direct text-node children, not descendant elements. */}
            <div className="v" style={{ fontSize: 22 }}>
              {r.freeSlotsOpen} of {r.freeSlotsTotal} free servers open{r.freeSlotsOpen > 0 ? " right now" : ""}
            </div>
            {/* Guard: a 0 wake cap (older control-plane during version skew)
                must not render an "up to 0 awake" nonsense line — the numbers
                above are already honest on their own. */}
            {r.wakeSlots > 0 && (
              <div className="sub fs-xs" style={{ color: "var(--text-dim)" }}>
                up to {r.wakeSlots} awake at once
              </div>
            )}
          </div>
        ))}
        <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginTop: 8 }}>
          {anyOpen
            ? "Free servers sleep when empty and share each region's wake pool. If every wake slot is busy when you join, the game tells you the free pool is busy and to try again in a bit. There's no queue."
            : "Every region's free pool is full right now. Join the waitlist and we'll email you the moment a server frees up."}
        </p>
        <div className="hero-cta" style={{ marginTop: 18 }}>
          {anyOpen ? (
            <a href="/signup?intent=free" className="btn btn-primary btn-lg" data-umami-event="cta-claim-free">Claim a free server</a>
          ) : (
            <a href="/signup?intent=free&waitlist=1" className="btn btn-primary btn-lg" data-umami-event="cta-join-waitlist">Join the waitlist</a>
          )}
        </div>
      </div>
    </div>
  );
}
