package builtin

import (
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
)

// Every built-in harness registers, in rank order, and a second registration of a name or rank
// is refused.
func TestBuiltinHarnesses(t *testing.T) {
	if got := strings.Join(harness.Agents(), " "); got != "claude-code codex agy opencode pi cursor chat" {
		t.Errorf("agents %q", got)
	}
	if d, ok := harness.Lookup("reference"); !ok || d.Agent {
		t.Errorf("reference %+v", d)
	}
	for _, d := range []harness.Def{{Name: "codex", Rank: 50}, {Name: "new", Rank: 2}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s (rank %d) registered twice", d.Name, d.Rank)
				}
			}()
			harness.Register(d)
		}()
	}
}

// Of gives the caller its own StateVars (changing them never changes the registry's), and
// StateVars is every harness's, sorted.
func TestOfAndStateVars(t *testing.T) {
	a := harness.Of("codex")
	a.StateVars[0] = "MUTATED"
	if b := harness.Of("codex"); b.StateVars[0] != "CODEX_HOME" {
		t.Errorf("the registry changed: %v", b.StateVars)
	}
	all := harness.StateVars()
	if !slices.IsSorted(all) || !slices.Contains(all, "CODEX_HOME") || !slices.Contains(all, "CLAUDE_CONFIG_DIR") {
		t.Errorf("%v", all)
	}
	if harness.Of("unknown").Title != "unknown" {
		t.Error("an unknown harness's title")
	}
}
