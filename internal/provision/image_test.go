package provision

import "testing"

func TestImageForVersion(t *testing.T) {
	const cfg = "itzg/minecraft-server:java21"
	cases := []struct {
		mc, want string
	}{
		{"1.7.10", "itzg/minecraft-server:java8"},
		{"1.12.2", "itzg/minecraft-server:java8"},
		{"1.16.5", "itzg/minecraft-server:java8"},
		{"1.17", "itzg/minecraft-server:java17"},
		{"1.18.2", "itzg/minecraft-server:java17"},
		{"1.20", "itzg/minecraft-server:java17"},
		{"1.20.4", "itzg/minecraft-server:java17"},
		{"1.20.5", "itzg/minecraft-server:java21"},
		{"1.20.6", "itzg/minecraft-server:java21"},
		{"1.21.1", "itzg/minecraft-server:java21"},
		{"1.21.4", "itzg/minecraft-server:java21"},
		{"1.21.8", "itzg/minecraft-server:java21"},
		{"1.21.9", "itzg/minecraft-server:java25"},
		{"1.21.11", "itzg/minecraft-server:java25"},
		{"1.22", "itzg/minecraft-server:java25"},
		{"26.1", "itzg/minecraft-server:java25"}, // new year-based versioning ("Minecraft 26.1"+) requires Java 25
		{"26.2", "itzg/minecraft-server:java25"},
		{"27.0", "itzg/minecraft-server:java25"}, // future new-scheme majors stay on java25
		{"", "itzg/minecraft-server:java21"},
		{"LATEST", "itzg/minecraft-server:java25"},
		{"garbage", "itzg/minecraft-server:java21"},
	}
	for _, c := range cases {
		if got := imageForVersion(cfg, c.mc); got != c.want {
			t.Errorf("imageForVersion(%q) = %q, want %q", c.mc, got, c.want)
		}
	}
}

func TestImageRepoPreservesRegistryPort(t *testing.T) {
	if got := imageRepo("reg.example:5000/itzg/minecraft-server"); got != "reg.example:5000/itzg/minecraft-server" {
		t.Errorf("imageRepo stripped a registry port: %q", got)
	}
	if got := imageRepo("reg.example:5000/itzg/minecraft-server:java8"); got != "reg.example:5000/itzg/minecraft-server" {
		t.Errorf("imageRepo = %q, want repo without tag", got)
	}
}

// TestImageForVersion above passes a cfgImage that is ALREADY ":java21", so it
// could never catch what config actually ships: every config in this repo sets
// dataPlane.image to "itzg/minecraft-server:latest" (config.prod.example.yaml,
// config.agent.prod.example.yaml, config.qa.yaml and four more). For the
// versions where javaTagForVersion used to return "" — 1.20.5–1.21.8 and
// anything unparseable — that meant the JRE was whatever itzg had most
// recently pushed to `latest`, not a version we chose, could name, or could
// keep stable under a running fleet.
//
// So the tag is decided here rather than in config. Two things follow:
// the panel can state a server's Java without reading any node's config (which
// matters because dataPlane.image is PER NODE — deriving it from the control
// node's config would describe a different machine than the one the server
// runs on), and itzg republishing `latest` can no longer move a server's JRE.
//
// cfgImage still supplies the REPO, so a private registry or a renamed image
// keeps working; only its tag is ignored.
func TestImageForVersionIgnoresConfiguredTag(t *testing.T) {
	cases := []struct{ cfg, mc, want string }{
		{"itzg/minecraft-server:latest", "1.21.4", "itzg/minecraft-server:java21"},
		{"itzg/minecraft-server:latest", "1.21.1", "itzg/minecraft-server:java21"},
		{"itzg/minecraft-server:latest", "", "itzg/minecraft-server:java21"},
		{"itzg/minecraft-server:latest", "garbage", "itzg/minecraft-server:java21"},
		// Buckets that were already explicit must not move.
		{"itzg/minecraft-server:latest", "1.16.5", "itzg/minecraft-server:java8"},
		{"itzg/minecraft-server:latest", "1.21.11", "itzg/minecraft-server:java25"},
		// Repo (incl. a registry port) survives; only the tag is replaced.
		{"reg.example:5000/itzg/minecraft-server:latest", "1.21.4", "reg.example:5000/itzg/minecraft-server:java21"},
		{"itzg/minecraft-server", "1.21.4", "itzg/minecraft-server:java21"},
	}
	for _, c := range cases {
		if got := imageForVersion(c.cfg, c.mc); got != c.want {
			t.Errorf("imageForVersion(%q, %q) = %q, want %q", c.cfg, c.mc, got, c.want)
		}
	}
}

// The panel's Java line reads this, so it is the one place the mapping is
// stated in a form a person can be shown. Version-only on purpose: no config,
// no node, nothing that can describe a different machine than the server's.
func TestJavaRuntimeForVersion(t *testing.T) {
	cases := map[string]string{
		"1.16.5":  "8",
		"1.18.2":  "17",
		"1.20.4":  "17",
		"1.20.6":  "21",
		"1.21.1":  "21",
		"1.21.8":  "21",
		"1.21.9":  "25",
		"1.21.11": "25",
		"26.1":    "25",
		"LATEST":  "25",
		"":        "21",
		"garbage": "21",
	}
	for mc, want := range cases {
		if got := JavaRuntimeForVersion(mc); got != want {
			t.Errorf("JavaRuntimeForVersion(%q) = %q, want %q", mc, got, want)
		}
	}
}
