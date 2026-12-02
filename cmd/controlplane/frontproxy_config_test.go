package main

import "testing"

func TestValidateFrontproxyMode(t *testing.T) {
	base := config{
		Mode:          "frontproxy",
		Listen:        "0.0.0.0:25565",
		ClusterListen: "",
	}
	base.Cluster = clusterConfig{CACert: "ca.pem", Cert: "c.pem", Key: "k.pem", PeerEndpoint: "na.truetick.gg:9091"}
	base.Frontproxy = frontProxyConfig{Region: "eu", NodeEdgePort: 25575}

	if err := base.validateCluster(); err != nil {
		t.Fatalf("valid frontproxy config rejected: %v", err)
	}
	// Missing region → rejected.
	bad := base
	bad.Frontproxy.Region = ""
	if err := bad.validateCluster(); err == nil {
		t.Fatal("frontproxy without region should be rejected")
	}
	// Missing cluster certs → rejected.
	bad2 := base
	bad2.Cluster.CACert = ""
	if err := bad2.validateCluster(); err == nil {
		t.Fatal("frontproxy without cluster certs should be rejected")
	}
	// Missing peerEndpoint → rejected.
	bad3 := base
	bad3.Cluster.PeerEndpoint = ""
	if err := bad3.validateCluster(); err == nil {
		t.Fatal("frontproxy without peerEndpoint should be rejected")
	}
	// Missing listen → rejected.
	bad4 := base
	bad4.Listen = ""
	if err := bad4.validateCluster(); err == nil {
		t.Fatal("frontproxy without listen should be rejected")
	}
	// nodeEdgePort=0 → rejected.
	bad5 := base
	bad5.Frontproxy.NodeEdgePort = 0
	if err := bad5.validateCluster(); err == nil {
		t.Fatal("frontproxy with nodeEdgePort=0 should be rejected")
	}
}
