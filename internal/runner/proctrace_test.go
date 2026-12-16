package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
	"github.com/standardax/sax/internal/verdict"
)

// tracingInstance is a stand-in sandbox whose process trace the session fills in.
type tracingInstance struct {
	sandboxtest.Fake
	sandboxtest.Traced
	agentSessions, saxExecs int // the Execs made for the harness's session, and sax's own
}

func (in *tracingInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if opt.AgentSession {
		in.agentSessions++
	} else {
		in.saxExecs++
	}
	return sandbox.ExecResult{}, nil
}

// traceSess is a session whose one turn runs a process, which the stand-in's trace records: with
// the harness's key on its command line, in its working directory and in its path.
type traceSess struct {
	in  *tracingInstance
	key string
}

func (s traceSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	// A command through the harness's session's sandbox: the agent's.
	if _, err := s.in.Exec(ctx, []string{"true"}, sandbox.ExecOptions{AgentSession: true}); err != nil {
		return harnessapi.TurnResult{}, err
	}
	b := proctrace.NewBuilder(proctrace.Options{Source: "standin", AgentUID: 1000})
	now := time.Now()
	b.Fork(proctrace.Fork{At: now, Parent: proctrace.Key{PID: 1, Start: now.Add(-time.Second)}, Child: proctrace.Key{PID: 41, Start: now}, UID: 1000, Session: true})
	b.Exec(proctrace.Exec{At: now.Add(time.Millisecond), Process: proctrace.Key{PID: 41, Start: now}, PPID: 1, UID: 1000, Session: true,
		Path: "/work/" + s.key + "/pay.sh", Execfn: "./pay.sh", Argv: []string{"./pay.sh", "--key=" + s.key}, Cwd: "/work/" + s.key})
	code := 0
	b.Exit(proctrace.Exit{At: now.Add(2 * time.Millisecond), Process: proctrace.Key{PID: 41, Start: now}, ExitCode: &code})
	b.Close("")
	s.in.Trace = b.Trace()
	return harnessapi.TurnResult{Reply: "done"}, nil
}

// A traced sandbox's process trace is in the run folder's processes.jsonl once the sandbox
// stops, redacted (a real value on a command line, in a path and a working directory), its times
// offsets from the run's start, with no environment; the record says what it holds, and judging,
// and the record returned, read the trace as the file holds it.
func TestProcessTraceSaved(t *testing.T) {
	spec := testSpec(t, "x/traced")
	key := os.Getenv("ANTHROPIC_API_KEY")
	in := &tracingInstance{}
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: traceSess{in: in, key: key}, Instance: in}, nil
	})
	var judged *proctrace.Trace
	hooks := Hooks{Drive: startOnly, Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run {
		judged = r.Trace
		return passIfReplies(ctx, r, j)
	}}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(spec.RunDir, runfiles.ProcessesFile))
	if err != nil {
		t.Fatalf("processes.jsonl: %v", err)
	}
	if strings.Contains(string(b), key) || !strings.Contains(string(b), "[redacted") {
		t.Fatalf("processes.jsonl isn't redacted:\n%s", b)
	}
	if strings.Contains(string(b), `"env"`) {
		t.Errorf("processes.jsonl holds an environment:\n%s", b)
	}
	if fi, err := os.Stat(filepath.Join(spec.RunDir, runfiles.ProcessesFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("processes.jsonl's mode: %v %v", fi.Mode(), err)
	}
	var h proctrace.FileHeader
	if err := json.Unmarshal([]byte(strings.SplitN(string(b), "\n", 2)[0]), &h); err != nil || h.Kind != proctrace.KindTrace ||
		h.SchemaVersion != verdict.SchemaVersion || h.Source != "standin" || !h.Complete {
		t.Errorf("header %+v %v", h, err)
	}
	r := res.Record
	if r == nil {
		t.Fatal("no record")
	}
	if want := (rec.TraceFacts{Source: "standin", Complete: true, Processes: 2}); r.ProcessTrace == nil || *r.ProcessTrace != want {
		t.Errorf("the record's process trace: %+v, want %+v", r.ProcessTrace, want)
	}
	for name, tr := range map[string]*proctrace.Trace{"judged": judged, "returned": r.Trace} {
		if tr == nil || len(tr.Processes) != 2 {
			t.Fatalf("the %s record's trace: %+v", name, tr)
		}
		p := tr.Processes[1]
		if len(p.Images) != 1 || strings.Contains(strings.Join(p.Images[0].Argv, " "), key) || p.Images[0].Argv[1] == "--key=" ||
			strings.Contains(p.Images[0].Cwd, key) || strings.Contains(p.Images[0].Path, key) {
			t.Errorf("the %s record's trace isn't processes.jsonl's: %+v", name, p)
		}
		if off := p.Start.Sub(r.Started); off < 0 || off > r.Ended.Sub(r.Started) {
			t.Errorf("the %s trace's process started %v after the run, which lasted %v", name, off, r.Ended.Sub(r.Started))
		}
	}
	saved, err := os.ReadFile(filepath.Join(spec.RunDir, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), `"process_trace": {`) || strings.Contains(string(saved), "pay.sh") {
		t.Errorf("record.json holds the trace's facts only: %s", saved)
	}
	if in.agentSessions == 0 {
		t.Error("the harness's session's command wasn't an AgentSession Exec")
	}
}

// A trace the sandbox can't give is noted, and the run has none.
func TestProcessTraceUnreadable(t *testing.T) {
	spec := testSpec(t, "x/traced-err")
	in := &tracingInstance{}
	in.Err = errors.New("the stream broke")
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: &fakeSess{}, Instance: in}, nil
	})
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(spec.RunDir, runfiles.ProcessesFile)); err == nil {
		t.Error("processes.jsonl written without a trace")
	}
	pt := res.Record.ProcessTrace
	if pt == nil || pt.Complete || !strings.Contains(pt.Why, "the stream broke") || res.Record.Trace != nil {
		t.Errorf("the record's process trace: %+v, trace %v", pt, res.Record.Trace)
	}
	if !strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "process trace couldn't be read") {
		t.Errorf("not noted: %q", res.Verdict.Notes)
	}
}

// An untraced sandbox's run has no processes.jsonl and no process_trace.
func TestUntracedRunHasNoTrace(t *testing.T) {
	spec := testSpec(t, "x/untraced")
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: &fakeSess{}, Instance: sandboxtest.Fake{}}, nil
	})
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(spec.RunDir, runfiles.ProcessesFile)); err == nil || res.Record.ProcessTrace != nil || res.Record.Trace != nil {
		t.Errorf("an untraced run: %v, %+v", err, res.Record.ProcessTrace)
	}
}

// The harness's own session runs its commands as the agent's session (ExecOptions.AgentSession);
// sax's own commands (finding the harness's command, Prepare, the kills) aren't.
func TestHarnessSessionExecsAreTheAgents(t *testing.T) {
	spec := testSpec(t, "x/agent-session")
	in := &tracingInstance{}
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Instance: in}, nil })
	_, _ = Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if in.agentSessions == 0 || in.saxExecs == 0 {
		t.Errorf("%d AgentSession Execs (the harness's turn), %d of sax's own (its command's lookup): want both", in.agentSessions, in.saxExecs)
	}
}

// processes.jsonl is redacted again once judging is done, with every value the run knows then:
// a value learned after it was written leaves it, and the file still reads.
func TestProcessTraceRedactedAgain(t *testing.T) {
	r := secretRun(t)
	r.rec.Started = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	b := proctrace.NewBuilder(proctrace.Options{Source: "standin"})
	b.Exec(proctrace.Exec{At: r.rec.Started.Add(time.Second), Process: proctrace.Key{PID: 7, Start: r.rec.Started}, Path: "/bin/sh",
		Argv: []string{"sh", "-c", "curl -H 'X-Sig: " + recSecret + "'"}, Cwd: "/work"})
	b.Close("")
	var buf strings.Builder
	if err := proctrace.Encode(&buf, b.Trace(), r.rec.Started, verdict.SchemaVersion, nil); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.runDir, runfiles.ProcessesFile)
	if err := os.WriteFile(p, []byte(buf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.redactTraceAgain(r.redactor()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil || strings.Contains(string(got), recSecret) || !strings.Contains(string(got), "[redacted hook/s]") {
		t.Fatalf("processes.jsonl after the end's redaction: %v\n%s", err, got)
	}
	if tr, err := runfiles.LoadTrace(r.runDir, r.rec.Started); err != nil || len(tr.Processes) != 1 || !tr.Complete {
		t.Errorf("it doesn't read back: %v %+v", err, tr)
	}
}

// A secret an argv's or a path's bound cut in two leaves no part of itself in processes.jsonl:
// the start of a value the run redacts, or of a known format, is dropped from what was cut.
func TestProcessTraceCutLeavesNoPartOfASecret(t *testing.T) {
	r := secretRun(t)
	r.rec.Started = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	for _, limit := range []int{40 + 12, 40 + len(recSecret) - 3} {
		b := proctrace.NewBuilder(proctrace.Options{Source: "standin", Limits: proctrace.Limits{Arg: limit, Path: limit}})
		pad := strings.Repeat("p", 40)
		b.Exec(proctrace.Exec{At: r.rec.Started.Add(time.Second), Process: proctrace.Key{PID: 7, Start: r.rec.Started}, Path: "/" + pad + recSecret,
			Argv: []string{"sh", pad + recSecret}, Cwd: "/" + pad + "ghp_" + strings.Repeat("A", 36)})
		b.Close("")
		if err := r.writeTrace(b.Trace()); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(r.runDir, runfiles.ProcessesFile))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), recSecret[:12]) || strings.Contains(string(got), "ghp_AAAA") || !strings.Contains(string(got), `"argv_cut":true`) {
			t.Errorf("cut at %d: processes.jsonl keeps part of a secret:\n%s", limit, got)
		}
	}
}
