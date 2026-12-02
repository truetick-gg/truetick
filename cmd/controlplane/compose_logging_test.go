package main

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

type composeLogging struct {
	Services map[string]struct {
		Logging struct {
			Driver  string            `yaml:"driver"`
			Options map[string]string `yaml:"options"`
		} `yaml:"logging"`
	} `yaml:"services"`
}

// Game containers get their cap in code (lifecycle.buildHostConfig). The
// platform's own services are started by compose, so theirs has to live here —
// and it was missing from both files entirely: grepping logging|max-size|
// json-file|log-opts across both composes and the runbooks returned nothing
// (audit 2026-08-27).
//
// Unbounded here is a slower fuse than a game container but the same ending:
// controlplane logs every wake, every meter tick and every reconcile, and on a
// box where /var/lib/docker shares a partition with /srv/mchost the node stops
// accepting writes for everyone.
func TestEveryComposeServiceCapsItsLogs(t *testing.T) {
	for _, file := range []string{"compose.prod.yml", "compose.agent.yml"} {
		t.Run(file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			var c composeLogging
			if err := yaml.Unmarshal(raw, &c); err != nil {
				t.Fatalf("parse %s: %v", file, err)
			}
			if len(c.Services) == 0 {
				t.Fatalf("%s declares no services — test is looking at the wrong file", file)
			}
			for name, svc := range c.Services {
				if svc.Logging.Driver != "json-file" {
					t.Errorf("%s: service %q has logging.driver=%q, want json-file", file, name, svc.Logging.Driver)
					continue
				}
				if svc.Logging.Options["max-size"] == "" {
					t.Errorf("%s: service %q has no logging.options.max-size — its log is unbounded", file, name)
				}
				if svc.Logging.Options["max-file"] == "" {
					t.Errorf("%s: service %q has no logging.options.max-file", file, name)
				}
			}
		})
	}
}

type composeEnv struct {
	Services map[string]struct {
		EnvFile     any               `yaml:"env_file"`
		Environment map[string]string `yaml:"environment"`
	} `yaml:"services"`
}

// The agent's alerts (node down, low disk, cert expiry) all go through
// capwatch.NewNotifier, which is a no-op on an empty webhook. compose.agent.yml
// has no env_file at all — it passes a hand-picked list of variables — so
// forgetting this one makes every agent-side alert silently do nothing, which
// is the exact failure those alerts exist to close.
func TestAgentGetsTheOperatorAlertWebhook(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "compose.agent.yml"))
	if err != nil {
		t.Fatalf("read compose.agent.yml: %v", err)
	}
	var c composeEnv
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatalf("parse: %v", err)
	}
	svc, ok := c.Services["agent"]
	if !ok {
		t.Fatal("compose.agent.yml has no `agent` service — test is looking at the wrong file")
	}
	if svc.EnvFile != nil {
		return // an env_file would carry it; today there is none
	}
	if _, ok := svc.Environment["ALERT_DISCORD_WEBHOOK"]; !ok {
		t.Error("agent service does not receive ALERT_DISCORD_WEBHOOK — its node-down, " +
			"low-disk and cert-expiry alerts would be silent no-ops")
	}
}
