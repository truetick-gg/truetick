import type { SectionId } from "@/components/server/ServerSections";

// section id (web/components/server/ServerSections.tsx's SectionId, read by
// web/app/dashboard/servers/[id]/page.tsx) → /help slug. Single source for
// the contextual "?" so the panel and the Help Center can never drift apart
// silently. help-map.test.ts guards the two ways this can go wrong: a slug
// with no article behind it, and a key that is not a real section id.
//
// Record<SectionId, string> — a TOTAL map, not Partial — over the same
// SectionId union page.tsx's `ServerSection.id` field is type-checked
// against. A missing key here is a compile error, not just a silent
// missing "?": the two type-level facts (page.tsx can't introduce a section
// id this union doesn't know about; this map can't omit a slug for one it
// does) combine so a 13th section is caught before it ships either way —
// help-map.test.ts's completeness check adds the runtime proof, importing
// SECTION_IDS from the same module rather than a hand-copied list.
//
// network maps to server-networks (proxy backend routing, ADR-0050), NOT
// connect-and-share — see Task 8 report / progress.md ruling. The "network"
// section (isProxy only) renders NetworkManager, a different feature from
// connect/share content; mapping it there would put a "?" on the proxy
// Network tab that opens an article about something else entirely.
export const HELP_BY_SECTION: Record<SectionId, string> = {
  worlds: "manage-worlds",
  console: "server-console",
  files: "manage-files",
  players: "players-whitelist-ops",
  mods: "install-plugins-mods",
  backups: "backups-restore",
  schedules: "schedules",
  database: "mysql-database",
  settings: "server-settings",
  network: "server-networks",
  discord: "discord-bridge",
  audit: "audit-log",
};
