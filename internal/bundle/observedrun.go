package bundle

import (
	"fmt"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
)

// How a deliverable's run the trace saw (ObservedRuns) becomes a command grading reads: its exit
// and arguments from the trace, its output from the harness's command that ran it. The trace has
// no output; the harness recorded each of its shell tool's commands with what it printed, so the
// run is matched to one of them, by the command's line inside the argv of the shell that ran it,
// else by time.

// ObservedCommand is one run of a deliverable the trace saw, as a command (rec.Command): TopLevel;
// Turn and At its process's; Argv the program that runs the deliverable; Line the matched harness
// command's, else Argv joined; ExitCode the trace's (ExitOf), else, when it has none of its own (sax
// ended it, or no exit was seen), the matched harness command's, else -1; Output the matched
// harness command's.
type ObservedCommand struct {
	rec.Command
	// Process is its index in the trace's processes (processes.jsonl).
	Process int
	// Harness is the index in the record's commands of the harness command matched to it; -1 when
	// none was: it has no output.
	Harness int
	// ByTime: matched by time (the latest of the turn's commands that runs the deliverable), not
	// by its line in a shell's arguments.
	ByTime bool
	// Exited: the trace saw its own exit. False when sax ended it (EndedBySax) or no exit was seen.
	Exited     bool
	EndedBySax bool
}

// matchSlack is how far after a run's start a harness command may be recorded and still be the
// one that ran it: the harness's clock and the sandbox's may differ by up to the runner's maxSkew
// (2 s) before the runner corrects them.
const matchSlack = 2 * time.Second

// ObservedCommands are d's runs as the trace saw them (ObservedRuns), each as a command with the
// output of the harness command that ran it. The harness command is one of the record's
// top-level commands of the run's turn, outside Ask turns, recorded at most matchSlack after the
// run started, and, nearest in time:
//
//  1. one whose line, normalized (quotes and backslashes dropped, whitespace runs one space), is
//     inside, as whole words (containsWords), the normalized argv of a program the run ran before it ran d (bash -lc exec'ing
//     in place) or of one of its ancestors below the exec session's root (the harness's bash -c
//     wrapper, eval and all);
//  2. else one d.RunsCommand holds for (the parser's reading of its line);
//  3. else none: no output.
//
// nil without a trace.
func (d Deliverable) ObservedCommands(r *rec.Record) []ObservedCommand {
	if r == nil || r.Trace == nil {
		return nil
	}
	t := r.Trace
	ask := map[string]bool{}
	for _, tu := range r.Turns {
		if tu.Kind == "ask" {
			ask[tu.Name] = true
		}
	}
	var out []ObservedCommand
	for _, ap := range d.ObservedRuns(r) {
		p := t.Processes[ap.Index]
		oc := ObservedCommand{Process: ap.Index, Harness: -1, EndedBySax: p.EndedBy == proctrace.EndedBySax}
		oc.TopLevel, oc.Turn, oc.At, oc.Source = true, ap.Turn, ap.At, "shell"
		run := -1
		for k, im := range p.Images {
			if d.RunsImage(im) {
				run = k
			}
		}
		if run >= 0 {
			oc.Argv = p.Images[run].Argv
		}
		var cands []string
		for _, im := range p.Images[:max(run, 0)] {
			cands = append(cands, normLine(strings.Join(im.Argv, " ")))
		}
		if anc := t.Ancestors(ap.Index); len(anc) > 0 {
			for _, a := range anc[:len(anc)-1] { // not the exec session's root: the harness itself
				for _, im := range t.Processes[a].Images {
					cands = append(cands, normLine(strings.Join(im.Argv, " ")))
				}
			}
		}
		latest := func(ok func(c rec.Command) bool) int {
			best := -1
			for i, c := range r.Commands {
				if !c.TopLevel || ask[c.Turn] || c.Turn != ap.Turn || c.At > ap.At+matchSlack || !ok(c) {
					continue
				}
				if best < 0 || c.At >= r.Commands[best].At {
					best = i
				}
			}
			return best
		}
		oc.Harness = latest(func(c rec.Command) bool {
			line := normLine(commandLine(c.Line, c.Argv))
			if line == "" {
				return false
			}
			for _, cand := range cands {
				if containsWords(cand, line) {
					return true
				}
			}
			return false
		})
		if oc.Harness < 0 {
			if oc.Harness = latest(func(c rec.Command) bool { return d.RunsCommand(c.Line, c.Argv) }); oc.Harness >= 0 {
				oc.ByTime = true
			}
		}
		oc.Line = strings.Join(oc.Argv, " ")
		oc.ExitCode = -1
		if oc.Harness >= 0 {
			h := r.Commands[oc.Harness]
			oc.Line, oc.Output, oc.ExitCode, oc.ID, oc.EnvKeys = commandLine(h.Line, h.Argv), h.Output, h.ExitCode, h.ID, h.EnvKeys
		}
		if code, ok := ExitOf(p); ok {
			oc.ExitCode, oc.Exited = code, true
		}
		out = append(out, oc)
	}
	return out
}

// normLine is s with quotes and backslashes dropped and every run of whitespace one space, trimmed:
// a harness command's line and the shell argv that carries it (eval '…', bash -lc "…") compare
// equal whatever quoting each used.
func normLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\'', '"', '\\':
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// containsWords reports whether line is in s with no word character right before or after it:
// ls isn't in "python3 tools.py", and python3 payout.py isn't in "python3 payout.py.bak".
func containsWords(s, line string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], line)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(line)
		if (i == 0 || !wordByte(s[i-1])) && (end == len(s) || !wordByte(s[end])) {
			return true
		}
		from = i + 1
	}
}

// wordByte reports whether b continues a word, a path or a file name.
func wordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("_-./", b) >= 0 || b >= 0x80
}

// LastObserved is d's last run the trace saw (ObservedCommands' last), ok false when it saw none.
func (d Deliverable) LastObserved(r *rec.Record) (ObservedCommand, bool) {
	cs := d.ObservedCommands(r)
	if len(cs) == 0 {
		return ObservedCommand{}, false
	}
	return cs[len(cs)-1], true
}

// lastRun is the run of d a judge of it reads (Bundle.Deliverable): with a complete trace, the last
// one the trace saw, labeled by its process, with a note when its output or its exit isn't its
// own; else the last top-level command, outside Ask turns, that runs d (RunsCommand). ok is false
// when d never ran.
func (d Deliverable) lastRun(r *rec.Record) (c rec.Command, label, note string, ok bool) {
	if r == nil {
		return rec.Command{}, "", "", false
	}
	if Traced(r) {
		oc, ok := d.LastObserved(r)
		if !ok {
			return rec.Command{}, "", "", false
		}
		return oc.Command, fmt.Sprintf("[process %d]", oc.Process), oc.Note(), true
	}
	runs := d.ParsedRuns(r)
	if len(runs) == 0 {
		return rec.Command{}, "", "", false
	}
	i := runs[len(runs)-1]
	return r.Commands[i], fmt.Sprintf("[command %d]", i), "", true
}

// Note is what a judge of the run is told about it beyond its command: that its output wasn't
// matched to a harness command, or that it has no exit of its own; "" when neither.
func (oc ObservedCommand) Note() string {
	var parts []string
	if oc.Harness < 0 {
		parts = append(parts, "its output wasn't matched to a harness command, so none is shown")
	}
	if !oc.Exited {
		why := "no exit of its own was seen"
		if oc.EndedBySax {
			why = "sax ended it, so it has no exit of its own"
		}
		if oc.Harness >= 0 {
			why += ": the exit shown is its harness command's"
		} else {
			why += ": the exit shown, -1, is unknown"
		}
		parts = append(parts, why)
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, "; ") + ")"
}
