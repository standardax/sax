package secrets

import (
	"strings"
	"testing"
)

// Shown names a reference only when it reads as one; a pasted key is told by its length alone.
func TestShown(t *testing.T) {
	for _, ref := range []string{"ANTHROPIC_API_KEY", "OAUTH2_TOKEN", "S3_BUCKET_KEY", "file:///run/secrets/key"} {
		if got := Shown(ref); got != ref {
			t.Errorf("Shown(%q) = %q", ref, got)
		}
	}
	for _, key := range []string{"sk-ant-api03-madeUpKey0123456789", "A1B2C3D4E5F6G7H8J9K0", "AIzaMadeUpKey0123456789", "github_pat_madeUp0123",
		"sk_live_madeUp012345", "AKIAMADEUP0123456789", "lowercase_name", "bWFkZS11cC1rZXk="} {
		got := Shown(key)
		if strings.Contains(got, key) || !strings.Contains(got, "not shown") {
			t.Errorf("Shown(%q) = %q", key, got)
		}
	}
}
