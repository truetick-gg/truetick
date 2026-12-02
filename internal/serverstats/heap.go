package serverstats

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	heapUsedMetric       = "mchost_heap_used_bytes"
	heapMaxMetric        = "mchost_heap_max_bytes"
	gcSecondsSumMetric   = "jvm_gc_collection_seconds_sum"
	gcSecondsCountMetric = "jvm_gc_collection_seconds_count"
	// heapBodyLimit caps how much of the exporter's response we read. The
	// endpoint is NOT a two-gauge whitelist: the client library's built-in JVM
	// instrumentation rides along with our two gauges regardless of the config
	// (measured 39 families / 96 series = 10067 bytes on a minimal JVM,
	// 2026-07-25 — see assets/heap-exporter.yaml). A real game server has more
	// threads and pools, so more series; this cap is a safety bound against a
	// runaway/wrong endpoint, not a prediction of the body size.
	heapBodyLimit = 64 << 10
)

// HeapFunc reads the JVM heap gauges from a container's exporter endpoint.
// nil on the collector disables heap collection (e.g. in tests).
type HeapFunc func(ctx context.Context, url string) (usedBytes, maxBytes uint64, err error)

// ParseHeapMetrics extracts the two gauges from a Prometheus text body. Both
// must be present: a partial read must not become a real sample (a zero max
// would render as "0 GB cap" in the panel).
func ParseHeapMetrics(body []byte) (uint64, uint64, error) {
	var used, max uint64
	var haveUsed, haveMax bool
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rawVal, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(rawVal), 64)
		// +Inf/NaN are legal Prometheus text values (the exporter emits +Inf for
		// an unbounded pool), but uint64(±Inf)/uint64(NaN) is
		// implementation-defined in Go — an accepted +Inf would surface as a
		// nonsense "heap cap 8388608.0 GB" in the panel. Skipping the line makes
		// the "both gauges present" gate below turn it into an honest error.
		if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			continue
		}
		switch name {
		case heapUsedMetric:
			used, haveUsed = uint64(v), true
		case heapMaxMetric:
			max, haveMax = uint64(v), true
		}
	}
	if !haveUsed || !haveMax {
		return 0, 0, fmt.Errorf("heap metrics incomplete (used=%t max=%t)", haveUsed, haveMax)
	}
	return used, max, nil
}

// HTTPHeapSource returns a HeapFunc that GETs the exporter endpoint. The
// endpoint is loopback-published on the node, so the timeout is short: a slow
// or dead exporter must cost the tick nothing.
func HTTPHeapSource(timeout time.Duration) HeapFunc {
	client := &http.Client{Timeout: timeout}
	return func(ctx context.Context, url string) (uint64, uint64, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, 0, fmt.Errorf("heap exporter: http %d", resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, heapBodyLimit))
		if err != nil {
			return 0, 0, err
		}
		return ParseHeapMetrics(body)
	}
}

// GCReading is the cumulative JVM GC totals summed across every collector.
//
// Ok=false means the body carried no GC series at all. The caller records an
// absent block: "we did not measure GC" and "GC took no time" are opposite
// claims about whether the platform is in the clear.
type GCReading struct {
	Seconds float64
	Count   uint64
	Ok      bool
}

// ParseGCMetrics sums jvm_gc_collection_seconds_{sum,count} over all
// collectors. One series per collector (young and old at minimum), so reading
// only the first understates GC — and this number is shown to a customer.
func ParseGCMetrics(body []byte) GCReading {
	var out GCReading
	var haveSum, haveCount bool
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Split on the LAST space, not the first: unlike the label-less heap
		// gauges, a GC series carries a label set whose value can itself
		// contain spaces (gc="G1 Young Generation"). Cutting on the first
		// space lands inside the quoted value and the numeric parse below
		// fails, silently dropping the line.
		idx := strings.LastIndex(line, " ")
		if idx < 0 {
			continue
		}
		name, rawVal := line[:idx], line[idx+1:]
		v, err := strconv.ParseFloat(strings.TrimSpace(rawVal), 64)
		if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			continue
		}
		// Strip the label set: the metric name is everything before '{'.
		if i := strings.IndexByte(name, '{'); i >= 0 {
			name = name[:i]
		}
		switch name {
		case gcSecondsSumMetric:
			out.Seconds += v
			haveSum = true
		case gcSecondsCountMetric:
			out.Count += uint64(v)
			haveCount = true
		}
	}
	// Both a sum line and a count line must have been seen at least once —
	// same rule as ParseHeapMetrics' haveUsed/haveMax. A lone count (or lone
	// sum), e.g. from a body truncated by heapBodyLimit mid-collector, is a
	// half-read and must not report as a full measurement.
	out.Ok = haveSum && haveCount
	return out
}

// GCFunc reads the cumulative JVM GC totals from a container's exporter
// endpoint.
type GCFunc func(ctx context.Context, url string) (GCReading, error)

// HTTPGCSource returns a GCFunc that GETs the exporter endpoint. Same client,
// same timeout, same body cap, same error handling as HTTPHeapSource — it is
// the same :9404 endpoint read the same way; a second manner of reading it
// would drift from the first.
func HTTPGCSource(timeout time.Duration) GCFunc {
	client := &http.Client{Timeout: timeout}
	return func(ctx context.Context, url string) (GCReading, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return GCReading{}, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return GCReading{}, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return GCReading{}, fmt.Errorf("gc exporter: http %d", resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, heapBodyLimit))
		if err != nil {
			return GCReading{}, err
		}
		return ParseGCMetrics(body), nil
	}
}
