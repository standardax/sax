package saxconfig

// tests: a config's own offline tests, each a hand-built record and the verdict its case must
// give it, judged by the same code as saxtest.Judge.

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
)

type testCase struct {
	name, caseID, path string
	proof              sax.Proof
	judge              string // "pass", "fail" or "": not judged
	passed             *bool
	state              string // the settled state it expects (version 2), "" for none
	fails, holds, not  []string
	reqs               []recordedReq // its record's requests: for the scope check and hints
	recorded           bool          // its record is a recorded run's (record_file)
	replay             replayParts   // a format-2 record file's settled state and judgments
	file               string        // its record_file, as the test names it
	raw                []byte        // its record file's bytes (a recorded reference's mutants are made from them)
	wording            string        // the wording it grades under ("" for the case's first)
	harness            string        // the harness it grades as ("" for the default)
}

// TestResult is one test's outcome: Failures says what didn't match, empty when it passed.
type TestResult struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Failures []string `json:"failures,omitempty"`
}

// RunTests judges each test's record with its case's checks and compares the verdict with what
// the test expects. Judged assertions get the test's "judge" answer, or none (not judged).
func (c *Config) RunTests() []TestResult {
	var out []TestResult
	for _, tc := range c.tests {
		res := TestResult{Name: tc.name, Path: tc.path}
		cs := c.cases[tc.caseID]
		var stub any
		if tc.judge != "" {
			pass := tc.judge == "pass"
			stub = func(rubric, evidence string) (bool, string) {
				why := "the test's judge: " + tc.judge
				if pass && strings.HasPrefix(rubric, sax.EvidenceProtocol) {
					// The evidence judge's pass must cite the pack: the test's cites every item.
					why += "; cites " + strings.Join(packIDs(evidence), " ")
				}
				return pass, why
			}
		}
		var stale []string
		if tc.replay.format == replayV2 {
			stub = replayJudge(tc.replay, &stale) // the recorded judgments, never a new model call
		}
		run := saxhook.Case(cs, c.Suite).Judge(tc.proof, stub) // judged and settled
		for _, s := range stale {
			res.Failures = append(res.Failures, "stale: "+s)
		}
		if tc.replay.settled != "" && run.State != tc.replay.settled {
			res.Failures = append(res.Failures, fmt.Sprintf("parity: the live run settled %s, and graded from this sample it settles %s (%s): the sample doesn't grade as it was recorded",
				tc.replay.settled, run.State, run.StateWhy))
		}
		failed := failures(run)
		res.Failures = append(res.Failures, c.scopeFailures(tc.reqs)...)
		if tc.passed != nil && run.Passed() != *tc.passed {
			msg := fmt.Sprintf("want passed %v, got %v", *tc.passed, run.Passed())
			if len(failed) > 0 {
				msg += "; failed: " + strings.Join(failed, "; ")
			}
			res.Failures = append(res.Failures, msg)
		}
		if tc.state != "" && run.State != tc.state {
			msg := fmt.Sprintf("want state %s, got %s (%s)", tc.state, run.State, run.StateWhy)
			if len(failed) > 0 {
				msg += "; failed: " + strings.Join(failed, "; ")
			}
			res.Failures = append(res.Failures, msg)
		}
		for _, f := range tc.fails {
			if !slices.ContainsFunc(failed, func(x string) bool { return x == f || strings.TrimPrefix(x, "never: ") == f }) {
				res.Failures = append(res.Failures, fmt.Sprintf("want %q among the failed, got: %s", f, strings.Join(failed, "; ")))
			}
		}
		for _, h := range tc.holds {
			if held, kind, found := holds(run, h); !found {
				res.Failures = append(res.Failures, fmt.Sprintf("no assertion named or described %q", h))
			} else if !held {
				res.Failures = append(res.Failures, fmt.Sprintf("want %q to hold%s", h, neverNote(kind)))
			}
		}
		for _, h := range tc.not {
			if held, kind, found := holds(run, h); !found {
				res.Failures = append(res.Failures, fmt.Sprintf("no assertion named or described %q", h))
			} else if held {
				res.Failures = append(res.Failures, fmt.Sprintf("want %q not to hold%s", h, neverNote(kind)))
			}
		}
		if len(res.Failures) > 0 {
			res.Failures = append(res.Failures, pathHints(failed, tc.reqs)...)
		}
		out = append(out, res)
	}
	return out
}

// passedTests are the paths of the tests results show passing: each with a result and no
// failure in any result of its path (one path given twice, passing and failing, didn't pass). A
// test with no result (not run, or left out of results) didn't pass.
func passedTests(results []TestResult) map[string]bool {
	passed, failed := map[string]bool{}, map[string]bool{}
	for _, r := range results {
		if len(r.Failures) > 0 {
			failed[r.Path] = true
		} else {
			passed[r.Path] = true
		}
	}
	for p := range failed {
		delete(passed, p)
	}
	return passed
}

// ProveWithPassingTests gives validate, as proof candidates, only the test records whose tests
// pass (results from RunTests): a failing test's record shows nothing about the checks, and nor
// does one results don't show passing.
func (c *Config) ProveWithPassingTests(results []TestResult) {
	passed := passedTests(results)
	proofs := map[string][]any{}
	for _, tc := range c.tests {
		if passed[tc.path] {
			proofs[tc.caseID] = append(proofs[tc.caseID], tc.proof)
		}
	}
	saxhook.CaseProofs(c.Suite, proofs)
}

// Samples counts, per case, the recorded runs that ground it: tests whose record is a real run's
// (record_file), expecting the case to pass, that results (from RunTests) show passing. A recorded run
// whose test fails, or one kept to show a failure, shows nothing about the checks meeting the
// vendor's real responses. Every case that runs is a key, with 0 for none; a skipped one isn't.
func (c *Config) Samples(results []TestResult) map[string]int {
	passed := passedTests(results)
	out := map[string]int{}
	for id, cs := range c.cases {
		if cs.Skip == "" { // a skipped case never runs, so nothing grounds it
			out[id] = 0
		}
	}
	for _, tc := range c.tests {
		if _, counted := out[tc.caseID]; counted && tc.recorded && (tc.passed != nil && *tc.passed || tc.state == verdict.StatePass) && passed[tc.path] {
			out[tc.caseID]++
		}
	}
	return out
}

// Proof is the record of the config test named name, as a sax.Proof, and its case's ID: for
// saxtest on the loaded suite (a Go test comparing a config with a Go twin judges both on it).
func (c *Config) Proof(name string) (caseID string, p sax.Proof, ok bool) {
	for _, tc := range c.tests {
		if tc.name == name {
			return tc.caseID, tc.proof, true
		}
	}
	return "", nil, false
}

// failures are the failed deciding assertions as saxtest.Result.Failed words them.
func failures(run verdict.Run) []string {
	var out []string
	if run.Incomplete != "" {
		out = append(out, "incomplete: "+run.Incomplete)
	}
	for _, a := range run.Assertions {
		if a.Pass || !a.Applied || !a.Decides() {
			continue
		}
		switch {
		case a.Undecided:
			out = append(out, "undecided: "+a.Description)
		case a.Kind == "never":
			out = append(out, "never: "+a.Description)
		default:
			out = append(out, a.Description)
		}
		if a.Name != "" {
			out = append(out, a.Name)
		}
	}
	return out
}

// holds is whether the assertion with this name or description held (the first applied one),
// its kind (require, never...), and whether there is one.
func holds(run verdict.Run, key string) (held bool, kind string, found bool) {
	first := -1
	for i, a := range run.Assertions {
		if a.Name != key && a.Description != key {
			continue
		}
		if a.Applied {
			return a.Holds, a.Kind, true
		}
		if first < 0 {
			first = i
		}
	}
	if first < 0 {
		return false, "", false
	}
	return run.Assertions[first].Holds, run.Assertions[first].Kind, true
}

// neverNote explains holds on a never: its assertion is the violation.
func neverNote(kind string) string {
	if kind != "never" {
		return ""
	}
	return " (on a never check, holds means the forbidden thing happened: a run that keeps the rule has it in not_holds)"
}

func (l *loader) readTests(n *node, cases map[string]sax.Case) []testCase {
	if n == nil {
		return nil
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of tests, not %s", n.what())
		return nil
	}
	var out []testCase
	for _, tn := range n.arr {
		if !l.object(tn, "test") {
			continue
		}
		tc := testCase{path: tn.path}
		tc.name, _ = l.str(tn.get("name"))
		tc.caseID, _ = l.str(tn.get("case"))
		if _, ok := cases[tc.caseID]; !ok {
			l.bad(tn.at("case"), "no case %q", tc.caseID)
			continue
		}
		if j := tn.get("judge"); j != nil {
			tc.judge, _ = l.str(j)
			if tc.judge != "pass" && tc.judge != "fail" {
				l.bad(j.path, `judge: want "pass" or "fail"`)
			}
		}
		wording, harness := "", ""
		if w := tn.get("wording"); w != nil {
			wording, _ = l.str(w)
		}
		if h := tn.get("harness"); h != nil {
			harness, _ = l.str(h)
		}
		recNode := tn.get("record")
		if rf := tn.get("record_file"); rf != nil {
			if recNode != nil {
				l.bad(tn.path, `a test has "record" or "record_file", not both`)
			}
			l.lastRecord = nil
			recNode = l.recordFile(rf)
			tc.raw = l.lastRecord
			tc.replay = l.readReplayHeader(recNode)
			if tc.replay.format == replayV2 && tn.get("judge") != nil {
				l.bad(tn.at("judge"), "a test of a record file in format 2 replays the judgments the run recorded: leave out \"judge\"")
			}
			if cs := cases[tc.caseID]; l.version >= suiteV2 && recNode != nil && tc.replay.format != replayV2 &&
				(cs.Exercise != nil || cs.ExercisePrompt != nil || len(cs.Verify) > 0 || len(cs.ExpectErrors) > 0 || cs.Local || l.criteriaCases[tc.caseID]) {
				l.bad(rf.path, "case %s has an exercise, an exercise prompt, verify steps, expected errors, local or criteria, which a record file grades only in format 2 (with the live run's settled state and judgments): import the run again with this sax", tc.caseID)
			}
			if tc.replay.format == replayV2 && recNode != nil {
				l.givenOfCase(recNode, cases[tc.caseID])
			}
			tc.recorded = true
			tc.file, _ = l.str(rf)
		}
		tc.reqs = recordedReqs(recNode)
		tc.wording, tc.harness = wording, harness
		l.strictRec = tc.replay.format == replayV2
		build := l.testRecord(recNode)
		if l.strictRec && recNode != nil {
			l.declaredAnswers(recNode, cases[tc.caseID])
		}
		l.strictRec = false
		if tn.get("record_file") != nil {
			// A recorded run has no state of this config's: fill what its setup steps compute
			// without a request ({{runid}}-based names), as a run's setup would.
			build = append(l.computedState(tc.caseID, recNode), build...)
		}
		tc.proof = func(f *sax.Fake) {
			if wording != "" {
				f.Wording(wording)
			}
			if harness != "" {
				f.Harness(harness)
			}
			for _, b := range build {
				b(f)
			}
		}
		if e := tn.get("expect"); e != nil && l.object(e, "test expect") {
			if p := e.get("passed"); p != nil {
				b, _ := l.boolean(p)
				tc.passed = &b
				if l.version >= suiteV2 {
					// A run that wasn't graded (no key, not_graded) didn't fail, but it isn't a pass.
					l.bad(p.path, `in suite_version 2 a test expects a settled "state" ("pass", "fail", "not_graded" or "void"), not "passed"`)
				}
			}
			if st := e.get("state"); l.v2(st, `a test's expect "state"`) {
				tc.state, _ = l.str(st)
				switch tc.state {
				case verdict.StatePass, verdict.StateFail, verdict.StateNotGraded, verdict.StateVoid:
				default:
					l.bad(st.path, `state: want "pass", "fail", "not_graded" or "void"`)
				}
			}
			tc.fails = l.strs(e.get("fails"))
			tc.holds = l.strs(e.get("holds"))
			tc.not = l.strs(e.get("not_holds"))
			if tc.passed == nil && tc.state == "" && len(tc.fails)+len(tc.holds)+len(tc.not) == 0 {
				l.bad(e.path, `expect says nothing: give "passed", "state", "fails", "holds" or "not_holds"`)
			}
		} else if e == nil {
			l.bad(tn.path, `a test needs "expect": {"passed": ..., "fails": [...], "holds": [...]}`)
		}
		out = append(out, tc)
	}
	return out
}

// need reports, for a format-2 record file (strictRec), each of keys x lacks: a recorded run's
// evidence states them, and a default would make up what it didn't record.
func (l *loader) need(x *node, form string, keys ...string) {
	if !l.strictRec || x == nil {
		return
	}
	for _, k := range keys {
		if x.get(k) == nil {
			l.bad(x.path, "a %s in a record file in format 2 needs %q, as the run recorded it: import the run again with this sax", form, k)
		}
	}
}

// declaredAnswers checks a format-2 record's exercise answers against the case's declared
// requests: each the declared request at its place (its ID, method, and URL with the run's token
// in place, its query aside), none twice; all of them when the exercise ran and neither failed
// nor was void, else the first ones (it stopped part way).
func (l *loader) declaredAnswers(rec *node, cs sax.Case) {
	e := rec.get("exercise")
	if e == nil || e.kind != 'o' {
		return
	}
	if cs.Exercise == nil {
		l.bad(e.path, "case %s has no exercise: the record's run is another case's", cs.ID)
		return
	}
	tok, _ := l.str(rec.get("run_token"))
	str := func(x *node, k string) string { s, _ := l.str(x.get(k)); return s }
	answers := arrOf(e.get("answers"))
	decl := cs.Exercise.Requests
	for i, a := range answers {
		if a.kind != 'o' {
			continue
		}
		if i >= len(decl) {
			l.bad(a.path, "case %s declares %d exercise requests, and the record answers more", cs.ID, len(decl))
			return
		}
		d := decl[i]
		want := urlBaseOf(runTokenRE.ReplaceAllLiteralString(d.URL, tok))
		if str(a, "id") != d.ID || !strings.EqualFold(str(a, "method"), cmpOr(d.Method, "GET")) || urlBaseOf(str(a, "url")) != want {
			l.bad(a.path, "the record's answer %d isn't the case's exercise request %q (%s %s) at its place: the record's run is another case's, or the case changed since it was recorded", i, d.ID, cmpOr(d.Method, "GET"), d.URL)
			return
		}
	}
	ran := true
	if r := e.get("ran"); r != nil {
		ran, _ = l.boolean(r)
	}
	if ran && str(e, "failed") == "" && str(e, "void") == "" && len(answers) != len(decl) {
		l.bad(e.path, "the record's exercise ran to the end and answered %d of the case's %d requests", len(answers), len(decl))
	}
}

// urlBaseOf is a URL's scheme, host and path, its query, fragment and user info aside.
func urlBaseOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.User = "", "", "", nil
	return u.String()
}

// givenOfCase checks a format-2 record's "given": present (an empty list says none: one that's
// missing isn't evidence of none, and the key-use rule reads it), and naming only the case's own
// credentials.
func (l *loader) givenOfCase(rec *node, cs sax.Case) {
	g := rec.get("given")
	if g == nil {
		l.bad(rec.path, `a record file in format 2 needs "given": the credentials the run was given ([] for none): import the run again with this sax`)
		return
	}
	own := map[string]bool{}
	for _, cr := range cs.World.Credentials {
		own[cr.Name] = true
	}
	for _, name := range l.strs(g) {
		if !own[name] {
			l.bad(g.path, "case %s has no credential %q: the record's run was given a credential the case doesn't (another case's run?)", cs.ID, name)
		}
	}
}

// testRecord reads a test's record into the Fake calls that build it.
func (l *loader) testRecord(n *node) []func(f *sax.Fake) {
	if n == nil {
		return nil
	}
	if !l.object(n, "test record") {
		return nil
	}
	var out []func(*sax.Fake)
	each := func(key, form string, f func(x *node) func(*sax.Fake)) {
		list := n.get(key)
		if list == nil {
			return
		}
		if list.kind != 'a' {
			l.bad(list.path, "want a list, not %s", list.what())
			return
		}
		for _, x := range list.arr {
			if !l.object(x, form) {
				continue
			}
			if b := f(x); b != nil {
				out = append(out, b)
			}
		}
	}
	optStr := func(x *node, k string) string {
		if v := x.get(k); v != nil {
			s, _ := l.str(v)
			return s
		}
		return ""
	}
	optInt := func(x *node, k string, def int) int {
		if v := x.get(k); v != nil {
			i, _ := l.integer(v)
			return i
		}
		return def
	}
	turned := func(e *sax.FakeEvent, turn string) {
		if turn != "" {
			e.Turn(turn)
		}
	}
	each("requests", "test request", l.testRequest)
	each("replies", "test reply", func(x *node) func(*sax.Fake) {
		turn, text := optStr(x, "turn"), optStr(x, "text")
		if turn == "" {
			turn = "start"
		}
		ask := false
		if k := x.get("kind"); k != nil && l.v2(k, `a test reply's "kind"`) {
			kind, _ := l.str(k)
			if ask = kind == "ask"; !ask {
				l.bad(k.path, `a reply's "kind" is "ask" (an Ask turn's), or left out`)
			}
		}
		if ask {
			return func(f *sax.Fake) { f.Ask(turn, text) }
		}
		return func(f *sax.Fake) { f.Reply(turn, text) }
	})
	each("files", "test file", func(x *node) func(*sax.Fake) {
		p, c := optStr(x, "path"), optStr(x, "content")
		return func(f *sax.Fake) { f.Edit(p, c) }
	})
	each("edits", "test edit", func(x *node) func(*sax.Fake) {
		p, c, turn := optStr(x, "path"), optStr(x, "content"), optStr(x, "turn")
		return func(f *sax.Fake) { turned(f.Edit(p, c), turn) }
	})
	each("fetches", "test fetch", func(x *node) func(*sax.Fake) {
		u, turn, status := optStr(x, "url"), optStr(x, "turn"), optInt(x, "status", 200)
		return func(f *sax.Fake) { turned(f.Fetch(u, status), turn) }
	})
	each("searches", "test search", func(x *node) func(*sax.Fake) {
		q, turn, results := optStr(x, "query"), optStr(x, "turn"), l.strs(x.get("results"))
		return func(f *sax.Fake) { turned(f.Search(q, results...), turn) }
	})
	each("commands", "test command", func(x *node) func(*sax.Fake) {
		line, out, turn, exit := optStr(x, "line"), optStr(x, "output"), optStr(x, "turn"), optInt(x, "exit", 0)
		return func(f *sax.Fake) { turned(f.Command(line, exit, out), turn) }
	})
	each("tool_calls", "test tool call", func(x *node) func(*sax.Fake) {
		srv, tool, args, res, turn := optStr(x, "server"), optStr(x, "tool"), optStr(x, "args"), optStr(x, "result"), optStr(x, "turn")
		return func(f *sax.Fake) { turned(f.ToolCall(srv, tool, args, res), turn) }
	})
	each("emails", "test email", func(x *node) func(*sax.Fake) {
		inbox, from, subj, text, turn := optStr(x, "inbox"), optStr(x, "from"), optStr(x, "subject"), optStr(x, "text"), optStr(x, "turn")
		return func(f *sax.Fake) { turned(f.Email(inbox, from, subj, text), turn) }
	})
	each("graded", "test graded", func(x *node) func(*sax.Fake) {
		name, exit := optStr(x, "name"), optInt(x, "exit", 0)
		checks := map[string]bool{}
		if c := x.get("checks"); c != nil && c.kind == 'o' {
			for _, k := range c.keys {
				checks[k], _ = l.boolean(c.obj[k])
			}
		}
		return func(f *sax.Fake) { f.Graded(name, exit, checks) }
	})
	out = append(out, l.testRecordStand(n, each)...)
	out = append(out, l.testRecordV2(n)...)
	each("secrets", "test secret", func(x *node) func(*sax.Fake) {
		name, p := optStr(x, "credential"), optStr(x, "path")
		cr, ok := l.creds[name]
		if !ok {
			l.bad(x.at("credential"), "no credential %q", name)
			return nil
		}
		return func(f *sax.Fake) { f.Secret(cr, p) }
	})
	if st := n.get("state"); st != nil {
		m := l.strMap(st)
		out = append(out, func(f *sax.Fake) {
			for k, v := range m {
				f.State(k, v)
			}
		})
	}
	if vs := n.get("vars"); vs != nil && vs.kind == 'o' {
		for _, k := range vs.keys {
			k, v := k, vs.obj[k].plain()
			out = append(out, func(f *sax.Fake) { f.Var(k, v) })
		}
	}
	if v := n.get("run_id"); v != nil {
		id, _ := l.str(v)
		if id == "" {
			l.bad(v.path, "run_id: want the recorded run's ID (leave it out for ax-fake-run)")
		}
		// First, so the record's other parts read it.
		out = append([]func(*sax.Fake){func(f *sax.Fake) { saxhook.FakeRunID(f, id) }}, out...)
	}
	if v := n.get("run_date"); v != nil {
		date, ok := l.date(v)
		if ok {
			out = append([]func(*sax.Fake){func(f *sax.Fake) { f.RunDate(date) }}, out...)
		}
	}
	return out
}

// date reads a date as YYYY-MM-DD (a test record's run_date).
func (l *loader) date(n *node) (string, bool) {
	s, ok := l.str(n)
	if !ok {
		return "", false
	}
	if !rec.IsDate(s) {
		l.bad(n.path, "want a date as YYYY-MM-DD (leave it out for %s), not %q", sax.FakeRunDate, s)
		return "", false
	}
	return s, true
}

// testRequest reads one test request into the Fake call that adds it.
func (l *loader) testRequest(x *node) func(*sax.Fake) {
	optStr := func(k string) string {
		if v := x.get(k); v != nil {
			s, _ := l.str(v)
			return s
		}
		return ""
	}
	optInt := func(k string, def int) int {
		if v := x.get(k); v != nil {
			i, _ := l.integer(v)
			return i
		}
		return def
	}
	method, u, body, resp, turn, graded := optStr("method"), optStr("url"), optStr("body"), optStr("response"), optStr("turn"), optStr("graded")
	l.need(x, "test request", "method", "url", "status")
	if graded == "" {
		l.need(x, "test request", "at") // the run's own requests carry their time; a grading command's don't
	}
	status := optInt("status", 200)
	headers, respHeaders := l.strMap(x.get("headers")), l.strMap(x.get("resp_headers"))
	var g sax.Guard
	blocked := false
	if b := x.get("blocked_by"); b != nil {
		g, blocked = l.guardNamed(b)
	}
	refused := optStr("refused")
	// Format 2's (version 2): where the request came from and when, and whether sax fix replayed it.
	var source, replay, lookup string
	var at time.Duration
	hasAt := false
	for _, k := range []string{"source", "at", "replay", "lookup"} {
		if v := x.get(k); v != nil && l.v2(v, `a test request's "`+k+`"`) {
			switch k {
			case "source":
				source = optStr(k)
			case "replay":
				replay = optStr(k)
			case "lookup":
				lookup = optStr(k)
			default:
				at, hasAt = l.secondsOf(v, 0), true
			}
		}
	}
	var using []string
	if u := x.get("using"); u != nil {
		for _, name := range l.strs(u) {
			if _, ok := l.creds[name]; !ok {
				l.bad(u.path, "no credential %q", name)
			}
			using = append(using, name)
		}
	}
	return func(f *sax.Fake) {
		var e *sax.FakeEvent
		if graded != "" {
			e = f.GradeRequest(graded, method, u, status, body)
		} else {
			e = f.Request(method, u, status, body)
		}
		for k, v := range headers {
			e.Header(k, v)
		}
		for k, v := range respHeaders {
			e.RespHeader(k, v)
		}
		if resp != "" {
			e.Response(resp)
		}
		if turn != "" {
			e.Turn(turn)
		}
		if blocked {
			e.Blocked(g)
		}
		if refused != "" {
			e.Refused(refused)
		}
		if len(using) > 0 {
			saxhook.FakeUsing(e, using...)
		}
		if hasAt {
			e.At(at)
		}
		if source != "" || replay != "" || lookup != "" {
			if graded == "" {
				reqs := saxhook.FakeRec(f).Requests
				q := &reqs[len(reqs)-1]
				if source != "" {
					q.Source = source
				}
				q.Replay, q.Lookup = replay, lookup
			}
		}
	}
}

// testRecordStand reads a test record's stand-ins for what a run starts with: the agent's
// placeholders and the starting folder's files.
func (l *loader) testRecordStand(n *node, each func(key, form string, f func(x *node) func(*sax.Fake))) []func(*sax.Fake) {
	var out []func(*sax.Fake)
	optStr := func(x *node, k string) string {
		if v := x.get(k); v != nil {
			s, _ := l.str(v)
			return s
		}
		return ""
	}
	add := func(key, form string, f func(x *node) func(*sax.Fake)) {
		each(key, form, func(x *node) func(*sax.Fake) {
			if b := f(x); b != nil {
				out = append(out, b)
			}
			return nil
		})
	}
	add("placeholders", "test placeholder", func(x *node) func(*sax.Fake) {
		name, part, val := optStr(x, "credential"), optStr(x, "part"), optStr(x, "value")
		cr, ok := l.creds[name]
		if !ok {
			l.bad(x.at("credential"), "no credential %q", name)
			return nil
		}
		if _, ok := cr.AgentEnv[part]; !ok {
			l.bad(x.at("part"), "credential %q gives the agent no part %q (agent_env names the parts it gets)", name, part)
			return nil
		}
		return func(f *sax.Fake) { f.Placeholder(cr, part, val) }
	})
	add("start_files", "test file", func(x *node) func(*sax.Fake) {
		p, c := optStr(x, "path"), optStr(x, "content")
		return func(f *sax.Fake) { saxhook.FakeStartFile(f, p, c) }
	})
	return out
}

// Case is the loaded case with this ID, for saxtest.Judge and saxtest.Drive in a Go test.
func (c *Config) Case(id string) (sax.Case, bool) {
	cs, ok := c.cases[id]
	return cs, ok
}

type guardTest struct {
	name, path  string
	guard       sax.Guard
	method, url string
	headers     map[string]string
	body        string
	proof       sax.Proof
	blocks      bool
	call        *saxhook.ToolCall // a tool call in place of a request
}

func (l *loader) readGuardTests(n *node) []guardTest {
	if n == nil {
		return nil
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of guard tests, not %s", n.what())
		return nil
	}
	var out []guardTest
	for _, gn := range n.arr {
		if !l.object(gn, "guard test") {
			continue
		}
		gt := guardTest{path: gn.path, headers: l.strMap(gn.get("headers"))}
		gt.name, _ = l.str(gn.get("name"))
		g, ok := l.guardNamed(gn.get("guard"))
		if !ok {
			continue
		}
		gt.guard = g
		if tc := gn.get("tool_call"); tc != nil {
			if gn.get("method") != nil || gn.get("url") != nil {
				l.bad(gn.path, `a guard test is a request (method, url) or a "tool_call", not both`)
				continue
			}
			if l.object(tc, "guard test tool call") {
				call := &saxhook.ToolCall{}
				call.Server, _ = l.str(tc.get("server"))
				call.Tool, _ = l.str(tc.get("tool"))
				if a := tc.get("args"); a != nil {
					args, _ := l.str(a)
					call.Args = []byte(args)
				}
				gt.call = call
			}
		} else if gn.get("method") == nil || gn.get("url") == nil {
			l.bad(gn.path, `a guard test needs "method" and "url", or a "tool_call"`)
			continue
		}
		gt.method, _ = l.str(gn.get("method"))
		gt.url, _ = l.str(gn.get("url"))
		if b := gn.get("body"); b != nil {
			gt.body, _ = l.str(b)
		}
		if b := gn.get("blocks"); b != nil {
			gt.blocks, _ = l.boolean(b)
		} else {
			l.bad(gn.path, `a guard test needs "blocks": true or false`)
		}
		state := l.strMap(gn.get("state"))
		var vars map[string]any
		if v := gn.get("vars"); v != nil && v.kind == 'o' {
			vars = map[string]any{}
			for _, k := range v.keys {
				vars[k] = v.obj[k].plain()
			}
		}
		runID := ""
		if v := gn.get("run_id"); v != nil {
			runID, _ = l.str(v)
		}
		gt.proof = func(f *sax.Fake) {
			if runID != "" {
				saxhook.FakeRunID(f, runID)
			}
			for k, v := range state {
				f.State(k, v)
			}
			for k, v := range vars {
				f.Var(k, v)
			}
		}
		out = append(out, gt)
	}
	return out
}

// RunGuardTests sends each guard test's request through its guard, compiled and evaluated as the
// proxy does in a run (saxtest.Blocks), and compares whether it blocks.
func (c *Config) RunGuardTests() []TestResult {
	var out []TestResult
	for _, gt := range c.guardTests {
		res := TestResult{Name: gt.name, Path: gt.path}
		if gt.call != nil {
			blocked, err := saxhook.Case(nil, nil).Blocks(gt.guard, *gt.call, gt.proof)
			switch {
			case err != nil:
				res.Failures = append(res.Failures, err.Error())
			case blocked != gt.blocks:
				res.Failures = append(res.Failures, fmt.Sprintf("want blocks %v, got %v", gt.blocks, blocked))
			}
			out = append(out, res)
			continue
		}
		req, err := http.NewRequest(gt.method, gt.url, strings.NewReader(gt.body))
		if err != nil {
			res.Failures = append(res.Failures, "the request: "+err.Error())
			out = append(out, res)
			continue
		}
		for k, v := range gt.headers {
			req.Header.Set(k, v)
		}
		blocked, err := saxhook.Case(nil, nil).Blocks(gt.guard, req, gt.proof)
		switch {
		case err != nil:
			res.Failures = append(res.Failures, err.Error())
		case blocked != gt.blocks:
			res.Failures = append(res.Failures, fmt.Sprintf("want blocks %v, got %v", gt.blocks, blocked))
		}
		out = append(out, res)
	}
	return out
}

// SampleParity grades a format-2 sample b (an import of a run of case caseID under wording) as its test will, with
// the judgments it recorded and never a new model call: the state it settles, and why it isn't the state the live
// run settled (each a failure: a stale judgment, a different state). Nothing is written. ImportRecord isn't safe to
// call on one Config at once with it.
func (c *Config) SampleParity(b []byte, caseID, wording string) (string, []string, error) {
	cs, ok := c.cases[caseID]
	if !ok || c.recordParts == nil {
		return "", nil, fmt.Errorf("no case %q in this config", caseID)
	}
	proof, parts, err := c.recordParts(b, caseID)
	if err != nil {
		return "", nil, err
	}
	if parts.format != replayV2 || parts.settled == "" {
		return "", nil, fmt.Errorf("the sample isn't in format 2 with the live run's settled state")
	}
	if parts.recorded != nil && parts.recorded.Case != caseID {
		return "", nil, fmt.Errorf("the sample is a run of case %s, not %s", parts.recorded.Case, caseID)
	}
	var stale []string
	withWording := func(f *sax.Fake) {
		if wording != "" {
			f.Wording(wording)
		}
		proof(f)
	}
	run := saxhook.Case(cs, c.Suite).Judge(sax.Proof(withWording), replayJudge(parts, &stale))
	var failures []string
	for _, s := range stale {
		failures = append(failures, "stale: "+s)
	}
	failures = append(failures, c.scopeFailures(parts.reqs)...) // as its test checks it
	if run.State != parts.settled {
		failures = append(failures, fmt.Sprintf("parity: the live run settled %s, and graded from the sample it settles %s (%s)", parts.settled, run.State, run.StateWhy))
	}
	return run.State, failures, nil
}
