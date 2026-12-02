package serverprops

import (
	"strings"
	"testing"
)

func TestValidateWorldgen(t *testing.T) {
	if err := Validate(map[string]string{
		"level-type":         "DEFAULT",
		"generator-settings": `{"Topography-Preset":"Sky Factory 4"}`,
	}); err != nil {
		t.Fatalf("valid worldgen rejected: %v", err)
	}
	for _, lt := range []string{"skygrid", "compactsky", "minecraft:normal", "lostcities"} {
		if err := Validate(map[string]string{"level-type": lt}); err != nil {
			t.Errorf("level-type %q rejected: %v", lt, err)
		}
	}
	if err := Validate(map[string]string{"generator-settings": "a\nb"}); err == nil {
		t.Error("generator-settings with newline must be rejected")
	}
	if err := Validate(map[string]string{"level-type": strings.Repeat("x", 65)}); err == nil {
		t.Error("overlong level-type must be rejected")
	}
}

func TestGeneratorSettingsEnvKey(t *testing.T) {
	for _, e := range EnvKeys() {
		if e == "GENERATOR_SETTINGS" {
			return
		}
	}
	t.Fatal("GENERATOR_SETTINGS missing from EnvKeys()")
}
