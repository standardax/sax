package saxcmd

import (
	"strings"
	"testing"
)

// A case with no recorded sample is told the test to add: a v2 config's (a version-2 suite)
// expects the settled state, a v1 one's that it passed.
func TestSampleHintByVersion(t *testing.T) {
	for v2, want := range map[bool]string{true: `"expect": {"state": "pass"}`, false: `"expect": {"passed": true}`} {
		var b strings.Builder
		if n := printSamples(&b, map[string]int{"a": 0}, v2); n != 1 || !strings.Contains(b.String(), want) {
			t.Errorf("v2 %v: %d %q", v2, n, b.String())
		}
	}
}
