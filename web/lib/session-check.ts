// SessionCheckUnavailable — requireSession({ revalidate: true }) could not READ
// the session's live state: getUserSecurity threw because the control-plane is
// being recreated on a deploy (connection refused), cp()'s timeout fired, or it
// answered 5xx. That is not a verdict on the cookie — it says nothing about
// whether the password changed or the membership is gone — so the cookie is
// KEPT. Only a definitive answer (epoch moved, membership present-and-empty)
// ends the session (lib/session.ts revalidate()).
//
// Callers still fail closed: whatever needed the fresh session does not run.
// Background polls answer { error } and keep their last state; an action whose
// caller renders { error } returns SESSION_CHECK_MESSAGE; a raw route answers
// 503; anything else lets the throw reach the dashboard error boundary — except
// a bare awaited action outside a transition, where the throw ends as an
// unhandled rejection that no handler and no boundary shows. Such a caller has
// to catch it itself, as Settings' "Restart now"
// (ServerSettings.handleRestartNow) does: it shows SESSION_CHECK_MESSAGE next
// to its button, as it shows the { error } the action returns.
//
// Client-safe on purpose (no node or next/headers imports): the error boundary
// imports it. It tells this failure apart by DIGEST — Next redacts a server
// error's message in production but keeps a digest the error already carries
// (next/dist/server/app-render/create-error-handler.js), so instanceof and the
// message are both gone by the time the error reaches the browser.
export const SESSION_CHECK_UNAVAILABLE = "SESSION_CHECK_UNAVAILABLE";
export const SESSION_CHECK_MESSAGE = "Couldn't verify your session. Try again.";

// The other answer: the session HAS ended (no cookie, an expired one, or one a
// definitive verdict just cleared). A raw per-server route — or the middleware
// in front of it — gives page script this as a 401 instead of a redirect
// (lib/request-kind.ts); the upload, import, icon and diagnostics UIs print it
// as is.
export const SESSION_ENDED_MESSAGE = "Your session has ended. Sign in again.";

export class SessionCheckUnavailable extends Error {
  readonly digest = SESSION_CHECK_UNAVAILABLE;
  constructor(options?: { cause?: unknown }) {
    super(SESSION_CHECK_MESSAGE, options);
    this.name = "SessionCheckUnavailable";
  }
}

// By digest, not instanceof: the same test works on the server, on the error
// Next hands the browser, and across a mocked module boundary in tests.
export function isSessionCheckUnavailable(e: unknown): boolean {
  return typeof e === "object" && e !== null && (e as { digest?: unknown }).digest === SESSION_CHECK_UNAVAILABLE;
}
