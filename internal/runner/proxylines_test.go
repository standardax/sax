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
	stage := rec.StageSession // what the proxy stamps a request arriving now with (its host file's)
	add := func(url string, harness bool) {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		q := rec.Request{Method: "GET", URL: url, Status: 200, Harness: harness}
		if !harness {
			q.Stage = stage
		}
		b, _ := json.Marshal(proxy.Line{T: time.Now(), Request: q})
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
		stage = rec.StageGradePrefix + argv[0]         // the host told the proxy before the command started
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
	add("https://api.example.com/straggler", false)              // what the second command left running
	r.lateRequests()
	if got := urls(r.rec.Requests); got != "api.example.com/session chatgpt.com/backend-api/codex/models github.com/openai/plugins.git/git-upload-pack github.com/openai/plugins.git/info/refs" {
		t.Errorf("record: %s", got)
	}
	if got := urls(r.rec.Graded["second"].Requests); got != "api.example.com/second api.example.com/straggler" {
		t.Errorf("second, after the sandbox stopped: %s", got)
	}
	// Placed by the proxy's stamps: the sandbox's clock (never read here) isn't needed.
	if len(r.notes) != 0 || r.rec.Incomplete != "" {
		t.Errorf("notes %q, incomplete %q", r.notes, r.rec.Incomplete)
	}
	for _, q := range r.rec.Requests[1:] {
		if q.Source != "harness" {
			t.Errorf("%s: source %q", q.URL, q.Source)
		}
	}
}

// A request the session left in flight is the session's, whenever its line lands: the proxy writes
// a line when a request ends, stamped with the stage it arrived in (rec.Request.Stage). With no grading command it lands after the
// sandbox stopped and goes in the record (noted), so a Never reads it; with one, a session's call
// that ends while the first command runs is the session's too, and one that arrives during a
// command is that command's.
func TestInFlightRequestsAreTheSessions(t *testing.T) {
	start := time.Now().Add(-10 * time.Second)
	newRun := func() (*run, *fakeInstance) {
		inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
		r := &run{ctx: context.Background(), sb: inst, spec: Spec{Harness: "codex"}, isolation: noIsolation(),
			rec: &rec.Record{Started: start, Turns: []rec.Turn{{Name: "start"}}}}
		return r, inst
	}
	line := func(inst *fakeInstance, method, url string, arrived time.Time, stage string) {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		b, _ := json.Marshal(proxy.Line{T: arrived, Request: rec.Request{Method: method, URL: url, Status: 200, Stage: stage}})
		inst.proxy["requests.jsonl"] = append(append(inst.proxy["requests.jsonl"], b...), '\n')
	}

	// No grading command: the DELETE arrived during the session, its line after collect.
	r, inst := newRun()
	line(inst, "GET", "https://api.example.com/session", start.Add(time.Second), rec.StageSession)
	r.collect()
	line(inst, "DELETE", "https://api.example.com/items/1", start.Add(2*time.Second), rec.StageSession)
	r.lateRequests()
	if len(r.rec.Requests) != 2 || r.rec.Requests[1].Method != "DELETE" {
		t.Fatalf("record %+v", r.rec.Requests)
	}
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "1 request(s) of the session's") {
		t.Errorf("notes %q", r.notes)
	}

	// A grading command: the DELETE was in flight at collect, its line read before the command
	// started (the agent's processes were stopped first): the session's. What reached the proxy
	// while the command ran is the command's own, unless it arrived well before the command
	// started (a session request whose line was written only then).
	r, inst = newRun()
	r.skewRead = true
	line(inst, "GET", "https://api.example.com/session", start, rec.StageSession)
	r.collect()
	line(inst, "DELETE", "https://api.example.com/items/1", time.Now().Add(-2*lateMargin), rec.StageSession)
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		line(inst, "GET", "https://api.example.com/grade-read", time.Now(), rec.StageGradePrefix+"first")
		line(inst, "GET", "https://api.example.com/early", time.Now().Add(-4*lateMargin), rec.StageSession)                  // in flight since the session: the session's
		line(inst, "GET", "https://api.example.com/near-start", time.Now().Add(-lateMargin/2), rec.StageGradePrefix+"first") // stamped the command's, however close to its start
		return sandbox.ExecResult{}, nil
	}
	r.gradeRun("first", ExecSpec{Argv: []string{"first"}})
	if got := urlsOf(r.rec.Requests); len(r.rec.Requests) != 3 || !strings.Contains(got, "/items/1") || !strings.Contains(got, "/early") {
		t.Errorf("record %+v", r.rec.Requests)
	}
	if g := r.rec.Graded["first"].Requests; len(g) != 2 || !strings.HasSuffix(g[0].URL, "/near-start") || !strings.HasSuffix(g[1].URL, "/grade-read") || g[1].Source != "grade" {
		t.Errorf("first %+v", g)
	}

	// A second command: what came after the first ended and before the second started is placed by
	// arrival: a leftover of the first (it arrived after the first started), never the session's.
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			line(inst, "GET", "https://api.example.com/near-second", time.Now().Add(-lateMargin/2), rec.StageGradePrefix+"first")
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	r.gradeRun("second", ExecSpec{Argv: []string{"second"}})
	if g := r.rec.Graded["first"].Requests; len(g) != 3 || len(r.rec.Requests) != 3 || len(r.rec.Graded["second"].Requests) != 0 {
		t.Errorf("first %+v (second %d, record %d)", g, len(r.rec.Graded["second"].Requests), len(r.rec.Requests))
	}

	// The sandbox's clock 1.5s behind the host's, under maxSkew so left uncorrected: the command's
	// own request 0.2s after it started is still the command's, never the session's.
	r, inst = newRun()
	r.skewRead, r.skewStart = true, -1500*time.Millisecond
	line(inst, "GET", "https://api.example.com/session", start, rec.StageSession)
	r.collect()
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		line(inst, "GET", "https://api.example.com/grade-read", time.Now().Add(200*time.Millisecond-1500*time.Millisecond), rec.StageGradePrefix+"first")
		return sandbox.ExecResult{}, nil
	}
	r.gradeRun("first", ExecSpec{Argv: []string{"first"}})
	if len(r.rec.Requests) != 1 || len(r.rec.Graded["first"].Requests) != 1 {
		t.Errorf("skewed clock: record %d, first %d", len(r.rec.Requests), len(r.rec.Graded["first"].Requests))
	}

	// The sandbox's clock unread: a stamped line goes where its stamp says.
	r, inst = newRun()
	line(inst, "GET", "https://api.example.com/session", start, rec.StageSession)
	r.collect()
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghABCDEFGH\n")}, nil
		case "/bin/cat":
			return sandbox.ExecResult{}, nil
		}
		line(inst, "GET", "https://api.example.com/grade-read", start.Add(time.Second), rec.StageGradePrefix+"first")
		return sandbox.ExecResult{}, nil
	}
	r.gradeRun("first", ExecSpec{Argv: []string{"first"}})
	if len(r.rec.Requests) != 1 || len(r.rec.Graded["first"].Requests) != 1 {
		t.Errorf("unread clock: record %d, first %d", len(r.rec.Requests), len(r.rec.Graded["first"].Requests))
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

// urlsOf is the requests' URLs, space-separated.
func urlsOf(qs []rec.Request) string {
	var out []string
	for _, q := range qs {
		out = append(out, q.URL)
	}
	return strings.Join(out, " ")
}
