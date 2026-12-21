package clicontract

import (
	"strings"
	"testing"
)

// TestReadyRowColors: the readiness row ("without a key") colors stuck red and couldn't be told
// yellow, each kept on one line however the cell wraps, a count of 0 plain; got to the key is never
// the pass green; an attempt's state names its readiness after it.
func TestReadyRowColors(t *testing.T) {
	o := Output{Schema: SchemaTest, Command: "sax test use --keyless", Version: "v", Data: &Data{Header: Header{Est: Free()},
		Stages: []StageRow{{Stage: "use", Tested: "2 keyless attempts", Counts: Counts{NotGraded: N(2)}, Facts: []Fact{},
			Sub: []StageRow{{Stage: "ready up to auth", Tested: "1 of 3 agent runs did everything up to the key. 1 got stuck before it. 1 couldn't be told. (stuck at: docs 1) Not a pass.",
				Facts: []Fact{}, ReadyUpToAuth: &ReadyCounts{Ready: 1, NotReady: 1, Unknown: 1, Assessed: 3}}}}},
		Attempts: []AttemptRow{{Attempt: "codex/0", State: "not_graded", Facts: []Fact{}, Evidence: []string{},
			ReadyUpToAuth: &AttemptReady{Result: "ready", Failed: []string{}}},
			{Attempt: "codex/1", State: "not_graded", Facts: []Fact{}, Evidence: []string{},
				ReadyUpToAuth: &AttemptReady{Result: "not_ready", Failed: []string{"request.key", "auth_wall.wall"}}}}}}
	out := string(render(t, o, Verbose, Style{Color: true, Width: DefaultWidth}))
	for _, want := range []string{ansi[colorRed] + "got stuck before it" + ansiReset, ansi[colorYellow] + "couldn't be told" + ansiReset,
		"without a key", "not graded" + ansiReset + " · got to the key", ansi[colorRed] + "stuck before the key" + ansiReset + " (request, auth wall)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, ansi[colorGreen]) {
		t.Errorf("green in a readiness output:\n%s", out)
	}
	for _, w := range []int{40, 52, 61} {
		cell := readyCell("1 of 3 agent runs did everything up to the key. 1 got stuck before it. 1 couldn't be told. (stuck at: docs 1) Not a pass.", w)
		var all string
		for _, l := range cell {
			all += l.text(true) + "\n"
		}
		if !strings.Contains(all, ansi[colorRed]+"got stuck before it"+ansiReset) || !strings.Contains(all, ansi[colorYellow]+"couldn't be told"+ansiReset) ||
			!strings.Contains(all, ansi[colorRed]+"stuck at"+ansiReset) {
			t.Errorf("width %d: %q", w, all)
		}
	}
	zero := readyCell("2 of 2 agent runs did everything up to the key. 0 got stuck before it. 0 couldn't be told. Not a pass.", 46)
	var all string
	for _, l := range zero {
		all += l.text(true)
	}
	if strings.Contains(all, ansi[colorRed]) || strings.Contains(all, ansi[colorYellow]) {
		t.Errorf("a count of 0 colored: %q", all)
	}
	if err := Validate(o); err != nil {
		t.Error(err)
	}
}

// TestReadyAttemptWordsUnexpected: a readiness result outside ready, not_ready and unknown reads
// can't tell, never "" (which left "not graded · " dangling).
func TestReadyAttemptWordsUnexpected(t *testing.T) {
	for _, r := range []string{"", "not_assessed", "bogus"} {
		if got := ReadyAttemptWords(AttemptReady{Result: r, Failed: []string{}}); got != "Can't tell" {
			t.Errorf("%q: %q", r, got)
		}
	}
}
