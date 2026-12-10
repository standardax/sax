package llm

import (
	"strings"
	"testing"
)

// A key given as the judge's key reference (one shaped like a variable's name, upper case) is
// never named in the reason a run wasn't judged, nor in the key's error.
func TestJudgeKeyRefNeverEchoed(t *testing.T) {
	const pasted = "A1B2C3D4E5F6G7H8J9K0"
	t.Setenv(pasted, "")
	k := resolveKey(Config{KeyRef: pasted}, &Provider{KeyEnv: "UNUSED_KEY"})
	if s := k.NotSet("judge"); strings.Contains(s, pasted) || !strings.Contains(s, "not shown") {
		t.Errorf("reason %q", s)
	}
}
