// Package templates is the canonical server-template catalog. Curated, code-defined.
package templates

import (
	"regexp"
	"strings"
)

type Modpack struct{ Platform, Ref, Version string }

type Template struct {
	ID, Name, Description string
	ServerType            string // PAPER/PURPUR/VANILLA/FABRIC/FORGE/NEOFORGE
	Version               string // "" = resolve newest release at create time
	Modpack               Modpack
	RamMb                 int
	Plan                  string // "metered"/"flat"/"" (->metered)
	Properties            map[string]string
	Motd                  string
}

var catalog = []Template{
	{ID: "vanilla-survival", Name: "Vanilla Survival", Description: "Plain vanilla survival, newest release.",
		ServerType: "VANILLA", RamMb: 2048, Properties: map[string]string{"difficulty": "normal"}, Motd: "Vanilla survival"},
	{ID: "paper-survival", Name: "Paper Survival", Description: "Paper survival tuned for small groups.",
		ServerType: "PAPER", RamMb: 2048, Properties: map[string]string{"difficulty": "normal", "view-distance": "10"}, Motd: "Paper survival"},
	{ID: "paper-plugins", Name: "Paper (Plugin Dev)", Description: "Clean Paper base for plugin development.",
		ServerType: "PAPER", RamMb: 4096, Motd: "Paper plugin dev"},
	{ID: "creative-flat", Name: "Creative Flat", Description: "Creative mode, superflat world.",
		ServerType: "PAPER", RamMb: 2048, Properties: map[string]string{"gamemode": "creative", "level-type": "FLAT"}, Motd: "Creative flat"},
	{ID: "fabric-latest", Name: "Fabric (Latest)", Description: "Fabric loader, newest release.",
		ServerType: "FABRIC", RamMb: 4096, Motd: "Fabric"},
	{ID: "forge-latest", Name: "Forge (Latest)", Description: "Forge loader, newest release.",
		ServerType: "FORGE", RamMb: 4096, Motd: "Forge"},
}

// Catalog returns the templates in display order.
func Catalog() []Template { return catalog }

// Get returns the template with id, or ok=false.
func Get(id string) (Template, bool) {
	for _, t := range catalog {
		if t.ID == id {
			return t, true
		}
	}
	return Template{}, false
}

var labelRe = regexp.MustCompile(`[^a-z0-9-]+`)
var trimDash = regexp.MustCompile(`^-+|-+$`)

// ParseLabel slugs a name into a DNS-safe server id (mirrors web/lib/hostname.ts).
func ParseLabel(raw string) string {
	s := labelRe.ReplaceAllString(strings.ToLower(raw), "-")
	s = trimDash.ReplaceAllString(s, "")
	if len(s) > 63 {
		s = s[:63]
	}
	return trimDash.ReplaceAllString(s, "")
}
