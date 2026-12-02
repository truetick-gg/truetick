package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"mchost/internal/cluster"
)

// certWatchInterval is how often the leaf's expiry is re-checked. Daily is
// plenty against a 30-day warning window, and the first check runs immediately
// at startup so a deploy surfaces an already-close date right away.
const certWatchInterval = 24 * time.Hour

// watchLeafExpiry pages the operator as the node's cluster leaf approaches its
// NotAfter. Nothing renews these certificates: rotation is a manual script the
// repo tells you to "re-run on a schedule", and no schedule exists anywhere in
// the repo (audit 2026-08-27). When a leaf expires the mTLS handshake fails,
// the node is flipped to "down", and its customers' servers stop being managed
// and metered — with the first signal being a support ticket.
//
// This does not renew anything; it removes the "silently" from that failure.
// Automatic renewal needs its own design (the bootstrap channel already exists)
// and is tracked separately.
func watchLeafExpiry(ctx context.Context, nodeID, certFile string, notify func(subject, body string)) {
	check := func() {
		notAfter, err := cluster.LeafNotAfter(certFile)
		if err != nil {
			// Fail loud but do not page: an unreadable path is a config problem,
			// and paging on it every day would train the operator to ignore this
			// alert before a real expiry arrives.
			log.Printf("certwatch: %v", err)
			return
		}
		level := cluster.CertExpiryVerdict(notAfter, time.Now())
		days := int(time.Until(notAfter).Hours() / 24)
		log.Printf("certwatch: node %s leaf expires %s (%d days, %s)",
			nodeID, notAfter.Format("2006-01-02"), days, level)

		if level == cluster.CertExpiryOK {
			return
		}
		subject := fmt.Sprintf("🟠 cluster cert for %s expires in %d days", nodeID, days)
		if level >= cluster.CertExpiryCritical {
			subject = fmt.Sprintf("🔴 cluster cert for %s expires in %d days", nodeID, days)
		}
		if level == cluster.CertExpiryExpired {
			subject = fmt.Sprintf("🔴 cluster cert for %s HAS EXPIRED", nodeID)
		}
		notify(subject, fmt.Sprintf(
			"Leaf %s (node %s) is valid until %s.\n\n"+
				"When it expires the mTLS handshake to control fails, the node flips to\n"+
				"\"down\", and its servers stop being managed and metered — customers lose\n"+
				"access with no other warning.\n\n"+
				"Rotate with scripts/rotate-cluster-certs.sh, then restart the agent.\n"+
				"Runbook: docs/ops/fleet.md.",
			certFile, nodeID, notAfter.Format("2006-01-02")))
	}

	check()
	go func() {
		t := time.NewTicker(certWatchInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				check()
			}
		}
	}()
}
