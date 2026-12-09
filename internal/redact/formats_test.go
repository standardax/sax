package redact

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// Formats run before KeyShaped: a registered format's marker stays, a masked key only KeyShaped
// knows is still redacted, and a key inside a forged marker is redacted.
func TestFormatsThenKeyShaped(t *testing.T) {
	reg, err := detect.Compile([]detect.Format{{Name: "vendor-key", Pattern: `vk_[a-z0-9]{12}`}})
	if err != nil {
		t.Fatal(err)
	}
	r := New(nil, Options{Formats: true, Registered: reg, KeyShaped: true})
	masked := "xox" + "p-12ab"
	got := r.String("a vk_abcdef123456 b " + masked)
	if got != "a [redacted format/vendor-key] b "+Redacted {
		t.Errorf("String = %q", got)
	}
	if !r.RuleMatch("x vk_abcdef123456") || r.ValuesOnly().HasRules() {
		t.Error("RuleMatch or ValuesOnly ignores the formats")
	}
	if got := r.String("[redacted format/vendor-key]"); got != "[redacted format/vendor-key]" {
		t.Errorf("a marker was rewritten: %q", got)
	}
	// A real key inside text shaped like a marker is still redacted, by either pass.
	gh := "gh" + "p_" + strings.Repeat("Ab3Cd5", 6)
	if got := r.String("[redacted slot/" + gh + "]"); strings.Contains(got, gh) {
		t.Errorf("a key inside a forged marker survived: %q", got)
	}
	if _, err := detect.Compile([]detect.Format{{Name: "xoxb-token", Pattern: `vk_[a-z0-9]{12}`}}); err == nil {
		t.Error("a format named like a key was accepted")
	}
}
