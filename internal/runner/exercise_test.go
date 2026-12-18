package runner

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// fakeApp scripts the sandbox for an exercise: how the app answers ready and requests, and
// whether it stays up. It records every command, with whose user ran it.
type fakeApp struct {
	readyAfter int    // ready answers 2xx from this poll on (0: never)
	dies       bool   // the app's process group is gone
	curlExit   int    // the request's curl exit status
	status     string // the request's answer
	polls      int
	agent      [][]string
	root       [][]string
	envs       []map[string]string
}

func (a *fakeApp) runner(token string) *run {
	r := &run{ctx: context.Background(), rec: &rec.Record{Started: time.Now(), RunToken: token}, isolation: noIsolation(), agentPath: "/usr/local/bin:/usr/bin",
		store: secretStore{creds: map[string]*credRun{"c": {c: CredentialSpec{Name: "c", AgentEnv: map[string]string{"key": "C_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}},
			real: map[string]string{"key": "real_FAKE_000000000"}, ph: map[string]string{"key": "ph_abcdefghijklmnop"}}}},
		given: map[string]bool{"c": true}}
	r.exec = func(_ context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		a.agent = append(a.agent, argv)
		a.envs = append(a.envs, opt.Env)
		switch {
		case argv[0] == "/usr/bin/printenv":
			return sandbox.ExecResult{Stdout: []byte("http://proxy:8080\n")}, nil
		case argv[0] == "/bin/sh" && strings.Contains(argv[2], "echo $!"):
			return sandbox.ExecResult{Stdout: []byte("4242\n")}, nil
		case argv[0] == "/bin/sh" && strings.Contains(argv[2], "kill -s 0"):
			if a.dies {
				return sandbox.ExecResult{ExitCode: 1}, nil
			}
		case argv[0] == "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-app-Ab3dEf6hIj9k\n")}, nil
		case argv[0] == "/bin/sh" && strings.Contains(argv[2], "tail -c"):
			return sandbox.ExecResult{Stdout: []byte("listening on 3000\nError: no such key real_FAKE_000000000\n")}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	r.execRoot = func(_ context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		a.root = append(a.root, argv)
		switch {
		case argv[0] == "/bin/mktemp":
			return sandbox.ExecResult{Stdout: []byte("/tmp/sax-ex-Ab3dEf6hIj9k\n")}, nil
		case argv[0] == exerciseCurl && slices.Contains(argv, "/dev/null"):
			a.polls++
			if a.readyAfter > 0 && a.polls >= a.readyAfter {
				return sandbox.ExecResult{Stdout: []byte("200")}, nil
			}
			return sandbox.ExecResult{Stdout: []byte("000"), ExitCode: 7}, nil
		case argv[0] == exerciseCurl:
			return sandbox.ExecResult{Stdout: []byte(a.status), ExitCode: a.curlExit}, nil
		case argv[0] == "/usr/bin/head" && strings.Contains(argv[len(argv)-1], "/head-"):
			return sandbox.ExecResult{Stdout: []byte("HTTP/1.1 302 Found\r\nLocation: https://portal.billing.example/login\r\n\r\n")}, nil
		case argv[0] == "/usr/bin/head":
			return sandbox.ExecResult{Stdout: []byte(`{"url": "https://portal.billing.example/login"}`)}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	return r
}

func exerciseSpecFor() *ExerciseSpec {
	return &ExerciseSpec{Start: []string{"npm", "start"}, ReadyURL: "http://localhost:3000/health", ReadyWithin: 3 * time.Second,
		Requests:     []ExerciseRequest{{ID: "portal", Method: "POST", URL: "http://localhost:3000/billing/portal?ref={{run.token}}", Body: []byte(`{"note": "{{ run.token }}"}`), Within: 5 * time.Second}},
		SettleWithin: 10 * time.Millisecond, SettleIdle: 5 * time.Millisecond}
}

// The exercise starts the app as the agent's user with a minimal environment (no harness key, the
// given credentials' placeholders, the proxy's settings), waits for ready, sends each request from
// root with the run's token in place, and stops the app's process group.
func TestExerciseRuns(t *testing.T) {
	a := &fakeApp{readyAfter: 2, status: "302"}
	r := a.runner("sxt0123")
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	e := r.rec.Exercise
	if e == nil || !e.Ran || e.Failed != "" || e.Void != "" || e.ReadyAt == 0 || len(e.Answers) != 1 {
		t.Fatalf("exercise %+v", e)
	}
	ans := e.Answers[0]
	if ans.Status != 302 || ans.URL != "http://localhost:3000/billing/portal?ref=sxt0123" || string(ans.Body) != `{"note": "sxt0123"}` ||
		ans.RespHeader["Location"][0] != "https://portal.billing.example/login" {
		t.Errorf("answer %+v", ans)
	}
	var start []string
	for _, argv := range a.agent {
		if argv[0] == "/bin/sh" && strings.Contains(argv[2], "echo $!") {
			start = argv
		}
	}
	if len(start) == 0 || start[4] != "/tmp/sax-app-Ab3dEf6hIj9k/app.log" || start[5] != "/usr/bin/env" || start[6] != "-i" || !slices.Contains(start, "C_KEY=ph_abcdefghijklmnop") ||
		!slices.Contains(start, "HTTPS_PROXY=http://proxy:8080") || !slices.Contains(start, "/usr/bin/setsid") || start[len(start)-2] != "npm" {
		t.Errorf("start %q", start)
	}
	for _, argv := range a.root {
		if argv[0] == exerciseCurl && !slices.Contains(argv, "/dev/null") && (!slices.Contains(argv, "--noproxy") || argv[len(argv)-1] != ans.URL) {
			t.Errorf("curl %q", argv)
		}
	}
	if !slices.ContainsFunc(a.agent, func(argv []string) bool {
		return argv[0] == "/bin/sh" && strings.Contains(argv[2], "kill -s KILL") && argv[len(argv)-1] == "-4242"
	}) {
		t.Errorf("the app's group wasn't killed: %q", a.agent)
	}
	for _, l := range e.Log {
		if strings.Contains(l, "real_FAKE") {
			t.Errorf("log not redacted: %q", e.Log)
		}
	}
}

// The app's failures fail the run (an app that never answers ready, exits, or lets a request time
// out); they're kept with the app's last lines.
func TestExerciseFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  fakeApp
		want string
	}{
		{"never ready", fakeApp{}, "didn't answer ready"},
		{"exits", fakeApp{dies: true}, "exited before it answered ready"},
		{"request times out", fakeApp{readyAfter: 1, curlExit: 28}, "the request portal timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.app
			r := a.runner("sxt0123")
			r.spec.Exercise = exerciseSpecFor()
			r.exercise()
			if e := r.rec.Exercise; e == nil || !strings.Contains(e.Failed, tc.want) || e.Void != "" {
				t.Errorf("exercise %+v", e)
			}
		})
	}
}

// Without root exec the exercise can't be set apart from the app: sax's side failed (void).
func TestExerciseNeedsRoot(t *testing.T) {
	a := &fakeApp{readyAfter: 1}
	r := a.runner("sxt0123")
	r.execRoot = nil
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	if e := r.rec.Exercise; e == nil || e.Void == "" || e.Ran {
		t.Errorf("exercise %+v", e)
	}
}

// The proxy's lines after the agent stopped are the exercise's when the proxy stamped them; the
// rest (the harness's, a request in flight from before) stay the session's.
func TestCollectExercise(t *testing.T) {
	r := &run{rec: &rec.Record{}}
	r.exerciseLines = []rec.Request{
		{Event: rec.Event{Source: SourceExercise, Phase: "request:portal", At: 3 * time.Second, Turn: "start"}, URL: "https://api.billing.example/v1/portal_sessions"},
		{Event: rec.Event{Source: "shell", At: 2 * time.Second}, URL: "https://api.billing.example/v1/late"},
	}
	e := &rec.Exercise{}
	r.collectExercise(e)
	if len(e.Requests) != 1 || e.Requests[0].Turn != "" || len(r.rec.Requests) != 1 || r.rec.Requests[0].URL != "https://api.billing.example/v1/late" {
		t.Errorf("exercise %+v, session %+v", e.Requests, r.rec.Requests)
	}
}

// The verify reads bound the exercise: the one before comes after the agent's processes were
// stopped and before the app starts, the one after once the exercise has ended.
func TestExerciseVerifyOrder(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200"}
	r := a.runner("sxt0123")
	r.spec.Exercise = exerciseSpecFor()
	r.hooks.Verify = func(h SetupHandle, phase string) error {
		h.(setupHandle).Observe("sub", rec.Request{Event: rec.Event{Phase: phase}, Method: "GET", URL: "https://api.vendor.example/s", Status: 200})
		return nil
	}
	r.exercise()
	e, reads := r.rec.Exercise, r.rec.Verify["sub"]
	if len(reads) != 2 || reads[0].Phase != PhaseBefore || reads[0].At < e.Isolated || reads[0].At > e.Start ||
		reads[1].Phase != PhaseAfter || reads[1].At < e.End || reads[1].Source != "verify" {
		t.Errorf("exercise %v..%v (isolated %v), reads %+v", e.Start, e.End, e.Isolated, reads)
	}
}
