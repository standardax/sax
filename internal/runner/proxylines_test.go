package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// Each grading command's requests are its own, not the earlier commands' too; the harness's
// traffic that lands after the session (Codex's plugin sync) goes in the record, during grading or
// after the sandbox stopped; anything else after it is noted.
func TestProxyLinesAfterTheSession(t *testing.T) {
	start := time.Now()
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	add := func(url string, harness bool) {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		b, _ := json.Marshal(proxy.Line{T: time.Now(), Request: rec.Request{Method: "GET", URL: url, Status: 200, Harness: harness}})
		inst.proxy["requests.jsonl"] = append(append(inst.proxy["requests.jsonl"], b...), '\n')
	}
	r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
		rec: &rec.Record{Started: start, Turns: []rec.Turn{{Name: "start"}}}}
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		add("https://api.example.com/"+argv[0], false) // the grading command's own request
		return sandbox.ExecResult{}, nil
	}
	add("https://api.example.com/session", false)
	add("https://chatgpt.com/backend-api/codex/models", true)
	r.collect()
	if len(r.rec.Requests) != 2 {
		t.Fatalf("collected %d", len(r.rec.Requests))
	}
	add("https://github.com/openai/plugins.git/git-upload-pack", true) // late, before grading
	r.gradeRun("first", ExecSpec{Argv: []string{"first"}})
	add("https://api.example.com/first-leftover", false) // a process the first command left, before the second
	r.gradeRun("second", ExecSpec{Argv: []string{"second"}})
	urls := func(qs []rec.Request) string {
		var out []string
		for _, q := range qs {
			out = append(out, strings.TrimPrefix(q.URL, "https://"))
		}
		return strings.Join(out, " ")
	}
	if got := urls(r.rec.Graded["first"].Requests); got != "api.example.com/first api.example.com/first-leftover" {
		t.Errorf("first: %s", got)
	}
	if got := urls(r.rec.Graded["second"].Requests); got != "api.example.com/second" {
		t.Errorf("second: %s", got)
	}
	add("https://github.com/openai/plugins.git/info/refs", true) // after the sandbox stopped
	add("https://api.example.com/straggler", false)
	r.lateRequests()
	if got := urls(r.rec.Requests); got != "api.example.com/session chatgpt.com/backend-api/codex/models github.com/openai/plugins.git/git-upload-pack github.com/openai/plugins.git/info/refs" {
		t.Errorf("record: %s", got)
	}
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "1 request(s) reached the proxy after") {
		t.Errorf("notes %q", r.notes)
	}
	for _, q := range r.rec.Requests[1:] {
		if q.Source != "harness" {
			t.Errorf("%s: source %q", q.URL, q.Source)
		}
	}
}

// turnAtSess asks, during its turn, which turn an event happening now belongs to.
type turnAtSess struct {
	r   *run
	got []string
}

func (s *turnAtSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	time.Sleep(5 * time.Millisecond)
	s.got = append(s.got, s.r.turnAt(time.Since(s.r.rec.Started)))
	return harnessapi.TurnResult{Reply: "ok"}, nil
}

// An event during a turn (an inbox message, a tool call) belongs to that turn, not to none: the
// turn is in the record with its start before the agent runs.
func TestTurnAtDuringATurn(t *testing.T) {
	s := &turnAtSess{}
	r := &run{ctx: context.Background(), runDir: t.TempDir(), rec: &rec.Record{Started: time.Now()}, sess: s}
	s.r = r
	r.turn("start", "first", "go")
	r.turn("say", "second", "more")
	if strings.Join(s.got, ",") != "first,second" {
		t.Errorf("turns during the turns: %q", s.got)
	}
}
