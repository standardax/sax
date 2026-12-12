package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/rec"
)

// failingSess plays turns that succeed until the turn numbered failAt (1 is the first), which
// ends with err, after spending cost.
type failingSess struct {
	failAt, turns int
	cost          float64
	err           error
	failing       func() // what the proxy records as the turn fails
}

func (f *failingSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	f.turns++
	if f.turns == f.failAt {
		if f.failing != nil {
			f.failing()
		}
		return harnessapi.TurnResult{CostUSD: f.cost}, f.err
	}
	return harnessapi.TurnResult{Reply: "done " + name, CostUSD: f.cost}, nil
}

// limited429 is the proxy's record of the harness's own request the provider answered 429.
const limited429 = `{"t":"{{now}}","request":{"method":"POST","url":"https://generativelanguage.googleapis.com/v1beta/models/x:streamGenerateContent","status":429,"harness_traffic":true,"using":["harness"]}}` + "\n"

// runFailing runs spec's start (and a follow-up, when drive asks for it) on sess, its proxy's
// record holding a provider's 429 to the harness.
func runFailing(t *testing.T, id string, sess *failingSess, drive func(Handle)) Result {
	t.Helper()
	return runFailingWith(t, id, sess, drive, limited429)
}

// runFailingWith is runFailing with requests as the proxy's record.
func runFailingWith(t *testing.T, id string, sess *failingSess, drive func(Handle), requests string) Result {
	t.Helper()
	spec := testSpec(t, id)
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	sess.failing = func() {
		now := time.Now().UTC()
		r := strings.ReplaceAll(requests, "{{now}}", now.Format(time.RFC3339Nano))
		inst.mu.Lock()
		inst.proxy["requests.jsonl"] = []byte(strings.ReplaceAll(r, "{{later}}", now.Add(time.Second).Format(time.RFC3339Nano)))
		inst.mu.Unlock()
	}
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess, Instance: inst}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: drive, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

const gemini429 = "agent executor error: generating and executing: Error 429, Message: Resource has been exhausted (e.g. check quota)., Status: RESOURCE_EXHAUSTED"

// A turn the model provider refused for a rate limit or quota is the run's provider's fault alone:
// the record says so (rec.IncompleteProvider), with the turn's reason, so sax-check's later steps
// (other harnesses, other providers) still run. A later turn's failure is marked the same way.
func TestProviderLimitIsMarked(t *testing.T) {
	res := runFailing(t, "provider/start", &failingSess{failAt: 1, cost: 0.01, err: &common.TurnError{Harness: "agy", Detail: gemini429}}, startOnly)
	r := res.Record
	if !strings.HasPrefix(r.Incomplete, "turn start: agy: the turn failed: ") || !strings.Contains(r.Incomplete, "RESOURCE_EXHAUSTED") ||
		r.IncompleteKind != rec.IncompleteProvider || r.Stopped != "" {
		t.Fatalf("incomplete %q, kind %q, stopped %q", r.Incomplete, r.IncompleteKind, r.Stopped)
	}
	if r.AgentUSD != 0.01 {
		t.Errorf("agent spend %v: the failed turn's reported spend is counted", r.AgentUSD)
	}
	followUp := func(h Handle) {
		h.Start("Do the task.", nil, nil)
		h.Turn("say", "more", "Go on.")
	}
	res = runFailing(t, "provider/later", &failingSess{failAt: 2, err: &common.TurnError{Harness: "claudecode",
		Detail: `success: API Error: 429 {"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`}}, followUp)
	if r := res.Record; !strings.HasPrefix(r.Incomplete, "turn more: claudecode: the turn failed:") || r.IncompleteKind != rec.IncompleteProvider || len(r.Turns) != 2 {
		t.Fatalf("later turn: incomplete %q, kind %q, %d turns", r.Incomplete, r.IncompleteKind, len(r.Turns))
	}
}

// Any other failure is not the provider's: a turn that failed otherwise, an error that isn't a
// failed turn whatever it says, a provider's limit after the run was already incomplete, or a run
// whose reason the case set after it. Each still stops sax-check's later steps.
func TestProviderLimitNotMarked(t *testing.T) {
	for name, err := range map[string]error{
		"another failed turn":   &common.TurnError{Harness: "codex", Detail: "turn failed"},
		"not a failed turn":     errors.New("running agy: Error 429 RESOURCE_EXHAUSTED"),
		"a turn that timed out": &common.TurnError{Harness: "agy", Detail: "agy ended the turn at a print timeout sax didn't set"},
	} {
		res := runFailing(t, "provider/not", &failingSess{failAt: 1, err: err}, startOnly)
		if r := res.Record; r.Incomplete == "" || r.IncompleteKind != "" {
			t.Errorf("%s: incomplete %q, kind %q", name, r.Incomplete, r.IncompleteKind)
		}
	}
	// The failed turn names a rate limit, but the proxy's record shows no provider refusing the
	// harness: the words may be the model's own (a reply quoting a vendor's 429).
	for name, requests := range map[string]string{
		"no 429":         "",
		"a vendor's 429": strings.Replace(limited429, `"harness_traffic":true`, `"harness_traffic":false`, 1),
		"sax's own 429":  strings.Replace(limited429, `"harness_traffic":true`, `"harness_traffic":true,"refused":"cap"`, 1),
		// The provider answered again after its 429: the turn failed for something else.
		"telemetry's 429": strings.Replace(limited429, `,"using":["harness"]`, "", 1),
		"answered after":  limited429 + strings.Replace(strings.Replace(limited429, `"status":429`, `"status":200`, 1), "{{now}}", "{{later}}", 1),
	} {
		res := runFailingWith(t, "provider/unseen", &failingSess{failAt: 1, err: &common.TurnError{Harness: "claudecode",
			Detail: "error_during_execution: the API answered 429 Too Many Requests"}}, startOnly, requests)
		if r := res.Record; r.Incomplete == "" || r.IncompleteKind != "" {
			t.Errorf("%s: incomplete %q, kind %q", name, r.Incomplete, r.IncompleteKind)
		}
	}
	// The case's own reason, set after the provider's limit.
	res := runFailing(t, "provider/case", &failingSess{failAt: 1, err: &common.TurnError{Harness: "agy", Detail: gemini429}}, func(h Handle) {
		h.Start("Do the task.", nil, nil)
		h.SetIncomplete("the case couldn't tell")
	})
	if r := res.Record; r.Incomplete != "the case couldn't tell" || r.IncompleteKind != "" {
		t.Errorf("case reason: incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}
	// Interrupted: the run's context ended, so the turn's failure may be the interruption's.
	spec := testSpec(t, "provider/interrupted")
	ctx, cancel := context.WithCancel(context.Background())
	sess := &failingSess{failAt: 1, err: &common.TurnError{Harness: "agy", Detail: gemini429}}
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess}, nil })
	res, _ = Run(ctx, spec, Hooks{Drive: func(h Handle) { h.Start("Do the task.", nil, nil); cancel() }, Judge: passIfReplies})
	cancel()
	if r := res.Record; r != nil && r.IncompleteKind != "" {
		t.Errorf("interrupted: incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}
}
