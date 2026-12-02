import { requireSession, type Session } from "@/lib/session";
import { isSessionCheckUnavailable, SESSION_CHECK_MESSAGE } from "@/lib/session-check";

// revalidatedSessionOrError: requireSession({ revalidate: true }) for server
// actions whose caller renders { error } — the background polls, the API-key
// panel, the actions called from outside app/dashboard/error.tsx (the navbar's
// account switch and the verify banner in the dashboard layout, /invite),
// where a throw would reach the root boundary and replace the whole panel,
// and the ones whose caller cannot absorb a throw at all (the settings saves
// ServerSettings.handleSave awaits with no try, the first loads Databases,
// Schedules and Worlds read with a bare .then).
// A session probe that could not be read comes back as that error: the action
// still refuses to run, but its caller keeps its state instead of taking an
// unhandled rejection (pnl-02). A DEFINITIVE verdict (epoch moved, membership
// gone) still throws NEXT_REDIRECT to /login. It lives here, not in
// app/actions.ts: every export of a "use server" file is a public endpoint.
export async function revalidatedSessionOrError(): Promise<Session | { error: string }> {
  try {
    return await requireSession({ revalidate: true });
  } catch (e) {
    if (isSessionCheckUnavailable(e)) return { error: SESSION_CHECK_MESSAGE };
    throw e;
  }
}
