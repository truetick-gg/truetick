package proxy

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
)

// Texts a stranger joining someone else's server may read. The owner-action
// group deliberately says nothing about WHICH gate refused (wallet, email,
// quota, suspension): that is the owner's business, and the owner's panel
// already shows it (wallet start hint, VerifyBanner, QuotaStatus,
// SuspendedBanner).
const (
	wantLatched     = "This server failed to start. Its owner can see why in the panel."
	wantOwnerAction = "This server can't start right now. Its owner needs to act in the panel."
	wantCapacity    = "This server's machine is full right now. Try again later."
	wantLowDisk     = "This server's machine is low on disk space right now. Try again later."
	wantDefault     = "This server is currently unavailable. Try again shortly."
)

// TestDenyMessagePerSentinel pins the kick text for every wake-refusal
// sentinel the edge can receive (edgesvc.denyReasonForErr → edge.go's
// reasonToSentinel), plus the generic fallback.
func TestDenyMessagePerSentinel(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"latched", lifecycle.ErrStartFailedLatched, wantLatched},
		{"cooldown", lifecycle.ErrStartCoolingDown, "This server is recovering from a failed start. Try again in a few minutes."},
		{"balance", lifecycle.ErrInsufficientBalance, wantOwnerAction},
		{"email", lifecycle.ErrEmailNotVerified, wantOwnerAction},
		{"quota", lifecycle.ErrOverQuota, wantOwnerAction},
		{"frozen", lifecycle.ErrAccountFrozen, wantOwnerAction},
		{"capacity", lifecycle.ErrNodeAtCapacity, wantCapacity},
		{"low_disk", lifecycle.ErrNodeLowOnDisk, wantLowDisk},
		{"free_grant", lifecycle.ErrFreeGrantExhausted, "Free hours used up for this month. They reset on the 1st, or the owner can switch the server to a paid plan in the panel."},
		{"free_pool", lifecycle.ErrFreePoolBusy, "Free pool is busy right now. Try again in a bit."},
		{"spend_cap", lifecycle.ErrSpendCapReached, "Monthly spend cap reached. The owner can raise it, or the server wakes on the 1st."},
		{"wake_off", lifecycle.ErrWakeOnJoinDisabled, manualWakeOffMsg},
		{"moving", lifecycle.ErrServerMoving, "This server is being moved or renamed. Try again shortly."},
		// The agent wraps its PreStart refusal ("pre-start %q: %w"): the
		// sentinel must still be recognized through the wrap.
		{"wrapped frozen", fmt.Errorf("pre-start %q: %w", "s1", lifecycle.ErrAccountFrozen), wantOwnerAction},
		{"unknown", errors.New("rpc error: code = Unavailable"), wantDefault},
		{"authorize unavailable", lifecycle.ErrAuthorizeWakeUnavailable, wantDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WakeDenyMessage(tc.err); got != tc.want {
				t.Fatalf("WakeDenyMessage(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// The latch used to claim "The owner has been notified." Nothing notifies an
// owner on an agent node, and on the control node only a Discord webhook the
// owner set up does — so no kick text may claim a notification.
func TestDenyMessagesNeverClaimANotification(t *testing.T) {
	for _, err := range allDenySentinels() {
		if msg := WakeDenyMessage(err); strings.Contains(strings.ToLower(msg), "notified") {
			t.Fatalf("WakeDenyMessage(%v) = %q claims a notification nothing sends", err, msg)
		}
	}
}

// A refusal only the owner can fix must not tell the player to keep retrying,
// and must not tell a stranger what is wrong with the owner's account.
func TestOwnerActionTextHidesTheReasonAndTheRetry(t *testing.T) {
	for _, err := range []error{
		lifecycle.ErrInsufficientBalance, lifecycle.ErrEmailNotVerified,
		lifecycle.ErrOverQuota, lifecycle.ErrAccountFrozen, lifecycle.ErrStartFailedLatched,
	} {
		msg := strings.ToLower(WakeDenyMessage(err))
		for _, leak := range []string{"balance", "wallet", "top up", "pay", "email", "quota", "disk", "suspend", "frozen", "try again"} {
			if strings.Contains(msg, leak) {
				t.Errorf("WakeDenyMessage(%v) = %q contains %q", err, msg, leak)
			}
		}
	}
}

// The capacity kick said "Its owner can move it from the panel." Both panel
// move paths — the in-region offer and Settings > Region — refuse every
// server moveBlockerRefusal blocks (a per-server database, a network member,
// an external backend port, mid-install; every network-port target is one of
// those), refuse inside the move cooldowns, and find nothing when no node has
// room. The edge knows none of that about the server, so the kick promises no
// move at all; the panel shows the move offer wherever one exists.
func TestCapacityTextMakesNoMoveClaim(t *testing.T) {
	msg := WakeDenyMessage(lifecycle.ErrNodeAtCapacity)
	if strings.Contains(strings.ToLower(msg), "move") {
		t.Fatalf("capacity kick %q claims a move the edge cannot know is possible", msg)
	}
}

// Hard rule 5: no invented numbers in the new texts.
func TestNewDenyTextsCarryNoNumbers(t *testing.T) {
	for _, msg := range []string{wantLatched, wantOwnerAction, wantCapacity, wantLowDisk} {
		if strings.ContainsAny(msg, "0123456789") {
			t.Fatalf("%q contains a digit", msg)
		}
	}
}

func allDenySentinels() []error {
	return []error{
		lifecycle.ErrStartFailedLatched, lifecycle.ErrStartCoolingDown,
		lifecycle.ErrInsufficientBalance, lifecycle.ErrEmailNotVerified,
		lifecycle.ErrOverQuota, lifecycle.ErrAccountFrozen,
		lifecycle.ErrNodeAtCapacity, lifecycle.ErrNodeLowOnDisk,
		lifecycle.ErrFreeGrantExhausted, lifecycle.ErrFreePoolBusy,
		lifecycle.ErrSpendCapReached, lifecycle.ErrWakeOnJoinDisabled,
		lifecycle.ErrServerMoving, lifecycle.ErrAuthorizeWakeUnavailable,
		errors.New("anything else"),
	}
}
