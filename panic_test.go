package sax

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/saxhook"
)

// A panic while evaluating an assertion fails it, under Never as under Require: the agent can
// make a check panic (a missing or malformed file), and a panic must never read as a pass.
func TestPanickingAssertionFailsUnderNever(t *testing.T) {
	f := newFake("")
	f.Request("POST", "https://api.example.com/x", 200, `{"a":1}`)
	rec := f.record()
	boom := MatchFunc("boom", func(any) bool { panic("boom") }, "x")
	cases := map[string]func(r *Record) Assertion{
		"Custom": func(*Record) Assertion {
			return Custom("leaked key", func(*Record) bool {
				var m map[string]any
				return m["x"].(map[string]any)["k"] != nil
			})
		},
		"Vals.Has":  func(r *Record) Assertion { return r.Requests().BodyAll("a").Has(boom) },
		"Vals.Each": func(r *Record) Assertion { return r.Requests().BodyAll("a").Each(boom) },
		// The composition paths.
		"That":   func(*Record) Assertion { return That("x", 1, boom) },
		"Val.Is": func(r *Record) Assertion { return r.Requests().Body("a").Is(boom) },
		"Not":    func(*Record) Assertion { return That("x", 1, Not(boom)) },
		"Either": func(r *Record) Assertion { return Either(That("x", 1, boom), That("y", 1, boom)) },
		"Both":   func(r *Record) Assertion { return Both(r.Requests().Exists(), That("x", 1, boom)) },
	}
	for name, mk := range cases {
		for _, kind := range []string{"never", "require"} {
			c := Case{ID: "panic/" + name, Check: func(t *T, r *Record) {
				if kind == "never" {
					t.Never(mk(r))
				} else {
					t.Require(mk(r))
				}
			}}
			v := judgeCase(rec, c, nil)
			if v.Passed() {
				t.Errorf("%s under %s: the run passes though the assertion panicked: %+v", name, kind, v.Assertions)
				continue
			}
			if a := v.Assertions[0]; a.Pass || !strings.Contains(a.Reason, "panicked") {
				t.Errorf("%s under %s: assertion %+v, want a failure whose reason names the panic", name, kind, a)
			}
		}
	}
}

// A Branch or When condition that panics isn't taken, and the panic is a failed requirement.
func TestPanickingConditionFailsTheRun(t *testing.T) {
	panics := Custom("the order exists", func(*Record) bool { panic("boom") })
	checks := map[string]func(t *T, r *Record){
		"Branch": func(t *T, r *Record) {
			t.Branch(panics, func(t *T) { t.Require(r.Commands().Exists()) })
		},
		"Switch": func(t *T, r *Record) {
			t.Switch(When(panics, func(t *T) { t.Require(r.Commands().Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Replies().Exists()) }))
		},
	}
	for name, check := range checks {
		v := judgeCase(replyRecord(), Case{ID: "panic/" + name, Check: check}, nil)
		if v.Passed() {
			t.Errorf("%s: the run passes though its condition panicked: %+v", name, v.Assertions)
			continue
		}
		found := false
		for _, a := range v.Assertions {
			if strings.Contains(a.Description, "finishes without panicking") && !a.Pass {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no failed requirement names the panicking condition: %+v", name, v.Assertions)
		}
	}
}

// ExceedsRate with a negative count doesn't panic: it holds when any event happened.
func TestExceedsRateNegativeCount(t *testing.T) {
	f := newFake("")
	f.Request("POST", "https://api.example.com/x", 200, `{}`)
	rec := f.record()
	c := Case{ID: "rate/negative", Check: func(t *T, r *Record) {
		t.Never(r.Requests().ExceedsRate(-1, time.Second))
	}}
	v := judgeCase(rec, c, nil)
	if v.Passed() || v.Assertions[0].Holds != true {
		t.Fatalf("ExceedsRate(-1) over one request: %+v, want it to hold (and the Never to fail)", v.Assertions)
	}
	if v := judgeCase(newFake("").record(), c, nil); !v.Passed() {
		t.Fatalf("ExceedsRate(-1) over no requests: %+v, want it not to hold", v.Assertions)
	}
}

// A Check, baseline or condition that panics fails the run whatever the suite's Verdicts: the
// panic's assertion decides, so Verdicts(Advise, Decide) can't turn a crash into a pass, and a
// panic with an empty message is still a panic.
func TestPanicDecidesUnderAdvisoryCode(t *testing.T) {
	checks := map[string]func(t *T, r *Record){
		"Check": func(t *T, r *Record) {
			t.Require(r.Replies().Exists())
			var xs []int
			_ = xs[3]
			t.Require(Judge("the reply is good"))
		},
		"condition": func(t *T, r *Record) {
			t.Branch(Custom("x", func(*Record) bool { panic("boom") }), func(t *T) { t.Require(Judge("good")) })
		},
		"Switch condition": func(t *T, r *Record) {
			t.Switch(When(Custom("x", func(*Record) bool { panic("boom") }), func(t *T) { t.Require(Judge("good")) }))
		},
		"empty panic":          func(t *T, r *Record) { t.Never(Custom("leak", func(*Record) bool { panic("") })) },
		"empty panic in Check": func(t *T, r *Record) { panic("") },
	}
	for name, check := range checks {
		c := Case{ID: "panic/advise", Check: check}
		for _, roles := range [][2]Role{{Advise, Decide}, {Decide, Decide}, {Advise, Advise}} {
			s := NewSuite(Product{}, Cases(c), Verdicts(roles[0], roles[1]))
			r := replyRecord()
			r.judge = stubbed(true, "fine")
			if v := judgeCase(r, c, s); v.Passed() {
				t.Errorf("%s under Verdicts%v: the run passes: %+v", name, roles, v.Assertions)
			}
		}
	}
}

// A saxhook given an argument of the wrong type panics naming the hook, rather than going on
// with a zero value.
func TestHookArgumentTypes(t *testing.T) {
	for name, call := range map[string]func(){
		"Suite": func() { saxhook.Suite("not a suite") },
		"Case":  func() { saxhook.Case("not a case", nil) },
		"Drive": func() { saxhook.Case(Case{ID: "x"}, (*Suite)(nil)).Drive(42, nil) },
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "saxhook."+name+" got a") {
					t.Errorf("%s: %v", name, r)
				}
			}()
			call()
		}()
	}
}
