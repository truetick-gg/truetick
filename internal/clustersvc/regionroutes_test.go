package clustersvc

import (
	"context"
	"testing"

	clusterv1 "mchost/internal/genpb/cluster/v1"
)

type fakeRegionRouter struct{ routes []RegionRoute }

func (f *fakeRegionRouter) RegionRoutes(_ context.Context, _ string, _ int) ([]RegionRoute, error) {
	return f.routes, nil
}

// newControlServerForRoutesTest builds a ControlServer with the fake RegionRouter
// and nils/zero-values for all other deps (the GetRegionRoutes handler does not
// touch gates, nodes, sink, src, or statsCache).
func newControlServerForRoutesTest(t *testing.T, rr RegionRouter) *ControlServer {
	t.Helper()
	return NewControlServer(nil, nil, nil, nil, nil, nil, rr)
}

func TestGetRegionRoutes(t *testing.T) {
	rr := &fakeRegionRouter{routes: []RegionRoute{
		{Hostname: "a.eu.truetick.gg", NodeAddr: "1.2.3.4:25575"},
		{Hostname: "b.eu.truetick.gg", NodeAddr: "5.6.7.8:25575"},
	}}
	srv := newControlServerForRoutesTest(t, rr)

	resp, err := srv.GetRegionRoutes(context.Background(), &clusterv1.RegionRoutesRequest{Region: "eu", NodeEdgePort: 25575})
	if err != nil {
		t.Fatalf("GetRegionRoutes: %v", err)
	}
	if len(resp.Routes) != 2 || resp.Routes[0].Hostname != "a.eu.truetick.gg" || resp.Routes[0].NodeAddr != "1.2.3.4:25575" {
		t.Fatalf("routes wrong: %+v", resp.Routes)
	}
}
