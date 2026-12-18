package sax

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/runfiles"
)

// What proves a case's task (Case.OneOff, verdict.Assertion.Proves): validate warns about a case
// none of whose paths through its Check has a deciding requirement that proves it. Such a case's
// runs are never graded pass.

// proofState is the case's Check judged on the empty record with the suite's Verdicts, as
// validate judges it; nil for a skipped case or one with no Check.
func proofState(c Case, s *Suite) *judgeState {
	if c.Skip != "" || c.Check == nil {
		return nil
	}
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	if s != nil {
		rec.withProduct(&s.product)
	}
	return judge(rec, c, nil, codeRole, judgeRole)
}

// proofGap says why the case's Check can't prove its task was done on some path, "" when every
// path can: judged on the empty record with the suite's Verdicts, as validate judges it. A case
// that can't decide (its Check makes no deciding assertion, a measurement) and a skipped case have
// no gap. strongest is the strongest class its deciding checks read, for the message.
func proofGap(c Case, s *Suite) (gap, strongest string) { return proofGapOf(proofState(c, s)) }

func proofGapOf(st *judgeState) (gap, strongest string) {
	if st == nil {
		return "", ""
	}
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
func (st *judgeState) provenUnder(path []int) bool { return st.provenUnderBy(path, st.provingDecides) }

// provenUnderBy is provenUnder with proves deciding which requirements prove.
func (st *judgeState) provenUnderBy(path []int, proves func(aRes) bool) bool {
	for _, r := range st.results {
		if !r.baseline && slices.Equal(r.arms, path) && proves(r) {
			return true
		}
	}
	for _, sw := range st.switches {
		if sw.baseline || !sw.hasOtherwise || len(sw.arms) == 0 || !slices.Equal(st.arms[sw.arms[0]].parents, path) {
			continue
		}
		all := true
		for _, id := range sw.arms {
			if !st.provenUnderBy(append(append([]int(nil), path...), id), proves) {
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
	if c.Exercise != nil {
		h = "with an exercise, only its evidence proves the task: add a deciding requirement that reads the exercised app's " +
			"answered requests to the vendor's API in a request's phase (a config's {\"graded_requests\": \"exercise\", \"phase\": " +
			"\"request:<id>\"}, kept with \"to\" and \"ok\", read with \"with_resp\"), or a transition across the exercise"
	}
	return fmt.Sprintf("%s (its strongest deciding check reads %s)", h, cmp.Or(strongest, runfiles.ReadsOther))
}

// ProofWarning is validate's warning for a case whose task nothing proves, or whose proof the
// agent's own test calls can satisfy (stageWarning); "" for none.
func proofWarning(c Case, s *Suite) string {
	st := proofState(c, s)
	gap, strongest := proofGapOf(st)
	if gap == "" {
		return stageWarning(st, c, s)
	}
	return gap + ": " + proofHint(c, strongest)
}

// stageWarning warns about a case with a stage follow-up (a config's try-it turn: srcscan.FollowUp
// Stage) that some path proves only by the API's answer to requests any turn could have made: the
// agent's own test calls in its first turn satisfy it as well as the app's in the try-it turn.
// Limiting those requests to the try-it turn, or a named follow-up after it (a retry), with In
// ("in_turn") is enough. A OneOff case,
// and a Go suite (it passes no follow-ups), aren't checked.
func stageWarning(st *judgeState, c Case, s *Suite) string {
	if st == nil || c.OneOff || s == nil {
		return ""
	}
	var stages, unnamed int
	named := map[string]bool{}
	var names []string
	for _, f := range s.followUps[c.ID] {
		if f.Stage || stages > 0 {
			// The try-it turn, and those after it (a retry tries the app again); never a turn
			// before it (a go-ahead), where the agent is still building.
			if f.Name != "" {
				named[f.Name] = true
			}
		}
		if f.Stage {
			stages++
			if f.Name == "" {
				unnamed++
			} else {
				names = append(names, strconv.Quote(f.Name))
			}
		}
	}
	if stages == 0 {
		return ""
	}
	stage := func(turn string) bool { return named[turn] }
	if st.provenUnderBy(nil, func(r aRes) bool { return st.provingDecides(r) && st.scopedResult(r, stage) }) {
		return ""
	}
	how := "keep the requests it reads to the follow-up turn the app is tried in (\"in_turn\": " + strings.Join(names, " or ") + "; Go: In(r.Turn(name)))"
	if len(names) == 0 {
		how = "name the follow-up turn the app is tried in (\"name\") and keep the requests it reads to it (\"in_turn\")"
	}
	return "this check can be satisfied by the agent's own test calls; limit it to the app's turn: the case has a turn that tries " +
		"the app, and on some path only the API's answer to a request any turn could have made proves the task; " + how +
		", or prove it by the vendor's state (Grade, \"graded\") or the deliverable"
}

// scopedResult reports whether r proves the case's task without an answer from requests no stage
// turn limits: a task outcome's own proving class, or scopedProof of its assertion.
func (st *judgeState) scopedResult(r aRes, stage func(string) bool) bool {
	if r.reads != "" && r.reads != runfiles.ReadsAnswer && runfiles.ProvingReads(r.reads, st.oneOff) {
		return true
	}
	return st.scopedProof(r.a, stage)
}

// scopedProof reports whether a, holding, proves the task without relying on an answer from
// requests no stage turn limits (stage: a follow-up turn's name): an answered count only when each
// side of its Or is kept to such a turn (In), Both when any part does, Either when every branch
// does, any other proving assertion always.
func (st *judgeState) scopedProof(a Assertion, stage func(string) bool) bool {
	if a.scoped != nil {
		return a.scoped(st, stage)
	}
	return a.proves != runfiles.ReadsAnswer && runfiles.ProvingReads(a.proves, st.oneOff)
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
	case FromPrepare, FromGrade, FromHarness, FromVerify, personSource:
		return false
	}
	// With an exercise, only the exercised app's requests after it answered ready prove: the
	// agent's own may come from a script it ran while it built. Without one, the agent's do.
	if r.exerciseCase != (q.Source == FromExercise) || q.Source == FromExercise && (q.Phase == "" || q.Phase == PhaseStartup) {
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
