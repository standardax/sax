package sax

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/standardax/sax/internal/runfiles"
)

// What proves a case's task (Case.OneOff, verdict.Assertion.Proves): validate warns about a case
// none of whose paths through its Check has a deciding requirement that proves it. Such a case's
// runs are never graded pass.

// proofGap says why the case's Check can't prove its task was done on some path, "" when every
// path can: judged on the empty record with the suite's Verdicts, as validate judges it. A case
// that can't decide (its Check makes no deciding assertion, a measurement) and a skipped case have
// no gap. strongest is the strongest class its deciding checks read, for the message.
func proofGap(c Case, s *Suite) (gap, strongest string) {
	if c.Skip != "" || c.Check == nil {
		return "", ""
	}
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	if s != nil {
		rec.withProduct(&s.product)
	}
	st := judge(rec, c, nil, codeRole, judgeRole)
	decides := false
	for _, r := range st.results {
		if r.baseline || st.roleOf(r.a, false) == Advise {
			continue
		}
		decides = true
		strongest = stronger(strongest, cmp.Or(r.reads, r.a.reads, runfiles.ReadsOther))
	}
	if !decides {
		return "", ""
	}
	if st.provenUnder(nil) {
		return "", ""
	}
	if slices.ContainsFunc(st.results, func(r aRes) bool { return !r.baseline && st.provingDecides(r) }) {
		return "no check proves the task was done on every path: a proving requirement sits under a Branch, or a Switch arm without one, so a run that takes the other path is never graded", strongest
	}
	return "no check proves the task was done", strongest
}

// provingDecides reports whether r is a deciding requirement that proves the case's task.
func (st *judgeState) provingDecides(r aRes) bool {
	return st.provesCase(r) && st.roleOf(r.a, r.baseline) != Advise
}

// provenUnder reports whether every run reaching the arms path (nil: the Check's top) meets a
// proving requirement: one directly there, or a Switch there with Otherwise whose every arm is
// proven in turn. A Branch never covers the path where it isn't taken.
func (st *judgeState) provenUnder(path []int) bool {
	for _, r := range st.results {
		if !r.baseline && slices.Equal(r.arms, path) && st.provingDecides(r) {
			return true
		}
	}
	for _, sw := range st.switches {
		if sw.baseline || !sw.hasOtherwise || len(sw.arms) == 0 || !slices.Equal(st.arms[sw.arms[0]].parents, path) {
			continue
		}
		all := true
		for _, id := range sw.arms {
			if !st.provenUnder(append(append([]int(nil), path...), id)) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// proofHint is the warning's advice, naming what can prove a task.
func proofHint(c Case, strongest string) string {
	resp := ""
	if c.OneOff {
		resp = ", or the vendor's answer to the agent's calls (a response read for content)"
	}
	h := "add a deciding requirement that reads the vendor's state (Grade, a config's \"graded\"), or the deliverable (its output, " +
		"the output file a task outcome's run shows it wrote, or a judge of it)" + resp + "; a workspace file the agent may have written never proves it. Checks that only find nothing wrong (Never, " +
		"\"no real key left\", \"every call ended as expected\") can't pass a case on their own"
	if !c.OneOff {
		h += "; a one-off operation whose result the agent reports can say so (OneOff, \"one_off\": true), and then the " +
			"vendor's answer to the agent's calls proves it"
	}
	return fmt.Sprintf("%s (its strongest deciding check reads %s)", h, cmp.Or(strongest, runfiles.ReadsOther))
}

// ProofWarning is validate's warning for a case whose task nothing proves, "" for none.
func proofWarning(c Case, s *Suite) string {
	gap, strongest := proofGap(c, s)
	if gap == "" {
		return ""
	}
	return gap + ": " + proofHint(c, strongest)
}
