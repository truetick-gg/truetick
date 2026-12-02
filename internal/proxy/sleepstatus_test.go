package proxy

import (
	"reflect"
	"testing"
)

func TestOwnerMOTDLines(t *testing.T) {
	cases := map[string][]string{
		``:                   nil,
		`Solo`:               {"Solo"},
		`Line one\nLine two`: {"Line one", "Line two"},
		`Solo\n`:             {"Solo"},   // empty 2nd line = one-line MOTD
		`a\nb\nc`:            {"a", "b"}, // the list shows two lines
		`\nsecond`:           {"", "second"},
	}
	for in, want := range cases {
		if got := ownerMOTDLines(in); !reflect.DeepEqual(got, want) {
			t.Errorf("ownerMOTDLines(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSleepDescription(t *testing.T) {
	const sl = "Sleeping — join to wake · truetick.gg"
	cases := []struct{ motd, want string }{
		{``, sl},
		{`Solo`, "Solo\n§7" + sl},
		{`Solo\n`, "Solo\n§7" + sl},
		{`Line one\nLine two`, "Line one\nLine two"},
		{`a\nb\nc`, "a\nb"},
	}
	for _, c := range cases {
		if got := sleepDescription(c.motd, sl); got != c.want {
			t.Errorf("sleepDescription(%q) = %q, want %q", c.motd, got, c.want)
		}
	}
}
