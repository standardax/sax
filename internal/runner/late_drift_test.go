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

// The start reading said the clocks agree; by Grade the sandbox's clock is 1.5s behind (a drift
// under maxSkew, which remeasureSkew doesn't correct). A grading command's own request 0.2s after
// it starts carries a time 1.3s before the command's start: the proxy's stage stamp files it the
// command's, never the session's, whatever the clocks say.
func TestDriftNeverFilesAGradingRequestAsTheSessions(t *testing.T) {
	start := time.Now().Add(-10 * time.Second)
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: start, Turns: []rec.Turn{{Name: "start"}}}}
	line := func(method, url string, arrived time.Time) {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		stage := rec.StageSession
		if strings.Contains(url, "grade") {
			stage = rec.StageGradePrefix + "first" // what the proxy stamped: the host had named the command
		}
		b, _ := json.Marshal(proxy.Line{T: arrived, Request: rec.Request{Method: method, URL: url, Status: 200, Stage: stage}})
		inst.proxy["requests.jsonl"] = append(append(inst.proxy["requests.jsonl"], b...), '\n')
	}
	r.skewRead, r.skewStart = true, 0
	line("GET", "https://api.example.com/session", start)
	r.collect()
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		line("DELETE", "https://api.example.com/grade-cleanup", time.Now().Add(200*time.Millisecond-1500*time.Millisecond))
		return sandbox.ExecResult{}, nil
	}
	r.gradeRun("first", ExecSpec{Argv: []string{"first"}})
	// And a leftover of the command's read only after the sandbox stopped: the command's too.
	line("DELETE", "https://api.example.com/grade-leftover", time.Now().Add(-1500*time.Millisecond))
	r.lateRequests()
	if len(r.rec.Requests) != 1 {
		t.Errorf("session record: %+v", r.rec.Requests)
	}
	if g := r.rec.Graded["first"].Requests; len(g) != 2 || g[0].Source != "grade" || g[1].Source != "grade" {
		t.Errorf("first: %+v", g)
	}
	if r.rec.Incomplete != "" {
		t.Errorf("incomplete %q", r.rec.Incomplete)
	}
}

// A requests.jsonl holding fewer lines than were already read lost lines: the run is incomplete.
func TestShrunkRequestsFileIsIncomplete(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: time.Now(), Turns: []rec.Turn{{Name: "start"}}}}
	for _, u := range []string{"a", "b"} {
		b, _ := json.Marshal(proxy.Line{T: time.Now(), Request: rec.Request{Method: "GET", URL: "https://api.example.com/" + u, Status: 200}})
		inst.proxy["requests.jsonl"] = append(append(inst.proxy["requests.jsonl"], b...), '\n')
	}
	r.collect()
	inst.mu.Lock()
	first := strings.SplitAfter(string(inst.proxy["requests.jsonl"]), "\n")[0]
	inst.proxy["requests.jsonl"] = []byte(first)
	inst.mu.Unlock()
	r.lateRequests()
	if !strings.Contains(r.rec.Incomplete, "fewer than the 2 already read") {
		t.Errorf("incomplete %q", r.rec.Incomplete)
	}
}

// failStopInstance is a fakeInstance whose proxy doesn't stop cleanly.
type failStopInstance struct{ *fakeInstance }

func (f failStopInstance) StopProxy(context.Context, time.Duration) error {
	return errors.New("docker stop: daemon timed out")
}

// A proxy that didn't stop cleanly before its last files were read may have left a request in
// flight out of its record: the run is incomplete, never graded as whole.
func TestProxyStopFailureIsIncomplete(t *testing.T) {
	inst := failStopInstance{&fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}}
	r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: time.Now(), Turns: []rec.Turn{{Name: "start"}}}}
	b, _ := json.Marshal(proxy.Line{T: time.Now(), Request: rec.Request{Method: "GET", URL: "https://api.example.com/a", Status: 200}})
	inst.proxy["requests.jsonl"] = append(b, '\n')
	r.collect()
	r.quiesce(context.Background())
	r.lateRequests()
	if !strings.Contains(r.rec.Incomplete, "didn't stop cleanly") {
		t.Errorf("incomplete %q", r.rec.Incomplete)
	}
	// One that stopped: whole.
	ok := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"requests.jsonl": append(b, '\n')}}
	r = &run{ctx: context.Background(), sb: ok, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: time.Now(), Turns: []rec.Turn{{Name: "start"}}}}
	r.collect()
	r.quiesce(context.Background())
	r.lateRequests()
	if r.rec.Incomplete != "" {
		t.Errorf("a clean stop: incomplete %q", r.rec.Incomplete)
	}
}
