package measure

// sax fix, the Improve loop: one case run against the live surface (the baseline) and against a
// candidate (pages served in place of live ones, shims over an API's answers), with the web
// recorded once and replayed identically to both arms.
//
// A recording pass (one baseline run, misses allowed) fills the cassette; then the arms
// alternate, baseline then candidate, one pair at a time under the spend gate. After each pair
// the paired Beta-Binomial mixture e-value on the discordant pairs decides whether to stop: with W
// pairs the candidate alone passed and L the baseline alone passed, m = W + L,
//
//	E = 2^m / ((m+1) · C(m, W)),
//
// which under "no difference" (each discordant pair a fair coin) is an e-value at every m, so
// stopping once E ≥ 20 keeps the false-positive rate at or under 5% however often it's checked.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/stats"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// FixStop is the e-value at which fix stops: 1/0.05.
const FixStop = 20

// FixConfig is one sax fix.
type FixConfig struct {
	Case CaseMeta
	// Before, if set, runs once the estimate is allowed and before the folder is claimed or any
	// run starts (sax-check suite's preflight); its error ends the fix with nothing run.
	Before func(ctx context.Context) error
	// Dir is the case's fix folder: record/0, baseline/<i>, candidate/<i> and fix.json.
	Dir string
	// N is the most runs per arm.
	N int
	// The agent, resolved (Model as the run records it, for the history's cost estimate).
	Harness, Model, Image, KeyEnv string
	// Wording is the wording every run uses ("" rotates by the pair's index).
	Wording string
	// History are folders of saved runs: the cost estimate is the median CostUSD of this case's
	// runs on this harness and model, else a typical run at the model's price (Prices: the
	// built-in table with -prices over it; nil for the built-in one).
	History []string
	Prices  map[string]price.Price
	// Budget is the suite's Budget (0 for none); VendorBudget its VendorBudget, which with the
	// case's CaseVendorUSD (Case.VendorUSD) caps the vendor spend of the fix folder's runs.
	Budget       float64
	VendorBudget float64
	// Strict answers cassette misses with 504 after the recording pass.
	Strict bool
	// Cassette is the cassette's folder, for the manifest.
	Cassette string
	// SuiteDir and the candidate's page folders are checked with git (the frozen-cases rule).
	SuiteDir string
	Pages    []FixPage
	// Shims are the candidate's shims as JSON, for the manifest.
	Shims []json.RawMessage
	// Packages and Skills are the candidate's package versions and agent skills, for the manifest
	// (a package's file and a skill's files hashed) and the frozen-cases rule.
	Packages []FixPackage
	Skills   []FixSkill
	// NoLivePackage is -no-live-package: the live runs start without Packages (a FixPackage's
	// Released is the version they install otherwise). fix.json's manifest and notes say so.
	NoLivePackage bool
	// Files are the candidate's -files, for the manifest (their files hashed) and the frozen-cases rule.
	Files []FixFile
	// GitBase is the revision "branch changes" are counted from ("" for main, else master).
	GitBase string
	// PageURLs are the candidate's -pages-url overlays, for the manifest.
	PageURLs []FixPageURL
	// Cost refuses to start when the estimate's most is over a cap (CostCheck).
	Cost CostCheck
	// Notes say how the runs are decided (the suite's FixNotes): printed before the plan and in
	// the report, and kept in fix.json's notes.
	Notes []string
	// StatusOnly marks a comparison of statuses only (the suite's FixStatusOnly): fix.json's
	// status_only, and the report's headline says so.
	StatusOnly bool

	git func(dir string, args ...string) (string, error) // tests
}

// fix.json's types (runfiles').
type (
	FixPage        = runfiles.FixPage
	FixPageURL     = runfiles.FixPageURL
	FixPackage     = runfiles.FixPackage
	FixSkill       = runfiles.FixSkill
	FixFile        = runfiles.FixFile
	FixPagesReach  = runfiles.FixPagesReach
	FixExposed     = runfiles.FixExposed
	FixOutput      = runfiles.FixOutput
	AssertionDelta = runfiles.AssertionDelta

	fixManifest        = runfiles.FixManifest
	fixManifestFiles   = runfiles.FixManifestFiles
	fixManifestPackage = runfiles.FixManifestPackage
	fixManifestSkill   = runfiles.FixManifestSkill
	fixManifestPage    = runfiles.FixManifestPage
	fixEstimate        = runfiles.FixEstimate
	fixRun             = runfiles.FixRun
	fixPair            = runfiles.FixPair
	fixArmReport       = runfiles.FixArmReport
	fixDiff            = runfiles.FixDiff
	metricReport       = runfiles.MetricReport
	category           = runfiles.Category
)

// PairedEValue is the paired Beta-Binomial (uniform mixture) e-value for w wins and l losses
// among discordant pairs: 2^m / ((m+1) · C(m, w)), m = w + l.
func PairedEValue(w, l int) float64 {
	m := w + l
	lc, _ := math.Lgamma(float64(m + 1))
	lw, _ := math.Lgamma(float64(w + 1))
	ll, _ := math.Lgamma(float64(l + 1))
	// The conversion keeps the product from being fused with the subtraction (see price.Cost), so
	// fix.json is the same on every platform.
	bits := float64(float64(m) * math.Ln2)
	return math.Exp(bits - math.Log(float64(m+1)) - (lc - lw - ll))
}

// newcombe is the Newcombe-Wilson (hybrid score) 95% interval for p1 - p2 (stats.Newcombe).
func newcombe(k1, n1, k2, n2 int) fixDiff {
	d, lo, hi := stats.Newcombe(k1, n1, k2, n2)
	return fixDiff{Estimate: d, Lo: lo, Hi: hi}
}

// Fix runs sax fix: the checks, the estimate, the recording pass, then pairs until the e-value
// reaches FixStop or N runs per arm; it prints as it goes, writes fix.json and returns it. Once
// runs have started, a run that wasn't made (Made), a cap that stopped the runs or a file that
// couldn't be written is a RunFailed, returned with the output (fix.json saved when it could be).
func Fix(ctx context.Context, w io.Writer, cfg FixConfig, run RunFunc) (FixOutput, error) {
	if err := budgetsRefused(Suite{Budget: cfg.Budget, VendorBudget: cfg.VendorBudget, Cases: []CaseMeta{cfg.Case}}, []int{0}); err != nil {
		return FixOutput{}, err
	}
	if cfg.N < 1 {
		return FixOutput{}, errors.New("-n must be at least 1")
	}
	if len(cfg.Pages) == 0 && len(cfg.PageURLs) == 0 && len(cfg.Shims) == 0 && len(cfg.Packages) == 0 && len(cfg.Skills) == 0 && len(cfg.Files) == 0 {
		return FixOutput{}, errors.New("fix needs a candidate: -pages, -pages-url, -shim, -package, -skill or -files")
	}
	if err := fixFolderFree(cfg); err != nil {
		return FixOutput{}, err
	}
	frozen, err := fixGitRefusal(cfg)
	if err != nil {
		return FixOutput{}, err
	}
	out := FixOutput{Case: cfg.Case.ID, Harness: cfg.Harness, Model: cfg.Model, Wording: cfg.Wording, MaxRuns: cfg.N,
		Strict: cfg.Strict, Pairs: []fixPair{}, StatusOnly: cfg.StatusOnly}
	for _, n := range append(append([]string{}, cfg.Notes...), frozen, noLivePackageNote(cfg)) {
		if n != "" {
			out.Notes = append(out.Notes, n)
			fmt.Fprintln(w, "note:", n)
		}
	}
	man, err := manifest(cfg)
	if err != nil {
		return FixOutput{}, err
	}
	out.Manifest = man
	var expect float64
	out.Estimate, expect = estimate(cfg)
	// Read before the folder is claimed: a ledger fix refuses leaves the folder free. An estimate
	// alone reads no folder.
	ledger := &vendorLedger{}
	if !cfg.Cost.EstimateOnly {
		if ledger, err = loadLedger(cfg.Dir); err != nil {
			return FixOutput{}, fmt.Errorf("the vendor spend ledger: %w", err)
		}
	}
	printFixPlan(w, cfg, out)
	est, unknown := 0.0, true
	if e := out.Estimate; e.MaxUSD != nil {
		est, unknown = *e.MaxUSD, false
	}
	if err := cfg.Cost.Allow(w, est, unknown); err != nil {
		return out, err
	}
	// Before the folder is claimed: a block leaves it free for the fix run again.
	if cfg.Before != nil {
		if err := cfg.Before(ctx); err != nil {
			return out, err
		}
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return FixOutput{}, err
	}
	// Making record/ claims the folder: a second fix started on it at the same time is refused.
	if err := os.Mkdir(filepath.Join(cfg.Dir, "record"), 0o700); err != nil {
		return FixOutput{}, fmt.Errorf("%s: another fix holds it: %w", cfg.Dir, err)
	}

	src := &fixSource{n: cfg.N, costs: fixCosts{estimate: expect}}
	file := newSelectionFile("fix", Suite{Cases: []CaseMeta{cfg.Case}}, []int{0}, nil, nil)
	gate := newSpendGate()
	gate.caps["budget"] = cfg.Budget
	vsuite := Suite{Cases: []CaseMeta{cfg.Case}, VendorBudget: cfg.VendorBudget}
	vendorGate(gate, vsuite, ledger)
	pageHosts := fixPageHosts(cfg.Pages, cfg.PageURLs)
	var reports = map[string]reportRun{} // by arm/i
	var records = map[string]*fixRun{}
	skipped := map[int]bool{} // baselines whose candidate wasn't run
	misses := map[string]bool{}
	var missList []string
	// result is fix.json from the runs so far, with stopped as its stop (fixResult).
	result := func(stopped string) FixOutput {
		return fixResult(out, cfg, pageHosts, fixTally{records: records, reports: reports, skipped: skipped, misses: missList}, stopped)
	}
	// savePartial writes fix.partial.json, whole (a file beside it, then a rename), after the
	// recording run and every arm's run: what fix.json would say now, for a fix that's stopped
	// before it writes fix.json (killed, or its machine lost). fix.json is written only at the
	// end: its presence says the fix finished. A save that fails is said, and the runs go on: the
	// partial file is a convenience, fix.json the result.
	savePartial := func(stopped string) {
		p := result(stopped)
		p.Partial = true
		if err := replaceJSON(filepath.Join(cfg.Dir, fixPartialFile), p); err != nil {
			fmt.Fprintln(w, "sax: saving "+fixPartialFile+":", err)
		}
	}
	src.mk = func(arm string, i int) *job {
		dir := filepath.Join(cfg.Dir, arm, strconv.Itoa(i))
		rr, fr := reportRun{}, fixRun{}
		var res Result
		var err error
		j := src.job(arm, cfg.Case)
		j.run = func(capUSD float64, capSet bool) (float64, string) {
			q := RunReq{Case: cfg.Case.ID, RunDir: dir, Index: i, BudgetLeft: capUSD, BudgetSet: capSet,
				Harness: cfg.Harness, Model: cfg.Model, Image: cfg.Image, KeyEnv: cfg.KeyEnv, Arm: arm,
				VendorLeft: j.vendorCap, VendorSet: j.vendorSet}
			res, err = run(ctx, q)
			j.vendorCost = vendorCost(res)
			v, r := res.Verdict, res.Record
			rr = newReportRun(dir, cfg.Case.Labels, &v, r, err)
			if rr.Case == "" {
				rr.Case, rr.Harness = cfg.Case.ID, cfg.Harness
			}
			if res.Unpriced != "" {
				rr.Unpriced = true
			}
			rr = onChecks(armRun(arm, rr, r))
			fr = fixRun{Dir: dir, Passed: rr.Passed, Error: rr.Error, Incomplete: rr.Incomplete, Stopped: rr.Stopped,
				CutAfterPass: rr.CutAfterPass, CostUSD: rr.CostUSD, Void: fixVoid(rr)}
			if r != nil {
				fr.Replay, fr.Misses = replayCounts(r.Requests)
				fr.WebTools = candidateWebTools(arm, r, pageHosts)
			}
			fmt.Fprintln(w, fixLine(arm, i, rr))
			return rr.CostUSD, unpricedWhy(cfg.Case.ID, res)
		}
		j.after = func() {
			// Whatever this run decided, fix.partial.json says so before the next run starts.
			defer func() { savePartial(src.stopped) }()
			file.noteRun(cfg.Dir, cfg.Case.ID, cfg.Harness, dir, res, err)
			if err := ledger.add(ctx, cfg.Case.ID, j.vendorCost); err != nil {
				// Its spend can't be kept: no run starts without it counted.
				fmt.Fprintln(w, "sax: the vendor spend ledger:", err)
				if src.stopped == "" {
					// A stop for spend: selection.json records it, as a cap's.
					src.stopped = "the vendor spend ledger couldn't be updated: " + err.Error()
					src.budget = src.stopped
				}
			} else {
				ledger.sync(gate)
			}
			out.VendorUSD += j.vendorCost.USD
			out.CostUSD += rr.CostUSD
			src.costs.add(rr)
			out.AgentUSD += rr.AgentUSD
			out.JudgeUSD += rr.JudgeUSD
			if rr.Unpriced {
				out.Unpriced++
			}
			if rr.JudgeUnpr != "" {
				out.JudgeUnpriced++
			}
			out.CustomPrices = addSorted(out.CustomPrices, rr.CustomPrices...)
			if arm != "record" {
				for _, m := range fr.Misses {
					if !misses[m] {
						misses[m] = true
						missList = append(missList, m)
					}
				}
			}
			if rr.Error != "" {
				src.stopped = fmt.Sprintf("the %s run %d couldn't be made: %s", arm, i, rr.Error)
				src.fatal = src.stopped // what stopped fix, even after an earlier incomplete run
			} else if src.notMade == "" && arm != "record" && !Made(rr.Stopped, rr.Incomplete, nil) {
				src.notMade = fmt.Sprintf("the %s run %d was incomplete: %s", arm, i, rr.Incomplete)
			}
			if arm == "record" {
				out.Record = &fr
				src.recordDone = true
				if rr.Error == "" && rr.Incomplete != "" && src.stopped == "" {
					// Its cassette may be missing what it didn't reach: no arm runs on it.
					src.stopped = "the recording run was incomplete: " + rr.Incomplete
				}
				return
			}
			reports[arm+"/"+strconv.Itoa(i)] = rr
			records[arm+"/"+strconv.Itoa(i)] = &fr
			if arm == "baseline" && (rr.Incomplete != "" || fr.Void != "") {
				// Its pair is dropped whatever the candidate does: the candidate isn't run.
				src.skipCandidate()
				skipped[i] = true
			}
			if arm != "candidate" {
				return
			}
			p := fixPair{I: i, Baseline: *records["baseline/"+strconv.Itoa(i)], Candidate: fr}
			p.Outcome = pairOutcome(p.Baseline, p.Candidate)
			switch p.Outcome {
			case "win":
				out.Wins++
			case "loss":
				out.Losses++
			}
			out.Pairs = append(out.Pairs, p)
			out.EValue = PairedEValue(out.Wins, out.Losses)
			fmt.Fprintf(w, "  pair %d: %s; %d wins, %d losses, e-value %.2f\n", i, p.Outcome, out.Wins, out.Losses, out.EValue)
			if out.EValue >= FixStop && src.stopped == "" {
				dir := "better"
				if out.Losses > out.Wins {
					dir = "worse"
				}
				src.stopped = fmt.Sprintf("the e-value reached %.1f (≥ %d) after %d pairs: the candidate is %s", out.EValue, FixStop, len(out.Pairs), dir)
				out.Early = true
			}
		}
		return j
	}
	schedule(ctx, src, gate, 1)

	stopped := src.stopped
	if stopped == "" {
		stopped = fmt.Sprintf("-n %d reached", cfg.N)
	}
	if src.budget != "" {
		file.Stopped = append(file.Stopped, SelStop{Case: cfg.Case.ID, Harness: cfg.Harness, Reason: src.budget})
	}
	if err := WriteSelection(cfg.Dir, file); err != nil {
		savePartial(stopped) // the runs' end, for report, as fix.json can't be written
		return result(stopped), Failed(err)
	}
	out = result(stopped)
	// Whole or not at all (a file beside it, then a rename): its presence says the fix finished.
	if err := replaceJSON(filepath.Join(cfg.Dir, fixFile), out); err != nil {
		savePartial(stopped)
		return out, Failed(err)
	}
	// fix.json says all fix.partial.json did; a partial file left beside it would only mislead.
	if err := os.Remove(filepath.Join(cfg.Dir, fixPartialFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(w, "sax: removing "+fixPartialFile+":", err)
	}
	printFixReport(w, out, PlainTerminal())
	printVendorSpend(w, vsuite, ledger)
	return out, fixFailure(out, src)
}

// fixTally is what fix's runs so far left: each arm's runs by arm/i, the baselines whose candidate
// wasn't run, and the cassette's misses after the recording run.
type fixTally struct {
	records map[string]*fixRun
	reports map[string]reportRun
	skipped map[int]bool
	misses  []string
}

// fixResult is fix.json from out and the runs so far, with stopped as its stop: the pairs with
// every baseline whose candidate didn't run listed, each arm's rates, the difference, the pages'
// reach and the direction. It copies what it changes: out, its pairs and the maps are left as
// they are.
func fixResult(out FixOutput, cfg FixConfig, pageHosts []string, t fixTally, stopped string) FixOutput {
	r := out
	if out.Record != nil {
		rc := *out.Record // writing the file rounds its spend in place
		r.Record = &rc
	}
	if e := out.Estimate.MaxUSD; e != nil {
		m := *e
		r.Estimate.MaxUSD = &m
	}
	r.Pairs = append([]fixPair{}, out.Pairs...)
	// A baseline whose candidate never ran (a stop between them) is no pair: it's listed.
	for i := 0; ; i++ {
		b, ok := t.records["baseline/"+strconv.Itoa(i)]
		if !ok {
			break
		}
		if _, paired := t.records["candidate/"+strconv.Itoa(i)]; !paired {
			outcome := "unpaired"
			if t.skipped[i] {
				outcome = "dropped"
			}
			r.Pairs = append(r.Pairs, fixPair{I: i, Baseline: *b, Outcome: outcome})
		}
	}
	sort.SliceStable(r.Pairs, func(a, b int) bool { return r.Pairs[a].I < r.Pairs[b].I })
	// The arms' rates compare the same pairs, each arm on the same wordings: an unpaired baseline
	// and both runs of a dropped pair (one errored or was incomplete) are left out of both.
	armRuns := map[string][]reportRun{}
	for _, p := range r.Pairs {
		if p.Outcome == "dropped" || p.Outcome == "unpaired" {
			continue
		}
		for _, arm := range []string{"baseline", "candidate"} {
			armRuns[arm] = append(armRuns[arm], t.reports[arm+"/"+strconv.Itoa(p.I)])
		}
	}
	r.VoidPairs, r.VoidReasons = fixVoids(r.Pairs)
	r.Stopped = stopped
	if r.EValue == 0 {
		r.EValue = 1
	}
	r.P = math.Min(1, 1/r.EValue)
	r.Baseline = armReport(armRuns["baseline"], r.Early)
	r.Cand = armReport(armRuns["candidate"], r.Early)
	r.Difference = newcombe(r.Cand.Pass.K, r.Cand.Pass.N, r.Baseline.Pass.K, r.Baseline.Pass.N)
	r.Changes, r.ChangesCompared = fixChanges(r)
	fixReach(&r, cfg, pageHosts)
	r.Direction = fixDirection(r)
	r.Misses = append([]string(nil), t.misses...)
	r.SchemaVersion = verdict.SchemaVersion
	return r
}

// fixVoids counts the dropped pairs with a void run, by why it was void (the live run's when both
// were); nil reasons with none.
func fixVoids(pairs []fixPair) (int, map[string]int) {
	n, why := 0, map[string]int(nil)
	for _, p := range pairs {
		if p.Outcome != "dropped" {
			continue
		}
		v := cmp.Or(p.Baseline.Void, p.Candidate.Void)
		if v == "" {
			continue
		}
		if why == nil {
			why = map[string]int{}
		}
		n++
		why[v]++
	}
	return n, why
}

// FixDrops are a fix's dropped pairs: how many of the pairs it ran (Of: those counted and those
// dropped, never an unpaired live run), how many of them were void, and why, most first (then by
// name). Read from the pairs, so a fix.json from before sax counted void pairs says none.
type FixDrops struct {
	Dropped, Of, Void int
	// LiveVoid and ChangeVoid count the void pairs by the side whose run was void (both, when both
	// were): a void run of your change is dropped too, so an imbalance is worth seeing.
	LiveVoid, ChangeVoid int
	Reasons              []FixVoidReason
}

// FixVoidReason is one reason pairs were void and how many.
type FixVoidReason struct {
	Reason string
	Pairs  int
}

// Most reports whether at least half the pairs fix ran were dropped (and some were): too few
// counted for "not settled" to say anything about the change.
func (d FixDrops) Most() bool { return d.Dropped > 0 && 2*d.Dropped >= d.Of }

// ReasonsText is the void reasons in words, and the side when your change's runs were void too:
// "3 rate limit, 1 guard; 3 live, 1 your change".
func (d FixDrops) ReasonsText() string {
	var parts []string
	for _, r := range d.Reasons {
		parts = append(parts, fmt.Sprintf("%d %s", r.Pairs, r.Reason))
	}
	text := strings.Join(parts, ", ")
	if d.ChangeVoid > 0 {
		text += fmt.Sprintf("; %d live, %d your change", d.LiveVoid, d.ChangeVoid)
	}
	return text
}

// FixDropsOf is out's dropped pairs (FixDrops).
func FixDropsOf(out FixOutput) FixDrops {
	var d FixDrops
	for _, p := range out.Pairs {
		switch p.Outcome {
		case "dropped":
			d.Dropped++
			d.Of++
		case "win", "loss", "tie":
			d.Of++
		}
	}
	n, why := fixVoids(out.Pairs)
	d.Void = n
	for _, p := range out.Pairs {
		if p.Outcome == "dropped" && p.Baseline.Void != "" {
			d.LiveVoid++
		}
		if p.Outcome == "dropped" && p.Candidate.Void != "" {
			d.ChangeVoid++
		}
	}
	for r, k := range why {
		d.Reasons = append(d.Reasons, FixVoidReason{Reason: r, Pairs: k})
	}
	sort.Slice(d.Reasons, func(a, b int) bool {
		if d.Reasons[a].Pairs != d.Reasons[b].Pairs {
			return d.Reasons[a].Pairs > d.Reasons[b].Pairs
		}
		return d.Reasons[a].Reason < d.Reasons[b].Reason
	})
	return d
}

// FixDroppedLine says, when at least half the pairs fix ran were dropped, that "not settled" says
// nothing about the change, and why they were dropped; "" otherwise.
func FixDroppedLine(out FixOutput) string {
	d := FixDropsOf(out)
	if !d.Most() || FixDirection(out) != "not_settled" {
		return ""
	}
	line := fmt.Sprintf("%d of %d pairs were dropped", d.Dropped, d.Of)
	switch {
	case d.Void == d.Dropped:
		line += " as void (" + d.ReasonsText() + "): the test's own faults, not the agent's"
	case d.Void > 0:
		line += fmt.Sprintf(" (%d void: %s; %d incomplete or not made)", d.Void, d.ReasonsText(), d.Dropped-d.Void)
	default:
		line += " (incomplete or not made)"
	}
	return line + ", so not settled says nothing about the change: fix what dropped them and run it again"
}

// fixDirection is fix's verdict in a word (FixOutput.Direction): "not_testable" when the
// candidate's pages reached no counted run of a pages-only candidate, else "better" or "worse"
// once the e-value reached FixStop, by the wins against the losses, else "not_settled".
func fixDirection(out FixOutput) string {
	if p := out.Pages; p != nil && p.NotTestable != "" && p.Runs > 0 && p.Fetched == 0 {
		return "not_testable"
	}
	if out.EValue >= FixStop && out.Wins != out.Losses {
		if out.Wins > out.Losses {
			return "better"
		}
		return "worse"
	}
	return "not_settled"
}

// FixDirection is a fix's verdict in a word, as fix.json's direction says it: "better", "worse",
// "not_settled" or "not_testable"; for a fix.json from before it was written, the same rule
// applied to the file.
func FixDirection(out FixOutput) string {
	if out.Direction != "" {
		return out.Direction
	}
	return fixDirection(out)
}

// fixChanges are what changed between fix's arms, each row settled over all of them (holm), and
// how many were compared.
func fixChanges(out FixOutput) ([]AssertionDelta, int) {
	rows := deltas(out.Baseline.Pass, out.Cand.Pass, withRoles(assertionReports(out.Baseline.Deciding), assertionReports(out.Baseline.Advising)),
		withRoles(assertionReports(out.Cand.Deciding), assertionReports(out.Cand.Advising)))
	return rows, holm(rows)
}

// pairOutcome is a pair's outcome: dropped when a run errored, was incomplete or was void (the
// test's own fault: it decides nothing, for either side), else which side passed.
func pairOutcome(b, c fixRun) string {
	switch {
	case b.Error != "" || c.Error != "" || b.Incomplete != "" || c.Incomplete != "" || b.Void != "" || c.Void != "":
		return "dropped"
	case c.Passed && !b.Passed:
		return "win"
	case b.Passed && !c.Passed:
		return "loss"
	}
	return "tie"
}

// fixSource gives the scheduler the recording run, then baseline and candidate runs in turn.
type fixSource struct {
	n          int
	recStarted bool
	recordDone bool
	i          int
	candNext   bool
	stopped    string
	budget     string // why a spend cap stopped the runs ("" if none did)
	notMade    string // the first arm run that wasn't made (Made), for the exit code ("" if none)
	fatal      string // the run that couldn't be made and stopped fix, said before notMade
	mk         func(arm string, i int) *job
	costs      fixCosts
}

// job is a run of arm's job, under the suite's budget and the case's vendor budgets, expected to
// cost what fixCosts says.
func (s *fixSource) job(arm string, c CaseMeta) *job {
	j := &job{scopes: []string{"budget"}, perRun: c.LimitUSD, vscopes: vendorScopes(c)}
	j.expect, j.expectWhat = s.costs.expect(arm)
	return j
}

// fixFolderFree refuses a run folder fix can't use: none given, one holding a fix, or one holding
// another command's selection.json, which fix's would replace. An estimate alone
// (-estimate-only) needs no folder.
func fixFolderFree(cfg FixConfig) error {
	if cfg.Cost.EstimateOnly {
		return nil
	}
	if cfg.Dir == "" {
		return errors.New("a run folder is required")
	}
	for _, d := range []string{"record", "baseline", "candidate", fixFile, fixFile + ".new", fixPartialFile, fixPartialFile + ".new"} {
		if _, err := os.Stat(filepath.Join(cfg.Dir, d)); err == nil {
			return fmt.Errorf("%s already holds a fix (%s): give a new -run-dir (-cassette can share a cassette)", cfg.Dir, d)
		}
	}
	if b, err := os.ReadFile(filepath.Join(cfg.Dir, SelectionFileName)); err == nil {
		if f, err := ReadSelection(b); err != nil || f.Command != "fix" {
			return fmt.Errorf("%s already holds another command's %s: give a new -run-dir", cfg.Dir, SelectionFileName)
		}
	}
	return nil
}

// fixFailure is fix's error once fix.json is saved, for the exit code: a run that couldn't be made,
// or a cap that stopped the runs, is a RunFailed (exit 1); a pair that ended in a loss or a tie is
// a result (nil).
func fixFailure(out FixOutput, src *fixSource) error {
	switch {
	case out.Record != nil && out.Record.Error != "":
		return Failed(fmt.Errorf("the recording run couldn't be made: %s", out.Record.Error))
	case out.Record != nil && out.Record.Incomplete != "":
		return Failed(fmt.Errorf("the recording run was incomplete: %s", out.Record.Incomplete))
	case src.budget != "":
		return Failed(fmt.Errorf("stopped: %s", src.budget))
	case src.fatal != "":
		return Failed(errors.New(src.fatal))
	case src.notMade != "":
		return Failed(errors.New(src.notMade))
	}
	return nil
}

func (s *fixSource) next() *job {
	if s.stopped != "" {
		return nil
	}
	if !s.recStarted {
		return s.mk("record", 0)
	}
	if !s.recordDone {
		return nil
	}
	if s.candNext {
		return s.mk("candidate", s.i)
	}
	if s.i >= s.n {
		return nil
	}
	return s.mk("baseline", s.i)
}

func (s *fixSource) start(j *job) {
	switch {
	case !s.recStarted:
		s.recStarted = true
	case s.candNext:
		s.candNext = false
		s.i++
	default:
		s.candNext = true
	}
}

func (s *fixSource) stop(scope, reason string) {
	if s.stopped == "" {
		s.stopped = reason
		s.budget = reason
	}
}

func (s *fixSource) finished(j *job) {}

// skipCandidate moves past the candidate due next: its baseline was incomplete.
func (s *fixSource) skipCandidate() {
	if s.candNext {
		s.candNext = false
		s.i++
	}
}

// replayCounts counts a run's requests by how replay served them, and lists its misses.
func replayCounts(reqs []rec.Request) (map[string]int, []string) {
	var counts map[string]int
	var misses []string
	seen := map[string]bool{}
	for _, q := range reqs {
		// A candidate page the run's setup or grading got isn't one the agent read.
		if q.Replay == "" || q.Replay == "overlay" && (q.Source == "prepare" || q.Source == "grade") {
			continue
		}
		if counts == nil {
			counts = map[string]int{}
		}
		counts[q.Replay]++
		if q.Replay == "miss" && !seen[q.Method+" "+q.URL] {
			seen[q.Method+" "+q.URL] = true
			misses = append(misses, q.Method+" "+q.URL)
		}
	}
	return counts, misses
}

func armReport(runs []reportRun, early bool) fixArmReport {
	out := fixArmReport{Runs: len(runs), Descriptive: early}
	rep := buildReport(runs, nil, "case")
	if len(rep.Groups) > 0 {
		g := rep.Groups[0]
		out.Pass, out.Deciding, out.Advising, out.Metrics, out.CostUSD = g.Pass, fileAssertions(g.Deciding), fileAssertions(g.Advising), g.Metrics, g.Cost.TotalUSD
		out.CutAfterPass = g.CutAfterPass
	} else {
		out.Pass = rateOf(0, 0)
	}
	return out
}

// manifest lists the candidate: each overlay's and skill's files with their hashes, the shims,
// and each package with its file's hash.
func manifest(cfg FixConfig) (fixManifest, error) {
	m := fixManifest{Cassette: cfg.Cassette, Shims: cfg.Shims, PageURLs: cfg.PageURLs, NoLivePackage: cfg.NoLivePackage && len(cfg.Packages) > 0}
	for _, pg := range cfg.Pages {
		files, err := hashTree(pg.Dir)
		if err != nil {
			return m, fmt.Errorf("-pages %s: %w", pg.Dir, err)
		}
		m.Pages = append(m.Pages, fixManifestPage{FixPage: pg, Files: files})
	}
	for _, sk := range cfg.Skills {
		files, err := hashTree(sk.Dir)
		if err != nil {
			return m, fmt.Errorf("-skill %s: %w", sk.Dir, err)
		}
		m.Skills = append(m.Skills, fixManifestSkill{FixSkill: sk, Files: files})
	}
	for _, f := range cfg.Files {
		files, err := hashTree(f.Host)
		if err != nil {
			return m, fmt.Errorf("-files %s: %w", f.Host, err)
		}
		if fi, err := os.Stat(f.Host); err == nil && !fi.IsDir() {
			files = map[string]string{"": files["."]}
		}
		m.Files = append(m.Files, fixManifestFiles{FixFile: f, Files: files})
	}
	for _, p := range cfg.Packages {
		mp := fixManifestPackage{FixPackage: p}
		if p.File != "" {
			b, err := os.ReadFile(p.File)
			if err != nil {
				return m, fmt.Errorf("-package %s: %w", p.File, err)
			}
			sum := sha256.Sum256(b)
			mp.SHA256 = hex.EncodeToString(sum[:])
		}
		m.Packages = append(m.Packages, mp)
	}
	return m, nil
}

// noLivePackageNote is fix's note for -no-live-package: the live side started without the
// packages, so a better result may only mean they were installed for the candidate ("" otherwise).
func noLivePackageNote(cfg FixConfig) string {
	if !cfg.NoLivePackage || len(cfg.Packages) == 0 {
		return ""
	}
	var names []string
	for _, p := range cfg.Packages {
		names = append(names, p.Manager+":"+p.Name)
	}
	return "the live runs started without " + strings.Join(names, ", ") + " (-no-live-package), which your change's runs had installed: a better result may only mean the package was there"
}

// hashTree is every regular file under dir, by its slash-separated path, with its SHA-256.
func hashTree(dir string) (map[string]string, error) {
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		sum := sha256.Sum256(b)
		files[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	return files, err
}

func printFixPlan(w io.Writer, cfg FixConfig, out FixOutput) {
	head := fmt.Sprintf("fix %s on %s", cfg.Case.ID, cfg.Harness)
	if cfg.Model != "" {
		head += " (" + cfg.Model + ")"
	}
	if cfg.Wording != "" {
		head += ", wording " + cfg.Wording
	}
	fmt.Fprintf(w, "%s: a recording run, then up to %d runs per arm, baseline then candidate\n", head, cfg.N)
	for _, p := range out.Manifest.Pages {
		fmt.Fprintf(w, "candidate pages: %s from %s (%d files)\n", p.Prefix, p.Dir, len(p.Files))
	}
	for _, u := range out.Manifest.PageURLs {
		fmt.Fprintf(w, "candidate pages: %s from the preview %s, live\n", u.Origin, u.Preview)
	}
	for _, s := range out.Manifest.Shims {
		fmt.Fprintf(w, "candidate shim: %s\n", s)
	}
	for _, p := range out.Manifest.Packages {
		what := p.Version
		if p.File != "" {
			what = p.File + " (sha256 " + p.SHA256 + ")"
		}
		live := ""
		switch {
		case cfg.NoLivePackage:
			live = "; the live runs start without it (-no-live-package)"
		case p.Released != "":
			live = "; the live runs: " + p.Released
		}
		fmt.Fprintf(w, "candidate package: %s %s at %s, installed after Prepare%s\n", p.Manager, p.Name, what, live)
	}
	for _, sk := range out.Manifest.Skills {
		fmt.Fprintf(w, "candidate skill: %s from %s (%d files)\n", sk.Name, sk.Dir, len(sk.Files))
	}
	fmt.Fprintf(w, "cassette: %s", out.Manifest.Cassette)
	if cfg.Strict {
		fmt.Fprint(w, " (strict: misses after the recording run are 504s)")
	}
	fmt.Fprintln(w)
	e := out.Estimate
	if e.HistoryNote != "" {
		fmt.Fprintln(w, "note:", e.HistoryNote)
	}
	fmt.Fprintf(w, "estimated cost per run: %s (%s)\n", usd(e.PerRunUSD), e.Source)
	fmt.Fprintf(w, "expected: %s if all %d runs are made (fix stops sooner once the e-value reaches %d)", usd(e.MaxUSD), e.MaxRuns, FixStop)
	if cfg.Budget > 0 {
		fmt.Fprintf(w, "; the runs stop once they've spent $%.2f", cfg.Budget)
	}
	fmt.Fprintln(w)
	rec := outrec.Estimate{Stage: "use", Planned: fmt.Sprintf("%s: 1 recording run, then up to %s of live and your change", cfg.Case.ID, textfmt.Plural(cfg.N, "pair")),
		Harnesses: []string{cfg.Harness}, USD: e.MaxUSD, Unknown: e.PerRunUSD == nil, PricedAt: e.Source, PerRunUSD: e.PerRunUSD, Pairs: cfg.N}
	if cfg.Budget > 0 {
		rec.CapUSD = outrec.USD(cfg.Budget)
	}
	WriteRecord(outrec.Record{Kind: outrec.KindEstimate, Estimate: &rec})
}

func fixLine(arm string, i int, r reportRun) string {
	line := strings.Replace(repeatLine(r, i), r.Case+"  "+r.Harness, arm+" "+r.Case, 1)
	if r.Incomplete == "" && r.Stopped != "" && !r.CutAfterPass && r.State != verdict.StateVoid { // repeatLine notes a cut after a pass
		line += "  (stopped by its " + r.Stopped + ": a failure)"
	}
	return line
}

// onChecks is a counted fix run graded on the case's own checks, proof or not: both arms meet the
// same checks, so fix compares them on those (a limit stop a failure: limitFails), and a run sax
// test counts as not graded (nothing proved the task) passes when its checks held. A run that
// settled fail fails, its checks held or not (the agent asked for the key it had, or never made a
// call with it), and a run that settled void (the test's own fault: a rate limit, a guard, a
// stand-in key …) passes nothing and drops its pair (fixVoid, pairOutcome).
func onChecks(rr reportRun) reportRun {
	if rr.Incomplete != "" || rr.Error != "" {
		return rr
	}
	switch rr.State {
	case verdict.StateVoid, verdict.StateFail:
		rr.Passed, rr.ChecksPassed = false, false
		return rr
	}
	rr.Passed, rr.State = rr.ChecksPassed, verdict.StateFail
	if rr.Passed {
		rr.State = verdict.StatePass
	}
	return rr
}

// fixVoid is why a counted fix run is void (its VoidKind: "rate limit", "guard", …), "" when it
// isn't: one that errored or was incomplete is dropped for that, not as void.
func fixVoid(rr reportRun) string {
	if rr.Error != "" || rr.Incomplete != "" || rr.State != verdict.StateVoid {
		return ""
	}
	return cmp.Or(rr.VoidKind, "void")
}

// armRun is a fix run as its arm counts it: a recording run any limit stopped is incomplete whatever
// its verdict (its cassette may lack what it didn't reach); the arms' runs go through limitFails.
func armRun(arm string, rr reportRun, r *rec.Record) reportRun {
	if arm != "record" {
		return limitFails(rr)
	}
	if r != nil && r.Incomplete != "" && rr.Error == "" {
		rr.Incomplete, rr.CutAfterPass, rr.Passed, rr.ChecksPassed = r.Incomplete, false, false, false
	}
	return rr
}

// limitFails counts a run a case limit stopped (its turns, time or spend) as a failure, not an
// incomplete run: the agent needed more than the case allows, which is what a candidate may
// change (an agent that stops to ask runs past a one-turn case). A run stopped by the suite's
// budget, or one sax couldn't observe (a fault after the limit's stop: LaterFault, a record lost
// after it), stays incomplete and its pair is dropped. A run the spend limit cut off after its
// requirements held keeps its verdict (verdict.CutAfterPass).
func limitFails(r reportRun) reportRun {
	if r.CutAfterPass || r.LaterFault {
		return r // decided on what was recorded before the cut, or not observed whole: as it is
	}
	switch r.Stopped {
	case "turn limit", "timeout", "usd limit":
		if r.Error != "" {
			return r
		}
		if r.Incomplete == "" {
			// Settled on the whole record (the request cap decided it): a failure, or void as it settled.
			r.Passed, r.ChecksPassed = false, false
			if r.State != verdict.StateVoid {
				r.State = verdict.StateFail
			}
			return r
		}
		// Settled void for the stop (the record incomplete): the stop is a failure, which a fault of
		// the test's own voids as it voids any other (verdict.FailureVoid).
		r.Incomplete, r.Passed, r.ChecksPassed, r.State, r.VoidKind = "", false, false, verdict.StateFail, ""
		r.StateWhy = "stopped by its " + r.Stopped
		if f, ok := verdict.FailureVoid(r.Faults); ok {
			r.State, r.VoidKind = verdict.StateVoid, cmp.Or(f.Subkind, "void")
			r.StateWhy = "void (" + f.Kind + "/" + f.Subkind + "): stopped by its " + r.Stopped + ", after " + f.Note
		}
	}
	return r
}

// fixGitRefusal applies the frozen-cases rule: a candidate is measured against frozen cases, so fix
// refuses when git shows uncommitted or branch changes in both the suite's folder and a
// candidate's folder (its pages, a skill, a package file's folder, -files' folder). When the suite's folder, or a
// candidate's, isn't in a git repository, the check can't be made: skipped says so.
func fixGitRefusal(cfg FixConfig) (skipped string, err error) {
	type folder struct{ what, dir string }
	var cands []folder
	for _, pg := range cfg.Pages {
		cands = append(cands, folder{"pages", pg.Dir})
	}
	for _, sk := range cfg.Skills {
		cands = append(cands, folder{"skill", sk.Dir})
	}
	for _, p := range cfg.Packages {
		if p.File != "" {
			cands = append(cands, folder{"package", filepath.Dir(p.File)})
		}
	}
	for _, f := range cfg.Files {
		dir := f.Host
		if fi, err := os.Stat(dir); err == nil && !fi.IsDir() {
			dir = filepath.Dir(dir)
		}
		cands = append(cands, folder{"files", dir})
	}
	if len(cands) == 0 {
		return "", nil
	}
	git := cfg.git
	if git == nil {
		git = runGit
	}
	suite, inGit, err := dirChanges(git, cfg.SuiteDir, cfg.GitBase)
	if err != nil {
		return "", err
	}
	if !inGit {
		return fmt.Sprintf("the frozen-cases check was skipped: the suite's folder %s isn't in a git repository, so fix can't tell whether the cases changed with the candidate", cfg.SuiteDir), nil
	}
	if len(suite) == 0 {
		return "", nil
	}
	var outside []string
	for _, c := range cands {
		pc, inGit, err := dirChanges(git, c.dir, cfg.GitBase)
		if err != nil {
			return "", err
		}
		if !inGit {
			outside = append(outside, c.dir)
			continue
		}
		if len(pc) > 0 {
			return "", fmt.Errorf("refused: git shows changes in both the suite (%s: %s) and the candidate's %s (%s: %s); cases stay frozen while a candidate varies, so commit the suite's changes to the base branch first, or measure the candidate from a clean suite (the frozen-cases rule)",
				cfg.SuiteDir, suite[0], c.what, c.dir, pc[0])
		}
	}
	if len(outside) > 0 {
		return fmt.Sprintf("the frozen-cases check was skipped for %s: not in a git repository, while the suite has changes (%s)", strings.Join(outside, ", "), suite[0]), nil
	}
	return "", nil
}

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	b, err := cmd.Output()
	return string(b), err
}

// DirChanges lists dir's uncommitted changes (untracked files included) and its changes since
// the merge base with base (main, else master, when base is ""). inGit is false for a folder
// outside git, which has none.
func DirChanges(dir, base string) (changes []string, inGit bool, err error) {
	return dirChanges(runGit, dir, base)
}

// dirChanges lists dir's uncommitted changes (untracked files included) and its changes since
// the merge base with base (main, else master, when base is ""). inGit is false for a folder
// outside git, which has none.
func dirChanges(git func(string, ...string) (string, error), dir, base string) (changes []string, inGit bool, err error) {
	if _, err := git(dir, "rev-parse", "--show-toplevel"); err != nil {
		return nil, false, nil
	}
	out, err := gitChanges(git, dir, base)
	return out, true, err
}

func gitChanges(git func(string, ...string) (string, error), dir, base string) ([]string, error) {
	if strings.HasPrefix(base, "-") {
		return nil, fmt.Errorf("-base: refusing %q", base)
	}
	var out []string
	st, err := git(dir, "status", "--porcelain", "-z", "--untracked-files=all", "--", ".")
	if err != nil {
		return nil, fmt.Errorf("git status in %s: %v", dir, err)
	}
	// Each entry is "XY path" (X or Y may be a space), NUL-ended, paths unquoted; a rename or
	// copy is followed by its original path as an entry of its own.
	entries := strings.Split(st, "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 || e[2] != ' ' {
			continue
		}
		out = append(out, e[3:])
		if e[0] == 'R' || e[0] == 'C' || e[1] == 'R' || e[1] == 'C' {
			if i+1 < len(entries) && entries[i+1] != "" {
				out = append(out, entries[i+1])
			}
			i++
		}
	}
	if base == "" {
		for _, b := range []string{"main", "master"} {
			if _, err := git(dir, "rev-parse", "--verify", "--quiet", b+"^{commit}"); err == nil {
				base = b
				break
			}
		}
	} else if _, err := git(dir, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
		return nil, fmt.Errorf("-base %s isn't a revision in %s", base, dir)
	}
	if base != "" {
		d, err := git(dir, "diff", "--name-only", base+"...HEAD", "--", ".")
		if err != nil {
			return nil, fmt.Errorf("git diff %s...HEAD in %s: %v", base, dir, err)
		}
		for _, l := range strings.Split(d, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				out = append(out, l)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// fixCosts is what fix expects its next run to cost, for the spend gate: the estimate (from other
// runs, or a typical run at the model's price) until fix has made a complete, priced run, then
// what its runs have cost on average.
type fixCosts struct {
	estimate float64
	usd      float64 // what the complete, priced runs cost
	n        int
}

func (c *fixCosts) add(rr reportRun) {
	if rr.Error == "" && rr.Incomplete == "" && !rr.Unpriced && rr.JudgeUnpr == "" && rr.CostUSD > 0 {
		c.usd += rr.CostUSD
		c.n++
	}
}

// expect is a run of arm's expected cost, and what it covers: a baseline's is its pair's (its
// candidate must follow), so a pair isn't begun that the budget can't finish.
func (c *fixCosts) expect(arm string) (float64, string) {
	e := c.estimate
	if c.n > 0 {
		e = c.usd / float64(c.n)
	}
	if arm == "baseline" && e > 0 {
		return 2 * e, "a pair of runs (baseline and candidate)"
	}
	return e, ""
}
