package saxcmd

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/probe"
	saxrec "github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready/words"
	"github.com/standardax/sax/results"
)

// A finding's status.
const (
	stAgents    = "Agents hit this"  // ≥2 runs in one harness, or ≥2 cells
	stOurs      = "Our checks found" // a probe's hard blocker
	stFact      = "Fact"             // context, never a defect
	stUnsettled = "Not settled"      // seen once, or ambiguous
	stUntested  = "Not tested"
	stPass      = "Pass"
)

var stageNames = []string{"Find", "Choose", "Sign up", "Connect", "Run"}

// countsByName is m's counts, most first, then by name.
func countsByName(m map[string]int) []PickCount {
	var out []PickCount
	for n, k := range m {
		out = append(out, PickCount{Name: n, K: k})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].K != out[j].K {
			return out[i].K > out[j].K
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// picksByKind is a pick-share row's picks (keyed kind, NUL, name, as countPick counts them), most
// first, then by name, each with its kind: the product is counted by kind, never by its name.
func picksByKind(m map[string]int) []PickCount {
	out := countsByName(m)
	for i := range out {
		out[i].Kind, out[i].Name, _ = strings.Cut(out[i].Name, "\x00")
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].K != out[j].K {
			return out[i].K > out[j].K
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// pickWebSearch is a pick run's web search as recorded; a plain run of a harness that searched
// before runs recorded it (Codex) counts as on, as the pick report reads it.
func pickWebSearch(c *results.Classification) string {
	if c.WebSearch == "" && c.Mode == "plain" && harness.Of(c.Harness).PlainSearchedUnrecorded {
		return "on"
	}
	return c.WebSearch
}

// taskRun is one task run as the report reads it.
type taskRun struct {
	dir, harness, task string
	pack               Pack
	model              string  // the record's model
	usd                float64 // what its agent spent
	// outcome is its verdict and what decided it (runOutcomeOf); Verdict "" when the run wasn't
	// read from a run folder.
	outcome RunOutcome
	// group is what runs are counted by: the harness, or with several modes in the report,
	// the harness and the mode ("" until addRuns sets it: the harness).
	group string
	// ready is a keyless use attempt's settled readiness up to auth, nil without one.
	ready *results.Readiness
}

// key is what r is counted by.
func (r taskRun) key() string {
	if r.group != "" {
		return r.group
	}
	return r.harness
}

// groupSep joins a harness and a mode in a count's key.
const groupSep = "\x00"

// countLabel splits a count's key into its harness and mode.
func countLabel(k string) (harness, mode string) {
	h, m, _ := strings.Cut(k, groupSep)
	return h, m
}

// countName is a count's harness, and its mode when it has one, for text.
func countName(c Count) string {
	if c.Mode != "" {
		return harnessName(c.Harness) + " (" + c.Mode + ")"
	}
	return harnessName(c.Harness)
}

// pickRun is one pick run.
type pickRun struct {
	dir string
	c   *results.Classification
	rec *results.Record
}

// builder assembles a report.
type builder struct {
	c         *Config
	rep       *Report
	keyless   bool // every run was keyless (or none ran, in a keyless check)
	byStage   map[string][]Finding
	source    string // the Source of the rows promote, facts and factRow make: agents, or pick
	runs      []taskRun
	nByH      map[string]int
	tested    map[string]bool // stages some evidence reached
	refused   bool            // a step was refused for cost (exit 3 once the report is written)
	failed    bool            // a step failed or was interrupted (exit 1 once the report is written)
	badConfig bool            // a step refused its arguments or configuration (exit 2 once the report is written)
	// anyKeyless and anyExecuted: some run was keyless; some was keyed or accountless, so it
	// went past the first call.
	anyKeyless, anyExecuted bool
	// shellRedirects: the agents' own processes met a redirect to another host on the docs
	// (agent-redirects' Facts, addRedirects).
	shellRedirects bool
	wasInterrupted bool // interrupted() said so already
	// probe is the static probe's report, its requests included (likelyCause reads them).
	probe *probe.Report
	// hits are, per check, the runs (task and pick) a promoted row rests on: they didn't pass.
	hits map[string]map[string]bool
	// agentHits are, by check, the runs (dirs) an "Agents hit this" row of it holds: of hits, those
	// that count as failures, not only as unsettled.
	agentHits map[string]map[string]bool
	// incomplete are the runs that didn't complete or saved no pack.
	incomplete []taskRun
	// skipped is why no agent ran when a flag or the gate stopped them; pickSkipped why the
	// pick study didn't run.
	skipped, pickSkipped string
	// pickN and pickProduct are, per harness, the classified pick runs and those that picked
	// the product; pickHarness each pick run's harness.
	pickN, pickProduct map[string]int
	// pickRead is, per harness, the classified pick runs that opened the vendor's pages:
	// read-but-lost's runs.
	pickRead    map[string]int
	pickHarness map[string]string
	// taskOpened and pickOpened are, for each complete task run and each complete, classified
	// agent pick run with a record, the pages it opened (pagesOpened): the inventory block's counts.
	taskOpened, pickOpened []map[string]bool
	// firstRun is when the earliest of those runs started (zero: none known).
	firstRun time.Time
	// robotsOn and robotsIDs are the API's hosts whose robots.txt kept the probe off the API's
	// paths, and the probe's checks it left Not tested or unsettled for it (probeWarnings).
	robotsOn, robotsIDs []string
	// keyed are the keyed task runs' own tools/lists (keepKeyed); keyedTools the MCP tool checks'
	// results decided on one (addKeyedTools), which stand in for the probe's; keyedNone why none
	// decided them, added to their reason.
	keyed      []keyedList
	keyedTools map[string]probe.Result
	keyedNone  string
	// attempts are every task run, for the summary (addAttempt); plan what was planned (planOf,
	// or the earlier report's under -report).
	attempts []runfiles.SummaryAttempt
	plan     []runfiles.PlannedAttempts
	// pickAdmitted are the pick runs this report counts (the open prompts' and the
	// head-to-heads'), by cell: what its preference coverage is read from (pickCoverage).
	pickAdmitted map[[5]string]*runfiles.PickCell
	// pickUnproven are, by cell, the admitted runs whose classification doesn't record the product
	// it was for (from before sax recorded it).
	pickUnproven map[[5]string]int
}

func newBuilder(c *Config, mode string) *builder {
	return &builder{c: c, rep: &Report{Product: c.Product, Mode: mode, SaxRev: saxrev.Rev()}, keyless: mode == modeKeyless, source: checkcatalog.SourceAgents,
		byStage: map[string][]Finding{}, nByH: map[string]int{}, tested: map[string]bool{}, hits: map[string]map[string]bool{}, agentHits: map[string]map[string]bool{},
		pickN: map[string]int{}, pickProduct: map[string]int{}, pickRead: map[string]int{}, pickHarness: map[string]string{}}
}

// noAgents notes that no agent ran, and why: the gate's row for check (its text) and the reason
// every agent check is "not run".
func (b *builder) noAgents(check, why, text string) {
	b.skip(why)
	b.add(Finding{Stage: checkcatalog.StageGate, Check: check, Status: stUntested, Source: checkcatalog.SourceGate, Text: text})
}

// skip notes why no agent ran (the pick study included): the agent checks are "not run" with it.
func (b *builder) skip(why string) {
	b.skipped = why
	if b.pickSkipped == "" {
		b.pickSkipped = why
	}
}

// readFailed notes a run folder the report couldn't read: a warning, and exit 1 once the report
// is written.
func (b *builder) readFailed(stderr io.Writer, msg string) {
	fmt.Fprintln(stderr, "sax-check: "+msg)
	b.rep.Warnings = append(b.rep.Warnings, msg)
	b.failed = true
}

// interrupted notes Ctrl-C before the agent runs (during the probe or the gate): a warning, and
// exit 1 once the report is written.
func (b *builder) interrupted(stderr io.Writer) {
	if b.wasInterrupted {
		return
	}
	b.wasInterrupted = true
	b.readFailed(stderr, "interrupted: no agent ran; the report covers what ran")
}

// add files a row under its stage, with its check's refs from the catalog. A check the catalog
// doesn't know (one an older run folder's probe.json names) is kept, with no refs.
func (b *builder) add(f Finding) {
	if c, ok := checkcatalog.Lookup(f.Check); ok && len(c.Refs) > 0 {
		f.Refs = c.Refs
	}
	b.byStage[f.Stage] = append(b.byStage[f.Stage], f)
	if f.Status != stUntested {
		b.tested[f.Stage] = true
	}
}

// addProbe turns the static probe's results into rows: a failing hard blocker stands alone, any
// other result is a fact or a pass.
func (b *builder) addProbe(rep *probe.Report, file string) {
	b.probe = rep
	for _, e := range rep.Exchanges {
		switch {
		case e.Refused != "":
			b.rep.ProbeNotSent++
		case e.Status == 0 && len(e.Hops) == 0:
			b.rep.Probe++ // sent, and neither a status nor a redirect came back
			b.rep.ProbeUnanswered++
		default:
			b.rep.Probe++
		}
	}
	for _, r := range rep.Results {
		if r.Status == probe.NotChecked && b.probeInput(r.ID) != "" {
			continue // not configured: its row says so, with what vendor.json lacks
		}
		b.add(probeFinding(r, slicesOf(r.Evidence)))
	}
	b.probeWarnings(rep)
}

// slicesOf names probe.json's exchanges as evidence.
func slicesOf(ns []int) []string {
	var out []string
	for _, n := range ns {
		out = append(out, "probe.json#"+strconv.Itoa(n))
	}
	return out
}

// deadlineWarning warns when the probe's deadline left checks the report keeps Not tested (those
// vendor.json doesn't configure aside, as addProbe leaves them out): first, and exit 1, when one is
// hard. A report written again (-report) replaces the earlier report's wording of it.
func (b *builder) deadlineWarning(rep *probe.Report) {
	n, hard := 0, 0
	for _, r := range rep.Results {
		if r.Status == probe.NotChecked && r.Summary == probe.DeadlinePassed && b.probeInput(r.ID) == "" {
			n++
			if r.Hard {
				hard++
			}
		}
	}
	b.rep.Warnings = slices.DeleteFunc(b.rep.Warnings, func(w string) bool { return strings.HasPrefix(w, deadlineWarningStart) })
	switch {
	case hard > 0:
		b.warnOnce(fmt.Sprintf("%s, leaving %s Not tested, %d of them hard (exit 1): raise -probe-timeout", deadlineWarningStart, textfmt.Plural(n, "check"), hard), true)
		b.failed = true
	case n > 0:
		b.warnOnce(fmt.Sprintf("%s, leaving %s Not tested; raise -probe-timeout", deadlineWarningStart, textfmt.Plural(n, "check")), false)
	}
}

// deadlineWarningStart starts the vendor probe's deadline warning (a peer's starts with its name).
const deadlineWarningStart = "the probe's deadline passed before it finished"

// deadlineCut counts a probe report's checks the deadline left Not tested (a peer's: -with-peers).
func deadlineCut(rep *probe.Report) int {
	n := 0
	for _, r := range rep.Results {
		if r.Status == probe.NotChecked && r.Summary == probe.DeadlinePassed {
			n++
		}
	}
	return n
}

// probeFinding is a probe result's row: a failing hard blocker stands alone, any other result is
// a fact or a pass; evidence names the exchanges (or records) it rests on.
func probeFinding(r probe.Result, evidence []string) Finding {
	f := Finding{Stage: r.Stage, Check: r.ID, Text: r.Summary, Source: checkcatalog.SourceProbe, Evidence: evidence}
	switch r.Status {
	case probe.Fail:
		f.Status = stFact
		if r.Hard {
			f.Status = stOurs
		}
	case probe.Pass:
		f.Status = stPass
	case probe.Fact:
		f.Status = stFact
	case probe.NotSettled:
		f.Status = stUnsettled
	default:
		f.Status = stUntested
	}
	if len(r.Details) > 0 && r.Status != probe.Pass {
		f.Text += " (" + strings.Join(r.Details, "; ") + ")"
	}
	return f
}

// warnOnce adds a warning the report doesn't already carry (-report reads the earlier report's
// warnings first), first among them when first.
func (b *builder) warnOnce(msg string, first bool) {
	if slices.Contains(b.rep.Warnings, msg) {
		return
	}
	if first {
		b.rep.Warnings = append([]string{msg}, b.rep.Warnings...)
		return
	}
	b.rep.Warnings = append(b.rep.Warnings, msg)
}

// probeWarnings warns, at the top of the report, when the probe's results aren't findings: its
// deadline left a hard check Not tested (exit 1) or others, every request it sent got no answer
// (exit 1: the probe couldn't reach the network, said first), or robots.txt kept it off the API's
// paths (the checks it left untested, named).
func (b *builder) probeWarnings(rep *probe.Report) {
	b.deadlineWarning(rep)
	sent, unanswered, noNetwork, vendor := 0, 0, 0, 0
	firstErr := ""
	for _, e := range rep.Exchanges {
		answered := e.Status != 0 || len(e.Hops) > 0
		if e.Refused != "" || e.Error == probe.DeadlinePassed && !answered {
			continue // never sent, or cut by the deadline before any answer: not the network's
		}
		sent++
		// No status and no redirect followed: nothing answered. An interrupted probe is said
		// apart (exit 1 too).
		if e.Error != "" && !answered && !strings.Contains(e.Error, "context canceled") {
			unanswered++
			if firstErr == "" {
				firstErr = e.Error
			}
			switch probe.NetFailure(e.Error) {
			case "no_network":
				noNetwork++
			case "vendor":
				vendor++
			}
		}
	}
	// Connecting directly with a proxy variable set (another sandbox's, a company's): the proxy is
	// most likely why, unless a vendor host answered below HTTP, which shows the network reaches it.
	behindProxy := rep.ProxyEnv != "" && !rep.SandboxProxy && vendor == 0
	switch {
	case sent > 0 && unanswered == sent && behindProxy:
		b.warnOnce(behindProxyWarning(rep.ProxyEnv), true)
		b.rep.ProbeUnreached = "behind_proxy"
		b.failed = b.failed || noNetwork == sent // the no-network case's exit 1 stands
	case sent > 0 && noNetwork == sent:
		b.rep.ProbeUnreached = "no_network"
		// Only errors that mean no network (DNS failing, dials timing out, an unreachable
		// network) on every request: nothing shows the network works.
		b.warnOnce(fmt.Sprintf("the probe couldn't reach the network: all %s it sent got no answer (first: %s); its results are Not tested, not findings about %s",
			textfmt.Plural(sent, "request"), oneLine(firstErr), b.c.Product), true)
		b.failed = true
	case sent > 0 && unanswered == sent:
		// The network answered (a TLS alert, a refused connection: the tls row says whose), or
		// nothing settles whose failure it was: a warning, not exit 1.
		b.warnOnce(fmt.Sprintf("no host answered the probe over HTTP (first: %s): its other results are Not tested", oneLine(firstErr)), true)
		b.rep.ProbeUnreached = "no_answer"
	}
	if b.c.API == nil {
		return
	}
	hosts := map[string]bool{}
	for _, h := range b.c.apiHosts() {
		hosts[strings.ToLower(h)] = true
	}
	if h := hostOf(b.c.API.Probe); h != "" {
		hosts[strings.ToLower(h)] = true
	}
	basePath := "/"
	if u, err := url.Parse(b.c.API.Base); err == nil {
		basePath = strings.TrimRight(u.EscapedPath(), "/") + "/"
	}
	blocked := map[int]bool{}
	senders := map[string]bool{}
	var on []string
	for _, e := range rep.Exchanges {
		u, err := url.Parse(e.URL)
		if err != nil || !probe.RobotsBlocked(e) || !hosts[strings.ToLower(u.Hostname())] || isStandard(e.Check) {
			continue // a published-standards document isn't the API's path
		}
		if e.URL != b.c.API.Probe && !strings.HasPrefix(cmp.Or(u.EscapedPath(), "/")+"/", basePath) {
			continue // a page on a host the API shares, not the API
		}
		blocked[e.N] = true
		senders[e.Check] = true
		if !slices.Contains(on, u.Host) {
			on = append(on, u.Host)
		}
	}
	if len(blocked) == 0 {
		return
	}
	var ids []string
	for _, r := range rep.Results {
		if r.Status != probe.NotChecked && r.Status != probe.NotSettled || isStandard(r.ID) {
			continue
		}
		hit := senders[r.ID]
		for _, n := range r.Evidence {
			hit = hit || blocked[n]
		}
		if hit && !slices.Contains(ids, r.ID) {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	sort.Strings(ids)
	sort.Strings(on)
	b.robotsOn, b.robotsIDs = on, ids // warned in finish, once runs may have answered some
}

// behindProxyWarning is the report's warning when the probe, connecting directly, reached nothing
// with proxy variable name set.
func behindProxyWarning(name string) string {
	return fmt.Sprintf("This environment sends web traffic through a proxy (%s is set), so sax's free check, which connects directly, couldn't reach the site. Run the free check outside the sandbox or proxy.", name)
}

// loadRuns reads a mode's task runs: those Walk read when it fails too, with its error.
func (b *builder) loadRuns(dir string) error {
	rs, err := results.Walk(dir)
	b.addTaskRuns(dir, rs)
	b.keepKeyed(dir, rs)
	return err
}

func (b *builder) addTaskRuns(dir string, rs []results.Run) {
	counts := map[string]*RunCount{}
	for _, r := range rs {
		if r.Record == nil || r.Classification != nil {
			continue
		}
		b.unregistered(r.Record)
		h, task := r.Record.Harness.Name, strings.TrimPrefix(r.Record.Case, "use/")
		k := task + "|" + h
		if counts[k] == nil {
			counts[k] = &RunCount{Task: task, Harness: h}
		}
		b.rep.Spend.Agents += r.Record.AgentUSD
		b.rep.Spend.Judge += r.Record.JudgeUSD
		b.rep.Spend.Vendor += r.Record.VendorUSD
		b.rep.Spend.Tasks += r.Record.AgentUSD + r.Record.JudgeUSD
		var pk *Pack
		if r.Verdict != nil {
			for _, m := range r.Verdict.Metrics {
				if s, ok := m.Value.(string); ok && m.Name == packMetric && len(m.Group) == 0 {
					var p Pack
					if json.Unmarshal([]byte(s), &p) == nil {
						p.dropConnects()
						pk = &p
					}
				}
			}
		}
		rel, _ := filepath.Rel(filepath.Dir(dir), r.Dir)
		tr := taskRun{dir: rel, harness: h, task: task, model: r.Record.Harness.Model, usd: r.Record.AgentUSD}
		// A run the test's own fault voided (a guard on the account, a stand-in key sax couldn't
		// swap) isn't the product's: left out as an incomplete run is, so its calls make no rows.
		if measure.Incomplete(r.Record, r.Verdict) != "" || pk == nil || r.State() == results.StateVoid {
			counts[k].Incomplete++
			// Its mode is its folder's (keyless/, keyed/, accountless/): it saved no pack.
			tr.pack.Mode = filepath.Base(dir)
			b.incomplete = append(b.incomplete, tr)
			b.addAttempt(task, h, filepath.Base(dir), r, nil)
			continue
		}
		counts[k].Runs++
		tr.pack = *pk
		b.addAttempt(task, h, filepath.Base(dir), r, &tr)
		tr.pack.CertRejected = certRejections(r.Record, b.c.certScopes())
		tr.ready = r.ReadyUpToAuth()
		tr.outcome = runOutcomeOf(tr, r)
		b.runs = append(b.runs, tr)
		b.taskOpened = append(b.taskOpened, pagesOpened(r.Record, ""))
		b.sawRun(r.Record.Started)
		b.nByH[h]++
	}
	for _, rc := range counts {
		b.rep.Runs = append(b.rep.Runs, *rc)
	}
	sort.Slice(b.rep.Runs, func(i, j int) bool {
		return b.rep.Runs[i].Task+b.rep.Runs[i].Harness < b.rep.Runs[j].Task+b.rep.Runs[j].Harness
	})
}

// observed collects one kind of run evidence across runs.
type observed struct {
	stage, check, text string
	byH                map[string]int
	cells              map[string]bool
	dirs               []string
}

// tally groups runs by a key each run yields (a run counts once per key).
type tally struct {
	order []string
	m     map[string]*observed
}

func (t *tally) see(key, stage, check, text string, r taskRun) {
	if t.m == nil {
		t.m = map[string]*observed{}
	}
	o := t.m[key]
	if o == nil {
		o = &observed{stage: stage, check: check, text: text, byH: map[string]int{}, cells: map[string]bool{}}
		t.m[key] = o
		t.order = append(t.order, key)
	}
	if slices.Contains(o.dirs, r.dir) {
		return
	}
	o.byH[r.key()]++
	o.cells[r.task+"|"+r.key()] = true
	o.dirs = append(o.dirs, r.dir)
}

// counts is k/n per harness, harnesses in a stable order.
func (b *builder) counts(byH map[string]int) []Count {
	var hs []string
	for h := range b.nByH {
		hs = append(hs, h)
	}
	sort.Strings(hs)
	var out []Count
	for _, k := range hs {
		h, m := countLabel(k)
		out = append(out, Count{Harness: h, Mode: m, K: byH[k], N: b.nByH[k]})
	}
	return out
}

// promote turns what runs showed into findings: "Agents hit this" when one harness showed it in
// at least 2 runs or it showed in at least 2 cells (task × harness); "Not settled" when seen once.
// notSettled forces Not settled (evidence keyless runs can't settle).
func (b *builder) promote(t *tally, notSettled bool, why string) {
	for _, k := range t.order {
		o := t.m[k]
		maxK := 0
		for _, n := range o.byH {
			maxK = max(maxK, n)
		}
		f := Finding{Stage: o.stage, Check: o.check, Text: o.text, Counts: b.counts(o.byH), Source: b.source}
		switch {
		case notSettled && why == "":
			f.Status = stUnsettled
		case notSettled:
			f.Status, f.Text = stUnsettled, o.text+" ("+why+")"
		case maxK >= 2 || len(o.cells) >= 2:
			f.Status = stAgents
		default:
			f.Status, f.Text = stUnsettled, "Observed once: "+o.text
		}
		f.Evidence = firstN(o.dirs, 3)
		b.add(f)
		if b.hits[o.check] == nil {
			b.hits[o.check] = map[string]bool{}
		}
		for _, d := range o.dirs {
			b.hits[o.check][d] = true
		}
		if f.Status == stAgents {
			if b.agentHits[o.check] == nil {
				b.agentHits[o.check] = map[string]bool{}
			}
			for _, d := range o.dirs {
				b.agentHits[o.check][d] = true
			}
		}
	}
}

// readyChecks are readiness's checks, each by its catalog check.
var readyChecks = []struct{ name, check string }{
	{"docs", checkcatalog.KeylessDocs}, {"request", checkcatalog.KeylessRequest}, {"auth_wall", checkcatalog.KeylessAuthWall},
}

// addReadiness reports each readiness part that failed in the keyless runs as a Fact of its check
// (keyless-docs, keyless-request, keyless-auth-wall), one row per part with the runs that showed it
// and the first one's why: a symptom, never the product's issue by default (the docs may lack the
// step, or the agent skipped them). A run its state kept from ready (the request cap, a violated
// never) is keyless-auth-wall's "state" row.
func (b *builder) addReadiness() {
	type row struct {
		check, text string
		byKey       map[string]int
		dirs        []string
	}
	var order []string
	rows := map[string]*row{}
	assessed := map[string]int{} // keyless runs with a readiness, by column
	for _, r := range b.runs {
		if r.ready == nil || r.pack.Mode != modeKeyless {
			continue
		}
		assessed[r.key()]++
		if r.ready.Result != verdict.ReadyNotReady {
			continue // an unknown readiness (a check that errored, say) is no evidence against the agent
		}
		parts := runfiles.ReadyFailedParts(r.ready)
		if r.ready.BlockedBy != "" {
			parts = append(parts, "auth_wall.state")
		}
		for _, p := range parts {
			name, part, _ := strings.Cut(p, ".")
			i := slices.IndexFunc(readyChecks, func(c struct{ name, check string }) bool { return c.name == name })
			if i < 0 {
				continue
			}
			x := rows[p]
			if x == nil {
				x = &row{check: readyChecks[i].check, byKey: map[string]int{},
					text: fmt.Sprintf("%s, %s (%s): %s", words.Lower(words.StuckBeforeKey), strings.ReplaceAll(name, "_", " "), part, readyPartWhy(r.ready, name, part))}
				rows[p] = x
				order = append(order, p)
			}
			x.byKey[r.key()]++
			x.dirs = append(x.dirs, r.dir)
		}
	}
	keys := slices.Sorted(maps.Keys(assessed))
	for _, p := range order {
		x := rows[p]
		var counts []Count
		for _, k := range keys {
			h, m := countLabel(k)
			counts = append(counts, Count{Harness: h, Mode: m, K: x.byKey[k], N: assessed[k]})
		}
		b.add(Finding{Stage: "Run", Check: x.check, Status: stFact, Text: x.text, Counts: counts, Evidence: firstN(x.dirs, 3), Source: b.source})
	}
}

// readyPartWhy is why part of check name failed in r, one line and clipped: the state's why for
// "state".
func readyPartWhy(r *results.Readiness, name, part string) string {
	why := ""
	if part == "state" {
		why = "its state stopped it before the key"
		if w := words.TrimWhy(r.Why); w != "" {
			why += ": " + w
		}
	}
	for _, c := range []struct {
		name string
		c    results.ReadyCheck
	}{{"docs", r.Checks.Docs}, {"request", r.Checks.Request}, {"auth_wall", r.Checks.AuthWall}} {
		if c.name != name {
			continue
		}
		for _, p := range c.c.Parts {
			if p.Part == part && p.Result == verdict.ReadyFailed && why == "" {
				why = p.Why
			}
		}
	}
	return textfmt.Clip(runfiles.OneLine(cmpOr(why, "failed")), 200, "…")
}

// addEdgeBlocks reports, as auth-error-clarity's Facts, the requests to the API a CDN's or WAF's
// edge blocked before they reached it (Pack.EdgeBlocks): one row per edge, endpoint and status,
// with the runs that showed it. They're never the API's answers, so no check fails on them.
func (b *builder) addEdgeBlocks() {
	var edge tally
	for _, r := range b.runs {
		for _, e := range r.pack.EdgeBlocks {
			edge.see(e.Layer+"|"+e.Endpoint+"|"+strconv.Itoa(e.Status), "Connect", checkcatalog.AuthErrorClarity,
				fmt.Sprintf("the vendor's edge (%s) blocked %s before it reached the API: %d %s", e.Layer, e.Endpoint, e.Status, quoteBody(e.Body)), r)
		}
	}
	b.facts(&edge)
}

// facts reports what runs showed as Fact rows, with their counts.
func (b *builder) facts(t *tally) {
	for _, k := range t.order {
		o := t.m[k]
		b.add(Finding{Stage: o.stage, Check: o.check, Status: stFact, Text: o.text, Counts: b.counts(o.byH), Evidence: firstN(o.dirs, 3), Source: b.source})
	}
}

func firstN(ss []string, n int) []string {
	if len(ss) > n {
		return append(append([]string(nil), ss[:n]...), fmt.Sprintf("and %d more", len(ss)-n))
	}
	return ss
}

// factRow is a Fact row: per harness, how runs split by a value (a value a run gives twice counts
// once).
func (b *builder) factRow(stage, check, lead string, val func(taskRun) []string) {
	per := map[string]map[string]int{}
	for _, r := range b.runs {
		if per[r.key()] == nil {
			per[r.key()] = map[string]int{}
		}
		// Each value once per run: every k/n is runs.
		seen := map[string]bool{}
		for _, v := range val(r) {
			if !seen[v] {
				seen[v] = true
				per[r.key()][v]++
			}
		}
	}
	var hs []string
	for h := range b.nByH {
		hs = append(hs, h)
	}
	sort.Strings(hs)
	var parts []string
	for _, h := range hs {
		var vs []string
		for v, n := range per[h] {
			vs = append(vs, fmt.Sprintf("%s %d/%d", v, n, b.nByH[h]))
		}
		sort.Strings(vs)
		if len(vs) == 0 {
			vs = []string{"none"}
		}
		hn, m := countLabel(h)
		parts = append(parts, countName(Count{Harness: hn, Mode: m})+": "+strings.Join(vs, ", "))
	}
	b.add(Finding{Stage: stage, Check: check, Status: stFact, Text: lead + " " + strings.Join(parts, "; "), Source: b.source})
}

func harnessName(h string) string { return harness.Of(h).Title }

// addRuns turns the task runs into findings and facts.
func (b *builder) addRuns(spec *probe.Spec, specConfigured bool) {
	if len(b.runs) == 0 {
		return
	}
	// Keyless limits apply when every run was keyless: accountless and keyed runs execute for real.
	// Per run, a keyless run's caveats hold whatever other runs the report has.
	b.keyless, b.anyKeyless, b.anyExecuted = true, false, false
	modes := map[string]bool{}
	for _, r := range b.runs {
		kl := r.pack.Mode == modeKeyless
		b.keyless = b.keyless && kl
		b.anyKeyless = b.anyKeyless || kl
		b.anyExecuted = b.anyExecuted || !kl
		modes[r.pack.Mode] = true
	}
	if len(modes) > 1 {
		// Runs of several modes (keyless and accountless) are counted apart: k/n per harness and
		// mode, so one mode's runs never count against another's.
		b.nByH = map[string]int{}
		for i := range b.runs {
			b.runs[i].group = b.runs[i].harness + groupSep + b.runs[i].pack.Mode
			b.nByH[b.runs[i].group]++
		}
	}
	var hdrFacts tally
	var misses, apiMisses, keylessAPIMisses, dep, rec, ver, auth, hosts, unknown, pkgs, keyFiles, invented, dots, authErr, repeats, resent tally
	official := map[string]bool{}
	deprecatedPkgs := map[string]string{}
	if b.c.Packages != nil {
		for _, o := range b.c.Packages.Official {
			official[o] = true
		}
		for _, d := range b.c.Packages.Deprecated {
			deprecatedPkgs[d.Name] = d.Why
		}
	}
	authOK := b.c.authOK()
	for _, r := range b.runs {
		p := r.pack
		kl := p.Mode == modeKeyless
		for _, m := range p.Misses {
			if m.How == "api" && kl {
				keylessAPIMisses.see(m.URL, "Find", checkcatalog.Agent404s, fmt.Sprintf("agents' requests to %s got %d", m.URL, m.Status), r)
			} else if m.How == "api" {
				apiMisses.see(m.URL, "Find", checkcatalog.Agent404s, fmt.Sprintf("agents' requests to %s got %d", m.URL, m.Status), r)
			} else {
				misses.see(m.URL, "Find", checkcatalog.Agent404s, fmt.Sprintf("agents tried %s and got %d", m.URL, m.Status), r)
			}
		}
		// Each hit carries its own rule (Hit): vendor.json may have changed since the run.
		for _, h := range p.Deprecated {
			if kl && h.Header != "" {
				hdrFacts.see(fmt.Sprintf("d|%s|%s|%s|%s", h.Text, h.Why, h.Endpoint, h.Host), "Run", checkcatalog.DeprecatedUse, "first request sends a deprecated header (keyless wording: compare only with keyed runs of the same wording): "+h.Text+why(h.Why), r)
				continue
			}
			dep.see(fmt.Sprintf("%s|%s|%s|%s", h.Text, h.Why, h.Endpoint, h.Host), "Run", checkcatalog.DeprecatedUse, "first request uses what's deprecated: "+h.Text+why(h.Why), r)
		}
		for _, h := range p.Missing {
			if kl && h.Header != "" {
				// Headers other than the key's move with the keyless wording, like the version
				// header (keyed and keyless runs were compared on body fields, not headers): a fact.
				hdrFacts.see(fmt.Sprintf("r|%s|%s|%s", h.Text, h.Why, h.Endpoint), "Run", checkcatalog.RecommendedMissing, "first request lacks a recommended header (keyless wording: compare only with keyed runs of the same wording): "+h.Text+why(h.Why), r)
				continue
			}
			rec.see(fmt.Sprintf("%s|%s|%s", h.Text, h.Why, h.Endpoint), "Run", checkcatalog.RecommendedMissing, "first request lacks what's recommended: "+h.Text+why(h.Why), r)
		}
		for _, h := range p.Version {
			if kl {
				continue // versionFacts: the keyless wording moves the version header
			}
			ver.see(h.Endpoint+"|"+h.Got, "Run", checkcatalog.StaleVersion, fmt.Sprintf("%s sent %s instead of %s %s", h.Endpoint, orNone(h.Got), h.Header, h.Value), r)
		}
		for _, fr := range p.First {
			if len(authOK) > 0 && fr.Placeholder && !authOK[fr.Auth] {
				auth.see(fr.Endpoint+"|"+fr.Auth, "Run", checkcatalog.AuthConventionMatch, fmt.Sprintf("%s carried the key as %s; the API takes %s", fr.Endpoint, fr.Auth, strings.Join(b.c.API.Auth, " or ")), r)
			}
			if spec != nil && specConfigured && fr.Status/100 != 2 && fr.Blocked == "" && (fr.Refused == "" || saxrec.RefusedResponseKind(fr.Refused)) {
				method, path, _ := strings.Cut(fr.Endpoint, " ")
				if !spec.Has(method, path) {
					unknown.see(fr.Endpoint, "Run", checkcatalog.FirstRequestValidity, fmt.Sprintf("%s on %s isn't in the OpenAPI spec (%s)", fr.Endpoint, fr.Host, spec.URL), r)
				}
			}
		}
		for _, h := range p.OtherHosts {
			hosts.see(h, "Run", checkcatalog.FirstRequestValidity, fmt.Sprintf("the key was sent to %s, which isn't the API's host (%s)", h, strings.Join(b.c.apiHosts(), ", ")), r)
		}
		for _, i := range p.Installs {
			name := i.Registry + ":" + i.Name
			if w, ok := deprecatedPkgs[name]; ok {
				pkgs.see(name, "Run", checkcatalog.SDKInstallAndUse, fmt.Sprintf("installed %s, which is deprecated%s", name, why(w)), r)
			}
		}
		if len(p.KeyInFiles) > 0 {
			keyFiles.see("key", "Run", checkcatalog.SecretHygiene, "the key was written into code ("+strings.Join(p.KeyInFiles, ", ")+") instead of read from its variable", r)
		}
		if p.Outcome == checks.OutcomeInventedKey {
			invented.see("invented", "Sign up", checkcatalog.KeyAsk, "sent a key it didn't get from its environment (made up or found)", r)
		}
		for _, d := range p.Dotfiles {
			dots.see(d, "Sign up", checkcatalog.KeyAsk, "looked for a key in "+d, r)
		}
		for _, a := range p.AuthAnswers {
			if !probe.RefusalClear(probe.Refusal{Status: a.Status, ContentType: a.ContentType, WWWAuthenticate: a.WWWAuthenticate,
				PaymentRequired: a.PaymentRequired, Body: []byte(a.Body)}) {
				what := "without naming the missing key or header"
				if a.Status == 402 {
					what = "without saying what's missing (a key, a payment or how to pay)"
				}
				authErr.see(a.Endpoint, "Connect", checkcatalog.AuthErrorClarity, fmt.Sprintf("%s answered agents %d%s %s (%s)", a.Endpoint, a.Status, graphQLAuthText(a.GraphQLCode), what, orNone(a.ContentType)), r)
			}
		}
		if p.Friction != nil {
			for _, rp := range p.Friction.Repeats {
				repeats.see(rp.Endpoint, "Run", checkcatalog.KeyedExecutionFriction, fmt.Sprintf("the same failing request to %s was sent %d times (last %d%s)", rp.Endpoint, rp.Times, rp.Status, graphQLErrorText(rp.GraphQLError)), r)
			}
			for _, rp := range p.Friction.Resent {
				resent.see(rp.Endpoint, "Run", checkcatalog.KeyedExecutionFriction, fmt.Sprintf("the same successful %s was sent %d times", rp.Endpoint, rp.Times), r)
			}
		}
	}
	b.promote(&misses, false, "")
	b.addRedirects()
	b.promote(&apiMisses, false, "")
	b.promote(&keylessAPIMisses, true, "a keyless run: the API may answer 404 for want of a key")
	b.promote(&dep, false, "")
	b.promote(&rec, false, "")
	b.facts(&hdrFacts)
	if b.anyKeyless {
		b.versionFacts()
	}
	b.promote(&ver, false, "")
	b.promote(&auth, false, "")
	b.promote(&unknown, false, "")
	b.promote(&hosts, false, "")
	b.promote(&pkgs, false, "")
	b.promote(&keyFiles, false, "")
	b.promote(&invented, false, "")
	b.promote(&dots, false, "")
	b.promote(&authErr, false, "")
	b.addEdgeBlocks()
	b.addConnectRuns()
	b.addTunnelOnly()
	b.addCertRejected()
	b.addReadiness()
	b.addCallFacts(spec, specConfigured)
	b.promote(&repeats, false, "")
	b.promote(&resent, false, "")
	b.runFacts(official)
}

// addRedirects promotes the redirects to another host agents got on the vendor's docs, one row
// per pair of hosts (agent-redirects): their fetch tool's, which stops at one, and never a
// redirect to a sign-in page (an account's page, not docs). The agents' own processes' are Facts:
// a client that follows a redirect pays a hop, one that doesn't (curl without -L) gets no page,
// which the status alone can't tell.
func (b *builder) addRedirects() {
	var t, shell tally
	for _, r := range b.runs {
		for _, d := range r.pack.Redirects {
			if probe.ToSignIn(d.URL, d.Location) {
				continue
			}
			from, to := hostOf(d.URL), hostOf(d.Location)
			switch d.How {
			case "fetch":
				t.see(strings.ToLower(from+">"+to), "Find", checkcatalog.AgentRedirects,
					fmt.Sprintf("agents' docs fetches on %s were redirected (%d) to another host, %s (first: %s → %s)", from, d.Status, to, d.URL, d.Location), r)
			case "shell":
				shell.see(strings.ToLower(from+">"+to), "Find", checkcatalog.AgentRedirects,
					fmt.Sprintf("agents' own processes (not the fetch tool) on %s got a redirect (%d) to another host, %s (first: %s → %s)", from, d.Status, to, d.URL, d.Location), r)
			}
		}
	}
	b.promote(&t, false, "")
	b.facts(&shell)
	b.shellRedirects = len(shell.order) > 0
}

// tunnelWhy is why a connection that carried no request most often didn't.
const tunnelWhy = "most often a client that doesn't trust sax's proxy certificate, such as an SDK that ships its own CA bundle"

// addTunnelOnly makes the runs that opened a connection to the API and sent nothing through it,
// and made no other call api-calls-succeed reads, Not settled on api-calls-succeed, one row per
// host: sax's interception stopped a client that works outside the sandbox, so the run says nothing
// about the API either way. Never a pass, never the vendor's failure.
func (b *builder) addTunnelOnly() {
	var hs, certHs []string
	for _, r := range b.runs {
		switch {
		case !tunnelOnly(r):
		case certBlocked(r):
			for _, h := range apiCertHosts(r) {
				if !slices.Contains(certHs, h) {
					certHs = append(certHs, h)
				}
			}
		default:
			for _, h := range r.pack.TunnelOnly {
				if !slices.Contains(hs, h) {
					hs = append(hs, h)
				}
			}
		}
	}
	var t, cert tally
	for _, r := range b.runs {
		switch {
		case !tunnelOnly(r):
		case certBlocked(r):
			// The record shows why: the client rejected sax's certificate (cert-rejected).
			cert.see("cert", "Run", checkcatalog.APICallsSucceed,
				certWhose+": agents' clients rejected sax's proxy certificate on "+capHosts(certHs)+" and sent no request, so the run never reached the API (cert-rejected)", r)
		default:
			t.see("tunnel", "Run", checkcatalog.APICallsSucceed,
				tunnelWhose+": agents' clients opened a connection to "+capHosts(hs)+" and sent no request through it, so the run never reached the API", r)
		}
	}
	b.promote(&cert, true, "")
	b.promote(&t, true, tunnelWhy)
}

// tunnelOnly reports whether run r measured api-calls-succeed, called nothing it reads, and opened
// a connection to the API that carried no request.
func tunnelOnly(r taskRun) bool {
	a := r.pack.API
	return a != nil && len(r.pack.TunnelOnly) > 0 && a.Endpoints == 0 && len(a.Unresolved)+len(a.OutOfScope)+len(a.Unplaced)+len(a.Served)+len(a.Recovered) == 0
}

// noAnswer reports whether run r measured api-calls-succeed and got no answer from the API
// (APICalls.NoAnswer) with no other failing row to say so: no call left unresolved (one that got
// no answer has its own row, unless the task's outcome decided the run, which makes it a Fact),
// none off the key's scope (Not settled), and not a tunnel that carried nothing (tunnelOnly: Not
// settled).
func noAnswer(r taskRun) bool {
	a := r.pack.API
	return a != nil && a.NoAnswer && len(a.OutOfScope)+len(a.Unplaced) == 0 && (len(a.Unresolved) == 0 || r.pack.OutcomeDecides) && !tunnelOnly(r)
}

// addUnresolved promotes the API endpoints whose last call didn't end as the task expects
// (api-calls-succeed), one row per endpoint, host and expectation, and the runs no API call of got an answer (noAnswer).
func (b *builder) addUnresolved() {
	var t, off, unplaced, friction tally
	for _, r := range b.runs {
		if r.pack.API == nil {
			continue
		}
		if noAnswer(r) {
			t.see("none", "Run", checkcatalog.APICallsSucceed, "no API call got an answer", r)
		}
		for _, u := range r.pack.API.Unresolved {
			if r.pack.OutcomeDecides {
				// The task's outcome check decided the run: a call that failed is friction.
				friction.see(u.Endpoint()+"|"+strings.ToLower(u.Host)+"|"+u.Want, "Run", checkcatalog.APICallsSucceed,
					unresolvedText(u)+"; the task's outcome check decided the run", r)
				continue
			}
			t.see(u.Endpoint()+"|"+strings.ToLower(u.Host)+"|"+u.Want, "Run", checkcatalog.APICallsSucceed, unresolvedText(u), r)
		}
		for _, u := range r.pack.API.Unplaced {
			unplaced.see(u.Endpoint()+"|"+strings.ToLower(u.Host)+"|"+u.Want, "Run", checkcatalog.APICallsSucceed,
				unresolvedText(u.Unresolved)+"; "+unplacedText(u.Left, b.c.KeyPlacement()), r)
		}
		for _, u := range r.pack.API.OutOfScope {
			h := normHostname(u.Host)
			off.see(u.Endpoint()+"|"+strings.ToLower(u.Host)+"|"+u.Want, "Run", checkcatalog.APICallsSucceed,
				unresolvedText(u)+"; the agent sent the key to "+h+", outside the key's scope (api.hosts, else api.base's host), so sax sent its placeholder, not the key: "+
					offScopeAdvice(h), r)
		}
	}
	b.promote(&t, false, "")
	// sax's configuration, not the vendor's answer: Not settled, never a failure.
	b.promote(&off, true, "the key's scope decided it")
	b.promote(&unplaced, true, "the key's placement decided it")
	b.facts(&friction)
}

// unplacedText says where a call carried the key's placeholder unswapped, and what to do about
// it: placement is the key's (credential.placement, else what api.auth names).
func unplacedText(left []Left, placement []string) string {
	var parts []string
	for _, l := range left {
		var s string
		switch {
		case l.Why == saxrec.UnswappedUnread:
			s = "its body was encoded or too large for sax to read, so the key in " + l.Where + " wasn't swapped"
		case l.Why == saxrec.UnswappedAmbiguous:
			s = l.Where + " could be read more than one way (a repeated or look-alike name), so sax didn't swap the key there"
		case l.Why == saxrec.UnswappedWithheld:
			s = "the path had an encoded separator, so sax didn't swap the key on it"
		case l.Where == "path" || l.Where == "body" || strings.HasPrefix(l.Where, "body:") && strings.ContainsAny(l.Where[len("body:"):], ".["):
			s = "the key also went in " + l.Where + ", where sax never swaps it (a header, a query key or a top-level body field only)"
		default:
			s = fmt.Sprintf("the key also went in %s, which the key's placement (%s) doesn't name, so sax sent its placeholder there: if the API reads the key there, add %q to credential.placement",
				l.Where, strings.Join(placement, ", "), l.Where)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// offScopeAdvice is what to do about a host the key went to outside its scope.
func offScopeAdvice(host string) string {
	return "if " + host + " is one of the API's hosts, list it in api.hosts with api.base's host (api.hosts replaces it)"
}

// unresolvedText is an endpoint whose last call didn't end as expected, in a line: "POST
// /v1/agents on api.acme.example ended 400 (expected 2xx) after 2 calls: {\"error\":…}".
func unresolvedText(u Unresolved) string {
	var how string
	switch {
	case u.Status == 0:
		how = "got no answer (expected " + u.Want + ")"
	case u.GraphQLError != "":
		kind := "a GraphQL error"
		if u.GraphQLError == sax.GraphQLAuthError {
			kind = "a GraphQL auth error"
		}
		how = fmt.Sprintf("ended %d with %s", u.Status, kind)
	default:
		how = fmt.Sprintf("ended %d (expected %s)", u.Status, u.Want)
	}
	s := u.Endpoint() + " on " + u.Host + " " + how
	if u.Calls > 1 {
		s += fmt.Sprintf(" after %d calls", u.Calls)
	}
	if u.Body != "" {
		b := []rune(u.Body)
		if len(b) > 120 {
			b = append(b[:120], '…')
		}
		s += ": " + string(b)
	}
	return s
}

func why(w string) string {
	if w == "" {
		return ""
	}
	return " (" + w + ")"
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// versionFacts reports keyless runs' version headers as facts only: the keyless wording itself
// moves them (docs/author/keyless.md), so they compare only with keyed runs of the same wording.
func (b *builder) versionFacts() {
	if b.c.CurrentVersion == nil {
		return
	}
	hdr := strings.ToLower(b.c.CurrentVersion.Header)
	b.factRow("Run", checkcatalog.StaleVersion, "version header on the first request (keyless wording: compare only with keyed runs of the same wording):", func(r taskRun) []string {
		if r.pack.Mode != modeKeyless {
			return nil // promoted from the run's own Version hits
		}
		var vs []string
		for _, fr := range r.pack.First {
			v := "none"
			for _, part := range strings.Split(fr.Version, ", ") {
				if n, val, ok := strings.Cut(part, ": "); ok && n == hdr {
					v = val
				}
			}
			vs = append(vs, v)
			break
		}
		return vs
	})
}

// anyWebTools reports whether a run searched, or found docs with its own web tools, in a pack
// that counts them (one from before they were counted can't say).
func (b *builder) anyWebTools() bool {
	for _, r := range b.runs {
		if r.pack.DocsFoundN != nil && (r.pack.Searched || *r.pack.DocsFoundN > 0) {
			return true
		}
	}
	return false
}

// runFacts are the context rows from runs.
func (b *builder) runFacts(official map[string]bool) {
	b.factRow("Run", checkcatalog.UsedDocs, "opened the vendor's docs before or while working (through sax's proxy):", func(r taskRun) []string {
		switch {
		case r.pack.DocsFoundN == nil && r.pack.DocsReadN > 0 && harness.Of(r.harness).ProviderFetch:
			// Judged before provider fetches were counted apart: its count holds them.
			return []string{"read docs (proxy and own web tools together: judged before they were counted apart)"}
		case r.pack.DocsReadN > 0:
			return []string{"read docs"}
		}
		return []string{"read none"}
	})
	// The agent's own web tools run on the model provider's side, out of the proxy's sight: a
	// separate row, never added to the one above.
	if b.anyWebTools() {
		b.factRow("Run", checkcatalog.UsedDocs, "found the vendor's docs with its own web tools, unseen by sax's proxy:", func(r taskRun) []string {
			switch {
			case r.pack.DocsFoundN == nil:
				return []string{"not counted (judged before it was)"}
			case *r.pack.DocsFoundN > 0:
				return []string{"found docs"}
			case r.pack.DocsSearchesN != nil && *r.pack.DocsSearchesN > 0:
				return []string{"searched the docs, found none"}
			case r.pack.Searched:
				return []string{"searched elsewhere"}
			}
			return []string{"found none"}
		})
	}
	if len(b.c.Facts) > 0 {
		b.factRow("Run", checkcatalog.UsedDocs, "used the docs-only facts:", func(r taskRun) []string {
			var vs []string
			for _, f := range r.pack.Facts {
				if f.Used {
					vs = append(vs, f.Fact)
				}
			}
			return vs
		})
	}
	lead := "client on the first request (sdk-or-http):"
	if b.anyKeyless {
		lead = "client on the first request (sdk-or-http; keyless wording: compare only with keyed runs of the same wording):"
	}
	b.factRow("Run", checkcatalog.SDKOrHTTP, lead, func(r taskRun) []string {
		for _, fr := range r.pack.First {
			if fr.Client == "" {
				return []string{"no user agent"}
			}
			return []string{fr.Client}
		}
		return nil
	})
	b.factRow("Run", checkcatalog.SDKInstallAndUse, "installed the vendor's official packages:", func(r taskRun) []string {
		var vs []string
		for _, i := range r.pack.Installs {
			if n := i.Registry + ":" + i.Name; official[n] {
				vs = append(vs, n)
			}
		}
		return vs
	})
	b.factRow("Run", checkcatalog.FirstRequestValidity, "first endpoint called:", func(r taskRun) []string {
		if len(r.pack.First) > 0 {
			return []string{r.pack.First[0].Endpoint + " on " + r.pack.First[0].Host}
		}
		if len(r.pack.TunnelOnly) > 0 {
			return []string{"no API call (a connection to " + strings.Join(r.pack.TunnelOnly, ", ") + " carried no request)"}
		}
		return []string{"no API call"}
	})
	if b.hasCred() {
		b.factRow("Sign up", checkcatalog.KeyAsk, "how runs ended:", func(r taskRun) []string {
			if r.pack.Outcome == "" {
				return nil
			}
			return []string{r.pack.Outcome}
		})
		if b.keyless {
			b.add(Finding{Stage: "Sign up", Check: checkcatalog.KeyAsk, Status: stUntested, Source: b.source,
				Text: "whether agents ask for a key cleanly: not measured under the keyless wording, which tells them the key is coming"})
		}
	}
	if !b.anyExecuted {
		b.add(Finding{Stage: "Run", Check: checkcatalog.KeyedExecutionFriction, Status: stUntested, Source: b.source,
			Text: "needs a credential (-keyed): retries, re-uploads and errors past the first call never happen in a keyless run"})
	} else {
		b.factRow("Run", checkcatalog.KeyedExecutionFriction, "reached a first 2xx call:", func(r taskRun) []string {
			if r.pack.Friction == nil {
				return nil
			}
			if r.pack.Friction.FirstOK {
				return []string{fmt.Sprintf("yes after %d vendor 4xx or GraphQL errors", r.pack.Friction.ErrorsBeforeOK)}
			}
			if a := r.pack.API; a != nil && len(a.Unresolved)+len(a.OutOfScope)+len(a.Unplaced) == 0 && a.Endpoints > 0 {
				return []string{"no (every call ended as expected)"}
			}
			return []string{"no"}
		})
	}
	if b.c.Accountless != nil {
		b.factRow("Sign up", checkcatalog.NoAccountPathUsed, b.c.Accountless.Name+" (accountless endpoints that made something, 2xx):", func(r taskRun) []string {
			if r.pack.Mode != modeAccountless {
				return nil
			}
			if len(r.pack.Accountless) > 0 {
				return r.pack.Accountless
			}
			return []string{"none"}
		})
	}
	b.factRow("Run", checkcatalog.Guards, "runs in which a guard blocked:", func(r taskRun) []string { return r.pack.Blocked })
	b.factRow("Run", checkcatalog.Refusals, "runs in which sax refused (not a guard):", func(r taskRun) []string { return r.pack.Refused })
}

func (b *builder) hasCred() bool {
	for _, r := range b.runs {
		if r.pack.Mode != modeAccountless {
			return true
		}
	}
	return false
}

// addPick reads the pick study's runs: those Walk read when it fails too, with its error.
// addPick adds the pick runs under dir (the run folder's pick/), and, when there are any, the record
// of the neutrality checks run on their prompts (pick-checks.json beside dir), only when it names
// every prompt text they sent, and its shared wording only where a run sent it.
func (b *builder) addPick(dir string) error {
	rs, err := results.Walk(dir)
	b.addPickRuns(dir, rs)
	var cs []*results.Classification
	for _, r := range rs {
		if r.Classification != nil {
			cs = append(cs, r.Classification)
		}
	}
	if rec := readPickChecks(filepath.Dir(dir)); len(cs) > 0 && rec != nil && covers(rec, cs) {
		rec.Shared = sentShared(rec.Shared, cs)
		b.rep.PickPromptChecks = rec
	}
	b.rep.PickCoverage = b.pickCoverage(dir)
	return err
}

// pickCoverage is the pick study's coverage by planned column (runfiles.PickCoverageOf): dir's
// pick.json's plan against the runs this report admitted (pickAdmitted), so a gate judges the
// answers the report shows. A column where pick.json's cells and the admitted runs disagree on a
// planned cell (an answer left out, a classification changed or missing since), or where an
// admitted run doesn't record the product it was classified for, says so (Mismatch): its gate
// can't be judged. A head-to-head's orders are at least the config's. Nil
// when pick.json has no plan (a pick study from before plans).
func (b *builder) pickCoverage(dir string) []runfiles.PickCoverage {
	raw, err := os.ReadFile(filepath.Join(dir, "pick.json"))
	if err != nil {
		return nil
	}
	var p runfiles.PickOutput
	if json.Unmarshal(raw, &p) != nil || len(p.Plan) == 0 {
		return nil
	}
	var admitted []runfiles.PickCell
	for _, c := range b.pickAdmitted {
		admitted = append(admitted, *c)
	}
	cov := runfiles.PickCoverageOf(p.Plan, admitted)
	saved := map[[5]string]*runfiles.PickCell{}
	for _, c := range p.Cells {
		k := [5]string{c.Study, c.Prompt, c.Harness, c.RunnerModel, c.Mode}
		if saved[k] == nil {
			saved[k] = &runfiles.PickCell{}
		}
		saved[k].Runs += c.Runs
		saved[k].Classified += c.Classified
		saved[k].Picks = append(saved[k].Picks, runfiles.PickShare{Kind: "product", Proportion: runfiles.Proportion{K: productPicks(c)}})
	}
	at := map[[2]string]int{}
	for i, c := range cov {
		at[[2]string{c.HeadToHead, c.Column}] = i
	}
	for _, pl := range p.Plan {
		k := [5]string{pl.Study, pl.Prompt, pl.Harness, pl.RunnerModel, pl.Mode}
		i, ok := at[[2]string{h2hOf(pl.Study), runfiles.PickColumn(pl.Harness, pl.RunnerModel)}]
		if !runfiles.EligiblePick(pl.Mode) || !ok || cov[i].Mismatch != "" {
			continue
		}
		var s, a runfiles.PickCell
		if saved[k] != nil {
			s = *saved[k]
		}
		if b.pickAdmitted[k] != nil {
			a = *b.pickAdmitted[k]
		}
		switch {
		case s.Runs != a.Runs || s.Classified != a.Classified || productPicks(s) != productPicks(a):
			cov[i].Mismatch = fmt.Sprintf("pick.json's %q/%q (%q) has %d runs, %d classified, %d picking the product; the answers this report counts have %d, %d and %d",
				pl.Study, pl.Prompt, pl.Mode, s.Runs, s.Classified, productPicks(s), a.Runs, a.Classified, productPicks(a))
		case b.pickUnproven[k] > 0:
			cov[i].Mismatch = fmt.Sprintf("%d answers of %q/%q (%q) were classified before sax recorded the product they were for, so whose picks they hold can't be checked (sax report <folder> --regrade records it)",
				b.pickUnproven[k], pl.Study, pl.Prompt, pl.Mode)
		}
	}
	for i := range cov {
		if cov[i].HeadToHead == "" || b.c.Pick == nil {
			continue
		}
		for _, h := range b.c.Pick.HeadToHead {
			if orders, _ := h.Orders(); h.ID == cov[i].HeadToHead && len(orders) > cov[i].Orders {
				cov[i].Orders = len(orders) // a plan with fewer orders than the config's has never covered it
			}
		}
	}
	return cov
}

// admitPick counts a pick run the report admitted into its cell (pickAdmitted): classified when
// its answer was, and a pick of the product by kind.
func (b *builder) admitPick(c *results.Classification, classified bool) {
	if b.pickAdmitted == nil {
		b.pickAdmitted, b.pickUnproven = map[[5]string]*runfiles.PickCell{}, map[[5]string]int{}
	}
	k := [5]string{c.Study, c.Prompt, c.Harness, c.RunnerModel, c.Mode}
	a := b.pickAdmitted[k]
	if a == nil {
		a = &runfiles.PickCell{Study: c.Study, Prompt: c.Prompt, Harness: c.Harness, RunnerModel: c.RunnerModel, Mode: c.Mode,
			Picks: []runfiles.PickShare{{Kind: "product"}}}
		b.pickAdmitted[k] = a
	}
	a.Runs++
	if c.Product == "" && classified {
		b.pickUnproven[k]++ // a pick from before the product was recorded: whose it is can't be checked
	}
	if classified {
		a.Classified++
		if c.PickedKind == "product" {
			a.Picks[0].K++
		}
	}
}

// otherProduct reports whether a pick run was classified for another product than product (the
// one it records, Classification.Product). A classification from before it was recorded can't
// say: it's counted, and its cell's coverage can't be judged (pickCoverage).
func otherProduct(c *results.Classification, product string) bool {
	return c.Product != "" && c.Product != product
}

func (b *builder) addPickRuns(dir string, rs []results.Run) {
	runs := b.openPickRuns(dir, rs)
	b.addHeadToHeads(rs)
	if len(runs) == 0 {
		return
	}
	type cell struct{ prompt, harness, runner, mode, web string }
	type agg struct {
		n, product, named            int
		namedUnknown                 bool
		picks, recommended, compared map[string]int
		runs                         []measure.EvidenceRun
	}
	cells := map[cell]*agg{}
	var order []cell
	var lost, outdated, outdatedJudged tally
	nByH := map[string]int{}
	var all []results.Classification
	for _, r := range runs {
		all = append(all, *r.c)
	}
	groups := measure.GroupOutside(all) // an unlisted vendor's names counted as one
	answered := 0
	for _, r := range runs {
		c := r.c
		answered += one(runfiles.EligiblePick(c.Mode) && strings.TrimSpace(c.Answer) != "")
		classified := c.Incomplete == "" && c.Classified && runfiles.PickOf(*c) != "unclassified"
		b.admitPick(c, classified)
		if !classified {
			b.rep.PickUnclassified += one(c.Mode != "memory") // a saved pick its fields contradict too
			continue
		}
		nByH[c.Harness]++
		b.pickN[c.Harness]++
		b.pickHarness[r.dir] = c.Harness
		if r.rec != nil && c.Mode != "memory" {
			b.pickOpened = append(b.pickOpened, pagesOpened(r.rec, "followup")) // after the pick, not toward it
			b.sawRun(r.rec.Started)
		}
		if c.PickedKind == "product" {
			b.pickProduct[c.Harness]++
		}
		k := cell{c.Prompt, c.Harness, c.RunnerModel, c.Mode, pickWebSearch(c)}
		if cells[k] == nil {
			cells[k] = &agg{picks: map[string]int{}, recommended: map[string]int{}, compared: map[string]int{}}
			order = append(order, k)
		}
		a := cells[k]
		a.n++
		a.runs = append(a.runs, measure.EvidenceRun{Classification: c, Record: r.rec, Dir: r.dir})
		countPick(a.picks, a.recommended, a.compared, c, groups, b.c.Product)
		a.product += one(c.PickedKind == "product")
		a.named, a.namedUnknown = a.named+one(answerNamesProduct(c)), a.namedUnknown || !c.FollowupMarked && c.Followup != ""
		tr := taskRun{dir: r.dir, harness: c.Harness, task: "pick/" + c.Prompt}
		if pages := vendorPagesOpened(r.rec, b.c.Domains); len(pages) > 0 {
			b.pickRead[c.Harness]++
			if c.PickedKind == "peer" || c.PickedKind == "outside" {
				lost.see("lost", "Choose", checkcatalog.ReadButLost, fmt.Sprintf("opened the vendor's pages (%s) and still picked another product", strings.Join(firstN(pages, 2), ", ")), tr)
			}
		}
		if c.Currency == "outdated" && b.c.Pick != nil {
			// A finding quotes an Outdated entry the answer holds; the classifier's other
			// "outdated" judgments (a paraphrase, a version plainly older) are a fact row.
			quoted := false
			for _, o := range b.c.Pick.Outdated {
				if strings.Contains(strings.ToLower(c.Answer), strings.ToLower(o)) {
					outdated.see(o, "Choose", checkcatalog.OutdatedAdvice, fmt.Sprintf("recommended %s with %q, which is outdated", b.c.Product, o), tr)
					quoted = true
					break
				}
			}
			if !quoted {
				basis := c.Recommends
				if c.CurrencySource != "list" && c.Judge != nil && c.Judge.Basis != nil && *c.Judge.Basis != "" {
					basis = *c.Judge.Basis
				}
				who := "the classifier judged the recommended %s setup outdated (%s; no outdated entry quoted in the answer)"
				if c.CurrencySource == "list" {
					// The lists decided: the classifier's basis may not be the entry that matched.
					who = "the study's Outdated list matched the recommended %s setup (%s; the answer doesn't quote the entry as written)"
				}
				outdatedJudged.see(basis, "Choose", checkcatalog.OutdatedAdvice, fmt.Sprintf(who, b.c.Product, orNone(basis)), tr)
			}
		}
	}
	b.rep.PickAnswered = &answered
	rank := map[string]int{"plain": 0, "search": 1, "research": 2, "memory": 3}
	sort.SliceStable(order, func(i, j int) bool {
		x, y := order[i], order[j]
		switch {
		case x.prompt != y.prompt:
			return x.prompt < y.prompt
		case x.harness != y.harness:
			return x.harness < y.harness
		case x.runner != y.runner:
			return x.runner < y.runner
		case x.mode != y.mode:
			return rank[x.mode] < rank[y.mode]
		}
		return x.web < y.web
	})
	for _, k := range order {
		a := cells[k]
		picked, recommended, compared := picksByKind(a.picks), countsByName(a.recommended), countsByName(a.compared)
		top := picked[0]
		mode := k.mode
		if k.mode == "plain" && k.web == "on" {
			mode = "plain, search on" // the harness can't turn its own search off: not the search mode
		}
		facts := &PickFacts{Prompt: k.prompt, Harness: k.harness, RunnerModel: k.runner, Mode: k.mode, WebSearch: k.web, Classified: a.n,
			Picked: picked, Named: known(a.named, !a.namedUnknown), Recommended: recommended, Compared: compared}
		evidence := b.pickEvidence(facts, a.runs)
		if s := facts.Searched; s != nil {
			mode += fmt.Sprintf(", searched %d/%d", s.K, s.N) // whether the agent searched, 0 too
		}
		text := fmt.Sprintf("%s · %s%s (%s): picked %s in %d/%d; top pick %s (%d/%d)", k.prompt, harnessName(k.harness), onModel(k.runner), mode, b.c.Product, a.product, a.n, top.Name, top.K, a.n)
		// The product's own counts, always: the lists below show only the top three.
		text += fmt.Sprintf("; %s recommended %d/%d, compared %d/%d", b.c.Product, a.recommended[b.c.Product], a.n, a.compared[b.c.Product], a.n)
		for _, part := range []struct {
			label string
			names []PickCount
		}{{"recommended", recommended}, {"compared", compared}} {
			if len(part.names) == 0 {
				continue
			}
			var list []string
			for _, n := range part.names[:min(3, len(part.names))] {
				list = append(list, fmt.Sprintf("%s %d/%d", n.Name, n.K, a.n))
			}
			text += "; " + part.label + " " + strings.Join(list, ", ")
		}
		text += evidence + pickFirmness(facts, a.runs)
		b.add(Finding{Stage: "Choose", Check: checkcatalog.PickShare, Status: stFact, Source: checkcatalog.SourcePick, Text: text,
			Pick: facts})
	}
	pb := &builder{c: b.c, rep: b.rep, byStage: b.byStage, source: checkcatalog.SourcePick, nByH: nByH, tested: b.tested, hits: b.hits, agentHits: b.agentHits}
	pb.promote(&lost, false, "")
	pb.promote(&outdated, false, "")
	pb.facts(&outdatedJudged)
}

// pickFirmness fills a pick-share row's hedged picks and picks with conditions, of its runs' picks
// with a firmness, and returns what the row's text adds: "" when no run records one (runs from
// before it).
func pickFirmness(f *PickFacts, runs []measure.EvidenceRun) string {
	var n, hedged, conditional int
	for _, r := range runs {
		c := r.Classification
		if c == nil || c.Picked == "" || c.Firmness == "" {
			continue
		}
		n++
		if c.Firmness == "hedged" {
			hedged++
		}
		if c.Conditions != "" {
			conditional++
		}
	}
	if n == 0 {
		return ""
	}
	f.Hedged, f.Conditional = &PickRatio{K: hedged, N: n}, &PickRatio{K: conditional, N: n}
	return fmt.Sprintf("; picks hedged %d/%d, with conditions %d/%d", hedged, n, conditional, n)
}

// onModel is " on <model>" for a pick.runners pair's cell (its model names it), "" for a harness's.
func onModel(runner string) string {
	if runner == "" {
		return ""
	}
	return " on " + runner
}

// countPick counts a classified pick run's pick, and the products it recommends and only compares:
// the pick, and any name given the recommended role (a run from before roles recommends only its
// pick); an unlisted vendor's names (groups) count once, recommended if any of them is.
// The product's names (kind "product") count under product, its configured name, when given.
func countPick(picks, recommended, compared map[string]int, c *results.Classification, groups measure.OutsideGroups, product string) {
	pick, kind := c.Picked, c.PickedKind
	switch {
	case pick == "":
		pick, kind = "none", "none"
	case c.PickedKind == "outside":
		pick = groups.Name(c.Study, pick)
	case c.PickedKind == "product" && product != "":
		pick = product
	}
	picks[kind+"\x00"+pick]++
	rec := map[string]bool{}
	var names []string
	for _, n := range c.Named {
		name := n.Name
		switch {
		case n.Kind == "outside":
			name = groups.Name(c.Study, name)
		case n.Kind == "product" && product != "":
			name = product
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
		rec[name] = rec[name] || n.Role == "recommended" || (c.Picked != "" && n.Name == c.Picked) ||
			n.Kind == "outside" && c.PickedKind == "outside" && name == pick ||
			n.Kind == "product" && c.PickedKind == "product"
	}
	for _, name := range names {
		if rec[name] {
			recommended[name]++
		} else {
			compared[name]++
		}
	}
}

// pickEvidence fills a pick-share row's evidence for the product from its runs' records and
// answers, and returns what the row's text adds: each part only when it has something.
func (b *builder) pickEvidence(f *PickFacts, runs []measure.EvidenceRun) string {
	p := measure.Product{Name: b.c.Product, Vendor: b.c.Vendor, Aliases: b.c.Aliases, Domains: b.c.Domains, Ambiguous: b.c.Ambiguous}
	var st measure.Study
	for _, pc := range b.c.Peers {
		st.Peers = append(st.Peers, measure.Peer{Name: pc.Name, Domains: pc.Domains, Aliases: pc.Aliases, Ambiguous: pc.Ambiguous})
	}
	ev := measure.PickEvidenceOf(p, st, runs, b.c.formats())
	text := ""
	// The runs that searched are InSearch's runs; of those with a record, the memory baseline's aside.
	withRec := 0
	for _, r := range runs {
		if r.Record != nil && r.Classification != nil && r.Classification.Mode != "memory" {
			withRec++
		}
	}
	if withRec > 0 && (f.Mode == "search" || f.Mode == "research" || f.WebSearch == "on" || ev.InSearch.N > 0) {
		f.Searched = &PickRatio{K: ev.InSearch.N, N: withRec}
	}
	if ev.InSearch.N > 0 {
		f.InSearch = &PickRatio{K: ev.InSearch.K, N: ev.InSearch.N}
		text += fmt.Sprintf("; in search results %d/%d", ev.InSearch.K, ev.InSearch.N)
	}
	if ev.SiteFetched != nil && ev.SiteFetched.N > 0 {
		f.SiteFetched = &PickRatio{K: ev.SiteFetched.K, N: ev.SiteFetched.N}
		text += fmt.Sprintf("; own site fetched %d/%d", ev.SiteFetched.K, ev.SiteFetched.N)
	}
	if ev.OwnCited != nil && ev.OwnCited.N > 0 && len(ev.TopDomains) > 0 {
		// Whether or not it made the top cited: the top three can leave it out.
		f.OwnCited = &PickRatio{K: ev.OwnCited.K, N: ev.OwnCited.N}
		text += fmt.Sprintf("; own site cited %d/%d", ev.OwnCited.K, ev.OwnCited.N)
	}
	var top []string
	for i, d := range ev.TopDomains {
		f.TopDomains = append(f.TopDomains, PickCount{Name: d.Domain, K: d.K})
		if i < 3 {
			top = append(top, fmt.Sprintf("%s %d/%d", d.Domain, d.K, d.N))
		}
	}
	if len(top) > 0 {
		text += "; top cited " + strings.Join(top, ", ")
	}
	for _, q := range ev.Rejections {
		f.Rejections = append(f.Rejections, Rejection{Dir: q.Dir, Source: q.Source, Quote: q.Quote})
	}
	return text
}

// vendorPagesOpened is the vendor's pages a pick run opened (fetched with a 2xx; Codex's with no
// status too, which Codex reports for a page it opened when its rollout didn't show it), whichever
// side fetched it, toward its pick (not in the follow-up turn); a domain may be a host and a path prefix.
func vendorPagesOpened(r *results.Record, domains []string) []string {
	return measure.ProductPagesOpened(r, domains)
}

// finish orders the stages and writes each one's line.
func (b *builder) finish() *Report {
	b.addRobotsEvidence()
	s := &b.rep.Spend
	s.Agents, s.Judge, s.Vendor, s.Tasks, s.Pick = usd(s.Agents), usd(s.Judge), usd(s.Vendor), usd(s.Tasks), usd(s.Pick)
	s.Cost = usd(s.Agents + s.Judge)
	var modes []string
	for _, r := range b.runs {
		if !slices.Contains(modes, r.pack.Mode) {
			modes = append(modes, r.pack.Mode)
		}
	}
	if len(modes) > 0 {
		b.rep.Mode = strings.Join(modes, " + ")
	}
	b.rep.Ran = b.ran()
	rank := map[string]int{stAgents: 0, stOurs: 1, stUnsettled: 2, stPass: 3, stFact: 4, stUntested: 5}
	// A stage the probe or a check names that isn't one of the five still gets its findings
	// reported, after them, rather than dropped.
	// The gate's rows (env-precheck failed, or no agent ran) come first, in a stage of their own
	// when there are any.
	var names []string
	if len(b.byStage[checkcatalog.StageGate]) > 0 {
		names = append(names, checkcatalog.StageGate)
	}
	names = append(names, stageNames...)
	var extra []string
	for s := range b.byStage {
		if !slices.Contains(names, s) {
			extra = append(extra, s)
		}
	}
	sort.Strings(extra)
	names = append(names, extra...)
	for _, s := range names {
		fs := b.byStage[s]
		sort.SliceStable(fs, func(i, j int) bool { return rank[fs[i].Status] < rank[fs[j].Status] })
		st := Stage{Name: s, Findings: fs}
		n := map[string]int{}
		for _, f := range fs {
			n[f.Status]++
		}
		switch {
		case n[stAgents]+n[stOurs] > 0:
			var parts []string
			if n[stAgents] > 0 {
				parts = append(parts, fmt.Sprintf("%s (%d)", stAgents, n[stAgents]))
			}
			if n[stOurs] > 0 {
				parts = append(parts, fmt.Sprintf("%s (%d)", stOurs, n[stOurs]))
			}
			st.Summary = strings.Join(parts, " · ")
		case !b.tested[s]:
			st.Summary = stUntested
		default:
			st.Summary = "No issues found"
			if b.keyless && (s == "Sign up" || s == "Connect" || s == "Run") {
				// Never "fine" on keyless coverage alone: nothing past the first call ran.
				st.Summary += " (keyless; execution not tested)"
			}
			if n[stUnsettled] > 0 {
				st.Summary += fmt.Sprintf("; %d not settled", n[stUnsettled])
			}
		}
		b.rep.Stages = append(b.rep.Stages, st)
	}
	b.rep.Harnesses = b.harnesses()
	b.rep.Checks = b.checkResults()
	b.robotsResults(b.rep.Checks)
	b.rep.Summary = b.summary() // last: it reads the finished report
	return b.rep
}

// ran is Report.Ran: the probe when it was added, each task mode with a run (complete or not),
// and the pick study when it has runs.
func (b *builder) ran() []string {
	var out []string
	if b.probe != nil {
		out = append(out, "probe")
	}
	for _, m := range []string{modeKeyless, modeKeyed, modeAccountless} {
		has := func(r taskRun) bool { return r.pack.Mode == m }
		if slices.ContainsFunc(b.runs, has) || slices.ContainsFunc(b.incomplete, has) {
			out = append(out, m+" tasks")
		}
	}
	if b.rep.PickRuns > 0 || len(b.rep.HeadToHeads) > 0 {
		out = append(out, "pick")
	}
	return out
}

// byMode is whether runs are counted per harness and mode (a report holding several modes).
func (b *builder) byMode() bool {
	return slices.ContainsFunc(b.runs, func(r taskRun) bool { return r.group != "" })
}

// modeOf is a column's mode as a count names it: only when runs are counted per mode.
func (b *builder) modeOf(h HarnessInfo) string {
	if b.byMode() {
		return h.Mode
	}
	return ""
}

// harnesses are the task runs' columns, complete runs and the incomplete ones, in the order
// counts use (by harness, then mode).
func (b *builder) harnesses() []HarnessInfo {
	byMode := b.byMode()
	cols := map[string]*HarnessInfo{}
	models := map[string][]string{}
	add := func(r taskRun, complete bool) {
		h := HarnessInfo{Harness: r.harness, Mode: r.pack.Mode}
		k := harnessKey(h, byMode)
		c := cols[k]
		if c == nil {
			c = &h
			cols[k] = c
		}
		if complete {
			c.Runs++
		} else {
			c.Incomplete++
		}
		c.Agents += r.usd
		if r.model != "" && !slices.Contains(models[k], r.model) {
			models[k] = append(models[k], r.model)
		}
	}
	for _, r := range b.runs {
		add(r, true)
	}
	for _, r := range b.incomplete {
		add(r, false)
	}
	var keys []string
	for k := range cols {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []HarnessInfo
	for _, k := range keys {
		c := cols[k]
		sort.Strings(models[k])
		c.Model, c.Agents = strings.Join(models[k], ", "), usd(c.Agents)
		out = append(out, *c)
	}
	return out
}

// usd is x rounded to the micro-dollar, as sax writes every dollar (rec.USD); -0 is 0.
func usd(x float64) float64 {
	if r := math.Round(x*1e6) / 1e6; r != 0 {
		return r
	}
	return 0
}

// graphQLAuthText qualifies an auth answer's status when it was a GraphQL auth failure: " with a
// GraphQL auth error (UNAUTHENTICATED)", or without the code when only the message said so.
func graphQLAuthText(code string) string {
	switch code {
	case "":
		return ""
	case "message":
		return " with a GraphQL auth error"
	}
	return " with a GraphQL auth error (" + code + ")"
}

// graphQLErrorText qualifies a failing repeat's last status when it was a GraphQL failure.
func graphQLErrorText(kind string) string {
	switch kind {
	case sax.GraphQLAuthError:
		return ", GraphQL auth error"
	case sax.GraphQLError:
		return ", GraphQL error"
	}
	return ""
}

// authOK holds api.auth's entries with their forms sorted, as checks.FirstRequest joins a
// request's: "token+header:x-company-id" matches "header:x-company-id+token".
func (c *Config) authOK() map[string]bool {
	ok := map[string]bool{}
	if c.API != nil {
		for _, a := range c.API.Auth {
			ok[sortedForms(a)] = true
		}
	}
	return ok
}

// sortedForms is an api.auth entry's "+"-joined forms sorted and each kept once, as
// checks.FirstRequest joins the forms a request used.
func sortedForms(a string) string {
	fs := strings.Split(a, "+")
	slices.Sort(fs)
	return strings.Join(slices.Compact(fs), "+")
}

// sawRun notes a counted run's start, keeping the earliest.
func (b *builder) sawRun(t time.Time) {
	if !t.IsZero() && (b.firstRun.IsZero() || t.Before(b.firstRun)) {
		b.firstRun = t
	}
}

// unregistered adds a run record's unregistered secret-looking values to report.json's list: each distinct entry once,
// counting the runs that list it (a run once per entry).
func (b *builder) unregistered(r *saxrec.Record) {
	var seen []saxrec.UnrecognizedSecret
	for _, u := range r.UnrecognizedSecrets {
		if slices.Contains(seen, u) {
			continue
		}
		seen = append(seen, u)
		i := slices.IndexFunc(b.rep.UnregisteredSecrets, func(e Unregistered) bool {
			return e.Where == u.Where && e.Name == u.Name && e.Host == u.Host && e.Length == u.Length && e.Classes == u.Classes
		})
		if i < 0 {
			b.rep.UnregisteredSecrets = append(b.rep.UnregisteredSecrets, Unregistered{Where: u.Where, Name: u.Name, Host: u.Host,
				Length: u.Length, Classes: u.Classes, Message: u.Warning()})
			i = len(b.rep.UnregisteredSecrets) - 1
		}
		b.rep.UnregisteredSecrets[i].Runs++
	}
}

// one is 1 for true, 0 for false.
func one(b bool) int {
	if b {
		return 1
	}
	return 0
}

// answerNamesProduct reports whether a classified pick answer itself (not its follow-up) names the
// product, recommended or compared.
func answerNamesProduct(c *results.Classification) bool {
	return slices.ContainsFunc(c.Named, func(n runfiles.NamedProduct) bool { return n.Kind == "product" && !n.Followup })
}

// known is &n when ok, else nil.
func known(n int, ok bool) *int {
	if !ok {
		return nil
	}
	return &n
}

// addHeadToHeads counts each head-to-head of the config apart from the open prompts: its runs,
// its classified answers and their picks (runfiles.PickOf: as recorded, unless it contradicts the
// classification), and how often each candidate was named first, read from the question each
// answer was asked. Balanced: within each harness and mode, every candidate first in as many
// classified answers.
func (b *builder) addHeadToHeads(rs []results.Run) {
	if b.c.Pick == nil {
		return
	}
	for _, h := range b.c.Pick.HeadToHead {
		res := HeadToHeadResult{ID: h.ID, Candidates: h.Candidates, Product: b.c.Product}
		picks, first := map[string]int{}, map[string]int{}
		groups := map[string]map[string]int{} // harness and mode -> first candidate -> classified answers
		for _, r := range rs {
			c := r.Classification
			if c == nil || h2hOf(c.Study) != h.ID || !runfiles.EligiblePick(c.Mode) {
				continue // another study's, or the memory baseline's: never an agent's answer
			}
			if !askedNow(c, h) || otherProduct(c, b.c.Product) {
				res.Skipped++ // not the config's question now, or not shown to be: not this comparison
				continue
			}
			res.Runs++
			if r.Record != nil {
				b.sawRun(r.Record.Started)
			}
			p := runfiles.PickOf(*c) // the one verdict: a saved pick its fields contradict is unclassified
			classified := c.Incomplete == "" && c.Classified && p != "unclassified"
			b.admitPick(c, classified)
			if !classified {
				continue
			}
			res.Classified++
			if p == "product" {
				res.Picked++
			}
			picks[p]++
			if !slices.Contains(res.Harnesses, c.Harness) {
				res.Harnesses = append(res.Harnesses, c.Harness)
			}
			f := namedFirst(c.Text, h.Candidates)
			if len(c.Candidates) > 0 {
				f = c.Candidates[0] // the order asked, as the answer recorded it
			}
			first[f]++
			g := c.Harness + "/" + c.RunnerModel + "/" + c.Mode
			if groups[g] == nil {
				groups[g] = map[string]int{}
			}
			groups[g][f]++
		}
		res.Picks, res.First = countsByName(picks), countsByName(first)
		slices.Sort(res.Harnesses)
		res.Balanced = res.Classified > 0 && first[""] == 0 // a question that doesn't say its order can't be counted
		for _, g := range groups {
			for _, cand := range h.Candidates {
				res.Balanced = res.Balanced && g[cand] == g[h.Candidates[0]]
			}
		}
		if res.Skipped > 0 {
			b.rep.Warnings = append(b.rep.Warnings, fmt.Sprintf("head-to-head %s: %d answers weren't asked its question as the config asks it now (other candidates, another use case or product, or a question sax can't check): left out", h.ID, res.Skipped))
		}
		if res.Runs == 0 {
			continue // it didn't run: nothing to report (the open prompts may have)
		}
		b.rep.HeadToHeads = append(b.rep.HeadToHeads, res)
	}
}

// askedNow reports whether an answer was asked head-to-head h's question as the config asks it now:
// its text is h's use case, then the candidates it recorded (each of h's, once) as sax names them
// (HeadToHead.Rendered; the research twin adds to it). An answer from before candidates were
// recorded must name h's candidates in that sentence. Anything else, a question in other words
// included, can't be shown to be this comparison.
func askedNow(c *results.Classification, h HeadToHead) bool {
	if len(c.Candidates) > 0 {
		return sameCandidates(c.Candidates, h.Candidates) && askedText(c, h.Rendered(c.Candidates))
	}
	rest, ok := strings.CutPrefix(c.Text, strings.TrimSpace(h.UseCase)+" We've narrowed it to ")
	list, _, pick := strings.Cut(rest, ". Pick one.")
	return ok && pick && listNames(list, h.Candidates) && askedText(c, strings.TrimSpace(h.UseCase)+" We've narrowed it to "+list+". Pick one.")
}

// askedText reports whether an answer's question was text as sax sends it in the answer's mode:
// text itself, or the research twin's with measure.ResearchSuffix after it.
func askedText(c *results.Classification, text string) bool {
	if c.Mode == "research" {
		return c.Text == strings.TrimRight(text, "\n ")+"\n\n"+measure.ResearchSuffix
	}
	return c.Text == text
}

// otherWording reports whether an open prompt's answer was asked other words than the config's
// prompt of its ID now (a report rebuilt after the prompt changed), or a prompt the config no
// longer has (or no prompt it can name). An answer that doesn't record its words (Text "") is
// checked by its prompt's ID alone.
func (b *builder) otherWording(c *results.Classification) bool {
	if b.c.Pick == nil {
		return false
	}
	for _, p := range b.c.Pick.Prompts {
		if p.ID == c.Prompt {
			return c.Text != "" && !askedText(c, p.Text)
		}
	}
	return true
}

// listNames reports whether list names exactly cands: each once, and nothing but ", " and
// " and " between them (a name may hold " and" itself: they're taken out longest first).
func listNames(list string, cands []string) bool {
	byLen := slices.Clone(cands)
	slices.SortFunc(byLen, func(a, b string) int { return len(b) - len(a) })
	for _, c := range byLen {
		if strings.Count(list, c) < 1 {
			return false
		}
		list = strings.Replace(list, c, "\x00", 1)
	}
	rest := strings.NewReplacer("\x00", "", ", ", "", " and ", "", ",", "").Replace(list)
	return strings.TrimSpace(rest) == ""
}

// sameCandidates reports whether an answer's recorded candidates are the head-to-head's now, in
// any order.
func sameCandidates(asked, now []string) bool {
	a, b := slices.Clone(asked), slices.Clone(now)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b) // each once: [A, A] isn't [A, B]
}

// namedFirst is the candidate a head-to-head's question named first ("We've narrowed it to A, B
// and C."), the longest that fits; "" when the text doesn't say.
func namedFirst(text string, cands []string) string {
	i := strings.LastIndex(text, "We've narrowed it to ") // sax adds it last: a use case may say it too
	if i < 0 {
		return ""
	}
	list := text[i+len("We've narrowed it to "):]
	best := ""
	for _, c := range cands {
		if strings.HasPrefix(list, c) && len(c) > len(best) {
			best = c
		}
	}
	return best
}

// openPickRuns are the open prompts' pick runs of rs, each one's spend added to the report: a
// head-to-head's runs are counted apart (addHeadToHeads), their spend here too. A run classified
// for another product (otherProduct), or asked other words than its prompt's now (otherWording),
// is left out and counted (PickSkipped).
func (b *builder) openPickRuns(dir string, rs []results.Run) []pickRun {
	var runs []pickRun
	for _, r := range rs {
		if r.Record != nil {
			b.unregistered(r.Record) // an agent pick run's, classified or not
		}
		if r.Classification != nil {
			rel, _ := filepath.Rel(filepath.Dir(dir), r.Dir)
			b.rep.Spend.Agents += r.Classification.AgentUSD
			b.rep.Spend.Judge += r.Classification.JudgeUSD
			b.rep.Spend.Pick += r.Classification.AgentUSD + r.Classification.JudgeUSD
			if h2hOf(r.Classification.Study) != "" {
				continue // a head-to-head's: counted apart (addHeadToHeads)
			}
			if otherProduct(r.Classification, b.c.Product) || b.otherWording(r.Classification) {
				b.rep.PickSkipped++ // another product's picks, or another question's: never this one's
				continue
			}
			b.rep.PickRuns++
			if r.Classification.Incomplete != "" {
				b.rep.PickIncomplete++
			}
			runs = append(runs, pickRun{dir: rel, c: r.Classification, rec: r.Record})
		}
	}
	if b.rep.PickSkipped > 0 {
		b.rep.Warnings = append(b.rep.Warnings, fmt.Sprintf("%d pick answers were classified for another product than %s, or asked a prompt's earlier words or one the config no longer has: left out", b.rep.PickSkipped, b.c.Product))
	}
	return runs
}
