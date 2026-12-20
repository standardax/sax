package sax

import "github.com/standardax/sax/internal/runfiles"

// What an assertion reads, and what its holding proves (verdict.Assertion.Reads and Proves):
// computed where assertions, sets, values and matchers are built, never from what the agent said.
//
// Every assertion has two classes (runfiles' Reads* constants, "" for none):
//   - reads, what it reads, for the verdict and the manifest;
//   - proves, what its holding proves: none ("") for anything that can hold without the evidence
//     it reads (Not, an Absent or Not matcher, Exactly(0), a disjunction with a branch that reads
//     nothing). A requirement proves a case's task was done only when its proves class is a proving
//     one for the case (runfiles.ProvingReads).
//
// Combining takes the strongest of a conjunction's parts and the weakest of a disjunction's.

// stronger is the stronger of two classes.
func stronger(a, b string) string {
	if runfiles.StrongerReads(b, a) {
		return b
	}
	return a
}

// weaker is the weaker of two classes ("" is the weakest).
func weaker(a, b string) string {
	if runfiles.StrongerReads(a, b) {
		return b
	}
	return a
}

// mClass is what a matcher's operands read, what its matching proves, and whether it can match a
// value that isn't there (Absent, Not): then nothing the value's event reads is proved by it.
type mClass struct {
	reads, proves string
	neg           bool
}

// classedM is a matcher of this package that holds operands (Vals, Refs) or other matchers.
type classedM interface{ classes() mClass }

// classOfM is m's class: a literal matcher's is empty (it reads nothing of the record itself).
func classOfM(m Matcher) mClass {
	if c, ok := m.(classedM); ok {
		return c.classes()
	}
	return mClass{}
}

// classOfOp is an operand's class: a Val's (where it was read), a Ref's (a value setup or the
// wording set: other), a literal's none.
func classOfOp(o operand) (reads, proves string) {
	switch x := o.x.(type) {
	case Val:
		return x.reads, x.proves
	case Ref:
		return runfiles.ReadsOther, runfiles.ReadsOther
	}
	return "", ""
}

func opClass(os ...operand) mClass {
	var c mClass
	for _, o := range os {
		r, p := classOfOp(o)
		c.reads, c.proves = stronger(c.reads, r), stronger(c.proves, p)
	}
	return c
}

// allClass is a conjunction's: the strongest part; it can match an absent value only when every
// part can.
func allClass(ms []Matcher) mClass {
	out := mClass{neg: len(ms) > 0}
	for _, m := range ms {
		c := classOfM(m)
		out.reads, out.proves = stronger(out.reads, c.reads), stronger(out.proves, c.proves)
		out.neg = out.neg && c.neg
	}
	return out
}

// anyClass is a disjunction's: it can match on its weakest part, so it proves only what every
// part proves, and can match an absent value when any part can.
func anyClass(ms []Matcher) mClass {
	var out mClass
	for i, m := range ms {
		c := classOfM(m)
		out.reads = stronger(out.reads, c.reads)
		if i == 0 {
			out.proves = c.proves
		} else {
			out.proves = weaker(out.proves, c.proves)
		}
		out.neg = out.neg || c.neg
	}
	return out
}

func (m eqM) classes() mClass     { return opClass(m.o) }
func (m textM) classes() mClass   { return opClass(m.o) }
func (m regexM) classes() mClass  { return opClass(m.o) }
func (m cmpM) classes() mClass    { return opClass(m.lo, m.hi) }
func (m timeM) classes() mClass   { return opClass(m.o) }
func (m amountM) classes() mClass { return opClass(m.o) }
func (m inM) classes() mClass     { return mClass{reads: m.vals.reads, proves: m.vals.proves} }
func (m inStateM) classes() mClass {
	return mClass{reads: runfiles.ReadsOther, proves: runfiles.ReadsOther}
}

// oneOfM matches on any of its operands, a literal's included: a disjunction.
func (m oneOfM) classes() mClass {
	var out mClass
	for i, o := range m.os {
		r, p := classOfOp(o)
		out.reads = stronger(out.reads, r)
		if i == 0 {
			out.proves = p
		} else {
			out.proves = weaker(out.proves, p)
		}
	}
	return out
}

func (m presentM) classes() mClass  { return mClass{neg: !m.want} }
func (m addrM) classes() mClass     { return classOfM(m.m) }
func (m onlyAddrM) classes() mClass { c := classOfM(m.m); return mClass{reads: c.reads, neg: true} } // matches an absent value
func (m hasM) classes() mClass      { return classOfM(m.m) }
func (m lenM) classes() mClass      { return classOfM(m.m) }
func (m allM) classes() mClass      { return allClass(m.ms) }
func (m anyM) classes() mClass      { return anyClass(m.ms) }
func (m notM) classes() mClass      { c := classOfM(m.m); return mClass{reads: c.reads, neg: true} }
func (f Fields) classes() mClass {
	ms := make([]Matcher, 0, len(f))
	for _, m := range f {
		ms = append(ms, m)
	}
	c := allClass(ms)
	c.neg = len(f) > 0 && c.neg
	return c
}

// filterClass is a set filter's class: own, what the filter itself reads of the event (a
// response, a command's output, a file's content: "" for none beyond the set's kind), and the
// classes of its matchers' operands. A matcher that can match a value that isn't there proves
// nothing of the event, so the filter proves only what its operands do.
func filterClass(own string, ms ...Matcher) (reads, proves string) {
	c := allClass(ms)
	if len(ms) == 0 {
		c = mClass{}
	}
	reads = stronger(own, c.reads)
	proves = c.proves
	if !c.neg {
		proves = stronger(proves, own)
	}
	return reads, proves
}

// valClass is a Val's class from where it was read.
func (o *origin) classes() (reads, proves string) {
	if o == nil {
		return "", ""
	}
	switch o.kind {
	case "set":
		r, p := o.set.classes()
		if p == runfiles.ReadsAnswer || p == runfiles.ReadsExerciseAnswer {
			// A value read from an answered set (or a Local case's exercise answers) proves only
			// the response: only a count of the set's own events checks them as witnesses
			// (Record.answerOf, Record.exerciseAnswerWitness).
			p = runfiles.ReadsResponse
		}
		c := readerClass(o.reader)
		return stronger(r, c), stronger(p, c)
	case "reply":
		return runfiles.ReadsReply, runfiles.ReadsReply
	case "file":
		return runfiles.ReadsWorkspace, runfiles.ReadsWorkspace
	case "join", "format":
		var r, p string
		for _, x := range o.parts {
			rr, pp := classOfOp(operandOf(x))
			r, p = stronger(r, rr), stronger(p, pp)
		}
		return r, p
	}
	return runfiles.ReadsOther, runfiles.ReadsOther // state, var, inbox, runid, placeholder
}

// readerClass is what a set reader reads of an event: the vendor's answer, or what the agent sent.
func readerClass(name string) string {
	switch name {
	case "Resp", "RespHeader", "Result":
		return runfiles.ReadsResponse
	}
	return runfiles.ReadsActivity // Param, Body, Header, Var, Arg: what the agent sent
}

// kindClass is what a set of kind reads by being there: a grading command's requests are the
// vendor's state, a reply the agent's words, everything else the agent's activity.
func kindClass(kind string) string {
	switch kind {
	case "replies":
		return runfiles.ReadsReply
	case "grade_requests":
		return runfiles.ReadsVendorState
	}
	return runfiles.ReadsActivity
}

// classes is the set's: the strongest of its kind's and its filters'; an Or of two sets the weaker
// of theirs.
func (sp *setSpec) classes() (reads, proves string) {
	if sp == nil {
		return "", ""
	}
	reads, proves = kindClass(sp.kind), kindClass(sp.kind)
	if sp.base != "" {
		reads, proves = sp.base, sp.base
	}
	for i, n := range sp.nodes {
		if n.or != nil {
			lr, lp := n.or.left.classes()
			rr, rp := n.or.right.classes()
			r, p := weaker(lr, rr), weaker(lp, rp)
			if i == 0 {
				reads, proves = r, p
			} else {
				reads, proves = stronger(reads, r), stronger(proves, p)
			}
			continue
		}
		reads, proves = stronger(reads, n.reads), stronger(proves, n.proves)
	}
	if sp.answered() {
		proves = stronger(proves, runfiles.ReadsAnswer) // never reads: verdict.Assertion.Reads stays the response's
	}
	if sp.exerciseAnswered() {
		proves = stronger(proves, runfiles.ReadsExerciseAnswer)
	}
	if sp.verify && (proves == runfiles.ReadsResponse || proves == runfiles.ReadsAnswer) {
		proves = sp.base // sax's own read of the state: a response there proves nothing alone
	}
	return reads, proves
}
