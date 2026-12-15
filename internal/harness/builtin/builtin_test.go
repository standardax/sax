package builtin

import (
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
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

// Every agent harness runs an explicit default model that sax prices, so a run with no -model is
// never left to the account's default (a model sax may not price) and its spend is counted: the
// harness reports dollars itself (Claude Code), or its Defaults.Model is in the built-in price
// table under the name it's priced by. Cursor alone has no default: it names and routes its own
// models, sax has no Cursor prices, and a capped Cursor run with no -model is refused.
func TestDefaultModelsExplicitAndPriced(t *testing.T) {
	prices := price.Default()
	noDefault := map[string]bool{"cursor": true}
	for _, name := range harness.Agents() {
		d, _ := harness.Lookup(name)
		if noDefault[name] {
			if d.Defaults.Model != "" {
				t.Errorf("%s now has a default model %q: drop it from noDefault", name, d.Defaults.Model)
			}
			continue
		}
		if d.Defaults.Model == "" {
			t.Errorf("%s has no default model: a run with no -model would run whatever its account chooses", name)
			continue
		}
		if d.SelfPriced {
			continue
		}
		if pn := d.PriceName(d.Defaults.Model, prices); pn != "" {
			if _, ok := prices[pn]; !ok {
				t.Errorf("%s's default model %s (priced as %s) isn't in the built-in price table", name, d.Defaults.Model, pn)
			}
		}
	}
}
