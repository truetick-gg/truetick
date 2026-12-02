// The free-tier reaper's rule, as published copy states it.
//
// internal/api/freereaper.go backs up and removes a hibernated free server
// nobody has started for freeReapAfter (30 days), and emails its owner once at
// freeReapWarnAfter (27 days). The clock is last_active_at, which only a
// transition to running bumps (internal/store/query.sql SetServerState), so a
// free server asleep until the 1st because its hours ran out is counting down
// too.
//
// Removal waits for the email: ReapUnusedFreeServers removes a server only
// when its warning went out at least freeReapWarnLead (freeReapAfter -
// freeReapWarnAfter = 3 days) earlier, reap_warned_at is stamped only after a
// successful send, and the sweep runs minutes after every start
// (cmd/controlplane/freereapsweep.go) as well as daily. A warning that can't be
// sent means no removal at all.
//
// Mirrored here, not read from the API: test/claims-sentinel.test.ts parses
// both Go constants and fails when these drift. Until the founder rules on D01
// (keep, lengthen or drop the reaper), every surface that says what happens to
// an idle free server quotes FREE_REAP_RULE rather than promising it waits
// forever.

export const FREE_REAP_AFTER_DAYS = 30;
export const FREE_REAP_WARN_DAYS = 27;
/** freeReapWarnLead: the least time between the warning email and removal. */
export const FREE_REAP_WARN_LEAD_DAYS = FREE_REAP_AFTER_DAYS - FREE_REAP_WARN_DAYS;

/** One clause: lower-case start, no final period, so it reads inside any sentence. */
export const FREE_REAP_RULE = `a free server nobody wakes for ${FREE_REAP_AFTER_DAYS} days is backed up and removed; we email a warning at ${FREE_REAP_WARN_DAYS} days, and removal waits at least ${FREE_REAP_WARN_LEAD_DAYS} days after that email`;
