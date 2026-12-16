package agy

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/sandbox"
)

const (
	convID      = `"conversation_id":"11111111-2222-4333-8444-000000000001"`
	userStep    = `{"event":"step_update","step_update":{` + convID + `,"step_index":0,"state":"DONE","step_type":"user_input"}}`
	errStep1    = `{"event":"step_update","step_update":{` + convID + `,"step_index":1,"state":"DONE","step_type":"error_message","duration_seconds":0}}`
	errStep2    = `{"event":"step_update","step_update":{` + convID + `,"step_index":2,"state":"DONE","step_type":"error_message","duration_seconds":0}}`
	answerStep  = `{"event":"step_update","step_update":{` + convID + `,"step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":900,"output_tokens":40,"total_tokens":940}}}`
	forbidden   = `{"event":"result","result":{` + convID + `,"status":"ERROR","response":"","error":"agent executor error: Error 403, Message: stopped, Status: PERMISSION_DENIED","usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0},"finished_reason":"error"}}`
	exhausted   = `{"event":"result","result":{` + convID + `,"status":"ERROR","response":"","error":"agent executor error: Error 429, Message: Resource has been exhausted, Status: RESOURCE_EXHAUSTED","usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0},"finished_reason":"error"}}`
	agyFakeWait = 5 * time.Second
)

// retrySandbox plays one agy turn: it writes lines, then, when hold is set, waits as agy does
// between its retries, until the turn's context ends (the check ended it) or agyFakeWait passes,
// and writes after (agy's later steps and result).
type retrySandbox struct {
	lines, after []string
	hold         bool
	killed       atomic.Int32
	canceled     atomic.Bool
}

func (f *retrySandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) == 2 && argv[1] == "--version" {
		return sandbox.ExecResult{Stdout: []byte("1.5.30\n")}, nil
	}
	for _, l := range f.lines {
		opt.Stdout.Write([]byte(l + "\n"))
		time.Sleep(5 * time.Millisecond)
	}
	if f.hold {
		select {
		case <-ctx.Done():
			f.canceled.Store(true)
			return sandbox.ExecResult{ExitCode: -1}, ctx.Err()
		case <-time.After(agyFakeWait):
		}
	}
	for _, l := range f.after {
		opt.Stdout.Write([]byte(l + "\n"))
	}
	return sandbox.ExecResult{ExitCode: 1}, nil
}

// checker is a ProviderRefused that answers each call with the next of its statuses (the last
// one again once they run out), counting its calls.
type checker struct {
	mu       sync.Mutex
	statuses []int
	calls    int
}

func (c *checker) check(ctx context.Context, since time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	st := c.statuses[min(c.calls, len(c.statuses))-1]
	return st
}

func providerSession(sb *retrySandbox, c *checker) *Session {
	s := New(sb, "gemini-4-neon-medium")
	s.prices = map[string]price.Price{"gemini-4-neon-medium": neon["gemini-4-neon-low"]}
	s.providerRefused = c.check
	s.killProcs = func(context.Context) error { sb.killed.Add(1); return nil }
	s.checkEvery = 10 * time.Millisecond
	return s
}

// The provider refused the turn's first model call (429 or 529, the proxy says): the check stops
// agy in the sandbox and ends the turn at once, as the provider's rate limit, with no spend.
func TestProviderRefusalEndsTheTurn(t *testing.T) {
	for _, st := range []int{429, 529} {
		sb := &retrySandbox{lines: []string{userStep, errStep1}, hold: true, after: []string{errStep2, exhausted}}
		c := &checker{statuses: []int{st}}
		s := providerSession(sb, c)
		began := time.Now()
		res, err := s.Turn(context.Background(), "start", "go")
		if took := time.Since(began); took > agyFakeWait/2 {
			t.Errorf("%d: the turn took %s: agy's retries weren't cut", st, took)
		}
		if !common.ProviderLimited(err) || !strings.Contains(err.Error(), "sax ended agy's own retries") {
			t.Errorf("%d: err %v", st, err)
		}
		if sb.killed.Load() != 1 || !sb.canceled.Load() {
			t.Errorf("%d: killed %d, canceled %v", st, sb.killed.Load(), sb.canceled.Load())
		}
		if res.Unpriced != "" || res.CostUSD != 0 || res.Usage != nil || res.Version != "1.5.30" {
			t.Errorf("%d: spend unknown %q, cost %v, usage %v, version %q", st, res.Unpriced, res.CostUSD, res.Usage, res.Version)
		}
	}
}

// The proxy's line can lag the step: a check that sees the refusal on a later try still cuts.
func TestProviderRefusalOnALaterTry(t *testing.T) {
	sb := &retrySandbox{lines: []string{userStep, errStep1}, hold: true, after: []string{exhausted}}
	c := &checker{statuses: []int{0, 0, 429}}
	if _, err := providerSession(sb, c).Turn(context.Background(), "start", "go"); !common.ProviderLimited(err) || sb.killed.Load() != 1 {
		t.Errorf("err %v, killed %d", err, sb.killed.Load())
	}
}

// What the provider check leaves to agy: a failure that isn't the provider's limit (a 403 agy
// fails on at once), an error step after the model answered, a turn with no check, and a turn
// whose own context ended while the check ran.
func TestProviderCheckLeavesOtherFailures(t *testing.T) {
	// A 403: the proxy shows no 429, agy's own result says what failed.
	sb := &retrySandbox{lines: []string{userStep, errStep1, forbidden}}
	c := &checker{statuses: []int{0}}
	began := time.Now()
	_, err := providerSession(sb, c).Turn(context.Background(), "start", "go")
	if err == nil || common.ProviderLimited(err) || !strings.Contains(err.Error(), "PERMISSION_DENIED") || sb.killed.Load() != 0 {
		t.Errorf("403: err %v, killed %d", err, sb.killed.Load())
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("403: the turn waited %s for the check", took)
	}
	// The model answered before the error step: never checked.
	sb = &retrySandbox{lines: []string{userStep, answerStep, errStep2}, after: []string{exhausted}}
	c = &checker{statuses: []int{429}}
	_, err = providerSession(sb, c).Turn(context.Background(), "start", "go")
	if c.calls != 0 || sb.killed.Load() != 0 || err == nil || strings.Contains(err.Error(), "sax ended") {
		t.Errorf("after an answer: checks %d, killed %d, err %v", c.calls, sb.killed.Load(), err)
	}
	// No check (another sandbox, a test): agy's own retries run, and its result decides.
	sb = &retrySandbox{lines: []string{userStep, errStep1, errStep2, exhausted}}
	s := New(sb, "gemini-4-neon-medium")
	if _, err := s.Turn(context.Background(), "start", "go"); !common.ProviderLimited(err) || strings.Contains(err.Error(), "sax ended") {
		t.Errorf("no check: err %v", err)
	}
	// The turn's own context ended while the check waited: the turn's error, not the provider's.
	ctx, cancel := context.WithCancel(context.Background())
	sb = &retrySandbox{lines: []string{userStep, errStep1}, hold: true}
	c = &checker{statuses: []int{0}}
	s = providerSession(sb, c)
	s.checkEvery = 50 * time.Millisecond
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	_, err = s.Turn(ctx, "start", "go")
	if err == nil || strings.Contains(err.Error(), "sax ended") || !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: err %v", err)
	}
}

// A turn agy's print timeout ends after the proxy held its model calls for their provider 30 s or
// more is the provider's, as a refused turn is (common.ProviderLimited): its limit was set when the
// turn began, so the wait came out of the agent's time. A shorter wait leaves it the time limit's.
func TestPrintTimeoutAfterProviderHeld(t *testing.T) {
	for _, tc := range []struct {
		held     time.Duration
		provider bool
	}{{0, false}, {29 * time.Second, false}, {30 * time.Second, true}, {4 * time.Minute, true}} {
		f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "print_timeout.jsonl")}, exits: []int{3}, stderr: "[agy] print timeout after 30s\n"}
		s := New(f, "gemini-4-neon-medium")
		now := time.Now()
		s.now = func() time.Time { return now }
		var since time.Time
		s.providerWait = func(_ context.Context, t time.Time) time.Duration { since = t; return tc.held }
		ctx, cancel := context.WithDeadline(context.Background(), now.Add(10*time.Minute))
		_, err := s.turn(ctx, "install it")
		cancel()
		if got := common.ProviderLimited(err); got != tc.provider || got == errors.Is(err, ErrPrintTimeout) || common.ProviderHeldCut(err) != tc.provider {
			t.Errorf("held %s: %v", tc.held, err)
		}
		if !since.Equal(now) {
			t.Errorf("held %s: read since %s, want the turn's start", tc.held, since)
		}
	}
}
