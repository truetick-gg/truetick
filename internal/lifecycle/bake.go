package lifecycle

import (
	"context"
	"errors"
	"log"
	"math"
	"time"
)

// ActivityChecker reports whether a server has live player connections
// (satisfied by *idle.Monitor).
type ActivityChecker interface {
	Active(id string) bool
}

// bakeBackoff tracks consecutive bake failures per server so a permanently
// broken first boot (each attempt blocks the reconcile goroutine for up to
// startTimeout) retries with exponential backoff instead of every tick.
type bakeBackoff struct {
	failures int
	until    time.Time
}

// maxBakeBackoff caps the exponential retry delay for failing bakes.
const maxBakeBackoff = 30 * time.Minute

// bakeSkip reports whether the server is inside its failure backoff window.
func (c *controller) bakeSkip(id string, now time.Time) bool {
	c.bakeMu.Lock()
	defer c.bakeMu.Unlock()
	b, ok := c.bakeFails[id]
	return ok && now.Before(b.until)
}

// bakeFailed records a bake failure: 2^(failures-1) minutes, capped at 30 min.
func (c *controller) bakeFailed(id string, now time.Time) {
	c.bakeMu.Lock()
	defer c.bakeMu.Unlock()
	b, ok := c.bakeFails[id]
	if !ok {
		b = &bakeBackoff{}
		c.bakeFails[id] = b
	}
	b.failures++
	delay := maxBakeBackoff
	if b.failures <= 5 { // 2^5 min = 32 min already exceeds the cap
		delay = min(time.Duration(1<<(b.failures-1))*time.Minute, maxBakeBackoff)
	}
	b.until = now.Add(delay)
	log.Printf("bake: server %s: %d consecutive failure(s), backing off %v", id, b.failures, delay)
}

// bakeSucceeded clears the failure backoff after a successful boot.
func (c *controller) bakeSucceeded(id string) {
	c.bakeMu.Lock()
	defer c.bakeMu.Unlock()
	delete(c.bakeFails, id)
}

// BakeNext pre-bakes at most ONE unbaked hibernated server (ADR-0018): boot it
// through the normal EnsureRunning path (capacity admission, readiness probe)
// and hibernate it back unless a player joined meanwhile. Serial by design —
// world generation is CPU-heavy and parallel bakes would degrade active
// servers. Returns true if a bake completed.
//
// Low priority: with ≤1 free whole slot the bake is deferred so the last slot
// stays available for a real player's wake. Capacity failures — either budget,
// ErrNodeAtCapacity (paid) or ErrFreePoolBusy (free pool) — are retried on the
// next tick (cheap, no backoff); other failures back off exponentially per
// server (baked_at stays NULL until a boot succeeds).
func (c *controller) BakeNext(ctx context.Context, servers []ServerRecord, act ActivityChecker) bool {
	for _, s := range servers {
		if s.Baked || s.State != StateHibernated {
			continue
		}
		if c.bakeSkip(s.ID, time.Now()) {
			continue // crash-looping first boot — let other servers bake
		}
		if c.cfg.BalanceOK != nil && !c.cfg.BalanceOK(s.AccountID) {
			continue // unfunded — don't spend disk/CPU baking it (ADR-0020)
		}
		if c.cfg.EmailVerifiedOK != nil && !c.cfg.EmailVerifiedOK(s.AccountID) {
			continue // unverified — don't spend disk/CPU baking it (ADR-0020 layer 2)
		}
		if s.QuotaExceeded {
			continue // over disk quota — don't bake until the owner frees space (ADR-0020 layer 3)
		}
		snap := c.CapacitySnapshot()
		if free := math.Floor((snap.CoresUsable - snap.CoresUsed) / snap.CpusPerServer); free <= 1 {
			log.Printf("bake: server %s: deferred, only %.0f free slot(s)", s.ID, free)
			return false
		}
		if c.cfg.BakeAuthorize != nil {
			if err := c.cfg.BakeAuthorize(ctx, s.ID); err != nil {
				log.Printf("bake: server %s: wake not authorized (pre-check: %v) — skipping", s.ID, err)
				continue // gated (unfunded/unverified/quota) or control unreachable — not a failure
			}
		}
		log.Printf("bake: server %s: first boot (jar + world gen)", s.ID)
		if _, err := c.EnsureRunning(ctx, s.ID); err != nil {
			switch {
			case errors.Is(err, ErrNodeAtCapacity), errors.Is(err, ErrFreePoolBusy):
				log.Printf("bake: server %s: %v (retry next tick)", s.ID, err)
				return false
			case errors.Is(err, ErrInsufficientBalance), errors.Is(err, ErrEmailNotVerified),
				errors.Is(err, ErrOverQuota), errors.Is(err, ErrAuthorizeWakeUnavailable),
				errors.Is(err, ErrFreeGrantExhausted), errors.Is(err, ErrSpendCapReached),
				errors.Is(err, ErrAccountFrozen), errors.Is(err, ErrServerMoving):
				// Authorize-then-PreStart race (agent): the gate closed between the
				// BakeAuthorize check and the boot. A denial is not a failure — no
				// backoff, try the next candidate; this one retries when the gate opens.
				// ErrServerMoving (task 5 review finding 6) belongs here too: its
				// own doc comment promises every wake path, including bake,
				// refuses without side effects while a move is in flight — retry
				// as soon as the move ends, same as every other gate above.
				log.Printf("bake: server %s: wake not authorized after start attempt (%v) — skipping", s.ID, err)
				continue
			default:
				log.Printf("bake: server %s: %v", s.ID, err)
				c.bakeFailed(s.ID, time.Now())
				return false
			}
		}
		c.bakeSucceeded(s.ID)
		if act.Active(s.ID) {
			log.Printf("bake: server %s: player joined during bake — leaving running", s.ID)
			return true
		}
		if err := c.Hibernate(ctx, s.ID); err != nil {
			log.Printf("bake: server %s: hibernate after bake: %v", s.ID, err)
			return true // baked either way; reconcile/idle will settle the state
		}
		log.Printf("bake: server %s: baked, hibernated warm", s.ID)
		return true
	}
	return false
}
