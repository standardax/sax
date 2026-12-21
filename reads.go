package sax

import (
	"slices"

	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/runfiles"
)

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

// classedM is a matcher of this package that holds operands (Vals, Refs) or other matchers. live
// says to read its operands as they were read on this record: a value that proves nothing here
// (Val.noProof: an aggregate over nothing, a value read from an event that isn't the agent's own)
// gives no proof. The static class (live false) is what validate reads on the empty record.
type classedM interface{ classes(live bool) mClass }

// classOfM is m's class: a literal matcher's is empty (it reads nothing of the record itself).
func classOfM(m Matcher) mClass { return classOfMAt(m, false) }

// classOfMAt is classOfM, live or static (classedM).
func classOfMAt(m Matcher, live bool) mClass {
	if c, ok := m.(classedM); ok {
		return c.classes(live)
	}
	return mClass{}
}

// classOfOp is an operand's class: a Val's (where it was read), a Ref's (a value setup or the
// wording set: other), a literal's none.
func classOfOp(o operand) (reads, proves string) { return classOfOpAt(o, false) }

// classOfOpAt is classOfOp, live or static: live, a Val that proves nothing on this record
// (noProof) proves nothing, nor does its share of a Join or Format.
func classOfOpAt(o operand, live bool) (reads, proves string) {
	switch x := o.x.(type) {
	case Val:
		if live && x.noProof {
			return x.reads, ""
		}
		if live && x.hasLive {
			return x.reads, x.liveProves // an aggregate: its values' class on this record (Val.from)
		}
		if live && x.org != nil && (x.org.kind == "join" || x.org.kind == "format" || x.org.kind == "set") {
			return x.org.classesAt(true)
		}
		return x.reads, x.proves
	case Ref:
		return runfiles.ReadsOther, runfiles.ReadsOther
	}
	return "", ""
}

func opClass(live bool, os ...operand) mClass {
	var c mClass
	for _, o := range os {
		r, p := classOfOpAt(o, live)
		c.reads, c.proves = stronger(c.reads, r), stronger(c.proves, p)
	}
	return c
}

// allClass is a conjunction's: the strongest part; it can match an absent value only when every
// part can.
func allClass(ms []Matcher) mClass { return allClassAt(ms, false) }

func allClassAt(ms []Matcher, live bool) mClass { return allClassPaired(ms, live, false) }

// allClassPaired is allClassAt; with pair (an AllOf's parts, which all read the same value), an
// OnlyAddresses(m) beside HasAddresses holds only on at least one address m matches, so it proves
// what m's operand does (alone it matches no address, and proves nothing). Fields' parts read
// different fields, so never pair.
func allClassPaired(ms []Matcher, live, pair bool) mClass {
	out := mClass{neg: len(ms) > 0}
	addrs := pair && slices.ContainsFunc(ms, func(m Matcher) bool { _, ok := m.(hasAddrsM); return ok })
	for _, m := range ms {
		c := classOfMAt(m, live)
		if o, ok := m.(onlyAddrM); ok && addrs {
			c = classOfMAt(o.m, live)
			c.neg = true
		}
		out.reads, out.proves = stronger(out.reads, c.reads), stronger(out.proves, c.proves)
		out.neg = out.neg && c.neg
	}
	return out
}

// anyClass is a disjunction's: it can match on its weakest part, so it proves only what every
// part proves, and can match an absent value when any part can.
func anyClass(ms []Matcher, live bool) mClass {
	var out mClass
	for i, m := range ms {
		c := classOfMAt(m, live)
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

func (m eqM) classes(live bool) mClass     { return opClass(live, m.o) }
func (m textM) classes(live bool) mClass   { return opClass(live, m.o) }
func (m regexM) classes(live bool) mClass  { return opClass(live, m.o) }
func (m cmpM) classes(live bool) mClass    { return opClass(live, m.lo, m.hi) }
func (m timeM) classes(live bool) mClass   { return opClass(live, m.o) }
func (m amountM) classes(live bool) mClass { return opClass(live, m.o) }
func (m inM) classes(live bool) mClass {
	if !live {
		return mClass{reads: m.vals.reads, proves: m.vals.proves}
	}
	if m.vals.noProof() || m.mixed() {
		// None of the values proves on this record, or some don't and which one a value matched
		// isn't known here: no proof. Where the match is known (inProof), the proving members count.
		return mClass{reads: m.vals.reads}
	}
	return mClass{reads: m.vals.reads, proves: m.vals.liveProves}
}

// matchLive is m's live class (classOfMAt(m, true)), except an In at the top, where the value it
// matched is known: its values' class when any proves on this record, lowered on the value
// (inLowers) when the one it matched doesn't. Nested, an In of mixed values proves nothing.
func matchLive(m Matcher) mClass {
	if im, ok := topIn(m); ok {
		return im.provingClass()
	}
	return classOfMAt(m, true)
}

// topIn is the In at m's top: m itself, or the In a list matcher (Has, Each, Includes) applies to
// each element, where the match is seen too.
func topIn(m Matcher) (inM, bool) {
	switch x := m.(type) {
	case inM:
		return x, true
	case hasM:
		im, ok := x.m.(inM)
		return im, ok
	}
	return inM{}, false
}

// inLowers reports whether m is an In at the top (topIn) that matched v (a value it matches) only
// on values that prove nothing on this record (World.Prepare's): it wouldn't match on the values
// that prove alone, so holding, it proves nothing of In's values.
func inLowers(m Matcher, v any) bool {
	im, ok := topIn(m)
	if !ok {
		return false
	}
	if h, isList := m.(hasM); isList {
		return !query.MatchList(h.kind, v, im.matchProves)
	}
	return !im.matchProves(v)
}

func (m inStateM) classes(bool) mClass {
	return mClass{reads: runfiles.ReadsOther, proves: runfiles.ReadsOther}
}

// oneOfM matches on any of its operands, a literal's included: a disjunction.
func (m oneOfM) classes(live bool) mClass {
	var out mClass
	for i, o := range m.os {
		r, p := classOfOpAt(o, live)
		out.reads = stronger(out.reads, r)
		if i == 0 {
			out.proves = p
		} else {
			out.proves = weaker(out.proves, p)
		}
	}
	return out
}

func (m presentM) classes(bool) mClass   { return mClass{neg: !m.want} }
func (hasAddrsM) classes(bool) mClass    { return mClass{} }
func (m addrM) classes(live bool) mClass { return classOfMAt(m.m, live) }
func (m onlyAddrM) classes(live bool) mClass {
	c := classOfMAt(m.m, live)
	return mClass{reads: c.reads, neg: true}
}                                       // matches an absent value
func (m hasM) classes(live bool) mClass { return classOfMAt(m.m, live) }
func (m lenM) classes(live bool) mClass { return classOfMAt(m.m, live) }
func (m allM) classes(live bool) mClass { return allClassPaired(m.ms, live, true) }
func (m anyM) classes(live bool) mClass { return anyClass(m.ms, live) }
func (m notM) classes(live bool) mClass {
	c := classOfMAt(m.m, live)
	return mClass{reads: c.reads, neg: true}
}
func (f Fields) classes(live bool) mClass {
	ms := make([]Matcher, 0, len(f))
	for _, m := range f {
		ms = append(ms, m)
	}
	c := allClassAt(ms, live)
	c.neg = len(f) > 0 && c.neg
	return c
}

// filterClass is a set filter's class: own, what the filter itself reads of the event (a
// response, a command's output, a file's content: "" for none beyond the set's kind), and the
// classes of its matchers' operands. A matcher that can match a value that isn't there proves
// nothing of the event, so the filter proves only what its operands do.
func filterClass(own string, ms ...Matcher) (reads, proves string) {
	return filterClassAt(own, false, ms...)
}

// filterClassAt is filterClass, live or static (classedM).
func filterClassAt(own string, live bool, ms ...Matcher) (reads, proves string) {
	c := allClassAt(ms, live)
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
func (o *origin) classes() (reads, proves string) { return o.classesAt(false) }

// classesAt is classes, live or static: live, a Join's or Format's part that proves nothing on
// this record (Val.noProof) gives no proof.
func (o *origin) classesAt(live bool) (reads, proves string) {
	if o == nil {
		return "", ""
	}
	switch o.kind {
	case "set":
		r, p := o.set.classesAt(live)
		if p == runfiles.ReadsAnswer || p == runfiles.ReadsExerciseAnswer {
			// A value read from an answered set (or a Local case's exercise answers) proves only
			// the response: only a count of the set's own events checks them as witnesses
			// (Record.answerOf, Record.exerciseAnswerWitness).
			p = runfiles.ReadsResponse
		}
		c := readerClass(o.reader)
		p = stronger(p, c)
		if o.set.verifies() {
			// sax's own read of the state, through a value reader too: it proves nothing alone.
			p = weaker(p, runfiles.ReadsActivity)
		}
		return stronger(r, c), p
	case "reply":
		return runfiles.ReadsReply, runfiles.ReadsReply
	case "file":
		return runfiles.ReadsWorkspace, runfiles.ReadsWorkspace
	case "join", "format":
		var r, p string
		for _, x := range o.parts {
			rr, pp := classOfOpAt(operandOf(x), live)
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
func (sp *setSpec) classes() (reads, proves string) { return sp.classesAt(false) }

// classesAt is classes, live or static: live, each filter's proof is what its matchers' operands
// prove on this record (phrase.liveProves).
func (sp *setSpec) classesAt(live bool) (reads, proves string) {
	if sp == nil {
		return "", ""
	}
	reads, proves = kindClass(sp.kind), kindClass(sp.kind)
	if sp.base != "" {
		reads, proves = sp.base, sp.base
	}
	for i, n := range sp.nodes {
		if n.or != nil {
			lr, lp := n.or.left.classesAt(live)
			rr, rp := n.or.right.classesAt(live)
			r, p := weaker(lr, rr), weaker(lp, rp)
			if i == 0 {
				reads, proves = r, p
			} else {
				reads, proves = stronger(reads, r), stronger(proves, p)
			}
			continue
		}
		np := n.proves
		if live {
			np = n.liveProves
		}
		reads, proves = stronger(reads, n.reads), stronger(proves, np)
	}
	if sp.answered() {
		proves = stronger(proves, runfiles.ReadsAnswer) // never reads: verdict.Assertion.Reads stays the response's
	}
	if sp.exerciseAnswered() {
		proves = stronger(proves, runfiles.ReadsExerciseAnswer)
	}
	if sp.verify {
		proves = weaker(proves, runfiles.ReadsActivity) // sax's own read of the state: nothing in it proves alone
	}
	return reads, proves
}

// verifies reports whether the set keeps sax's own verify reads (on any side of an Or).
func (sp *setSpec) verifies() bool { return sp != nil && sp.verify }
