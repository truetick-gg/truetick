import { cache } from "react";
import { listMyAccounts } from "@/lib/api";

// ListMyAccounts once per server render. The dashboard layout (account menu)
// and the empty Servers page (other-accounts hint) both need it, and the
// Servers page re-renders every 8s under LivePoller — without this, the empty
// state doubled the call (and its per-account AccountFrozen reads) on every
// tick. Keyed by primitives: cache() compares arguments by identity, and
// callerOf() builds a fresh object each time.
// async: any failure, even a synchronous throw, reaches callers as a rejection
// their .catch handles.
export const myAccounts = cache(async (account: string, userId: string) => listMyAccounts({ account, userId }));
