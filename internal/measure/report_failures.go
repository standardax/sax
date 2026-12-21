package measure

// report -failures: the evidence behind each failing assertion, for the agent reading a run. Per
// failing assertion, up to five sample runs, each with what the verdict points at (its matched
// events, resolved from record.json), or for a require that matched nothing the run's last
// failed requests and commands and its final reply; a judged assertion's reason and evidence; a
// short excerpt of the turn it happened in; and the raw files' paths. Bounded (failuresCap) and
// redacted: never the whole record.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

const (
	// failuresCap is the most report -failures prints, text or JSON: samples are dropped past it,
	// then the runs not counted, then whole failures, the last first.
	failuresCap = 32 << 10
	// failureSamples is the most sample runs per failing assertion.
	failureSamples = 5
	// excerptLen bounds each excerpt (a body, an output, a reply): its head and tail are kept.
	excerptLen = 400
	// fallbackEvents is how many failed requests and commands a require that matched nothing shows.
	fallbackEvents = 3
)

type failuresReport struct {
	SchemaVersion int             `json:"schema_version"` // OutputVersion
	Runs          int             `json:"runs"`
	Failing       int             `json:"failing_runs"`
	Failures      []failure       `json:"failures"`
	NotCounted    []notCountedRun `json:"not_counted,omitempty"`
	// RunFailures are the failed runs (state fail) no deciding assertion failed in: the request
	// cap, a key rule, the exercise. Their why is the state's.
	RunFailures []notCountedRun   `json:"run_failures,omitempty"`
	Truncated   bool              `json:"truncated,omitempty"` // samples or rows were dropped to stay under 32 KiB
	Paths       map[string]string `json:"paths"`               // what each run's files hold
	// RunContext is what the samples share about their runs, once per run: run_context[sample.dir],
	// and its turns[sample.turn]. Only the runs and turns the samples name are in it (set at render,
	// so samples dropped for the cap take their context with them).
	RunContext map[string]*runContext `json:"run_context"`
	contexts   map[string]*runContext // every failing run's, built once
	// failing are the failures' assertion IDs by case, before any cut: the text's tables list
	// them whatever the cap drops.
	failing map[string]map[string]bool
}

// runContext is one run's: who ran it, its files, and the turns its samples' evidence is in.
type runContext struct {
	Harness string                 `json:"harness"`
	Model   string                 `json:"model,omitempty"`
	Wording string                 `json:"wording,omitempty"`
	Record  string                 `json:"record"`
	Verdict string                 `json:"verdict"`
	Turns   map[string]turnContext `json:"turns,omitempty"`
}

// turnContext is a turn's narration and reply, head and tail, and its raw transcript's path.
type turnContext struct {
	Narration string `json:"narration,omitempty"`
	Reply     string `json:"reply,omitempty"`
	File      string `json:"turn_file,omitempty"`
}

// failure is one assertion that failed in at least one run of a case.
type failure struct {
	ID          string          `json:"id"` // verdict.AssertionID
	Case        string          `json:"case"`
	Kind        string          `json:"kind"`
	Description string          `json:"description"`
	Name        string          `json:"name,omitempty"`
	Group       []string        `json:"group,omitempty"`
	Source      string          `json:"source"`
	Role        string          `json:"role"`
	Failed      int             `json:"failed"`  // runs it failed in
	Applied     int             `json:"applied"` // runs it applied in
	Samples     []failureSample `json:"samples"`
	order       int
	undecided   int // of the Failed runs, those where it was undecided
}

// failureSample is one run's evidence for a failed assertion; what's about the run (who ran it, its
// files, the turn's narration and reply) is in the report's run_context[Dir].turns[Turn].
type failureSample struct {
	Dir       string `json:"dir"`
	Turn      string `json:"turn,omitempty"` // the turn the evidence is in: the first matched event's, else the last
	Undecided bool   `json:"undecided,omitempty"`
	// Reason and Evidence are a judged assertion's; Reason also a code assertion's that has one
	// (a panic's, a failure sax saw in the run).
	Reason string `json:"reason,omitempty"`
	// Judged says Reason is a judge's.
	Judged   bool     `json:"-"`
	Evidence []string `json:"evidence,omitempty"`
	// Matched are the events the verdict points at; Instead, for a require that matched
	// nothing, the run's last failed requests and commands.
	Matched []evidenceItem `json:"matched,omitempty"`
	Instead []evidenceItem `json:"instead,omitempty"`
	// Grading is what the grading command a grading assertion names recorded (record.json's graded).
	Grading *gradingEvidence `json:"grading,omitempty"`
}

// gradingEvidence is a grading command's outcome, for an assertion on it: grading "g" passed, or
// grading "g" reported the check "X" ok.
type gradingEvidence struct {
	Command      string         `json:"command"`
	Check        string         `json:"check,omitempty"`        // the check the assertion names
	NotRun       bool           `json:"not_run,omitempty"`      // the command isn't in record.json's graded
	ExitCode     *int           `json:"exit_code,omitempty"`    // its exit status (none when it didn't run)
	CheckOK      *bool          `json:"check_ok,omitempty"`     // whether Check was ok, when it was reported and its file read
	Detail       string         `json:"detail,omitempty"`       // what it said about Check, when not ok
	NotReported  bool           `json:"not_reported,omitempty"` // Check wasn't in its checks file
	FailedChecks []gradingCheck `json:"failed_checks,omitempty"`
	ChecksUnread string         `json:"checks_unread,omitempty"` // why its checks file couldn't be read
	Stderr       string         `json:"stderr,omitempty"`        // when it exited non-zero
	Stdout       string         `json:"stdout,omitempty"`        // when it exited non-zero with nothing on stderr
}

// gradingCheck is a check a grading command reported not ok.
type gradingCheck struct {
	Name   string `json:"check"`
	Detail string `json:"detail,omitempty"`
}

type evidenceItem struct {
	Kind  string `json:"kind"`
	Index int    `json:"index"`
	Turn  string `json:"turn,omitempty"`
	Text  string `json:"text"`
	// The text report's parts of Text: the event's line (a request's without its scheme), and a
	// request's bodies (compact JSON when they're JSON) or a command's output, each cleaned and cut.
	line, sent, got, output string
}

type notCountedRun struct {
	Dir    string `json:"dir"`
	Case   string `json:"case"`
	Why    string `json:"why"`
	Record string `json:"record,omitempty"`
}

var failurePaths = map[string]string{
	"record":    "record.json: everything the run recorded (requests, commands, edits, turns, graded: the grading commands' outcomes); an event's index is into its kind's list",
	"verdict":   "verdict.json: each assertion's verdict, and a judged one's samples",
	"turn_file": "the turn's raw transcript as the harness streamed it (JSON Lines)",
}

// RunFailures is report -failures over a store's run folders: text (o.ASCII for plain marks,
// o.Verbose for each row's description), or JSON with o.JSON. The suite's registered secret formats are
// redacted too (a key the agent obtained that the run didn't learn).
func RunFailures(ctx context.Context, w io.Writer, s Suite, st store.Store, dirs []string, o ReportOptions) error {
	if len(dirs) == 0 {
		return fmt.Errorf("give one or more run folders")
	}
	runs, _, err := loadRunsFrom(ctx, st, dirs, nil)
	if err != nil {
		return err
	}
	rep, err := buildFailures(ctx, st, runs, s.Formats)
	if err != nil {
		return err
	}
	render := func(r failuresReport) []byte {
		r.RunContext = referencedContext(r)
		b, _ := json.MarshalIndent(r, "", "  ")
		return append(b, '\n')
	}
	if !o.JSON {
		heads := failureHeads(runs)
		render = func(r failuresReport) []byte { return textFailures(r, heads, len(runs), o) }
	}
	// The cap holds on the bytes written: every text in rep was cleaned before it was cut.
	out := render(rep)
	if len(out) > failuresCap {
		out = fitted(rep, render)
	}
	_, err = w.Write(out)
	return err
}

// fitted renders rep with the fewest drops (dropOne, in its order) that render within failuresCap,
// or with everything dropped when none do. Each drop renders shorter (a sample's lines outweigh the
// "k of n shown" line its first drop adds), so the fewest is found by halving; drops go on one at
// a time from there should a render not be, so the cap holds whatever.
func fitted(rep failuresReport, render func(failuresReport) []byte) []byte {
	cut := func(k int) failuresReport {
		r := rep
		r.Failures = slices.Clone(rep.Failures) // dropOne shortens the samples of these copies only
		r.Truncated = true
		for range k {
			dropOne(&r)
		}
		return r
	}
	most := len(rep.Failures) + len(rep.NotCounted) + len(rep.RunFailures)
	for _, f := range rep.Failures {
		most += len(f.Samples)
	}
	lo, hi := 1, most // the answer is in [lo, hi]: most drops everything
	for lo < hi {
		if mid := (lo + hi) / 2; len(render(cut(mid))) <= failuresCap {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	r := cut(lo)
	out := render(r)
	for len(out) > failuresCap && dropOne(&r) {
		out = render(r)
	}
	return out
}

// referencedContext is r's run context for the samples it holds: each sample's run, with only the
// turns samples name.
func referencedContext(r failuresReport) map[string]*runContext {
	out := map[string]*runContext{}
	for _, f := range r.Failures {
		for _, s := range f.Samples {
			c := r.contexts[s.Dir]
			if c == nil {
				continue
			}
			rc := out[s.Dir]
			if rc == nil {
				cp := *c
				cp.Turns = nil
				rc = &cp
				out[s.Dir] = rc
			}
			if t, ok := c.Turns[s.Turn]; ok && s.Turn != "" {
				if rc.Turns == nil {
					rc.Turns = map[string]turnContext{}
				}
				rc.Turns[s.Turn] = t
			}
		}
	}
	return out
}

// dropOne drops what's least needed to fit the cap: a sample while any is left, then a run not
// counted, then the last failure, then the last run failure; false when there's nothing left to
// drop.
func dropOne(r *failuresReport) bool {
	switch {
	case dropSample(r):
	case len(r.NotCounted) > 0:
		r.NotCounted = r.NotCounted[:len(r.NotCounted)-1]
	case len(r.Failures) > 0:
		r.Failures = r.Failures[:len(r.Failures)-1]
	case len(r.RunFailures) > 0:
		r.RunFailures = r.RunFailures[:len(r.RunFailures)-1]
	default:
		return false
	}
	return true
}

// dropSample drops the last sample of the failure holding the most (one sample each is kept as
// long as possible); false when there's none left to drop.
func dropSample(r *failuresReport) bool {
	best := -1
	for i, f := range r.Failures {
		if len(f.Samples) > 0 && (best < 0 || len(f.Samples) > len(r.Failures[best].Samples) ||
			(len(f.Samples) == len(r.Failures[best].Samples) && i > best)) {
			best = i
		}
	}
	if best < 0 {
		return false
	}
	f := &r.Failures[best]
	f.Samples = f.Samples[:len(f.Samples)-1]
	return true
}

// buildFailures collects the failing assertions of runs, with up to failureSamples sample runs each.
func buildFailures(ctx context.Context, st store.Store, runs []reportRun, formats detect.Config) (failuresReport, error) {
	pats := formats
	rep := failuresReport{SchemaVersion: OutputVersion, Runs: len(runs), Failures: []failure{}, Paths: maps.Clone(failurePaths),
		contexts: map[string]*runContext{}, failing: map[string]map[string]bool{}}
	byKey := map[string]*failure{}
	var keys []string
	for _, r := range runs {
		recPath := filepath.Join(r.Dir, "record.json")
		cl := newCleaner(pats, nil)
		switch {
		case r.Error != "":
			rep.NotCounted = append(rep.NotCounted, notCountedRun{Dir: r.Dir, Case: r.Case, Why: "couldn't be judged: " + clipLong(cl.clean(r.Error)), Record: recPath})
			continue
		case r.Incomplete != "":
			rep.NotCounted = append(rep.NotCounted, notCountedRun{Dir: r.Dir, Case: r.Case, Why: "incomplete: " + clipLong(cl.clean(r.Incomplete)), Record: recPath})
			continue
		case !rated(r):
			// Not graded, void or no verdict: out of the pass rate, as the report counts it, so its
			// assertions aren't failures here (a keyless run's requirements fail by design).
			rep.NotCounted = append(rep.NotCounted, notCountedRun{Dir: r.Dir, Case: r.Case,
				Why: strings.ToLower(StateWord(r.State)) + ": " + clipLong(cl.clean(r.StateWhy)), Record: recPath})
			continue
		}
		var failed []verdict.Assertion
		for _, a := range r.Assertions {
			if a.Applied && (!a.Pass || a.Undecided) {
				failed = append(failed, a)
			}
		}
		for i, a := range r.Assertions {
			if !a.Applied {
				continue
			}
			k := failureKey(r.Case, a)
			if f := byKey[k]; f != nil {
				f.Applied++
			} else {
				role := a.Role
				if role == "" {
					role = verdict.RoleDecides
				}
				src := a.Source
				if src == "" {
					src = verdict.SourceCode
				}
				byKey[k] = &failure{ID: verdict.AssertionID(a), Case: r.Case, Kind: a.Kind, Description: a.Description, Name: a.Name, Group: a.Group,
					Source: src, Role: role, Applied: 1, order: i}
				keys = append(keys, k)
			}
		}
		if r.State == verdict.StateFail {
			rep.Failing++
			if !slices.ContainsFunc(failed, func(a verdict.Assertion) bool { return a.Role != verdict.RoleAdvises }) {
				rep.RunFailures = append(rep.RunFailures, notCountedRun{Dir: r.Dir, Case: r.Case, Why: clipLong(cl.clean(r.StateWhy)), Record: recPath})
			}
		}
		if len(failed) == 0 {
			continue
		}
		var record *rec.Record
		if b, err := st.ReadFile(ctx, filepath.ToSlash(r.Dir), "record.json"); err == nil {
			var rc rec.Record
			if json.Unmarshal(b, &rc) == nil {
				record = &rc
				cl = newCleaner(pats, record)
				// The process trace, which a "process" event refers into (a deliverable's run, a
				// processes check's process): unreadable, they're described by index alone.
				if pb, err := st.ReadFile(ctx, filepath.ToSlash(r.Dir), proctrace.FileName); err == nil {
					if t, _, err := proctrace.Decode(pb, rc.Started); err == nil {
						rc.Trace = t
					}
				}
			}
		}
		turnFiles := map[string]bool{}
		if fs, err := st.List(ctx, path.Join(store.RunID(r.Dir), "turns")); err == nil {
			for _, f := range fs {
				turnFiles[path.Base(f)] = true
			}
		}
		ctx := &runContext{Harness: r.Harness, Model: r.Model, Wording: r.Wording,
			Record: filepath.Join(r.Dir, "record.json"), Verdict: filepath.Join(r.Dir, "verdict.json"), Turns: map[string]turnContext{}}
		rep.contexts[r.Dir] = ctx
		for _, a := range failed {
			f := byKey[failureKey(r.Case, a)]
			f.Failed++
			if a.Undecided {
				f.undecided++
			}
			if len(f.Samples) < failureSamples {
				f.Samples = append(f.Samples, cl.sampleOf(r, a, record, turnFiles, ctx))
			}
		}
	}
	for _, k := range keys {
		if f := byKey[k]; f.Failed > 0 {
			rep.Failures = append(rep.Failures, *f)
			if rep.failing[f.Case] == nil {
				rep.failing[f.Case] = map[string]bool{}
			}
			rep.failing[f.Case][f.ID] = true
		}
	}
	// Deciding first, then the most failed, then the suite's order.
	sort.SliceStable(rep.Failures, func(i, j int) bool {
		a, b := rep.Failures[i], rep.Failures[j]
		if a.Case != b.Case {
			return a.Case < b.Case
		}
		if (a.Role == verdict.RoleDecides) != (b.Role == verdict.RoleDecides) {
			return a.Role == verdict.RoleDecides
		}
		if a.Failed != b.Failed {
			return a.Failed > b.Failed
		}
		return a.order < b.order
	})
	return rep, nil
}

// failureKey is what makes two runs' failed assertions one row: the case and every part of the
// assertion that names it.
func failureKey(c string, a verdict.Assertion) string {
	role, src := a.Role, a.Source
	if role == "" {
		role = verdict.RoleDecides
	}
	if src == "" {
		src = verdict.SourceCode
	}
	return strings.Join([]string{c, a.Kind, a.Description, a.Name, role, src, strings.Join(a.Group, "/")}, "\x00")
}

// sampleOf is one run's evidence for a failed assertion; the turn its evidence is in goes in ctx,
// the run's context, once. turnFiles are the names of the files in the run's turns folder, as its
// store lists them.
func (cl cleaner) sampleOf(r reportRun, a verdict.Assertion, rc *rec.Record, turnFiles map[string]bool, ctx *runContext) failureSample {
	s := failureSample{Dir: r.Dir, Undecided: a.Undecided, Judged: a.Source == verdict.SourceJudged}
	if a.Source == verdict.SourceJudged {
		s.Reason = cl.clean(a.Reason)
		for _, e := range a.Evidence {
			s.Evidence = append(s.Evidence, cl.clean(e))
		}
	} else if a.Reason != "" {
		// A code assertion's reason: a panic's, or what sax saw fail the run (record.json's
		// failures), which says what happened in this run.
		s.Reason = cl.excerpt(a.Reason)
	}
	if rc == nil {
		return s
	}
	turn := ""
	for _, ev := range a.Matched {
		it := cl.describeEvent(rc, ev)
		s.Matched = append(s.Matched, it)
		if turn == "" {
			turn = it.Turn
		}
	}
	s.Grading = cl.gradingOf(rc, a)
	if len(a.Matched) == 0 && a.Kind == "require" && a.Source != verdict.SourceJudged && s.Grading == nil {
		s.Instead = cl.lastFailures(rc)
	}
	if turn == "" && len(rc.Turns) > 0 {
		turn = rc.Turns[len(rc.Turns)-1].Name
	}
	for _, t := range rc.Turns {
		if t.Name != turn {
			continue
		}
		s.Turn = t.Name
		if _, ok := ctx.Turns[t.Name]; ok {
			break
		}
		tc := turnContext{Reply: cl.excerpt(t.Reply)}
		var narr []string
		for _, n := range rc.Narrations {
			if n.Turn == t.Name {
				narr = append(narr, n.Text)
			}
		}
		tc.Narration = cl.excerpt(strings.Join(narr, "\n"))
		if name := fmt.Sprintf("%d-%s.jsonl", t.N, t.Name); turnFiles[name] {
			tc.File = filepath.Join(r.Dir, "turns", name)
		}
		ctx.Turns[t.Name] = tc
		break
	}
	return s
}

var (
	// gradePassedRE and gradeCheckRE are a grading assertion's description (record.go:
	// GradeResult.Passed, GradeResult.Check), its names quoted as strconv.Quote quotes them.
	gradePassedRE = regexp.MustCompile(`^grading ("(?:[^"\\]|\\.)*") passed$`)
	gradeCheckRE  = regexp.MustCompile(`^grading ("(?:[^"\\]|\\.)*") reported the check ("(?:[^"\\]|\\.)*") ok$`)
)

// gradingOf is what record.json's graded holds for the grading command a's description names
// (grading "g" passed; grading "g" reported the check "X" ok), else nil. An assertion built from
// several (Both, Either, Not) isn't matched.
func (cl cleaner) gradingOf(rc *rec.Record, a verdict.Assertion) *gradingEvidence {
	var name, check string
	if m := gradeCheckRE.FindStringSubmatch(a.Description); m != nil {
		n, err1 := strconv.Unquote(m[1])
		c, err2 := strconv.Unquote(m[2])
		if err1 != nil || err2 != nil {
			return nil
		}
		name, check = n, c
	} else if m := gradePassedRE.FindStringSubmatch(a.Description); m != nil {
		n, err := strconv.Unquote(m[1])
		if err != nil {
			return nil
		}
		name = n
	} else {
		return nil
	}
	g := &gradingEvidence{Command: clipLong(cl.clean(name)), Check: clipLong(cl.clean(check))}
	res, ok := rc.Graded[name]
	if !ok {
		g.NotRun = true
		return g
	}
	exit := res.ExitCode
	g.ExitCode = &exit
	g.ChecksUnread = cl.excerpt(res.ChecksUnread)
	if check != "" {
		found, ok := false, true
		for _, c := range res.Checks { // the first not-ok report of it: checkOK fails on any
			if c.Name == check {
				found = true
				if !c.OK {
					ok, g.Detail = false, cl.excerpt(c.Detail)
					break
				}
			}
		}
		g.NotReported = !found && res.ChecksUnread == ""
		if found && res.ChecksUnread == "" {
			g.CheckOK = &ok // ok: a never assertion on it failed because it held
		}
	} else {
		for _, c := range res.Checks {
			if !c.OK && len(g.FailedChecks) < 3 {
				g.FailedChecks = append(g.FailedChecks, gradingCheck{Name: clipLong(cl.clean(c.Name)), Detail: cl.excerpt(c.Detail)})
			}
		}
	}
	if res.ExitCode != 0 {
		if g.Stderr = cl.excerpt(res.Stderr); g.Stderr == "" {
			g.Stdout = cl.excerpt(res.Stdout)
		}
	}
	return g
}

// lastFailures are a run's last failed requests (blocked, refused, an error status, 400 and up, or no
// response at all) and commands (non-zero exit), at most fallbackEvents of each, in the order they
// happened. A redirect, a 304 or a WebSocket's 101 isn't a failure; the harness's own traffic and
// the simulated person's aren't the agent's.
func (cl cleaner) lastFailures(rc *rec.Record) []evidenceItem {
	var reqs, cmds []evidenceItem
	for i := len(rc.Requests) - 1; i >= 0 && len(reqs) < fallbackEvents; i-- {
		q := rc.Requests[i]
		if q.Harness || q.Source == "person" || (q.Blocked == "" && q.Refused == "" && q.Status != 0 && q.Status < 400) {
			continue
		}
		reqs = append([]evidenceItem{cl.describeEvent(rc, verdict.Event{Kind: "request", Index: i})}, reqs...)
	}
	for i := len(rc.Commands) - 1; i >= 0 && len(cmds) < fallbackEvents; i-- {
		if rc.Commands[i].ExitCode == 0 {
			continue
		}
		cmds = append([]evidenceItem{cl.describeEvent(rc, verdict.Event{Kind: "command", Index: i})}, cmds...)
	}
	return append(reqs, cmds...)
}

// describeEvent resolves a verdict's event in the record to a line of text.
func (cl cleaner) describeEvent(rc *rec.Record, ev verdict.Event) evidenceItem {
	it := evidenceItem{Kind: ev.Kind, Index: ev.Index}
	in := func(n int) bool { return ev.Index >= 0 && ev.Index < n }
	switch ev.Kind {
	case "request":
		if in(len(rc.Requests)) {
			q := rc.Requests[ev.Index]
			it.Turn = q.Turn
			it.Text = cl.requestText(q)
			it.line, it.sent, it.got = cl.requestLine(q), cl.body(q.Body), cl.body(q.RespBody)
		}
	case "command":
		if in(len(rc.Commands)) {
			c := rc.Commands[ev.Index]
			it.Turn = c.Turn
			it.Text = fmt.Sprintf("$ %s -> exit %d", clipLong(cl.clean(c.Line)), c.ExitCode)
			it.line, it.output = it.Text, cl.excerpt(c.Output)
			if c.Output != "" {
				it.Text += "\n" + it.output
			}
		}
	case "tool_call":
		if in(len(rc.ToolCalls)) {
			c := rc.ToolCalls[ev.Index]
			it.Turn = c.Turn
			it.Text = fmt.Sprintf("%s.%s(%s)", clipLong(cl.clean(c.Server)), clipLong(cl.clean(c.Tool)), cl.excerpt(string(c.Args)))
			if c.Blocked != "" {
				it.Text += " blocked by " + clipLong(cl.clean(c.Blocked))
			} else if c.Refused != "" {
				it.Text += " refused by sax: " + clipLong(cl.clean(c.Refused))
			} else if c.IsError {
				it.Text += " -> error: " + cl.excerpt(string(c.Result))
			} else {
				it.Text += " -> " + cl.excerpt(string(c.Result))
			}
		}
	case "edit":
		if in(len(rc.Edits)) {
			e := rc.Edits[ev.Index]
			it.Turn, it.Text = e.Turn, e.Op+" "+clipLong(cl.clean(e.Path))
		}
	case "fetch":
		if in(len(rc.Fetches)) {
			f := rc.Fetches[ev.Index]
			it.Turn, it.Text = f.Turn, fmt.Sprintf("fetch %s -> %d", clipLong(cl.clean(f.URL)), f.Status)
		}
	case "search":
		if in(len(rc.Searches)) {
			s := rc.Searches[ev.Index]
			it.Turn, it.Text = s.Turn, "search "+clipLong(cl.clean(s.Query))
		}
	case "turn":
		if in(len(rc.Turns)) {
			t := rc.Turns[ev.Index]
			it.Turn, it.Text = t.Name, "reply: "+cl.excerpt(t.Reply)
		}
	case "grade_request":
		if g, ok := rc.Graded[ev.Of]; ok && ev.Index >= 0 && ev.Index < len(g.Requests) {
			q, who := g.Requests[ev.Index], "grading "+strconv.Quote(clipLong(cl.clean(ev.Of)))+": "
			it.Text = who + cl.requestText(q)
			it.line, it.sent, it.got = who+cl.requestLine(q), cl.body(q.Body), cl.body(q.RespBody)
		}
	case "process":
		if t := rc.Trace; t != nil && in(len(t.Processes)) {
			if p := t.Processes[ev.Index]; len(p.Images) > 0 {
				it.Text = "process " + clipLong(cl.clean(strings.Join(p.Images[len(p.Images)-1].Argv, " ")))
				switch {
				case p.ExitCode != nil:
					it.Text += fmt.Sprintf(" -> exit %d", *p.ExitCode)
				case p.EndedBy == proctrace.EndedBySax:
					it.Text += " -> ended by sax"
				case p.Signal != 0:
					it.Text += fmt.Sprintf(" -> signal %d", p.Signal)
				}
				it.line = it.Text
				at := p.Start.Sub(rc.Started)
				for _, tu := range rc.Turns {
					if tu.Start <= at {
						it.Turn = tu.Name
					}
				}
			}
		}
		if it.Text == "" {
			it.Text = fmt.Sprintf("process %d (see processes.jsonl)", ev.Index)
		}
	case "file", "home_file":
		it.Index = -1
		it.line = clipLong(cl.clean(ev.Path))
		it.Text = ev.Kind + " " + it.line
	}
	if it.Text == "" {
		it.Text = fmt.Sprintf("%s %d (see record.json)", ev.Kind, ev.Index)
	}
	return it
}

// requestLine is a request as the text report heads it: its method, its URL without the scheme,
// its status, and the guard that blocked it or why sax refused it.
func (cl cleaner) requestLine(q rec.Request) string {
	u := clipLong(cl.clean(q.URL))
	for _, scheme := range []string{"https://", "http://"} {
		u = strings.TrimPrefix(u, scheme)
	}
	s := fmt.Sprintf("%s %s -> %d", clipLong(cl.clean(q.Method)), u, q.Status)
	if q.Blocked != "" {
		s += " blocked by " + clipLong(cl.clean(q.Blocked))
	}
	if q.Refused != "" {
		s += " refused by sax: " + clipLong(cl.clean(q.Refused))
	}
	return s
}

// body is a request's or response's body for the text report: cleaned, as compact JSON when it's
// JSON (else its whitespace runs as one space), and cut as an excerpt is.
func (cl cleaner) body(b []byte) string {
	s := cl.clean(string(b))
	var c bytes.Buffer
	if json.Compact(&c, []byte(s)) == nil {
		s = c.String()
	} else {
		s = strings.Join(strings.Fields(s), " ")
	}
	return cl.excerpt(s)
}

func (cl cleaner) requestText(q rec.Request) string {
	s := fmt.Sprintf("%s %s -> %d", clipLong(cl.clean(q.Method)), clipLong(cl.clean(q.URL)), q.Status)
	if q.Blocked != "" {
		s += " blocked by " + clipLong(cl.clean(q.Blocked))
	}
	if q.Refused != "" {
		s += " refused by sax: " + clipLong(cl.clean(q.Refused))
	}
	if len(q.Body) > 0 {
		s += "\n  sent: " + cl.excerpt(string(q.Body))
	}
	if len(q.RespBody) > 0 {
		s += "\n  got: " + cl.excerpt(string(q.RespBody))
	}
	return s
}

// cleaner cleans the text a failure report takes from one run's record (clean).
type cleaner struct {
	red *redact.Redactor // the suite's registered secret formats, the record's placeholders and substitutes kept
}

// newCleaner is the cleaner for a run's record (nil when it couldn't be read): the suite's
// registered secret formats, its placeholders and issued substitutes left alone.
func newCleaner(formats detect.Config, rc *rec.Record) cleaner {
	reg := formats.Detector()
	if reg == nil {
		return cleaner{}
	}
	var keep []string
	if rc != nil {
		for _, ph := range rc.Placeholders {
			keep = append(keep, ph)
		}
		keep = append(keep, rc.Issued...)
	}
	return cleaner{red: redact.New(nil, redact.Options{Registered: reg, Keep: keep})}
}

// clean redacts what looks like a key, a Basic credential, a URI's password and a match of the
// suite's registered secret formats. The record is
// already redacted of the run's own values; this catches what another source left. Clean before
// cutting: a key cut in two no longer looks like one.
func (cl cleaner) clean(s string) string {
	s = redact.URIPasswords(s, func(string) bool { return true })
	s = basicRE.ReplaceAllString(s, "${1}[redacted]")
	s = redact.KeyShapedRE.ReplaceAllString(s, "[redacted key-shaped]")
	return cl.red.String(s)
}

// basicRE is an HTTP Basic credential: user:password in base64.
var basicRE = regexp.MustCompile(`(?i)(\bBasic\s+)[A-Za-z0-9+/_-]{8,}={0,2}`)

// excerptSlack is how far past excerptLen a text may run before it's cut: cutting a few bytes
// would put a longer marker in their place.
const excerptSlack = 40

// excerpt is s cleaned, its head and tail kept when it's longer than excerptLen (and the slack).
func (cl cleaner) excerpt(s string) string {
	s = strings.TrimSpace(cl.clean(s))
	if len(s) <= excerptLen+excerptSlack {
		return s
	}
	head, tail := s[:excerptLen/2], s[len(s)-excerptLen/2:]
	return strings.ToValidUTF8(head, "") + fmt.Sprintf(" […%d bytes…] ", len(s)-excerptLen) + strings.ToValidUTF8(tail, "")
}

func clipLong(s string) string {
	if len(s) > 2*excerptLen {
		return strings.ToValidUTF8(s[:2*excerptLen], "") + "…"
	}
	return s
}

// failureLabel is the assertion's name, or the checklist's (shortName).
func failureLabel(f failure) string {
	if f.Name != "" {
		return f.Name
	}
	return shortName(assertionReport{Kind: f.Kind, Description: f.Description, Source: f.Source})
}

// gradingLines are a grading command's outcome as text.
func gradingLines(g *gradingEvidence) []string {
	who := "grading " + strconv.Quote(g.Command)
	if g.NotRun {
		return []string{who + ": didn't run (it isn't in record.json's graded)"}
	}
	first := fmt.Sprintf("%s: exit %d", who, *g.ExitCode)
	switch {
	case g.Check != "" && g.NotReported:
		first += "; the check " + strconv.Quote(g.Check) + " wasn't reported"
	case g.CheckOK != nil && *g.CheckOK:
		first += "; the check " + strconv.Quote(g.Check) + " was ok"
	case g.CheckOK != nil:
		first += "; the check " + strconv.Quote(g.Check) + " not ok"
		if g.Detail != "" {
			first += ": " + g.Detail
		}
	}
	lines := []string{first}
	for _, c := range g.FailedChecks {
		l := "  check " + strconv.Quote(c.Name) + " not ok"
		if c.Detail != "" {
			l += ": " + c.Detail
		}
		lines = append(lines, l)
	}
	if g.ChecksUnread != "" {
		lines = append(lines, "  its checks file couldn't be read: "+g.ChecksUnread)
	}
	if g.Stderr != "" {
		lines = append(lines, "  stderr: "+g.Stderr)
	}
	if g.Stdout != "" {
		lines = append(lines, "  stdout: "+g.Stdout)
	}
	return lines
}

// rated reports whether r counts in the pass rate: its state is pass or fail (a run read before
// states, with none, as before).
func rated(r reportRun) bool {
	return r.State == "" || r.State == verdict.StatePass || r.State == verdict.StateFail
}
