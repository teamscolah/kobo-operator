package kobo

import (
	"testing"
)

func TestBeatScheduler(t *testing.T) {
	cases := []struct {
		version, want string
	}{
		{"2.026.07g", ThrottledBeatScheduler},
		{"2.026.07h", ThrottledBeatScheduler},
		{"2.026.10", ThrottledBeatScheduler},
		{"2.027.01", ThrottledBeatScheduler},
		{"3.000.01", ThrottledBeatScheduler},
		{"2.026.07f", DatabaseBeatScheduler},
		{"2.026.07", DatabaseBeatScheduler},
		{"2.025.37a", DatabaseBeatScheduler},
		// A tag that is not a release, such as a branch build, is assumed to be current.
		{"latest", ThrottledBeatScheduler},
		{"feature-x", ThrottledBeatScheduler},
	}
	for _, c := range cases {
		if got := BeatScheduler(c.version); got != c.want {
			t.Errorf("BeatScheduler(%q) = %q, want %q", c.version, got, c.want)
		}
	}
}
