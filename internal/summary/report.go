package summary

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready/words"
)

// A finding's status in report.json (sax-check's; TestStatuses keeps them in step).
const (
	StatusAgents    = "Agents hit this"
	StatusOurs      = "Our checks found"
	StatusUnsettled = "Not settled"
)

// A check result in report.json (sax-check's).
const (
	resultPass          = "pass"
	resultFail          = "fail"
	resultInconclusive  = "inconclusive"
	resultInfo          = "info"
	resultNotTested     = "not_tested"
	resultNotConfigured = "not_configured"
	resultNotRun        = "not_run"
)

// Input is what a summary is made from.
type Input struct {
	// Report is the finished report: its checks, stages, harnesses and pick counts. Its own
	// Summary is ignored.
	Report *runfiles.Report
	// Attempts are the task attempts made; Plan what was planned (nil: what was made).
	Attempts []runfiles.SummaryAttempt
	Plan     []runfiles.PlannedAttempts
	// ProbeRan: the static probe ran for this report.
	ProbeRan bool
	// TimedOut are the probe checks its deadline left untested.
	TimedOut []string
	// Keyless: the task runs were keyless only.
	Keyless bool
	// Titles name harnesses in text (harness ID to title).
	Titles map[string]string
	// ReadyTasks say, of the tasks the caller knows, whether each one's keyless attempts need the
	// key (runfiles.SummarizeReadyKnown); nil: none known.
	ReadyTasks map[string]bool
}

// Build is the report's summary.
func Build(in Input) *runfiles.Summary {
	r := in.Report
	s := &runfiles.Summary{Version: runfiles.SummaryVersion, Plan: in.Plan}
	s.Picked = picked(r)
	s.Succeeded = runfiles.SummarizeSucceeded(in.Attempts, in.Plan, in.Titles)
	if len(in.Attempts) == 0 && len(in.Plan) == 0 {
		s.Succeeded.NotTestedReason = noAgentsReason(r)
	}
	s.Readiness = readiness(r, in.ProbeRan, in.TimedOut)
	s.Pillars = pillars(r, s, in)
	s.Issues = issues(r, in.Titles)
	s.Stages = stages(r, in.Keyless)
	s.ByStage = runfiles.ByStageOf(s) // s has no ByStage yet: made from its pillars
	if s.ByStage != nil {
		// Readiness has its own cells, mixed keyed and keyless runs included: never Keyless's.
		s.ByStage.Use.ReadyUpToAuth = runfiles.SummarizeReadyKnown(in.Attempts, in.Plan, in.ReadyTasks)
	}
	s.Limits = limits(r, s, in)
	s.Brief = Brief(r.Product, s, in.Titles)
	return s
}

// oneLine is runfiles.OneLine.
func oneLine(s string) string { return runfiles.OneLine(s) }

// clip is oneLine(s) cut to at most n bytes, at a rune boundary, with "…".
func clip(s string, n int) string {
	s = oneLine(s)
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "…"
}

func ratio(k, n int) *float64 {
	if n == 0 {
		return nil
	}
	x := float64(k) / float64(n)
	return &x
}

func findCheck(r *runfiles.Report, id string) (runfiles.CheckResult, bool) {
	for _, c := range r.Checks {
		if c.Check == id {
			return c, true
		}
	}
	return runfiles.CheckResult{}, false
}

// picked sums the pick study's cells (pick-share's rows), agent runs only.
func picked(r *runfiles.Report) runfiles.SummaryPicked {
	var p runfiles.SummaryPicked
	p.Unclassified = r.PickIncomplete
	ps, ok := findCheck(r, checkcatalog.PickShare)
	if !ok || ps.Result != resultInfo && ps.Result != resultPass && ps.Result != resultFail && ps.Result != resultInconclusive {
		p.NotTestedReason = pickReason(ps)
		return p
	}
	by := map[string]*runfiles.PickedHarness{}
	var order []string
	others := map[string]int{}
	quotes := map[string][]string{}
	product := strings.ToLower(strings.TrimSpace(r.Product))
	for _, st := range r.Stages {
		for _, f := range st.Findings {
			if f.Check != checkcatalog.PickShare || f.Pick == nil || f.Pick.Mode == "memory" {
				continue
			}
			c := f.Pick
			h := by[c.Harness]
			if h == nil {
				h = &runfiles.PickedHarness{Harness: c.Harness}
				by[c.Harness] = h
				order = append(order, c.Harness)
			}
			h.Of += c.Classified
			for _, pc := range c.Picked {
				name := strings.ToLower(strings.TrimSpace(pc.Name))
				switch {
				case pc.Kind == "product", pc.Kind == "" && name == product:
					// By kind; a report from before kinds by the product's name.
					h.Picked += pc.K
				case pc.Kind == "none", pc.Kind == "" && (name == "none" || name == ""):
				default:
					others[oneLine(pc.Name)] += pc.K
				}
			}
			for _, q := range c.Rejections {
				quotes[c.Harness] = append(quotes[c.Harness], clip(q.Quote, 240))
			}
		}
	}
	slices.Sort(order)
	for _, h := range order {
		p.ByHarness = append(p.ByHarness, *by[h])
		p.Picked += by[h].Picked
		p.Of += by[h].Of
	}
	p.Tested = p.Of > 0
	if !p.Tested {
		p.NotTestedReason = "no agent's pick answer could be classified"
	}
	p.Share = ratio(p.Picked, p.Of)
	names := slices.Collect(maps.Keys(others))
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(others[b]-others[a], strings.Compare(a, b)) })
	for _, n := range names[:min(3, len(names))] {
		p.TopCompetitors = append(p.TopCompetitors, runfiles.PickCount{Name: n, K: others[n]})
	}
	// Round-robin across harnesses, so one harness's answers don't fill all three.
	for i := 0; len(p.Rejections) < 3; i++ {
		added := false
		for _, h := range order {
			if i < len(quotes[h]) && len(p.Rejections) < 3 {
				p.Rejections = append(p.Rejections, runfiles.SummaryRejection{Harness: h, Quote: quotes[h][i]})
				added = true
			}
		}
		if !added {
			break
		}
	}
	return p
}

// pickReason is why the pick study wasn't measured, in plain words from fixed text.
func pickReason(c runfiles.CheckResult) string {
	switch {
	case c.Check == "":
		return "the report has no pick study"
	case c.Result == resultNotConfigured:
		return "no pick study is configured"
	case strings.Contains(c.Reason, "-no-pick"):
		return "the pick study was skipped on purpose"
	case strings.Contains(c.Reason, "classified"):
		return "no pick run produced an answer to classify"
	case strings.Contains(c.Reason, "runners"):
		return "none of the chosen agents is one the pick study runs"
	case c.Reason == "interrupted":
		return "the run was interrupted"
	}
	return "the pick study didn't run"
}

// hygiene are the probe's hard checks that are minor hygiene, not blockers.
var hygiene = []string{checkcatalog.ErrorFormat, checkcatalog.Honest404}

// readinessChecks are the probe-only hard checks.
func readinessCheck(id string) bool {
	c, ok := checkcatalog.Lookup(id)
	return ok && c.Kind == checkcatalog.Hard && slices.Equal(c.Sources, []string{checkcatalog.SourceProbe})
}

func readiness(r *runfiles.Report, probeRan bool, timedOut []string) runfiles.SummaryReadiness {
	var s runfiles.SummaryReadiness
	for _, c := range r.Checks {
		if c.Standard || !readinessCheck(c.Check) {
			continue
		}
		switch c.Result {
		case resultPass:
			s.Passed++
		case resultFail:
			s.Failed++
			if slices.Contains(hygiene, c.Check) {
				s.Hygiene = append(s.Hygiene, c.Check)
			} else {
				s.Blockers = append(s.Blockers, c.Check)
			}
		case resultInconclusive:
			s.Inconclusive++
		case resultNotConfigured:
			continue // nothing to test: no MCP server, no API
		default:
			if slices.Contains(timedOut, c.Check) {
				s.TimedOut++
			} else {
				s.NotTested++
			}
		}
		s.Of++
	}
	switch {
	case !probeRan:
		s.NotTestedReason = "the site and API probe didn't run"
	case r.ProbeUnreached != "":
		s.NotTestedReason = "the probe's requests got no answer"
	case s.Passed+s.Failed+s.Inconclusive == 0:
		s.NotTestedReason = "none of the probe's checks could be tested"
	}
	s.Tested = s.NotTestedReason == ""
	return s
}

// evidenceRank orders issues.
var evidenceRank = []string{runfiles.EvidenceAgentsHit, runfiles.EvidenceProbeBlocker, runfiles.EvidenceInconclusive, runfiles.EvidenceProbeHygiene}

// maxIssues is how many issues a summary lists.
const maxIssues = 8

// issues are the product's failing and inconclusive checks, ranked by evidence then catalog
// order. Gate checks (the run's own preconditions) and facts are never the product's issues.
func issues(r *runfiles.Report, titles map[string]string) []runfiles.SummaryIssue {
	var flat []runfiles.Finding
	for _, st := range r.Stages {
		flat = append(flat, st.Findings...)
	}
	var out []runfiles.SummaryIssue
	for _, c := range r.Checks {
		cat, ok := checkcatalog.Lookup(c.Check)
		if !ok || c.Standard || cat.Kind == checkcatalog.Fact || cat.Kind == checkcatalog.Standard || slices.Contains(cat.Sources, checkcatalog.SourceGate) {
			continue
		}
		if c.Result != resultFail && c.Result != resultInconclusive {
			continue
		}
		var rows []runfiles.Finding
		for _, i := range c.Findings {
			if i >= 0 && i < len(flat) {
				rows = append(rows, flat[i])
			}
		}
		is := runfiles.SummaryIssue{Check: c.Check, Name: cat.Name, WhyItMatters: cat.WhyItMatters, Detail: clip(c.Detail, 200)}
		agents := slices.ContainsFunc(rows, func(f runfiles.Finding) bool { return f.Status == StatusAgents })
		ours := slices.ContainsFunc(rows, func(f runfiles.Finding) bool { return f.Status == StatusOurs })
		switch {
		case c.Result == resultInconclusive:
			is.Evidence = runfiles.EvidenceInconclusive
		case agents:
			is.Evidence = runfiles.EvidenceAgentsHit
		case ours && slices.Contains(hygiene, c.Check):
			is.Evidence = runfiles.EvidenceProbeHygiene
		case ours || slices.Equal(cat.Sources, []string{checkcatalog.SourceProbe}):
			is.Evidence = runfiles.EvidenceProbeBlocker
		default:
			is.Evidence = runfiles.EvidenceAgentsHit
		}
		is.Affected = affected(c, rows, titles)
		if c.Cause != "" {
			if cc, ok := checkcatalog.Lookup(c.Cause); ok {
				is.LikelyCause = cc.Name
			}
		}
		out = append(out, is)
	}
	slices.SortStableFunc(out, func(a, b runfiles.SummaryIssue) int {
		return slices.Index(evidenceRank, a.Evidence) - slices.Index(evidenceRank, b.Evidence)
	})
	return out[:min(maxIssues, len(out))]
}

// affected is the harnesses whose runs showed the issue, k of n runs each, from its failing rows'
// own counts (a row's counts are the runs that showed it); a column whose failures are all
// unsure is left out.
func affected(c runfiles.CheckResult, rows []runfiles.Finding, titles map[string]string) string {
	unsure := map[string]bool{}
	for _, pc := range c.Counts {
		if pc.Unsure {
			unsure[pc.Harness+"\x00"+pc.Mode] = true
		}
	}
	type kn struct{ k, n int }
	worst := map[string]kn{}
	var order []string
	for _, f := range rows {
		if f.Status != StatusAgents && f.Status != StatusUnsettled {
			continue
		}
		for _, ct := range f.Counts {
			key := ct.Harness + "\x00" + ct.Mode
			if unsure[key] {
				continue
			}
			w, seen := worst[key]
			if !seen {
				order = append(order, key)
			}
			if !seen || ct.K > w.k {
				worst[key] = kn{ct.K, ct.N}
			}
		}
	}
	var parts []string
	for _, key := range order {
		h, m, _ := strings.Cut(key, "\x00")
		parts = append(parts, runfiles.HarnessText(titles, h, m)+" "+strconv.Itoa(worst[key].k)+"/"+strconv.Itoa(worst[key].n))
	}
	return strings.Join(parts, ", ")
}

// stages are one fixed line per stage.
func stages(r *runfiles.Report, keyless bool) []runfiles.SummaryStage {
	var out []runfiles.SummaryStage
	for _, st := range []string{checkcatalog.StageFind, checkcatalog.StageChoose, checkcatalog.StageSignUp, checkcatalog.StageConnect, checkcatalog.StageRun} {
		agents, blockers, unsettled, tested := 0, 0, 0, 0
		for _, c := range r.Checks {
			cat, ok := checkcatalog.Lookup(c.Check)
			if c.Stage != st || c.Standard || !ok || cat.Kind == checkcatalog.Standard {
				continue
			}
			switch c.Result {
			case resultPass, resultFail, resultInconclusive, resultInfo:
				tested++
			}
			switch {
			case c.Result == resultFail && slices.Equal(cat.Sources, []string{checkcatalog.SourceProbe}):
				blockers++
			case c.Result == resultFail:
				agents++
			case c.Result == resultInconclusive:
				unsettled++
			}
		}
		var parts []string
		if agents > 0 {
			parts = append(parts, plural(agents, "issue")+" agents hit")
		}
		if blockers > 0 {
			parts = append(parts, plural(blockers, "problem")+" the probe found")
		}
		if unsettled > 0 {
			parts = append(parts, fmt.Sprintf("%d not settled", unsettled))
		}
		line := strings.Join(parts, "; ")
		switch {
		case tested == 0:
			line = "not tested"
		case line == "":
			line = "no issues found"
		}
		if keyless && (st == checkcatalog.StageSignUp || st == checkcatalog.StageConnect || st == checkcatalog.StageRun) && tested > 0 {
			line += " (keyless: nothing past the first call ran)"
		}
		out = append(out, runfiles.SummaryStage{Stage: st, Line: line})
	}
	return out
}

// noAgentsReason is why no task attempt was planned, from the agent-runs check, in fixed words.
func noAgentsReason(r *runfiles.Report) string {
	c, ok := findCheck(r, checkcatalog.AgentRuns)
	switch {
	case !ok:
		return "no agent ran"
	case strings.Contains(c.Reason, "static"):
		return "only the static probe ran"
	case strings.Contains(c.Reason, "no tasks"):
		return "no tasks are configured"
	case strings.Contains(c.Reason, "env-precheck"):
		return "the test environment wasn't ready, so no agent ran"
	case strings.Contains(c.Reason, "max-usd"):
		return "the spending cap let nothing run"
	}
	return "no agent task ran"
}

// limits are what the run didn't measure, in fixed words.
func limits(r *runfiles.Report, s *runfiles.Summary, in Input) []string {
	var out []string
	su := s.Succeeded
	switch {
	case su.Basis == runfiles.BasisKeyless:
		out = append(out, words.NotTested())
	case su.Of == 0:
		out = append(out, "No agent task ran, so whether agents succeed wasn't measured.")
	}
	if su.Proof[runfiles.BasisUncalibratedJudge] > 0 {
		out = append(out, uncalibratedLimit(su))
	}
	if su.Proof[runfiles.BasisHTTPStatus]+su.Proof[runfiles.BasisLegacyUnproven] > 0 {
		out = append(out, "Some passes were judged before sax required proof that the task was done.")
	}
	if su.Proof[runfiles.BasisUnknown] > 0 {
		out = append(out, "Some passes rest on evidence this version of sax doesn't recognize, so they aren't counted as verified.")
	}
	if su.NotGraded > 0 && su.Basis != runfiles.BasisKeyless {
		out = append(out, fmt.Sprintf("%s couldn't be graded: nothing in them proved or disproved the task.", plural(su.NotGraded, "attempt")))
	}
	for _, w := range su.CoverageWarnings {
		if w.Kind == runfiles.CoverageNoGraded {
			out = append(out, fmt.Sprintf("%s has no graded attempts.", runfiles.HarnessText(in.Titles, w.Harness, shownMode(w.Mode, cellsMultiMode(su.ByHarness)))))
		}
	}
	shown := 0
	for _, h := range su.ByHarness {
		shown += h.Shown["off-scope host"] + h.Shown["key placement"]
	}
	if shown > 0 {
		out = append(out, fmt.Sprintf("In %s the key went to a host or place the test config doesn't declare; check the config.", plural(shown, "attempt")))
	}
	switch {
	case !s.Picked.Tested && h2hMeasured(r):
		out = append(out, "Only head-to-heads measured whether agents choose the product; the open prompts weren't: "+s.Picked.NotTestedReason+".")
	case !s.Picked.Tested:
		out = append(out, "Whether agents choose the product wasn't measured: "+s.Picked.NotTestedReason+".")
	case hasMemory(r):
		out = append(out, "Answers from models without an agent (the memory baseline) aren't counted in Pick.")
	}
	if !s.Readiness.Tested {
		out = append(out, "Find's probe wasn't measured: "+s.Readiness.NotTestedReason+".")
	} else if s.Readiness.TimedOut > 0 {
		out = append(out, fmt.Sprintf("The probe ran out of time before %s.", plural(s.Readiness.TimedOut, "check")))
	}
	return out
}

// h2hMeasured reports whether a head-to-head has a classified answer.
func h2hMeasured(r *runfiles.Report) bool {
	return slices.ContainsFunc(r.HeadToHeads, func(h runfiles.HeadToHeadResult) bool { return h.Classified > 0 })
}

func hasMemory(r *runfiles.Report) bool {
	for _, st := range r.Stages {
		for _, f := range st.Findings {
			if f.Pick != nil && f.Pick.Mode == "memory" {
				return true
			}
		}
	}
	return false
}

// KnownResult reports whether r is a check result the summary reads (sax-check's tests keep the
// two in step).
func KnownResult(r string) bool {
	switch r {
	case resultPass, resultFail, resultInconclusive, resultInfo, resultNotTested, resultNotConfigured, resultNotRun:
		return true
	}
	return false
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// shownMode is mode when texts name modes (the columns hold several), else "".
func shownMode(mode string, multi bool) string {
	if multi {
		return mode
	}
	return ""
}

// cellsMultiMode reports whether cells hold more than one mode.
func cellsMultiMode(cs []runfiles.SucceededCell) bool {
	for _, c := range cs {
		if c.Mode != cs[0].Mode {
			return true
		}
	}
	return false
}

// pillars are the summary's results by Discovery, Preference and Experience: the probe's hard
// checks and the keyless runs; the pick study's open prompts; the task attempts with a key.
func pillars(r *runfiles.Report, s *runfiles.Summary, in Input) *runfiles.SummaryPillars {
	rd := s.Readiness
	d := runfiles.SummaryDiscovery{Probe: runfiles.SummaryProbe{Tested: rd.Tested, Of: rd.Of, Passed: rd.Passed,
		Failed: rd.Failed, Inconclusive: rd.Inconclusive, TimedOut: rd.TimedOut, NotTested: rd.NotTested,
		Blockers: rd.Blockers, Hygiene: rd.Hygiene, UndecidedBlockers: undecidedBlockers(r)}}
	d.Keyless = keylessOf(in.Attempts, in.Plan)
	d.Tested = rd.Tested || d.Keyless != nil && d.Keyless.Attempted > 0
	if !d.Tested {
		d.NotTestedReason = rd.NotTestedReason
	}
	p := s.Picked
	pr := runfiles.SummaryPreference{Tested: p.Tested, Classified: p.Of, Unclassified: r.PickUnclassified, Picked: p.Picked,
		Share: p.Share, NotTestedReason: p.NotTestedReason}
	pr.Runs = pr.Classified + pr.Unclassified
	pr.Answered = r.PickAnswered
	if p.Tested {
		named, known := 0, true
		for _, st := range r.Stages {
			for _, f := range st.Findings {
				if f.Check == checkcatalog.PickShare && f.Pick != nil && f.Pick.Mode != "memory" {
					if f.Pick.Named == nil {
						known = false
					} else {
						named += *f.Pick.Named
					}
				}
			}
		}
		if known {
			pr.Named = &named
		}
	}
	for _, h := range r.HeadToHeads {
		var against []string
		for _, c := range h.Candidates {
			if c != h.Product {
				against = append(against, oneLine(c))
			}
		}
		pr.HeadToHead = append(pr.HeadToHead, runfiles.SummaryHeadToHead{ID: h.ID, Against: against, Picked: h.Picked,
			Classified: h.Classified, Runs: h.Runs, Share: ratio(h.Picked, h.Classified), Balanced: h.Balanced, Harnesses: h.Harnesses})
		if h.Classified > 0 && !pr.Tested {
			pr.Tested, pr.NotTestedReason = true, "" // a head-to-head measured Preference, the open prompts or not
		}
	}
	return &runfiles.SummaryPillars{Discovery: d, Preference: pr, Experience: runfiles.ExperienceOf(s.Succeeded)}
}

// undecidedBlockers are the probe's blocker-class hard checks (readiness's, hygiene aside) that
// neither passed nor failed: inconclusive, timed out or not tested (one with nothing to test,
// not configured, aside).
func undecidedBlockers(r *runfiles.Report) []string {
	var out []string
	for _, c := range r.Checks {
		if c.Standard || !readinessCheck(c.Check) || slices.Contains(hygiene, c.Check) {
			continue
		}
		switch c.Result {
		case resultPass, resultFail, resultNotConfigured:
		default:
			out = append(out, c.Check)
		}
	}
	return out
}

// keylessOf are the keyless attempts: graded are the complete ones that aren't void, and of them
// the ones that reached the API with their call. Nil when none was planned or made.
func keylessOf(as []runfiles.SummaryAttempt, plan []runfiles.PlannedAttempts) *runfiles.SummaryKeyless {
	var k runfiles.SummaryKeyless
	type cell struct{ task, harness string }
	planned, graded, attempted := map[cell]int{}, map[cell]int{}, map[cell]int{}
	for _, p := range plan {
		if p.Mode == runfiles.ModeKeyless {
			k.Planned += p.N
			planned[cell{p.Task, p.Harness}] += p.N
		}
	}
	for _, a := range as {
		if a.Mode != runfiles.ModeKeyless {
			continue
		}
		k.Attempted++
		attempted[cell{a.Task, a.Harness}]++
		switch {
		case a.State == verdict.StateVoid:
			k.Void++
		case a.Measured:
			k.Graded++
			graded[cell{a.Task, a.Harness}]++
			if a.Reached {
				k.ReachedFirstCall++
			}
		default:
			k.Incomplete++
		}
	}
	if k.Planned == 0 && k.Attempted == 0 {
		return nil
	}
	if len(planned) > 0 {
		covered := 0
		for c, n := range planned {
			covered += min(graded[c], n)
			if graded[c] == 0 {
				k.UngradedCells++
			}
		}
		k.Covered = &covered
		// Per cell: an extra attempt in one cell never hides a cell that didn't run.
		for c, n := range planned {
			k.NotRun += max(0, n-attempted[c])
		}
	} else {
		k.Planned = max(k.Planned, k.Attempted)
	}
	k.ReachRate = ratio(k.ReachedFirstCall, k.Graded)
	return &k
}

// uncalibratedLimit is the limit of passes an uncalibrated judge proved: when some of its judges
// have a person's labels, each judge with how many it agreed with, until it has enough to count.
func uncalibratedLimit(su runfiles.SummarySucceeded) string {
	if labeledJudgeWords(su) == "" {
		return "Some passes were decided by a model judge that hasn't been checked against a person's labels."
	}
	var parts []string
	for _, j := range su.UncalibratedJudges {
		parts = append(parts, judgeLabelWords(j, su.UncalibratedJudges))
	}
	return "Some passes were decided by a model judge not yet calibrated against a person's labels: " + strings.Join(parts, "; ") + "."
}
