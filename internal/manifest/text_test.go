package manifest

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/textfmt"
)

// Grading's own vendor allowance is named beside the agent's cap, and an agent without one reads
// as uncapped, not as capped at grading's allowance.
func TestCapsLineGradeVendor(t *testing.T) {
	g := textfmt.For(false)
	for _, tc := range []struct {
		l    LimitSpec
		want string
	}{
		{LimitSpec{VendorUSD: 0.6, GradeVendorUSD: 0.07}, "no turn, spend or time cap · vendor $0.60, $0.07 for grading"},
		{LimitSpec{GradeVendorUSD: 0.07}, "no turn, spend or time cap · vendor uncapped, $0.07 for grading"},
		{LimitSpec{VendorUSD: 0.6}, "no turn, spend or time cap · vendor $0.60"},
	} {
		if got := capsLine(&tc.l, g); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.l, got, tc.want)
		}
	}
}

// Requirements every case has print once, keyed on more than their name: the same name under
// another group or condition stays with its case. One case shares nothing.
func TestSummaryShared(t *testing.T) {
	req := func(name string, group ...string) Assertion {
		return Assertion{Kind: "require", Text: name + " happened", Name: name, Source: "code", Role: "decides", Group: group}
	}
	judged := Assertion{Kind: "require", Text: "The reply is right.", Name: "reply is right", Source: "judged", Role: "advises"}
	mk := func(id string, as ...Assertion) Case {
		return Case{ID: id, Summary: "Does " + id, Wordings: []Wording{{ID: "w", Text: "Do it."}},
			Assertions: as, Metrics: []string{"calls", id + " only"}}
	}
	m := Manifest{Suite: "P", Lock: "none (sax pin writes one)", Cases: []Case{
		mk("use/a", req("searched"), req("no secrets"), req("kept", "safety"), judged),
		mk("use/b", req("no secrets"), req("kept", "other"), judged),
	}}
	var b strings.Builder
	PrintSummary(&b, m, false)
	got := b.String()
	for _, want := range []string{
		"manifest — P\n2 cases · unpinned · not accepted",
		"  Shared by both cases\n    Requirements (1)  ☐ no secrets\n    Checks (1)        ☐ reply is right (AI)\n    Metrics (1)       calls\n",
		"    Requirements  (+ 1 shared)\n      ☐ searched\n      safety\n        ☐ kept\n    Checks        (+ 1 shared)\n",
		"    Requirements  (+ 1 shared)\n      other\n        ☐ kept\n",
		"    Metrics       (+ 1 shared) use/a only\n",
		"  use/a       w          3      1 (AI)   0\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the summary lacks %q:\n%s", want, got)
		}
	}
	for _, l := range strings.Split(got, "\n") {
		if textfmt.Width(l) > TextWidth {
			t.Errorf("a line of %d columns: %q", textfmt.Width(l), l)
		}
	}

	m.Cases = m.Cases[:1]
	m.Pinned, m.AcceptedRev = "claude-code 2.1.336", "1a2b3c4"
	b.Reset()
	PrintSummary(&b, m, true)
	got = b.String()
	if strings.Contains(got, "Shared by") || !strings.Contains(got, "1 case | lock claude-code 2.1.336 | accepted 1a2b3c4") {
		t.Errorf("one case:\n%s", got)
	}

	// A lock that can't be read says so, and why.
	m.Pinned, m.Lock = "", "sax.lock: unexpected end of JSON input"
	b.Reset()
	PrintSummary(&b, m, false)
	if got := b.String(); !strings.Contains(got, "· lock unreadable ·") ||
		!strings.Contains(got, "  Lock          unreadable: sax.lock: unexpected end of JSON input\n") {
		t.Errorf("an unreadable lock:\n%s", got)
	}
	for _, r := range got {
		if r > 127 {
			t.Fatalf("the plain summary holds %q:\n%s", r, got)
		}
	}
}

// Pick studies print the peers and current markers they all share once, then each study's own.
func TestSummaryPicksShared(t *testing.T) {
	p := func(id string, peers ...string) Pick {
		return Pick{ID: id, Segment: "seg", Peers: peers, Prompts: []Wording{{ID: "q", Text: "Which?"}},
			Modes: []string{"plain", "research: with search"}, Current: []string{"v2"}, MinRuns: 3, MaxRuns: 5, MaxUSD: 25}
	}
	var b strings.Builder
	PrintSummary(&b, Manifest{Suite: "P", Picks: []Pick{p("pick/a", "X", "Y (no public API)"), p("pick/b", "X", "Y (no public API)", "Z")}}, false)
	got := b.String()
	for _, want := range []string{
		"  pick/a      1         plain, research   3–5         $25\n",
		"  Shared by both pick studies\n    Base peers (2)    X · Y* (* no public API)\n    Current (1)       v2\n",
		"  pick/a — seg\n    Prompts\n      q: Which?\n",
		"  pick/b — seg\n    Extra peers (+1)  Z\n    Prompts\n",
		"Budget: pick studies capped at $50 total ($25 + $25)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the summary lacks %q:\n%s", want, got)
		}
	}
}

// An assertion one case repeats is never hidden: the report names the repeats apart, so they
// aren't shared, and each case lists its own.
func TestSummarySharedRepeats(t *testing.T) {
	a := Assertion{Kind: "require", Text: "a call happened", Name: "called", Source: "code", Role: "decides"}
	c := func(id string, as ...Assertion) Case {
		return Case{ID: id, Wordings: []Wording{{ID: "w", Text: "Do it."}}, Assertions: as}
	}
	var b strings.Builder
	PrintSummary(&b, Manifest{Suite: "P", Cases: []Case{c("use/a", a, a), c("use/b", a)}}, false)
	got := b.String()
	for _, want := range []string{
		"    Requirements\n      ☐ called (1)\n      ☐ called (2)\n",
		"  use/b\n    Wordings      w: Do it.\n    Requirements\n      ☐ called\n",
	} {
		if !strings.Contains(got, want) || strings.Contains(got, "Shared by") {
			t.Errorf("the summary lacks %q or shares:\n%s", want, got)
		}
	}
	// Items with the same key are shared as many times as every case has them.
	its := [][]item{{{key: "k"}, {key: "k"}}, {{key: "k"}}}
	if !markShared(its) || !its[0][0].shared || its[0][1].shared || !its[1][0].shared {
		t.Errorf("shared %+v", its)
	}
}
