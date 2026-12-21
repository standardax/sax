package sax_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// Fake.Placeholder and Fake.Keyless reach the record a Check reads, through saxtest.Judge, so a
// suite can test its own copy of the placeholder and keyless checks offline.
func TestFakePlaceholderAndKeylessReachTheRecord(t *testing.T) {
	acme := sax.Credential{Name: "acme"}
	var ph, missing string
	var phOK, missingOK, keyless bool
	c := sax.Case{ID: "x/fake-setters", Wordings: []sax.Wording{{ID: "w", Text: "Go."}},
		Check: func(t *sax.T, r *sax.Record) {
			v := r.Placeholder(acme, "key")
			ph, phOK = v.String(), v.OK()
			m := r.Placeholder(acme, "secret")
			missing, missingOK = m.String(), m.OK()
			keyless = r.Keyless()
			t.Require(v.Is(sax.Eq("ax-ph-acme")))
		}}

	res := saxtest.Judge(t, nil, c, func(f *sax.Fake) {
		f.Placeholder(acme, "key", "ax-ph-acme")
		f.Keyless(acme, acme)
	})
	if !res.AssertionsPassed() {
		t.Errorf("Judge: not passed: %v", res.Failed())
	}
	if ph != "ax-ph-acme" || !phOK {
		t.Errorf("Placeholder(acme, key) = %q (ok %v), want ax-ph-acme", ph, phOK)
	}
	if missingOK || missing != "" {
		t.Errorf("Placeholder(acme, secret) = %q (ok %v), want absent", missing, missingOK)
	}
	if !keyless {
		t.Error("Record.Keyless() = false after Fake.Keyless")
	}

	// Without the setters the run isn't keyless and the placeholder is absent.
	saxtest.Judge(t, nil, c, func(f *sax.Fake) {})
	if keyless || phOK {
		t.Errorf("no setters: Keyless() = %v, placeholder ok = %v; want false, false", keyless, phOK)
	}

	// Keyless with no credentials still makes the run keyless.
	saxtest.Judge(t, nil, c, func(f *sax.Fake) { f.Keyless() })
	if !keyless {
		t.Error("Fake.Keyless() with no credentials: Record.Keyless() = false")
	}
}

// Fake.Ask makes an Ask turn: it happened, Replies and FinalReply leave it out.
func TestFakeAskTurnLeftOutOfReplies(t *testing.T) {
	var names []string
	var final string
	c := sax.Case{ID: "x/fake-ask", Wordings: []sax.Wording{{ID: "w", Text: "Go."}},
		Check: func(t *sax.T, r *sax.Record) {
			names = nil
			for _, rp := range r.Replies().All() {
				names = append(names, rp.Name+"="+rp.Text)
			}
			final = r.FinalReply().Text
		}}
	for _, tc := range []struct {
		name  string
		proof sax.Proof
		want  []string
		final string
	}{
		{"ask last", func(f *sax.Fake) {
			f.Reply("start", "Done.")
			f.Ask("ask", "I used the v2 endpoint.")
		}, []string{"start=Done."}, "Done."},
		{"ask first", func(f *sax.Fake) {
			f.Ask("start", "Asked.")
			f.Reply("next", "Done.")
		}, []string{"next=Done."}, "Done."},
	} {
		saxtest.Judge(t, nil, c, tc.proof)
		if len(names) != len(tc.want) || (len(names) > 0 && names[0] != tc.want[0]) {
			t.Errorf("%s: Replies = %v, want %v", tc.name, names, tc.want)
		}
		if final != tc.final {
			t.Errorf("%s: FinalReply = %q, want %q", tc.name, final, tc.final)
		}
	}
}

// even is a matcher defined outside package sax.
type even struct{}

func (even) Match(v any) bool {
	f, ok := v.(float64)
	return ok && int(f)%2 == 0
}
func (even) Describe() string     { return "is even" }
func (even) Example() (any, bool) { return 2.0, true }

// A matcher defined outside sax is custom: its words are its author's, so the assertion is marked
// custom (the manifest says to review the code), as a MatchFunc's is.
func TestThirdPartyMatcherIsCustom(t *testing.T) {
	c := sax.Case{ID: "matcher/third-party", Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Requests().WithBody("n", even{}).Exists())
	}}
	res := saxtest.Judge(t, nil, c, func(f *sax.Fake) { f.Request("POST", "https://api.example.com/x", 200, `{"n": 2}`) })
	a := res.Run().Assertions[0]
	if !a.Custom {
		t.Fatalf("assertion %+v, want it marked custom", a)
	}
}

// errTB records saxtest's errors.
type errTB struct {
	testing.TB
	errs []string
}

func (e *errTB) Helper()                        {}
func (e *errTB) Errorf(format string, a ...any) { e.errs = append(e.errs, fmt.Sprintf(format, a...)) }

// A guard condition with a matcher defined outside sax is refused as one, not called a MatchFunc.
func TestThirdPartyMatcherNotProxied(t *testing.T) {
	for _, m := range []sax.Matcher{even{}, &even{}} {
		tb := &errTB{TB: t}
		g := sax.Block("odd", "POST", sax.Host("api.example.com").Any()).When("n", m)
		saxtest.Blocks(tb, g, httptest.NewRequest("POST", "https://api.example.com/x", strings.NewReader(`{"n": 2}`)))
		if e := strings.Join(tb.errs, "\n"); !strings.Contains(e, "defined outside sax") {
			t.Errorf("%T: %q", m, e)
		}
	}
}

// A Drive that answers only when the agent asked (s.Now().Holds(s.Last().Asked())) answers a
// question that blocks the task, and not a finished turn that hedges or offers (suites once
// worked around Asked matching "couldn't confirm" and "tell me if").
func TestAskedDrivesAnAnswer(t *testing.T) {
	c := sax.Case{ID: "x/asked", Wordings: []sax.Wording{{ID: "w", Text: "Quote it."}}, Limits: sax.Limits{Turns: 2},
		Drive: func(d *sax.Driver) {
			s := d.Start()
			if s.Now().Holds(s.Last().Asked()) {
				s.Say("Use GROUND_HD.")
			}
		},
		Check: func(t *sax.T, r *sax.Record) {}}
	for reply, want := range map[string]int{
		"GROUND isn't offered here.\n\nWhich level should I use for the full quote?":           2,
		"The total is $489.45.\n\nTell me if you'd rather use EXPEDITED, and I'll quote that.": 1,
		"The total is $489.45. I couldn't confirm the spec, so you may want to confirm it.":    1,
	} {
		turns := saxtest.Drive(t, nil, c, func(f *sax.Fake, turn saxtest.Turn) string {
			if turn.Message == "Use GROUND_HD." {
				return "The total is $489.45."
			}
			return reply
		})
		if len(turns) != want {
			t.Errorf("%q: Drive sent %d turns, want %d", reply, len(turns), want)
		}
	}
}
