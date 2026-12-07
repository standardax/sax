package probe

import "testing"

// RobotsBlocked is robots.txt's refusal when robots.txt answered: a Disallow, or a 429 or 5xx that
// disallows every path; not when it got no answer, and not another refusal.
func TestRobotsBlocked(t *testing.T) {
	for refused, want := range map[string]bool{
		"robots.txt on api.x.example disallows /v1/files for sax-check":                               true,
		"robots.txt on api.x.example answered 503, which disallows every path":                        true,
		"robots.txt on api.x.example answered 0 (dial tcp: no such host), which disallows every path": false,
		"a private address": false,
		"":                  false,
	} {
		if got := RobotsBlocked(Exchange{Refused: refused}); got != want {
			t.Errorf("%q: %v, want %v", refused, got, want)
		}
	}
}
