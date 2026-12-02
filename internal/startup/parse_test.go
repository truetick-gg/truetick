package startup

import "testing"

func TestParse(t *testing.T) {
	cases := []struct {
		name   string
		logs   string
		modded bool
		phase  string
		pct    int32
	}{
		{"empty -> starting", "", false, "starting", 0},
		{"empty modded -> loading_mods", "", true, "loading_mods", 0},
		{"worldgen pct (last wins)", "Preparing spawn area: 12%\nPreparing spawn area: 53%", true, "generating_world", 53},
		{"worldgen non-modded", "Preparing spawn area: 7%", false, "generating_world", 7},
		{"done wins over worldgen", "Preparing spawn area: 53%\nDone (8.911s)! For help", true, "ready", 100},
		{"non-modded no markers -> starting", "Starting minecraft server version 1.21.1", false, "starting", 0},
		{"modded mid-load -> loading_mods", "Constructing 412 mods", true, "loading_mods", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := Parse(c.logs, c.modded)
			if p.Phase != c.phase || p.Percent != c.pct {
				t.Fatalf("Parse(%q,%v) = {%q,%d}, want {%q,%d}", c.logs, c.modded, p.Phase, p.Percent, c.phase, c.pct)
			}
		})
	}
}
