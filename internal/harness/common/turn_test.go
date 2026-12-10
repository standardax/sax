package common

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// scripted is a sandbox whose commands print out, in turn, and fail when out is "".
type scripted struct {
	out   []string
	calls int
}

func (s *scripted) Exec(_ context.Context, _ []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	o := s.out[s.calls]
	s.calls++
	if o == "" {
		return sandbox.ExecResult{}, errors.New("failed")
	}
	if opt.Stdout != nil {
		opt.Stdout.Write([]byte(o))
		return sandbox.ExecResult{}, nil
	}
	return sandbox.ExecResult{Stdout: []byte(o)}, nil
}

// RunTurn gives each line as it arrives and returns the output as received.
func TestRunTurn(t *testing.T) {
	var lines []string
	raw, cut, _, err := RunTurn(context.Background(), &scripted{out: []string{"a\nb"}}, []string{"x"}, "/work", nil,
		func(_ time.Duration, l []byte) { lines = append(lines, string(l)) })
	if err != nil || string(raw) != "a\nb" || cut != "" || strings.Join(lines, "|") != "a\n|b" {
		t.Errorf("raw %q, cut %q, lines %q, err %v", raw, cut, lines, err)
	}
}

// A version is read once; a read that failed is tried again; one the output gave isn't read.
func TestVersion(t *testing.T) {
	sb := &scripted{out: []string{"", "tool v1.2.3\n", "tool v9\n"}}
	var v Version
	argv := []string{"tool", "--version"}
	for i, want := range []string{"", "1.2.3", "1.2.3"} {
		if got := v.Get(context.Background(), sb, argv, LastFieldNoV); got != want {
			t.Errorf("read %d: %q, want %q", i, got, want)
		}
	}
	if sb.calls != 2 {
		t.Errorf("%d reads", sb.calls)
	}
	var given Version
	given.Set("2.0")
	if got := given.Get(context.Background(), sb, argv, FirstField); got != "2.0" || sb.calls != 2 {
		t.Errorf("given %q, %d reads", got, sb.calls)
	}
}

// A turn's usage is the total less the previous turn's, or the total when it isn't a running one.
func TestUsageDelta(t *testing.T) {
	less := func(a, b int) bool { return a < b }
	minus := func(a, b int) int { return a - b }
	if UsageDelta(10, 4, less, minus) != 6 || UsageDelta(3, 4, less, minus) != 3 {
		t.Error("delta")
	}
}

// A turn's error is each driver's message as before the drivers shared it.
func TestTurnError(t *testing.T) {
	for h, want := range map[string]string{
		"claudecode": "claudecode: the turn failed: max turns",
		"codex":      "codex: the turn failed: max turns",
		"cursor":     "cursor: the turn failed: max turns",
	} {
		var err error = &TurnError{Harness: h, Detail: "max turns"}
		var te *TurnError
		if !errors.As(err, &te) || err.Error() != want {
			t.Errorf("%s: %q, want %q", h, err.Error(), want)
		}
	}
	if WorkDir("") != "/work" || WorkDir("/work/repo") != "/work/repo" {
		t.Errorf("WorkDir: %q, %q", WorkDir(""), WorkDir("/work/repo"))
	}
}

// ExitError ranks a turn's errors: a command that couldn't run (with the parse's error kept), a
// stream with no end (with the exit and stderr), a non-zero exit after a clean parse, else the
// parse's own error.
func TestExitError(t *testing.T) {
	noEnd := errors.New("x: the stream ended without a result")
	ran := errors.New("docker gone")
	failed := &TurnError{Harness: "x", Detail: "boom"}
	exit2 := sandbox.ExecResult{ExitCode: 2, Stderr: []byte("bad flag\n")}
	for _, c := range []struct {
		name            string
		res             sandbox.ExecResult
		exec, parse     error
		want            string
		isNoEnd, isExec bool
	}{
		{"not run, parse failed", exit2, ran, noEnd, "x: running x-cli: docker gone\nx: the stream ended without a result", true, true},
		{"not run", sandbox.ExecResult{}, ran, nil, "x: running x-cli: docker gone", false, true},
		{"no end", exit2, nil, noEnd, "x: the stream ended without a result (exit 2): bad flag", true, false},
		{"no end, wrapped", exit2, nil, fmt.Errorf("%w: why", noEnd), "x: the stream ended without a result: why (exit 2): bad flag", true, false},
		{"exit after a clean parse", exit2, nil, nil, "x: the turn failed: x-cli exited 2: bad flag", false, false},
		{"the turn's own failure", exit2, nil, failed, "x: the turn failed: boom", false, false},
		{"clean", sandbox.ExecResult{}, nil, nil, "", false, false},
	} {
		err := ExitError("x", "x-cli", c.res, c.exec, c.parse, noEnd)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.want || errors.Is(err, noEnd) != c.isNoEnd || errors.Is(err, ran) != c.isExec {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if err := ExitError("x", "x-cli", exit2, nil, failed, noEnd); err != error(failed) {
		t.Errorf("a parse's TurnError is replaced: %v", err)
	}
	if err := ExitError("x", "x-cli", sandbox.ExecResult{}, nil, nil, nil); err != nil {
		t.Errorf("no sentinel: %v", err)
	}
}
