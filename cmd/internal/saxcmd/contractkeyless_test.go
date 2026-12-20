package saxcmd

import (
	"testing"

	"github.com/standardax/sax/internal/runfiles"
)

// The keyless "the work" sub-row counts the attempts made as they settled: a keyless run that
// failed on its own (a key left in the workspace) or voided isn't shown as not graded.
func TestKeylessWorkCountsAsSettled(t *testing.T) {
	c := keylessWork(runfiles.SucceededCell{Failed: 1, Void: 1, NotGraded: 3, NotRun: 2})
	for name, want := range map[string]int{"fail": 1, "void": 1, "not graded": 3} {
		got := map[string]int{}
		for k, v := range map[string]interface{ Value() (int, bool) }{"fail": c.Fail, "void": c.Void, "not graded": c.NotGraded} {
			n, _ := v.Value()
			got[k] = n
		}
		if got[name] != want {
			t.Errorf("%s: %d, want %d", name, got[name], want)
		}
	}
	if c.NotTested.Applies() || c.Pass.Applies() {
		t.Errorf("not tested or pass set: %+v", c)
	}
}
