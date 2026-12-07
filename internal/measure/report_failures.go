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
	"sort"
	"strconv"
	"strings"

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
	SchemaVersion int               `json:"schema_version"` // OutputVersion
	Runs          int               `json:"runs"`
	Failing       int               `json:"failing_runs"`
	Failures      []failure         `json:"failures"`
	NotCounted    []notCountedRun   `json:"not_counted,omitempty"`
	Truncated     bool              `json:"truncated,omitempty"` // samples or rows were dropped to stay under 32 KiB
	Paths         map[string]string `json:"paths"`               // what each run's files hold
	// RunContext is what the samples share about their runs, once per run: run_context[sample.dir],
	// and its turns[sample.turn]. Only the runs and turns the samples name are in it (set at render,
	// so samples dropped for the cap take their context with them).
	RunContext map[string]*runContext `json:"run_context"`
	contexts   map[string]*runContext // every failing run's, built once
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
}

// failureSample is one run's evidence for a failed assertion; what's about the run (who ran it, its
// files, the turn's narration and reply) is in the report's run_context[Dir].turns[Turn].
type failureSample struct {
	Dir       string `json:"dir"`
	Turn      string `json:"turn,omitempty"` // the turn the evidence is in: the first matched event's, else the last
	Undecided bool   `json:"undecided,omitempty"`
	// Reason and Evidence are a judged assertion's.
	Reason   string   `json:"reason,omitempty"`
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

// RunFailures is report -failures over a store's run folders: text, or JSON with asJSON.
// keyPatterns are the suite's Product.KeyPatterns: what they match in the record's text is
// redacted too (a key the agent obtained that the run didn't learn).
func RunFailures(ctx context.Context, w io.Writer, st store.Store, dirs []string, asJSON bool, keyPatterns []string) error {
	if len(dirs) == 0 {
		return fmt.Errorf("give one or more run folders")
	}
	runs, _, err := loadRunsFrom(ctx, st, dirs, nil)
	if err != nil {
		return err
	}
	rep, err := buildFailures(ctx, st, runs, keyPatterns)
	if err != nil {
		return err
	}
	render := func(r failuresReport) []byte {
		r.RunContext = referencedContext(r)
		if asJSON {
			b, _ := json.MarshalIndent(r, "", "  ")
			return append(b, '\n')
		}
		var b bytes.Buffer
		printFailures(&b, r)
		return b.Bytes()
	}
	out := render(rep)
	for len(out) > failuresCap && dropOne(&rep) {
		rep.Truncated = true
		out = render(rep)
	}
	_, err = w.Write(out)
	return err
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
// counted, then the last failure; false when there's nothing left to drop.
func dropOne(r *failuresReport) bool {
	switch {
	case dropSample(r):
	case len(r.NotCounted) > 0:
		r.NotCounted = r.NotCounted[:len(r.NotCounted)-1]
	case len(r.Failures) > 0:
		r.Failures = r.Failures[:len(r.Failures)-1]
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

func buildFailures(ctx context.Context, st store.Store, runs []reportRun, keyPatterns []string) (failuresReport, error) {
	var pats []*regexp.Regexp
	for _, p := range keyPatterns {
		if re, err := regexp.Compile(p); err == nil {
			pats = append(pats, re)
		}
	}
	rep := failuresReport{SchemaVersion: OutputVersion, Runs: len(runs), Failures: []failure{}, Paths: maps.Clone(failurePaths),
		contexts: map[string]*runContext{}}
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
		if len(failed) == 0 {
			continue
		}
		if !r.Passed {
			rep.Failing++
		}
		var record *rec.Record
		if b, err := st.ReadFile(ctx, filepath.ToSlash(r.Dir), "record.json"); err == nil {
			var rc rec.Record
			if json.Unmarshal(b, &rc) == nil {
				record = &rc
				cl = newCleaner(pats, record)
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
			if len(f.Samples) < failureSamples {
				f.Samples = append(f.Samples, cl.sampleOf(r, a, record, turnFiles, ctx))
			}
		}
	}
	for _, k := range keys {
		if f := byKey[k]; f.Failed > 0 {
			rep.Failures = append(rep.Failures, *f)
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
	s := failureSample{Dir: r.Dir, Undecided: a.Undecided}
	if a.Source == verdict.SourceJudged {
		s.Reason = cl.clean(a.Reason)
		for _, e := range a.Evidence {
			s.Evidence = append(s.Evidence, cl.clean(e))
		}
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
		}
	case "command":
		if in(len(rc.Commands)) {
			c := rc.Commands[ev.Index]
			it.Turn = c.Turn
			it.Text = fmt.Sprintf("$ %s -> exit %d", clipLong(cl.clean(c.Line)), c.ExitCode)
			if c.Output != "" {
				it.Text += "\n" + cl.excerpt(c.Output)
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
			it.Text = "grading " + strconv.Quote(clipLong(cl.clean(ev.Of))) + ": " + cl.requestText(g.Requests[ev.Index])
		}
	case "file", "home_file":
		it.Index = -1
		it.Text = ev.Kind + " " + clipLong(cl.clean(ev.Path))
	}
	if it.Text == "" {
		it.Text = fmt.Sprintf("%s %d (see record.json)", ev.Kind, ev.Index)
	}
	return it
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
	red *redact.Redactor // the suite's KeyPatterns, the record's placeholders and substitutes kept
}

// newCleaner is the cleaner for a run's record (nil when it couldn't be read): the suite's
// KeyPatterns, its placeholders and issued substitutes left alone.
func newCleaner(pats []*regexp.Regexp, rc *rec.Record) cleaner {
	if len(pats) == 0 {
		return cleaner{}
	}
	var keep []string
	if rc != nil {
		for _, ph := range rc.Placeholders {
			keep = append(keep, ph)
		}
		keep = append(keep, rc.Issued...)
	}
	return cleaner{red: redact.New(nil, redact.Options{Patterns: pats, PatternTo: "[redacted key]", Keep: keep})}
}

// clean redacts what looks like a key, a Basic credential, a URI's password and a match of the
// suite's KeyPatterns. The record is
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

func printFailures(w io.Writer, r failuresReport) {
	fmt.Fprintf(w, "%d runs read, %d failed", r.Runs, r.Failing)
	if len(r.NotCounted) > 0 {
		fmt.Fprintf(w, ", %d not counted", len(r.NotCounted))
	}
	fmt.Fprintln(w)
	if len(r.Failures) == 0 {
		fmt.Fprintln(w, "no failing assertions")
	}
	ctxs := r.RunContext
	if ctxs == nil {
		ctxs = referencedContext(r)
	}
	seenRun, seenTurn := map[string]bool{}, map[string]bool{}
	for _, f := range r.Failures {
		fmt.Fprintln(w)
		fmt.Fprintln(w, failureHeader(f))
		if l := failureLabel(f); strings.TrimSuffix(l, ".") != strings.TrimSuffix(f.Description, ".") {
			fmt.Fprintln(w, "  asserts: "+f.Description) // the full description, when the header shortens it
		}
		for _, s := range f.Samples {
			printSample(w, s, ctxs[s.Dir], seenRun, seenTurn)
		}
		if n := f.Failed - len(f.Samples); n > 0 {
			fmt.Fprintf(w, "  (%d more failing runs not shown)\n", n)
		}
	}
	if len(r.NotCounted) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "not counted:")
		for _, n := range r.NotCounted {
			fmt.Fprintf(w, "  %s  %s: %s\n", n.Case, n.Dir, n.Why)
		}
	}
	if r.Truncated {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "truncated: samples or rows were dropped to keep this under 32 KiB; read record.json for the rest")
	}
}

// failureHeader is a failure's first line: case · group: name · requirement or check · how often.
// An unnamed assertion is named as the checklist names it (a never assertion as "no …").
func failureHeader(f failure) string {
	label := failureLabel(f)
	if len(f.Group) > 0 {
		label = strings.Join(f.Group, " / ") + ": " + label
	}
	what := "requirement"
	if f.Role == verdict.RoleAdvises {
		what = "check"
	}
	if f.Source == verdict.SourceJudged {
		what += ", AI-judged"
	}
	return fmt.Sprintf("%s · %s · %s · failed in %d of %d runs", f.Case, label, what, f.Failed, f.Applied)
}

// failureLabel is the assertion's name, or the checklist's derived one.
func failureLabel(f failure) string {
	if f.Name != "" {
		return f.Name
	}
	return shortName(assertionReport{Kind: f.Kind, Description: f.Description, Source: f.Source})
}

// printSample prints one sample: its run's header and files the first time the run appears, its
// turn's narration, reply and transcript the first time that turn of the run appears, and its own
// evidence.
func printSample(w io.Writer, s failureSample, c *runContext, seenRun, seenTurn map[string]bool) {
	head := "  run " + s.Dir
	if c != nil {
		head += " (" + c.Harness
		if c.Wording != "" {
			head += ", wording " + c.Wording
		}
		head += ")"
	}
	if seenRun[s.Dir] {
		fmt.Fprintln(w, head+": context above")
	} else {
		seenRun[s.Dir] = true
		fmt.Fprintln(w, head)
		if c != nil {
			fmt.Fprintln(w, "    files: "+c.Record+", "+c.Verdict)
		}
	}
	if s.Undecided {
		fmt.Fprintln(w, "    undecided: the judge gave no verdict")
	}
	if s.Reason != "" {
		fmt.Fprintln(w, "    judge's reason: "+s.Reason)
	}
	for _, e := range s.Evidence {
		fmt.Fprintln(w, "    judge's evidence: "+e)
	}
	if g := s.Grading; g != nil {
		for _, l := range gradingLines(g) {
			fmt.Fprintln(w, "    "+indent(l))
		}
	}
	for _, m := range s.Matched {
		fmt.Fprintln(w, "    matched "+itemLine(m))
	}
	if len(s.Instead) > 0 {
		fmt.Fprintln(w, "    nothing matched; the run's last failures:")
		for _, m := range s.Instead {
			fmt.Fprintln(w, "      "+itemLine(m))
		}
	}
	if c == nil || s.Turn == "" || seenTurn[s.Dir+"\x00"+s.Turn] {
		return
	}
	seenTurn[s.Dir+"\x00"+s.Turn] = true
	t := c.Turns[s.Turn]
	if t.Narration != "" {
		fmt.Fprintln(w, "    turn "+s.Turn+", narration: "+indent(t.Narration))
	}
	if t.Reply != "" {
		fmt.Fprintln(w, "    turn "+s.Turn+", reply: "+indent(t.Reply))
	}
	if t.File != "" {
		fmt.Fprintln(w, "    turn "+s.Turn+", transcript: "+t.File)
	}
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

func itemLine(m evidenceItem) string {
	s := m.Kind
	if m.Index >= 0 {
		s += fmt.Sprintf(" %d", m.Index)
	}
	if m.Turn != "" {
		s += " (turn " + m.Turn + ")"
	}
	return s + ": " + indent(m.Text)
}

func indent(s string) string { return strings.ReplaceAll(s, "\n", "\n        ") }
