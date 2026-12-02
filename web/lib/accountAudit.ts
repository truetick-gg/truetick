import type { AccountAuditEntry } from "@/lib/api";

// One sentence per membership change (Members → Recent changes). Kept out of
// the component so the wording — which is what an owner reads when two owners
// disagree about who removed whom — is pinned by tests.
//
// No actor id means the call carried no signed-in user. The API stores that as
// actorKind "account" — the Discord bot or another integration acting for the
// whole account (ttk_ API keys can't reach the member RPCs). Saying "someone"
// there would hide that; a person's name would invent one.
function who(userId: string, email: string, selfUserId: string, missing: string): string {
  if (userId && userId === selfUserId) return "you";
  if (email) return email;
  return userId ? "a deleted user" : missing;
}

// Only our own words start a sentence capitalized — an email is quoted as
// stored, never re-cased ("Host@x.com" is not the address the owner knows).
const GENERATED = ["you", "a bot or integration", "an unknown caller", "a deleted user"];
function capitalize(s: string): string {
  return GENERATED.some((w) => s.startsWith(w + " ")) ? s.charAt(0).toUpperCase() + s.slice(1) : s;
}

export function describeAccountAudit(e: AccountAuditEntry, selfUserId: string): string {
  let actor = who(e.actorUserId, e.actorEmail, selfUserId, e.actorKind === "account" ? "a bot or integration" : "an unknown caller");
  if (e.actorKind === "assistant") actor += " (via the AI assistant)";
  const target = who(e.targetUserId, e.targetEmail, selfUserId, "a deleted user");
  switch (e.action) {
    case "member.remove":
      return capitalize(`${actor} removed ${target}${e.detail ? ` (was ${e.detail})` : ""}`);
    case "member.role":
      return capitalize(`${actor} changed ${target === "you" ? "your" : `${target}'s`} role: ${e.detail}`);
    case "member.join":
      return capitalize(`${target} accepted an invite as ${e.detail}`);
    case "member.servers":
      return capitalize(`${actor} set ${target === "you" ? "your" : `${target}'s`} servers: ${e.detail === "none" ? "none" : e.detail.split(",").join(", ")}`);
    default:
      return capitalize(`${actor}: ${e.action} ${target}`);
  }
}
