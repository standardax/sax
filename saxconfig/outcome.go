package saxconfig

import (
	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
)

// What a task outcome's assertion reads (verdict.Assertion.Reads), strongest first: only
// ReadsProgramOutput counts as the outcome checked.
const (
	ReadsProgramOutput = "program_output" // a command's output, a file's content or field
	ReadsResponse      = "response"       // what the vendor answered the agent's requests in the session
	ReadsReply         = "reply"          // the agent's replies
	ReadsOther         = "other"          // anything else (which files were edited, pages read, ...)
)

// readsRank orders the classes: a higher one is stronger evidence of the outcome.
var readsRank = map[string]int{"": 0, ReadsOther: 1, ReadsReply: 2, ReadsResponse: 3, ReadsProgramOutput: 4}

func strongest(a, b string) string {
	if readsRank[b] > readsRank[a] {
		return b
	}
	return a
}

func weakest(a, b string) string {
	if readsRank[b] < readsRank[a] {
		return b
	}
	return a
}

// OutcomeGroup is the group (sax.T.Run) every assertion of a task outcome sits in.
const OutcomeGroup = "outcome"

// OutcomeAppliedName names the requirement a task outcome adds when none of its deciding
// assertions applied to a run: the outcome wasn't tested, so the run doesn't pass.
const OutcomeAppliedName = "the task's outcome check applied"

// TaskOutcome is a vendor.json task's outcome check (tasks[].outcome), compiled.
type TaskOutcome struct {
	body []stmtB
	// Reads are the classes of its deciding require and never statements, strongest first, each once.
	Reads []string
}

// Check runs the outcome's checks on r in t, in the group OutcomeGroup, each assertion's Reads
// set. advise makes every assertion only advise (another check decides the task); otherwise, when
// no deciding assertion applied (a When arm not taken), a deciding requirement named
// OutcomeAppliedName fails the run.
func (o *TaskOutcome) Check(t *sax.T, r *sax.Record, advise bool) {
	t.Run(OutcomeGroup, func(t *sax.T) {
		applied := 0
		runAll(t, env{r: r, outcome: &outcomeRun{advise: advise, applied: &applied}}, o.body)
		if !advise && applied == 0 {
			t.Require(sax.Custom(OutcomeAppliedName, func(*sax.Record) bool { return false }).As(OutcomeAppliedName))
		}
	})
}

// outcomeRun is a task outcome's state while its checks run.
type outcomeRun struct {
	advise  bool
	applied *int // deciding assertions that applied
}

// outcomeKinds are the forms a task's outcome can't use: what a vendor.json task has no source
// for (grading commands, inboxes, setup state, drive variables), and judges (not yet in tasks).
var outcomeKinds = map[string]string{
	"graded":          "a task has no grading commands",
	"graded_requests": "a task has no grading commands",
	"emails":          "a task has no inboxes",
	"inbox":           "a task has no inboxes",
	"state":           "a task has no setup steps",
	"in_state":        "a task has no setup steps",
	"var":             "a task's drive has no variables",
	"judge":           "a task's outcome is checked in code: read what the program printed or wrote",
	"hook":            "sax-check runs no suite Go",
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
	o := l.compileOutcome(root)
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

func (l *loader) compileOutcome(n *node) *TaskOutcome {
	if !l.object(n, "outcome") {
		return nil
	}
	ck := n.get("checks")
	if ck == nil {
		l.bad(n.path, `an outcome needs "checks": what the delivered program must print or write`)
		return nil
	}
	l.sc = &scope{defs: []map[string]*node{{}}}
	defer func() { l.sc = nil }()
	if d := n.get("define"); d != nil {
		if d.kind != 'o' {
			l.bad(d.path, "want an object of named definitions, not %s", d.what())
		} else {
			for _, k := range d.keys {
				l.sc.defs[0][k] = d.obj[k]
			}
		}
	}
	l.oc = &outcomeCompile{class: map[*node]string{}, combo: map[*node]combo{}, alias: map[*node]*node{}, role: map[*node]sax.Role{}}
	defer func() { l.oc = nil }()
	l.lintChecks(ck)
	body := l.statements(ck)
	if len(l.problems) > 0 {
		return nil
	}
	o := &TaskOutcome{body: body}
	for _, r := range l.oc.decides {
		if !contains(o.Reads, r) {
			o.Reads = append(o.Reads, r)
		}
	}
	for i := 1; i < len(o.Reads); i++ { // strongest first
		for j := i; j > 0 && readsRank[o.Reads[j]] > readsRank[o.Reads[j-1]]; j-- {
			o.Reads[j], o.Reads[j-1] = o.Reads[j-1], o.Reads[j]
		}
	}
	if len(o.Reads) == 0 || o.Reads[0] != ReadsProgramOutput {
		l.bad(ck.path, "an outcome decides on what the delivered program printed or wrote: give it a deciding require or never "+
			`reading a command's output ({"commands": ..., "output": ...}) or a file's content or field; the agent's replies and the API's answers can sit beside, never alone`)
		return nil
	}
	// It must fail a run that did nothing, as a config suite's Check must.
	v := saxhook.Case(sax.Case{ID: "outcome", Check: func(t *sax.T, r *sax.Record) { o.Check(t, r, false) }}, nil).
		Judge(func(*sax.Fake) {}, nil)
	if v.Passed() {
		l.bad(ck.path, "the outcome passes a run that did nothing (no command, no file): add a require that the program printed or wrote its answer")
		return nil
	}
	return o
}

// outcomeCompile is what compiling a task outcome learns about its assertions: each leaf
// assertion's class (what it reads), each combinator's parts, defines an assertion names, and roles.
type outcomeCompile struct {
	reads   string // the class of what the assertion being compiled reads so far
	filter  int    // >0 inside a filter: a selector there narrows, it isn't what's read
	class   map[*node]string
	combo   map[*node]combo
	alias   map[*node]*node
	role    map[*node]sax.Role
	decides []string // the classes of deciding statements, as compiled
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
	}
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
	if kind == "commands" && k == "output" || kind == "files" && (k == "content" || k == "field") {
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
	decides := l.oc.roleOf(v) != sax.Advise
	if decides {
		l.oc.decides = append(l.oc.decides, class)
	}
	return func(t *sax.T, e env) {
		x := a(e)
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
	why, ok := outcomeKinds[kind]
	if !ok {
		if kind == "file" { // a value read from a file the program wrote
			l.oc.note(ReadsProgramOutput)
		}
		return false
	}
	l.bad(at, "%q isn't available in a task's outcome: %s", kind, why)
	return true
}

// OutcomeReads is the strongest class the applied, deciding assertions of a task outcome read in
// a verdict, "" when none applied.
func OutcomeReads(v verdict.Run) string {
	out := ""
	for _, a := range v.Assertions {
		if len(a.Group) == 0 || a.Group[0] != OutcomeGroup || !a.Applied || !a.Decides() || a.Reads == "" {
			continue
		}
		out = strongest(out, a.Reads)
	}
	return out
}
