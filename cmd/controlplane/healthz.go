package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc/connectivity"
)

// healthzTimeout bounds one /healthz answer. The deploy gate curls this in a
// retry loop, so a stuck dependency must be reported as failed rather than
// waited on.
const healthzTimeout = 5 * time.Second

// healthProbe is one dependency check. fn must respect ctx: it is given a
// deadline and a probe that ignores it would hold the whole answer.
type healthProbe struct {
	name string
	fn   func(context.Context) error
}

// healthzHandler reports whether the process can actually serve: it runs every
// probe concurrently under one deadline and answers 200 only when all pass,
// 503 otherwise.
//
// Why this exists: the deploy job's last step used to be `docker compose ps`,
// which exits 0 even when a container is in a crash-loop — so a failed
// migration or a bad config still reported "✅ deploy success" and was only
// noticed by a cron on one box (audit 2026-08-27; the same shape as incident
// 2026-06-13). `curl -f` against this endpoint is what makes the job fail.
//
// The response body carries verdicts only, never the probe's error text: the
// endpoint is unauthenticated (the deploy has no API key at that point) and a
// driver error can quote the DSN. Details go to the log.
func healthzHandler(timeout time.Duration, probes []healthProbe) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		ctx, cancel := context.WithTimeout(req.Context(), timeout)
		defer cancel()

		results := make([]error, len(probes))
		var wg sync.WaitGroup
		for i, p := range probes {
			wg.Add(1)
			go func(i int, p healthProbe) {
				defer wg.Done()
				results[i] = p.fn(ctx)
			}(i, p)
		}
		wg.Wait()

		checks := make(map[string]string, len(probes))
		healthy := true
		for i, p := range probes {
			if err := results[i]; err != nil {
				checks[p.name] = "fail"
				healthy = false
				log.Printf("healthz: probe %s failed: %v", p.name, err)
				continue
			}
			checks[p.name] = "ok"
		}

		status := "ok"
		code := http.StatusOK
		if !healthy {
			status, code = "fail", http.StatusServiceUnavailable
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "checks": checks})
	}
}

// controlLinkProbe reports whether an agent still has a usable link to the
// control node. Idle counts as healthy: grpc parks a connection with no
// in-flight RPCs there, and the agent's traffic is bursty — treating Idle as
// broken would fail health on a quiet node.
func controlLinkProbe(state func() connectivity.State) healthProbe {
	return healthProbe{name: "control", fn: func(context.Context) error {
		if st := state(); st == connectivity.TransientFailure || st == connectivity.Shutdown {
			return fmt.Errorf("control link is %s", st)
		}
		return nil
	}}
}
