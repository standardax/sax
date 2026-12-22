package secrets

import "testing"

// TestLiveShaped: a live, prod or production segment in a key's first 32 characters (edge spaces
// trimmed), and nothing else.
func TestLiveShaped(t *testing.T) {
	for v, want := range map[string]bool{"sk_live_abc": true, "rk_live_x": true, "live_abc": true, "LIVE-abc": true, "acme_prod_x": true,
		" live_abcdef123456": true, "acme.production.x": true, "postgres://app:pw@db.prod.example/app": false, "0123456789012345678901234567890123_live_x": false,
		"sk_test_abc": false, "re_abcDEF123": false, "deliver_x": false, "olive_oil": false, "productive": false} {
		if LiveShaped(v) != want {
			t.Errorf("%q: %v", v, !want)
		}
	}
}
