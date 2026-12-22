package measure

import (
	"bytes"
	"fmt"
	"github.com/standardax/sax/internal/textfmt"
	"strings"
	"testing"
)

// -compare says up or down only when the row is settled over the rows compared, beside the counts (no points, no
// interval); an assertion one folder's runs made reads with a dash.
func TestCompareNoClearChange(t *testing.T) {
	rows := []AssertionDelta{
		delta(AssertionDelta{Kind: "passed"}, rate{K: 2, N: 3}, rate{K: 3, N: 3}),
		delta(AssertionDelta{Kind: "require", Description: "a reply happened"}, rate{K: 0, N: 20}, rate{K: 20, N: 20}),
		delta(AssertionDelta{Kind: "require", Description: "a fetch happened"}, rate{K: 3, N: 3}, rate{}),
	}
	if n := holm(rows); n != 2 {
		t.Errorf("%d rows compared, want 2 (the base-only row isn't)", n)
	}
	var b bytes.Buffer
	printChanges(&b, rows, textfmt.For(false), true)
	out := b.String()
	for _, want := range []string{"Passed: 2/3 → 3/3, no clear change\n", "a reply happened: 0/20 → 20/20, up\n",
		"a fetch happened: 3/3 → – (base only)\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "points") || strings.Contains(out, "[") {
		t.Errorf("points or an interval:\n%s", out)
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
	if got := metricCell(textfmt.For(false), m, 2, wideCellWidth); got != "(JSON: report -runs)" || len(got) > maxCellWidth {
		t.Errorf("%q", got)
	}
	m.Categories = []category{{Value: "fetch", N: 2}}
	if got := metricCell(textfmt.For(false), m, 2, wideCellWidth); got != "fetch (2/2)" {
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

// fix's "What changed" gives the counts only; -compare adds its verdict word.
func TestChangesVerdictWords(t *testing.T) {
	rows := []AssertionDelta{delta(AssertionDelta{Kind: "passed"}, rate{K: 2, N: 3}, rate{K: 3, N: 3}),
		delta(AssertionDelta{Kind: "require", Description: "a fetch happened"}, rate{}, rate{})}
	var b bytes.Buffer
	printChanges(&b, rows, textfmt.For(true), false)
	if out := b.String(); strings.Contains(out, "clear") || !strings.Contains(out, "Passed: 2/3 -> 3/3\n") {
		t.Errorf("fix's rows:\n%s", out)
	}
	b.Reset()
	printChanges(&b, rows, textfmt.For(true), true)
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

// Many rows that didn't change, and one whose own 95% interval leaves out 0 by chance: Holm's
// adjustment over all of them doesn't call it, while a clear change still settles. A single row
// reads as Fisher's exact test alone.
func TestCompareManyUnchangedRows(t *testing.T) {
	var rows []AssertionDelta
	rows = append(rows, delta(AssertionDelta{Kind: "passed"}, rate{K: 5, N: 10}, rate{K: 5, N: 10}))
	for i := 0; i < 18; i++ {
		rows = append(rows, delta(AssertionDelta{Kind: "require", Description: fmt.Sprintf("check %d", i)}, rate{K: 5, N: 10}, rate{K: 5, N: 10}))
	}
	chance := delta(AssertionDelta{Kind: "require", Description: "a chance row"}, rate{K: 2, N: 10}, rate{K: 8, N: 10})
	if chance.Delta.Lo <= 0 {
		t.Fatalf("the chance row's own interval should leave out 0: %+v", chance.Delta)
	}
	rows = append(rows, chance, delta(AssertionDelta{Kind: "require", Description: "a clear change"}, rate{K: 0, N: 20}, rate{K: 20, N: 20}),
		delta(AssertionDelta{Kind: "require", Description: "a new check"}, rate{}, rate{K: 3, N: 3}))
	if n := holm(rows); n != 21 {
		t.Fatalf("%d rows compared, want 21", n)
	}
	got := map[string]AssertionDelta{}
	for _, d := range rows {
		got[d.Description] = d
	}
	if d := got["a chance row"]; d.Settled || d.PAdjusted == nil || *d.PAdjusted <= 0.05 {
		t.Errorf("the chance row settled among 21: %+v", d)
	}
	if d := got["a clear change"]; !d.Settled || d.Direction != "up" {
		t.Errorf("the clear change: %+v", d)
	}
	if d := got["a new check"]; d.Settled || d.PAdjusted != nil {
		t.Errorf("a row not compared: %+v", d)
	}
	for i := 0; i < 18; i++ {
		if d := got[fmt.Sprintf("check %d", i)]; d.Settled || d.PAdjusted == nil || *d.PAdjusted != 1 {
			t.Errorf("an unchanged row: %+v", d)
		}
	}
	var b bytes.Buffer
	printChanges(&b, rows, textfmt.For(true), true)
	if out := b.String(); !strings.Contains(out, "a chance row: 2/10 -> 8/10, no clear change") || !strings.Contains(out, "a clear change: 0/20 -> 20/20, up") ||
		!strings.Contains(out, "18 assertions unchanged") {
		t.Errorf("rows:\n%s", out)
	}
	// Alone, the same row settles (Fisher's p 0.023).
	one := []AssertionDelta{chance}
	if holm(one); !one[0].Settled {
		t.Errorf("the row alone: %+v", one[0])
	}
	if !strings.Contains(compareTextNote(21), "all 21 rows compared") || !strings.Contains(compareTextNote(1), "the 1 row compared") {
		t.Errorf("%q", compareTextNote(21))
	}
}
