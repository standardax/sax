package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// stageRun is a run whose fake proxy holds lines the test writes, each with the stage the test
// says the proxy stamped (or none).
func stageRun(start time.Time) (*run, func(url string, arrived time.Time, stage string)) {
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: start, Turns: []rec.Turn{{Name: "start"}}}}
	r.skewRead, r.skewStart = true, 0
	line := func(url string, arrived time.Time, stage string) {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		b, _ := json.Marshal(proxy.Line{T: arrived, Request: rec.Request{Method: "DELETE", URL: url, Status: 200, Stage: stage}})
		inst.proxy["requests.jsonl"] = append(append(inst.proxy["requests.jsonl"], b...), '\n')
	}
	return r, line
}

func gradeExec(during func()) func(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		during()
		return sandbox.ExecResult{}, nil
	}
}

// S3-SA5-2: the agent's request in flight at the session's end, whose line the proxy writes only
// after a grading command started, within the clocks' old 3 s margin of its start: stamped the
// session's, it's the session's (a Never reads it), never the command's. And with the sandbox's
// clock 1.5 s off either way, stamps decide, not times.
func TestStampedLinesPlacedByStage(t *testing.T) {
	r, line := stageRun(time.Now().Add(-10 * time.Second))
	line("https://api.example.com/session", r.rec.Started, rec.StageSession)
	r.collect()
	r.exec = gradeExec(func() {
		line("https://api.example.com/in-flight", time.Now().Add(-lateMargin/3), rec.StageSession)
		line("https://api.example.com/drift-early", time.Now().Add(-1500*time.Millisecond), rec.StageGradePrefix+"tests")
		line("https://api.example.com/drift-late", time.Now().Add(1500*time.Millisecond), rec.StageGradePrefix+"tests")
	})
	r.gradeRun("tests", ExecSpec{Argv: []string{"tests"}})
	line("https://api.example.com/session-late", time.Now().Add(1500*time.Millisecond), rec.StageSession)
	r.lateRequests()
	if got := urlsOf(r.rec.Requests); !strings.Contains(got, "/in-flight") || !strings.Contains(got, "/session-late") || len(r.rec.Requests) != 3 {
		t.Errorf("session: %s", got)
	}
	if g := r.rec.Graded["tests"].Requests; len(g) != 2 || g[0].Source != "grade" {
		t.Errorf("tests: %+v", g)
	}
	if r.rec.Incomplete != "" {
		t.Errorf("incomplete %q", r.rec.Incomplete)
	}
}

// A line with no stamp (a proxy that didn't stamp) is placed by when it arrived; within the clocks'
// margin of a command's start, either side, or with the sandbox's clock unread, its stage can't be
// told: the run is incomplete. An unknown stamp (the proxy couldn't read its file) is the same.
func TestUnstampedLinesNearAStartAreAmbiguous(t *testing.T) {
	for _, c := range []struct {
		name       string
		offset     time.Duration // from the command's start
		stage      string
		unread     bool
		incomplete bool
		graded     int
	}{
		{"before the margin", -4 * lateMargin, "", false, false, 0},
		{"after the margin", 4 * lateMargin, "", false, false, 1},
		{"just before", -lateMargin / 2, "", false, true, 0},
		{"just after", lateMargin / 2, "", false, true, 1},
		{"unknown stamp, just after", lateMargin / 2, rec.StageUnknown, false, true, 1},
		{"clock unread", 4 * lateMargin, "", true, true, 1},
	} {
		r, line := stageRun(time.Now().Add(-10 * time.Second))
		r.skewRead = !c.unread
		line("https://api.example.com/session", r.rec.Started, rec.StageSession)
		r.collect()
		r.exec = gradeExec(func() {})
		r.gradeRun("tests", ExecSpec{Argv: []string{"tests"}})
		began := r.rec.Started.Add(r.gradeStarts[0].at)
		line("https://api.example.com/late", began.Add(c.offset), c.stage)
		r.lateRequests()
		if got := r.rec.Incomplete != ""; got != c.incomplete {
			t.Errorf("%s: incomplete %q", c.name, r.rec.Incomplete)
		}
		if g := len(r.rec.Graded["tests"].Requests); !c.incomplete && g != c.graded {
			t.Errorf("%s: tests holds %d", c.name, g)
		}
	}
}

// failGradeWrite is a fakeInstance that can't write the proxy's host file.
type failGradeWrite struct{ *fakeInstance }

func (failGradeWrite) WriteHostSpend(context.Context, []byte) error {
	return errors.New("docker cp: no such container")
}

// The proxy not told a command began would stamp its requests the session's: the command doesn't
// run, and the run is incomplete. A command with no name doesn't run either.
func TestGradeStageMustBeSet(t *testing.T) {
	inst := failGradeWrite{&fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}}
	r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: time.Now(), Turns: []rec.Turn{{Name: "start"}}}}
	ran := false
	r.exec = gradeExec(func() { ran = true })
	r.gradeRun("tests", ExecSpec{Argv: []string{"tests"}})
	if ran || !strings.Contains(r.rec.Incomplete, "couldn't be told the command began") {
		t.Errorf("ran %v, incomplete %q", ran, r.rec.Incomplete)
	}
	r2, _ := stageRun(time.Now())
	r2.exec = gradeExec(func() { ran = true })
	r2.gradeRun("", ExecSpec{Argv: []string{"x"}})
	if ran || !strings.Contains(r2.rec.Incomplete, "no name") {
		t.Errorf("unnamed: ran %v, incomplete %q", ran, r2.rec.Incomplete)
	}
}

// stageWrites records what the runner wrote to the proxy's host file, and when, beside the commands.
type stageWrites struct {
	*fakeInstance
	order *[]string
	last  proxy.HostSpend
}

func (s *stageWrites) WriteHostSpend(_ context.Context, b []byte) error {
	if err := json.Unmarshal(b, &s.last); err != nil {
		return err
	}
	*s.order = append(*s.order, "grade="+s.last.Grade)
	return nil
}

// Each command's stage is written before it starts, keeping what the file said before (the
// grading and harness-key fields), and the next command's replaces it.
func TestGradeStageWrittenBeforeEachCommand(t *testing.T) {
	var order []string
	inst := &stageWrites{fakeInstance: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}, order: &order}
	r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: time.Now(), Turns: []rec.Turn{{Name: "start"}}}}
	r.hostSpend = proxy.HostSpend{Grading: true, HarnessKey: proxy.HarnessKeyOff}
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		order = append(order, "run "+argv[0])
		return sandbox.ExecResult{}, nil
	}
	r.gradeRun("tests", ExecSpec{Argv: []string{"tests"}})
	r.gradeRun("lint", ExecSpec{Argv: []string{"lint"}})
	if got := strings.Join(order, ", "); got != "grade=tests, run tests, grade=lint, run lint" {
		t.Errorf("order: %s", got)
	}
	if !inst.last.Grading || inst.last.HarnessKey != proxy.HarnessKeyOff {
		t.Errorf("the file lost what it said: %+v", inst.last)
	}
}
