package assistant

import (
	"context"
	"encoding/json"
	"fmt"

	pb "mchost/internal/genpb/controlplane/v1"
)

// ── add_port / remove_port ──────────────────────────────────────────────────
//
// Extra ports (ADR-0055) for plugins whose traffic does not ride the game
// port: Simple Voice Chat (udp 24454), web maps. AddServerPort keeps every
// gate (plan allowlist, email verification, per-server limit, reserved
// ports); a row reaches the container on the next start (env drift), so the
// result says a restart applies it.

// portRow is one extra port as the journal keeps it.
type portRow struct {
	Slot          int32  `json:"slot"`
	Proto         string `json:"proto"`
	ContainerPort int32  `json:"containerPort"`
	HostPort      int32  `json:"hostPort"`
	Label         string `json:"label"`
}

func portRowOf(p *pb.PortMapping) portRow {
	return portRow{Slot: p.Slot, Proto: p.Proto, ContainerPort: p.ContainerPort, HostPort: p.HostPort, Label: p.Label}
}

func findPort(srv *pb.Server, match func(*pb.PortMapping) bool) *pb.PortMapping {
	for _, p := range srv.Ports {
		if match(p) {
			return p
		}
	}
	return nil
}

func sameEndpoint(proto string, containerPort int32) func(*pb.PortMapping) bool {
	return func(p *pb.PortMapping) bool { return p.Proto == proto && p.ContainerPort == containerPort }
}

// presetPorts open without the owner's click: the panel's own presets
// (Voice, Web-map). Any other port goes to an Apply card — a public binding
// the model chose, next to a config it can also write, could publish a
// plugin's web console past the DDoS edge (ADR-0104 review I5). Geyser's
// udp 19132 belongs to Bedrock crossplay's own setting.
var presetPorts = map[string]bool{"udp/24454": true, "tcp/8100": true}

// bedrockPort is the udp port Bedrock crossplay (Geyser) publishes.
const bedrockPort = 19132

// reach is where players connect; a host port of 0 means the platform could
// not derive it yet, never port 0 (review M3).
func reach(host string, hostPort int32) string {
	if hostPort == 0 {
		return "the host port is not known yet (get_server shows it after the restart)"
	}
	return fmt.Sprintf("players reach %s:%d", host, hostPort)
}

func addPort() WriteTool {
	type req struct {
		Proto         string `json:"proto"`
		ContainerPort int32  `json:"containerPort"`
		Label         string `json:"label"`
	}
	return WriteTool{
		Spec: spec("add_port", "Open an extra port on THIS server for a plugin that does not use the game port: Simple Voice Chat is udp 24454 (the platform then sets the plugin's port, bind_address and voice_host itself on every start). containerPort is the port the plugin listens on inside the server; players reach the host port in the result. Paid plans only. The Voice (udp 24454) and Web-map (tcp 8100) presets open directly; any other port goes to the owner as an Apply card. Bedrock crossplay's udp 19132 is its own setting in the panel. Takes effect on the next restart; on a metered plan the port answers only while the server is awake.",
			ToolSpec{Properties: map[string]any{
				"proto":         map[string]any{"type": "string", "enum": []string{"udp", "tcp"}},
				"containerPort": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535},
				"label":         map[string]any{"type": "string", "maxLength": 40},
			}, Required: []string{"proto", "containerPort", "label"}}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			var r req
			if err := json.Unmarshal(in, &r); err != nil || (r.Proto != "udp" && r.Proto != "tcp") || r.ContainerPort < 1 || r.ContainerPort > 65535 {
				return Prepared{}, fmt.Errorf("proto (udp or tcp) and containerPort (1-65535) are required")
			}
			if len([]rune(r.Label)) > 40 {
				return Prepared{}, fmt.Errorf("label is longer than 40 characters")
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return Prepared{}, err
			}
			if p := findPort(srv, sameEndpoint(r.Proto, r.ContainerPort)); p != nil {
				return Prepared{}, fmt.Errorf("%s %d is already open (slot %d; %s)", p.Proto, p.ContainerPort, p.Slot, reach(srv.Hostname, p.HostPort))
			}
			if r.Proto == "udp" && r.ContainerPort == bedrockPort && srv.BedrockCrossplay {
				return Prepared{}, fmt.Errorf("udp %d is Bedrock crossplay's port, already managed by its own setting", bedrockPort)
			}
			approval := ""
			if !presetPorts[fmt.Sprintf("%s/%d", r.Proto, r.ContainerPort)] {
				approval = "it opens a public port on your server"
			}
			b, _ := json.Marshal(r)
			return Prepared{Request: b, Summary: fmt.Sprintf("Open extra port %s %d", r.Proto, r.ContainerPort),
				Diff: fmt.Sprintf("+ %s %d %s", r.Proto, r.ContainerPort, plainLabel(r.Label)), Approval: approval}, nil
		},
		Snapshot: func(context.Context, WriteAPI, Scope, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil // before: the row did not exist (non-nil: Undo skips a nil before)
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var r req
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, "", err
			}
			srv, err := api.AddServerPort(ctx, &pb.AddServerPortRequest{Id: sc.ServerID, Proto: r.Proto, ContainerPort: r.ContainerPort, Label: r.Label})
			if err != nil {
				return nil, "", err
			}
			p := findPort(srv, sameEndpoint(r.Proto, r.ContainerPort))
			if p == nil { // review M2: the add succeeded; never report it as failed
				if again, gerr := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID}); gerr == nil {
					srv, p = again, findPort(again, sameEndpoint(r.Proto, r.ContainerPort))
				}
			}
			if p == nil { // slot unknown: Undo finds the port by its endpoint
				after, _ := json.Marshal(portRow{Slot: -1, Proto: r.Proto, ContainerPort: r.ContainerPort, Label: r.Label})
				return after, "The platform accepted the port but does not list it yet; check get_server before telling the owner it is open.", nil
			}
			after, _ := json.Marshal(portRowOf(p))
			return after, fmt.Sprintf("Opened %s %d: %s. It takes effect on the next restart.", p.Proto, p.ContainerPort, reach(srv.Hostname, p.HostPort)), nil
		},
		Revert: func(ctx context.Context, api WriteAPI, sc Scope, _, afterRaw json.RawMessage) (string, error) {
			var after portRow
			if err := json.Unmarshal(afterRaw, &after); err != nil {
				return "", err
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			p := findPort(srv, func(p *pb.PortMapping) bool { return p.Slot == after.Slot })
			if after.Slot < 0 {
				p = findPort(srv, sameEndpoint(after.Proto, after.ContainerPort))
			}
			if p == nil || p.Proto != after.Proto || p.ContainerPort != after.ContainerPort || p.Label != after.Label {
				return "The port was already removed or changed after the assistant, so it was left as it is now.", nil
			}
			if _, err := api.RemoveServerPort(ctx, &pb.RemoveServerPortRequest{Id: sc.ServerID, Slot: p.Slot}); err != nil {
				return "", err
			}
			return "Port closed; it is gone from the server after the next restart.", nil
		},
	}
}

func removePort() WriteTool {
	type req struct {
		Slot int32 `json:"slot"`
	}
	return WriteTool{
		Spec: spec("remove_port", "Close one extra port of THIS server by its slot (from get_server). Takes effect on the next restart. Bedrock crossplay's port is managed by its own setting in the panel, not here.",
			ToolSpec{Properties: map[string]any{"slot": map[string]any{"type": "integer", "minimum": 0}}, Required: []string{"slot"}}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			var r req
			if err := json.Unmarshal(in, &r); err != nil {
				return Prepared{}, fmt.Errorf("slot is required")
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return Prepared{}, err
			}
			p := findPort(srv, func(p *pb.PortMapping) bool { return p.Slot == r.Slot })
			if p == nil {
				return Prepared{}, fmt.Errorf("this server has no extra port in slot %d", r.Slot)
			}
			if p.Proto == "udp" && p.ContainerPort == bedrockPort && srv.BedrockCrossplay {
				return Prepared{}, fmt.Errorf("udp %d belongs to Bedrock crossplay; the owner turns crossplay off in the panel instead", bedrockPort)
			}
			b, _ := json.Marshal(r)
			return Prepared{Request: b, Summary: fmt.Sprintf("Close extra port %s %d", p.Proto, p.ContainerPort),
				Diff: fmt.Sprintf("- %s %d %s (host port %d)", p.Proto, p.ContainerPort, plainLabel(p.Label), p.HostPort)}, nil
		},
		Snapshot: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, error) {
			var r req
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, err
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return nil, err
			}
			p := findPort(srv, func(p *pb.PortMapping) bool { return p.Slot == r.Slot })
			if p == nil {
				return nil, fmt.Errorf("this server has no extra port in slot %d", r.Slot)
			}
			return json.Marshal(portRowOf(p))
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var r req
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, "", err
			}
			if _, err := api.RemoveServerPort(ctx, &pb.RemoveServerPortRequest{Id: sc.ServerID, Slot: r.Slot}); err != nil {
				return nil, "", err
			}
			return json.RawMessage(`{}`), "Closed. It is gone from the server after the next restart.", nil
		},
		Revert: func(ctx context.Context, api WriteAPI, sc Scope, beforeRaw, _ json.RawMessage) (string, error) {
			var before portRow
			if err := json.Unmarshal(beforeRaw, &before); err != nil {
				return "", err
			}
			srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			if findPort(srv, sameEndpoint(before.Proto, before.ContainerPort)) != nil {
				return "That port was opened again after the assistant, so it was left as it is now.", nil
			}
			srv, err = api.AddServerPort(ctx, &pb.AddServerPortRequest{Id: sc.ServerID, Proto: before.Proto, ContainerPort: before.ContainerPort, Label: before.Label})
			if err != nil {
				return "", err
			}
			if p := findPort(srv, sameEndpoint(before.Proto, before.ContainerPort)); p != nil && p.HostPort != 0 && p.HostPort != before.HostPort {
				return fmt.Sprintf("Port reopened after the next restart, but players now reach port %d instead of %d.", p.HostPort, before.HostPort), nil
			}
			return "Port reopened; it is back after the next restart.", nil
		},
	}
}
