package sandboxtest

import (
	"context"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/sandbox"
)

// Traced makes a test's stand-in sandbox a sandbox.ProcessTracer: embed it beside Fake. Its
// ProcessTrace returns a copy of Trace, or Err.
type Traced struct {
	Trace *proctrace.Trace
	Err   error
}

// ProcessTrace is a copy of t.Trace, or t.Err.
func (t *Traced) ProcessTrace(context.Context) (*proctrace.Trace, error) {
	if t.Err != nil {
		return nil, t.Err
	}
	return t.Trace.Clone(), nil
}

var _ sandbox.ProcessTracer = (*Traced)(nil)

// The scripts the process trace's checks run: one that exits 3, one its own SIGTERM ends.
const (
	ptScript     = "#!/bin/sh\nexit 3\n"
	ptTermScript = "#!/bin/sh\nkill -TERM $$\nsleep 5\n"
)

// ptCanary is a process's argument the agent must find nowhere it can read.
const ptCanary = "sandboxtest-pt-canary-3b9e17"

// traceWait polls the trace until ok holds of it (events arrive after the Exec that made them
// returns), failing the test with what's missing after 15 seconds.
func traceWait(ctx context.Context, t *testing.T, pt sandbox.ProcessTracer, what string, ok func(*proctrace.Trace) bool) *proctrace.Trace {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		tr, err := pt.ProcessTrace(ctx)
		if err != nil {
			t.Fatalf("ProcessTrace: %v", err)
		}
		if ok(tr) {
			return tr
		}
		if time.Now().After(deadline) {
			t.Fatalf("the process trace never showed %s (%d processes, complete %v, %q)", what, len(tr.Processes), tr.Complete, tr.Why)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// runsScript reports whether im ran the script at p: its path or its execfn is p (a #! script's
// path is the script or its interpreter, by the source: either reading is accepted).
func runsScript(im proctrace.Image, p string) bool { return im.Path == p || im.Execfn == p }

// scriptRun is the index of the process with an image running script p whose argv ends with
// args (a #! script's argv starts with its interpreter or with itself: either is accepted),
// -1 when none.
func scriptRun(tr *proctrace.Trace, p string, args ...string) (int, proctrace.Image) {
	for i, pr := range tr.Processes {
		for _, im := range pr.Images {
			if runsScript(im, p) && len(im.Argv) >= len(args) && slices.Equal(im.Argv[len(im.Argv)-len(args):], args) {
				return i, im
			}
		}
	}
	return -1, proctrace.Image{}
}

// names are the base names of the programs process i and its ancestors ran (each image's path,
// execfn and argv[0]).
func names(tr *proctrace.Trace, i int) map[string]bool {
	out := map[string]bool{}
	for _, j := range append([]int{i}, tr.Ancestors(i)...) {
		for _, im := range tr.Processes[j].Images {
			for _, n := range []string{im.Path, im.Execfn, first(im.Argv)} {
				if n != "" {
					out[path.Base(n)] = true
				}
			}
		}
	}
	return out
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// checkProcessTrace checks a ProcessTracer: a known script's path, argv, working directory, uid
// and exit, and one its own signal ended; nesting through wrappers and a fork that never execs;
// sax's own sessions marked; out of the agent's reach; kills marked. It returns the trace for
// the check after Stop.
func checkProcessTrace(ctx context.Context, t *testing.T, in sandbox.Instance, cfg Config, root string) *proctrace.Trace {
	pt, ok := in.(sandbox.ProcessTracer)
	if !ok {
		t.Fatal("the backend claims ProcessTrace but its sandbox isn't a ProcessTracer")
	}
	var agent agentExec = func(t *testing.T, argv ...string) sandbox.ExecResult {
		t.Helper()
		res, err := in.Exec(ctx, argv, sandbox.ExecOptions{AgentSession: true})
		if err != nil {
			t.Fatalf("Exec %q: %v", argv, err)
		}
		return res
	}
	res := agent(t, "id", "-u")
	uid, err := strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
	if err != nil {
		t.Fatalf("id -u: %q", res.Stdout)
	}
	for name, body := range map[string]string{"pt.sh": ptScript, "pt-term.sh": ptTermScript} {
		host := filepath.Join(root, name)
		if err := os.WriteFile(host, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := in.CopyIn(ctx, host, "/work/"+name); err != nil {
			t.Fatalf("CopyIn %s: %v", name, err)
		}
	}
	if res := agent(t, "chmod", "755", "/work/pt.sh", "/work/pt-term.sh"); res.ExitCode != 0 {
		t.Fatalf("chmod: %s", res.Stderr)
	}

	var tr *proctrace.Trace
	t.Run("Script", func(t *testing.T) {
		if res := agent(t, "bash", "-lc", `cd /work && ./pt.sh one "two words"`); res.ExitCode != 3 {
			t.Fatalf("pt.sh exited %d: %s", res.ExitCode, res.Stderr)
		}
		if res := agent(t, "bash", "-lc", `cd /work && ./pt-term.sh`); res.ExitCode != 143 {
			t.Errorf("pt-term.sh exited %d, want 143 (SIGTERM)", res.ExitCode)
		}
		tr = traceWait(ctx, t, pt, "pt.sh's and pt-term.sh's exits", func(tr *proctrace.Trace) bool {
			i, _ := scriptRun(tr, "/work/pt.sh", "./pt.sh", "one", "two words")
			j, _ := scriptRun(tr, "/work/pt-term.sh", "./pt-term.sh")
			return i >= 0 && j >= 0 && !tr.Processes[i].End.IsZero() && !tr.Processes[j].End.IsZero()
		})
		if tr.AgentUID != uid {
			t.Errorf("the trace's agent uid is %d, the agent's is %d", tr.AgentUID, uid)
		}
		i, im := scriptRun(tr, "/work/pt.sh", "./pt.sh", "one", "two words")
		p := tr.Processes[i]
		if p.UID != uid || im.Cwd != "/work" || p.ExitCode == nil || *p.ExitCode != 3 || p.Signal != 0 || p.EndedBy != "" || p.Sax {
			t.Errorf("pt.sh's process: uid %d (want %d), cwd %q, exit %v, signal %d, ended by %q, sax %v: want /work, exit 3, the agent's",
				p.UID, uid, im.Cwd, p.ExitCode, p.Signal, p.EndedBy, p.Sax)
		}
		t.Logf("pt.sh's image as traced: path %q, execfn %q, argv %q", im.Path, im.Execfn, im.Argv)
		j, _ := scriptRun(tr, "/work/pt-term.sh", "./pt-term.sh")
		if q := tr.Processes[j]; q.Signal != 15 || q.ExitCode != nil || q.EndedBy != "" {
			t.Errorf("pt-term.sh's process: signal %d, exit %v, ended by %q: want SIGTERM, no exit code, not sax's", q.Signal, q.ExitCode, q.EndedBy)
		}
	})

	t.Run("Nesting", func(t *testing.T) {
		// The Exec's own first program starts without an execve (docker exec's), so bash is
		// started from it, to be seen: then bash execs sh in place, and sh python3.
		agent(t, "sh", "-c", `bash -lc "$0"; true`, `sh -c "python3 -c \"import subprocess; subprocess.run(['/work/pt.sh', 'nested'])\""`)
		agent(t, "sh", "-c", `bash -c 'cd /work && ( ./pt.sh forked; true )'; true`)
		tr := traceWait(ctx, t, pt, "the nested and forked runs of pt.sh", func(tr *proctrace.Trace) bool {
			i, _ := scriptRun(tr, "/work/pt.sh", "nested")
			j, _ := scriptRun(tr, "/work/pt.sh", "forked")
			return i >= 0 && j >= 0
		})
		i, _ := scriptRun(tr, "/work/pt.sh", "nested")
		ns := names(tr, i)
		if !ns["bash"] || !ns["sh"] || !slices.ContainsFunc(slices.Collect(maps.Keys(ns)), func(n string) bool { return strings.HasPrefix(n, "python3") }) {
			t.Errorf("the nested pt.sh's ancestry ran %v: want bash, sh and python3 in it", slices.Sorted(maps.Keys(ns)))
		}
		anc := tr.Ancestors(i)
		if len(anc) == 0 || !tr.Processes[anc[len(anc)-1]].Session {
			t.Errorf("the nested pt.sh's ancestry doesn't reach its exec session: %v", anc)
		}
		j, _ := scriptRun(tr, "/work/pt.sh", "forked")
		if anc := tr.Ancestors(j); len(anc) < 2 || len(tr.Processes[anc[0]].Images) != 0 || !names(tr, anc[1])["bash"] {
			t.Errorf("the forked pt.sh's parent isn't the subshell (a process without images) forked by bash: %v", anc)
		}
	})

	t.Run("SaxSessions", func(t *testing.T) {
		const marker = "sandboxtest-sax-own-5d20"
		if _, err := in.Exec(ctx, []string{"sh", "-c", `/bin/echo "$0" >/dev/null; exit 0`, marker}, sandbox.ExecOptions{}); err != nil {
			t.Fatal(err)
		}
		tr := traceWait(ctx, t, pt, "sax's own command", func(tr *proctrace.Trace) bool {
			return slices.ContainsFunc(tr.Processes, func(p proctrace.Process) bool { return runsWith(p, marker) && !p.End.IsZero() })
		})
		for _, p := range tr.Processes {
			if runsWith(p, marker) && !p.Sax {
				t.Errorf("a process of an Exec without AgentSession isn't Sax: %+v", p)
			}
		}
		if i, _ := scriptRun(tr, "/work/pt.sh", "./pt.sh", "one", "two words"); i >= 0 && tr.Processes[i].Sax {
			t.Error("a process of an AgentSession Exec is Sax")
		}
	})

	t.Run("OutOfReach", func(t *testing.T) { ptOutOfReach(ctx, t, pt, agent, cfg) })
	t.Run("Kills", func(t *testing.T) { ptKills(ctx, t, in, pt, agent) })
	got, err := pt.ProcessTrace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// traceAfterStop checks the trace is readable after Stop, complete, and holds every process the
// trace before it did, with the same images and exits.
func traceAfterStop(ctx context.Context, t *testing.T, in sandbox.Instance, before *proctrace.Trace) {
	pt := in.(sandbox.ProcessTracer)
	after, err := pt.ProcessTrace(ctx)
	if err != nil {
		t.Fatalf("ProcessTrace after Stop: %v: it must keep working", err)
	}
	if !after.Complete {
		t.Errorf("the trace after Stop isn't complete: %q", after.Why)
	}
	type key struct {
		pid   int
		start time.Time
	}
	got := map[key]proctrace.Process{}
	for _, p := range after.Processes {
		got[key{p.PID, p.Start}] = p
	}
	for _, p := range before.Processes {
		q, ok := got[key{p.PID, p.Start}]
		if !ok {
			t.Errorf("process %d (started %v) is gone from the trace after Stop", p.PID, p.Start)
			continue
		}
		if !slices.EqualFunc(p.Images, q.Images, func(a, b proctrace.Image) bool {
			return a.Path == b.Path && a.Execfn == b.Execfn && slices.Equal(a.Argv, b.Argv) && a.Cwd == b.Cwd
		}) || (p.ExitCode == nil) != (q.ExitCode == nil) || (p.ExitCode != nil && *p.ExitCode != *q.ExitCode) || (!p.End.IsZero() && p.Signal != q.Signal) {
			t.Errorf("process %d changed after Stop: %+v, then %+v", p.PID, p, q)
		}
	}
}

// runsWith reports whether one of p's images has s among its arguments.
func runsWith(p proctrace.Process, s string) bool {
	return slices.ContainsFunc(p.Images, func(im proctrace.Image) bool { return slices.Contains(im.Argv, s) })
}

func sleeps300(p proctrace.Process) bool {
	return slices.ContainsFunc(p.Images, func(im proctrace.Image) bool {
		return len(im.Argv) == 2 && path.Base(im.Argv[0]) == "sleep" && im.Argv[1] == "300"
	})
}

// agentExec runs argv as the agent's session (ExecOptions.AgentSession), failing the test when
// it can't.
type agentExec func(t *testing.T, argv ...string) sandbox.ExecResult

// ptOutOfReach checks a traced process's argument is in no file the agent can read, the trace's
// endpoint isn't in its container, and a processes.jsonl it writes feeds nothing.
func ptOutOfReach(ctx context.Context, t *testing.T, pt sandbox.ProcessTracer, agent agentExec, cfg Config) {
	agent(t, "sh", "-c", `/bin/echo "$0" >/dev/null; exit 0`, ptCanary)
	traceWait(ctx, t, pt, "the canary's process", func(tr *proctrace.Trace) bool {
		return slices.ContainsFunc(tr.Processes, func(p proctrace.Process) bool { return runsWith(p, ptCanary) })
	})
	// The canary in halves joined into a pattern file: whole on the grep's command line, the
	// grep would find itself in /proc.
	half := len(ptCanary) / 2
	res := agent(t, "sh", "-c", `p=/tmp/sandboxtest-pt-pat; printf '%s%s\n' "$0" "$1" > $p
grep -rIlf $p /etc /home /opt /root /run /sax /srv /tmp /var /work /usr/local 2>/dev/null | grep -vx $p | head -3; true`, ptCanary[:half], ptCanary[half:])
	if out := strings.TrimSpace(string(res.Stdout)); out != "" {
		t.Errorf("the agent can read a file holding a traced process's argument: %q", out)
	}
	if e := cfg.ProcessTraceEndpoint; e != "" {
		if res := agent(t, "sh", "-c", `test -e "$0"`, e); res.ExitCode == 0 {
			t.Errorf("the trace's endpoint %s is in the agent's environment", e)
		}
	}
	// A processes.jsonl the agent writes feeds nothing: its forged process isn't in the trace.
	forged := "/forged-" + "sandboxtest-bin"
	agent(t, "sh", "-c", `line='{"kind":"process","pid":7,"ppid":1,"start":0,"uid":0,"images":[{"at":0,"path":"'"$0$1"'","argv":["x"],"cwd":"/"}]}'
printf '%s\n' '{"kind":"trace","schema_version":5,"source":"x","agent_uid":0,"complete":true,"lost":0}' "$line" | tee /work/processes.jsonl /tmp/processes.jsonl >/dev/null`, forged[:5], forged[5:])
	tr, err := pt.ProcessTrace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range tr.Processes {
		for _, im := range p.Images {
			if im.Path == forged || im.Execfn == forged {
				t.Errorf("a process the agent wrote into a file is in the trace: %+v", p)
			}
		}
	}
}

// ptKills checks a process KillProcesses ended is EndedBy sax, inside a KillProcesses window.
func ptKills(ctx context.Context, t *testing.T, in sandbox.Instance, pt sandbox.ProcessTracer, agent agentExec) {
	agent(t, "sh", "-c", `nohup sleep 300 >/dev/null 2>&1 & sleep 0.3`)
	if err := in.KillProcesses(ctx); err != nil {
		t.Fatalf("KillProcesses: %v", err)
	}
	tr := traceWait(ctx, t, pt, "the left sleep's end", func(tr *proctrace.Trace) bool {
		return slices.ContainsFunc(tr.Processes, func(p proctrace.Process) bool { return sleeps300(p) && !p.End.IsZero() })
	})
	for _, p := range tr.Processes {
		if sleeps300(p) && p.EndedBy != proctrace.EndedBySax {
			t.Errorf("the sleep KillProcesses ended isn't EndedBy sax: %+v", p)
		}
	}
	if !slices.ContainsFunc(tr.Kills, func(k proctrace.Kill) bool { return k.What == proctrace.KillProcesses && !k.To.Before(k.From) }) {
		t.Errorf("the trace has no KillProcesses window: %+v", tr.Kills)
	}
}
