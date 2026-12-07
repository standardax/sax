package measure

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"unicode/utf8"
)

// Reasons are cut on rune boundaries.
func TestStopReasonCutsOnRunes(t *testing.T) {
	s := stopReason(reportRun{Incomplete: "a" + strings.Repeat("é", 40)})
	if !utf8.ValidString(s) || !strings.HasSuffix(s, "…") {
		t.Errorf("%q", s)
	}
}

// A rubric's first sentence ends after a lower-case letter, never inside a multi-byte one.
func TestFirstSentenceRunes(t *testing.T) {
	if got := firstSentence("It says µ. Then more."); got != "It says µ" {
		t.Errorf("%q", got)
	}
	// "Ƶ" (U+01B5, upper case) ends in the byte 0xB5, which read as a rune is "µ", lower case.
	if got := firstSentence("Name the Ƶ. Then more."); got != "Name the Ƶ. Then more" {
		t.Errorf("%q", got)
	}
}

// Combining marks take no column.
func TestWidthCombining(t *testing.T) {
	if w := width("é"); w != 1 {
		t.Errorf("width %d", w)
	}
}

// A study with no Current or Outdated lists counts no outdated picks.
func TestOutdatedNeedsLists(t *testing.T) {
	j := &pickJudgment{}
	cells := aggregatePicks([]pickRun{{Study: "s", Prompt: "p", Harness: "codex", Mode: "agent", Classified: true, Picked: "Acme", PickedKind: "product", Judge: j}}, "")
	if len(cells) != 1 || cells[0].Outdated.N != 0 {
		t.Errorf("%+v", cells)
	}
	cells = aggregatePicks([]pickRun{{Study: "s", Prompt: "p", Harness: "codex", Mode: "agent", Classified: true, Picked: "Acme", PickedKind: "product", Judge: j, Currency: "current"}}, "")
	if cells[0].Outdated.N != 1 {
		t.Errorf("with lists: %+v", cells[0].Outdated)
	}
}

// A run that returns neither a record nor an error is an error row, not a panic.
func TestSelectionRunWithNoRecord(t *testing.T) {
	s := Suite{Cases: []CaseMeta{{ID: "a/x", Tags: []string{"x"}}}}
	run := func(context.Context, RunReq) (Result, error) { return Result{}, nil }
	var b bytes.Buffer
	if RunSelection(context.Background(), &b, s, Selection{tags: multiFlag{"x"}}, t.TempDir(), "claude-code", "", run) {
		t.Error("a run with no record passed")
	}
	if !strings.Contains(b.String(), "no record") {
		t.Errorf("output:\n%s", b.String())
	}
}

// Two case IDs that would share a run folder are refused before anything runs; validate says so.
func TestCaseFolderClash(t *testing.T) {
	s := Suite{Cases: []CaseMeta{{ID: "a/b", Tags: []string{"x"}}, {ID: "a_b"}}}
	ran := 0
	run := func(context.Context, RunReq) (Result, error) { ran++; return Result{}, nil }
	var b bytes.Buffer
	if RunSelection(context.Background(), &b, s, Selection{tags: multiFlag{"x"}}, t.TempDir(), "claude-code", "", run) || ran != 0 {
		t.Errorf("ran %d", ran)
	}
	if !strings.Contains(b.String(), "a/b and a_b share the run folder a_b") {
		t.Errorf("output:\n%s", b.String())
	}
	b.Reset()
	if RunRepeats(context.Background(), &b, s, []int{0}, t.TempDir(), Plan{N: 2}, "", run) || ran != 0 {
		t.Errorf("repeats ran %d", ran)
	}
	if f := PickFindings(Product{Name: "P"}, []Study{{ID: "s/1"}, {ID: "s_1"}}); !strings.Contains(strings.Join(f, "\n"), "s/1 and s_1 share") {
		t.Errorf("pick findings %q", f)
	}
}
