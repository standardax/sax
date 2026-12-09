package sax

import (
	"cmp"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
)

// outcome is an assertion's evaluation: whether it holds and the events it matched.
type outcome struct {
	ok      bool
	matched []verdict.Event

	// A judged assertion's grading: undecided when there's no verdict (notJudged: no judge).
	undecided, notJudged bool
	j                    *llm.Judgment

	// panicked is what the evaluation panicked with: the assertion fails, whatever its kind.
	panicked string
	// failed is why sax saw the run fail (rec.Failure.Why): the assertion fails and decides.
	failed string
}

func (a Assertion) evalOn(r *Record) outcome {
	if a.eval == nil {
		return outcome{}
	}
	return a.eval(r)
}

// ---- composition ----

func notA(a Assertion) Assertion {
	desc := "not: " + a.desc
	return Assertion{
		desc:    desc,
		custom:  a.custom,
		invalid: a.invalid,
		judged:  a.judged,
		eval: func(r *Record) outcome {
			// The inner assertion's failing answer is the opposite of this one's: a judge
			// escalating on a failing answer (EscalateOnFail) must see that.
			if r != nil {
				st := r.stakes
				r.stakes.FailsWhen = !st.FailsWhen
				defer func() { r.stakes = st }()
			}
			o := a.evalOn(r)
			return outcome{ok: !o.ok && !o.undecided, matched: o.matched, undecided: o.undecided, notJudged: o.notJudged, j: o.j}
		},
		synth: a.lose,
		lose:  a.synth,
	}
}

func descs(as []Assertion) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = a.desc
	}
	return out
}

func anyJudgedA(as []Assertion) bool {
	for _, a := range as {
		if a.judged {
			return true
		}
	}
	return false
}

// undecidedOf carries a part's undecided grading into a composite that has no verdict.
func undecidedOf(out *outcome, o outcome) {
	if o.undecided {
		out.undecided = true
		out.notJudged = out.notJudged || o.notJudged
	}
	if o.j != nil && out.j == nil {
		out.j = o.j
	}
}

func anyInvalidA(as []Assertion) string {
	for _, a := range as {
		if a.invalid != "" {
			return a.invalid
		}
	}
	return ""
}

func anyCustomA(as []Assertion) bool {
	for _, a := range as {
		if a.custom {
			return true
		}
	}
	return false
}

func eitherA(as []Assertion) Assertion {
	return Assertion{
		desc:    "either " + strings.Join(descs(as), "; or "),
		custom:  anyCustomA(as),
		invalid: anyInvalidA(as),
		judged:  anyJudgedA(as),
		eval: func(r *Record) outcome {
			// Unjudged branches first: once one holds, judged ones aren't graded (or paid for).
			var out outcome
			for _, judged := range []bool{false, true} {
				for _, a := range as {
					if a.judged != judged || (judged && out.ok) {
						continue
					}
					o := a.evalOn(r)
					if o.ok {
						out.ok = true
						out.matched = append(out.matched, o.matched...)
					}
					undecidedOf(&out, o)
				}
			}
			if out.ok {
				out.undecided, out.notJudged = false, false
			}
			return out
		},
		synth: func(s *synth) bool {
			return s.tryEach(as, func(a Assertion) func(*synth) bool { return a.synth })
		},
		lose: func(s *synth) bool {
			for _, a := range as {
				if a.lose == nil || !a.lose(s) {
					return false
				}
			}
			return true
		},
	}
}

func bothA(as []Assertion) Assertion {
	return Assertion{
		desc:    "both " + strings.Join(descs(as), "; and "),
		custom:  anyCustomA(as),
		invalid: anyInvalidA(as),
		judged:  anyJudgedA(as),
		eval: func(r *Record) outcome {
			out := outcome{ok: len(as) > 0}
			var pending outcome
			for _, a := range as {
				o := a.evalOn(r)
				if o.undecided {
					undecidedOf(&pending, o)
					continue
				}
				if !o.ok {
					return outcome{j: o.j}
				}
				out.matched = append(out.matched, o.matched...)
				if out.j == nil {
					out.j = o.j
				}
			}
			if pending.undecided {
				return outcome{undecided: true, notJudged: pending.notJudged, j: pending.j}
			}
			return out
		},
		synth: func(s *synth) bool {
			for _, a := range as {
				if a.synth == nil || !a.synth(s) {
					return false
				}
			}
			return len(as) > 0
		},
		lose: func(s *synth) bool {
			return s.tryEach(as, func(a Assertion) func(*synth) bool { return a.lose })
		},
	}
}

func thatA(label string, got any, m Matcher) Assertion {
	o := operandOf(got)
	return Assertion{
		desc:    label + " is " + describeM(m),
		custom:  isCustomM(m),
		invalid: cmp.Or(invalidOf(m), o.org().invalid()),
		eval: func(r *Record) outcome {
			if m == nil {
				return outcome{}
			}
			v, ok := o.bind(r).value()
			if !ok {
				return outcome{ok: bindM(m, r).Match(absentV)}
			}
			return outcome{ok: bindM(m, r).Match(v)}
		},
		synth: func(s *synth) bool {
			org := o.org()
			if org == nil {
				return false
			}
			ex, ok := exampleOf(s, m)
			if !ok || isAbsent(ex) {
				return false
			}
			return s.require(org, ex)
		},
		lose: func(s *synth) bool {
			org := o.org()
			if org == nil {
				return false
			}
			for _, c := range []any{s.token(), 0.0, false, ""} {
				if m == nil || !m.Match(c) {
					return s.require(org, c)
				}
			}
			return false
		},
	}
}

func customA(label string, f func(r *Record) bool) Assertion {
	return Assertion{
		desc:   label + " (custom: review the code)",
		custom: true,
		eval: func(r *Record) outcome {
			if f == nil || r == nil {
				return outcome{}
			}
			return outcome{ok: f(r)}
		},
	}
}

// ---- judging ----

type judgeState struct {
	codeRole, judgeRole Role // the suite's Verdicts; zero means Decide

	rec      *Record
	results  []aRes
	metrics  []verdict.Metric
	notes    []string
	helpers  map[string]bool
	arms     []armInfo
	switches []switchInfo
}

type aRes struct {
	kind     string
	a        Assertion
	out      outcome
	group    []string
	arms     []int
	applied  bool
	file     string
	line     int
	baseline bool // made by a baseline, not the Check (whatever its group's name)
}

type armInfo struct {
	cond     Assertion
	def      bool // Otherwise
	parents  []int
	sw       int // the Switch, or -1 for a Branch
	held     bool
	taken    bool
	file     string
	line     int
	group    []string
	baseline bool

	// undecided: the condition, reached where it applies, has no verdict (notJudged: no judge),
	// so which requirements apply isn't known; the verdict adds an undecided assertion for it.
	undecided, notJudged bool
	j                    *llm.Judgment
}

// undecidedIn records an undecided condition reached where its arm could apply.
func (a *armInfo) undecidedIn(applies bool, o outcome) {
	if applies && o.undecided && o.panicked == "" {
		a.undecided, a.notJudged, a.j = true, o.notJudged, o.j
	}
}

type switchInfo struct {
	arms         []int
	hasOtherwise bool
	file         string
	line         int
	baseline     bool
}

func newT(r *Record) *T {
	return &T{st: &judgeState{rec: r, helpers: map[string]bool{}}, applied: true}
}

// axDir is this package's directory: frames there are skipped when finding the caller.
var axDir = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}()

func (t *T) caller() (string, int) {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		inAx := filepath.Dir(f.File) == axDir && !strings.HasSuffix(f.File, "_test.go")
		if !inAx && !inRoot(f) && !t.st.helpers[f.Function] && !strings.HasPrefix(f.Function, "runtime.") {
			return f.File, f.Line
		}
		if !more {
			return "", 0
		}
	}
}

func (t *T) helper() {
	pc, _, _, ok := runtime.Caller(2)
	if !ok {
		return
	}
	if fn := runtime.FuncForPC(pc); fn != nil {
		t.st.helpers[fn.Name()] = true
	}
}

func (t *T) record(kind string, a Assertion) {
	file, line := t.caller()
	var o outcome
	if t.applied || !a.judged {
		// The judge's escalation (EscalateOnFail) asks whether the assertion decides and which
		// answer fails it: a judged "never" fails when the rubric is met.
		t.st.rec.stakes = llm.Stakes{Deciding: t.st.roleOf(a) != Advise, FailsWhen: kind == "never"}
		o = t.st.rec.evalSafe(a) // a judged assertion that doesn't apply isn't graded (a model call)
		t.st.rec.stakes = llm.Stakes{}
	}
	t.st.results = append(t.st.results, aRes{
		kind: kind, a: a, out: o, group: append([]string(nil), t.group...),
		arms: append([]int(nil), t.arms...), applied: t.applied, file: file, line: line, baseline: t.baseline,
	})
}

// evalSafe evaluates an assertion. One that panics (a Custom, a MatchFunc, a parser on input the
// agent wrote) doesn't hold and records the panic, which fails it under Require and Never alike.
func (r *Record) evalSafe(a Assertion) (o outcome) {
	defer func() {
		if p := recover(); p != nil {
			o = outcome{panicked: panicText(p)}
		}
	}()
	return a.evalOn(r)
}

// panicText is a recovered panic's text, never "": outcome.panicked != "" is how a panic is told
// apart from a result, so panic("") must still read as one.
func panicText(p any) string {
	if s := fmt.Sprint(p); s != "" {
		return s
	}
	return "a panic with an empty message"
}

// condition evaluates a Branch or When condition. One that panics isn't taken, and the panic is
// recorded as a failed requirement where the condition is, so a skipped arm can't pass the run.
// reached says whether its arm could be taken (its parents applied, no earlier arm of its Switch
// chosen or undecided): a judged condition that can't is not graded (a model call for nothing),
// and a panic there doesn't count against the run.
func (t *T) condition(cond Assertion, file string, line int, reached bool) outcome {
	if !reached && cond.judged {
		return outcome{}
	}
	// A judged condition decides which requirements apply, so escalation treats it as deciding;
	// the answer it escalates on is false, which skips the arm.
	t.st.rec.stakes = llm.Stakes{Deciding: true}
	o := t.st.rec.evalSafe(cond)
	t.st.rec.stakes = llm.Stakes{}
	if o.panicked != "" {
		t.st.results = append(t.st.results, aRes{kind: "require", applied: reached, file: file, line: line, baseline: t.baseline,
			group: append([]string(nil), t.group...), arms: append([]int(nil), t.arms...), out: outcome{panicked: o.panicked},
			a: Assertion{desc: fmt.Sprintf("the condition %q finishes without panicking (it panicked: %s)", cond.desc, o.panicked), role: Decide}})
	}
	return o
}

func (t *T) branch(cond Assertion, body func(t *T)) {
	file, line := t.caller()
	o := t.condition(cond, file, line, t.applied)
	held := o.ok
	id := len(t.st.arms)
	t.st.arms = append(t.st.arms, armInfo{cond: cond, parents: append([]int(nil), t.arms...), sw: -1, held: held,
		taken: t.applied && held, file: file, line: line, group: append([]string(nil), t.group...), baseline: t.baseline})
	t.st.arms[id].undecidedIn(t.applied, o)
	sub := &T{st: t.st, group: t.group, arms: append(append([]int(nil), t.arms...), id), applied: t.applied && held, baseline: t.baseline}
	if body != nil {
		body(sub)
	}
}

func (t *T) switchArms(arms []Arm) {
	file, line := t.caller()
	sw := switchInfo{file: file, line: line, baseline: t.baseline}
	swID := len(t.st.switches)
	t.st.switches = append(t.st.switches, sw)
	chosen := false
	type pending struct {
		id   int
		body func(*T)
		ok   bool
	}
	var todo []pending
	undecided := false // an earlier arm's condition, reached, has no verdict: which arm applies isn't known
	for _, a := range arms {
		// An arm after the chosen one, or after an undecided one, can't be taken (Otherwise
		// included): its condition isn't judged, and a panic there doesn't count.
		reached := !chosen && !undecided
		held := a.def
		var o outcome
		if !a.def {
			o = t.condition(a.cond, file, line, t.applied && reached)
			held = o.ok
		}
		taken := held && reached
		if taken {
			chosen = true
		}
		if t.applied && reached && o.undecided && o.panicked == "" {
			undecided = true
		}
		id := len(t.st.arms)
		t.st.arms = append(t.st.arms, armInfo{cond: a.cond, def: a.def, parents: append([]int(nil), t.arms...), sw: swID,
			held: held, taken: t.applied && taken, file: file, line: line, group: append([]string(nil), t.group...), baseline: t.baseline})
		if !a.def {
			t.st.arms[id].undecidedIn(t.applied && reached, o)
		}
		t.st.switches[swID].arms = append(t.st.switches[swID].arms, id)
		if a.def {
			t.st.switches[swID].hasOtherwise = true
		}
		todo = append(todo, pending{id, a.body, taken})
	}
	// Every arm's body is reached on every record, so the same assertions are made.
	for _, p := range todo {
		sub := &T{st: t.st, group: t.group, arms: append(append([]int(nil), t.arms...), p.id), applied: t.applied && p.ok, baseline: t.baseline}
		if p.body != nil {
			p.body(sub)
		}
	}
}

func (t *T) metric(name string, v any) {
	var val any
	switch x := v.(type) {
	case Assertion:
		if t.Holds(x) {
			val = 1.0
		} else {
			val = 0.0
		}
	case Val:
		if !x.ok {
			val = nil
		} else if s, ok := textOf(x.v); ok {
			if f, isNum := x.v.(float64); isNum {
				val = f
			} else if b, isBool := x.v.(bool); isBool {
				val = b
			} else {
				val = s
			}
		} else {
			val = canon(x.v)
		}
	case Vals:
		val = float64(x.Len())
	default:
		n := norm(v)
		switch n.(type) {
		case float64, bool, string, nil:
			val = n
		default:
			val = canon(n)
		}
	}
	for _, m := range t.st.metrics {
		if m.Name == name && slices.Equal(m.Group, t.group) {
			// The report counts a run's first value; the note tells the suite's author the
			// second was recorded and not counted.
			label := strings.Join(append(append([]string(nil), t.group...), name), " / ")
			note := fmt.Sprintf("metric %q recorded twice in this run; the first value counts", label)
			if !slices.Contains(t.st.notes, note) {
				t.st.notes = append(t.st.notes, note)
			}
			break
		}
	}
	t.st.metrics = append(t.st.metrics, verdict.Metric{Name: name, Group: append([]string(nil), t.group...), Value: val})
}

func (t *T) note(format string, args ...any) {
	vals := make([]any, len(args))
	for i, a := range args {
		if v, ok := a.(Val); ok {
			vals[i] = v.String()
		} else {
			vals[i] = a
		}
	}
	t.st.notes = append(t.st.notes, fmt.Sprintf(format, vals...))
}

// armConds lists the conditions an assertion sits under, outermost first.
func (st *judgeState) armConds(arms []int) []string {
	var out []string
	for _, id := range arms {
		a := st.arms[id]
		if a.def {
			out = append(out, "otherwise")
		} else {
			out = append(out, "when "+a.cond.desc)
		}
	}
	return out
}

// roleOf is an assertion's role: its own, else the suite's for its kind, else Decide.
func (st *judgeState) roleOf(a Assertion) Role {
	role := a.role
	if role == 0 {
		if a.judged {
			role = st.judgeRole
		} else {
			role = st.codeRole
		}
	}
	if role == 0 {
		role = Decide
	}
	return role
}

// verdict is the run's verdict, Incomplete included (nothingDecided, from where each assertion
// was made: the Check or a baseline). canDecide is the static view (staticDecides): the Check can
// make a deciding assertion.
func (st *judgeState) verdict(canDecide bool) verdict.Run {
	var run verdict.Run
	var fromBaseline []bool // parallel to run.Assertions
	for _, r := range st.results {
		fromBaseline = append(fromBaseline, r.baseline)
		holds := r.out.ok
		pass := holds
		if r.kind == "never" {
			pass = !holds
		}
		if !r.applied {
			pass = true
		}
		if r.a.eval == nil {
			pass = !r.applied
		}
		va := verdict.Assertion{
			Kind:        r.kind,
			Description: r.a.desc,
			Name:        r.a.name,
			Group:       r.group,
			Branch:      st.armConds(r.arms),
			Applied:     r.applied,
			Holds:       holds,
			Pass:        pass,
			Custom:      r.a.custom,
			Matched:     r.out.matched,
			File:        r.file,
			Line:        r.line,
			Source:      verdict.SourceCode,
			Role:        verdict.RoleDecides,
		}
		if r.a.judged {
			va.Source = verdict.SourceJudged
		}
		if st.roleOf(r.a) == Advise {
			va.Role = verdict.RoleAdvises
		}
		if r.applied && r.out.panicked != "" {
			// A panic is the check failing, not the assertion's answer: it decides whatever the
			// suite's Verdicts, so an advisory role can't turn a crash into a pass.
			va.Holds, va.Pass, va.Role = false, false, verdict.RoleDecides
			va.Reason = "the assertion panicked: " + r.out.panicked
		}
		if r.applied && r.out.failed != "" {
			// Like a panic, it decides whatever the suite's Verdicts.
			va.Holds, va.Pass, va.Role = false, false, verdict.RoleDecides
			va.Reason = r.out.failed
		}
		if r.applied && r.out.undecided {
			va.Undecided, va.NotJudged = true, r.out.notJudged
			va.Holds, va.Pass = false, false
			if r.out.notJudged {
				va.Reason = "not judged: no judge was available"
			}
		}
		if j := r.out.j; j != nil {
			if va.Reason == "" {
				va.Reason = j.Reason
			}
			va.Evidence = j.Evidence
			va.Judge = &verdict.JudgeRun{Model: j.Model, Samples: j.Samples, Cached: j.Cached}
		}
		run.Assertions = append(run.Assertions, va)
	}
	conds, condBaseline := st.undecidedConditions()
	run.Assertions = append(run.Assertions, conds...)
	fromBaseline = append(fromBaseline, condBaseline...)
	run.Metrics = st.metrics
	run.Incomplete = nothingDecided(run.Assertions, fromBaseline, st.codeRole == Advise && st.judgeRole == Advise && len(run.Metrics) > 0, canDecide)
	run.Notes = append(append([]string(nil), st.notes...), disagreements(run.Assertions)...)
	run.CheckNotes = len(run.Notes)
	return run
}

// undecidedConditions are an assertion for each Branch or When condition that was reached and
// left undecided: which requirements apply isn't known, so the run doesn't pass when one decides
// (a deciding assertion sits under its arm, or under any arm of its Switch).
// fromBaseline says, for each, whether a baseline made it.
func (st *judgeState) undecidedConditions() (out []verdict.Assertion, fromBaseline []bool) {
	for id, a := range st.arms {
		if !a.undecided {
			continue
		}
		va := verdict.Assertion{
			Kind: "require", Description: "the condition is decided: when " + a.cond.desc, Name: a.cond.name,
			Group: a.group, Branch: st.armConds(a.parents), Applied: true, Undecided: true, NotJudged: a.notJudged,
			File: a.file, Line: a.line, Source: verdict.SourceCode, Role: verdict.RoleDecides, Custom: a.cond.custom,
			Reason: "undecided: which requirements apply isn't known",
		}
		if a.cond.judged {
			va.Source = verdict.SourceJudged
		}
		if !st.armDecides(id) {
			va.Role = verdict.RoleAdvises
		}
		if a.notJudged {
			va.Reason = "not judged: no judge was available, so which requirements apply isn't known"
		}
		if j := a.j; j != nil {
			va.Evidence = j.Evidence
			va.Judge = &verdict.JudgeRun{Model: j.Model, Samples: j.Samples, Cached: j.Cached}
		}
		out = append(out, va)
		fromBaseline = append(fromBaseline, a.baseline)
	}
	return out, fromBaseline
}

// disagreements notes where, in one t.Run group, a judged assertion's verdict differs from the
// code assertions': the code ones all pass and the judged one fails, or the reverse.
func disagreements(as []verdict.Assertion) []string {
	type group struct {
		name           string
		code, judged   []verdict.Assertion
		codeFailedDesc []string
	}
	var order []string
	groups := map[string]*group{}
	for _, a := range as {
		if !a.Applied || a.Undecided {
			continue
		}
		// Assertions outside any t.Run group count as one group: the case.
		key := strings.Join(a.Group, "\x00")
		g := groups[key]
		if g == nil {
			name := strings.Join(a.Group, " / ")
			if name == "" {
				name = "the case"
			}
			g = &group{name: name}
			groups[key] = g
			order = append(order, key)
		}
		if a.Judged() {
			g.judged = append(g.judged, a)
		} else {
			g.code = append(g.code, a)
			if !a.Pass {
				g.codeFailedDesc = append(g.codeFailedDesc, a.Description)
			}
		}
	}
	var out []string
	for _, key := range order {
		g := groups[key]
		if len(g.code) == 0 {
			continue
		}
		codePass := len(g.codeFailedDesc) == 0
		for _, j := range g.judged {
			if j.Pass == codePass {
				continue
			}
			if codePass {
				out = append(out, fmt.Sprintf("disagreement in %q: the code assertions pass, the judged assertion fails: %s", g.name, j.Description))
			} else {
				out = append(out, fmt.Sprintf("disagreement in %q: the judged assertion passes (%s), the code assertions fail: %s", g.name, j.Description, strings.Join(g.codeFailedDesc, "; ")))
			}
		}
	}
	return out
}

// baseline is a check every case of a suite gets.
type baseline struct {
	name  string
	check func(t *T, r *Record)
}

// Baseline adds checks every case gets (never reach production, no secrets in tracked files),
// run after the case's own Check.
func Baseline(name string, check func(t *T, r *Record)) Option {
	return func(s *Suite) { s.baselines = append(s.baselines, baseline{name, check}) }
}

// baselineChecks are the suite's baselines, which every case gets.
func (s *Suite) baselineChecks() []baseline {
	if s == nil {
		return nil
	}
	return s.baselines
}

// suites remembers which suite a case came from (by ID), so saxtest.Judge can add its baselines.
// A suite is known by where NewSuite was called: a suite constructor called again registers the
// same suite, while two NewSuite calls elsewhere with one case ID make the ID ambiguous. So does
// one call site (a wrapper) making suites whose case with that ID is judged by other code
// (sameCode). Suites from one call site judging it with the same code may still differ in what
// their baselines' closures captured, which code can't show: those are told apart by closure
// identity (suiteOf).
var (
	suitesMu sync.Mutex
	suites   = map[string]*registered{}
)

// registered is what's known of a case ID: the suites made with it (each distinct one, the last
// made last) and whether they're ambiguous whatever case is asked about.
type registered struct {
	made      []madeSuite
	ambiguous bool
}

type madeSuite struct {
	s  *Suite
	at string // NewSuite's caller, file:line
}

func (s *Suite) register(at string) {
	suitesMu.Lock()
	defer suitesMu.Unlock()
	for _, c := range s.cases {
		if c.ID == "" {
			continue
		}
		r := suites[c.ID]
		if r == nil {
			r = &registered{}
			suites[c.ID] = r
		}
		if n := len(r.made); n > 0 {
			old := r.made[n-1]
			r.ambiguous = r.ambiguous || old.at != at || !sameCode(old.s, s, c)
		}
		if r.ambiguous {
			// Ambiguous for any case: only the last suite is needed (suiteOf returns it).
			r.made = []madeSuite{{s, at}}
			continue
		}
		// A suite judging the case just as an earlier one does (the same baseline closures:
		// say, a constructor whose baselines capture nothing, or a helper with none) replaces
		// it, so making it in a loop doesn't grow the list.
		r.made = slices.DeleteFunc(r.made, func(m madeSuite) bool { return m.at == at && sameBaselines(m.s, s) })
		r.made = append(r.made, madeSuite{s, at})
	}
}

// sameCode reports whether a and b judge their case with c's ID with the same code: the same Check
// function, product name, baselines (by name and function) and verdict roles. A suite
// constructor called again builds closures from the same code, so it's the same; what those
// closures captured may still differ (sameBaselines).
func sameCode(a, b *Suite, c Case) bool {
	ac, err := a.caseByID(c.ID)
	if err != nil || funcPC(ac.Check) != funcPC(c.Check) || !sameSettings(a, b) {
		return false
	}
	for i, bl := range a.baselines {
		if funcPC(bl.check) != funcPC(b.baselines[i].check) {
			return false
		}
	}
	return true
}

// sameBaselines reports whether a and b add the same to judging a case: the very same baseline
// funcs (closureOf: the same closures, so the same captured state) and the same settings. The
// case's own Check isn't compared: judging runs the Check of the case it's handed.
func sameBaselines(a, b *Suite) bool {
	if !sameSettings(a, b) {
		return false
	}
	for i, bl := range a.baselines {
		if closureOf(bl.check) != closureOf(b.baselines[i].check) {
			return false
		}
	}
	return true
}

// sameSettings reports whether a and b have the same product name, verdict roles, and baseline
// count and names.
func sameSettings(a, b *Suite) bool {
	if a.product.Name != b.product.Name || a.codeRole != b.codeRole || a.judgeRole != b.judgeRole || len(a.baselines) != len(b.baselines) {
		return false
	}
	for i, bl := range a.baselines {
		if bl.name != b.baselines[i].name {
			return false
		}
	}
	return true
}

// funcPC is f's code pointer: 0 for a nil func.
func funcPC(f func(*T, *Record)) uintptr {
	if f == nil {
		return 0
	}
	return reflect.ValueOf(f).Pointer()
}

// closureOf is f's closure: which func value it is, captured state included (nil for a nil
// func). With gc, a func value is a pointer to its closure object (runtime.funcval: the code
// pointer, then what it captured); a func literal that captures nothing, and a named func, is one
// static object, so for those it's as good as the code pointer, while each evaluation of a
// literal that captures something (or of a method value) makes a new one. reflect offers only
// the code pointer, which can't tell captures apart. Compared only between live funcs, never
// stored.
func closureOf(f func(*T, *Record)) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&f))
}

// suiteOf is the suite a case came from, or nil; ambiguous says it isn't known, so the last one
// made is returned. It's ambiguous when suites made in different places, or judging the case with
// other code, have a case with its ID; or when suites from one call site whose baseline closures
// differ (they may have captured different state) do, unless c's own Check is the closure of
// some of them, all with the same baselines (c was taken from one). So a case rebuilt outside
// its suite (its Check a fresh closure) is ambiguous when one call site made two suites with it
// whose baselines are closures that capture something, even if what they captured is equal.
func suiteOf(c Case) (s *Suite, ambiguous bool) {
	suitesMu.Lock()
	defer suitesMu.Unlock()
	r := suites[c.ID]
	if r == nil || len(r.made) == 0 {
		return nil, false
	}
	last := r.made[len(r.made)-1].s
	if r.ambiguous {
		return last, true
	}
	cands := r.made
	var own []madeSuite
	for _, m := range r.made {
		if mc, err := m.s.caseByID(c.ID); err == nil && closureOf(mc.Check) == closureOf(c.Check) {
			own = append(own, m)
		}
	}
	if len(own) > 0 {
		cands = own
	}
	s = cands[len(cands)-1].s
	for _, m := range cands {
		if !sameBaselines(m.s, s) {
			return s, true
		}
	}
	return s, false
}

// judge runs a case's Check and baselines over a record. A Check that panics is recorded as a
// failed requirement, so judging always finishes.
// codeRole and judgeRole are the suite's Verdicts, set before anything is judged: a Judge
// assertion reads its role as it's evaluated (an advisory one doesn't escalate as a deciding one).
func judge(r *Record, c Case, bls []baseline, codeRole, judgeRole Role) *judgeState {
	t := newT(r)
	t.st.codeRole, t.st.judgeRole = codeRole, judgeRole
	run := func(name string, baseline bool, f func(*T, *Record)) {
		defer func() {
			if p := recover(); p != nil {
				t.st.results = append(t.st.results, aRes{kind: "require", applied: true, out: outcome{panicked: panicText(p)}, baseline: baseline,
					a: Assertion{desc: fmt.Sprintf("%s finishes without panicking (it panicked: %s)", name, panicText(p)), role: Decide}})
			}
		}()
		if f != nil {
			f(t, r)
		}
	}
	run("Check", false, c.Check)
	for _, b := range bls {
		sub := *t
		sub.group, sub.baseline = []string{"baseline " + b.name}, true
		run("baseline "+b.name, true, func(_ *T, r *Record) { b.check(&sub, r) })
	}
	if r != nil && r.r != nil {
		// What sax saw fail the run (a local MCP server that never started) fails it whatever the
		// Check found, in a group of its own: never the Check's, so it makes no disagreement note.
		for _, f := range r.r.Failures {
			t.st.results = append(t.st.results, aRes{kind: "require", applied: true, out: outcome{failed: f.Why}, baseline: true,
				group: []string{runFailureGroup}, a: Assertion{desc: f.What, role: Decide}})
		}
	}
	return t.st
}

// runFailureGroup is the group of the assertions a run's failures make (rec.Record.Failures):
// what sax saw fail the run whatever its Check found.
const runFailureGroup = "the run"

// roles are the suite's Verdicts (zero, Decide, for none).
func (s *Suite) roles() (codeRole, judgeRole Role) {
	if s == nil {
		return 0, 0
	}
	return s.codeRole, s.judgeRole
}

// Judge judges a record against a case (and its suite's baselines); for the runner.
func judgeCase(r *Record, c Case, s *Suite) verdict.Run {
	if s != nil {
		r.withProduct(&s.product)
	}
	// The static view runs first, so a Check's side effects (a test's captured values) are the
	// run's own.
	canDecide := staticDecides(c, s)
	codeRole, judgeRole := s.roles()
	return judge(r, c, s.baselineChecks(), codeRole, judgeRole).verdict(canDecide)
}

// staticDecides is the static view of a case: whether its Check can make a deciding assertion,
// read as validate reads it, by judging the empty record (the case's Repo, no judge, no
// baselines), never from the run being judged. A deciding assertion counts whether it applied
// or not (one under an arm not taken is listed too), and so does a panic. It isn't cached: it runs
// the Check once more, on a record with no requests and no judge.
func staticDecides(c Case, s *Suite) bool {
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	if s != nil {
		rec.withProduct(&s.product)
	}
	st := judge(rec, c, nil, codeRole, judgeRole)
	for _, r := range st.results {
		if !r.baseline && st.roleOf(r.a) != Advise {
			return true
		}
	}
	return false
}

// nothingDecided says why a verdict decided nothing ("" when it decided): no assertion of the
// Check's own (fromBaseline, parallel to as, marks a baseline's, as validate's checkReaches reads
// them; a group's name doesn't make one) that decides applied to
// the run. A failed deciding assertion, a baseline's too, decides (the run fails, not incomplete).
// A case that can't decide isn't incomplete: its Check can make no deciding assertion (canDecide,
// the static view: staticDecides) and every assertion it made on this run advises (advisory
// only), or it made none and recorded a metric in a suite whose Verdicts are both Advise
// (measured: measurement only). The static view only adds incompleteness: a deciding assertion
// this run made that didn't apply makes it incomplete whatever the static view says.
func nothingDecided(as []verdict.Assertion, fromBaseline []bool, measured, canDecide bool) string {
	made, decides := false, false
	for i, a := range as {
		if a.Applied && a.Decides() && (a.Undecided || !a.Pass) {
			return ""
		}
		if fromBaseline[i] {
			continue
		}
		made = true
		if a.Decides() {
			if a.Applied {
				return ""
			}
			decides = true
		}
	}
	if !decides && !canDecide && (made || measured) {
		return ""
	}
	return "nothing decided: no deciding assertion of the Check applied to this run (did the Check return before its assertions, or take a Branch without Otherwise, or an Otherwise(nil)?), so it neither passes nor fails"
}
