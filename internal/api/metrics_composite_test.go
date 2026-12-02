package api

import (
	"testing"

	"mchost/internal/serverstats"
)

func TestCompositeMetricsRoutesByNode(t *testing.T) {
	// fakeMetrics is defined in metrics_test.go; m map backs Latest per-id.
	local := &fakeMetrics{m: map[string]serverstats.Sample{"na1": {TPS: 20}}}
	push := &fakeMetrics{m: map[string]serverstats.Sample{"eu1": {TPS: 19}}}
	cm := NewCompositeMetrics(local, push, func(id string) (string, bool) {
		if id == "eu1" {
			return "eu-1", true
		}
		return "na-1", true
	}, "na-1")
	if s, ok := cm.Latest("na1"); !ok || s.TPS != 20 {
		t.Fatal("local route")
	}
	if s, ok := cm.Latest("eu1"); !ok || s.TPS != 19 {
		t.Fatal("remote route")
	}
}

func TestCompositeMetricsDefaultsToLocalOnUnknownID(t *testing.T) {
	// nodeOf returns !ok → should fall through to local
	local := &fakeMetrics{m: map[string]serverstats.Sample{"x": {TPS: 18}}}
	push := &fakeMetrics{m: map[string]serverstats.Sample{}}
	cm := NewCompositeMetrics(local, push, func(id string) (string, bool) {
		return "", false
	}, "na-1")
	// "ghost" not in local → !ok
	if _, ok := cm.Latest("ghost"); ok {
		t.Fatal("unknown id should return !ok")
	}
	// "x" is in local → ok with correct TPS
	if s, ok := cm.Latest("x"); !ok || s.TPS != 18 {
		t.Fatal("unknown-node id should fall through to local")
	}
}

func TestCompositeMetricsSeriesRoutesByNode(t *testing.T) {
	localSeries := []serverstats.Sample{{TPS: 20}, {TPS: 19}}
	remoteSeries := []serverstats.Sample{{TPS: 17}, {TPS: 16}}
	local := &fakeMetrics{
		m:      map[string]serverstats.Sample{},
		series: localSeries,
	}
	push := &fakeMetrics{
		m:      map[string]serverstats.Sample{},
		series: remoteSeries,
	}
	// For Series routing we need per-id series; fakeMetrics.Series ignores id and
	// returns the fixed series slice, so we test the routing direction only: local
	// id → local.Series, remote id → push.Series.
	cm := NewCompositeMetrics(local, push, func(id string) (string, bool) {
		if id == "eu1" {
			return "eu-1", true
		}
		return "na-1", true
	}, "na-1")
	if got := cm.Series("na1"); len(got) != 2 || got[0].TPS != 20 {
		t.Fatalf("local Series: got %v", got)
	}
	if got := cm.Series("eu1"); len(got) != 2 || got[0].TPS != 17 {
		t.Fatalf("remote Series: got %v", got)
	}
}
