package runfiles

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// TestVoidKindsHaveWords: every subkind that can void a run has words of its own under its kind,
// so no void reads "the test's own fault" in a summary or a brief; and every entry names a subkind
// verdict knows.
func TestVoidKindsHaveWords(t *testing.T) {
	known := map[string]bool{}
	for _, sub := range verdict.VoidOrder {
		known[sub] = true
		_, infra := voidKinds[verdict.FaultInfra+"/"+sub]
		_, setup := voidKinds[verdict.FaultSetup+"/"+sub]
		if !infra && !setup {
			t.Errorf("void subkind %q has no words in voidKinds", sub)
		}
	}
	for k := range voidKinds {
		kind, sub, _ := strings.Cut(k, "/")
		if kind != verdict.FaultInfra && kind != verdict.FaultSetup || !known[sub] {
			t.Errorf("voidKinds %q isn't a void kind verdict makes", k)
		}
	}
	// The kinds verdict makes them under (exercise.go, evidence.go).
	for _, k := range []string{"infra/exercise", "infra/judge", "setup/verify"} {
		if _, ok := voidKinds[k]; !ok {
			t.Errorf("no words for %q", k)
		}
	}
}
