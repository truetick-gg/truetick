import { DISCORD_INVITE } from "@/lib/links";
import { PAY_METHODS_SHORT } from "@/lib/payment-methods";

export function CtaBand() {
  return (
    <section className="sec" style={{ paddingTop: 42 }}>
      <div className="wrap">
        <div className="cta-band">
          <span className="grass-cube" style={{ ["--s" as never]: "48px", margin: "0 auto 22px" }} />
          <h2 className="h-display">Start a server and watch its tick yourself</h2>
          {/* No boot time here: develop has no first-boot measurement, and the
              "Up in a minute" this line used to open with disagreed with the
              create form and the panel (see HibernatedHero.tsx). */}
          {/* "When it sleeps, you pay nothing" was metered-only, and this band
              renders on /pricing right under the Flat plan: flat is billed per
              UTC day it runs and a stop doesn't refund a day already charged. */}
          <p className="section-sub" style={{ margin: "0 auto 28px" }}>
            Top up by {PAY_METHODS_SHORT}. A sleeping metered server bills nothing.
          </p>
          <div style={{ display: "flex", gap: 14, justifyContent: "center", flexWrap: "wrap" }}>
            <a href="/signup" className="btn btn-primary btn-lg" data-umami-event="cta-create-final">Create server</a>
            <a href={DISCORD_INVITE} className="btn btn-lg" target="_blank" rel="noopener noreferrer" data-umami-event="cta-discord-final">Open Discord</a>
          </div>
        </div>
      </div>
    </section>
  );
}
