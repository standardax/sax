package proxy

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// TestRealValueEdgeWhitespaceRefused: a real value ending in "\n" (a Secret Manager version made
// with echo) would be swapped in whole while a vendor echoes it trimmed, which the shield, searching
// for it whole, misses: the agent would get the real key. The config refuses it, never quoting it.
func TestRealValueEdgeWhitespaceRefused(t *testing.T) {
	for _, suffix := range []string{"", "\n", "\r\n", " ", "\t"} {
		cred := Credential{Name: "vendor", Flow: FlowStatic,
			Parts: map[string]Part{"key": {Placeholder: phKey, Real: realKey + suffix, Placement: []string{"query:key"}}},
			Scope: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}
		cfg := Config{Credentials: []Credential{cred}, OutDir: t.TempDir(), Listen: "127.0.0.1:0"}
		err := cfg.Validate()
		if suffix == "" {
			if err != nil {
				t.Fatalf("a clean value: %v", err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "whitespace") {
			t.Errorf("suffix %q: got %v, want a whitespace refusal", suffix, err)
		} else if strings.Contains(err.Error(), realKey) {
			t.Errorf("suffix %q: the refusal quotes the value: %v", suffix, err)
		}
	}
}
