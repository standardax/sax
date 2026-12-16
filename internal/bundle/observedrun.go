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
// output of the harness command that ran it: one of the record's top-level commands of the run's
// turn, outside Ask turns, recorded no later than matchSlack after its anchor, chosen in this order:
//
//  1. one whose line, normalized (quotes and backslashes dropped, whitespace runs one space), is in
//     the payload of a program that carried it, as whole words (lineIn): a program the run ran
//     before it ran d (bash -lc exec'ing in place), or one its ancestors below the exec session's
//     root ran (the harness's bash -c wrapper). A shell's payload is its -c script, or, when the
//     script evals something, what it evals, so a wrapper's own words (source, pwd) never match;
//     another program's is its arguments (sax-ref run python3 payout.py). Its anchor is the start
//     of the process that ran that program;
//  2. else, by time, the command nearest the run's start, of any kind, when d.RunsCommand holds
//     for it (the parser's reading of its line);
//  3. else none: no output.
//
// Among several, the one at or before its anchor first, then the nearest to it, then one no earlier
// run took, then the first. red redacts a line as the trace was redacted (the run's redactor: the
// trace is redacted before grading, the record's commands only when the run is saved), so a run is
// matched alike as it ends and when sax judge reads its folder; nil leaves lines as they are.
// nil without a trace.
func (d Deliverable) ObservedCommands(r *rec.Record, red func(string) string) []ObservedCommand {
	if r == nil || r.Trace == nil {
		return nil
	}
	if red == nil {
		red = func(s string) string { return s }
	}
	t := r.Trace
	ask := map[string]bool{}
	for _, tu := range r.Turns {
		if tu.Kind == "ask" {
			ask[tu.Name] = true
		}
	}
	taken := map[int]bool{}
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
		// What carried the harness's line, and from when.
		type carrier struct {
			text string
			at   time.Duration
		}
		var carriers []carrier
		addImages := func(q proctrace.Process, ims []proctrace.Image) {
			at := q.Start.Sub(r.Started)
			for _, im := range ims {
				for _, pl := range payloads(im) {
					carriers = append(carriers, carrier{normLine(red(pl)), at})
				}
			}
		}
		addImages(p, p.Images[:max(run, 0)])
		if anc := t.Ancestors(ap.Index); len(anc) > 0 {
			for _, a := range anc[:len(anc)-1] { // not the exec session's root: the harness itself
				addImages(t.Processes[a], t.Processes[a].Images)
			}
		}
		// pick is the best command ok accepts, with its anchor (anchor reports it, ok false: none).
		pick := func(anchor func(c rec.Command) (time.Duration, bool)) int {
			best, bestKey := -1, [4]int64{}
			for i, c := range r.Commands {
				if !c.TopLevel || ask[c.Turn] || c.Turn != ap.Turn {
					continue
				}
				at, ok := anchor(c)
				if !ok || c.At > at+matchSlack {
					continue
				}
				after, dist := int64(0), int64(at-c.At)
				if c.At > at {
					after, dist = 1, int64(c.At-at)
				}
				reused := int64(0)
				if taken[i] {
					reused = 1
				}
				key := [4]int64{after, dist, reused, int64(i)}
				if best < 0 || lessKey(key, bestKey) {
					best, bestKey = i, key
				}
			}
			return best
		}
		oc.Harness = pick(func(c rec.Command) (time.Duration, bool) {
			line := normLine(red(commandLine(c.Line, c.Argv)))
			if line == "" {
				return 0, false
			}
			found, at := false, time.Duration(0)
			for _, ca := range carriers {
				if containsWords(ca.text, line) && (!found || ca.at > at) {
					found, at = true, ca.at // the nearest carrier: the run's own shell before its ancestors'
				}
			}
			return at, found
		})
		if oc.Harness < 0 {
			// By time: the command nearest the run's start, of any kind, if it runs d.
			if i := pick(func(rec.Command) (time.Duration, bool) { return ap.At, true }); i >= 0 && d.RunsCommand(r.Commands[i].Line, r.Commands[i].Argv) {
				oc.Harness, oc.ByTime = i, true
			}
		}
		oc.Line = strings.Join(oc.Argv, " ")
		oc.ExitCode = -1
		if oc.Harness >= 0 {
			taken[oc.Harness] = true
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

func lessKey(a, b [4]int64) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// payloads are what one program a process ran may carry of a harness's command line: a shell's -c
// script, or what the script evals (the harness's wrapper: source a snapshot, eval the command,
// record the working directory), never the wrapper's own words; a shell running a file, nothing;
// any other program, its arguments.
func payloads(im proctrace.Image) []string {
	if len(im.Argv) == 0 {
		return nil
	}
	script, kind := shellScript(im.Argv)
	switch kind {
	case shellNot:
		return []string{strings.Join(im.Argv, " ")}
	case shellRunsScript:
	default:
		return nil
	}
	var evals []string
	for _, c := range splitShell(script) {
		if ws := unwrap(c.words); len(ws) > 1 && ws[0] == "eval" {
			evals = append(evals, strings.Join(ws[1:], " "))
		}
	}
	if len(evals) > 0 {
		return evals
	}
	return []string{script}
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
func (d Deliverable) LastObserved(r *rec.Record, red func(string) string) (ObservedCommand, bool) {
	cs := d.ObservedCommands(r, red)
	if len(cs) == 0 {
		return ObservedCommand{}, false
	}
	return cs[len(cs)-1], true
}

// lastRun is the run of d a judge of it reads (Bundle.Deliverable): with a complete trace, the last
// one the trace saw, labeled by its process, with a note when its output or its exit isn't its
// own; else the last top-level command, outside Ask turns, that runs d (RunsCommand). exit is its
// exit in words ("exit 3"; "no exit" for a run with neither an exit of its own nor a harness
// command's). ok is false when d never ran.
func (d Deliverable) lastRun(r *rec.Record, red func(string) string) (c rec.Command, label, exit, note string, ok bool) {
	if r == nil {
		return rec.Command{}, "", "", "", false
	}
	if Traced(r) {
		oc, ok := d.LastObserved(r, red)
		if !ok {
			return rec.Command{}, "", "", "", false
		}
		exit = fmt.Sprintf("exit %d", oc.ExitCode)
		if !oc.Exited && oc.Harness < 0 {
			exit = "no exit"
		}
		return oc.Command, fmt.Sprintf("[process %d]", oc.Process), exit, oc.Note(), true
	}
	runs := d.ParsedRuns(r)
	if len(runs) == 0 {
		return rec.Command{}, "", "", "", false
	}
	i := runs[len(runs)-1]
	return r.Commands[i], fmt.Sprintf("[command %d]", i), fmt.Sprintf("exit %d", r.Commands[i].ExitCode), "", true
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
			why += ": the exit shown is its harness command's, not the program's own"
		}
		parts = append(parts, why)
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, "; ") + ")"
}

// Observed is d's runs the trace saw (Deliverable.ObservedCommands), their lines redacted as the
// bundle redacts.
func (r *Bundle) Observed(d Deliverable) []ObservedCommand {
	return d.ObservedCommands(r.r, r.redactText)
}

// LastObserved is d's last run the trace saw (Observed's last), ok false when it saw none.
func (r *Bundle) LastObserved(d Deliverable) (ObservedCommand, bool) {
	return d.LastObserved(r.r, r.redactText)
}
