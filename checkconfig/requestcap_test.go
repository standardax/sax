package checkconfig

import (
	"strings"
	"testing"
)

// limits.max_requests: 200 when left out, the config's when given, and neither negative nor past
// MaxRequestsMost.
func TestMaxRequestsLimit(t *testing.T) {
	if got := (&Config{}).RunLimits().MaxRequests; got != 200 {
		t.Fatalf("default %d", got)
	}
	if got := (&Config{Limits: &LimitsConf{MaxRequests: 5000}}).RunLimits().MaxRequests; got != 5000 {
		t.Fatalf("raised: %d", got)
	}
	for _, tc := range []struct {
		n    int
		want string
	}{{-1, "can't be negative"}, {MaxRequestsMost + 1, "is more than"}, {MaxRequestsMost, ""}} {
		var msgs []string
		(&Config{Limits: &LimitsConf{MaxRequests: tc.n}}).validateEndpoints(func(_, format string, args ...any) {
			msgs = append(msgs, format)
		})
		got := strings.Join(msgs, "; ")
		if (tc.want == "") != (got == "") || tc.want != "" && !strings.Contains(got, tc.want) && !strings.Contains(got, "max_requests") {
			t.Errorf("max_requests %d: %q, want %q", tc.n, got, tc.want)
		}
	}
}
