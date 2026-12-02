package main

import (
	"context"
	"log"
	"net"
	"time"

	"google.golang.org/grpc"

	"mchost/internal/cluster"
	"mchost/internal/frontproxy"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// runFrontProxy serves the per-region front-proxy: it fetches the region route
// map from control over mTLS, refreshes a local RouteTable on a ticker, and
// L4-routes players to the node currently hosting their server.
func runFrontProxy(ctx context.Context, cfg config) error {
	log.Printf("frontproxy: starting region=%s listen=%s peer=%s", cfg.Frontproxy.Region, cfg.Listen, cfg.Cluster.PeerEndpoint)

	peerName := cfg.Cluster.PeerServerName
	if peerName == "" {
		host, _, err := net.SplitHostPort(cfg.Cluster.PeerEndpoint)
		if err != nil {
			return err
		}
		peerName = host
	}
	creds, err := cluster.ClientCreds(cfg.Cluster.CACert, cfg.Cluster.Cert, cfg.Cluster.Key, peerName)
	if err != nil {
		return err
	}
	conn, err := grpc.NewClient(cfg.Cluster.PeerEndpoint,
		grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(cluster.MaxMsgBytes),
			grpc.MaxCallSendMsgSize(cluster.MaxMsgBytes),
		),
	)
	if err != nil {
		return err
	}
	defer conn.Close()
	control := clusterv1.NewControlServiceClient(conn)

	table := frontproxy.NewRouteTable()
	fetch := func(fctx context.Context) (map[string]string, error) {
		resp, err := control.GetRegionRoutes(fctx, &clusterv1.RegionRoutesRequest{
			Region:       cfg.Frontproxy.Region,
			NodeEdgePort: int32(cfg.Frontproxy.NodeEdgePort),
		})
		if err != nil {
			return nil, err
		}
		m := make(map[string]string, len(resp.Routes))
		for _, r := range resp.Routes {
			m[r.Hostname] = r.NodeAddr
		}
		return m, nil
	}

	doRefresh := func() {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := table.Refresh(rctx, fetch); err != nil {
			log.Printf("frontproxy: route refresh: %v", err)
		}
	}
	doRefresh() // initial; non-fatal — table stays empty until the first success

	refresh := cfg.Frontproxy.RefreshInterval.Duration
	if refresh <= 0 {
		refresh = 5 * time.Second
	}
	go func() {
		t := time.NewTicker(refresh)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				doRefresh()
			}
		}
	}()

	dialTO := cfg.Frontproxy.DialTimeout.Duration
	if dialTO <= 0 {
		dialTO = 5 * time.Second
	}
	hsTO := cfg.Frontproxy.HandshakeTimeout.Duration
	if hsTO <= 0 {
		hsTO = 5 * time.Second
	}
	p := frontproxy.New(table, dialTO, hsTO)
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Printf("frontproxy: serving on %s (region %s)", cfg.Listen, cfg.Frontproxy.Region)
	go func() { <-ctx.Done(); _ = ln.Close() }()
	return p.Serve(ln)
}
