package bootstrap

import (
	"bytes"
	"fmt"
	"text/template"
)

// CloudInitParams are the per-node values F3 injects into the agent boot script.
type CloudInitParams struct {
	NodeID          string
	Region          string
	BootstrapURL    string
	JoinToken       string
	ControlEndpoint string
	ServerName      string
	ImageTag        string
	AgentConfigYAML string // the dataPlane/cluster body of config.agent.yaml (cert paths fixed below)
}

const cloudInitTmpl = `#!/usr/bin/env bash
set -euo pipefail
# mchost agent bootstrap (ADR-0041 / F2b) — node {{.NodeID}} region {{.Region}}
export DEBIAN_FRONTEND=noninteractive
apt-get update -y && apt-get install -y --no-install-recommends jq curl openssl ca-certificates
command -v docker >/dev/null 2>&1 || (curl -fsSL https://get.docker.com | sh)

mkdir -p /etc/mchost/cluster
cd /etc/mchost/cluster

# 1. Generate this node's keypair locally — the private key never leaves the box.
openssl ecparam -name prime256v1 -genkey -noout -out key.pem
chmod 600 key.pem
openssl req -new -key key.pem -subj "/CN={{.NodeID}}" -out node.csr   # CERTIFICATE REQUEST

# 2. Exchange the single-use join token + CSR for a signed cert chain + CA.
CSR_JSON=$(jq -Rs . < node.csr)
RESP=$(curl -fsS -X POST "{{.BootstrapURL}}" \
  -H 'Content-Type: application/json' \
  -d "{\"token\":\"{{.JoinToken}}\",\"csr\":$CSR_JSON}")
echo "$RESP" | jq -r .cert > cert.pem
echo "$RESP" | jq -r .ca   > ca.pem

# 3. Write config.agent.yaml and start the agent.
cat > /etc/mchost/config.agent.yaml <<'MCHOST_AGENT_CONFIG_EOF'
{{.AgentConfigYAML}}
MCHOST_AGENT_CONFIG_EOF

docker rm -f mchost-agent 2>/dev/null || true
docker run -d --restart=always --name mchost-agent \
  --network host \
  -v /etc/mchost/cluster:/etc/mchost/cluster:ro \
  -v /etc/mchost/config.agent.yaml:/config.agent.yaml:ro \
  -v /srv/mchost/data:/srv/mchost/data \
  -v /var/run/docker.sock:/var/run/docker.sock \
  ghcr.io/your-org/truetick-controlplane:{{.ImageTag}} /config.agent.yaml
`

var cloudInitParsed = template.Must(template.New("cloudinit").Parse(cloudInitTmpl))

// RenderAgentCloudInit renders the agent boot script for a new node.
func RenderAgentCloudInit(p CloudInitParams) (string, error) {
	if p.NodeID == "" || p.JoinToken == "" || p.BootstrapURL == "" || p.AgentConfigYAML == "" {
		return "", fmt.Errorf("cloud-init: NodeID, JoinToken, BootstrapURL, AgentConfigYAML are required")
	}
	if !ValidNodeID(p.NodeID) {
		return "", fmt.Errorf("cloud-init: node id %q is not valid (must be %s)", p.NodeID, "lowercase alphanumeric + hyphen")
	}
	var buf bytes.Buffer
	if err := cloudInitParsed.Execute(&buf, p); err != nil {
		return "", fmt.Errorf("render cloud-init: %w", err)
	}
	return buf.String(), nil
}
