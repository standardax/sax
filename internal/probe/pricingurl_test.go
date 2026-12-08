package probe

import "testing"

// A pricing URL is printed without a bare trailing "?", and a "?" in a query's value stays.
func TestWithoutBareQuery(t *testing.T) {
	for in, want := range map[string]string{
		"https://vendor.test/pricing/?":        "https://vendor.test/pricing/",
		"https://vendor.test/pricing":          "https://vendor.test/pricing",
		"https://vendor.test/pricing?q=what?":  "https://vendor.test/pricing?q=what?",
		"https://vendor.test/pricing?plan=pro": "https://vendor.test/pricing?plan=pro",
	} {
		if got := withoutBareQuery(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
