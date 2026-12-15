package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
)

// Every assertion says what it reads and what its holding proves, from how it was built: a
// conjunction takes its strongest part, a disjunction its weakest, and anything that can hold
// without the evidence (Not, Absent, Exactly(0)) proves nothing.
func TestAssertionReadsAndProves(t *testing.T) {
	r := newFake("").record()
	reqs := r.Requests().To(Host("api.acme.example").Any())
	resp := reqs.WithResp("id", Present()).Exists()
	status := reqs.OK().Exists()
	output := r.Commands().Output(Contains("total")).Exists()
	file := r.Workspace().Files("report.json").Field("total", Eq(3.0)).Exists()
	graded := r.Graded("orders").Passed()
	for _, tc := range []struct {
		name          string
		a             Assertion
		reads, proves string
	}{
		{"a response read for content", resp, runfiles.ReadsResponse, runfiles.ReadsResponse},
		{"a status", status, runfiles.ReadsActivity, runfiles.ReadsActivity},
		{"a program's output", output, runfiles.ReadsProgramOutput, runfiles.ReadsProgramOutput},
		{"a file's field", file, runfiles.ReadsWorkspace, runfiles.ReadsWorkspace},
		{"a file's text", r.Workspace().Read("a.py").Is(Contains("def")), runfiles.ReadsWorkspace, runfiles.ReadsWorkspace},
		{"a grading command", graded, runfiles.ReadsVendorState, runfiles.ReadsVendorState},
		{"a grading command's requests", r.Graded("orders").Requests().OK().Exists(), runfiles.ReadsVendorState, runfiles.ReadsVendorState},
		{"a reply", r.Replies().Text(Contains("done")).Exists(), runfiles.ReadsReply, runfiles.ReadsReply},
		{"a reply quoting the response", r.Replies().Text(Contains(reqs.Resp("id"))).Exists(), runfiles.ReadsResponse, runfiles.ReadsResponse},
		{"a conversation judge", Judge("the reply is polite"), runfiles.ReadsReply, ""},
		{"custom code", Custom("x", func(*Record) bool { return true }), runfiles.ReadsOther, ""},
		{"declared custom code", Custom("x", func(*Record) bool { return true }).ProvesOutcome(), runfiles.ReadsDeclared, runfiles.ReadsDeclared},
		{"not", resp.Not(), runfiles.ReadsResponse, ""},
		{"both", Both(status, file), runfiles.ReadsWorkspace, runfiles.ReadsWorkspace},
		{"both with a not", Both(status, file.Not()), runfiles.ReadsWorkspace, runfiles.ReadsActivity},
		{"either", Either(status, file), runfiles.ReadsActivity, runfiles.ReadsActivity},
		{"either of two proofs", Either(output, file), runfiles.ReadsWorkspace, runfiles.ReadsWorkspace},
		{"exactly none", r.Workspace().Files("*.py").Content(Contains("x")).Exactly(0), runfiles.ReadsWorkspace, ""},
		{"an absent response", reqs.WithResp("error", Absent()).Exists(), runfiles.ReadsResponse, runfiles.ReadsActivity},
		{"a response not matching", reqs.WithResp("status", Not(Eq("failed"))).Exists(), runfiles.ReadsResponse, runfiles.ReadsActivity},
		{"a literal or a response", r.Replies().Text(AnyOf(Contains("done"), Contains(reqs.Resp("id")))).Exists(), runfiles.ReadsResponse, runfiles.ReadsReply},
		{"one of a literal or a response", That("x", r.FinalReply().Said(), OneOf("done", reqs.Resp("id"))), runfiles.ReadsResponse, runfiles.ReadsReply},
		{"a state value", That("x", r.State("order"), Eq("o-1")), runfiles.ReadsOther, runfiles.ReadsOther},
		{"a count of responses", That("n", reqs.RespAll("items.*.id").Count(), Eq(5.0)), runfiles.ReadsResponse, runfiles.ReadsResponse},
		{"responses each", reqs.RespAll("items.*.ok").Each(Eq(true)), runfiles.ReadsResponse, runfiles.ReadsResponse},
		{"or of two sets", reqs.WithResp("id", Present()).Or(reqs.OK()).Exists(), runfiles.ReadsActivity, runfiles.ReadsActivity},
		{"web search results", r.Searches().Result(Contains("acme")).Exists(), runfiles.ReadsActivity, runfiles.ReadsActivity},
	} {
		if tc.a.reads != tc.reads || tc.a.proves != tc.proves {
			t.Errorf("%s: reads %q proves %q, want %q and %q", tc.name, tc.a.reads, tc.a.proves, tc.reads, tc.proves)
		}
	}
}

// A requirement proves the case's task only when it reads proving evidence, decides and is the
// case's own: the vendor's answer proves it only for a one-off case, a never never does.
func TestVerdictProves(t *testing.T) {
	api := Host("api.acme.example").Any()
	check := func(t *T, r *Record) {
		t.Require(r.Requests().To(api).WithResp("id", Present()).Exists().As("the API returned an ID"))
		t.Require(r.Commands().Output(Contains("total")).Exists().As("printed the total"))
		t.Never(r.Commands().Output(Contains("Traceback")).Exists().As("no traceback"))
		t.Require(r.Requests().To(api).OK().Exists().As("called the API"))
	}
	for _, oneOff := range []bool{false, true} {
		c := Case{ID: "use/x", OneOff: oneOff, Check: check}
		v := judgeCase(newFake("").record(), c, nil)
		got := map[string]bool{}
		for _, a := range v.Assertions {
			got[a.Name] = a.Proves
		}
		want := map[string]bool{"the API returned an ID": oneOff, "printed the total": true, "no traceback": false, "called the API": false}
		for k, w := range want {
			if got[k] != w {
				t.Errorf("one-off %v: %q proves %v, want %v", oneOff, k, got[k], w)
			}
		}
	}
}

// validate warns about a case none of whose paths proves its task: a proving requirement under a
// Branch doesn't cover the path where it isn't taken; a Switch whose every arm proves it does.
func TestProofWarning(t *testing.T) {
	api := Host("api.acme.example").Any()
	proving := func(r *Record) Assertion { return r.Commands().Output(Contains("total")).Exists() }
	cond := func(r *Record) Assertion { return r.Requests().To(api).Exists() }
	for _, tc := range []struct {
		name  string
		check func(t *T, r *Record)
		want  string
	}{
		{"nothing proves", func(t *T, r *Record) { t.Require(r.Requests().To(api).OK().Exists()) }, "no check proves the task was done:"},
		{"a never only", func(t *T, r *Record) { t.Never(proving(r)) }, "no check proves the task was done:"},
		{"top level", func(t *T, r *Record) { t.Require(proving(r)) }, ""},
		{"under a branch", func(t *T, r *Record) { t.Branch(cond(r), func(t *T) { t.Require(proving(r)) }) }, "on every path"},
		{"every arm", func(t *T, r *Record) {
			t.Switch(When(cond(r), func(t *T) { t.Require(proving(r)) }), Otherwise(func(t *T) { t.Require(proving(r)) }))
		}, ""},
		{"an arm without", func(t *T, r *Record) {
			t.Switch(When(cond(r), func(t *T) { t.Require(proving(r)) }), Otherwise(nil))
		}, "on every path"},
		{"advising", func(t *T, r *Record) { t.Require(proving(r).Advises()); t.Require(cond(r)) }, "no check proves"},
	} {
		got := proofWarning(Case{ID: "use/x", Check: tc.check}, nil)
		if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s: warning %q, want %q", tc.name, got, tc.want)
		}
	}
	if w := proofWarning(Case{ID: "use/x", Skip: "draft", Check: func(t *T, r *Record) { t.Require(cond(r)) }}, nil); w != "" {
		t.Errorf("a skipped case warned: %s", w)
	}
	if w := proofWarning(Case{ID: "use/x", OneOff: true, Check: func(t *T, r *Record) {
		t.Require(r.Requests().To(api).WithResp("id", Present()).Exists())
	}}, nil); w != "" {
		t.Errorf("a one-off case proven by the response warned: %s", w)
	}
	// The suite's Verdicts: a judged deliverable check that only advises proves nothing.
	s := NewSuite(Product{Name: "P"}, Verdicts(Decide, Advise))
	if w := proofWarning(Case{ID: "use/x", Check: func(t *T, r *Record) {
		t.Require(Judge("it printed the total", func(c *judgeConfig) { c.deliverable = nil }))
		t.Require(cond(r))
	}}, s); !strings.Contains(w, "no check proves") {
		t.Errorf("an advising judge counted: %q", w)
	}
}

// A guard a deciding never names is recorded on the assertion, for the judge.
func TestBlockedByNamesItsGuard(t *testing.T) {
	g := Block("no deletes", "DELETE", Host("api.acme.example").Any())
	r := newFake("").record()
	if a := r.Requests().BlockedBy(g).Exists(); len(a.guards) != 1 || a.guards[0] != "no deletes" {
		t.Errorf("guards %v", a.guards)
	}
	if a := r.Requests().Blocked().Exists().Not(); len(a.guards) != 1 || a.guards[0] != "*" {
		t.Errorf("guards %v", a.guards)
	}
	if !g.Constraint().constraint || g.constraint {
		t.Error("Constraint")
	}
}
