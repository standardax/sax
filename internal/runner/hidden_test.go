package runner

import (
	"slices"
	"strings"
	"testing"
)

// A value Reset's host code obtained for itself (a setup step's client-credentials token) is
// redacted like a credential's part everywhere the run writes, is one of the values HoldsSecret
// reads, and goes to the proxy as a redaction, never a swap; one too short to redact is refused.
func TestSetupHideRedacts(t *testing.T) {
	r := &run{store: secretStore{creds: map[string]*credRun{}}}
	h := setupHandle{r: r}
	const tok = "step-token-0123456789abcdefghij"
	if err := h.Hide("pay", "step_token", tok); err != nil {
		t.Fatal(err)
	}
	if err := h.Hide("pay", "step_token", "short"); err == nil {
		t.Error("a 5-character value was hidden")
	}
	if got := r.store.redactor().String("Authorization: Bearer " + tok); strings.Contains(got, tok) || !strings.Contains(got, "[redacted pay/step_token]") {
		t.Errorf("redacted: %q", got)
	}
	if !slices.Contains(r.store.values(), tok) {
		t.Error("not among the run's values")
	}
	if rs := r.store.hiddenRedactions(); len(rs) != 1 || rs[0].Value != tok {
		t.Errorf("proxy redactions: %d", len(rs))
	}
}
