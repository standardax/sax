package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// A second grading command under one name doesn't run: its result would replace the first's
// failure. The run is incomplete.
func TestDuplicateGradeNameIsIncomplete(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: time.Now(), Turns: []rec.Turn{{Name: "start"}}}}
	r.collect()
	code := 1
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		c := code
		code = 0
		return sandbox.ExecResult{ExitCode: c}, nil
	}
	r.gradeRun("verify", ExecSpec{Argv: []string{"verify"}})
	r.gradeRun("verify", ExecSpec{Argv: []string{"verify"}})
	if got := r.rec.Graded["verify"].ExitCode; got != 1 {
		t.Errorf("stored exit %d, want the first command's 1", got)
	}
	if !strings.Contains(r.rec.Incomplete, "a second grading command with this name") {
		t.Errorf("incomplete %q", r.rec.Incomplete)
	}
}
