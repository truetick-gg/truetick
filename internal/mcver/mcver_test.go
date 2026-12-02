package mcver

import "testing"

func TestAtLeast(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"1.20.5", true}, {"1.20.6", true}, {"1.21", true}, {"1.21.11", true},
		{"1.20.4", false}, {"1.20", false}, {"1.8.9", false},
		{"LATEST", true}, {"latest", true}, {"", true},
		{"1.20.4-rc1", false}, {"garbage", false}, {"1.x", false},
		{"-1.20.5", false}, {"1.-1.5", false},
		{"2.0", true}, {"0.9.9", false},
		{"   ", true},
	}
	for _, c := range cases {
		if got := AtLeast(c.v, 1, 20, 5); got != c.want {
			t.Errorf("AtLeast(%q,1,20,5) = %v, want %v", c.v, got, c.want)
		}
	}
}
