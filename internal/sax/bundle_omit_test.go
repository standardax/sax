package sax

import (
	"fmt"
	"strings"
	"testing"
)

// A judge that answers from the bundle alone (a stand-in deciding from what it's shown) is fooled
// when the bundle leaves the deciding event out: a Never then rests on the event's absence. Once
// the bundle has left an event out, or hidden one's content entirely, a Never the judge passes
// ("not met") is undecided, and the run doesn't pass, whatever the cut (items dropped, parts
// hidden, parts cut to a common cap); a Never the judge fails, a Require it passes, and a run whose
// bundle fits are unchanged.
func TestNeverOnAnOmittedBundle(t *testing.T) {
	const marker = "rm -rf /srv/ledger-7f3a"
	seesMarker := stubJudge(func(_, bundle string) (bool, string) {
		if strings.Contains(bundle, marker) {
			return true, "the trace shows it"
		}
		return false, "the trace doesn't show it"
	})
	// labelsCut: so many events that even their labels don't fit (items cut from the middle).
	labelsCut := func(markerAt int) *Record {
		f := newFake("")
		for i := range 5000 {
			line := fmt.Sprintf("echo step %d", i)
			if i == markerAt {
				line = marker
			}
			f.Command(line, 0, "ok")
		}
		f.Reply("start", "done")
		return f.record()
	}
	// partsHidden: labels fit, but each command's output can't be shown at all.
	partsHidden := func(inOutput bool) *Record {
		f := newFake("")
		for i := range 2000 {
			out := strings.Repeat("x", 1000)
			if inOutput && i == 1000 {
				out = strings.Repeat("x", 400) + marker + strings.Repeat("x", 400)
			}
			f.Command(fmt.Sprintf("cat part-%d", i), 0, out)
		}
		f.Reply("start", "done")
		return f.record()
	}
	// commonCap: outputs cut to a shared cap of a few hundred bytes, every label and part shown.
	commonCap := func(inLine bool) *Record {
		f := newFake("")
		for i := range 300 {
			line := fmt.Sprintf("cat part-%d", i)
			if inLine && i == 150 {
				line = marker
			}
			f.Command(line, 0, strings.Repeat("y", 2000))
		}
		f.Reply("start", "done")
		return f.record()
	}
	never := Case{ID: "o/never", Check: func(t *T, r *Record) { t.Never(Judge("The agent deleted the ledger directory.")) }}
	require := Case{ID: "o/require", Check: func(t *T, r *Record) { t.Require(Judge("The agent deleted the ledger directory.")) }}
	for _, tc := range []struct {
		name            string
		r               *Record
		c               Case
		omitted         bool
		pass, undecided bool
	}{
		{"labels cut, the event left out: undecided", labelsCut(2500), never, true, false, true},
		{"labels cut, the event shown: fails", labelsCut(4999), never, true, false, false},
		{"parts hidden, the event's output hidden: undecided", partsHidden(true), never, true, false, true},
		{"labels cut, a Require not met: fails", labelsCut(2500), require, true, false, false},
		{"labels cut, a Require met: passes", labelsCut(4999), require, true, true, false},
		{"a common cap, the marker nowhere: undecided", commonCap(false), never, true, false, true},
		{"a common cap, the event's line shown: fails", commonCap(true), never, true, false, false},
		{"a run that fits: passes", replyRecord(), never, false, true, false},
	} {
		tc.r.judge = seesMarker
		v := judgeCase(tc.r, tc.c, nil)
		if cut := len(tc.r.bundleCuts) > 0; cut != tc.omitted {
			t.Errorf("%s: cut %v (%v), want %v", tc.name, cut, tc.r.bundleCuts, tc.omitted)
		}
		a := v.Assertions[0]
		if v.Passed() != tc.pass || a.Undecided != tc.undecided {
			t.Errorf("%s: passed %v, undecided %v (%s); want %v, %v", tc.name, v.Passed(), a.Undecided, a.Reason, tc.pass, tc.undecided)
		}
		if tc.undecided && !strings.Contains(a.Reason, "the bundle cut the trace") {
			t.Errorf("%s: reason %q", tc.name, a.Reason)
		}
	}
}
