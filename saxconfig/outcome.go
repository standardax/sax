package saxconfig

import (
	"slices"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
)

// What an outcome's assertion reads (verdict.Assertion.Reads), strongest first: only
// ReadsProgramOutput, or a calibrated judge, counts as the outcome checked.
const (
	ReadsProgramOutput = runfiles.ReadsProgramOutput // a command's output, a file's content or field
	ReadsJudge         = runfiles.ReadsJudge         // a judge of the deliverable's last run (never the conversation)
	ReadsResponse      = runfiles.ReadsResponse      // what the vendor answered the agent's requests in the session
	ReadsReply         = runfiles.ReadsReply         // the agent's replies
	ReadsOther         = runfiles.ReadsOther         // anything else (which files were edited, pages read, ...)
)

func strongest(a, b string) string {
	if runfiles.StrongerReads(b, a) {
		return b
	}
	return a
}

func weakest(a, b string) string {
	if runfiles.StrongerReads(a, b) {
		return b
	}
	return a
}

// OutcomeGroup is the group (sax.T.Run) every assertion of an outcome check sits in.
const OutcomeGroup = runfiles.OutcomeGroup

// OutcomeAppliedName names the requirement an outcome check adds: it fails a run none of the
// outcome's deciding assertions applied to (the outcome wasn't tested, so the run doesn't pass).
const OutcomeAppliedName = runfiles.OutcomeAppliedName

// TaskOutcome is a vendor.json task's outcome check (tasks[].outcome), compiled.
type TaskOutcome struct {
	body []stmtB
	// alwaysApplies is true when every path through body runs at least one deciding assertion, so
	// OutcomeAppliedName isn't needed (and would hold vacuously on an empty record under validate).
	alwaysApplies bool
	// Reads are the classes of its deciding require and never statements, strongest first, each once.
	Reads []string
}

// Check runs the outcome's checks on r in t, in the group OutcomeGroup, each assertion's Reads
// set. advise makes every assertion only advise (another check decides the task); otherwise, when
// every deciding assertion sits under a conditional branch that can skip it, a deciding
// requirement named OutcomeAppliedName fails the run if none applied.
func (o *TaskOutcome) Check(t *sax.T, r *sax.Record, advise bool) {
	t.Run(OutcomeGroup, func(t *sax.T) {
		applied := 0
		runAll(t, env{r: r, outcome: &outcomeRun{advise: advise, applied: &applied}}, o.body)
		if !advise && !o.alwaysApplies {
			n := applied
			t.Require(sax.Custom(OutcomeAppliedName, func(*sax.Record) bool { return n > 0 }).As(OutcomeAppliedName).Decides())
		}
	})
}

// outcomeRun is a task outcome's state while its checks run.
type outcomeRun struct {
	advise  bool
	applied *int // deciding assertions that applied
}

// outcomeKinds are the forms a task's outcome can't use: what a vendor.json task has no source
// for (grading commands, inboxes, setup state, drive variables), and hooks.
var outcomeKinds = map[string]string{
	"graded":          "a task has no grading commands",
	"graded_requests": "a task has no grading commands",
	"emails":          "a task has no inboxes",
	"inbox":           "a task has no inboxes",
	"state":           "a task has no setup steps",
	"in_state":        "a task has no setup steps",
	"var":             "a task's drive has no variables",
	"hook":            "sax-check runs no suite Go",
}

// caseOutcomeKinds are the forms a config suite case's outcome can't use: what isn't the
// delivered program's answer (grading commands, mail). The case's checks still take them. Setup
// state and drive variables are values the expected answer may depend on, so they're taken.
var caseOutcomeKinds = map[string]string{
	"graded":          "a grading command reads the vendor's state, not what the program printed or wrote: put it in the case's checks",
	"graded_requests": "a grading command reads the vendor's state, not what the program printed or wrote: put it in the case's checks",
	"emails":          "mail isn't what the program printed or wrote: put it in the case's checks",
	"inbox":           "mail isn't what the program printed or wrote: put it in the case's checks",
	"hook":            "a hook's reads can't be classed: put it in the case's checks",
}

// CompileOutcome compiles a task's outcome check from its JSON ({"checks": [...], "define":
// {...}}), at a JSON Pointer ("/tasks/0/outcome") for its problems. It refuses an outcome that has
// no deciding statement reading what the program printed or wrote (a command's output, a file's
// content or field), one that passes a run that did nothing, and forms a task has no source for.
// The error is Problems.
func CompileOutcome(raw []byte, at string) (*TaskOutcome, error) {
	root, err := parseTree(raw)
	if err != nil {
		return nil, Problems{{Path: at, Message: err.Error()}}
	}
	rebase(root, at)
	l := newLoader(root, "vendor.json", nil)
	o := l.compileOutcome(root, false)
	if len(l.problems) > 0 {
		return nil, l.problems
	}
	return o, nil
}

// rebase prefixes every node's path with at, so problems point into vendor.json.
func rebase(n *node, at string) {
	if n == nil {
		return
	}
	n.path = at + n.path
	for _, c := range n.obj {
		rebase(c, at)
	}
	for _, c := range n.arr {
		rebase(c, at)
	}
}

// compileOutcome compiles an outcome check at n: a task's (its defines alone), or, inCase, a
// config suite case's, whose defines come before the case's and the suite's (the loader's scope
// while the case loads). Problems are the loader's; nil when it has one.
func (l *loader) compileOutcome(n *node, inCase bool) *TaskOutcome {
	if !l.object(n, "outcome") {
		return nil
	}
	ck := n.get("checks")
	if ck == nil {
		l.bad(n.path, `an outcome needs "checks": what the delivered program must print or write`)
		return nil
	}
	before := len(l.problems)
	prev := l.sc
	defer func() { l.sc = prev }()
	l.sc = &scope{defs: []map[string]*node{{}}}
	if inCase && prev != nil {
		l.sc.defs = append(l.sc.defs, prev.defs...)
	}
	if d := n.get("define"); d != nil {
		if d.kind != 'o' {
			l.bad(d.path, "want an object of named definitions, not %s", d.what())
		} else {
			for _, k := range d.keys {
				l.sc.defs[0][k] = d.obj[k]
			}
		}
	}
	l.oc = &outcomeCompile{class: map[*node]string{}, combo: map[*node]combo{}, alias: map[*node]*node{}, role: map[*node]sax.Role{},
		judge: map[*node]bool{}, judgeAt: map[*node]bool{}, decidedNode: map[*node]bool{}, inCase: inCase}
	defer func() { l.oc = nil }()
	l.readDeliverable(n)
	if v := n.get("verdicts"); v != nil && l.object(v, "outcome verdicts") {
		l.oc.judgedRole = l.role(v.get("judged"))
		if l.oc.judgedRole == 0 && v.get("judged") == nil {
			l.bad(v.path, `an outcome's verdicts take "judged": "decide" or "advise"`)
		}
	}
	l.lintChecks(ck)
	body := l.statements(ck)
	if len(l.problems) > before {
		return nil
	}
	if len(l.oc.judgeAt) < len(l.oc.judge) {
		l.bad(ck.path, "a judge in an outcome is a require of its own: never a when's or switch's condition, nor a metric")
		return nil
	}
	if l.oc.decidingJudges > 1 {
		l.bad(ck.path, "an outcome has at most one deciding judge: one set of person labels calibrates it")
		return nil
	}
	o := &TaskOutcome{body: body, alwaysApplies: outcomeAlwaysApplies(l, ck, map[*node]bool{})}
	for _, r := range l.oc.decides {
		if !contains(o.Reads, r) {
			o.Reads = append(o.Reads, r)
		}
	}
	for i := 1; i < len(o.Reads); i++ { // strongest first
		for j := i; j > 0 && runfiles.StrongerReads(o.Reads[j], o.Reads[j-1]); j-- {
			o.Reads[j], o.Reads[j-1] = o.Reads[j-1], o.Reads[j]
		}
	}
	if len(o.Reads) == 0 || o.Reads[0] != ReadsProgramOutput && o.Reads[0] != ReadsJudge {
		l.bad(ck.path, "an outcome decides on what the delivered program printed or wrote: give it a deciding require or never "+
			`reading a command's output ({"commands": ..., "output": ...}) or a file's content or field, or a judge of the deliverable; the agent's replies and the API's answers can sit beside, never alone`)
		return nil
	}
	// It must fail a run that did nothing, as a config suite's Check must.
	v := saxhook.Case(sax.Case{ID: "outcome", Check: func(t *sax.T, r *sax.Record) { o.Check(t, r, false) }}, nil).
		Judge(func(*sax.Fake) {}, nil)
	if v.Passed() {
		l.bad(ck.path, "the outcome passes a run that did nothing (no command, no file): add a require that the program printed or wrote its answer")
		return nil
	}
	if !slices.ContainsFunc(v.Assertions, func(a verdict.Assertion) bool { return a.Proves }) {
		// Its program-output check is a never, or sits under a not: it can hold with no output.
		l.warn(ck.path, "no require of the outcome proves the task was done: its checks of the program's output are a never or sit under a not, "+
			"which hold when the program printed nothing; add a require that the program printed or wrote its answer")
	}
	return o
}

// outcomeCompile is what compiling a task outcome learns about its assertions: each leaf
// assertion's class (what it reads), each combinator's parts, defines an assertion names, and roles.
type outcomeCompile struct {
	deliv      *bundle.Deliverable // the outcome's deliverable, nil for none
	inCase     bool                // a config suite case's outcome, not a task's
	judgedRole sax.Role            // the outcome's verdicts.judged, 0 for none
	// judge are the judge assertions compiled, judgeAt those under a require (a judge anywhere
	// else, a condition or a metric, is refused); decidingJudges counts the deciding ones.
	judge, judgeAt map[*node]bool
	decidingJudges int
	reads          string // the class of what the assertion being compiled reads so far
	filter         int    // >0 inside a filter: a selector there narrows, it isn't what's read
	class          map[*node]string
	combo          map[*node]combo
	alias          map[*node]*node
	role        map[*node]sax.Role
	decidedNode map[*node]bool // require/never value nodes compiled as deciding
	decides     []string       // the classes of deciding statements, as compiled
}

// outcomeAlwaysApplies reports whether every path through statement list stmts runs at least one
// deciding assertion (an unconditional require/never, a group/include holding one, or a switch
// with an otherwise arm whose every arm always applies).
func outcomeAlwaysApplies(l *loader, stmts *node, seen map[*node]bool) bool {
	if stmts == nil || stmts.kind != 'a' || seen[stmts] {
		return false
	}
	seen[stmts] = true
	defer delete(seen, stmts)
	for _, n := range stmts.arr {
		if n.kind != 'o' {
			continue
		}
		if v := n.get("require"); v != nil && l.oc.decidedNode[v] {
			return true
		}
		if v := n.get("never"); v != nil && l.oc.decidedNode[v] {
			return true
		}
		if n.get("group") != nil && outcomeAlwaysApplies(l, n.get("checks"), seen) {
			return true
		}
		if inc := n.get("include"); inc != nil && inc.kind == 's' {
			if d, ok := l.lookup(inc.str); ok && d != nil && outcomeAlwaysApplies(l, d.get("checks"), seen) {
				return true
			}
		}
		if sw := n.get("switch"); sw != nil && sw.kind == 'a' && len(sw.arr) > 0 {
			hasOtherwise, allApply := false, true
			for _, arm := range sw.arr {
				if o := arm.get("otherwise"); o != nil {
					hasOtherwise = true
					allApply = allApply && o.kind == 'a' && outcomeAlwaysApplies(l, o, seen)
				} else {
					allApply = allApply && outcomeAlwaysApplies(l, arm.get("checks"), seen)
				}
			}
			if hasOtherwise && allApply {
				return true
			}
		}
	}
	return false
}

// combo is a combinator assertion: "both", "either" or "not", and its parts.
type combo struct {
	kind  string
	parts []*node
}

// note records that the assertion being compiled reads class.
func (oc *outcomeCompile) note(class string) {
	if oc != nil && oc.filter == 0 {
		oc.reads = strongest(oc.reads, class)
	}
}

// assertionRead records what assertion n of kind k reads beyond its selectors and values: a
// combinator's parts, a define it uses, a reply it asks about.
func (oc *outcomeCompile) assertionRead(l *loader, n *node, k string) {
	v := n.obj[k]
	switch k {
	case "both", "either":
		oc.combo[n] = combo{kind: k, parts: v.arr}
	case "not":
		oc.combo[n] = combo{kind: "not", parts: []*node{v}}
	case "use":
		if d, ok := l.lookup(v.str); ok {
			oc.alias[n] = d
		}
	case "asked", "asked_for":
		oc.note(ReadsReply)
	case "wording_is", "harness_is", "stray_writes":
		oc.note(ReadsOther)
	case "judge":
		oc.note(ReadsJudge)
		oc.judge[n] = true
	}
}

// isJudged reports whether assertion n is judged, or built from a judged one (Not, Both, Either
// mark the whole judged), so an outcome's verdicts.judged sets its role.
func (oc *outcomeCompile) isJudged(n *node) bool {
	for oc.alias[n] != nil {
		n = oc.alias[n]
	}
	if c, ok := oc.combo[n]; ok {
		return slices.ContainsFunc(c.parts, oc.isJudged)
	}
	return oc.judge[n]
}

// judgesUnder are the judge assertions in assertion n, each with whether it's held (positive) or
// negated (under never, or an odd number of nots).
func (oc *outcomeCompile) judgesUnder(n *node, positive bool, f func(j *node, positive bool)) {
	for oc.alias[n] != nil {
		n = oc.alias[n]
	}
	if c, ok := oc.combo[n]; ok {
		for _, p := range c.parts {
			oc.judgesUnder(p, positive != (c.kind == "not"), f)
		}
		return
	}
	if oc.judge[n] {
		f(n, positive)
	}
}

// readDeliverable reads outcome.deliverable: {"file": "payout.py"} (or "run": "npm start"),
// and "output_file", a file it writes its answer to. It defines deliverable_runs (the top-level
// commands that ran it) and deliverable_last (the latest).
func (l *loader) readDeliverable(n *node) {
	dn := n.get("deliverable")
	if dn == nil || !l.object(dn, "deliverable") {
		return
	}
	var d bundle.Deliverable
	for k, dst := range map[string]*string{"file": &d.File, "run": &d.Run, "output_file": &d.OutputFile} {
		if v := dn.get(k); v != nil {
			*dst, _ = l.str(v)
			if k != "run" && (*dst == "" || strings.HasPrefix(*dst, "/") || slices.Contains(strings.Split(*dst, "/"), "..")) {
				l.bad(v.path, "%s: a path in the workspace, relative, without ..", k)
			}
		}
	}
	if d.File == "" && strings.TrimSpace(d.Run) == "" {
		l.bad(dn.path, `a deliverable needs "file" (the program the task asks for: "payout.py"), or "run" (the command that runs it: "npm start")`)
		return
	}
	l.oc.deliv = &d
	for name, src := range map[string]string{"deliverable_runs": `{"deliverable": true}`, "deliverable_last": `{"from": {"deliverable": true}, "latest": true}`} {
		if _, taken := l.sc.defs[0][name]; taken {
			l.bad(n.at("define")+"/"+name, "%q is the deliverable's own define: name yours otherwise", name)
			continue
		}
		def, _ := parseTree([]byte(src))
		rebase(def, dn.path)
		l.sc.defs[0][name] = def
	}
}

// outcomeJudge is a judge in a task outcome: {"judge": "criteria", "samples": 3}, graded on the
// deliverable's last run alone (saxhook.JudgeDeliverable), never the conversation.
func (l *loader) outcomeJudge(n, v *node) assertB {
	rubric, ok := l.str(v)
	if !ok {
		return nil
	}
	if l.oc.deliv == nil {
		l.bad(v.path, `a judge in an outcome reads the deliverable's last run: name it in "deliverable" ({"file": "payout.py"})`)
		return nil
	}
	if ex := n.get("examples"); ex != nil {
		l.bad(ex.path, "an outcome's judge takes no examples: a person's labels of real runs, in the run folder's labels.json, calibrate it (docs/check/config.md#outcome-checks)")
		return nil
	}
	samples := 1
	if s := n.get("samples"); s != nil {
		samples, _ = l.integer(s)
	}
	d := *l.oc.deliv
	return func(env) sax.Assertion { return saxhook.JudgeDeliverable(rubric, samples, d).(sax.Assertion) }
}

// selectorRead records what a selector starting from kind reads: commands and files read the
// program's output only through their filters (inFilter).
func (oc *outcomeCompile) selectorRead(kind string) {
	switch kind {
	case "requests", "tool_calls":
		oc.note(ReadsResponse)
	case "replies":
		oc.note(ReadsReply)
	case "from", "or":
	default:
		oc.note(ReadsOther)
	}
}

// inFilter records a filter of a selector of kind: output (commands), content or field (files)
// read the program's output. A selector or value inside the filter narrows the events and isn't
// what's read, until the returned func is called.
func (oc *outcomeCompile) inFilter(kind, k string) func() {
	if oc == nil {
		return func() {}
	}
	if kind == "commands" && k == "output" || isFiles(kind) && (k == "content" || k == "field") {
		oc.note(ReadsProgramOutput)
	}
	oc.filter++
	return func() { oc.filter-- }
}

// classOf is what assertion n reads, holding (positive) or under never or not (negative): "both"
// needs each part, so it's as strong as its strongest when positive and as weak as its weakest
// when negative; "either" the reverse; "not" flips.
func (oc *outcomeCompile) classOf(n *node, positive bool) string {
	for oc.alias[n] != nil {
		n = oc.alias[n]
	}
	c, ok := oc.combo[n]
	if !ok {
		return oc.class[n]
	}
	if c.kind == "not" {
		return oc.classOf(c.parts[0], !positive)
	}
	all := (c.kind == "both") == positive
	out := ""
	for i, p := range c.parts {
		x := oc.classOf(p, positive)
		switch {
		case i == 0:
			out = x
		case all:
			out = strongest(out, x)
		default:
			out = weakest(out, x)
		}
	}
	return out
}

// roleOf is assertion n's own role, through the defines it names.
func (oc *outcomeCompile) roleOf(n *node) sax.Role {
	for {
		if r := oc.role[n]; r != 0 {
			return r
		}
		if oc.alias[n] == nil {
			return 0
		}
		n = oc.alias[n]
	}
}

// outcomeStatement is a require or never in a task outcome: its assertion's class is recorded,
// and when it runs its assertions carry it (Reads), advise when the outcome only advises, and each
// deciding one that applies is counted.
func (l *loader) outcomeStatement(v *node, k string, a assertB, where string) stmtB {
	class := l.oc.classOf(v, k == "require")
	if class == "" {
		class = ReadsOther
	}
	// Its role: its own, else, judged, the outcome's verdicts.judged, else decide. Set on the
	// assertion when it has none of its own, so neither the suite's verdicts nor a case's reach it:
	// what's compiled here as deciding decides when it runs.
	own := l.oc.roleOf(v)
	role := own
	if own == 0 && l.oc.isJudged(v) {
		role = l.oc.judgedRole
	}
	if role == 0 {
		role = sax.Decide
	}
	set := own == 0
	decides := role != sax.Advise
	if decides {
		l.oc.decidedNode[v] = true
		l.oc.decides = append(l.oc.decides, class)
	}
	top := v
	for l.oc.alias[top] != nil {
		top = l.oc.alias[top]
	}
	l.oc.judgesUnder(v, k == "require", func(j *node, positive bool) {
		l.oc.judgeAt[j] = true
		switch {
		case !positive:
			l.bad(j.path, "a judge in an outcome must hold (a require), never be negated (never, not): a deliverable that never ran would pass it")
		case j != top:
			l.bad(j.path, "a judge in an outcome is a require of its own, never part of both or either: what decided the run must be the judge, so a person's labels can calibrate it")
		}
		if decides {
			l.oc.decidingJudges++
		}
	})
	return func(t *sax.T, e env) {
		x := a(e)
		if set {
			switch role {
			case sax.Advise:
				x = x.Advises()
			case sax.Decide:
				x = x.Decides()
			}
		}
		if e.outcome.advise {
			x = x.Advises()
		} else if decides && saxhook.Applied(t) {
			*e.outcome.applied++
		}
		saxhook.At(t, where)
		saxhook.Reads(t, class)
		if k == "require" {
			t.Require(x)
		} else {
			t.Never(x)
		}
		saxhook.Reads(t, "")
		saxhook.At(t, "")
	}
}

// refuseInOutcome reports, as a problem, a form a task's outcome can't use; false when n is fine.
func (l *loader) refuseInOutcome(at, kind string) bool {
	if l.oc == nil {
		return false
	}
	kinds, whose := outcomeKinds, "a task's outcome"
	if l.oc.inCase {
		kinds, whose = caseOutcomeKinds, "an outcome"
	}
	why, ok := kinds[kind]
	if !ok {
		if kind == "file" { // a value read from a file the program wrote
			l.oc.note(ReadsProgramOutput)
		}
		return false
	}
	l.bad(at, "%q isn't available in %s: %s", kind, whose, why)
	return true
}

// OutcomeReads is what decided a verdict's outcome check (runfiles.OutcomeReads): ReadsJudge when
// an applied, deciding judge took part, else the strongest class its applied, deciding assertions
// read; "" when none applied.
func OutcomeReads(v verdict.Run) string { return runfiles.OutcomeReads(v) }
