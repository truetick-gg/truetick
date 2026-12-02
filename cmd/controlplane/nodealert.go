package main

import "fmt"

// nodeStateAlert renders the operator page for a node's liveness transition.
//
// Until this existed the transition was a log line only (main.go's node-down
// ticker), so a node dropping out was first noticed as a customer ticket: its
// servers become unreachable and — correctly, but invisibly — stop being
// metered, since we do not charge for uptime we cannot verify.
func nodeStateAlert(nodeID, from, to, region string) (subject, body string) {
	where := nodeID
	if region != "" {
		where = fmt.Sprintf("%s (region %s)", nodeID, region)
	}

	if to == "down" {
		return fmt.Sprintf("🔴 node %s is DOWN", nodeID),
			fmt.Sprintf("Node %s missed its heartbeat window and was flipped %s→%s.\n\n"+
				"Impact: servers on this node are unreachable to their players and are no longer\n"+
				"being metered. CreateServer will not route here until it recovers.\n\n"+
				"Check: ssh to the box, `docker compose -f compose.agent.yml ps`, then\n"+
				"`curl -fsS http://127.0.0.1:8080/healthz`. Runbook: docs/ops/fleet.md.",
				where, from, to)
	}

	return fmt.Sprintf("🟢 node %s is back", nodeID),
		fmt.Sprintf("Node %s is heartbeating again and recovered %s→%s.\n\n"+
			"Its servers are reachable again and metering has resumed. Sleeping servers on it\n"+
			"can be woken by a join as usual.", where, from, to)
}
