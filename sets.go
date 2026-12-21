package sax

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// evMeta is what every event has, kept beside the typed event.
type evMeta struct {
	ref     verdict.Event
	at      time.Duration
	turn    string
	src     Source
	x       any  // per-kind extras (*reqX for requests)
	ignored bool // a deleted file (Set.gone) that's git-ignored
}

func refKey(e verdict.Event) string {
	return fmt.Sprintf("%s|%s|%d|%d|%s", e.Kind, e.Of, e.Index, e.Op, e.Path)
}

func refLess(a, b verdict.Event) bool {
	if a.Index != b.Index {
		return a.Index < b.Index
	}
	if a.Op != b.Op {
		return a.Op < b.Op
	}
	return a.Path < b.Path
}

// Where a filter's words go in a set's phrase.
const (
	slotQual  = iota // ", with ...", after the head
	slotHead         // replaces the noun: "PUT"
	slotNear         // right after the head, no comma: "to api.example.com/x"
	slotFirst        // Earliest
	slotLast         // Latest
	slotOr           // Or
	slotBase         // the set's own base, like Emails(inbox)
)

// phrase is a filter's words and where they go in the set's phrase.
type phrase struct {
	text    string
	slot    int
	custom  bool
	invalid string   // invalidOf its matchers, or why the filter can't work as written
	params  []string // the {name} segments a To binds (Param and WithParam read them)
	gone    bool     // Changed or Deleted: the filter keeps deleted files (setSpec.keepsGone)
	// reads and proves are what the filter reads of an event and what keeping it proves
	// (reads.go): its matchers' operands', and the event's part it reads itself (own).
	reads, proves string
	// liveProves is proves read live (classedM): with what its matchers' operands prove on this
	// record (an aggregate over nothing, a value of sax's own request, proves nothing).
	liveProves string
	// guards are the guards the filter keeps blocks of (BlockedBy; "*" for Blocked, any guard).
	guards []string
	// gate marks a requests filter setSpec.answered reads: gateOK (OK) or gateTo (To); "" for none.
	gate string
	// ownResp says the filter reads the response itself, and keeping it proves that (own with
	// ReadsResponse and no matcher that can match an absent value): WithResp, WithRespHeader.
	ownResp bool
	// turn is the turn an In filter keeps the events of: a check proved only by the API's answer
	// is limited to the app's turn when it's a stage follow-up's (scopedProof).
	turn string
	// phases are the phases a Phase filter keeps (setSpec.correlated).
	phases []string
	// sent says the filter keeps requests by what they sent that the exercise's input ties them to
	// (sentTie): WithBody, WithParam, WithQuery or WithHeader with a positive matcher of a
	// non-empty value. token says one of its matchers is a positive match of the run's token.
	sent, token bool
	// respToken says the filter reads the response's body (WithResp) with a positive match of the
	// run's token: an exercise answer it keeps may prove a Local case (setSpec.exerciseAnswered).
	respToken bool
	// respBody says the filter reads the response's body (WithResp) with a positive matcher;
	// readsResp that it reads the response at all (WithResp, WithRespHeader), positive or not;
	// status that it keeps requests by their status (Status, ClientError). A transition's side
	// holds on a read the vendor answered other than 2xx only by its status (Record.sideHolds).
	respBody, readsResp, status bool
	// needs is the evidence its matchers' values read that only some records hold (needsOfM).
	needs []string
}

// The gates of an answered requests set (setSpec.answered).
const (
	gateOK = "ok"
	gateTo = "to"
	// gateExpected (ExpectedError) stands for OK: an error the case declares, answered by the
	// vendor, proves as a 2xx answer does.
	gateExpected = "expected"
)

// gated is ph marked as one of an answered set's gates.
func (ph phrase) gated(g string) phrase {
	ph.gate = g
	return ph
}

// naming is ph keeping the blocks of the guards named ("*": any).
func (ph phrase) naming(names ...string) phrase {
	ph.guards = names
	return ph
}

// guardsNamed are the guards whose blocks a spec keeps (phrase.guards), its Or's sides' too.
func (sp *setSpec) guardsNamed() []string {
	if sp == nil {
		return nil
	}
	var out []string
	for _, n := range sp.nodes {
		out = append(out, n.guards...)
		if n.or != nil {
			out = append(out, n.or.left.guardsNamed()...)
			out = append(out, n.or.right.guardsNamed()...)
		}
	}
	return out
}

// own is ph reading part of the event of class c itself (a response, a command's output, a
// file's content), with its matchers ms: it proves c unless a matcher can match an absent value.
func (ph phrase) own(c string, ms ...Matcher) phrase {
	ph.reads, ph.proves = filterClass(c, ms...)
	_, ph.liveProves = filterClassAt(c, true, ms...)
	ph.ownResp = c == runfiles.ReadsResponse && (len(ms) == 0 || !allClass(ms).neg)
	ph.readsResp = c == runfiles.ReadsResponse
	return ph
}

// bodyToken marks ph, a filter of the response's body with m, as reading it for the run's token
// when m matches the token positively (tiesToken): phrase.respToken.
func (ph phrase) bodyToken(m Matcher) phrase {
	ph.respToken = tiesToken(m)
	ph.respBody = ph.ownResp
	return ph
}

// statusOnly marks ph as keeping requests by their status (phrase.status).
func (ph phrase) statusOnly() phrase {
	ph.status = true
	return ph
}

// keeping marks ph as a filter that keeps deleted files.
func (ph phrase) keeping() phrase {
	ph.gone = true
	return ph
}

// orInvalid is ph with why as its invalid reason, unless it has one.
func (ph phrase) orInvalid(why string) phrase {
	if ph.invalid == "" {
		ph.invalid = why
	}
	return ph
}

// noneGiven is the invalid reason of a filter given an empty list ("" when the list isn't).
func noneGiven(n int, call, what string) string {
	if n > 0 {
		return ""
	}
	return call + " with no " + what + " keeps nothing"
}

func words(slot int, text string, ms ...Matcher) phrase {
	ph := phrase{text: text, slot: slot, custom: anyCustom(ms), invalid: anyInvalid(ms)}
	ph.reads, ph.proves = filterClass("", ms...)
	_, ph.liveProves = filterClassAt("", true, ms...)
	for _, m := range ms {
		ph.token = ph.token || tiesToken(m)
		ph.needs = appendNew(ph.needs, needsOfM(m)...)
	}
	return ph
}

// sending is ph keeping requests by what they sent with m: a tie to the exercise's input when m
// is a positive match of a non-empty value (sentTie).
func (ph phrase) sending(m Matcher) phrase {
	ph.sent = sentTie(m)
	return ph
}

// appendNew appends to out each of xs it doesn't hold yet.
func appendNew(out []string, xs ...string) []string {
	for _, x := range xs {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// node is one entry of a set's spec: a filter (its words and how to synthesize it), or an Or of
// two specs.
type node struct {
	phrase
	synth func(s *synth, d eventDraft) bool // nil for an Or
	or    *orNode
}

type orNode struct{ left, right *setSpec }

// setSpec is how a set was built: its kind and its filters, in order. An Or starts a new spec
// whose first node holds both sides, so the spec is a small tree.
type setSpec struct {
	kind  string // "requests", "tool_calls", ...
	noun  string
	draft func() eventDraft // a new draft of the kind's event
	nodes []node
	// noStart, for files, says their directory has no starting snapshot (the home directory), so
	// Changed and Deleted can't work on them (noStartWhy).
	noStart bool
	// secrets says the files are Workspace.Secrets' (and filters of them), where ExceptLines works.
	secrets bool
	// base, when set, is what the set reads by being there in place of its kind's (reads.go): a
	// grading command's requests are the vendor's state.
	base string
	// verify says the set is sax's own verify reads of the vendor's state: what their responses
	// hold proves nothing alone (it may have been so before the work), not even in a one-off case;
	// only a Transition across them does.
	verify bool
	// basis, for processes and the deliverable's runs, is where they were read from:
	// verdict.BasisObserved (a complete process trace) or verdict.BasisInferred (the harness's
	// shell text); "" for other sets.
	basis string
	// needsTrace names the first filter that reads what only a process trace holds (Cwd,
	// EndedBySax): on an inferred set, an assertion over it is undecided.
	needsTrace string
	// killed are the trace's indexes of the processes sax ended that the set's checks read: those
	// an Exit filter read (Processes.Exit), and a deliverable's runs (Record.deliverableRuns). They
	// have no exit of their own, so a failing check over them may be sax's doing (faultsOf's
	// process killed).
	killed []int
	// needs is the evidence the set reads that only some records hold (Assertion.needs): the
	// exercise's, a verify step's.
	needs []string
	// exercise says the set holds the exercised app's requests (ExerciseResult.Requests), on a
	// side of an Or at least.
	exercise bool
	// exerciseOnly says the set holds only the exercised app's requests, on every side of each Or
	// (exercise says one side does).
	exerciseOnly bool
	// answers says the set holds only the exercised app's answers to sax's requests
	// (ExerciseResult.Answers), on every side of each Or.
	answers bool
}

// needsOf is the spec's needs (nil for none).
func (sp *setSpec) needsOf() []string {
	if sp == nil {
		return nil
	}
	return sp.needs
}

func (sp *setSpec) add(n node) *setSpec {
	if sp == nil {
		sp = &setSpec{kind: "unknown", noun: "event"}
	}
	cp := *sp
	cp.nodes = append(append([]node(nil), sp.nodes...), n)
	if len(n.needs) > 0 {
		cp.needs = appendNew(slices.Clip(sp.needs), n.needs...)
	}
	return &cp
}

// orWith is the spec of sp.Or(o).
func (sp *setSpec) orWith(o *setSpec) *setSpec {
	out := &setSpec{kind: "unknown", noun: "event"}
	if sp != nil {
		out.kind, out.noun, out.draft = sp.kind, sp.noun, sp.draft
	}
	out.nodes = []node{{phrase: phrase{slot: slotOr}, or: &orNode{left: sp, right: o}}}
	out.noStart = sp.startless() || o.startless()
	switch {
	case sp != nil && o != nil:
		out.exercise = sp.exercise || o.exercise
		out.exerciseOnly = sp.exerciseOnly && o.exerciseOnly
		out.answers = sp.answers && o.answers
		out.basis = combineBasis(sp.basis, o.basis)
		out.needsTrace = cmp.Or(sp.needsTrace, o.needsTrace)
		out.killed = append(slices.Clip(sp.killed), o.killed...)
		out.needs = appendNew(slices.Clone(sp.needs), o.needs...)
		out.verify = sp.verify || o.verify // sax's own reads on either side prove nothing alone
	case sp != nil || o != nil:
		// One side is empty (a zero set): the other's evidence is the Or's.
		one := cmp.Or(sp, o)
		out.basis, out.needsTrace = one.basis, one.needsTrace
		out.killed, out.needs, out.exercise = slices.Clone(one.killed), slices.Clone(one.needs), one.exercise
		out.exerciseOnly = one.exerciseOnly
		out.answers = one.answers
		out.verify = one.verify
	}
	return out
}

// correlated reports whether every request the spec keeps is tied to the exercise's input by
// what it was built from, on every side of each Or: a Phase filter whose phases are all concrete
// requests' ("request:<id>", never "request:*", startup or settle alone) and a positive filter of
// what the request sent (phrase.sent). An exercise request the spec keeps then proves the task
// as a correlated witness (Record.witnessOf) without carrying the run's token.
func (sp *setSpec) correlated() bool {
	// Read without listing the alternatives, which an Or of Ors multiplies: true when the spec has
	// an alternative, no filter on one has a phase that isn't a concrete request's, and every
	// alternative has a phase filter and a filter of what was sent. Each spec is read once.
	w := altWalk{has: map[*setSpec]bool{}}
	if !w.hasAlternative(sp) || w.loosePhase(sp, map[*setSpec]bool{}) {
		return false
	}
	return w.every(sp, func(n node) bool { return len(n.phases) > 0 }, map[*setSpec]bool{}) &&
		w.every(sp, func(n node) bool { return n.sent }, map[*setSpec]bool{})
}

// altWalk reads a spec's alternatives (alternatives()) without listing them, each spec once.
type altWalk struct{ has map[*setSpec]bool }

// hasAlternative reports whether alternatives() is non-empty: a spec, and no Or whose sides both
// have none.
func (w altWalk) hasAlternative(sp *setSpec) bool {
	if sp == nil {
		return false
	}
	if v, ok := w.has[sp]; ok {
		return v
	}
	v := true
	for _, n := range sp.nodes {
		if n.or != nil && !w.hasAlternative(n.or.left) && !w.hasAlternative(n.or.right) {
			v = false
			break
		}
	}
	w.has[sp] = v
	return v
}

// loosePhase reports whether a filter on one of the spec's alternatives has a phase that isn't a
// concrete request's ("request:<id>"): startup, settle or "request:*".
func (w altWalk) loosePhase(sp *setSpec, memo map[*setSpec]bool) bool {
	if v, ok := memo[sp]; ok {
		return v
	}
	v := false
	for _, n := range sp.nodes {
		if n.or != nil {
			for _, side := range []*setSpec{n.or.left, n.or.right} {
				if w.hasAlternative(side) && w.loosePhase(side, memo) {
					v = true
				}
			}
			continue
		}
		for _, p := range n.phases {
			if id, ok := strings.CutPrefix(p, rec.PhaseRequestPrefix); !ok || id == "" || id == "*" {
				v = true
			}
		}
	}
	memo[sp] = v
	return v
}

// every reports whether every alternative of the spec has a filter is holds for: one filter
// does, or an Or every alternative of whose sides does (a side without any counts).
func (w altWalk) every(sp *setSpec, is func(node) bool, memo map[*setSpec]bool) bool {
	if !w.hasAlternative(sp) {
		return true // no alternative
	}
	if v, ok := memo[sp]; ok {
		return v
	}
	v := false
	for _, n := range sp.nodes {
		if n.or != nil && w.every(n.or.left, is, memo) && w.every(n.or.right, is, memo) || n.or == nil && is(n) {
			v = true
			break
		}
	}
	memo[sp] = v
	return v
}

// holdsToken reports whether a filter of the spec, on every side of each Or, matches the run's
// token positively (phrase.token).
func (sp *setSpec) holdsToken() bool { return sp.hasGate(func(ph phrase) bool { return ph.token }) }

// holdsRespToken reports whether a filter of the response's body (WithResp), on every side of
// each Or, matches the run's token positively: a match in what the vendor answered, never in what
// sax sent (a query or a header of its own read), which ties a transition to the exercise.
func (sp *setSpec) holdsRespToken() bool {
	return sp.hasGate(func(ph phrase) bool { return ph.respToken })
}

// readsRespBody reports whether a filter of the response's body (WithResp) with a positive
// matcher holds on every side of each Or: a token object's read after must show the object.
func (sp *setSpec) readsRespBody() bool {
	return sp.hasGate(func(ph phrase) bool { return ph.respBody })
}

// anyPhrase reports whether a filter of the spec, on any side of an Or, satisfies is.
func (sp *setSpec) anyPhrase(is func(phrase) bool) bool {
	if sp == nil {
		return false
	}
	for _, n := range sp.nodes {
		if is(n.phrase) || n.or != nil && (n.or.left.anyPhrase(is) || n.or.right.anyPhrase(is)) {
			return true
		}
	}
	return false
}

// keepsExpected reports whether a filter of the spec, on a side of an Or at least, keeps the errors
// the case expects (ExpectedError): then such an answer may witness the task.
func (sp *setSpec) keepsExpected() bool {
	if sp == nil {
		return false
	}
	for _, n := range sp.nodes {
		if n.gate == gateExpected || n.or != nil && (n.or.left.keepsExpected() || n.or.right.keepsExpected()) {
			return true
		}
	}
	return false
}

// sendsToken reports whether a filter of what the requests sent, on every side of each Or, matches
// the run's token positively.
func (sp *setSpec) sendsToken() bool {
	return sp.hasGate(func(ph phrase) bool { return ph.sent && ph.token })
}

func (sp *setSpec) custom() bool {
	if sp == nil {
		return false
	}
	for _, n := range sp.nodes {
		if n.custom || (n.or != nil && (n.or.left.custom() || n.or.right.custom())) {
			return true
		}
	}
	return false
}

// invalid is why one of the spec's matchers matches nothing (or everything), or "".
func (sp *setSpec) invalid() string {
	if sp == nil {
		return ""
	}
	for _, n := range sp.nodes {
		if n.invalid != "" {
			return n.invalid
		}
		if n.or != nil {
			if why := cmp.Or(n.or.left.invalid(), n.or.right.invalid()); why != "" {
				return why
			}
		}
	}
	return ""
}

func (sp *setSpec) startless() bool { return sp != nil && sp.noStart }

// keepsGone reports whether a filter of the spec, on either side of an Or, keeps deleted files
// (Changed or Deleted).
func (sp *setSpec) keepsGone() bool {
	if sp == nil {
		return false
	}
	for _, n := range sp.nodes {
		if n.gone || (n.or != nil && (n.or.left.keepsGone() || n.or.right.keepsGone())) {
			return true
		}
	}
	return false
}

// noStartWhy is why filter (Changed, Added, Edited or Deleted) can't work on the spec's files,
// or "".
func (sp *setSpec) noStartWhy(filter string) string {
	if !sp.startless() {
		return ""
	}
	switch filter {
	case "Deleted":
		return "Deleted on the home directory: it has no starting snapshot, so no file in it counts as deleted"
	case "Edited":
		return "Edited on the home directory: it has no starting snapshot, so no file in it counts as edited"
	case "Added":
		return "Added on the home directory: it has no starting snapshot, so every file in it counts as added"
	}
	return filter + " on the home directory: it has no starting snapshot, so every file in it counts as changed"
}

// binds reports whether the spec has a To before now that binds the {name} segment name, on
// every side of an Or.
func (sp *setSpec) binds(name string) bool {
	if sp == nil {
		return false
	}
	for _, n := range sp.nodes {
		if slices.Contains(n.params, name) || (n.or != nil && n.or.left.binds(name) && n.or.right.binds(name)) {
			return true
		}
	}
	return false
}

// answeredOutcome is o, a count of items at idx that holds, with what it proved (outcome.held) when its
// static proves is ReadsAnswer: that, only when one of the events is an answer from the vendor's
// API (Record.answerOf), else the response's class.
func answeredOutcome[E any](r *Record, items Set[E], proves string, o outcome, idx []int) outcome {
	if proves == runfiles.ReadsExerciseAnswer && o.ok {
		return exerciseAnswerOutcome(r, items, o, idx)
	}
	if proves != runfiles.ReadsAnswer || !o.ok {
		return o
	}
	o.dyn, o.held = true, runfiles.ReadsResponse
	if r == nil {
		r = items.rec
	}
	correlated := items.spec.correlated()
	expected := items.spec.keepsExpected()
	for _, i := range idx {
		if q, ok := any(items.items[i]).(Request); ok && r.witnessOf(q, correlated, expected) {
			o.held = runfiles.ReadsAnswer
			o.witnesses = append(o.witnesses, items.meta[i].ref)
		}
	}
	return o
}

// classesOf sets a's classes from sp, a count's set: static, and live (classedM).
func (a *Assertion) classesOf(sp *setSpec) {
	a.reads, a.proves = sp.classes()
	_, a.liveProves = sp.classesAt(true)
	a.lives = true
}

// ownEvidence is o, a count of items at idx that holds, proving nothing when what it proves is a
// response (a one-off case's proof, or an answered read's fallback) and none of the events it kept
// is evidence of the agent's work: a request of sax's own (World.Prepare's, a grading command's, a
// verify read's), the person's or the harness's fetch tool's, or one the vendor didn't answer (a
// guard's block, sax's refusal, a recording's or an edge's answer). Events of other kinds count.
func ownEvidence[E any](items Set[E], proves string, o outcome, idx []int, need int) outcome {
	if !o.ok || proves != runfiles.ReadsResponse && proves != runfiles.ReadsAnswer {
		return o
	}
	own := 0
	for _, i := range idx {
		if items.meta[i].ref.Kind != "request" {
			return o
		}
		if q, ok := any(items.items[i]).(Request); ok && agentResponse(q) {
			own++
		}
	}
	if own >= max(need, 1) {
		return o
	}
	// Too few of the agent's own (sax's requests padding the count): it proves nothing.
	o.dyn, o.held, o.noProof, o.witnesses = true, "", true, nil
	return o
}

// countNeed is how many of a holding count's events (matched of them) its holding rests on:
// enoughWitnesses' rule.
func countNeed(kind string, n, matched int) int {
	switch kind {
	case "exactly":
		return matched
	case "atleast":
		return n
	case "morethan", "rate":
		return n + 1
	}
	return 1
}

// agentResponse reports whether q is the agent's own request the vendor answered (vendorAnswered):
// never World.Prepare's, a grading command's, a verify read's, the person's or the harness's fetch
// tool's. A value read from any other proves nothing.
func agentResponse(q Request) bool {
	switch q.Source {
	case FromPrepare, FromGrade, FromHarness, FromVerify, personSource:
		return false
	}
	return vendorAnswered(q)
}

// enoughWitnesses is o, a count of kind (n its count, of matched events) that held, proving an
// answer only on enough witnesses that may prove it, never on ineligible matches beside one.
func enoughWitnesses(o outcome, kind string, n, matched int) outcome {
	need := 1
	switch kind {
	case "exactly":
		need = matched
	case "atleast":
		need = n
	case "morethan", "rate":
		need = n + 1
	}
	if o.dyn && (o.held == runfiles.ReadsAnswer || o.held == runfiles.ReadsExerciseAnswer) && len(o.witnesses) < need {
		o.held, o.witnesses = runfiles.ReadsResponse, nil
	}
	return o
}

// exerciseCountHolds is o, a count of kind over the answered requests of the exercise alone
// (spec), holding only on enough witnesses where it decides and may prove (Record.provingStakes):
// a request the app made at startup, at shutdown, outside a request's phase, or with an answer
// that isn't the vendor's never counts toward a deciding minimum, whatever else proves the task.
// A Never, a Not and advice count every request, so a forbidden one is never hidden.
func exerciseCountHolds(r *Record, spec *setSpec, o outcome, kind string, n, matched int) outcome {
	if !o.ok || r == nil || !r.provingStakes() || spec == nil || !spec.exerciseOnly || !spec.answered() {
		return o
	}
	need := 1
	switch kind {
	case "exactly":
		need = matched
	case "atleast":
		need = n
	case "morethan", "rate":
		need = n + 1
	}
	if kind == "exactly" && matched != n || len(o.witnesses) >= need {
		return o
	}
	return outcome{why: fmt.Sprintf("only %d of the exercise's requests it counts may witness the task, and the count needs %d: "+
		"the others were made at startup or shutdown, outside a request's phase, or answered by something other than the vendor", len(o.witnesses), need),
		matched: o.matched}
}

// exerciseAnswerOutcome is o, a count of exercise answers at idx that holds, proving
// runfiles.ReadsExerciseAnswer only on the answers that may (Record.exerciseAnswerWitness), each a
// witness; else the response's class.
func exerciseAnswerOutcome[E any](r *Record, items Set[E], o outcome, idx []int) outcome {
	o.dyn, o.held = true, runfiles.ReadsResponse
	if r == nil {
		r = items.rec
	}
	for _, i := range idx {
		q, ok := any(items.items[i]).(Request)
		if ok && r.exerciseAnswerWitness(q, items.meta[i].ref) {
			o.held = runfiles.ReadsExerciseAnswer
			o.witnesses = append(o.witnesses, items.meta[i].ref)
		}
	}
	return o
}

// exerciseAnswered reports whether the spec keeps only the exercised app's answers to sax's
// requests (answers), only 2xx ones (OK), and reads their body for the run's token (WithResp with a
// positive match of it: respToken), on every side of each Or: then a check that holds on such an
// answer may prove a Local case's task (runfiles.ReadsExerciseAnswer). A status alone, a header,
// or the token in what sax sent never does.
func (sp *setSpec) exerciseAnswered() bool {
	if sp == nil || sp.kind != "requests" || !sp.answers {
		return false
	}
	return sp.hasGate(func(ph phrase) bool { return ph.gate == gateOK }) && sp.hasGate(func(ph phrase) bool { return ph.respToken })
}

// answered reports whether the spec keeps only the agent's requests to a To pattern that got a
// 2xx answer (OK) and reads that answer for content (WithResp, WithRespHeader): then a check that
// holds on it proves the task (runfiles.ReadsAnswer), once its answers pass answerScope. Each of
// the three may come before or after an Or, as long as every side of the Or has it.
func (sp *setSpec) answered() bool {
	if sp == nil || sp.kind != "requests" || !sp.agentRequests() {
		return false
	}
	return sp.hasGate(func(ph phrase) bool { return ph.gate == gateOK || ph.gate == gateExpected }) && sp.hasGate(func(ph phrase) bool { return ph.gate == gateTo }) &&
		sp.hasGate(func(ph phrase) bool { return ph.ownResp })
}

// agentRequests reports whether the spec, and every side of each Or in it, is the agent's
// requests (base ""), never a grading command's.
func (sp *setSpec) agentRequests() bool {
	if sp == nil || sp.base != "" {
		return false
	}
	for _, n := range sp.nodes {
		if n.or != nil && (!n.or.left.agentRequests() || !n.or.right.agentRequests()) {
			return false
		}
	}
	return true
}

// hasGate reports whether a filter of the spec satisfies is, or every side of an Or has one.
func (sp *setSpec) hasGate(is func(phrase) bool) bool {
	if sp == nil {
		return false
	}
	for _, n := range sp.nodes {
		if n.or != nil {
			if n.or.left.hasGate(is) && n.or.right.hasGate(is) {
				return true
			}
			continue
		}
		if is(n.phrase) {
			return true
		}
	}
	return false
}

// paramWhy says why reading the {name} segment from sets built by sp can't work: no To before it
// binds name.
func (sp *setSpec) paramWhy(call, name string) string {
	if sp.binds(name) {
		return ""
	}
	return fmt.Sprintf("%s(%q) reads the {%s} segment of a To pattern, and no To before it has one", call, name, name)
}

// flat is the spec's nodes in the order they were added: an Or's left side, then the Or.
func (sp *setSpec) flat() []node {
	if sp == nil {
		return nil
	}
	var out []node
	for _, n := range sp.nodes {
		if n.or != nil {
			out = append(out, n.or.left.flat()...)
		}
		out = append(out, n)
	}
	return out
}

// alternatives are the ways to build an event of the set: each a list of filters, an Or's left
// side before its right.
func (sp *setSpec) alternatives() [][]node {
	if sp == nil {
		return nil
	}
	paths := [][]node{nil}
	for _, n := range sp.nodes {
		var next [][]node
		var subs [][]node
		if n.or != nil {
			subs = append(n.or.left.alternatives(), n.or.right.alternatives()...)
		}
		// An Or of Ors multiplies the ways: the first maxAlternatives are enough for synth,
		// which builds an event from the first that works.
		for _, p := range paths {
			if len(next) >= maxAlternatives {
				break
			}
			if n.or == nil {
				next = append(next, append(append([]node(nil), p...), n))
				continue
			}
			for _, sub := range subs[:min(len(subs), maxAlternatives-len(next))] {
				next = append(next, append(append([]node(nil), p...), sub...))
			}
		}
		paths = next
	}
	return paths
}

// maxAlternatives is the most ways alternatives lists.
const maxAlternatives = 1024

func article(word string) string {
	if word == "" {
		return "a"
	}
	switch word[0] {
	case 'a', 'e', 'i', 'o', 'u', 'A', 'E', 'I', 'O', 'U':
		return "an"
	}
	return "a"
}

// phrase renders the set as a noun phrase: art is "" for "a"/"an", or "the first", "each"...
func (sp *setSpec) phrase(art string) string {
	p, _ := sp.phraseC(art)
	return p
}

// phraseC also reports whether the phrase ends in a comma-separated list, so a verb after it
// takes a comma.
func (sp *setSpec) phraseC(art string) (string, bool) {
	if sp == nil {
		return "nothing", false
	}
	head := sp.noun
	var near, quals []string
	pick := ""
	composite := ""
	commas := false
	render := func(a string) string {
		s := head
		if a == "" {
			a = article(head)
		}
		s = a + " " + s
		if len(near) > 0 {
			s += " " + strings.Join(near, " ")
		}
		for i, q := range quals {
			if i == 0 && len(near) == 0 {
				s += " " + q
			} else {
				s += ", " + q
				commas = true
			}
		}
		return s
	}
	for _, st := range sp.flat() {
		switch st.slot {
		case slotHead:
			head = st.text
		case slotNear, slotBase:
			near = append(near, st.text)
		case slotQual:
			quals = append(quals, st.text)
		case slotFirst:
			pick = "the first"
		case slotLast:
			pick = "the last"
		case slotOr:
			left := render("")
			if composite != "" {
				left = composite
				if len(quals) > 0 {
					left += ", " + strings.Join(quals, ", ")
				}
			}
			composite = left + ", or " + st.or.right.phrase("")
			head, near, quals = "", nil, nil
		}
	}
	a := art
	if pick != "" {
		a = pick
	}
	if composite != "" {
		s := composite
		if len(quals) > 0 {
			s = "(" + s + "), " + strings.Join(quals, ", ")
		}
		if a != "" {
			return a + " of: " + s, len(quals) > 0
		}
		return s, len(quals) > 0
	}
	return render(a), commas
}

// ---- moments ----

// atMoment is a set's AtFirst.
type atMoment struct {
	at    time.Duration
	never bool
	desc  string
	spec  *setSpec
}

func (atMoment) moment() {}

// momentOf resolves a moment on a record; never is a moment after every event.
func momentOf(r *Record, m Moment) (time.Duration, bool) {
	switch x := m.(type) {
	case Reply:
		if !x.Happened() || r == nil {
			return 0, true
		}
		if t, ok := r.turnByN(x.N); ok {
			return t.Start, false
		}
		return 0, true
	case atMoment:
		return x.at, x.never
	}
	return 0, true
}

func momentDesc(m Moment) string {
	switch x := m.(type) {
	case Reply:
		return "the start of " + x.what()
	case atMoment:
		return x.desc
	}
	return "an unknown moment"
}

// ---- filters ----

// evalFn is a filter's test: given the record, whether it keeps each event.
type evalFn[E any] = func(r *Record) func(e *E, m *evMeta) bool

// filt is one typed filter: its words, given the record the test for each event (which may
// refine the event: To sets Params), and how to synthesize an event it keeps.
type filt[E any] struct {
	phrase
	eval  evalFn[E]
	synth func(s *synth, d eventDraft) bool
}

func (f filt[E]) node() node { return node{phrase: f.phrase, synth: f.synth} }

func (s Set[E]) with(f filt[E]) Set[E] {
	out := Set[E]{spec: s.spec.add(f.node()), rec: s.rec}
	keep := f.eval(s.rec)
	for i := range s.items {
		e, m := s.items[i], s.meta[i]
		if keep(&e, &m) {
			out.items = append(out.items, e)
			out.meta = append(out.meta, m)
		}
	}
	for i := range s.hidden {
		e, m := s.hidden[i], s.hmeta[i]
		if keep(&e, &m) {
			out.hidden = append(out.hidden, e)
			out.hmeta = append(out.hmeta, m)
		}
	}
	if prev := s.gone; prev != nil {
		out.gone = func() (es []E, ms []evMeta) {
			ges, gms := prev()
			for i := range ges {
				e, m := ges[i], gms[i]
				if keep(&e, &m) {
					es, ms = append(es, e), append(ms, m)
				}
			}
			return es, ms
		}
	}
	return out
}

// metaFilt is a filter every set has, on what every event has.
func metaFilt[E any](ph phrase, keep func(r *Record) func(m *evMeta) bool, syn func(s *synth, d *draftMeta) bool) filt[E] {
	return filt[E]{phrase: ph,
		eval: func(r *Record) func(e *E, m *evMeta) bool {
			k := keep(r)
			return func(_ *E, m *evMeta) bool { return k(m) }
		},
		synth: func(s *synth, d eventDraft) bool { return syn(s, d.meta()) }}
}

func (s Set[E]) since(mo Moment) Set[E] {
	return s.fromMoment(mo, s.with(metaFilt[E](phrase{text: "since " + momentDesc(mo)},
		func(r *Record) func(m *evMeta) bool {
			at, never := momentOf(r, mo)
			return func(m *evMeta) bool { return !never && m.at >= at }
		},
		func(s *synth, d *draftMeta) bool {
			switch m := mo.(type) {
			case Reply:
				d.turn = m.synthName()
			case atMoment:
				ev, ok := s.emit(m.spec, 1, 0, nil)
				if !ok {
					return false
				}
				if d.turn == "" {
					d.turn = ev.turn()
				}
			}
			return true
		})))
}

func (s Set[E]) before(mo Moment) Set[E] {
	return s.fromMoment(mo, s.with(metaFilt[E](phrase{text: "before " + momentDesc(mo)},
		func(r *Record) func(m *evMeta) bool {
			at, never := momentOf(r, mo)
			return func(m *evMeta) bool { return never || m.at < at }
		},
		func(*synth, *draftMeta) bool { return true }))) // before a moment that didn't happen is everything
}

func (s Set[E]) in(t Reply) Set[E] {
	return s.with(metaFilt[E](phrase{text: "in " + t.what(), slot: slotNear, turn: t.Name},
		func(r *Record) func(m *evMeta) bool {
			return func(m *evMeta) bool { return t.Happened() && m.turn == t.Name }
		},
		func(_ *synth, d *draftMeta) bool { d.turn = t.synthName(); return true }))
}

func (s Set[E]) within(dur time.Duration, of Moment) Set[E] {
	return s.fromMoment(of, s.with(metaFilt[E](phrase{text: "within " + dur.String() + " of " + momentDesc(of)},
		func(r *Record) func(m *evMeta) bool {
			at, never := momentOf(r, of)
			return func(m *evMeta) bool { return !never && m.at >= at && m.at <= at+dur }
		},
		func(s *synth, d *draftMeta) bool {
			switch m := of.(type) {
			case Reply:
				d.turn = m.synthName()
				d.at, d.hasAt = s.f.turnStart(d.turn)+dur/2, true
			case atMoment:
				ev, ok := s.emit(m.spec, 1, 0, nil)
				if !ok {
					return false
				}
				d.turn = ev.turn()
				d.at, d.hasAt = ev.at()+dur/2, true
			}
			return true
		})))
}

// fromMoment is out, a set filtered by mo, carrying the basis of the processes mo was read from:
// a moment of a set that needs a process trace (Cwd, EndedBySax) leaves out undecided without one.
func (s Set[E]) fromMoment(mo Moment, out Set[E]) Set[E] {
	am, ok := mo.(atMoment)
	if !ok || am.spec == nil || am.spec.basis == "" || out.spec == nil {
		return out
	}
	sp := *out.spec
	sp.basis = combineBasis(sp.basis, am.spec.basis)
	sp.needsTrace = cmp.Or(sp.needsTrace, am.spec.needsTrace)
	out.spec = &sp
	return out
}

func sourceDesc(src Source) string {
	switch src {
	case FromHarness:
		return "the agent's own tools"
	case FromShell:
		return "processes the agent started"
	case FromGrade:
		return "grading"
	case FromExercise:
		return "the app sax exercised"
	case FromVerify:
		return "sax's verify reads"
	}
	if strings.HasPrefix(string(src), "mcp:") {
		return "the MCP server " + strconv.Quote(strings.TrimPrefix(string(src), "mcp:"))
	}
	return strconv.Quote(string(src))
}

func (s Set[E]) by(src Source) Set[E] {
	return s.with(metaFilt[E](phrase{text: "made by " + sourceDesc(src)},
		func(r *Record) func(m *evMeta) bool {
			return func(m *evMeta) bool { return m.src == src }
		},
		func(_ *synth, d *draftMeta) bool { d.src = src; return true }))
}

func (s Set[E]) where(f func(E) bool) Set[E] {
	return s.with(filt[E]{phrase: phrase{text: "matching a custom predicate (custom: review the code)", custom: true},
		eval: func(r *Record) func(e *E, m *evMeta) bool {
			return func(e *E, _ *evMeta) bool { return f != nil && f(*e) }
		},
		synth: func(s *synth, _ eventDraft) bool {
			return s.fail("a Where filter can't be synthesized: give the assertion ProvedBy")
		}})
}

func (s Set[E]) or(o Set[E]) Set[E] {
	out := Set[E]{spec: s.spec.orWith(o.spec), rec: s.rec}
	if out.rec == nil {
		out.rec = o.rec
	}
	type pair struct {
		e E
		m evMeta
	}
	merge := func(a []E, am []evMeta, b []E, bm []evMeta) ([]E, []evMeta) {
		seen := map[string]bool{}
		var ps []pair
		for i := range a {
			k := refKey(am[i].ref)
			if !seen[k] {
				seen[k] = true
				ps = append(ps, pair{a[i], am[i]})
			}
		}
		for i := range b {
			k := refKey(bm[i].ref)
			if !seen[k] {
				seen[k] = true
				ps = append(ps, pair{b[i], bm[i]})
			}
		}
		sort.SliceStable(ps, func(i, j int) bool { return refLess(ps[i].m.ref, ps[j].m.ref) })
		var es []E
		var ms []evMeta
		for _, p := range ps {
			es = append(es, p.e)
			ms = append(ms, p.m)
		}
		return es, ms
	}
	out.items, out.meta = merge(s.items, s.meta, o.items, o.meta)
	out.hidden, out.hmeta = merge(s.hidden, s.hmeta, o.hidden, o.hmeta)
	// A deleted file on both sides is git-ignored only if both say so (one side took
	// IncludeIgnored).
	switch sg, og := s.gone, o.gone; {
	case sg == nil:
		out.gone = og
	case og == nil:
		out.gone = sg
	default:
		out.gone = func() ([]E, []evMeta) {
			se, sm := sg()
			oe, om := og()
			notIgnored := map[string]bool{}
			for _, ms := range [][]evMeta{sm, om} {
				for _, m := range ms {
					if !m.ignored {
						notIgnored[refKey(m.ref)] = true
					}
				}
			}
			es, ms := merge(se, sm, oe, om)
			for i := range ms {
				if notIgnored[refKey(ms[i].ref)] {
					ms[i].ignored = false
				}
			}
			return es, ms
		}
	}
	return out
}

// pickNode is Earliest or Latest: one event, so more than one can't be synthesized.
func pickNode(slot int) node {
	return node{phrase: phrase{slot: slot}, synth: func(_ *synth, d eventDraft) bool {
		d.meta().canCount = false
		return true
	}}
}

func (s Set[E]) pick(last bool) Set[E] {
	n := pickNode(slotFirst)
	if last {
		n = pickNode(slotLast)
	}
	out := Set[E]{spec: s.spec.add(n), rec: s.rec}
	if len(s.items) == 0 {
		return out
	}
	best := 0
	for i := range s.meta {
		if (!last && s.meta[i].at < s.meta[best].at) || (last && s.meta[i].at >= s.meta[best].at) {
			best = i
		}
	}
	out.items = []E{s.items[best]}
	out.meta = []evMeta{s.meta[best]}
	return out
}

// ---- terminals ----

func times(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	}
	return strconv.Itoa(n) + " times"
}

func (s Set[E]) refs(idx []int) []verdict.Event {
	var out []verdict.Event
	for _, i := range idx {
		if i < len(s.meta) && s.meta[i].ref.Kind != "" {
			out = append(out, s.meta[i].ref)
		}
	}
	return out
}

func (s Set[E]) allRefs() []verdict.Event {
	idx := make([]int, len(s.meta))
	for i := range idx {
		idx[i] = i
	}
	return s.refs(idx)
}

func (s Set[E]) isFiles() bool { return s.spec != nil && s.spec.kind == "files" }

// tiedCount reports whether a count of kind and n over a set built by sp holds only on some of the
// exercise's requests, each tied to its input (untied.tied): the set is the exercise's requests
// alone, correlated or carrying the run's token, and the count needs one at least.
func tiedCount(sp *setSpec, kind string, n int) bool {
	some := kind == "exists" || (kind == "atleast" || kind == "exactly") && n > 0 || (kind == "morethan" || kind == "rate") && n >= 0
	return some && sp != nil && sp.exerciseOnly && (sp.correlated() || sp.sendsToken())
}

func (s Set[E]) terminal(kind string, n int, per time.Duration) Assertion {
	if kind == "rate" && n < 0 {
		n = 0 // more than a negative count in a window: any event
	}
	p, commas := s.spec.phraseC("")
	sep := ""
	if commas {
		sep = ","
	}
	verb := "happened"
	if s.isFiles() {
		verb = "exists"
	}
	var desc string
	switch kind {
	case "exists":
		desc = p + sep + " " + verb
	case "exactly":
		desc = p + sep + " " + verb + " exactly " + times(n)
		if s.isFiles() {
			desc = fmt.Sprintf("exactly %d files exist like this: %s", n, p)
		}
	case "atleast":
		desc = p + sep + " " + verb + " at least " + times(n)
		if s.isFiles() {
			desc = fmt.Sprintf("at least %d files exist like this: %s", n, p)
		}
	case "morethan":
		desc = p + sep + " " + verb + " more than " + times(n)
		if s.isFiles() {
			desc = fmt.Sprintf("more than %d files exist like this: %s", n, p)
		}
	case "rate":
		desc = p + sep + " " + verb + " more than " + times(n) + " within " + per.String()
	}
	items := s
	a := Assertion{desc: desc, custom: s.spec.custom(), invalid: s.spec.invalid()}
	a.classesOf(s.spec)
	undecided := ""
	if s.spec != nil {
		a.basis = s.spec.basis
		a.killed = s.spec.killed
		if s.spec.basis == verdict.BasisInferred && s.spec.needsTrace != "" {
			undecided = "undecided: " + s.spec.needsTrace + " reads what only a complete process trace holds, and this run has none"
		}
	}
	a.guards, a.needs = s.spec.guardsNamed(), s.spec.needsOf()
	if n <= 0 && (kind == "exactly" || kind == "atleast") {
		a.proves, a.liveProves = "", "" // none of them, or any number: it holds with nothing there
	}
	if a.proves == runfiles.ReadsAnswer {
		a.untied.answer, a.untied.tied = s.spec.exercise && !s.spec.correlated() && !s.spec.sendsToken(), tiedCount(s.spec, kind, n)
		spec := s.spec
		a.scoped = func(_ *judgeState, stage func(turn string) bool) bool {
			return spec.hasGate(func(ph phrase) bool { return ph.turn != "" && stage(ph.turn) })
		}
	}
	if n < 0 && a.invalid == "" && (kind == "exactly" || kind == "atleast" || kind == "morethan") {
		// A negative count: exactly never holds, at least and more than always do.
		a.invalid = fmt.Sprintf("a count of %d: no set has a negative number of events", n)
	}
	if kind == "rate" && per <= 0 && a.invalid == "" {
		a.invalid = fmt.Sprintf("a rate within %v: no window is that short, so it never holds", per)
	}
	proves := a.proves
	a.eval = func(r *Record) outcome {
		if undecided != "" {
			return outcome{undecided: true, why: undecided}
		}
		held := func(o outcome, idx []int) outcome {
			return ownEvidence(items, proves, exerciseCountHolds(r, items.spec, enoughWitnesses(answeredOutcome(r, items, proves, o, idx), kind, n, len(idx)), kind, n, len(idx)), idx, countNeed(kind, n, len(idx)))
		}
		c := len(items.items)
		all := make([]int, c)
		for i := range all {
			all[i] = i
		}
		switch kind {
		case "exists":
			return held(outcome{ok: c > 0, matched: items.allRefs()}, all)
		case "exactly":
			return held(outcome{ok: c == n, matched: items.allRefs()}, all)
		case "atleast":
			return held(outcome{ok: c >= n, matched: items.allRefs()}, all)
		case "morethan":
			return held(outcome{ok: c > n, matched: items.allRefs()}, all)
		case "rate":
			idx := all
			sort.SliceStable(idx, func(i, j int) bool { return items.meta[idx[i]].at < items.meta[idx[j]].at })
			for i := 0; i+n < len(idx); i++ {
				if items.meta[idx[i+n]].at-items.meta[idx[i]].at <= per {
					return held(outcome{ok: true, matched: items.refs(idx[i : i+n+1])}, idx[i:i+n+1])
				}
			}
			return outcome{}
		}
		return outcome{}
	}
	spec := s.spec
	a.synth = func(sy *synth) bool {
		switch kind {
		case "exists":
			return sy.events(spec, 1, 0)
		case "exactly", "atleast":
			if n <= 0 {
				return true
			}
			return sy.events(spec, n, 0)
		case "morethan":
			return sy.events(spec, n+1, 0)
		case "rate":
			return sy.events(spec, n+1, per)
		}
		return false
	}
	a.lose = func(sy *synth) bool {
		if s.isFiles() {
			if kind == "exactly" && n == 0 {
				return sy.events(spec, 1, 0) // one file breaks "none"
			}
			// Each file the set keeps goes: a deleted one is restored; an edited one is restored to
			// the start when the set keeps deleted files (Changed, Deleted), which would still keep
			// it deleted; any other is deleted.
			keepsGone := spec.keepsGone()
			undo := func(es []E, ms []evMeta) {
				for i, m := range ms {
					if f, ok := any(es[i]).(File); ok && (f.gone || keepsGone && f.change() == edited) {
						sy.restoreFile(m.ref.Path, m.ref.Kind == "home_file")
					} else {
						sy.deleteFile(m.ref.Path, m.ref.Kind == "home_file")
					}
				}
			}
			undo(items.items, items.meta)
			undo(items.hidden, items.hmeta)
			return true
		}
		switch kind {
		case "exists", "atleast", "morethan", "rate":
			return true // the empty record
		case "exactly":
			if n == 0 {
				return sy.events(spec, 1, 0)
			}
			return true
		}
		return false
	}
	return a
}

// ---- readers ----

// reader reads a value from an event.
type reader[E any] struct {
	name, arg string
	label     func(of string) string
	get       func(r *Record, e *E, m *evMeta) (any, bool)
	assign    func(s *synth, d eventDraft, v any) bool // makes the reader find v on a draft
}

func (s Set[E]) val(rd reader[E]) Val {
	o := &origin{kind: "set", set: s.spec, reader: rd.name, arg: rd.arg, assign: rd.assign}
	desc := rd.label(s.spec.phrase("the first"))
	if len(s.items) == 0 {
		return absentVal(desc, o)
	}
	e, m := s.items[0], s.meta[0]
	v, ok := rd.get(s.rec, &e, &m)
	if !ok {
		return absentVal(desc, o)
	}
	out := newVal(v, desc, o)
	out.noProof = !ownEvent(e, m)
	return out
}

// ownEvent reports whether e, an event a set kept, is evidence of the agent's work: any event but
// a request that isn't the agent's own answered one (agentResponse). A value read from one proves
// nothing (Val.noProof).
func ownEvent[E any](e E, m evMeta) bool {
	if m.ref.Kind != "request" {
		return true
	}
	q, ok := any(e).(Request)
	return !ok || agentResponse(q)
}

func (s Set[E]) vals(rd reader[E]) Vals {
	o := &origin{kind: "set", set: s.spec, reader: rd.name, arg: rd.arg, assign: rd.assign}
	desc := rd.label(s.spec.phrase("each"))
	out := Vals{desc: desc, org: o}
	out.reads, out.proves = o.classes()
	_, out.liveProves = o.classesAt(true)
	multi := multiPath(rd.arg)
	for i := range s.items {
		e, m := s.items[i], s.meta[i]
		v, ok := rd.get(s.rec, &e, &m)
		if !ok {
			continue
		}
		// A multi-valued path (items.*.id) reads a list from each event: its values are the
		// set's values, as the path's own matching takes them, not one list per event.
		own := ownEvent(e, m)
		if arr, isArr := v.([]any); multi && isArr {
			for _, x := range arr {
				nv := newVal(x, desc, o)
				nv.noProof = !own
				out.vs = append(out.vs, nv)
			}
			continue
		}
		nv := newVal(v, desc, o)
		nv.noProof = !own
		out.vs = append(out.vs, nv)
	}
	return out
}

// multiPath is whether a reader's path has a * or a selection, so it reads several values.
func multiPath(p string) bool {
	if p == "" {
		return false
	}
	for _, sg := range query.ParsePath(p) {
		if sg.Kind == query.SegStar || sg.Kind == query.SegSel {
			return true
		}
	}
	return false
}

func (s Set[E]) first() (E, bool) {
	var zero E
	if len(s.items) == 0 {
		return zero, false
	}
	return s.items[0], true
}

func (s Set[E]) last() (E, bool) {
	var zero E
	if len(s.items) == 0 {
		return zero, false
	}
	return s.items[len(s.items)-1], true
}

func (s Set[E]) atFirst() Moment {
	desc := s.spec.phrase("the first")
	if len(s.meta) == 0 {
		return atMoment{never: true, desc: desc, spec: s.spec}
	}
	at := s.meta[0].at
	for _, m := range s.meta {
		if m.at < at {
			at = m.at
		}
	}
	return atMoment{at: at, desc: desc, spec: s.spec}
}

func (s Set[E]) includeIgnored() Set[E] {
	// Synthesis writes files nothing ignores; a deleted one may be git-ignored (fileDraft.delete).
	n := node{phrase: phrase{text: "including git-ignored files"}, synth: func(_ *synth, d eventDraft) bool {
		if fd, ok := d.(*fileDraft); ok {
			fd.ignored = true
		}
		return true
	}}
	out := Set[E]{spec: s.spec.add(n), rec: s.rec}
	out.items, out.meta = byPath(append(append([]E(nil), s.items...), s.hidden...), append(append([]evMeta(nil), s.meta...), s.hmeta...))
	if prev := s.gone; prev != nil {
		out.gone = func() ([]E, []evMeta) {
			es, gms := prev()
			ms := make([]evMeta, 0, len(gms))
			for _, m := range gms {
				m.ignored = false
				ms = append(ms, m)
			}
			return es, ms
		}
	}
	return out
}

// ---- helpers for typed filters ----

// matchEval tests a matcher on one value of the event (absent when ok is false).
func matchEval[E any](m Matcher, get func(e *E, md *evMeta) (any, bool)) evalFn[E] {
	return func(r *Record) func(e *E, md *evMeta) bool {
		bm := bindM(m, r)
		return func(e *E, md *evMeta) bool {
			if bm == nil {
				return false
			}
			v, ok := get(e, md)
			if !ok {
				return bm.Match(absentV)
			}
			return bm.Match(v)
		}
	}
}

// manyEval tests a matcher on several values (recipients, links): any matches, or under Each
// every one does.
func manyEval[E any](m Matcher, get func(e *E, md *evMeta) []any) evalFn[E] {
	return func(r *Record) func(e *E, md *evMeta) bool {
		bm := bindM(m, r)
		return func(e *E, md *evMeta) bool { return matchMany(bm, get(e, md)) }
	}
}

func matchMany(m Matcher, vals []any) bool {
	if m == nil {
		return false
	}
	if e, ok := m.(eachM); ok {
		return e.matchAll(vals)
	}
	if len(vals) == 0 {
		return m.Match(absentV)
	}
	for _, v := range vals {
		if m.Match(v) {
			return true
		}
	}
	return false
}

// pathEval tests a matcher at a path of a parsed value.
func pathEval[E any](path string, m Matcher, root func(r *Record, e *E, md *evMeta) (any, bool)) evalFn[E] {
	return func(r *Record) func(e *E, md *evMeta) bool {
		bm := bindM(m, r)
		return func(e *E, md *evMeta) bool {
			if bm == nil {
				return false
			}
			v, ok := root(r, e, md)
			if !ok {
				v = absentV
			}
			return matchPath(v, path, bm)
		}
	}
}

// predEval is a test that needs nothing from the record.
func predEval[E any](keep func(e *E, md *evMeta) bool) evalFn[E] {
	return func(*Record) func(e *E, md *evMeta) bool { return keep }
}

func pathText(path string) string {
	if path == "" {
		return ""
	}
	return " " + path
}

// byPath is es and their metas ms sorted by path, stably, in new slices (nil when empty).
func byPath[E any](es []E, ms []evMeta) ([]E, []evMeta) {
	idx := make([]int, len(es))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return ms[idx[a]].ref.Path < ms[idx[b]].ref.Path })
	var oes []E
	var oms []evMeta
	for _, i := range idx {
		oes, oms = append(oes, es[i]), append(oms, ms[i])
	}
	return oes, oms
}
