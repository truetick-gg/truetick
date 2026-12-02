package bootstrap

import (
	"strings"
	"testing"
)

func TestRenderAgentCloudInitContainsKeySteps(t *testing.T) {
	out, err := RenderAgentCloudInit(CloudInitParams{
		NodeID:          "eu-burst-7",
		Region:          "eu",
		BootstrapURL:    "https://bootstrap.truetick.gg/bootstrap",
		JoinToken:       "rawtoken123",
		ControlEndpoint: "na.truetick.gg:9091",
		ServerName:      "na.truetick.gg",
		ImageTag:        "sha-abc123",
		AgentConfigYAML: "mode: agent\nnodeId: eu-burst-7\n",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, want := range []string{
		"#!/",                   // shebang
		"eu-burst-7",            // node id
		"rawtoken123",           // join token
		"bootstrap.truetick.gg", // bootstrap URL host
		"openssl",               // key + CSR generation
		"CERTIFICATE REQUEST",   // CSR handling OR the req command
		"/etc/mchost/cluster",   // cert dir
		"config.agent.yaml",     // agent config
		"docker",                // docker install / run
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered cloud-init missing %q", want)
		}
	}
}

func TestRenderAgentCloudInitRejectsEmptyRequired(t *testing.T) {
	if _, err := RenderAgentCloudInit(CloudInitParams{Region: "eu"}); err == nil {
		t.Fatal("expected error when NodeID/JoinToken/BootstrapURL are empty")
	}
}

func TestRenderAgentCloudInitRejectsUnsafeNodeID(t *testing.T) {
	_, err := RenderAgentCloudInit(CloudInitParams{
		NodeID:          "x\"; rm -rf /",
		JoinToken:       "t",
		BootstrapURL:    "https://x/bootstrap",
		AgentConfigYAML: "mode: agent",
	})
	if err == nil {
		t.Fatal("expected rejection of shell-unsafe node id")
	}
}
