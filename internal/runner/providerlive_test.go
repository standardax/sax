package runner

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// callLine is a line of requests.jsonl for a model call that arrived at t.
func callLine(t time.Time, status int, extra string) string {
	return `{"t":"` + t.UTC().Format(time.RFC3339Nano) + `","request":{"method":"POST","url":"https://generativelanguage.googleapis.com/v1beta/models/x:streamGenerateContent","status":` +
		strconv.Itoa(status) + extra + `}}` + "\n"
}

const harnessKey = `,"harness_traffic":true,"using":["harness"]`

// providerRefused applies providerSeen's rule to the proxy's record as it is now: the last of the
// harness's own key-carrying calls since the turn began, refused 429 or 529 by the provider (not
// by sax), with the sandbox's clock corrected.
func TestProviderRefusedLive(t *testing.T) {
	since := time.Now()
	big := `{"t":"` + since.UTC().Format(time.RFC3339Nano) + `","request":{"method":"POST","url":"https://api.vendor.example/upload","status":200,"body":"` +
		strings.Repeat("x", 200<<10) + `"}}` + "\n"
	for _, tc := range []struct {
		name    string
		records string
		skew    time.Duration
		want    int
	}{
		{"a 429", callLine(since.Add(time.Second), 429, harnessKey), 0, 429},
		{"a 529", callLine(since.Add(time.Second), 529, harnessKey), 0, 529},
		{"after a big line", big + callLine(since.Add(time.Second), 429, harnessKey), 0, 429},
		{"answered after", callLine(since.Add(time.Second), 429, harnessKey) + callLine(since.Add(2*time.Second), 200, harnessKey), 0, 0},
		{"written out of order", callLine(since.Add(2*time.Second), 429, harnessKey) + callLine(since.Add(time.Second), 200, harnessKey), 0, 429},
		{"a 403", callLine(since.Add(time.Second), 403, harnessKey), 0, 0},
		{"sax's own 429", callLine(since.Add(time.Second), 429, harnessKey+`,"refused":"cap"`), 0, 0},
		{"a guard's", callLine(since.Add(time.Second), 429, harnessKey+`,"blocked":"no deletes"`), 0, 0},
		{"the key sent elsewhere", callLine(since.Add(time.Second), 429, `,"using":["harness"]`), 0, 0},
		{"telemetry, no key", callLine(since.Add(time.Second), 429, `,"harness_traffic":true`), 0, 0},
		{"an earlier turn's", callLine(since.Add(-time.Minute), 429, harnessKey), 0, 0},
		{"within the margin", callLine(since.Add(-time.Second), 429, harnessKey), 0, 429},
		{"a sandbox clock 10m ahead", callLine(since.Add(10*time.Minute+time.Second), 429, harnessKey), 10 * time.Minute, 429},
		{"a sandbox clock 10m behind", callLine(since.Add(-10*time.Minute+time.Second), 429, harnessKey), -10 * time.Minute, 429},
		{"a skewed earlier call", callLine(since.Add(time.Second), 429, harnessKey), 10 * time.Minute, 0},
		{"nothing yet", "", 0, 0},
		{"an unended line", strings.TrimSuffix(callLine(since.Add(time.Second), 429, harnessKey), "\n"), 0, 0},
	} {
		inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"requests.jsonl": []byte(tc.records)}}
		if got := providerRefused(inst, tc.skew)(context.Background(), since); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
	// It reads on from where it stopped: a line that arrives later counts, the earlier ones still do.
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"requests.jsonl": []byte(callLine(since.Add(time.Second), 200, harnessKey))}}
	check := providerRefused(inst, 0)
	if got := check(context.Background(), since); got != 0 {
		t.Fatalf("before the 429: %d", got)
	}
	inst.mu.Lock()
	inst.proxy["requests.jsonl"] = append(inst.proxy["requests.jsonl"], callLine(since.Add(2*time.Second), 429, harnessKey)...)
	inst.mu.Unlock()
	if got := check(context.Background(), since); got != 429 {
		t.Errorf("after the 429: %d", got)
	}
	// No record: no answer.
	if got := providerRefused(&fakeInstance{proxy: map[string][]byte{}}, 0)(context.Background(), since); got != 0 {
		t.Errorf("no record: %d", got)
	}
}

// agyRetrying plays an agy turn whose first model call Gemini refused: an error_message step,
// then agy waits to retry until the turn is cut. The proxy's record has the 429.
type agyRetrying struct {
	sandboxtest.Fake
	mu      sync.Mutex
	records []byte
	killed  bool
}

func (a *agyRetrying) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) > 1 && argv[1] == "--version" {
		return sandbox.ExecResult{Stdout: []byte("1.5.30\n")}, nil
	}
	a.mu.Lock()
	a.records = []byte(callLine(time.Now(), 429, harnessKey))
	a.mu.Unlock()
	opt.Stdout.Write([]byte(`{"event":"step_update","step_update":{"step_index":0,"state":"DONE","step_type":"user_input"}}` + "\n" +
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"error_message"}}` + "\n"))
	select {
	case <-ctx.Done():
		return sandbox.ExecResult{ExitCode: -1}, ctx.Err()
	case <-time.After(10 * time.Second):
		return sandbox.ExecResult{ExitCode: 1}, nil
	}
}

func (a *agyRetrying) ReadProxyFile(context.Context, string) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.records, nil
}

func (a *agyRetrying) KillProcesses(context.Context) error {
	a.mu.Lock()
	a.killed = true
	a.mu.Unlock()
	return nil
}

// The runner gives the harness's session the live check: agy's session, made as a run makes it,
// ends a turn its provider refused at the start, with the agent's processes stopped, and the
// runner reads the failure as the provider's.
func TestHarnessSessionCutsAProviderRefusal(t *testing.T) {
	sb := &agyRetrying{}
	r := &run{spec: Spec{Harness: "agy", Model: "gemini-4-neon-medium"}, runDir: t.TempDir(), h: lookupHarness("agy")}
	began := time.Now()
	_, err := r.harnessSession(sb).Turn(context.Background(), "start", "go")
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the turn took %s", took)
	}
	sb.mu.Lock()
	killed := sb.killed
	sb.mu.Unlock()
	if !common.ProviderLimited(err) || !strings.Contains(err.Error(), "sax ended agy's own retries") || !killed {
		t.Errorf("err %v, killed %v", err, killed)
	}
}

// A turn the check ended is the provider's fault, by the rule every failed turn goes through.
func TestProviderCutIsMarked(t *testing.T) {
	detail := "the model provider refused the turn's first model call (status 429, a rate limit or quota); sax ended agy's own retries"
	res := runFailing(t, "provider/cut", &failingSess{failAt: 1, err: &common.TurnError{Harness: "agy", Detail: detail}}, startOnly)
	if r := res.Record; r.IncompleteKind != "provider" || !strings.Contains(r.Incomplete, "sax ended agy's own retries") {
		t.Errorf("incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}
}
