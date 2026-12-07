package common

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness/lineio"
	"github.com/standardax/sax/internal/sandbox"
)

// TurnError is a turn its harness reported failed (an error result, a failed turn, a non-zero
// exit): Harness is the driver's name in its messages ("claudecode", "codex", "agy", "opencode",
// "pi", "cursor"), and Detail what the harness said.
type TurnError struct{ Harness, Detail string }

// Error is "<Harness>: the turn failed: " and the detail.
func (e *TurnError) Error() string { return e.Harness + ": the turn failed: " + e.Detail }

// RunTurn runs a turn's command (argv in dir, stdin on its stdin) and gives each line of its
// output to line as it arrives, with its offset from the turn's start. It returns the output as
// received (raw, kept for the run folder), what of it was cut (cut, lineio.Transcript.Note), and
// the command's result and error, which the driver reads after its parser's.
func RunTurn(ctx context.Context, ex sandbox.Execer, argv []string, dir string, stdin []byte,
	line func(at time.Duration, l []byte)) (raw []byte, cut string, res sandbox.ExecResult, err error) {
	start := time.Now()
	var t lineio.Transcript
	w := lineio.NewWriter(func(l []byte) {
		t.Add(l)
		line(time.Since(start), l)
	})
	res, err = ex.Exec(ctx, argv, sandbox.ExecOptions{Dir: dir, Stdin: stdin, Stdout: w})
	w.Flush()
	return t.Bytes(), t.Note(w), res, err
}

// Version is a harness's version, read once per session from its CLI. Its zero value is ready
// to use: a session's Version starts empty.
type Version struct{ v string }

// Set is the version as the harness's own output gave it: no read needed.
func (v *Version) Set(s string) { v.v = s }

// Get is the version: read the first time it's asked for, by running argv ("claude --version")
// and picking it out of the output's fields with pick. A read that fails, or picks "", is tried
// again the next time.
func (v *Version) Get(ctx context.Context, ex sandbox.Execer, argv []string, pick func(fields []string) string) string {
	if v.v != "" {
		return v.v
	}
	res, err := ex.Exec(ctx, argv, sandbox.ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	if f := strings.Fields(string(res.Stdout)); len(f) > 0 {
		v.v = pick(f)
	}
	return v.v
}

// FirstField is the first of a version's fields ("2.1.336 (Claude Code)").
func FirstField(f []string) string { return f[0] }

// LastField is the last of a version's fields ("codex-cli 0.173.0").
func LastField(f []string) string { return f[len(f)-1] }

// LastFieldNoV is the last of a version's fields without a leading "v" ("v1.19.6").
func LastFieldNoV(f []string) string { return strings.TrimPrefix(f[len(f)-1], "v") }

// UsageDelta is a turn's usage from a harness that reports its session's running total: total
// less the previous turn's, or total itself when it's below prev in any field (not a running
// total after all).
func UsageDelta[U any](total, prev U, less func(U, U) bool, minus func(U, U) U) U {
	if less(total, prev) {
		return total
	}
	return minus(total, prev)
}

// SortByAt sorts s by at, stably: a turn's events into time order, ties in the order they came.
func SortByAt[T any](s []T, at func(T) time.Duration) {
	sort.SliceStable(s, func(i, j int) bool { return at(s[i]) < at(s[j]) })
}
