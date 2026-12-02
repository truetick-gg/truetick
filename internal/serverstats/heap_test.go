package serverstats

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseHeapMetrics(t *testing.T) {
	body := []byte(`# HELP mchost_heap_used_bytes JVM heap bytes in use.
# TYPE mchost_heap_used_bytes gauge
mchost_heap_used_bytes 4.294967296E9
# TYPE mchost_heap_max_bytes gauge
mchost_heap_max_bytes 1.34217728E10
`)
	used, max, err := ParseHeapMetrics(body)
	if err != nil {
		t.Fatal(err)
	}
	if used != 4294967296 || max != 13421772800 {
		t.Fatalf("used=%d max=%d, want 4294967296 / 13421772800", used, max)
	}
}

func TestParseHeapMetricsMissingMetric(t *testing.T) {
	if _, _, err := ParseHeapMetrics([]byte("mchost_heap_used_bytes 1\n")); err == nil {
		t.Fatal("expected an error when max is absent — a half-read must not become a real sample")
	}
}

func TestParseHeapMetricsGarbage(t *testing.T) {
	if _, _, err := ParseHeapMetrics([]byte("<html>404</html>")); err == nil {
		t.Fatal("expected an error on non-metrics body")
	}
}

// Prometheus text format spells these literally, and the JMX exporter emits
// +Inf for an unbounded pool. Go's float64->uint64 conversion is
// implementation-defined for non-finite values, so an accepted +Inf renders in
// the panel as a nonsense cap ("heap cap 8388608.0 GB"). Treat them like the
// existing negative-value case: skip the line, so the "both gauges present"
// gate turns it into an honest error instead of a fake sample.
func TestParseHeapMetricsRejectsNonFinite(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"max=+Inf", "mchost_heap_used_bytes 1024\nmchost_heap_max_bytes +Inf\n"},
		{"max=Inf", "mchost_heap_used_bytes 1024\nmchost_heap_max_bytes Inf\n"},
		{"max=NaN", "mchost_heap_used_bytes 1024\nmchost_heap_max_bytes NaN\n"},
		{"used=+Inf", "mchost_heap_used_bytes +Inf\nmchost_heap_max_bytes 1024\n"},
		{"used=NaN", "mchost_heap_used_bytes NaN\nmchost_heap_max_bytes 1024\n"},
		{"max=-Inf", "mchost_heap_used_bytes 1024\nmchost_heap_max_bytes -Inf\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			used, max, err := ParseHeapMetrics([]byte(tc.body))
			if err == nil {
				t.Fatalf("non-finite gauge accepted: used=%d max=%d", used, max)
			}
		})
	}
}

// TestParseGCMetricsSumsAllCollectors: the JVM reports one series per
// collector (young + old). A diagnosis that reads only the first one
// understates GC, which is a number we would show a customer.
func TestParseGCMetricsSumsAllCollectors(t *testing.T) {
	body := []byte(`
# HELP jvm_gc_collection_seconds
jvm_gc_collection_seconds_count{gc="G1 Young Generation",} 57.0
jvm_gc_collection_seconds_sum{gc="G1 Young Generation",} 4.77
jvm_gc_collection_seconds_count{gc="G1 Old Generation",} 2.0
jvm_gc_collection_seconds_sum{gc="G1 Old Generation",} 0.23
`)
	got := ParseGCMetrics(body)
	if !got.Ok {
		t.Fatal("Ok=false on a body that carries GC series")
	}
	if got.Count != 59 {
		t.Fatalf("count = %d, want 59 (57 young + 2 old)", got.Count)
	}
	if math.Abs(got.Seconds-5.0) > 1e-9 {
		t.Fatalf("seconds = %v, want 5.0", got.Seconds)
	}
}

// TestParseGCMetricsAbsentIsNotZero: a body with no GC series must answer
// Ok=false. A zero would render as "GC 0% of wall" — an alibi we did not earn.
func TestParseGCMetricsAbsentIsNotZero(t *testing.T) {
	got := ParseGCMetrics([]byte("mchost_heap_used_bytes 123\n"))
	if got.Ok {
		t.Fatal("Ok=true with no GC series — an unmeasured zero would clear the platform")
	}
}

// TestParseGCMetricsPartialBodyIsNotOk: simulates a response truncated by
// heapBodyLimit (or otherwise cut) mid-collector — the count line for a
// collector arrived, but its paired sum line did not (or vice versa). Ok
// must independently require BOTH a sum line and a count line to have been
// seen at least once, the same way ParseHeapMetrics requires both
// haveUsed and haveMax — a lone count (or lone sum) is a half-read that
// must not look like a full measurement.
func TestParseGCMetricsPartialBodyIsNotOk(t *testing.T) {
	t.Run("count without sum", func(t *testing.T) {
		got := ParseGCMetrics([]byte(`jvm_gc_collection_seconds_count{gc="G1 Young Generation",} 57.0
`))
		if got.Ok {
			t.Fatalf("Ok=true with a count line but no sum line — a truncated read looks fully measured: %+v", got)
		}
	})
	t.Run("sum without count", func(t *testing.T) {
		got := ParseGCMetrics([]byte(`jvm_gc_collection_seconds_sum{gc="G1 Young Generation",} 4.77
`))
		if got.Ok {
			t.Fatalf("Ok=true with a sum line but no count line — a truncated read looks fully measured: %+v", got)
		}
	})
}

// TestHTTPGCSourceReadsBothCollectors: HTTPGCSource must be built exactly
// like HTTPHeapSource — same client, same body cap, same delegation to the
// parser — so a real exporter response (both collectors) comes back summed
// and Ok.
func TestHTTPGCSourceReadsBothCollectors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`
jvm_gc_collection_seconds_count{gc="G1 Young Generation",} 57.0
jvm_gc_collection_seconds_sum{gc="G1 Young Generation",} 4.77
jvm_gc_collection_seconds_count{gc="G1 Old Generation",} 2.0
jvm_gc_collection_seconds_sum{gc="G1 Old Generation",} 0.23
`))
	}))
	defer srv.Close()

	got, err := HTTPGCSource(time.Second)(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !got.Ok {
		t.Fatal("Ok=false on a response that carries GC series")
	}
	if got.Count != 59 {
		t.Fatalf("count = %d, want 59", got.Count)
	}
	if math.Abs(got.Seconds-5.0) > 1e-9 {
		t.Fatalf("seconds = %v, want 5.0", got.Seconds)
	}
}

// TestHTTPGCSourceAbsentIsNotZero: the same honesty invariant as the parser
// (TestParseGCMetricsAbsentIsNotZero) must survive the HTTP wrapper. A
// response with no GC series must never come back as a silent, "measured"
// zero GCReading — either an error, or Ok=false.
func TestHTTPGCSourceAbsentIsNotZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("mchost_heap_used_bytes 123\n"))
	}))
	defer srv.Close()

	got, err := HTTPGCSource(time.Second)(context.Background(), srv.URL)
	if err == nil && got.Ok {
		t.Fatalf("got a measured-looking reading with no GC series in the body: %+v", got)
	}
}

// TestHTTPGCSourceHTTPErrorIsNotZero: a non-200 status (or any transport
// failure) must come back as an error alongside the zero-value GCReading —
// never nil-error with a reading that looks measured. Mirrors
// HTTPHeapSource's status-code handling.
func TestHTTPGCSourceHTTPErrorIsNotZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	got, err := HTTPGCSource(time.Second)(context.Background(), srv.URL)
	if err == nil {
		t.Fatal("expected an error on http 500")
	}
	if got.Ok {
		t.Fatalf("got Ok=true alongside an error: %+v", got)
	}
}
