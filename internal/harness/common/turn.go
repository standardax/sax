package common

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness/lineio"
	"github.com/standardax/sax/internal/sandbox"
)

// TurnError is a turn its harness reported failed (an error result, a failed turn, a non-zero
// exit): Harness is the driver's name in its messages ("claudecode", "codex", "agy", "opencode",
// "pi", "cursor"), and Detail what the harness said.
type TurnError struct {
	Harness, Detail string
	// ProviderHeld says the harness's own time limit ended the turn after the proxy held its model
	// calls through their provider's refusals: the provider's, though its last call may have been
	// answered (the runner reads the held time from the record, not the last status).
	ProviderHeld bool
}

// ProviderHeldCut reports whether err is a turn the harness's own time limit ended after the proxy
// held its model calls (TurnError.ProviderHeld).
func ProviderHeldCut(err error) bool {
	var te *TurnError
	return errors.As(err, &te) && te.ProviderHeld
}

// Error is "<Harness>: the turn failed: " and the detail.
func (e *TurnError) Error() string { return e.Harness + ": the turn failed: " + e.Detail }

// ExitError is a turn's error once its command (res, execErr) and its parser (parseErr) are done,
// for a driver whose CLI ends a turn plainly (Pi, OpenCode, Cursor): a command that couldn't run
// is that error with the parse's joined; a stream with no end (parseErr is noResult) adds the exit
// code and the end of stderr; a clean parse with a non-zero exit is a *TurnError. harness is the
// driver's name in messages, cli its command's.
func ExitError(harness, cli string, res sandbox.ExecResult, execErr, parseErr, noResult error) error {
	switch {
	case execErr != nil:
		return errors.Join(fmt.Errorf("%s: running %s: %w", harness, cli, execErr), parseErr) // what the parse said too
	case noResult != nil && errors.Is(parseErr, noResult):
		return fmt.Errorf("%w (exit %d): %s", parseErr, res.ExitCode, Tail(res.Stderr, 2000))
	case parseErr == nil && res.ExitCode != 0:
		return &TurnError{Harness: harness, Detail: fmt.Sprintf("%s exited %d: %s", cli, res.ExitCode, Tail(res.Stderr, 2000))}
	}
	return parseErr
}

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

// ProviderLimited reports whether err is a failed turn (*TurnError) whose harness said the model
// provider refused it for a rate limit, a quota or its own capacity (providerLimitRE). Only a
// failed turn's own detail counts: an error that isn't one (a command that couldn't run) never
// does, whatever its text.
func ProviderLimited(err error) bool {
	var te *TurnError
	return errors.As(err, &te) && providerLimitRE.MatchString(te.Detail)
}

// providerLimitRE is how the model providers word a rate limit, a quota or their capacity in a
// harness's failed turn: Gemini's RESOURCE_EXHAUSTED, Anthropic's rate_limit_error and
// overloaded_error, OpenAI's rate limit, insufficient_quota and usage limit, and an HTTP
// 429 named as a status ("Error 429", "status 429", "429 Too Many Requests").
var providerLimitRE = regexp.MustCompile(`(?i)resource[_ ]exhausted|\brate[_ -]?limit|overloaded_error|too many requests|` +
	`insufficient_quota|\busage[_ ]limit|exceeded your current quota|quota exceeded|` +
	`\b(error|status|status_code|code|http(/[0-9.]+)?)["':= ]*429\b`)
