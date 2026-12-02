import "server-only";
import { getServer, ApiError, type Server } from "@/lib/api";
import type { CallerCtx } from "@/lib/caller";

// The server page (app/dashboard/servers/[id]/page.tsx) is rebuilt every 4 s by
// LivePoller's router.refresh(). Its first read, getServer, is the only fetch on
// that page that throws — every other one falls back to an empty value — so a
// single 5xx or timeout on a background tick used to replace the whole page with
// app/dashboard/error.tsx and unmount everything a user had open: unsaved
// Settings, the file editor's text, the console's scrollback (UI/UX audit
// 2026-09-23; spec docs/superpowers/specs/2026-09-24-server-page-stale-fallback-design.md).
//
// getServerForView keeps the last good read per (account, user, server) in this
// process and serves it — with the time it was read — only when the control
// plane is failing transiently, and only for 60 s. Everything that is not an
// outage (404 deleted/renamed, 403, 400, 429) rethrows unchanged, and so does a
// first visit with nothing cached. It is for RENDERING the page only: the admin
// fallback path, server actions and route handlers call getServer directly, so
// no action or permission check ever sees a stale server.

export const STALE_WINDOW_MS = 60_000;
export const STALE_CAPACITY = 500;

type Entry = { server: Server; at: number };
const cache = new Map<string, Entry>();

export function __resetServerViewCacheForTests(): void {
  cache.clear();
}

function isTransient(e: unknown): boolean {
  if (e instanceof ApiError) return e.status >= 500 || e.status === 408;
  // Not an ApiError: cp() rethrows fetch's own failure (connection refused,
  // DNS, reset) as-is — the control plane is unreachable.
  return true;
}

export async function getServerForView(
  id: string,
  caller: CallerCtx,
  fetcher: (id: string, caller: CallerCtx) => Promise<Server> = getServer,
  now: () => number = Date.now,
): Promise<{ server: Server; staleSince?: number }> {
  const key = `${caller.account}|${caller.userId}|${id}`;
  try {
    const server = await fetcher(id, caller);
    cache.delete(key); // re-insert at the end: Map order is the eviction order
    cache.set(key, { server, at: now() });
    if (cache.size > STALE_CAPACITY) {
      const oldest = cache.keys().next().value;
      if (oldest !== undefined) cache.delete(oldest);
    }
    return { server };
  } catch (e) {
    const hit = cache.get(key);
    if (hit && now() - hit.at > STALE_WINDOW_MS) cache.delete(key);
    else if (hit && isTransient(e)) return { server: hit.server, staleSince: hit.at };
    // Non-transient (404 deleted/renamed, 403 revoked, ...): the entry must not
    // survive to answer a later transient failure within the window — that
    // would resurrect a deleted server or a revoked member's access.
    else if (hit) cache.delete(key);
    throw e;
  }
}
