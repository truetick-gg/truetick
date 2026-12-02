package templates

import "testing"

func TestCatalogValid(t *testing.T) {
	c := Catalog()
	if len(c) == 0 {
		t.Fatal("catalog empty")
	}
	seen := map[string]bool{}
	for _, tpl := range c {
		if tpl.ID == "" || tpl.Name == "" || tpl.ServerType == "" {
			t.Fatalf("incomplete template: %+v", tpl)
		}
		if seen[tpl.ID] {
			t.Fatalf("duplicate id %q", tpl.ID)
		}
		seen[tpl.ID] = true
		modded := tpl.Modpack.Platform != "" || tpl.ServerType == "FORGE" || tpl.ServerType == "NEOFORGE" || tpl.ServerType == "FABRIC"
		if modded && tpl.RamMb < 4096 {
			t.Fatalf("modded template %q ram=%d < 4096", tpl.ID, tpl.RamMb)
		}
	}
	if _, ok := Get(c[0].ID); !ok {
		t.Fatalf("Get(%q) miss", c[0].ID)
	}
	if _, ok := Get("nope-xyz"); ok {
		t.Fatal("Get unknown should miss")
	}
}

func TestParseLabel(t *testing.T) {
	cases := map[string]string{"My Server!": "my-server", "  a__b  ": "a-b", "***": ""}
	for in, want := range cases {
		if got := ParseLabel(in); got != want {
			t.Fatalf("ParseLabel(%q)=%q want %q", in, got, want)
		}
	}
}
