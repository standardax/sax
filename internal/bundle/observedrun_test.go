package bundle

import (
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
)

// harnessCmds adds the harness's top-level commands to r, each in turn "start" at its second, with
// its exit and output.
type hc struct {
	sec  float64
	line string
	exit int
	out  string
}

func withCmds(r *rec.Record, cs ...hc) *rec.Record {
	for i, c := range cs {
		r.Commands = append(r.Commands, rec.Command{Event: rec.Event{Source: "shell", Turn: "start", At: time.Duration(c.sec * float64(time.Second))},
			ID: i + 1, TopLevel: true, Line: c.line, ExitCode: c.exit, Output: c.out})
	}
	return r
}

func TestObservedCommandsMatchOutput(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	r := withCmds(traced(
		// 0: Codex-like: bash -lc exec'ing python3 in place; the line is in its own first image.
		tp(-1, 1, 3, img("/bin/bash", "-lc", `python3 payout.py --name "Ada L"`), img("python3", "payout.py", "--name", "Ada L")),
		// 1, 2: Claude Code-like: a bash -c wrapper evaluating the line, python3 a child of it,
		// the line quoted inside eval's single quotes.
		tp(-1, 5, 0, img("/bin/bash", "-c", "-l", `source /tmp/snapshot.sh && eval 'cd /work && python3 payout.py --to '\''x y'\''' \< /dev/null && pwd -P >| /tmp/cwd`)),
		tp(1, 5.1, 0, img("python3", "payout.py", "--to", "x y")),
	),
		hc{0.9, `python3 payout.py --name "Ada L"`, 1, "codex out"},
		hc{4.9, `cd /work && python3 payout.py --to 'x y'`, 0, "claude out"},
		hc{5.0, "ls", 0, "unrelated, later"},
	)
	got := d.ObservedCommands(r)
	if len(got) != 2 {
		t.Fatalf("%d observed commands, want 2", len(got))
	}
	if c := got[0]; c.Harness != 0 || c.ByTime || c.Output != "codex out" || c.ExitCode != 3 || !c.Exited || c.Process != 0 {
		t.Errorf("codex-like: %+v", c)
	}
	if c := got[1]; c.Harness != 1 || c.ByTime || c.Output != "claude out" || c.ExitCode != 0 || c.Process != 2 || c.Line != "cd /work && python3 payout.py --to 'x y'" {
		t.Errorf("claude-like: %+v", c)
	}
	if strings.Join(got[1].Argv, " ") != "python3 payout.py --to x y" {
		t.Errorf("argv %q: the program that ran it", got[1].Argv)
	}
	if !got[0].TopLevel || got[0].Turn != "start" || got[0].At != time.Second {
		t.Errorf("place: %+v", got[0].Command)
	}
}

// A run whose shells' arguments don't hold any harness command's line (a script the harness's
// command ran) gets the latest of the turn's commands that runs the deliverable, at or before it.
func TestObservedCommandsFallBackToTime(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	r := withCmds(traced(
		tp(-1, 3, 0, img("/bin/bash", "./go.sh")),
		tp(0, 3.2, 4, img("python3", "payout.py")),
	),
		hc{1, "python3 payout.py --dry", 0, "earlier"},
		hc{2.9, "./go.sh && python3 payout.py", 4, "go.sh's output"},
		hc{8, "python3 payout.py", 0, "later: not this run"},
	)
	got := d.ObservedCommands(r)
	if len(got) != 1 || got[0].Harness != 1 || !got[0].ByTime || got[0].Output != "go.sh's output" || got[0].ExitCode != 4 {
		t.Fatalf("%+v", got)
	}
}

// No harness command matched: no output, and the judge is told so; the exit is the trace's.
func TestObservedCommandsUnmatched(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	r := withCmds(traced(tp(-1, 3, 2, img("python3", "payout.py"))), hc{5, "echo later", 0, "x"})
	got := d.ObservedCommands(r)
	if len(got) != 1 || got[0].Harness != -1 || got[0].Output != "" || got[0].ExitCode != 2 || got[0].Line != "python3 payout.py" {
		t.Fatalf("%+v", got)
	}
	if n := got[0].Note(); !strings.Contains(n, "wasn't matched to a harness command") {
		t.Errorf("note %q", n)
	}
	section, _, ran := New(Input{Rec: r}).Deliverable(d, nil)
	if !ran || !strings.Contains(section, "[process 0] ") || !strings.Contains(section, "(exit 2)") || !strings.Contains(section, "wasn't matched") {
		t.Errorf("section:\n%s", section)
	}
}

// sax ended the run: no exit of its own; the harness command's is shown, and the judge is told.
func TestObservedCommandsEndedBySax(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	p := tp(-1, 3, -1, img("python3", "payout.py"))
	p.Signal, p.EndedBy = 9, proctrace.EndedBySax
	r := withCmds(traced(p), hc{2.5, "python3 payout.py", 137, "partial"})
	got := d.ObservedCommands(r)
	if len(got) != 1 || got[0].Exited || !got[0].EndedBySax || got[0].ExitCode != 137 || got[0].Output != "partial" {
		t.Fatalf("%+v", got)
	}
	if n := got[0].Note(); !strings.Contains(n, "sax ended it") || !strings.Contains(n, "harness command's") {
		t.Errorf("note %q", n)
	}
}

// The judge reads the trace's last run, its exit the trace's, not the last command the shell text
// shows running it; a run inside pytest isn't the deliverable's.
func TestDeliverableSectionReadsTheTrace(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	r := withCmds(traced(
		tp(-1, 1, 0, img("python3", "payout.py")),
		tp(-1, 4, 1, img("python3", "-m", "pytest")),
		tp(1, 4.1, 2, img("python3", "payout.py", "--bad")),
	),
		hc{0.9, "python3 payout.py | tee log", 0, "APPROVE"},
		hc{3.9, "python3 -m pytest", 1, "1 failed"},
	)
	section, _, ran := New(Input{Rec: r}).Deliverable(d, nil)
	if !ran || !strings.Contains(section, "[process 0] ") || !strings.Contains(section, "APPROVE") || strings.Contains(section, "failed") {
		t.Errorf("section:\n%s", section)
	}
	// Without a complete trace: the parser's last run, as before.
	r.Trace.Complete = false
	section, _, ran = New(Input{Rec: r}).Deliverable(d, nil)
	if !ran || !strings.Contains(section, "[command 0] ") {
		t.Errorf("incomplete trace, section:\n%s", section)
	}
	// A complete trace with no run: nothing to judge, whatever the shell text says.
	r.Trace = &proctrace.Trace{Complete: true, AgentUID: 1000}
	if _, _, ran := New(Input{Rec: r}).Deliverable(d, nil); ran {
		t.Error("a complete trace showing no run: ran")
	}
}

func TestNormLine(t *testing.T) {
	for in, want := range map[string]string{
		`  python3  'a b' "c"\` + "\n\td": "python3 a b c d",
		`eval 'x '\''y'\'''`:              "eval x y",
	} {
		if got := normLine(in); got != want {
			t.Errorf("normLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestContainsWords(t *testing.T) {
	for _, c := range []struct {
		s, line string
		want    bool
	}{
		{"eval python3 payout.py; echo", "python3 payout.py", true},
		{"bash -lc python3 payout.py", "python3 payout.py", true},
		{"python3 tools.py", "ls", false},
		{"python3 payout.py.bak", "python3 payout.py", false},
		{"cat x && ls && ls -la", "ls -la", true},
		{"lsof && ls", "ls", true},
	} {
		if got := containsWords(c.s, c.line); got != c.want {
			t.Errorf("containsWords(%q, %q) = %v", c.s, c.line, got)
		}
	}
}

// A short command recorded just after the run, whose line is only part of a word in the run's
// shell, isn't the one that ran it.
func TestObservedCommandsShortLine(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	r := withCmds(traced(tp(-1, 3, 0, img("/bin/bash", "-lc", "python3 payout.py --tools"), img("python3", "payout.py", "--tools"))),
		hc{2.9, "python3 payout.py --tools", 0, "the run's"},
		hc{3.5, "ls", 0, "a listing"},
	)
	if got := d.ObservedCommands(r); len(got) != 1 || got[0].Harness != 0 || got[0].Output != "the run's" {
		t.Fatalf("%+v", got)
	}
}
