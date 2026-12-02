package capwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// PlanStock is one OVH plan the operator watches (planCode from the public
// catalog API; label is what the alert prints). Codes are pure config — the
// verified example is RISE-S "25rises01-v1" (2026-07-23); never invent codes.
type PlanStock struct {
	PlanCode, Label string
}

// StockChecker pulls dedicated-server availability from OVH's unauthenticated
// public API to give a capacity alert its "can I even order a box right now"
// context. Any failure degrades to no-stock-lines: availability is context,
// never a trigger (spec risk 4).
type StockChecker struct {
	base              string
	plans             []PlanStock
	regionDatacenters map[string][]string
	client            *http.Client
	logf              func(string, ...any)
}

func NewStockChecker(base string, plans []PlanStock, regionDatacenters map[string][]string, client *http.Client, logf func(string, ...any)) *StockChecker {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	if base == "" {
		base = "https://eu.api.ovh.com/v1"
	}
	return &StockChecker{base: base, plans: plans, regionDatacenters: regionDatacenters, client: client, logf: logf}
}

func (s *StockChecker) Fetch(ctx context.Context, region string) string {
	dcs := s.regionDatacenters[region]
	if len(dcs) == 0 || len(s.plans) == 0 {
		return ""
	}
	want := map[string]bool{}
	for _, dc := range dcs {
		want[dc] = true
	}
	var lines []string
	for _, p := range s.plans {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			s.base+"/dedicated/server/datacenter/availabilities?planCode="+p.PlanCode, nil)
		if err != nil {
			s.logf("capwatch: ovh stock %s: %v", p.PlanCode, err)
			continue
		}
		resp, err := s.client.Do(req)
		if err != nil {
			s.logf("capwatch: ovh stock %s: %v", p.PlanCode, err)
			continue
		}
		var payload []struct {
			PlanCode    string `json:"planCode"`
			Datacenters []struct {
				Datacenter   string `json:"datacenter"`
				Availability string `json:"availability"`
			} `json:"datacenters"`
		}
		err = json.NewDecoder(resp.Body).Decode(&payload)
		resp.Body.Close()
		if err != nil || resp.StatusCode >= 300 {
			s.logf("capwatch: ovh stock %s: status %d err %v", p.PlanCode, resp.StatusCode, err)
			continue
		}
		for _, entry := range payload {
			for _, dc := range entry.Datacenters {
				if want[dc.Datacenter] {
					lines = append(lines, fmt.Sprintf("  %s @ %s: %s", p.Label, dc.Datacenter, dc.Availability))
				}
			}
		}
	}
	return strings.Join(lines, "\n")
}
