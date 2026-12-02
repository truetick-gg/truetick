import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import IncidentLog from "@/components/landing/IncidentLog";
import { INCIDENTS, LOG_SINCE, type Incident } from "@/lib/incidents";
import Trust from "@/app/(marketing)/trust/page";
import sitemap from "@/app/sitemap";

const sampleIncidents: Incident[] = [{
  date: "2026-09-01",
  title: "EU game network unreachable",
  impact: "Players could not connect to servers in EU for the duration; worlds were not affected.",
  duration: "38 minutes",
  resolution: "Edge process restarted; root cause and fix in the same-day postmortem.",
}];

describe("/status copy", () => {
  it("no longer promises an incident history that the monitor does not carry", async () => {
    const src = await import("fs").then(fs =>
      fs.readFileSync("app/(marketing)/status/page.tsx", "utf8"));
    expect(src).not.toMatch(/incident history/i);
  });
});

describe("<IncidentLog>", () => {
  it("states the date the log starts, so nobody reads it as all-time", () => {
    render(<IncidentLog entries={[]} since="2026-08-16" />);
    expect(screen.getByText(/since 2026-08-16/)).toBeTruthy();
  });

  it("says plainly that earlier incidents are not backfilled", () => {
    render(<IncidentLog entries={[]} since="2026-08-16" />);
    expect(screen.getByText(/not backfilled/i)).toBeTruthy();
  });

  it("renders an entry with its impact and duration", () => {
    render(<IncidentLog entries={sampleIncidents} since="2026-08-16" />);
    expect(screen.getByText("EU game network unreachable")).toBeTruthy();
    expect(screen.getByText(/38 minutes/)).toBeTruthy();
    expect(screen.getByText(/Players could not connect/)).toBeTruthy();
  });

  it("ships empty, because the log starts at publication", () => {
    expect(INCIDENTS).toEqual([]);
    expect(LOG_SINCE).toMatch(/^\d{4}-\d{2}-\d{2}$/);
  });
});

describe("/trust", () => {
  it("names the mechanisms that actually protect data", () => {
    render(<Trust />);
    expect(screen.getByText(/mutual TLS/i)).toBeTruthy();
    expect(screen.getByText(/no ticket, no waiting/i)).toBeTruthy();
    expect(screen.getByText(/never reaches our servers/i)).toBeTruthy();
  });

  it("says where the data physically sits", () => {
    render(<Trust />);
    expect(screen.getByText(/Beauharnois/)).toBeTruthy();
    expect(screen.getByText(/Gravelines/)).toBeTruthy();
  });

  // The panel downloads backup archives (Backups.tsx → /backups/<id>/download);
  // a folder in Files gets Rename/Copy/Delete and no download. A backup holds
  // the server's files, worlds included — so that is what this page may promise.
  it("promises the downloads the panel has — backups, not a separate world download", () => {
    const { container } = render(<Trust />);
    const text = container.textContent ?? "";
    expect(text).not.toMatch(/\bworld download\b|\bworlds\s+(?:and\s+\w+\s+)?download/i);
    expect(text).toMatch(/backups?[^.]{0,80}download|download[^.]{0,80}backups?/i);
  });

  // A backup is a tar of the server's /data (internal/backup CreateFile) —
  // files only. The managed MySQL database lives in a separate service outside
  // /data (help/backups-restore.md, help/mysql-database.md), on an internal-only
  // host the owner can't dump from their own machine. So "a full archive of
  // the server" promises LuckPerms/CoreProtect data a backup does not hold.
  it("says a backup holds the server's files, and that the plugin database is not in it", () => {
    const { container } = render(<Trust />);
    const text = container.textContent ?? "";
    expect(text).not.toMatch(/\bfull\s+archives?\s+of\s+(?:your|the)\s+server\b(?!'s\s+files)/i);
    expect(text).toMatch(/\bdatabase\b[^.]{0,80}\bnot\s+included\b|\bnot\s+include[sd]?\b[^.]{0,80}\bdatabase\b/i);
  });

  // Gate. Until the founder decides and the OVH primary source has been opened
  // by hand, this page carries not a word about DDoS — not even implied "protected".
  it("carries no DDoS claim while that claim is still gated", () => {
    const { container } = render(<Trust />);
    expect(container.textContent).not.toMatch(/ddos|denial.of.service/i);
  });

  // 2FA does not exist yet — a page about security has no right to promise it.
  it("does not promise two-factor authentication before it exists", () => {
    const { container } = render(<Trust />);
    expect(container.textContent).not.toMatch(/two-factor|2FA|TOTP/i);
  });

  it("is in the sitemap", () => {
    expect(sitemap().some(e => e.url === "https://truetick.gg/trust")).toBe(true);
  });
});
