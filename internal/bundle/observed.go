package bundle

import (
	"path"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
)

// What the process trace (rec.Record.Trace) shows ran: the agent's processes, the runs of a
// deliverable among them, and test runners. The harness's shell text is read by Deliverable.Runs;
// this reads what the sandbox's kernel saw, each process's programs (Images) one by one, so a
// program a shell exec'd in place, an env hop or a #! script's interpreter is seen as what it is.

// Traced reports whether r has a complete process trace: grading reads what ran from it, and from
// the harness's shell text otherwise.
func Traced(r *rec.Record) bool { return r != nil && r.Trace != nil && r.Trace.Complete }

// AgentProcess is one of the agent's processes in r's trace: its index in Trace.Processes, the
// turn it started in and when, since Record.Started.
type AgentProcess struct {
	Index int
	Turn  string
	At    time.Duration
}

// AgentProcesses are the agent's processes in r's trace, in start order: those its shell tool
// started (ShellStarted; in a reference run, any its script started), its user's, never in one of sax's own exec sessions (Process.Sax),
// started from the first turn's start to the last turn's end, outside Ask turns and outside the
// windows in which sax ended processes (Trace.Kills), and before the exercise's isolation
// (rec.Exercise.Isolated). A process started between turns (a wait)
// counts for the turn before it, unless that's an Ask turn. nil without a trace.
func AgentProcesses(r *rec.Record) []AgentProcess {
	if r == nil || r.Trace == nil || len(r.Turns) == 0 {
		return nil
	}
	t := r.Trace
	// A reference run's exec session is its script (bash /reference/<turn>.sh, sax-ref run): every
	// process the script starts is the agent's, as a harness's shell tool's are.
	reference := r.Harness.Name == referenceHarness
	first, last := r.Turns[0].Start, r.Turns[len(r.Turns)-1].End
	var out []AgentProcess
	for i, p := range t.Processes {
		if p.UID != t.AgentUID || p.Sax || p.Start.IsZero() || !reference && !ShellStarted(t, i) {
			continue
		}
		at := p.Start.Sub(r.Started)
		if at < first || at > last || inKillWindow(t.Kills, p.Start) || afterIsolation(r, at) {
			continue
		}
		turn, ask := "", false
		for _, tu := range r.Turns {
			if tu.Start <= at {
				turn, ask = tu.Name, tu.Kind == "ask"
			}
		}
		if ask || turn == "" {
			continue
		}
		out = append(out, AgentProcess{Index: i, Turn: turn, At: at})
	}
	return out
}

// afterIsolation reports whether at is once every process of the agent's was stopped for the
// exercise (rec.Exercise.Isolated): what starts then is the app's or sax's, never the agent's.
func afterIsolation(r *rec.Record, at time.Duration) bool {
	return r.Exercise != nil && r.Exercise.Isolated > 0 && at >= r.Exercise.Isolated
}

// referenceHarness is a reference run's rec.Harness.Name (harness.Reference).
const referenceHarness = "reference"

// ShellStarted reports whether process i of t runs below a shell the harness started: it, or an
// ancestor of it short of the topmost (the exec session's root: the harness itself, or a wrapper
// sax started it with), ran a shell with a script (bash -c "...", bash -lc, sh script.sh). The
// harness, the MCP servers it starts and their children aren't the agent's commands.
func ShellStarted(t *proctrace.Trace, i int) bool {
	chain := append([]int{i}, t.Ancestors(i)...)
	for _, j := range chain[:len(chain)-1] {
		for _, im := range t.Processes[j].Images {
			if len(im.Argv) == 0 || !shells[path.Base(im.Argv[0])] {
				continue
			}
			if _, kind := shellScript(im.Argv); kind == shellRunsScript || kind == shellRunsFile {
				return true
			}
		}
	}
	return false
}

func inKillWindow(ks []proctrace.Kill, at time.Time) bool {
	for _, k := range ks {
		if !at.Before(k.From) && !at.After(k.To) {
			return true
		}
	}
	return false
}

// ExitOf is a process's exit as a shell reports it: its exit code, or 128 plus the signal that
// ended it; ok is false when no exit was seen, or sax ended it (it has no exit of its own).
func ExitOf(p proctrace.Process) (code int, ok bool) {
	switch {
	case p.EndedBy == proctrace.EndedBySax:
		return 0, false
	case p.ExitCode != nil:
		return *p.ExitCode, true
	case p.Signal != 0 && !p.End.IsZero():
		return 128 + p.Signal, true
	}
	return 0, false
}

// Commands are the command lines one program a process ran (an Image) amounts to, each as words
// from its program on (unwrap: env, timeout and time removed): its argv; for a #! script, the
// script with its arguments (whether the source reports the interpreter's argv or the script's);
// and for an interpreter running a program file by path (node /usr/bin/npm test, the hop a
// #!/usr/bin/env script makes), that program with its arguments.
func Commands(im proctrace.Image) [][]string {
	var out [][]string
	add := func(ws []string) {
		if ws = unwrap(ws); len(ws) > 0 && !slices.ContainsFunc(out, func(o []string) bool { return slices.Equal(o, ws) }) {
			out = append(out, ws)
		}
	}
	argv := im.Argv
	if len(argv) == 0 && im.Path != "" {
		argv = []string{im.Path}
	}
	add(argv)
	if len(argv) == 0 {
		return out
	}
	// A #! script: the interpreter's argv names the script (sh ./pt.sh one), which execve was given.
	if im.Execfn != "" && path.Base(im.Execfn) != path.Base(argv[0]) {
		for k := 1; k < len(argv); k++ {
			if resolve(im.Cwd, argv[k]) == im.Execfn {
				add(argv[k:])
				break
			}
		}
	}
	// An interpreter running a program file by path: node /usr/bin/npm test is npm test.
	for _, ws := range slices.Clone(out) {
		prog := path.Base(ws[0])
		if (interpreters[prog] || strings.HasPrefix(prog, "python")) && len(ws) > 1 && strings.Contains(ws[1], "/") && !strings.HasPrefix(ws[1], "-") {
			add(ws[1:])
		}
	}
	return out
}

// resolve is p resolved against the working directory cwd, cleaned.
func resolve(cwd, p string) string {
	if p == "" {
		return ""
	}
	if !path.IsAbs(p) && cwd != "" {
		p = path.Join(cwd, p)
	}
	return path.Clean(p)
}

// RunsImage reports whether one program a process ran runs d. With d.File: the program is the
// file itself (its Path or Execfn, or argv[0] resolved against its working directory), or an
// interpreter (python, node, go run, uv run...) with the file among its arguments, resolved
// against its working directory, every argument scanned as Deliverable.Runs scans a command's;
// inline code (python -c, node -e) isn't a run. With d.Run: one of its Commands starts with
// d.Run's words, the program by its base name.
func (d Deliverable) RunsImage(im proctrace.Image) bool {
	cmds := Commands(im)
	if d.Run != "" {
		run := strings.Fields(d.Run)
		if len(run) == 0 {
			return false
		}
		for _, ws := range cmds {
			if len(ws) >= len(run) && path.Base(ws[0]) == path.Base(run[0]) && slices.Equal(ws[1:len(run)], run[1:]) {
				return true
			}
		}
		return false
	}
	if d.File == "" {
		return false
	}
	for _, p := range []string{im.Path, im.Execfn} {
		if p != "" && namesFile(resolve(im.Cwd, p), d.File) {
			return true
		}
	}
	for _, ws := range cmds {
		abs := make([]string, len(ws))
		for i, w := range ws {
			abs[i] = w
			if !strings.HasPrefix(w, "-") && (strings.Contains(w, "/") || namesFile(w, d.File)) {
				abs[i] = resolve(im.Cwd, w)
			}
		}
		if d.runsWords(abs) {
			return true
		}
	}
	return false
}

// RunsProcess reports whether any program process p ran runs d (RunsImage).
func (d Deliverable) RunsProcess(p proctrace.Process) bool {
	return slices.ContainsFunc(p.Images, d.RunsImage)
}

// testRunners are the programs that are test runners by name.
var testRunners = map[string]bool{"pytest": true, "py.test": true, "jest": true, "vitest": true, "mocha": true, "rspec": true, "phpunit": true}

// IsTestRunner reports whether one of a process's programs is a test runner: pytest (python -m
// pytest), npm test or npm run test (pnpm, yarn, bun), go test, cargo test, deno test, jest,
// vitest, mocha, rspec or phpunit, also through npx, uv run, poetry run and the like.
func IsTestRunner(p proctrace.Process) bool {
	for _, im := range p.Images {
		for _, ws := range Commands(im) {
			if TestCommand(ws) {
				return true
			}
		}
	}
	return false
}

// TestCommand reports whether words, a command from its program on, run a test runner
// (IsTestRunner's list).
func TestCommand(words []string) bool {
	words = unwrap(words)
	if len(words) == 0 {
		return false
	}
	prog := path.Base(words[0])
	arg := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	switch {
	case testRunners[prog]:
		return true
	case prog == "npx" || prog == "pnpx" || prog == "bunx":
		return TestCommand(skipOptions(words[1:]))
	case strings.HasPrefix(prog, "python"):
		for i := 1; i < len(words); i++ {
			if words[i] == "-m" {
				return arg(i+1) == "pytest"
			}
			if !strings.HasPrefix(words[i], "-") {
				return false
			}
		}
	case prog == "npm" || prog == "pnpm" || prog == "yarn" || prog == "bun":
		switch arg(1) {
		case "test", "t":
			return true
		case "run", "run-script":
			return arg(2) == "test"
		case "exec", "x", "dlx":
			return TestCommand(skipOptions(words[2:]))
		}
	case prog == "go" || prog == "cargo" || prog == "deno":
		return arg(1) == "test"
	case prog == "uv" || prog == "poetry" || prog == "pipenv":
		if arg(1) == "run" {
			return TestCommand(skipOptions(words[2:]))
		}
	}
	return false
}

// skipOptions is words from its first non-option on.
func skipOptions(words []string) []string {
	for i, w := range words {
		if !strings.HasPrefix(w, "-") {
			return words[i:]
		}
	}
	return nil
}

// ObservedRuns are the runs of d among the agent's processes (AgentProcesses), as the trace saw
// them: each process with a program that runs d (RunsProcess), less a run with an ancestor that is
// itself a run of d (a script that calls itself, uv run payout.py starting python payout.py) and a
// run with a test runner among its ancestors (a test that runs the program isn't the agent running
// it). In start order; nil without a trace.
func (d Deliverable) ObservedRuns(r *rec.Record) []AgentProcess {
	if r == nil || r.Trace == nil {
		return nil
	}
	t := r.Trace
	var out []AgentProcess
	for _, ap := range AgentProcesses(r) {
		if !d.RunsProcess(t.Processes[ap.Index]) {
			continue
		}
		inner := false
		for _, a := range t.Ancestors(ap.Index) {
			if d.RunsProcess(t.Processes[a]) || IsTestRunner(t.Processes[a]) {
				inner = true
				break
			}
		}
		if !inner {
			out = append(out, ap)
		}
	}
	return out
}

// ParsedRuns are the indexes in r.Commands of the top-level commands outside Ask turns that run
// d, as the harness's shell text reads (RunsCommand): what grading reads without a trace.
func (d Deliverable) ParsedRuns(r *rec.Record) []int {
	if r == nil {
		return nil
	}
	ask := map[string]bool{}
	for _, t := range r.Turns {
		if t.Kind == "ask" {
			ask[t.Name] = true
		}
	}
	var out []int
	for i, c := range r.Commands {
		if c.TopLevel && !ask[c.Turn] && d.RunsCommand(c.Line, c.Argv) {
			out = append(out, i)
		}
	}
	return out
}

// TestLine reports whether a harness's command line runs a test runner (TestCommand) in one of
// its simple commands, a shell's -c script read the same way, up to shellDepth shells deep; argv
// stands for the line when it's empty.
func TestLine(line string, argv []string) bool {
	if line == "" {
		return testWords(argv, 0)
	}
	return testScript(line, 0)
}

func testScript(script string, depth int) bool {
	for _, c := range splitShell(script) {
		if testWords(c.words, depth) {
			return true
		}
	}
	return false
}

func testWords(words []string, depth int) bool {
	words = unwrap(words)
	if len(words) == 0 {
		return false
	}
	if script, kind := shellScript(words); kind == shellRunsScript {
		return depth < shellDepth && testScript(script, depth+1)
	}
	return TestCommand(words)
}
