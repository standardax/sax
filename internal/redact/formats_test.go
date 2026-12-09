package redact

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// Formats run before KeyShaped, and KeyShaped leaves markers alone: a registered format named like
// a key keeps its marker, and a masked key only KeyShaped knows is still redacted.
func TestFormatsThenKeyShaped(t *testing.T) {
	reg, err := detect.Compile([]detect.Format{{Name: "xoxb-token", Pattern: `vk_[a-z0-9]{12}`}})
	if err != nil {
		t.Fatal(err)
	}
	r := New(nil, Options{Formats: true, Registered: reg, KeyShaped: true})
	masked := "xox" + "p-12ab"
	got := r.String("a vk_abcdef123456 b " + masked)
	if got != "a [redacted format/xoxb-token] b "+Redacted {
		t.Errorf("String = %q", got)
	}
	if !r.RuleMatch("x vk_abcdef123456") || r.ValuesOnly().HasRules() {
		t.Error("RuleMatch or ValuesOnly ignores the formats")
	}
	if got := r.String("[redacted format/xoxb-token]"); !strings.Contains(got, "xoxb-token") {
		t.Errorf("a marker was rewritten: %q", got)
	}
}
