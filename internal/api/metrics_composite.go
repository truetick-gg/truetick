package api

import "mchost/internal/serverstats"

// metricsSource is the minimal interface satisfied by both
// *serverstats.Collector (local) and *clustersvc.StatsCache (remote push-cache).
// Defined here to avoid an import cycle — both concrete types satisfy it
// structurally; the Metrics interface above is identical in shape.
type metricsSource interface {
	Latest(id string) (serverstats.Sample, bool)
	Series(id string) []serverstats.Sample
}

// CompositeMetrics routes panel reads to the correct metrics source based on
// which data-plane node owns the server:
//   - local node → local *serverstats.Collector (RCON-polled, real TPS)
//   - remote node → *clustersvc.StatsCache (push-cache from agent ReportStats)
//   - unknown node (nodeOf returns !ok) → local collector (returns false for
//     non-running servers — honest empty, no fabricated data)
//
// CompositeMetrics satisfies the api.Metrics interface.
type CompositeMetrics struct {
	local       metricsSource
	push        metricsSource
	nodeOf      func(id string) (string, bool)
	localNodeID string
}

// NewCompositeMetrics constructs a CompositeMetrics. local is the local-node
// collector, push is the remote push-cache, nodeOf resolves a server id to its
// assigned node id, and localNodeID identifies this control-plane's own node.
func NewCompositeMetrics(local, push metricsSource, nodeOf func(string) (string, bool), localNodeID string) *CompositeMetrics {
	return &CompositeMetrics{
		local:       local,
		push:        push,
		nodeOf:      nodeOf,
		localNodeID: localNodeID,
	}
}

// Latest returns the most recent TPS sample for serverID. Routing: if the
// server's node is unknown or is the local node, use the local collector;
// otherwise use the remote push-cache. The zero-value Sample with ok=false is
// returned whenever the chosen source has no fresh data.
func (c *CompositeMetrics) Latest(id string) (serverstats.Sample, bool) {
	nodeID, ok := c.nodeOf(id)
	if !ok || nodeID == c.localNodeID {
		return c.local.Latest(id)
	}
	return c.push.Latest(id)
}

// Series returns the history ring for serverID, routed by the same logic as
// Latest. Returns nil (not an error) when no samples are available.
func (c *CompositeMetrics) Series(id string) []serverstats.Sample {
	nodeID, ok := c.nodeOf(id)
	if !ok || nodeID == c.localNodeID {
		return c.local.Series(id)
	}
	return c.push.Series(id)
}
