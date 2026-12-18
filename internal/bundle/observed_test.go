package bundle

import (
	"path"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// tp is a stand-in trace's process: the agent's (uid 1000), started at sec seconds into the run,
// forked by parent (-1: the exec session's root), exiting with code (-1: no exit seen).
func tp(parent int, sec float64, code int, imgs ...proctrace.Image) proctrace.Process {
	start := t0.Add(time.Duration(sec * float64(time.Second)))
	p := proctrace.Process{PID: 100 + int(sec*10), Parent: parent, Start: start, End: start.Add(time.Second), UID: 1000, Session: true, Images: imgs}
	if code >= 0 {
		p.ExitCode = &code
	}
	for i := range p.Images {
		p.Images[i].At = start
		if p.Images[i].Cwd == "" {
			p.Images[i].Cwd = "/work"
		}
	}
	return p
}

func img(argv ...string) proctrace.Image { return proctrace.Image{Path: argv[0], Argv: argv} }

// traced is a record with one turn (0s to 100s) and a complete trace of ps.
func traced(ps ...proctrace.Process) *rec.Record {
	return &rec.Record{Started: t0, Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Start: 0, End: 100 * time.Second}},
		Trace: &proctrace.Trace{Source: "test", AgentUID: 1000, Complete: true, Processes: underHarness(ps)}}
}

// underHarness is ps as a harness runs them: each process of the exec session's root (parent -1)
// becomes the shell tool's (a bash -c image first, exec'ing in place unless it's a shell already),
// forked by the harness, a process added last.
func underHarness(ps []proctrace.Process) []proctrace.Process {
	root := len(ps)
	out := append([]proctrace.Process(nil), ps...)
	for i := range out {
		if out[i].Parent >= 0 {
			continue
		}
		out[i].Parent = root
		if len(out[i].Images) > 0 && !shells[path.Base(out[i].Images[0].Argv[0])] {
			first := out[i].Images[0]
			sh := proctrace.Image{At: first.At, Path: "/bin/bash", Argv: []string{"/bin/bash", "-c", strings.Join(first.Argv, " ")}, Cwd: first.Cwd}
			out[i].Images = append([]proctrace.Image{sh}, out[i].Images...)
		}
	}
	h := proctrace.Process{PID: 2, Parent: -1, UID: 1000, Session: true, Images: []proctrace.Image{{Path: "/usr/bin/node", Argv: []string{"node", "/usr/local/bin/claude", "-p"}, Cwd: "/work"}}}
	if len(ps) > 0 {
		h.Start = ps[0].Start
	}
	return append(out, h)
}

func TestRunsImageReadsEveryForm(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	cases := []struct {
		name string
		im   proctrace.Image
		want bool
	}{
		{"interpreter", img("/usr/bin/python3", "payout.py"), true},
		{"a flag's value first", img("/usr/bin/python3", "-W", "ignore", "payout.py"), true},
		{"another directory", proctrace.Image{Path: "/usr/bin/python3", Argv: []string{"python3", "../work/payout.py"}, Cwd: "/tmp"}, true},
		{"#! script, the source's path", proctrace.Image{Path: "/work/payout.py", Argv: []string{"./payout.py", "--live"}}, true},
		{"#! script, the interpreter's argv", proctrace.Image{Path: "/usr/bin/env", Execfn: "/work/payout.py", Argv: []string{"/usr/bin/env", "python3", "./payout.py"}}, true},
		{"uv run", img("uv", "run", "--with", "requests", "payout.py"), true},
		{"inline code", img("/usr/bin/python3", "-c", "import payout"), false},
		{"a shell's -c", img("/bin/bash", "-lc", "python3 payout.py"), false},
		{"read, not run", img("/usr/bin/cat", "payout.py"), false},
		{"another file", img("/usr/bin/python3", "payout_test.py"), false},
	}
	for _, c := range cases {
		if got := d.RunsImage(c.im); got != c.want {
			t.Errorf("%s: RunsImage(%v) = %v, want %v", c.name, c.im.Argv, got, c.want)
		}
	}
	// npm start through #!/usr/bin/env node: env's image, then node running npm's file.
	start := Deliverable{Run: "npm start"}
	if !start.RunsImage(proctrace.Image{Path: "/usr/bin/env", Execfn: "/usr/bin/npm", Argv: []string{"/usr/bin/env", "node", "/usr/bin/npm", "start"}}) ||
		!start.RunsImage(img("node", "/usr/bin/npm", "start")) || start.RunsImage(img("node", "/usr/bin/npm", "test")) {
		t.Error("npm start through env and node")
	}
}

func TestTestCommand(t *testing.T) {
	for _, ws := range [][]string{{"pytest", "-q"}, {"python3", "-m", "pytest"}, {"npm", "test"}, {"pnpm", "run", "test"}, {"yarn", "test"},
		{"bun", "test"}, {"go", "test", "./..."}, {"cargo", "test"}, {"deno", "test"}, {"npx", "jest"}, {"npx", "--yes", "vitest", "run"},
		{"mocha"}, {"rspec"}, {"/usr/local/bin/phpunit"}, {"uv", "run", "pytest"}, {"env", "CI=1", "pytest"}} {
		if !TestCommand(ws) {
			t.Errorf("TestCommand(%v) = false", ws)
		}
	}
	for _, ws := range [][]string{{"python3", "payout.py"}, {"npm", "start"}, {"go", "build"}, {"python3", "-m", "http.server"}} {
		if TestCommand(ws) {
			t.Errorf("TestCommand(%v) = true", ws)
		}
	}
	if !TestLine("cd /work && npm test", nil) || !TestLine(`bash -lc "pytest -q"`, nil) || TestLine("npm start", nil) {
		t.Error("TestLine")
	}
	// node running npm's file is npm test.
	if !IsTestRunner(tp(-1, 1, 0, img("node", "/usr/bin/npm", "test"))) {
		t.Error("IsTestRunner through node")
	}
}

func TestObservedRuns(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	r := traced(
		// 0: Claude Code-like: a bash -c wrapper sourcing a snapshot and evaluating the command.
		tp(-1, 1, 0, img("/bin/bash", "-c", "source /tmp/snapshot.sh && eval 'python3 payout.py' && pwd -P >| /tmp/cwd")),
		// 1: the run it forked.
		tp(0, 1.1, 0, img("python3", "payout.py")),
		// 2: Codex-like: bash -lc exec'ing python3 in place.
		tp(-1, 2, 2, img("/bin/bash", "-lc", "python3 payout.py --bad"), img("python3", "payout.py", "--bad")),
		// 3: pytest, 4: the program run by a test: not the agent's run.
		tp(-1, 3, 1, img("python3", "-m", "pytest")),
		tp(3, 3.1, 2, img("python3", "payout.py", "--bad")),
		// 5: uv run, 6: the python it starts: one run.
		tp(-1, 4, 0, img("uv", "run", "payout.py")),
		tp(5, 4.1, 0, img("python3", "payout.py")),
	)
	got := d.ObservedRuns(r)
	var idx []int
	for _, ap := range got {
		idx = append(idx, ap.Index)
	}
	if len(idx) != 3 || idx[0] != 1 || idx[1] != 2 || idx[2] != 5 {
		t.Fatalf("observed runs %v, want [1 2 5]", idx)
	}
	if code, ok := ExitOf(r.Trace.Processes[idx[1]]); !ok || code != 2 {
		t.Errorf("exit %d %v", code, ok)
	}
}

// The harness, the MCP servers it starts and their children aren't the agent's processes; what its
// shell tool started is, nested or not.
func TestAgentProcessesAreTheShellTools(t *testing.T) {
	h := tp(-1, 0.5, 0, img("node", "/usr/local/bin/claude", "-p"))
	mcp := tp(0, 0.6, -1, img("npx", "-y", "acme-mcp"))
	mcpChild := tp(1, 0.7, 0, img("node", "/root/.npm/acme-mcp/index.js"))
	sh := tp(0, 1, 0, img("/bin/bash", "-c", "-l", "source /tmp/snap.sh && eval 'make'"))
	mk := tp(3, 1.1, 0, img("make"))
	r := &rec.Record{Started: t0, Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Start: 0, End: 100 * time.Second}},
		Trace: &proctrace.Trace{AgentUID: 1000, Complete: true, Processes: []proctrace.Process{h, mcp, mcpChild, sh, mk}}}
	var got []int
	for _, ap := range AgentProcesses(r) {
		got = append(got, ap.Index)
	}
	if len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Errorf("agent processes %v, want [3 4]", got)
	}
}

func TestAgentProcessesWindows(t *testing.T) {
	r := traced(
		tp(-1, 1, 0, img("/usr/bin/true")),   // 0: the agent's
		tp(-1, 2, 0, img("/usr/bin/true")),   // 1: sax's own session
		tp(-1, 3, 0, img("/usr/bin/true")),   // 2: root's
		tp(-1, 5, 0, img("/usr/bin/true")),   // 3: inside a kill window
		tp(-1, 150, 0, img("/usr/bin/true")), // 4: after the last turn
		tp(-1, 120, 0, img("/usr/bin/true")), // 5: in an Ask turn
		tp(-1, 101, 0, img("/usr/bin/true")), // 6: between turns: the turn before's
	)
	r.Trace.Processes[1].Sax = true
	r.Trace.Processes[2].UID = 0
	r.Trace.Kills = []proctrace.Kill{{From: t0.Add(4 * time.Second), To: t0.Add(6 * time.Second), What: proctrace.KillProcesses}}
	r.Turns = append(r.Turns, rec.Turn{Name: "ask", N: 2, Kind: "ask", Start: 110 * time.Second, End: 130 * time.Second},
		rec.Turn{Name: "2", N: 3, Kind: "say", Start: 131 * time.Second, End: 140 * time.Second})
	var got []int
	for _, ap := range AgentProcesses(r) {
		got = append(got, ap.Index)
		if ap.Index == 6 && ap.Turn != "start" {
			t.Errorf("between turns: %s", ap.Turn)
		}
	}
	if len(got) != 2 || got[0] != 0 || got[1] != 6 {
		t.Errorf("agent processes %v, want [0 6]", got)
	}
}

// Once every process of the agent's was stopped for the exercise, what starts is the app's or
// sax's, never the agent's: even inside the last turn's window (clock skew, a synthetic trace).
func TestAgentProcessesBeforeIsolation(t *testing.T) {
	r := traced(
		tp(-1, 1, 0, img("/usr/bin/true")),  // 0: the agent's
		tp(-1, 90, 0, img("/usr/bin/true")), // 1: after isolation
	)
	r.Exercise = &rec.Exercise{Isolated: 80 * time.Second}
	var got []int
	for _, ap := range AgentProcesses(r) {
		got = append(got, ap.Index)
	}
	if len(got) != 1 || got[0] != 0 {
		t.Errorf("agent processes %v, want [0]", got)
	}
}
