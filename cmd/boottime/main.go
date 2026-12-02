// Command boottime measures Paper cold boot time: for N iterations it stops the
// container, starts it, and times until the MC status-ping reports ready.
package main

import (
	"context"
	"flag"
	"log"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/metrics"
)

// runBenchmark times `start -> ready` over n iterations using the given engine/prober.
func runBenchmark(ctx context.Context, eng lifecycle.Engine, probe lifecycle.Prober,
	container, addr string, n int, poll, timeout time.Duration) *metrics.Recorder {
	rec := metrics.New()
	for i := 0; i < n; i++ {
		_ = eng.Stop(ctx, container) // ensure hibernated before timing a cold start
		start := time.Now()
		if err := eng.Start(ctx, container); err != nil {
			rec.RecordWake(container, 0, metrics.OutcomeStartFail)
			continue
		}
		deadline := time.Now().Add(timeout)
		ready := false
		for time.Now().Before(deadline) {
			if probe.Ready(ctx, addr, false) {
				ready = true
				break
			}
			time.Sleep(poll)
		}
		if ready {
			rec.RecordWake(container, time.Since(start), metrics.OutcomeJoined)
		} else {
			rec.RecordWake(container, 0, metrics.OutcomeClientTimeout)
		}
	}
	return rec
}

func main() {
	container := flag.String("container", "mc_s1", "docker container name")
	addr := flag.String("addr", "127.0.0.1:25575", "MC server host:port")
	n := flag.Int("n", 5, "iterations")
	timeout := flag.Duration("timeout", 120*time.Second, "per-boot readiness timeout")
	poll := flag.Duration("poll", 500*time.Millisecond, "readiness poll interval")
	flag.Parse()

	eng, err := lifecycle.NewDockerEngine()
	if err != nil {
		log.Fatalf("docker engine: %v", err)
	}
	probe := lifecycle.NewMCStatusProber(2 * time.Second)
	rec := runBenchmark(context.Background(), eng, probe, *container, *addr, *n, *poll, *timeout)

	p50, p95 := rec.Percentiles()
	log.Printf("boottime: n=%d success=%.0f%% p50=%v p95=%v", *n, rec.SuccessRate()*100, p50, p95)
}
