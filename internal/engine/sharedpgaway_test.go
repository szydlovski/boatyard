package engine

import "testing"

func TestSharedPGAway(t *testing.T) {
	for _, c := range []struct {
		databases int
		size      int64
		want      string
	}{
		{0, 0, "up to a minute"},
		{1, 8_000_000, "up to a minute"},
		{9, 307_588_171, "about 3 minutes"}, // took 2 min 35 s
		{20, 5_000_000_000, "about 36 minutes"},
		{20, 50_000_000_000, "about 6 hours"},
	} {
		if got := aboutMinutes(SharedPGAway(c.databases, c.size)); got != c.want {
			t.Errorf("%d databases, %d bytes: %s, want %s", c.databases, c.size, got, c.want)
		}
	}
}
