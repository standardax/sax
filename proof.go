package sax

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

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
		resp = "; in this one-off case, any answer to the agent's calls read for content does too"
	}
	h := "add a deciding requirement that reads the vendor's state (Grade, a config's \"graded\"), the deliverable (its output, " +
		"the output file a task outcome's run shows it wrote, or a judge of it), or the vendor's 2xx answer to the agent's request " +
		"to its API (requests kept with To and OK, a config's \"to\" and \"ok\", read with WithResp or \"with_resp\", " +
		"to a host a credential's scope covers)" + resp + "; the agent's reply alone or a workspace file the agent may have written never proves it. " +
		"Checks that only find nothing wrong (Never, \"no real key left\", \"every call ended as expected\") can't pass a case on their own"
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

// answerScope is where an answer that proves a task may come from (runfiles.ReadsAnswer): the
// scope of every credential the case's world names, a local MCP server's included, a remote
// server's inferred as the run infers it (serverScope). An MCP OAuth token's scope is its server,
// whose answers are tool results, never the API's.
func answerScope(w World) []Pattern {
	var out []Pattern
	for _, c := range worldCredentials(w) {
		if _, ok := c.Flow.(MCPOAuth); ok {
			continue
		}
		scope := c.Scope
		if len(scope) == 0 && !credNamed(w.Credentials, c.Name) {
			scope = serverScope(w, c.Name)
		}
		out = append(out, scope...)
	}
	return out
}

// answerOf reports whether q is an answer from the vendor's API that proves a task: the agent's
// own request (its processes', its MCP servers' or its browser's: never World.Prepare's, a
// grading command's or the harness's fetch tool's), which the proxy recorded with a 2xx answer
// from a host in the case's answerScope, no guard stopped and sax neither refused nor served from
// a fix recording or shim, and no CDN's or WAF's edge marked as its own (an edge's block is
// otherwise never a 2xx: checks.EdgeBlockOf).
func (r *Record) answerOf(q Request) bool {
	if r == nil || q.URL == nil || (q.URL.Scheme != "https" && q.URL.Scheme != "http") || q.Status < 200 || q.Status >= 300 || q.Blocked != "" || q.Refused != "" || q.replayed {
		return false
	}
	switch q.Source {
	case FromPrepare, FromGrade, FromHarness, personSource:
		return false
	}
	h := q.RespHeader
	if strings.Contains(strings.ToLower(h.Get("Cf-Mitigated")), "challenge") || h.Get("X-Vercel-Mitigated") != "" || h.Get("X-Amzn-Waf-Action") != "" {
		return false
	}
	for _, p := range r.answerScope {
		if _, ok := p.match(r, q.URL); ok {
			return true
		}
	}
	return false
}
