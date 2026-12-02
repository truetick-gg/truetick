package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/mccmd"
)

// ── run_command ─────────────────────────────────────────────────────────────
//
// One console command the owner approves on a card: LuckPerms permissions
// (the voice chat article's three lines) and anything else no specific tool
// covers. Never applied by the model: a console command can change anything a
// plugin exposes, and nothing journals what it did, so there is no undo.

// maxCommandRunes caps a command on the card (design cap, not a measurement).
const maxCommandRunes = 256

// commandResultRunes caps the console reply kept in the journal and shown to
// the model.
const commandResultRunes = 1000

// cleanCommand refuses what RunCommand would smuggle or refuse anyway, so the
// owner never approves a card that cannot run or shows other text than what
// runs: anything not printable (a newline is a second command, a bidi
// override disguises the card), empty, overlong, stop/restart (power's job,
// the same check the console API runs), and whitelist on/off (the stored
// setting comes back on the next start; set_properties owns it).
func cleanCommand(raw string) (string, error) {
	cmd := strings.TrimSpace(raw)
	if !mccmd.Printable(cmd) {
		return "", fmt.Errorf("one command, on one line, with printable characters only")
	}
	cmd = strings.TrimLeft(cmd, "/")
	if cmd == "" {
		return "", fmt.Errorf("command is required")
	}
	if len([]rune(cmd)) > maxCommandRunes {
		return "", fmt.Errorf("command is longer than %d characters", maxCommandRunes)
	}
	if mccmd.Lifecycle(cmd) {
		return "", fmt.Errorf("use the power tool to stop or restart the server")
	}
	if f := strings.Fields(strings.ToLower(cmd)); len(f) >= 2 && strings.TrimPrefix(f[0], "minecraft:") == "whitelist" && (f[1] == "on" || f[1] == "off") {
		return "", fmt.Errorf("whitelist on/off does not survive a restart from the console; change white-list with set_properties")
	}
	return cmd, nil
}

func runCommand() WriteTool {
	type req struct {
		Command string `json:"command"`
	}
	return WriteTool{
		Spec: spec("run_command", "Run ONE console command on THIS server, for example LuckPerms permissions (lp group default permission set voicechat.speak true). Never applied by you: it goes to the owner as an Apply card showing the exact command, and runs when they click. It cannot be undone. Use a specific tool instead whenever one covers the change; the server must be running.",
			ToolSpec{Properties: map[string]any{"command": map[string]any{"type": "string"}}, Required: []string{"command"}}),
		Prepare: func(ctx context.Context, api WriteAPI, sc Scope, in json.RawMessage) (Prepared, error) {
			var r req
			if err := json.Unmarshal(in, &r); err != nil {
				return Prepared{}, fmt.Errorf("command is required")
			}
			cmd, err := cleanCommand(r.Command)
			if err != nil {
				return Prepared{}, err
			}
			b, _ := json.Marshal(req{Command: cmd})
			return Prepared{Request: b, Summary: "Run a console command", Diff: "/" + cmd,
				Approval: "it runs a console command on your server, and it cannot be undone"}, nil
		},
		Apply: func(ctx context.Context, api WriteAPI, sc Scope, raw json.RawMessage) (json.RawMessage, string, error) {
			var r req
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, "", err
			}
			// Console delivery: plugins like LuckPerms answer asynchronously,
			// and over RCON that answer never arrives (fixing-extra-port-plugins).
			res, err := api.RunCommand(ctx, &pb.RunCommandRequest{Id: sc.ServerID, Command: r.Command, PreferConsole: true})
			if err != nil {
				return nil, "", err
			}
			out := strings.TrimSpace(res.Output)
			if out == "" {
				return raw, "Sent to the server console. The reply, if any, is in the server log (get_logs).", nil
			}
			return raw, "Console reply: " + capRunes(plainLabel(out), commandResultRunes), nil
		},
	}
}
