"use client";
// dev-only: the primitive showcase must never render in production.
// Client component — it renders interactive primitives (PropRow onReset, RailItem
// onClick, …) with inline handlers, which a server component cannot pass to client
// components. The prod guard below still works (NODE_ENV is inlined client-side).
import { notFound } from "next/navigation";
import {
  Button,
  Field,
  FieldLabel,
  FieldHint,
  Chip,
  Card,
  SectionCard,
  IconButton,
  GrassCube,
  StatusChip,
  CopyChip,
  Tabs,
  Sparkline,
  Rail,
  RailItem,
  RailSep,
  RailLayout,
  StatRow,
  Stat,
  KV,
  KVRow,
  Empty,
  RunBanner,
  PropGroup,
  PropRow,
  Identity,
  ScrollArea,
} from "@/components/ui";
import {
  IconServer,
  IconTrash,
  IconCopy,
  IconReload,
  IconFolder,
  IconAlert,
} from "@/components/icons";
import { ConfirmDemo } from "./ConfirmDemo";
import { ToggleDemo } from "./ToggleDemo";
import { SaveBarDemo } from "./SaveBarDemo";
import { SearchDemo } from "./SearchDemo";

export default function DesignShowcase() {
  if (process.env.NODE_ENV === "production") notFound();

  const tpsData = [20, 19.8, 20, 18.5, 17, 15, 14, 16, 18, 19, 20, 20, 19.5, 20];
  const msptData = [4, 4.2, 4, 6, 8, 12, 14, 10, 7, 5, 4, 4, 4.5, 4];

  const railContent = (
    <div className="fs-sm" style={{ padding: "12px 16px", color: "var(--text-dim)"}}>
      Content area for selected rail item
    </div>
  );

  return (
    <div className="wrap" style={{ paddingTop: 32, paddingBottom: 64 }}>
      <h1 style={{ fontFamily: "var(--f-display)", fontSize: 32, marginBottom: 8 }}>
        Design System Showcase
      </h1>
      <p className="mono fs-sm" style={{ color: "var(--text-mute)", marginBottom: 40 }}>
        Dev-only · /dashboard/ds · all primitives from @/components/ui
      </p>

      {/* ── Buttons ── */}
      <section>
        <h2 className="h-sub">Button</h2>
        <div style={{ display: "flex", gap: 10, flexWrap: "wrap", alignItems: "center", marginBottom: 10 }}>
          <Button>Default</Button>
          <Button variant="primary">Primary</Button>
          <Button variant="ghost">Ghost</Button>
          <Button variant="danger">Danger</Button>
        </div>
        <div style={{ display: "flex", gap: 10, flexWrap: "wrap", alignItems: "center", marginBottom: 10 }}>
          <Button size="lg">Large default</Button>
          <Button size="lg" variant="primary">Large primary</Button>
        </div>
        <div style={{ display: "flex", gap: 10, flexWrap: "wrap", alignItems: "center" }}>
          <Button busy busyLabel="Working…">Primary</Button>
          <Button disabled>Disabled</Button>
          <Button variant="primary" disabled>Disabled primary</Button>
          <Button icon={<IconReload size={16} />}>With icon</Button>
        </div>
      </section>

      {/* ── Fields ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Field / FieldLabel / FieldHint</h2>
        <div style={{ display: "flex", gap: 16, flexWrap: "wrap" }}>
          <FieldLabel>
            Server name
            <Field placeholder="my-server" />
            <FieldHint>Lowercase, hyphens ok</FieldHint>
          </FieldLabel>
          <FieldLabel>
            Status
            <Field as="select">
              <option>Running</option>
              <option>Hibernated</option>
            </Field>
            <FieldHint tone="ok">Looks good</FieldHint>
          </FieldLabel>
          <FieldLabel>
            MOTD
            <Field as="textarea" rows={3} placeholder="Welcome to my server" style={{ minWidth: 220 }} />
            <FieldHint tone="bad">Max 128 characters</FieldHint>
          </FieldLabel>
        </div>
      </section>

      {/* ── Chips ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Chip + StatusChip</h2>
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center", marginBottom: 10 }}>
          <Chip>Plain chip</Chip>
          <Chip dot="good">Good</Chip>
          <Chip dot="warn">Warn</Chip>
          <Chip dot="bad">Bad</Chip>
          <Chip dot="mute">Mute</Chip>
        </div>
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
          <StatusChip state="running" />
          <StatusChip state="starting" />
          <StatusChip state="stopping" />
          <StatusChip state="hibernated" />
          <StatusChip state="hibernated" baked={false} />
          <StatusChip state="installing" />
          <StatusChip state="install_failed" />
          <StatusChip state="unknown_state" />
        </div>
      </section>

      {/* ── CopyChip ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">CopyChip</h2>
        <CopyChip text="play.truetick.gg:25565" />
      </section>

      {/* ── SectionCard ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">SectionCard</h2>
        <div className="section-stack" style={{ maxWidth: 560 }}>
          <SectionCard title="Members (2)" sub="Who has access to this account." actions={<Button>Invite</Button>}>
            <p className="fs-sm" style={{ color: "var(--text-dim)"}}>One titled .block per page section; siblings spaced by .section-stack.</p>
          </SectionCard>
          <SectionCard>
            <p className="fs-sm" style={{ color: "var(--text-dim)"}}>Headless: a bare table or form that only needs the surface.</p>
          </SectionCard>
        </div>
      </section>

      {/* ── Card ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Card</h2>
        <div style={{ display: "flex", gap: 16, flexWrap: "wrap" }}>
          <Card style={{ padding: 20, minWidth: 200 }}>
            <strong>Card variant=1 (block)</strong>
            <p className="fs-sm" style={{ color: "var(--text-dim)", marginTop: 8 }}>Default surface</p>
          </Card>
          <Card variant="2" style={{ padding: 20, minWidth: 200 }}>
            <strong>Card variant=2 (block-2)</strong>
            <p className="fs-sm" style={{ color: "var(--text-dim)", marginTop: 8 }}>Lighter surface</p>
          </Card>
          <Card glow style={{ padding: 20, minWidth: 200 }}>
            <strong>Card glow</strong>
            <p className="fs-sm" style={{ color: "var(--text-dim)", marginTop: 8 }}>Grass accent glow</p>
          </Card>
        </div>
      </section>

      {/* ── IconButton ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">IconButton</h2>
        <div style={{ display: "flex", gap: 10, alignItems: "center" }}>
          <IconButton icon={<IconCopy size={16} />} label="Copy" />
          <IconButton icon={<IconTrash size={16} />} label="Delete" />
          <IconButton icon={<IconFolder size={16} />} label="Files" />
          <IconButton icon={<IconAlert size={16} />} label="Alert" square />
        </div>
      </section>

      {/* ── GrassCube ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">GrassCube</h2>
        <div style={{ display: "flex", gap: 16, alignItems: "flex-end" }}>
          <GrassCube size={24} />
          <GrassCube size={34} />
          <GrassCube size={44} />
          <GrassCube size={60} />
        </div>
      </section>

      {/* ── Rail + RailLayout ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Rail + RailLayout</h2>
        <RailLayout>
          <Rail>
            <RailItem active icon={<IconServer size={16} />}>General</RailItem>
            <RailItem icon={<IconFolder size={16} />}>Files</RailItem>
            <RailSep />
            <RailItem danger icon={<IconTrash size={16} />}>Danger zone</RailItem>
          </Rail>
          {railContent}
        </RailLayout>
      </section>

      {/* ── Toggle ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Toggle</h2>
        <ToggleDemo />
      </section>

      {/* ── Tabs ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Tabs</h2>
        <Tabs tabs={[
          { id: "overview", label: "Overview", content: <div style={{ padding: "16px 0", color: "var(--text-dim)" }}>Overview panel content</div> },
          { id: "settings", label: "Settings", content: <div style={{ padding: "16px 0", color: "var(--text-dim)" }}>Settings panel content</div> },
          { id: "mods", label: "Mods", content: <div style={{ padding: "16px 0", color: "var(--text-dim)" }}>Mods panel content</div> },
        ]} />
      </section>

      {/* ── StatRow + Stat ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">StatRow + Stat</h2>
        <StatRow>
          <Stat k="TPS" v="19.8" u="/ 20" tone="good" sub="0.4 ms tick" />
          <Stat k="MSPT" v="4.2" u="ms" tone="good" />
          <Stat k="Players" v="3" u="/ 10" />
          <Stat k="RAM" v="1.2" u="GB" tone="warn" sub="of 4 GB" />
          <Stat k="Uptime" v="72" u="h" />
        </StatRow>
        <StatRow>
          <Stat k="TPS" v="8.5" u="/ 20" tone="bad" sub="server lagging" />
          <Stat k="Disk" v="9.4" u="GB" tone="bad" sub="quota exceeded" />
          <Stat k="Balance" v="$0.00" tone="warn" sub="top up needed" />
        </StatRow>
      </section>

      {/* ── Sparkline ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Sparkline</h2>
        <div style={{ display: "flex", gap: 24, flexWrap: "wrap" }}>
          <div>
            <div className="mono fs-2xs" style={{ color: "var(--text-mute)", marginBottom: 4 }}>TPS (max 20)</div>
            <Sparkline values={tpsData} max={20} width={220} height={48} />
          </div>
          <div>
            <div className="mono fs-2xs" style={{ color: "var(--text-mute)", marginBottom: 4 }}>MSPT (max 50ms)</div>
            <Sparkline values={msptData} max={50} width={220} height={48} stroke="var(--warn)" />
          </div>
          <div>
            <div className="mono fs-2xs" style={{ color: "var(--text-mute)", marginBottom: 4 }}>Empty (honest)</div>
            <Sparkline values={[]} max={20} width={220} height={48} />
            <span className="mono fs-2xs" style={{ color: "var(--text-mute)" }}>renders nothing</span>
          </div>
        </div>
      </section>

      {/* ── KV + KVRow ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">KV + KVRow</h2>
        <KV>
          <KVRow k="Host" v="play.truetick.gg" copy />
          <KVRow k="Port" v="25565" copy />
          <KVRow k="Version" v="1.21.1 (Paper)" />
          <KVRow k="Server ID" v="srv_01j9zxqm" copy />
        </KV>
      </section>

      {/* ── Empty ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Empty</h2>
        <Empty
          title="No servers yet"
          body="Create your first server to get started."
          actions={<Button variant="primary">Create server</Button>}
        />
        <div style={{ marginTop: 16 }}>
          <Empty title="No mods installed" cube={false} />
        </div>
      </section>

      {/* ── RunBanner ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">RunBanner</h2>
        <RunBanner tone="warn" action={<Button size="lg" variant="primary">Top up</Button>}>
          Your balance is running low — add credit to keep the server running.
        </RunBanner>
      </section>

      {/* ── PropGroup + PropRow ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">PropGroup + PropRow</h2>
        <PropGroup title="Performance" count={3} changed>
          <PropRow label="Max RAM" sub="affects server capacity" changed onReset={() => {}}>
            <Field as="select" sm>
              <option>2 GB</option>
              <option>4 GB</option>
              <option>8 GB</option>
              <option>16 GB</option>
            </Field>
          </PropRow>
          <PropRow label="Server flavor">
            <Field as="select" sm>
              <option>Paper</option>
              <option>Purpur</option>
              <option>Vanilla</option>
            </Field>
          </PropRow>
          <PropRow label="MOTD" changed onReset={() => {}}>
            <Field placeholder="Welcome!" sm />
          </PropRow>
        </PropGroup>
        <div style={{ marginTop: 8 }}>
          <PropGroup title="Danger zone" count={1}>
            <PropRow label="Delete server" danger>
              <Button variant="danger">Delete</Button>
            </PropRow>
          </PropGroup>
        </div>
      </section>

      {/* ── SearchBox ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">SearchBox</h2>
        <SearchDemo />
      </section>

      {/* ── Identity ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">Identity</h2>
        <Identity
          initial="A"
          email="alice@example.com"
          chips={<Chip dot="good">Verified</Chip>}
          memberSince="Jun 2026"
        />
      </section>

      {/* ── ScrollArea ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">ScrollArea</h2>
        <div style={{ display: "flex", gap: 16, flexWrap: "wrap", alignItems: "flex-start" }}>
          <div>
            <div className="mono fs-2xs" style={{ color: "var(--text-mute)", marginBottom: 4 }}>
              Short list (no scroll)
            </div>
            <ScrollArea maxHeight={160} style={{ width: 220 }}>
              {["one", "two", "three"].map((row) => (
                <div className="fs-sm" key={row} style={{ padding: "6px 10px"}}>{row}</div>
              ))}
            </ScrollArea>
          </div>
          <div>
            <div className="mono fs-2xs" style={{ color: "var(--text-mute)", marginBottom: 4 }}>
              Long list (~20 rows, scrolls)
            </div>
            <ScrollArea maxHeight={160} style={{ width: 220 }}>
              {Array.from({ length: 20 }, (_, i) => (
                <div className="fs-sm" key={i} style={{ padding: "6px 10px"}}>Row {i + 1}</div>
              ))}
            </ScrollArea>
          </div>
        </div>
      </section>

      {/* ── SaveBar ── */}
      <section style={{ marginTop: 32 }}>
        <h2 className="h-sub">SaveBar (interactive)</h2>
        <SaveBarDemo />
      </section>

      {/* ── Confirm ── */}
      <section style={{ marginTop: 32, marginBottom: 64 }}>
        <h2 className="h-sub">useConfirm (modal)</h2>
        <ConfirmDemo />
      </section>
    </div>
  );
}
