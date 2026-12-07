package measure

import (
	"bytes"
	"strings"
	"testing"
)

// -compare says up or down only when the interval leaves out 0; an assertion one folder's runs made
// reads with a dash, no points.
func TestCompareNoClearChange(t *testing.T) {
	rows := []AssertionDelta{
		delta(AssertionDelta{Kind: "passed"}, rate{K: 2, N: 3}, rate{K: 3, N: 3}),
		delta(AssertionDelta{Kind: "require", Description: "a reply happened"}, rate{K: 0, N: 20}, rate{K: 20, N: 20}),
		delta(AssertionDelta{Kind: "require", Description: "a fetch happened"}, rate{K: 3, N: 3}, rate{}),
	}
	var b bytes.Buffer
	printChanges(&b, rows, glyphsFor(false), true)
	out := b.String()
	for _, want := range []string{"Passed: 2/3 → 3/3, +33 points [-29, +79] no clear change", "reply: 0/20 → 20/20, +100 points", "] up",
		"fetch: 3/3 → — (base only)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "[-100, +100]") {
		t.Errorf("a one-folder row shows points:\n%s", out)
	}
}

// A provider's path names the model by its last part.
func TestModelNamePaths(t *testing.T) {
	for in, want := range map[string]string{
		"anthropic/claude-sonnet-5-5":                     "Sonnet 5.5",
		"fireworks/accounts/fireworks/models/qwen3-coder": "Qwen3 Coder",
		"openrouter/qwen/qwen3-coder":                     "Qwen3 Coder",
		"gpt-6.2-sol":                                     "GPT-6.2 Sol",
		"fireworks/accounts/qwen3-coder/":                 "Qwen3 Coder",
		"plain":                                           "plain",
	} {
		if got := modelName(in); got != want {
			t.Errorf("modelName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A metric whose values are JSON reads as structured in the checklist; others as before.
func TestStructuredMetric(t *testing.T) {
	m := &metricReport{Type: "category", Runs: 2, Categories: []category{{Value: `{"mode":"keyless"}`, N: 2}}}
	if got := metricCell(glyphsFor(false), m, 2); got != "(JSON: report -runs)" || len(got) > maxCellWidth {
		t.Errorf("%q", got)
	}
	m.Categories = []category{{Value: "fetch", N: 2}}
	if got := metricCell(glyphsFor(false), m, 2); got != "fetch 2" {
		t.Errorf("%q", got)
	}
}

func TestPricedCells(t *testing.T) {
	if pricedCells(4, 4) != "" || pricedCells(3, 4) != " for 3 of 4 cells" {
		t.Errorf("%q %q", pricedCells(4, 4), pricedCells(3, 4))
	}
}

// Two models that would read the same in one block are shown by their IDs.
func TestModelLabelsCollide(t *testing.T) {
	b := []groupReport{{Models: []string{"openrouter/qwen/qwen3-coder"}}, {Models: []string{"fireworks/models/qwen3-coder", "gpt-6.2-sol"}}}
	got := modelLabels(b)
	if got["openrouter/qwen/qwen3-coder"] != "openrouter/qwen/qwen3-coder" || got["fireworks/models/qwen3-coder"] != "fireworks/models/qwen3-coder" || got["gpt-6.2-sol"] != "GPT-6.2 Sol" {
		t.Errorf("%v", got)
	}
}

// fix's "What changed" gives the numbers only; -compare says no clear change; 0/0 has no interval.
func TestChangesVerdictWords(t *testing.T) {
	rows := []AssertionDelta{delta(AssertionDelta{Kind: "passed"}, rate{K: 2, N: 3}, rate{K: 3, N: 3}),
		delta(AssertionDelta{Kind: "require", Description: "a fetch happened"}, rate{}, rate{})}
	var b bytes.Buffer
	printChanges(&b, rows, glyphsFor(true), false)
	if out := b.String(); strings.Contains(out, "clear") || !strings.Contains(out, "Passed: 2/3 -> 3/3, +33 points [-29, +79]\n") {
		t.Errorf("fix's rows:\n%s", out)
	}
	b.Reset()
	printChanges(&b, rows, glyphsFor(true), true)
	if out := b.String(); !strings.Contains(out, "no clear change") {
		t.Errorf("compare's rows:\n%s", out)
	}
}

// -group is case, harness, model, wording or a label some case declares; anything else is refused,
// naming the choices.
func TestCheckGroup(t *testing.T) {
	s := Suite{Cases: []CaseMeta{{ID: "a", Labels: map[string]string{"tier": "smoke"}}, {ID: "b"}}}
	for _, g := range []string{"", "case", "harness", "model", "wording", "tier"} {
		if err := s.CheckGroup(g); err != nil {
			t.Errorf("%q: %v", g, err)
		}
	}
	if err := s.CheckGroup("owner", map[string]string{"owner": "x"}); err != nil {
		t.Errorf("a label a run carries: %v", err)
	}
	if err := s.CheckGroup("nope"); err == nil || !strings.Contains(err.Error(), "or a label: tier") {
		t.Errorf("nope: %v", err)
	}
	if err := (Suite{}).CheckGroup("nope"); err == nil || strings.Contains(err.Error(), "label:") {
		t.Errorf("no labels: %v", err)
	}
}
