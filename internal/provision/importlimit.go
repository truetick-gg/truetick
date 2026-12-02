package provision

import "sync"

// ImportLimiter admits world-import uploads: at most one in flight per account,
// and at most Max total across the node (a backstop against many accounts
// spooling 512MB at once). Acquire is non-blocking.
type ImportLimiter struct {
	mu      sync.Mutex
	perAcct map[string]bool
	global  int
	Max     int
}

func NewImportLimiter(max int) *ImportLimiter {
	return &ImportLimiter{perAcct: map[string]bool{}, Max: max}
}

// Acquire reserves a slot for acct. Returns (true,"") on success; (false,reason)
// when the account already has an import running ("account") or the global cap
// is hit ("global").
func (l *ImportLimiter) Acquire(acct string) (bool, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perAcct[acct] {
		return false, "account"
	}
	if l.global >= l.Max {
		return false, "global"
	}
	l.perAcct[acct] = true
	l.global++
	return true, ""
}

func (l *ImportLimiter) Release(acct string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perAcct[acct] {
		delete(l.perAcct, acct)
		l.global--
	}
}
