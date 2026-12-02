package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// heapAgentsDir is the node directory the runbook (docs/ops/deploy.md §4i)
// tells the operator to create for the JMX exporter jar + config.
const heapAgentsDir = "/srv/mchost/agents"

type composeFile struct {
	Services map[string]struct {
		Volumes []string `yaml:"volumes"`
	} `yaml:"services"`
}

// TestHeapAgentDirIsMountedSamePathIntoEveryProvisioningService pins the one
// requirement that makes this whole feature work — or, done wrong, breaks the
// fleet.
//
// The provisioner uses the SAME config string twice:
//
//	os.Stat(c.AgentJar)                    — resolved INSIDE the control-plane
//	                                         /agent container (provision.go)
//	spec.ROMounts[0].HostPath = dir(jar)   — resolved on the HOST by dockerd
//
// Two consequences, in order of severity:
//
//  1. If the node's agents dir is not mounted into the control-plane/agent
//     container at all, os.Stat returns ENOENT on every provision, heapAgent
//     returns (nil, 0), and the feature is silently inert on every real node —
//     which it was until this test existed, because compose mounted docker.sock,
//     data, backups, cluster certs and the config file, but never the agents dir
//     the runbook creates.
//
//  2. If it is mounted at a DIFFERENT container path, that is WORSE than not
//     mounting it: the preflight passes (the files exist at the container path),
//     the -javaagent flag is added, and dockerd then resolves the HOST path —
//     which does not exist, so it silently creates an empty directory. The jar
//     is absent at JVM startup, and a missing javaagent aborts JVM startup
//     (Agent_OnLoad failure, exit 1) — every game container that restarts after
//     that fails to boot, fleet-wide.
//
// Hence: same path inside and out, exactly like /srv/mchost/data, and read-only.
func TestHeapAgentDirIsMountedSamePathIntoEveryProvisioningService(t *testing.T) {
	for _, tc := range []struct{ file, service string }{
		{"compose.prod.yml", "controlplane"}, // control node (NA)
		{"compose.agent.yml", "agent"},       // agent nodes (EU, na-2)
	} {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			var cf composeFile
			if err := yaml.Unmarshal(raw, &cf); err != nil {
				t.Fatal(err)
			}
			svc, ok := cf.Services[tc.service]
			if !ok {
				t.Fatalf("%s has no %q service", tc.file, tc.service)
			}
			found := false
			for _, v := range svc.Volumes {
				// strip an inline "# comment" tail, then split host:container[:mode]
				spec := strings.TrimSpace(strings.SplitN(v, "#", 2)[0])
				parts := strings.Split(spec, ":")
				if len(parts) < 2 || parts[0] != heapAgentsDir {
					continue
				}
				found = true
				if parts[1] != heapAgentsDir {
					t.Errorf("%s/%s mounts %s at container path %q — must be the SAME path inside and out, or the preflight passes while dockerd resolves a host path that does not exist (empty dir, missing jar, JVM refuses to start)", tc.file, tc.service, heapAgentsDir, parts[1])
				}
				if len(parts) < 3 || parts[2] != "ro" {
					t.Errorf("%s/%s mounts %s without :ro — nothing on the node, including this process, may rewrite the jar after its sha256 check", tc.file, tc.service, heapAgentsDir)
				}
			}
			if !found {
				t.Errorf("%s/%s does not mount %s: the preflight os.Stat runs INSIDE this container, so heapMetrics is silently inert on every node without it", tc.file, tc.service, heapAgentsDir)
			}
		})
	}
}
