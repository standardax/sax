package measure

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// A failing grading assertion shows what its grading command recorded: the check's detail, the
// failed checks and stderr of a command that exited non-zero, a check not reported, a checks file
// that couldn't be read, or a command that didn't run. No "last failures" in its place.
func TestFailuresShowGrading(t *testing.T) {
	dir := t.TempDir()
	graded := map[string]rec.GradeResult{
		"app": {ExitCode: 0, Checks: []rec.Check{{Name: "the note is in Neon", OK: true}, {Name: "the note is in Neon", OK: false, Detail: "json_errsave_error"}}},
		"build": {ExitCode: 1, Stderr: "", Stdout: "npm ERR! missing script: build",
			Checks: []rec.Check{{Name: "a", OK: false, Detail: "a broke"}, {Name: "b", OK: true}, {Name: "c", OK: false}}},
		`odd "name"`: {ExitCode: 0, ChecksUnread: "checks.json: unexpected end of JSON input"},
	}
	cases := []struct{ desc, want string }{
		{`grading "app" reported the check "the note is in Neon" ok`, `grading "app": exit 0; the check "the note is in Neon" not ok: json_errsave_error`},
		{`grading "app" reported the check "absent" ok`, `the check "absent" wasn't reported`},
		{`grading "build" passed`, `check "a" not ok: a broke`},
		{`grading "build" passed`, `stdout: npm ERR! missing script: build`},
		{`grading "odd \"name\"" reported the check "x" ok`, `its checks file couldn't be read: checks.json: unexpected end of JSON input`},
		{`grading "lint" passed`, `grading "lint": didn't run`},
		{`grading "build" reported the check "b" ok`, `the check "b" was ok`}, // a never on it: it held
	}
	var as []verdict.Assertion
	for _, c := range cases {
		as = append(as, verdict.Assertion{Kind: "require", Proves: true, Description: c.desc, Name: c.want[:3], Applied: true})
	}
	writeFailRun(t, filepath.Join(dir, "r"), rec.Record{Case: "use/g", Graded: graded,
		Requests: []rec.Request{{Method: "GET", URL: "https://x.example/", Status: 404}},
		Turns:    []rec.Turn{{N: 1, Name: "start", Reply: "done"}}}, &verdict.Run{Assertions: as})
	out := failuresText(t, store.Local{}, []string{dir}, false)
	for _, c := range cases {
		if !strings.Contains(out, c.want) {
			t.Errorf("no %q:\n%s", c.want, out)
		}
	}
	if strings.Contains(out, "nothing matched") || strings.Contains(out, `the check "x" wasn't reported`) {
		t.Errorf("last failures, or a check called unreported when its file couldn't be read:\n%s", out)
	}
	var rep failuresReport
	if err := json.Unmarshal([]byte(failuresText(t, store.Local{}, []string{dir}, true)), &rep); err != nil {
		t.Fatal(err)
	}
	for _, f := range rep.Failures {
		g := f.Samples[0].Grading
		switch {
		case g == nil:
			t.Errorf("%s: no grading", f.Description)
		case strings.Contains(f.Description, "lint"):
			if !g.NotRun || g.ExitCode != nil {
				t.Errorf("a command that didn't run: %+v", g)
			}
		case g.ExitCode == nil:
			t.Errorf("%s: no exit code", f.Description)
		}
	}
}

// The run's last failures are what failed: blocked, an error status or no response; not a
// redirect, a 304 or a WebSocket's 101, nor the harness's or the simulated person's requests.
func TestLastFailuresStatuses(t *testing.T) {
	rc := &rec.Record{Requests: []rec.Request{
		{URL: "https://a/101", Status: 101}, {URL: "https://a/301", Status: 301}, {URL: "https://a/304", Status: 304},
		{URL: "https://a/200", Status: 200}, {URL: "https://a/blocked", Status: 403, Blocked: "no deletes"},
		{URL: "https://a/500", Status: 500}, {URL: "https://a/none", Status: 0},
		{URL: "https://a/harness", Status: 500, Harness: true}, {URL: "https://a/person", Status: 404, Source: "person"},
	}}
	var got []string
	for _, it := range (cleaner{}).lastFailures(rc) {
		got = append(got, strings.Fields(it.Text)[0]) // "<method> <url> -> <status>", the method empty
	}
	if strings.Join(got, " ") != "https://a/blocked https://a/500 https://a/none" {
		t.Errorf("last failures: %v", got)
	}
}

// A run that fails several assertions is one run_context entry in JSON, the samples naming it;
// the text, by assertion, prints its context (the reply, its files, its last failed requests for a
// require that matched nothing) under each failure. An unnamed never assertion reads as the
// checklist names it ("never: …"), with what it matched.
func TestFailuresContextOnce(t *testing.T) {
	dir := t.TempDir()
	var as []verdict.Assertion
	for _, d := range []string{"a reply with text containing \"one\" happened", "a reply with text containing \"two\" happened"} {
		as = append(as, verdict.Assertion{Kind: "require", Proves: true, Description: d, Applied: true})
	}
	as = append(as, verdict.Assertion{Kind: "never", Description: "a request blocked by a guard happened", Applied: true, Holds: true,
		Matched: []verdict.Event{{Kind: "request", Index: 0}}})
	writeFailRun(t, filepath.Join(dir, "r"), rec.Record{Case: "use/c", Harness: rec.Harness{Name: "codex"},
		Requests: []rec.Request{{Method: "DELETE", URL: "https://x.example/1", Status: 403, Blocked: "no deletes", Turn: "start"}},
		Turns:    []rec.Turn{{N: 1, Name: "start", Reply: "a reply worth reading once"}}}, &verdict.Run{Assertions: as})
	out := failuresText(t, store.Local{}, []string{dir}, false)
	if n := strings.Count(out, "a reply worth reading once"); n != 3 {
		t.Errorf("the reply is printed %d times, not once per failure:\n%s", n, out)
	}
	if n := strings.Count(out, "Files: "); n != 3 || strings.Count(out, "Last failed requests") != 2 {
		t.Errorf("each failure's sample doesn't hold its run's context:\n%s", out)
	}
	if !strings.Contains(out, "Req failed: never: a request blocked by a guard happened · 1 of 1 run\n  "+filepath.Join(dir, "r")+"\n    codex\n    matched req 0: DELETE x.example/1 -> 403") {
		t.Errorf("the never assertion's block:\n%s", out)
	}
	var rep failuresReport
	if err := json.Unmarshal([]byte(failuresText(t, store.Local{}, []string{dir}, true)), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.SchemaVersion != OutputVersion || len(rep.RunContext) != 1 {
		t.Fatalf("version %d, run_context %+v", rep.SchemaVersion, rep.RunContext)
	}
	for d, c := range rep.RunContext {
		if c.Harness != "codex" || c.Turns["start"].Reply != "a reply worth reading once" {
			t.Errorf("run_context[%s] = %+v", d, c)
		}
	}
	for _, f := range rep.Failures {
		if s := f.Samples[0]; s.Turn != "start" || rep.RunContext[s.Dir] == nil {
			t.Errorf("a sample names %q, %q", s.Dir, s.Turn)
		}
	}
}

// An excerpt is cut only when it's well over its length: a few bytes over are kept whole.
func TestExcerptSlack(t *testing.T) {
	if s := strings.Repeat("x", excerptLen+10); (cleaner{}).excerpt(s) != s {
		t.Error("cut 10 bytes over")
	}
	if s := strings.Repeat("x", excerptLen+excerptSlack+1); !strings.Contains((cleaner{}).excerpt(s), "bytes…]") {
		t.Error("not cut well over")
	}
}

// A grading command's own request a never assertion matched is described, not left as an index.
func TestDescribeGradeRequest(t *testing.T) {
	rc := &rec.Record{Graded: map[string]rec.GradeResult{"app": {Requests: []rec.Request{{Method: "POST", URL: "https://db.example/sql", Status: 200}}}}}
	if it := (cleaner{}).describeEvent(rc, verdict.Event{Kind: "grade_request", Index: 0, Of: "app"}); !strings.Contains(it.Text, `grading "app": POST https://db.example/sql -> 200`) {
		t.Errorf("%q", it.Text)
	}
}

// A process the trace saw (a deliverable's run) is described by its program, its exit and its turn.
func TestDescribeProcess(t *testing.T) {
	t0 := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	code := 3
	rc := &rec.Record{Started: t0, Turns: []rec.Turn{{Name: "start", Start: 0}, {Name: "2", Start: 10 * time.Second}},
		Trace: &proctrace.Trace{Complete: true, Processes: []proctrace.Process{{Start: t0.Add(12 * time.Second), ExitCode: &code,
			Images: []proctrace.Image{{Argv: []string{"python3", "payout.py"}}}}}}}
	if it := (cleaner{}).describeEvent(rc, verdict.Event{Kind: "process", Index: 0}); it.Text != "process python3 payout.py -> exit 3" || it.Turn != "2" {
		t.Errorf("%q in turn %q", it.Text, it.Turn)
	}
}
