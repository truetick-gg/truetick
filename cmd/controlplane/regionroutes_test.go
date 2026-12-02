package main

import (
	"context"
	"testing"

	"mchost/internal/store"
)

type frCache struct{ servers []store.Server }

func (f frCache) ListServers(context.Context) ([]store.Server, error) { return f.servers, nil }

type frStore struct{ nodes []store.Node }

func (f frStore) ListNodes(context.Context) ([]store.Node, error) { return f.nodes, nil }

func TestRegionRouterFilters(t *testing.T) {
	rr := regionRouterImpl{
		cache: frCache{servers: []store.Server{
			{ID: "s1", Hostname: "a.eu", NodeID: "eu-1"},    // kept
			{ID: "s2", Hostname: "b.eu", NodeID: "eu-term"}, // node terminated → omit
			{ID: "s3", Hostname: "c.eu", NodeID: "eu-noip"}, // no public ip → omit
			{ID: "s4", Hostname: "d.na", NodeID: "na-1"},    // wrong region → omit
			{ID: "s5", Hostname: "e.eu", NodeID: "ghost"},   // node missing → omit
		}},
		st: frStore{nodes: []store.Node{
			{ID: "eu-1", Region: "eu", PublicIP: "1.1.1.1", State: "active"},
			{ID: "eu-term", Region: "eu", PublicIP: "2.2.2.2", State: "terminated"},
			{ID: "eu-noip", Region: "eu", PublicIP: "", State: "active"},
			{ID: "na-1", Region: "na", PublicIP: "3.3.3.3", State: "active"},
		}},
	}
	got, err := rr.RegionRoutes(context.Background(), "eu", 25575)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Hostname != "a.eu" || got[0].NodeAddr != "1.1.1.1:25575" {
		t.Fatalf("filter wrong: %+v", got)
	}
}
