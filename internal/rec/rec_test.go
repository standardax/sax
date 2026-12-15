package rec

import (
	"testing"
	"time"
)

// A run date reads only in its exact form; a record from before it reads its start's UTC date.
func TestRunDay(t *testing.T) {
	for _, tc := range []struct {
		r    Record
		want string
	}{
		{Record{RunDate: "2026-03-10"}, "2026-03-10"},
		{Record{RunDate: "2026-3-10"}, ""},
		{Record{RunDate: "2026-03-10 "}, ""},
		{Record{RunDate: "bad", Started: time.Date(2026, 3, 10, 1, 0, 0, 0, time.UTC)}, ""},
		{Record{Started: time.Date(2026, 3, 9, 20, 0, 0, 0, time.FixedZone("x", -5*3600))}, "2026-03-10"},
		{Record{}, ""},
	} {
		if got := tc.r.RunDay(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.r, got, tc.want)
		}
	}
}
