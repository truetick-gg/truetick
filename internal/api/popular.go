package api

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"
)

// popularSource is the store subset the badge needs.
type popularSource interface {
	PopularModProjects(ctx context.Context, minServers int64) ([]string, error)
}

// popularMods caches the set of catalog project ids installed on at least
// minServers distinct servers, refreshing lazily on read.
//
// Lazy-on-read rather than a background ticker: the aggregate runs over a few
// hundred rows, only the control node serves this RPC, and a ticker would need
// its own lifecycle wiring for a number whose freshness decides nothing.
type popularMods struct {
	src        popularSource
	minServers int64
	ttl        time.Duration
	now        func() time.Time

	mu      sync.Mutex
	set     map[string]bool
	fetched time.Time
	filled  bool
}

func newPopularMods(src popularSource, minServers int64, ttl time.Duration) *popularMods {
	return &popularMods{
		src: src, minServers: minServers, ttl: ttl, now: time.Now,
		set: map[string]bool{},
	}
}

// popularSetTimeout bounds the store call Set makes. Set holds p.mu for the
// whole call (see below), so an unbounded query would stall every concurrent
// caller queued behind it, not just the one that hit the slow query — a
// caller-supplied ctx with no deadline (true for the panel request path; the
// public API has no path here at all, since BrowseProjects, Set's only
// production caller, is denied to ttk_ keys via keyDenied in scopes.go) offers
// no protection on its own. 2s is generous for an aggregate over a few
// hundred rows (see internal/store PopularModProjects).
const popularSetTimeout = 2 * time.Second

// Set returns the current membership set. It never returns nil and never
// returns an error: the badge is decoration, and a database hiccup must degrade
// to "no badge" rather than fail the search it rides on. On failure the last
// good set is kept — blanking every badge because one query lost the race would
// read as "nobody uses this" to the customer.
func (p *popularMods) Set(ctx context.Context) map[string]bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.filled && p.now().Sub(p.fetched) < p.ttl {
		return p.set
	}
	qctx, cancel := context.WithTimeout(ctx, popularSetTimeout)
	ids, err := p.src.PopularModProjects(qctx, p.minServers)
	cancel()
	if err != nil {
		log.Printf("popularMods: %v", err)
		if errors.Is(err, context.Canceled) {
			// ctx is the RPC context, and cp() in the panel aborts its fetch on
			// AbortSignal.timeout — grpc-gateway propagates that HTTP
			// cancellation straight into this ctx. One caller navigating away is
			// not a database failure, so unlike the branch below it must not get
			// negative-cached: leave fetched/filled untouched so the very next
			// call, even one still inside the TTL, tries upstream again instead
			// of serving a "failure" that was never the query's fault.
			return p.set
		}
		// Stamp the failure as an answer for one TTL, exactly like a success.
		// Without this, every caller that queues up behind the held mutex during
		// an outage re-issues the same query against whatever is already
		// failing or slow — a retry storm with no negative caching. The cost is
		// deliberate and worth writing down: after a failure at cold start,
		// badges stay absent for a full TTL even once the database has already
		// recovered. That is the right trade for a badge whose honest default
		// is already "absent" — but recovery is then not instant, and that is a
		// choice, not an oversight.
		p.fetched = p.now()
		p.filled = true
		return p.set
	}
	next := make(map[string]bool, len(ids))
	for _, id := range ids {
		next[id] = true
	}
	p.set = next
	p.fetched = p.now()
	p.filled = true
	return p.set
}
