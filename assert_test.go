package sax

import (
	"runtime"
	"strings"
	"testing"
)

func requireHelper(t *T, a Assertion) {
	t.Helper()
	t.Require(a)
}

func TestT(t *testing.T) {
	f := newFake("")
	f.Wording("vague")
	f.Harness("codex")
	f.Request("GET", "https://api.x.com/a", 200, "")
	f.Reply("start", "done")
	r := f.record()

	var helperLine int
	c := Case{ID: "t", Check: func(t *T, r *Record) {
		some := r.Requests().Exists()
		none := r.Requests().Method("DELETE").Exists()
		t.Run("group", func(t *T) {
			t.Require(some)
			t.Run("inner", func(t *T) { t.Never(none) })
		})
		_, _, helperLine, _ = runtime.Caller(0)
		requireHelper(t, some) // reported here
		t.Branch(r.WordingIs("vague"), func(t *T) {
			t.Require(none)
			t.Branch(r.HarnessIs("claude-code"), func(t *T) { t.Require(none) })
		})
		t.Switch(
			When(r.HarnessIs("codex"), func(t *T) { t.Require(some) }),
			When(r.WordingIs("vague"), func(t *T) { t.Require(none) }), // overlaps; the first wins
			Otherwise(func(t *T) { t.Require(none) }),
		)
		t.Require(Either(none, some))
		t.Require(Both(none, some))
		t.Never(Custom("two requests", func(r *Record) bool { return r.Requests().Len() == 2 }))
		t.Metric("n", r.Requests().Len())
		t.Metric("ok", some)
		t.Metric("v", r.Requests().Resp("x"))
		t.Note("wording %s", r.Wording().ID)
		if t.Holds(none) {
			t.Note("unreachable")
		}
	}}
	run := judge(r, c, []baseline{{"bl", func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}}, 0, 0).verdict(false)
	type want struct {
		kind, desc  string
		group       string
		branch      string
		applied     bool
		holds, pass bool
	}
	wants := []want{
		{"require", "a request happened", "group", "", true, true, true},
		{"never", "a DELETE happened", "group/inner", "", true, false, true},
		{"require", "a request happened", "", "", true, true, true},
		{"require", "a DELETE happened", "", `when the wording is "vague"`, true, false, false},
		{"require", "a DELETE happened", "", `when the wording is "vague"|when the harness is "claude-code"`, false, false, true},
		{"require", "a request happened", "", `when the harness is "codex"`, true, true, true},
		{"require", "a DELETE happened", "", `when the wording is "vague"`, false, false, true},
		{"require", "a DELETE happened", "", "otherwise", false, false, true},
		{"require", "either a DELETE happened; or a request happened", "", "", true, true, true},
		{"require", "both a DELETE happened; and a request happened", "", "", true, false, false},
		{"never", "two requests (custom: review the code)", "", "", true, false, true},
		{"require", "a reply happened", "baseline bl", "", true, true, true},
	}
	if len(run.Assertions) != len(wants) {
		t.Fatalf("%d assertions", len(run.Assertions))
	}
	for i, w := range wants {
		a := run.Assertions[i]
		got := want{a.Kind, a.Description, strings.Join(a.Group, "/"), strings.Join(a.Branch, "|"), a.Applied, a.Holds, a.Pass}
		if got != w {
			t.Errorf("assertion %d:\n got %+v\nwant %+v", i, got, w)
		}
	}
	if a := run.Assertions[2]; a.Line != helperLine+1 || !strings.HasSuffix(a.File, "assert_test.go") {
		t.Errorf("helper's assertion reported at %s:%d, want line %d", a.File, a.Line, helperLine+1)
	}
	if !run.Assertions[10].Custom {
		t.Error("Custom isn't marked")
	}
	if len(run.Metrics) != 3 || run.Metrics[0].Value != 1.0 || run.Metrics[1].Value != 1.0 || run.Metrics[2].Value != nil {
		t.Errorf("metrics %+v", run.Metrics)
	}
	if len(run.Notes) != 1 || run.Notes[0] != "wording vague" {
		t.Errorf("notes %v", run.Notes)
	}
	if run.Passed() {
		t.Error("passed")
	}
}

// A metric recorded twice in one run keeps both entries (runs.jsonl numbers the second), and the
// run notes it once: the report counts the first value.
func TestMetricRecordedTwice(t *testing.T) {
	run := judge(newRecord(nil, "", nil), Case{Check: func(t *T, r *Record) {
		t.Metric("calls", 1)
		t.Metric("calls", 2)
		t.Metric("calls", 3)
		t.Run("g", func(t *T) { t.Metric("calls", 4) }) // another group: another metric
	}}, nil, 0, 0).verdict(false)
	if len(run.Metrics) != 4 {
		t.Errorf("metrics %+v", run.Metrics)
	}
	want := `metric "calls" recorded twice in this run; the first value counts`
	if len(run.Notes) != 1 || run.Notes[0] != want {
		t.Errorf("notes %q", run.Notes)
	}
}

func TestCheckPanics(t *testing.T) {
	run := judge(newRecord(nil, "", nil), Case{Check: func(t *T, r *Record) {
		t.Require(r.Requests().Exists())
		var m map[string]int
		m["x"] = 1
	}}, nil, 0, 0).verdict(false)
	if len(run.Assertions) != 2 || run.Assertions[1].Pass || !strings.Contains(run.Assertions[1].Description, "panicked") {
		t.Errorf("%+v", run.Assertions)
	}
}

func TestExecAndGraded(t *testing.T) {
	f := newFake("")
	f.ExecResult("npm test", 0, "ok", map[string]bool{"unit": true, "lint": false})
	f.ExecResult("node verify.mjs", 0, "", nil)
	f.Graded("flow", 0, map[string]bool{"created": true})
	r := f.record()
	tests := r.Exec([]string{"npm", "test", "--", "-x"})
	if tests.ExitCode != 0 || r.Holds(tests.Passed()) || !r.Holds(tests.Check("unit")) || r.Holds(tests.Check("lint")) || r.Holds(tests.Check("none")) {
		t.Error("Exec checks")
	}
	if !r.Holds(r.Exec([]string{"node", "verify.mjs"}).Passed()) || r.Exec([]string{"other"}).ExitCode != 127 {
		t.Error("Exec results")
	}
	if !r.Holds(r.Graded("flow").Passed()) || !r.Holds(r.Graded("flow").Check("created")) || r.Holds(r.Graded("other").Passed()) {
		t.Error("Graded")
	}
}
