package summary

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready/words"
)

// Brief is the summary as fixed plain text: every line built from the summary's own fields and
// fixed words. Names from outside (the product, competitors, quotes) are made one line first;
// it carries no response body, flag, file name or check ID.
func Brief(product string, s *runfiles.Summary, titles map[string]string) string {
	var b strings.Builder
	line := func(format string, a ...any) { b.WriteString(fmt.Sprintf(format, a...) + "\n") }
	product = clip(product, 80)
	line("%s: what this run found", product)

	findLines(line, s)
	pickLines(line, s, product, titles)
	useLines(line, s, titles)

	if len(s.Issues) > 0 {
		line("Top issues:")
		for i, is := range s.Issues {
			l := fmt.Sprintf("  %d. %s (%s", i+1, is.Name, evidenceWords(is.Evidence))
			if is.Affected != "" {
				l += ": " + is.Affected
			}
			l += "). " + is.WhyItMatters
			if is.LikelyCause != "" {
				l += " Likely cause: " + is.LikelyCause + "."
			}
			line("%s", l)
		}
	}
	if len(s.Limits) > 0 {
		line("Not measured or limited:")
		for _, l := range s.Limits {
			line("  - %s", l)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func pct(x *float64) string {
	if x == nil {
		return "n/a"
	}
	return fmt.Sprintf("%d%%", int(math.Round(*x*100)))
}

// judgeLabelWords is a judge that proved passes uncalibrated, against the person's labels: "the
// judge of task report (m) agreed with 3 of 3 person labels (2 pass, 1 fail; calibration needs 5
// of each, all agreeing)", or that it has none.
func judgeLabelWords(j runfiles.JudgeLabels, all []runfiles.JudgeLabels) string {
	if j.Criteria == "" {
		return "passes of task " + j.Task + " that no single judge proved, which no one judge's labels check"
	}
	who := "the judge of task " + j.Task
	if j.Model != "" {
		who += " (" + j.Model + ")"
	}
	if slices.ContainsFunc(all, func(o runfiles.JudgeLabels) bool {
		return o.Task == j.Task && o.Model == j.Model && o.Criteria != j.Criteria
	}) {
		// Two judges of one task and model: tell them apart by what each was asked.
		who += fmt.Sprintf(" asked %q", clip(j.Criteria, 60))
	}
	if j.Labeled == 0 {
		return who + " has no person's labels"
	}
	return fmt.Sprintf("%s agreed with %d of %d person labels (%d pass, %d fail; calibration needs %d of each, all agreeing)",
		who, j.Agreed, j.Labeled, j.PassLabels, j.FailLabels, runfiles.MinCalibrationLabels)
}

// labeledJudgeWords are the uncalibrated judges that proved passes and have labels, in words,
// joined; "" with none.
func labeledJudgeWords(su runfiles.SummarySucceeded) string {
	var parts []string
	for _, j := range su.UncalibratedJudges {
		if j.Labeled > 0 {
			parts = append(parts, judgeLabelWords(j, su.UncalibratedJudges))
		}
	}
	return strings.Join(parts, "; ")
}

// basisWords says what the passes were proved on.
func basisWords(su runfiles.SummarySucceeded) string {
	switch su.Basis {
	case runfiles.BasisVerified:
		return ", each proved by the product's state, the program's output or a checked judge"
	case runfiles.BasisVendorResponse:
		return ", some proved only by the API's answers to the agent's calls"
	case runfiles.BasisUncalibratedJudge:
		return ", some judged by a model that hasn't been checked against a person's labels"
	case runfiles.BasisHTTPStatus:
		return ", some judged on HTTP statuses only, before sax required proof"
	case runfiles.BasisLegacyUnproven:
		return ", some judged before sax required proof"
	case runfiles.BasisUnknown:
		return ", some proved by evidence this version of sax doesn't recognize"
	case runfiles.BasisNoPass:
		return ""
	case runfiles.BasisNotGraded:
		return "; none could be graded"
	case runfiles.BasisNotRun:
		return "; none ran"
	}
	return ""
}

// cellWords is a harness's attempts in words: passed and failed, then where the rest went.
func cellWords(h runfiles.SucceededCell) string {
	s := fmt.Sprintf("%d of %d passed", h.Passed, h.Planned)
	if h.Failed > 0 {
		s += fmt.Sprintf(", %d failed", h.Failed)
		if h.Unreached > 0 {
			s += fmt.Sprintf(" (%d never reached the API)", h.Unreached)
		}
	}
	if h.NotGraded > 0 {
		s += fmt.Sprintf(", %d not graded", h.NotGraded)
	}
	if h.Void > 0 {
		s += fmt.Sprintf(", %d void (the test's fault: %s)", h.Void, voidWords(h.VoidKinds))
	}
	if h.NotRun > 0 {
		s += fmt.Sprintf(", %d never ran", h.NotRun)
	}
	if h.Passed+h.Failed == 0 && h.Planned > 0 {
		s += ". No usable result"
	}
	return s
}

func voidWords(kinds map[string]int) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(kinds)) {
		parts = append(parts, fmt.Sprintf("%d %s", kinds[k], runfiles.VoidKindText(k)))
	}
	return strings.Join(parts, "; ")
}

func checkNames(ids []string) string {
	var ns []string
	for _, id := range ids {
		if c, ok := checkcatalog.Lookup(id); ok {
			ns = append(ns, c.Name)
		}
	}
	return strings.Join(ns, "; ")
}

func evidenceWords(e string) string {
	switch e {
	case runfiles.EvidenceAgentsHit:
		return "agents hit it"
	case runfiles.EvidenceProbeBlocker:
		return "the probe found it"
	case runfiles.EvidenceInconclusive:
		return "not settled"
	case runfiles.EvidenceProbeHygiene:
		return "minor, found by the probe"
	}
	return e
}

// findLines are the probe's hard checks and, when the pick study's answers say, how many of the
// unbranded answers named the product.
func findLines(line func(string, ...any), s *runfiles.Summary) {
	rd := s.Readiness
	var l string
	if rd.Tested {
		l = fmt.Sprintf("Find: %d of %d probe checks passed", rd.Passed, rd.Of)
		if len(rd.Blockers) > 0 {
			l += ". Blockers: " + checkNames(rd.Blockers)
		}
		if len(rd.Hygiene) > 0 {
			l += ". Hygiene: " + checkNames(rd.Hygiene)
		}
		if rd.Inconclusive > 0 {
			l += fmt.Sprintf(". %d inconclusive", rd.Inconclusive)
		}
		if rd.TimedOut > 0 {
			l += fmt.Sprintf(". %d cut by the probe's time limit", rd.TimedOut)
		}
	} else {
		l = fmt.Sprintf("Find: the probe didn't run (%s)", rd.NotTestedReason)
	}
	if s.ByStage != nil && s.ByStage.Find.Named != nil {
		n := s.ByStage.Find.Named
		l += fmt.Sprintf(". Named in %d of %d unbranded answers", n.Named, n.Of)
	}
	line("%s.", l)
}

// pickLines are the pick study's open prompts: picks of the classified answers, with coverage
// (and the runs answered, when some weren't); then the head-to-heads, which measure pick on
// their own when the open prompts didn't.
func pickLines(line func(string, ...any), s *runfiles.Summary, product string, titles map[string]string) {
	p := s.Picked
	defer headToHeadLines(line, s)
	pk := s.ByStage
	if !p.Tested {
		if pk != nil && pk.Pick.Tested {
			line("Pick: head-to-heads only; the open prompts weren't measured (%s).", p.NotTestedReason)
			return
		}
		line("Pick: not measured (%s).", p.NotTestedReason)
		return
	}
	runs := p.Of + p.Unclassified
	if pk != nil {
		runs = pk.Pick.Runs
	}
	l := fmt.Sprintf("Pick: agents picked %s in %d of %d classified answers (%s; %d of %d answers classified)",
		product, p.Picked, p.Of, pct(p.Share), p.Of, runs)
	if pk != nil && pk.Pick.Answered != nil && *pk.Pick.Answered != runs {
		l += fmt.Sprintf("; %d of %d runs answered", *pk.Pick.Answered, runs)
	}
	line("%s.", l)
	var hs []string
	for _, h := range p.ByHarness {
		hs = append(hs, fmt.Sprintf("%s %d of %d", runfiles.HarnessText(titles, h.Harness, ""), h.Picked, h.Of))
	}
	line("  By agent: %s.", strings.Join(hs, ", "))
	if len(p.TopCompetitors) > 0 {
		var cs []string
		for _, c := range p.TopCompetitors {
			cs = append(cs, fmt.Sprintf("%s (%d)", clip(c.Name, 60), c.K))
		}
		line("  Picked instead: %s.", strings.Join(cs, ", "))
	}
}

// useLines are the attempts with a key: passes of the planned, by basis, then each harness's;
// then, when they ran, the keyless runs.
func useLines(line func(string, ...any), s *runfiles.Summary, titles map[string]string) {
	defer readyLine(line, s)
	defer keylessLine(line, s)
	su := s.Succeeded
	if !su.Tested {
		line("Use: not measured (%s).", su.NotTestedReason)
		return
	}
	line("Use: %d of %d planned attempts did the task (%s)%s.", su.Passed, su.Of, pct(su.Rate), basesWords(su))
	if n := su.ProcessBasis[verdict.BasisInferred]; n > 0 {
		line("  Deliverable runs inferred from shell text in %d of %d passes.", n, su.Passed)
	}
	multi := cellsMultiMode(su.ByHarness)
	for _, h := range su.ByHarness {
		line("  %s: %s.", runfiles.HarnessText(titles, h.Harness, shownMode(h.Mode, multi)), cellWords(h))
	}
}

// keylessLine is the keyless runs: how many of the graded reached a first call.
func keylessLine(line func(string, ...any), s *runfiles.Summary) {
	if s.ByStage == nil || s.ByStage.Use.Keyless == nil {
		return
	}
	k := s.ByStage.Use.Keyless
	l := fmt.Sprintf("  Keyless: %d of %d graded runs reached a first call", k.ReachedFirstCall, k.Graded)
	if k.Incomplete > 0 {
		l += fmt.Sprintf("; %d incomplete", k.Incomplete)
	}
	if k.Void > 0 {
		l += fmt.Sprintf("; %d void", k.Void)
	}
	if k.NotRun > 0 {
		l += fmt.Sprintf("; %d never ran", k.NotRun)
	}
	line("%s.", l)
}

// readyLine is the keyless attempts' readiness up to auth, after the keyless line: never a pass.
func readyLine(line func(string, ...any), s *runfiles.Summary) {
	if s.ByStage == nil || s.ByStage.Use.ReadyUpToAuth == nil {
		return
	}
	line("  %s", ReadyWords(*s.ByStage.Use.ReadyUpToAuth))
}

// ReadyWords are readiness counts in package words' stage line: "Use, without a key: 7 of 10 agent runs
// did everything up to the key. 2 got stuck before it. 1 couldn't be told. (stuck at: request 2;
// 1 not assessed) Not a pass: no attempt had a working key."
func ReadyWords(r runfiles.SummaryReadyUpToAuth) string {
	var parts []string
	if r.NotReady > 0 {
		parts = append(parts, "stuck at: "+ReadyChecksWords(r))
	}
	if r.NotAssessed > 0 {
		parts = append(parts, plural(r.NotAssessed, "keyless attempt")+" not assessed")
	}
	if r.Void > 0 {
		parts = append(parts, fmt.Sprintf("%d void", r.Void))
	}
	if r.Assessed == 0 {
		l := words.StagePrefix + "no attempt assessed"
		if len(parts) > 0 {
			l += " (" + strings.Join(parts, "; ") + ")"
		}
		return l + "."
	}
	l := words.StageLine(r.Ready, r.NotReady, r.Unknown)
	if len(parts) > 0 {
		l += " (" + strings.Join(parts, "; ") + ")"
	}
	return l + " Not a pass: no attempt had a working key."
}

// ReadyChecksWords are the not ready attempts by the check that failed ("request 2, auth wall 1"),
// each check's failed attempts, then "state N" for those their state (the request cap, a violated
// never) kept from ready.
func ReadyChecksWords(r runfiles.SummaryReadyUpToAuth) string {
	var parts []string
	for _, c := range []struct {
		name string
		n    int
	}{{"docs", r.Checks.Docs.Failed}, {"request", r.Checks.Request.Failed}, {"auth wall", r.Checks.AuthWall.Failed}} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", c.name, c.n))
		}
	}
	if r.BlockedByState > 0 {
		parts = append(parts, fmt.Sprintf("state %d", r.BlockedByState))
	}
	return strings.Join(parts, ", ")
}

// basesWords are the passes by basis and where the other attempts went: ": 6 fact-proved, 1
// judge-dependent, 2 judge-only; 1 void, 0 not graded".
func basesWords(su runfiles.SummarySucceeded) string {
	var out string
	if su.Passed > 0 {
		pb := su.PassBasis
		parts := []string{fmt.Sprintf("%d fact-proved", pb[runfiles.PassFact]), fmt.Sprintf("%d judge-dependent", pb[runfiles.PassJudgeDependent])}
		jo := fmt.Sprintf("%d judge-only", pb[runfiles.PassJudgeOnly])
		if su.JudgeOnlySameModel > 0 {
			jo += fmt.Sprintf(" (%d judged by the agent's own model)", su.JudgeOnlySameModel)
		}
		parts = append(parts, jo)
		if n := pb[runfiles.PassLegacy]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d judged before sax required proof", n))
		}
		if n := pb[runfiles.PassUnknown]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d whose basis sax can't place", n))
		}
		out = ": " + strings.Join(parts, ", ")
		if su.JudgeCalibrated > 0 {
			out += fmt.Sprintf(" (%d judged, calibrated)", su.JudgeCalibrated)
		}
		if l := labeledJudgeWords(su); l != "" {
			out += "; not calibrated yet: " + l
		}
		out += fmt.Sprintf("; %d void, %d not graded", su.Void, su.NotGraded)
		return out
	}
	return basisWords(su)
}

// headToHeadLines are the head-to-heads, each on its own line, never pooled into the open share.
func headToHeadLines(line func(string, ...any), s *runfiles.Summary) {
	if s.ByStage == nil {
		return
	}
	for _, h := range s.ByStage.Pick.HeadToHead {
		l := fmt.Sprintf("  Named against %s: picked in %d of %d classified answers", andList(h.Against), h.Picked, h.Classified)
		if h.Classified < h.Runs {
			l += fmt.Sprintf(" (%d runs)", h.Runs)
		}
		if !h.Balanced && h.Runs > 0 {
			l += "; the candidates weren't each named first equally often"
		}
		line("%s.", l)
	}
}

// andList is names joined as "A", "A and B", "A, B and C", each clipped.
func andList(names []string) string {
	var cs []string
	for _, n := range names {
		cs = append(cs, clip(n, 60))
	}
	switch len(cs) {
	case 0:
		return "nothing"
	case 1:
		return cs[0]
	}
	return strings.Join(cs[:len(cs)-1], ", ") + " and " + cs[len(cs)-1]
}
