// The identity every account-scoped control-plane call must carry: WHICH account
// is being acted on, and WHICH user is acting. The API trusts both headers from
// the panel (trusted-gateway) and gates on them; omitting userId used to be
// silently accepted as "the caller is the owner", which is why this is a single
// object rather than two optional parameters that can drift apart.
export type CallerCtx = { account: string; userId: string };

// callerOf builds the pair from a session. Takes a structural type rather than
// importing Session so this module stays free of server-only imports.
export function callerOf(s: { accountId: string; userId: string }): CallerCtx {
  return { account: s.accountId, userId: s.userId };
}
