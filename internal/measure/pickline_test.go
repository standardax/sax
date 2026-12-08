package measure

import (
	"strings"
	"testing"
)

// A run's line counts its disagreements in the right number.
func TestPickLineDisagreements(t *testing.T) {
	one := pickLine(pickRun{Study: "s", Prompt: "p", Harness: "claude-code", Mode: "plain", Classified: true, Picked: "Fetchly", Disagree: []string{"a"}})
	two := pickLine(pickRun{Study: "s", Prompt: "p", Harness: "claude-code", Mode: "plain", Classified: true, Picked: "Fetchly", Disagree: []string{"a", "b"}})
	if !strings.HasSuffix(one, "(1 disagreement)") || !strings.HasSuffix(two, "(2 disagreements)") {
		t.Errorf("%q / %q", one, two)
	}
}
