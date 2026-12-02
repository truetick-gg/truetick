package clustersvc

import "time"

// WithRenameNodeTimeout overrides the per-step budget RenameServer's forward
// call and its rollback each get (production default: renameNodeTimeout,
// 2 minutes — see that const's doc comment). Test-only, and compiled only
// into tests (Task 13 re-review NI-2): a test can shrink the budget instead
// of waiting on the real default (fix round 2, N1's regression test), and no
// production caller can.
func WithRenameNodeTimeout(d time.Duration) Option {
	return func(n *NodeServer) { n.renameTimeoutOverride = d }
}
