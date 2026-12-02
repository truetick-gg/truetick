import Link from "next/link";
import { og } from "@/lib/og";

export const metadata = {
  title: "Trust & security",
  description: "What protects your account, your worlds and your money: where data sits, how it is backed up, how nodes authenticate each other, and what we never touch.",
  alternates: { canonical: "/trust" },
  openGraph: og({
    title: "TrueTick — trust & security",
    description: "Where your data sits, how it is backed up, how our nodes authenticate each other, and what we never touch.",
    url: "/trust",
    type: "website",
  }),
};

const items: { h: string; p: React.ReactNode }[] = [
  {
    h: "Where your data sits",
    p: <>Servers run in OVH datacentres: Beauharnois, Canada for the NA region and Gravelines,
       France for EU. You pick the region when you create a server, and a server stays in the
       region you picked.</>,
  },
  // Off-site copying to object storage is real (docs/ops/deploy.md §10a) but
  // fleet.md records it as enabled, with a date, for NA-1/eu-1/eu-2/eu-3 and
  // carries no such entry for na-2 — a node that hosts paying customers.
  // Rather than hedge with "most nodes"/"usually" on a page whose subhead
  // promises "mechanisms, not adjectives", this claims only what is true for
  // every customer: backups are written on the box and are always yours to
  // pull. The off-site sentence returns once na-2 is covered (or documented
  // as covered).
  // What downloads is a backup: the panel serves backup archives
  // (components/Backups.tsx), and a backup is a tar of the server's whole data
  // dir (internal/backup targz), worlds included. There is no separate world
  // download — a folder in Files gets Rename/Copy/Delete only. A managed MySQL
  // database (the Database tab) lives outside the data dir in its own service,
  // so no backup holds it (help/backups-restore.md) — this page says so too.
  {
    h: "Your backups are never locked behind a ticket",
    p: <>Every server's backups are written on the box it runs on, and you can download any
       of them yourself from the panel: no ticket, no waiting. Each one is a full archive of
       the server&apos;s files, including worlds, configs, plugins and mods. A managed MySQL
       database is a separate service and is not included.</>,
  },
  {
    h: "Nodes authenticate each other",
    p: <>The control plane and every remote node speak over mutual TLS with per-node
       certificates, so a node cannot be impersonated by anything that merely reaches the
       network.</>,
  },
  {
    h: "Card data never reaches our servers",
    p: <>Payments go through Paddle as merchant of record. Card data is entered on their side;
       we receive a signed webhook and a balance, never a card number.</>,
  },
  {
    h: "The panel never hands your key to the browser",
    p: <>The dashboard talks to the API only from the server side, carrying a service key the
       browser never sees, plus your account identity from a signed session cookie.</>,
  },
  {
    h: "File access is per-server and jailed",
    p: <>SFTP credentials are issued per server and confined to that server's directory, so one
       set of credentials cannot read another server's files.</>,
  },
  {
    h: "Getting your data out is self-service",
    p: <>Backups download from the panel at any time. Each is a full archive of your
       server&apos;s files, worlds included; a managed MySQL database is not in them. Unused
       credit is refundable, as the <Link href="/refunds" style={{ color: "var(--grass-bright)" }}>refund policy</Link> explains.</>,
  },
];

export default function TrustPage() {
  // Laid out on cards 2026-09-26 (public-pages pass): seven mechanisms read as
  // seven cards; as prose on the bare page grid the twinkle cells showed
  // through under the text (base.css — they paint only where nothing covers
  // the grid). Wording unchanged.
  return (
    <main className="wrap pub-wrap">
      <header className="pub-head">
        <h1 className="section-title">Trust &amp; security</h1>
        <p className="mono pub-meta">
          Every line here describes something the platform does today. Where we have nothing to
          show, this page says nothing.
        </p>
      </header>
      <div className="trust-grid">
        {items.map(i => (
          <section key={i.h} className="block trust-item">
            <h2 className="section-title">{i.h}</h2>
            <p>{i.p}</p>
          </section>
        ))}
      </div>
      <div className="block pub-cta">
        <p className="mono">Live checks and the incident log: <Link href="/status">/status</Link>.</p>
      </div>
    </main>
  );
}
