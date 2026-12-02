package billing

import "testing"

func TestDiscounted(t *testing.T) {
	cases := []struct {
		name string
		list int64
		bps  int32
		want int64
	}{
		{"zero bps is identity", 400_000, 0, 400_000},
		{"negative bps is identity", 400_000, -5, 400_000},
		{"half of an even amount", 200, 5000, 100},
		{"rounds DOWN in the customer's favour", 3, 5000, 1},
		{"full discount is zero", 400_000, 10000, 0},
		{"over-full clamps to zero", 400_000, 12000, 0},
		{"25 % off the 4 GB flat day", 400_000, 2500, 300_000},
		// Flat day at $3/GB-month (DailyMicros): 4/8/16 GB halved.
		{"4 GB flat day halved", DailyMicros(4096, 3_000_000), 5000, 200_000},
		{"8 GB flat day halved", DailyMicros(8192, 3_000_000), 5000, 400_000},
		{"16 GB flat day halved", DailyMicros(16384, 3_000_000), 5000, 800_000},
		{"zero list stays zero", 0, 5000, 0},
	}
	for _, c := range cases {
		if got := Discounted(c.list, c.bps); got != c.want {
			t.Errorf("%s: Discounted(%d, %d) = %d, want %d", c.name, c.list, c.bps, got, c.want)
		}
	}
}
