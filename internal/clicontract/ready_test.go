package clicontract

import (
	"strings"
	"testing"
)

// TestReadyRowColors: the readiness row's not ready is red and can't tell yellow, each kept on one
// line however the cell wraps; ready is never the pass green; an attempt's state names its
// readiness after it.
func TestReadyRowColors(t *testing.T) {
	o := Output{Schema: SchemaTest, Command: "sax test use --keyless", Version: "v", Data: &Data{Header: Header{Est: Free()},
		Stages: []StageRow{{Stage: "use", Tested: "2 keyless attempts", Counts: Counts{NotGraded: N(2)}, Facts: []Fact{},
			Sub: []StageRow{{Stage: "ready up to auth", Tested: "1 of 2 decided ready (3 assessed; not ready: docs 1; can't tell 1) · not a pass",
				Facts: []Fact{}, ReadyUpToAuth: &ReadyCounts{Ready: 1, NotReady: 1, Unknown: 1, Assessed: 3}}}}},
		Attempts: []AttemptRow{{Attempt: "codex/0", State: "not_graded", Facts: []Fact{}, Evidence: []string{},
			ReadyUpToAuth: &AttemptReady{Result: "ready", Failed: []string{}}},
			{Attempt: "codex/1", State: "not_graded", Facts: []Fact{}, Evidence: []string{},
				ReadyUpToAuth: &AttemptReady{Result: "not_ready", Failed: []string{"request.key", "auth_wall.wall"}}}}}}
	out := string(render(t, o, Verbose, Style{Color: true, Width: DefaultWidth}))
	for _, want := range []string{ansi[colorRed] + "not ready" + ansiReset, ansi[colorYellow] + "can't tell" + ansiReset,
		"not graded" + ansiReset + " · ready up to auth", ansi[colorRed] + "not ready" + ansiReset + " (request, auth wall)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, ansi[colorGreen]) {
		t.Errorf("green in a readiness output:\n%s", out)
	}
	for _, w := range []int{40, 52, 61} {
		cell := readyCell("1 of 2 decided ready (3 assessed; not ready: docs 1; can't tell 1) · not a pass", w)
		var all string
		for _, l := range cell {
			all += l.text(true) + "\n"
		}
		if !strings.Contains(all, ansi[colorRed]+"not ready"+ansiReset) || !strings.Contains(all, ansi[colorYellow]+"can't tell"+ansiReset) {
			t.Errorf("width %d: %q", w, all)
		}
	}
	if err := Validate(o); err != nil {
		t.Error(err)
	}
}
