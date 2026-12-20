package saxcmd

import (
	"path/filepath"
	"strings"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/summary"
	"github.com/standardax/sax/results"
)

// report.json's summary (package summary): what sax-check gives it beyond the finished report,
// the attempts' settled states and what was planned.

// planOf is what this invocation plans to run: each task's -n attempts per harness in each mode
// it runs in, plus the attempts already in -run-dir (made before, and counted by the report).
func planOf(c *Config, o options, mode string) []runfiles.PlannedAttempts {
	modes, _ := planSteps(c, o, mode)
	harnesses := splitHarnesses(o.harness)
	type key struct{ task, harness, mode string }
	n := map[key]int{}
	var order []key
	add := func(k key, k2 int) {
		if _, ok := n[k]; !ok {
			order = append(order, k)
		}
		n[k] += k2
	}
	// The cases each mode's step runs: the tasks that run in it, as buildSuiteWithAssert builds them.
	for _, m := range modes {
		for _, h := range harnesses {
			for _, t := range c.Tasks {
				if t.RunsIn(m) {
					add(key{t.ID, h, m}, o.n)
				}
			}
		}
	}
	if prior, err := walkRuns(o.runDir); err == nil {
		for _, r := range prior {
			m := runMode(o.runDir, r.Dir)
			if r.Record == nil || r.Classification != nil || m != modeKeyless && m != modeKeyed && m != modeAccountless {
				continue // a pick run, classified or not, is never a task attempt
			}
			add(key{strings.TrimPrefix(r.Record.Case, "use/"), r.Record.Harness.Name, m}, 1)
		}
	}
	var out []runfiles.PlannedAttempts
	for _, k := range order {
		out = append(out, runfiles.PlannedAttempts{Task: k.task, Harness: k.harness, Mode: k.mode, N: n[k]})
	}
	return out
}

// runMode is a task run's mode: its folder's first part under the run folder (<mode>/<case>/...).
func runMode(runDir, dir string) string {
	rel, err := filepath.Rel(runDir, dir)
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	return first
}

// addAttempt notes a task run for the summary: its settled state, and, where its verdict has no
// rule-4 fact (judged before it, or accountless, which gives no key), sax-check's own reach test
// for a complete run (tr with its pack; nil for an incomplete one).
func (b *builder) addAttempt(task, h, mode string, r results.Run, tr *taskRun) {
	v := r.Settled()
	a := runfiles.SummaryAttemptOf(task, h, mode, r.Record, v)
	legacy := v != nil && v.SchemaVersion != 0 && v.SchemaVersion < 5
	if tr != nil && mode != modeKeyless && (legacy || mode == modeAccountless) {
		a.Unreached = !reachedAPI(*tr)
	}
	if tr != nil && mode == modeKeyless {
		a.Measured, a.Reached = true, reachedAPI(*tr) // Discovery's keyless reach; Succeeded leaves keyless out
	}
	b.attempts = append(b.attempts, a)
}

// readyTasks are the tasks whose keyless attempts need the key, so they get a readiness up to
// auth: every task that runs keyless with the config's credential, unless it's key_optional or
// opted out (ready: false); none
// without a credential (no key to refuse). Nil without a config.
func (b *builder) readyTasks() map[string]bool {
	if b.c == nil {
		return nil
	}
	out := map[string]bool{}
	for _, t := range b.c.Tasks {
		if t.RunsIn(modeKeyless) {
			out[t.ID] = b.c.Credential != nil && !t.KeyOptional && (t.Ready == nil || !t.Ready.Off)
		}
	}
	return out
}

// summary is the report's summary, made last, from the finished report.
func (b *builder) summary() *runfiles.Summary {
	titles := map[string]string{}
	for _, a := range b.attempts {
		titles[a.Harness] = harness.Of(a.Harness).Title
	}
	for _, p := range b.plan {
		titles[p.Harness] = harness.Of(p.Harness).Title
	}
	for _, h := range b.rep.Harnesses {
		titles[h.Harness] = harness.Of(h.Harness).Title
	}
	for _, st := range b.rep.Stages {
		for _, f := range st.Findings {
			if f.Pick != nil {
				titles[f.Pick.Harness] = harness.Of(f.Pick.Harness).Title
			}
			for _, c := range f.Counts {
				titles[c.Harness] = harness.Of(c.Harness).Title
			}
		}
	}
	runfiles.CalibrateAttempts(b.attempts, b.rep.Calibration)
	var timedOut []string
	if b.probe != nil {
		for _, r := range b.probe.Results {
			if r.Status == probe.NotChecked && r.Summary == probe.DeadlinePassed {
				timedOut = append(timedOut, r.ID)
			}
		}
	}
	return summary.Build(summary.Input{Report: b.rep, Attempts: b.attempts, Plan: b.plan, ProbeRan: b.probe != nil,
		TimedOut: timedOut, Keyless: b.keyless, Titles: titles, ReadyTasks: b.readyTasks()})
}
