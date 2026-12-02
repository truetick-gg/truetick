package mccmd

import "testing"

func TestLifecycle(t *testing.T) {
	for cmd, want := range map[string]bool{
		"stop":             true,
		"/restart":         true,
		"//stop":           true,
		"minecraft:stop":   true,
		"execute run stop": true,
		"minecraft:execute as @s run minecraft:stop":           true,
		"execute if entity @a run /restart":                    true,
		"say stop":                                             false,
		"lp group default permission set voicechat.speak true": false,
		"stopwatch":            false,
		"execute run say stop": false,
		"":                     false,
	} {
		if got := Lifecycle(cmd); got != want {
			t.Errorf("Lifecycle(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func TestPrintable(t *testing.T) {
	for cmd, want := range map[string]bool{
		"lp group default permission set voicechat.speak true": true,
		"say héllo мир":   true,
		"say a\nop b":     false,
		"say a\tb":        false,
		"say \u202eevil":  false, // bidi override
		"say a\u200bb":    false, // zero-width space
		"say a\u2028op b": false, // line separator
		"say a\u00a0b":    false, // only the ASCII space
	} {
		if got := Printable(cmd); got != want {
			t.Errorf("Printable(%q) = %v, want %v", cmd, got, want)
		}
	}
}
