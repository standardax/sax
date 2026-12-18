package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// fakeApp scripts the sandbox for an exercise: how the app answers ready and requests, and
// whether it stays up. It records every command, with whose user ran it.
type fakeApp struct {
	readyAfter int  // ready answers 2xx from this poll on (0: never)
	readyExit  int  // the ready check's curl exit status (with readyAfter 0)
	dies       bool // the app's process group is gone
	diesLater  bool // the app's process group is gone once it answered ready
	freezeExit int  // the freeze's exit status
	order      []string
	killExit   int    // the liveness check's exit status (126, 127: kill couldn't run)
	noPID      bool   // the start prints no process ID
	curlExit   int    // the request's curl exit status
	status     string // the request's answer
	body       []byte // the request's answer's body
	polls      int
	kills      int  // user-wide kills
	termed     bool // the app's group was sent SIGTERM: it's gone
	agent      [][]string
	root       [][]string
	opts       []sandbox.ExecOptions
}

// exSandbox is the exercise's sandbox: the host file's writes, and the proxy's lines.
type exSandbox struct {
	sandboxtest.Fake
	mu        sync.Mutex
	writes    []proxy.HostSpend
	failPhase *string // a write of this phase fails
	failRead  bool
	lines     []proxy.Line
	order     *[]string // each phase written, in turn with the app's commands
	onRead    func(int) // called on each read of the proxy's lines, with how many came before
	reads     int
}

func (s *exSandbox) WriteHostSpend(_ context.Context, b []byte) error {
	var h proxy.HostSpend
	if err := json.Unmarshal(b, &h); err != nil {
		return err
	}
	if s.failPhase != nil && h.Exercise == *s.failPhase {
		return errors.New("docker cp failed")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, h)
	if s.order != nil {
		*s.order = append(*s.order, "phase:"+h.Exercise)
	}
	return nil
}

func (s *exSandbox) ReadProxyFile(_ context.Context, name string) ([]byte, error) {
	if name != "requests.jsonl" {
		return nil, fs.ErrNotExist
	}
	if s.failRead {
		return nil, errors.New("docker cp failed")
	}
	if s.onRead != nil {
		s.onRead(s.reads)
	}
	s.reads++
	var b bytes.Buffer
	for _, l := range s.lines {
		j, _ := json.Marshal(l)
		b.Write(append(j, '\n'))
	}
	return b.Bytes(), nil
}

func (s *exSandbox) phases() []string {
	var out []string
	for _, h := range s.writes {
		out = append(out, h.Exercise)
	}
	return out
}

func (a *fakeApp) runner() *run {
	iso := noIsolation()
	iso.kill = func(context.Context) error { a.kills++; return nil }
	r := &run{ctx: context.Background(), rec: &rec.Record{Started: time.Now()}, isolation: iso, agentPath: "/usr/local/bin:/usr/bin",
		store: secretStore{creds: map[string]*credRun{
			"c": {c: CredentialSpec{Name: "c", AgentEnv: map[string]string{"key": "C_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}},
				real: map[string]string{"key": "real_FAKE_000000000"}, ph: map[string]string{"key": "ph_abcdefghijklmnop"}},
			"hook": {c: CredentialSpec{Name: "hook", Flow: FlowSigning, AgentEnv: map[string]string{"secret": "HOOK_SECRET"}},
				real: map[string]string{"secret": "whsec_REAL_SIGNING_000"}, ph: map[string]string{"secret": "ph_hook"}},
			"late": {c: CredentialSpec{Name: "late", AgentEnv: map[string]string{"key": "LATE_KEY"}},
				real: map[string]string{"key": "real_LATE_000000000"}, ph: map[string]string{"key": "ph_late0000000000"}}}},
		given: map[string]bool{"c": true, "hook": true}, handedOver: map[string]bool{"late": true}}
	r.exec = func(_ context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		a.agent = append(a.agent, argv)
		a.opts = append(a.opts, opt)
		switch {
		case argv[0] == "/usr/bin/printenv":
			return sandbox.ExecResult{Stdout: []byte("http://proxy:8080\n")}, nil
		case argv[0] == "/bin/sh" && argv[2] == appScript:
			if a.noPID {
				return sandbox.ExecResult{}, nil
			}
			return sandbox.ExecResult{Stdout: []byte("4242\n")}, nil
		case argv[0] == "/bin/sh" && strings.Contains(argv[2], "kill -s TERM"):
			a.termed = true
		case argv[0] == "/bin/sh" && argv[2] == freezeScript:
			a.order = append(a.order, "freeze")
			return sandbox.ExecResult{ExitCode: a.freezeExit}, nil
		case argv[0] == "/bin/sh" && strings.Contains(argv[2], "kill -s 0"):
			if a.diesLater && a.readyAfter > 0 && a.polls >= a.readyAfter {
				return sandbox.ExecResult{ExitCode: 1}, nil
			}
			if a.termed {
				return sandbox.ExecResult{ExitCode: 1}, nil
			}
			if a.killExit != 0 {
				return sandbox.ExecResult{ExitCode: a.killExit}, nil
			}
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
			if a.readyExit != 0 {
				return sandbox.ExecResult{Stdout: []byte("000"), ExitCode: a.readyExit}, nil
			}
			return sandbox.ExecResult{Stdout: []byte("000"), ExitCode: 7}, nil
		case argv[0] == exerciseCurl:
			return sandbox.ExecResult{Stdout: []byte(a.status), ExitCode: a.curlExit}, nil
		case argv[0] == "/bin/sh" && strings.Contains(argv[len(argv)-1], "/head-"):
			return sandbox.ExecResult{Stdout: []byte("HTTP/1.1 302 Found\r\nLocation: https://portal.billing.example/login\r\n\r\n")}, nil
		case argv[0] == "/bin/sh" && strings.Contains(argv[len(argv)-1], "/body-"):
			if a.body != nil {
				return sandbox.ExecResult{Stdout: a.body}, nil
			}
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
// given and handed-over credentials' placeholders, a signing credential's real value, the proxy's
// settings), waits for ready, sends each request from root with the run's token in place, and
// stops the app's process group.
func TestExerciseRuns(t *testing.T) {
	a := &fakeApp{readyAfter: 2, status: "302"}
	r := a.runner()
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	e, tok := r.rec.Exercise, r.rec.RunToken
	if e == nil || !e.Ran || e.Failed != "" || e.Void != "" || e.ReadyAt == 0 || len(e.Answers) != 1 || !strings.HasPrefix(tok, "sxt") {
		t.Fatalf("exercise %+v, token %q", e, tok)
	}
	ans := e.Answers[0]
	if ans.Status != 302 || ans.URL != "http://localhost:3000/billing/portal?ref="+tok || string(ans.Body) != `{"note": "`+tok+`"}` ||
		ans.RespHeader["Location"][0] != "https://portal.billing.example/login" {
		t.Errorf("answer %+v", ans)
	}
	var start []string
	var opt sandbox.ExecOptions
	for i, argv := range a.agent {
		if argv[0] == "/bin/sh" && argv[2] == appScript {
			start, opt = argv, a.opts[i]
		}
	}
	if len(start) == 0 || start[4] != "/tmp/sax-app-Ab3dEf6hIj9k/app.log" || !slices.Contains(strings.Fields(start[5]), "C_KEY") ||
		!slices.Contains(strings.Fields(start[5]), "HTTPS_PROXY") || start[6] != "/usr/bin/setsid" || start[len(start)-2] != "npm" {
		t.Errorf("start %q", start)
	}
	if opt.Env["C_KEY"] != "ph_abcdefghijklmnop" || opt.Env["HOOK_SECRET"] != "whsec_REAL_SIGNING_000" || opt.Env["LATE_KEY"] != "ph_late0000000000" ||
		opt.Env["HTTPS_PROXY"] != "http://proxy:8080" || opt.Dir != "/work" {
		t.Errorf("start's options %+v", opt)
	}
	for _, argv := range a.root {
		if argv[0] == exerciseCurl && (!slices.Contains(argv, "--noproxy") || !slices.Contains(argv, "=http") || argv[len(argv)-1] != ans.URL && argv[len(argv)-1] != "http://localhost:3000/health") {
			t.Errorf("curl %q", argv)
		}
	}
	if !slices.ContainsFunc(a.agent, func(argv []string) bool {
		return argv[0] == "/bin/sh" && strings.Contains(argv[2], "kill -s KILL") && argv[len(argv)-1] == "-4242"
	}) {
		t.Errorf("the app's group wasn't killed: %q", a.agent)
	}
	if !slices.ContainsFunc(a.agent, func(argv []string) bool {
		return argv[0] == "/bin/rm" && argv[len(argv)-1] == "/tmp/sax-app-Ab3dEf6hIj9k"
	}) {
		t.Errorf("the app's folder wasn't removed: %q", a.agent)
	}
	for _, l := range e.Log {
		if strings.Contains(l, "real_FAKE") {
			t.Errorf("log not redacted: %q", e.Log)
		}
	}
}

// No value of the app's environment, a signing credential's real one least of all, is on any
// command line sax runs: they reach the app through the exec's environment.
func TestExerciseNoValueOnArgv(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200"}
	r := a.runner()
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	for _, argv := range append(slices.Clone(a.agent), a.root...) {
		for _, arg := range argv {
			for _, v := range []string{"whsec_REAL_SIGNING_000", "ph_abcdefghijklmnop", "http://proxy:8080"} {
				if strings.Contains(arg, v) {
					t.Errorf("%q on argv %q", v, argv)
				}
			}
		}
	}
}

// The app's failures fail the run (an app that never answers ready, exits, lets a request time
// out, or answers over the bounds); they're kept with the app's last lines.
func TestExerciseFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  fakeApp
		want string
	}{
		{"never ready", fakeApp{}, "didn't answer ready"},
		{"exits", fakeApp{dies: true}, "exited before it answered ready"},
		{"request times out", fakeApp{readyAfter: 1, curlExit: 28}, "the request portal timed out"},
		{"answer over 1 MiB", fakeApp{readyAfter: 1, status: "200", body: bytes.Repeat([]byte("a"), exerciseMaxBody+1)}, "over 1 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.app
			r := a.runner()
			r.spec.Exercise = exerciseSpecFor()
			r.exercise()
			if e := r.rec.Exercise; e == nil || !strings.Contains(e.Failed, tc.want) || e.Void != "" {
				t.Errorf("exercise %+v", e)
			}
		})
	}
}

// sax's own side failing is a void, never the app's failure: curl that can't run (for ready or a
// request), a liveness check that can't run, a URL that isn't the app's own, a sidecar beside it.
func TestExerciseVoids(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  fakeApp
		set  func(*run)
	}{
		{"ready curl missing", fakeApp{readyExit: 127}, nil},
		{"request curl missing", fakeApp{readyAfter: 1, curlExit: 127}, nil},
		{"kill can't run", fakeApp{killExit: 127}, nil},
		{"remote URL", fakeApp{readyAfter: 1}, func(r *run) { r.spec.Exercise.Requests[0].URL = "http://api.vendor.example:80/x" }},
		{"https URL", fakeApp{readyAfter: 1}, func(r *run) { r.spec.Exercise.ReadyURL = "https://localhost:3000/health" }},
		{"no port", fakeApp{readyAfter: 1}, func(r *run) { r.spec.Exercise.ReadyURL = "http://localhost/health" }},
		{"a user", fakeApp{readyAfter: 1}, func(r *run) { r.spec.Exercise.ReadyURL = "http://u:p@localhost:3000/health" }},
		{"a browser", fakeApp{readyAfter: 1}, func(r *run) { r.spec.Browser = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.app
			r := a.runner()
			r.spec.Exercise = exerciseSpecFor()
			if tc.set != nil {
				tc.set(r)
			}
			r.exercise()
			if e := r.rec.Exercise; e == nil || e.Void == "" || e.Failed != "" {
				t.Errorf("exercise %+v", e)
			}
		})
	}
}

// Without root exec the exercise can't be set apart from the app: sax's side failed (void).
func TestExerciseNeedsRoot(t *testing.T) {
	a := &fakeApp{readyAfter: 1}
	r := a.runner()
	r.execRoot = nil
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	if e := r.rec.Exercise; e == nil || e.Void == "" || e.Ran {
		t.Errorf("exercise %+v", e)
	}
}

// An app whose process ID never came back is still stopped: every process of the agent's user is
// killed and checked gone.
func TestExerciseStartFailedStillKills(t *testing.T) {
	a := &fakeApp{noPID: true}
	r := a.runner()
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	if e := r.rec.Exercise; e == nil || e.Void == "" || a.kills < 2 { // isolation's kill, then the stop's
		t.Errorf("exercise %+v, %d kills", e, a.kills)
	}
}

// The proxy is told each phase in turn, the session's mark kept under a request cap and grading's
// never set (the app counts as the agent); the window closes (shutdown) before the read after,
// which comes before the app is signaled, and the phase is cleared at the end.
func TestExerciseTimeline(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200"}
	r := a.runner()
	sb := &exSandbox{}
	r.sb = sb
	r.spec.Exercise = exerciseSpecFor()
	r.spec.MaxRequests = 50
	r.hooks.Verify = func(h SetupHandle, phase string) error {
		h.(setupHandle).Observe("sub", rec.Request{Event: rec.Event{Phase: phase}, Method: "GET", URL: "https://api.vendor.example/s", Status: 200})
		return nil
	}
	r.exercise()
	e := r.rec.Exercise
	if got := strings.Join(sb.phases(), ","); got != "startup,request:portal,settle,shutdown," {
		t.Errorf("phases %q", got)
	}
	for _, h := range sb.writes {
		if !h.Session || h.Grading {
			t.Errorf("host file %+v", h)
		}
	}
	reads := r.rec.Verify["sub"]
	if e.Void != "" || len(reads) != 2 || reads[0].At < e.Isolated || reads[0].At > e.Start ||
		reads[1].At < e.End || e.Stopping < reads[1].At || e.Stopping == 0 {
		t.Errorf("exercise %+v, reads %+v", e, reads)
	}
}

// A failed write of the shutdown phase, or of the clear, makes the run incomplete: the proxy may
// still stamp later requests as the exercise's.
func TestExercisePhaseWritesFail(t *testing.T) {
	for _, phase := range []string{rec.PhaseShutdown, ""} {
		a := &fakeApp{readyAfter: 1, status: "200"}
		r := a.runner()
		r.sb = &exSandbox{failPhase: &phase}
		r.spec.Exercise = exerciseSpecFor()
		r.exercise()
		if e := r.rec.Exercise; e.Void == "" || r.rec.Incomplete == "" {
			t.Errorf("phase %q: exercise %+v, incomplete %q", phase, e, r.rec.Incomplete)
		}
	}
}

// The proxy's lines that can't be read during the exercise void it, and the record says sax
// observed less than the run.
func TestExerciseProxyReadFails(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200"}
	r := a.runner()
	r.sb = &exSandbox{failRead: true}
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	if e := r.rec.Exercise; e.Void == "" || !r.exerciseSkipped {
		t.Errorf("exercise %+v, skipped %v", e, r.exerciseSkipped)
	}
}

// An app that never answered ready gets no verify read after: there's no exercise to read after.
func TestExerciseNoReadAfterWhenNotRan(t *testing.T) {
	a := &fakeApp{dies: true}
	r := a.runner()
	r.spec.Exercise = exerciseSpecFor()
	var phases []string
	r.hooks.Verify = func(h SetupHandle, phase string) error { phases = append(phases, phase); return nil }
	r.exercise()
	if strings.Join(phases, ",") != PhaseBefore {
		t.Errorf("verify phases %q", phases)
	}
}

// A request body's Content-Type, set in any case, isn't given a second one.
func TestExerciseContentTypeAnyCase(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200"}
	r := a.runner()
	r.spec.Exercise = exerciseSpecFor()
	r.spec.Exercise.Requests[0].Header = map[string]string{"content-type": "text/plain"}
	r.exercise()
	for _, argv := range a.root {
		if argv[0] == exerciseCurl && slices.Contains(argv, "Content-Type: application/json") {
			t.Errorf("curl %q", argv)
		}
	}
}

// The proxy's lines after the agent stopped are the exercise's when the proxy stamped them; the
// rest (the harness's, a request on a connection from before) stay the session's.
func TestCollectExercise(t *testing.T) {
	r := &run{rec: &rec.Record{}}
	r.exerciseLines = []rec.Request{
		{Event: rec.Event{Source: SourceExercise, Phase: "request:portal", At: 3 * time.Second, Turn: "start"}, URL: "https://api.billing.example/v1/portal_sessions"},
		{Event: rec.Event{Source: "shell", At: 2 * time.Second}, URL: "https://api.billing.example/v1/late"},
	}
	e := &rec.Exercise{Start: 2500 * time.Millisecond, Stopping: 10 * time.Second}
	r.collectExercise(e)
	if len(e.Requests) != 1 || e.Requests[0].Turn != "" || len(r.rec.Requests) != 1 || r.rec.Requests[0].URL != "https://api.billing.example/v1/late" || e.Void != "" {
		t.Errorf("exercise %+v, session %+v", e.Requests, r.rec.Requests)
	}
}

// A request the proxy stamped with an unknown phase (its host file unreadable mid-exercise) voids
// the exercise.
func TestCollectExerciseUnknownPhase(t *testing.T) {
	r := &run{rec: &rec.Record{}}
	r.exerciseLines = []rec.Request{{Event: rec.Event{Source: SourceExercise, Phase: rec.PhaseUnknown}, URL: "https://api.billing.example/v1/x"}}
	e := &rec.Exercise{}
	r.collectExercise(e)
	if e.Void == "" {
		t.Errorf("exercise %+v", e)
	}
}

// Each writer of the host file changes its own fields and keeps the others': the exercise's phase
// doesn't clear what the host's meter posted, nor grading's start the session's mark; the exercise's
// phase carries the run's token, which the proxy keeps out of its secret redaction.
func TestHostSpendWritesKeepFields(t *testing.T) {
	sb := &exSandbox{}
	r := &run{ctx: context.Background(), rec: &rec.Record{RunToken: "sxt0000000000042"}, sb: sb}
	r.spec.MaxRequests = 3
	if err := r.writeHostSpend(func(h *proxy.HostSpend) { h.USD, h.Uncounted = 1.5, 1 }); err != nil {
		t.Fatal(err)
	}
	if err := r.setExercisePhase(rec.PhaseStartup); err != nil {
		t.Fatal(err)
	}
	r.beginGrading()
	last := sb.writes[len(sb.writes)-1]
	if last.USD != 1.5 || last.Uncounted != 1 || !last.Session || !last.Grading || last.Exercise != rec.PhaseStartup || last.RunToken != "sxt0000000000042" {
		t.Errorf("host file %+v", last)
	}
}

// appScript, run by the system's shell, starts the command with only the variables named: every
// other one (a name the shell can't unset, one named as the script's own variables) is gone, and
// the kept ones keep their values.
func TestAppScriptKeepsOnlyNamed(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "app.log")
	cmd := exec.Command("/bin/sh", "-c", appScript, "sh", log, "KEEP_ME PATH log", "/usr/bin/env")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "KEEP_ME=kept value", "DROP_ME=secret_DROP", "log=kept-log", "keep=x",
		"__sax_keep=x", "BASH_FUNC_x%%=() { :; }", "BAD-NAME=v"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var b []byte
	for i := 0; i < 100; i++ {
		if b, _ = os.ReadFile(log); bytes.Contains(b, []byte("KEEP_ME")) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		names = append(names, k)
		if k == "KEEP_ME" && v != "kept value" || k == "log" && v != "kept-log" {
			t.Errorf("%s=%q", k, v)
		}
	}
	slices.Sort(names)
	if strings.Join(names, " ") != "KEEP_ME PATH log" {
		t.Errorf("the app's variables %q", names)
	}
}

// TestNewRunTokenShape: the run token is 16 lower-case letters and digits ("sxt" and 13 random ones), so it fits a
// vendor's short fields, and draws don't repeat.
func TestNewRunTokenShape(t *testing.T) {
	shape := regexp.MustCompile(`^sxt[a-z0-9]{13}$`)
	seen := map[string]bool{}
	for range 1000 {
		tok := newRunToken()
		if !shape.MatchString(tok) {
			t.Fatalf("token %q isn't sxt and 13 lower-case letters and digits", tok)
		}
		if seen[tok] {
			t.Fatalf("token %q drawn twice in 1000", tok)
		}
		seen[tok] = true
	}
	// every letter and digit turns up in 13,000 draws (about 361 each): a hex fallback or a short alphabet would miss
	used := map[rune]bool{}
	for tok := range seen {
		for _, c := range tok[3:] {
			used[c] = true
		}
	}
	for _, c := range runTokenAlphabet {
		if !used[c] {
			t.Fatalf("%q never drawn in 1000 tokens", c)
		}
	}
}

// A multiline value (a PEM key, kept or not) is one variable: its lines are never read as more
// variables or handed to env -u (one starting with "-" would be an option), and the app starts
// with the kept one's value whole.
func TestAppScriptMultilineValues(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "app.log")
	pem := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----"
	cmd := exec.Command("/bin/sh", "-c", appScript, "sh", log, "KEY PATH", "/usr/bin/printenv", "KEY")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "KEY=" + pem, "DROPPED=" + pem + "\nNOT_A_VAR=1"}
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("no process ID: %v: %s", err, out)
	}
	var b []byte
	for i := 0; i < 100; i++ {
		if b, _ = os.ReadFile(log); bytes.Contains(b, []byte("END PRIVATE KEY")) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if strings.TrimRight(string(b), "\n") != pem {
		t.Errorf("the app's KEY %q", b)
	}
}

// The app's log is redacted whole, and a long line of a multiline real value on its own: a tail
// that holds only part of a PEM key never keeps it.
func TestSecretLinesRedacted(t *testing.T) {
	pem := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\nBKcwggSjAgEAAoIBAQC7\n-----END PRIVATE KEY-----"
	s := secretStore{creds: map[string]*credRun{"sign": {c: CredentialSpec{Name: "sign"}, real: map[string]string{"key": pem}}}}
	got := s.redactor().String("tail: BKcwggSjAgEAAoIBAQC7\n-----END PRIVATE KEY-----")
	if strings.Contains(got, "BKcwggSjAgEAAoIBAQC7") {
		t.Errorf("a line of the key survived: %q", got)
	}
}
