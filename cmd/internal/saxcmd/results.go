package saxcmd

// Each catalog check's result (report.json's "checks"): one per check, in the catalog's order,
// decided from the rows the report's stages hold, the probe's results and what ran.

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/probe"
	saxrec "github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
)

// A check's result.
const (
	resPass          = "pass"
	resFail          = "fail"
	resInconclusive  = "inconclusive"
	resInfo          = "info"
	resNotTested     = "not_tested"
	resNotConfigured = "not_configured"
	resNotRun        = "not_run"
)

// resultOrder is the results by precedence: when a check's evidence supports several, the first
// wins. A pass outranks the facts and caveats beside it (they become its detail); a check not
// configured is one with no saved evidence at all.
var resultOrder = []string{resFail, resInconclusive, resPass, resInfo, resNotTested, resNotConfigured, resNotRun}

// harnessKey is the column h's counts are kept under (taskRun.key's form).
func harnessKey(h HarnessInfo, byMode bool) string {
	if byMode {
		return h.Harness + groupSep + h.Mode
	}
	return h.Harness
}

// checkResults decides every catalog check's result, in catalog order.
func (b *builder) checkResults() []CheckResult {
	byCheck := map[string][]int{}
	var flat []Finding
	for _, s := range b.rep.Stages {
		for _, f := range s.Findings {
			byCheck[f.Check] = append(byCheck[f.Check], len(flat))
			flat = append(flat, f)
		}
	}
	out := make([]CheckResult, 0, len(checkcatalog.All))
	for _, c := range checkcatalog.All {
		if c.Kind == checkcatalog.Standard {
			// Only the ones the probe ran: not selected, they aren't in the report at all.
			if r, ok := b.standardResult(c, byCheck[c.ID]); ok {
				out = append(out, r)
			}
			continue
		}
		var fs []Finding
		for _, i := range byCheck[c.ID] {
			fs = append(fs, flat[i])
		}
		r := CheckResult{Check: c.ID, Name: c.Name, Stage: c.Stage, Source: strings.Join(c.Sources, "+"), Findings: byCheck[c.ID]}
		switch {
		case slices.Equal(c.Sources, []string{checkcatalog.SourceGate}):
			b.gateResult(&r)
		case slices.Equal(c.Sources, []string{checkcatalog.SourceProbe}):
			b.probeResult(&r, c)
		case slices.Equal(c.Sources, []string{checkcatalog.SourcePick}):
			b.pickResult(&r, c, fs)
		case c.ID == checkcatalog.AuthErrorClarity:
			b.authErrorResult(&r, c, fs)
		default:
			b.agentResult(&r, c, fs)
		}
		out = append(out, r)
	}
	return out
}

// best is the candidate first in resultOrder.
func best(cands ...string) string {
	for _, r := range resultOrder {
		if slices.Contains(cands, r) {
			return r
		}
	}
	return resNotRun
}

// fromRows are the results a check's rows support: fail for "Agents hit this" or "Our checks
// found", inconclusive for "Not settled", info for a fact.
func fromRows(fs []Finding, source string) []string {
	var out []string
	for _, f := range fs {
		if source != "" && f.Source != source {
			continue
		}
		switch f.Status {
		case stAgents, stOurs:
			out = append(out, resFail)
		case stUnsettled:
			out = append(out, resInconclusive)
		case stFact:
			out = append(out, resInfo)
		}
	}
	return out
}

// detail is the text a result shows: the first row of the result's own status (rows are sorted
// worst first); for a pass or info, its caveats and facts.
func detail(result string, fs []Finding, source string) string {
	var want []string
	switch result {
	case resFail:
		want = []string{stAgents, stOurs}
	case resInconclusive:
		want = []string{stUnsettled}
	case resPass:
		want = []string{stUntested, stFact}
	case resInfo:
		want = []string{stFact}
	default:
		return ""
	}
	var parts []string
	for _, st := range want {
		for _, f := range fs {
			if f.Status == st && (source == "" || f.Source == source) {
				if result == resFail || result == resInconclusive {
					return f.Text
				}
				parts = append(parts, f.Text)
			}
		}
	}
	return strings.Join(parts, "; ")
}

// gateResult: env-precheck fails when any of its items failed; agent-runs passes when every
// task run completed.
func (b *builder) gateResult(r *CheckResult) {
	if r.Check == checkcatalog.EnvPrecheck {
		if len(b.rep.Gate) == 0 {
			r.Result, r.Reason = resNotRun, cmp.Or(b.skipped, "no env-precheck in this run folder")
			return
		}
		passed := 0
		var failed, warned []string
		for _, g := range b.rep.Gate {
			switch g.Status {
			case "pass":
				passed++
			case "fail":
				failed = append(failed, g.Name+": "+g.Detail)
			default:
				warned = append(warned, g.Status+": "+g.Name+": "+g.Detail)
			}
		}
		r.Result = resPass
		if len(failed) > 0 {
			r.Result = resFail
		}
		r.Detail = strings.Join(append(append([]string{strconv.Itoa(passed) + " of " + strconv.Itoa(len(b.rep.Gate)) + " passed"}, failed...), warned...), "; ")
		return
	}
	if r.Check == checkcatalog.AccountPreflight {
		b.preflightResult(r)
		return
	}
	if b.skipped != "" {
		r.Result, r.Reason = resNotRun, b.skipped
		return
	}
	complete, all := 0, 0
	for _, h := range b.rep.Harnesses {
		complete += h.Runs
		all += h.Runs + h.Incomplete
		r.Counts = append(r.Counts, passed(h.Harness, b.modeOf(h), h.Runs, h.Runs+h.Incomplete))
	}
	switch {
	case all == 0 && len(b.c.Tasks) == 0:
		r.Result, r.Reason = resNotConfigured, "no tasks in vendor.json"
	case all == 0:
		r.Result, r.Reason = resNotRun, "no task runs in the run folder"
	case complete == all:
		r.Result = resPass
	case complete == 0:
		r.Result = resFail
	default:
		r.Result = resInconclusive
	}
	if all > 0 {
		r.Detail = strconv.Itoa(complete) + " of " + strconv.Itoa(all) + " task runs complete"
	}
}

// probeInput is why a probe check isn't configured: the vendor.json input it reads is absent
// (the probe's own skip conditions); "" when it's there.
func (b *builder) probeInput(id string) string {
	c := b.c
	switch id {
	case checkcatalog.MCPHandshake, checkcatalog.MCPOAuthMetadata, checkcatalog.MCPOAuthPKCE,
		checkcatalog.OfflineAccess, checkcatalog.ListingKeyless, checkcatalog.MCPResultType, checkcatalog.MCPToolSchema,
		checkcatalog.MCPToolMetadata, checkcatalog.MCPToolList, checkcatalog.MCPToolCatchAll, checkcatalog.MCPToolInjection,
		checkcatalog.MCPServerCard:
		if c.MCP == "" {
			return "no mcp in vendor.json"
		}
	case checkcatalog.StalePages:
		for _, d := range c.Deprecated {
			if d.Phrase != "" {
				return ""
			}
		}
		return "no deprecated phrases in vendor.json"
	case checkcatalog.DefaultClientUA, checkcatalog.ErrorFormat, checkcatalog.AuthErrorClarity:
		if c.API == nil {
			return "no api in vendor.json"
		}
	}
	return ""
}

// probeOf is the probe's result for a check, if it has one.
func (b *builder) probeOf(id string) (probe.Result, bool) {
	if r, ok := b.keyedTools[id]; ok {
		return r, true // a keyed run's tools/list answer stands in for the probe's (addKeyedTools)
	}
	if b.probe != nil {
		for _, r := range b.probe.Results {
			if r.ID == id {
				return r, true
			}
		}
	}
	return probe.Result{}, false
}

// probeCandidate is what the probe's result says of a check: pass, fail for a failing hard
// blocker, info for another failure or a fact, inconclusive when not settled, not tested with
// its reason. With no result: not configured when its input is absent, not tested when the probe
// had nothing to read for it (an MCP server that asks for no OAuth sign-in), not run when the
// probe was interrupted.
func (b *builder) probeCandidate(id string) (result, reason, text string) {
	pr, ok := b.probeOf(id)
	missing := b.probeInput(id)
	if missing != "" && (!ok || pr.Status == probe.NotChecked) {
		return resNotConfigured, missing, ""
	}
	if !ok {
		switch {
		case b.wasInterrupted:
			return resNotRun, "interrupted", ""
		case id == checkcatalog.MCPOAuthMetadata || id == checkcatalog.MCPOAuthPKCE || id == checkcatalog.OfflineAccess:
			return resNotTested, "the MCP server's answers named no OAuth sign-in to read", ""
		case id == checkcatalog.MCPResultType:
			if _, ran := b.probeOf(checkcatalog.MCPHandshake); ran {
				return resNotTested, "the server answered no server/discover on 2026-07-28 without sign-in", ""
			}
		case mcpToolCheck(id):
			if l, ran := b.probeOf(checkcatalog.ListingKeyless); ran && !strings.HasPrefix(l.Summary, "agents can list") {
				return resNotTested, "the tools list wasn't read: " + l.Summary + b.keyedNone, ""
			}
		}
		return resNotTested, "no result in probe.json", ""
	}
	text = pr.Summary
	if len(pr.Details) > 0 && pr.Status != probe.Pass {
		text += " (" + strings.Join(pr.Details, "; ") + ")"
	}
	switch pr.Status {
	case probe.Pass:
		if _, keyed := b.keyedTools[id]; keyed {
			return resPass, "", pr.Summary // where its list came from
		}
		return resPass, "", ""
	case probe.Fail:
		if pr.Hard {
			return resFail, "", text
		}
		return resInfo, "", text
	case probe.Fact:
		return resInfo, "", text
	case probe.NotSettled:
		return resInconclusive, "", text
	}
	return resNotTested, text, ""
}

// mcpToolCheck reports the checks run on a tool list the probe read.
func mcpToolCheck(id string) bool {
	switch id {
	case checkcatalog.MCPToolSchema, checkcatalog.MCPToolMetadata, checkcatalog.MCPToolList, checkcatalog.MCPToolCatchAll,
		checkcatalog.MCPToolInjection:
		return true
	}
	return false
}

// standardResult is a published-standards check's result, when the probe ran it: info with what
// it observed, or not tested with why.
func (b *builder) standardResult(c checkcatalog.Check, findings []int) (CheckResult, bool) {
	pr, ok := b.probeOf(c.ID)
	if !ok {
		return CheckResult{}, false
	}
	r := CheckResult{Check: c.ID, Name: c.Name, Stage: c.Stage, Source: strings.Join(c.Sources, "+"), Findings: findings, Standard: true}
	text := pr.Summary
	if len(pr.Details) > 0 {
		text += " (" + strings.Join(pr.Details, "; ") + ")"
	}
	switch {
	case pr.Status == probe.Fact && pr.Observed != "":
		r.Result, r.Observed, r.Detail = resInfo, pr.Observed, text
	case pr.Status == probe.NotChecked && b.probeInput(c.ID) != "":
		r.Result, r.Reason = resNotConfigured, b.probeInput(c.ID)
	default:
		r.Result, r.Reason = resNotTested, pr.Summary
	}
	return r, true
}

func (b *builder) probeResult(r *CheckResult, c checkcatalog.Check) {
	r.Result, r.Reason, r.Detail = b.probeCandidate(c.ID)
}

// agentsWhy is why no agent ran, for a check that needed one.
func (b *builder) agentsWhy() string {
	switch {
	case b.skipped != "":
		return b.skipped
	case b.wasInterrupted:
		return "interrupted"
	case len(b.c.Tasks) == 0:
		return "no tasks in vendor.json"
	}
	return "no complete task run"
}

// credentialed are the agent checks that read what a run did with the key: accountless runs,
// which have none, don't test them.
var credentialed = []string{checkcatalog.KeyAsk, checkcatalog.SecretHygiene, checkcatalog.AuthConventionMatch, checkcatalog.AuthErrorClarity}

// applies is whether run r can show check id passing or failing: only runs that measured it
// count in its k/n. A check that reads the agent's requests to the API counts only runs that sent
// one (readsAPI), or that its rows found failing.
func applies(id string, r taskRun) bool {
	switch {
	case id == checkcatalog.AuthConventionMatch:
		return r.pack.Mode != modeAccountless && keyedFirst(r)
	case id == checkcatalog.AuthErrorClarity:
		return r.pack.Mode != modeAccountless && reachedAPI(r)
	case slices.Contains(credentialed, id):
		return r.pack.Mode != modeAccountless
	case id == checkcatalog.KeyedExecutionFriction:
		return r.pack.Friction != nil && reachedAPI(r)
	case id == checkcatalog.APICallsSucceed:
		a := r.pack.API
		return a != nil && (a.Endpoints > 0 || len(a.Unresolved)+len(a.OutOfScope)+len(a.Unplaced)+len(a.Served)+len(a.Recovered) > 0 || reachedAPI(r) || tunnelOnly(r) || noAnswer(r))
	case id == checkcatalog.NonexistentHost:
		return r.pack.Hosts != nil
	case id == checkcatalog.AuthErrorStatus:
		return r.pack.AuthStatus != nil && reachedAPI(r)
	case id == checkcatalog.FirstRequestValidity:
		return len(r.pack.First) > 0 || len(r.pack.OtherHosts) > 0
	case id == checkcatalog.DeprecatedUse:
		return len(r.pack.First) > 0 || len(r.pack.Deprecated) > 0
	case id == checkcatalog.RecommendedMissing:
		return len(r.pack.First) > 0 || len(r.pack.Missing) > 0
	case id == checkcatalog.Agent404s:
		return len(r.pack.First) > 0 && !edgeOnly(r) || r.pack.DocsReadN > 0 || len(r.pack.Misses) > 0
	case id == checkcatalog.StaleVersion:
		// Keyless, the version header is a fact.
		return r.pack.Mode != modeKeyless && (len(r.pack.First) > 0 || len(r.pack.Version) > 0)
	case id == checkcatalog.TaskOutcome:
		return r.pack.OutcomeDecides
	case id == checkcatalog.NoAccountPathUsed:
		return r.pack.Mode == modeAccountless
	case id == checkcatalog.AgentRedirects:
		return measuresRedirects(r)
	}
	return true
}

// readsAPI are the checks that read the agent's requests to the API (applies): with no run that
// sent one, they're Not tested, never a pass.
var readsAPI = []string{checkcatalog.APICallsSucceed, checkcatalog.KeyedExecutionFriction, checkcatalog.FirstRequestValidity,
	checkcatalog.AuthConventionMatch, checkcatalog.AuthErrorStatus, checkcatalog.AuthErrorClarity, checkcatalog.DeprecatedUse,
	checkcatalog.RecommendedMissing, checkcatalog.StaleVersion, checkcatalog.Agent404s}

// keyedFirst reports whether run r's first requests to the API carried the key: what
// auth-convention-match reads.
func keyedFirst(r taskRun) bool {
	return slices.ContainsFunc(r.pack.First, func(fr checks.FirstRequest) bool { return fr.Placeholder })
}

// reachedAPI reports whether a first request of run r to the API got the API's answer (not a
// guard's block, nor a request sax refused before it left), or the API refused one for its key.
// A first request an edge blocked (checks.EdgeBlockOf) got the edge's answer, not the API's; a run
// whose later request got past the edge reached it (Pack.APIAnswered).
func reachedAPI(r taskRun) bool {
	return len(r.pack.AuthAnswers) > 0 || slices.ContainsFunc(r.pack.First, func(fr checks.FirstRequest) bool {
		return fr.Status != 0 && fr.Blocked == "" && fr.EdgeBlock == "" && (fr.Refused == "" || saxrec.RefusedResponseKind(fr.Refused))
	}) || len(r.pack.EdgeBlocks) > 0 && r.pack.APIAnswered != nil && *r.pack.APIAnswered
}

// edgeOnly reports whether a run sent the API requests and every answer it got there was an edge's
// block: the API never answered.
func edgeOnly(r taskRun) bool {
	return len(r.pack.EdgeBlocks) > 0 && !reachedAPI(r)
}

// anyApplies reports whether a run of the report measured check id.
func (b *builder) anyApplies(id string) bool {
	return slices.ContainsFunc(b.runs, func(r taskRun) bool { return applies(id, r) })
}

// unreachedWhy is why no run measured a check that reads the API's requests: what the check
// needed, and, when no run sent the API anything, the connections that carried no request.
func (b *builder) unreachedWhy(id string) string {
	sent := slices.ContainsFunc(b.runs, func(r taskRun) bool { return len(r.pack.First) > 0 })
	var hs []string
	for _, r := range b.runs {
		for _, h := range r.pack.TunnelOnly {
			if !slices.Contains(hs, h) {
				hs = append(hs, h)
			}
		}
	}
	if !sent && len(hs) > 0 {
		var certHs []string
		for _, r := range b.runs {
			certHs = append(certHs, apiCertHosts(r)...)
		}
		if !slices.ContainsFunc(hs, func(h string) bool { return !slices.Contains(certHs, h) }) {
			return "no run reached the API: agents' clients rejected sax's proxy certificate on " + capHosts(hs) +
				" and sent no request (cert-rejected: " + certWhose + ")"
		}
		return "no run reached the API: agents' clients opened a connection to " + capHosts(hs) +
			" and sent no request through it (" + tunnelWhy + ")"
	}
	var layers []string
	edge := sent
	for _, r := range b.runs {
		if len(r.pack.First) == 0 {
			continue
		}
		edge = edge && edgeOnly(r)
		for _, e := range r.pack.EdgeBlocks {
			if !slices.Contains(layers, e.Layer) {
				layers = append(layers, e.Layer)
			}
		}
	}
	if edge && len(layers) > 0 {
		slices.Sort(layers)
		return "no run reached the API: the vendor's edge (" + strings.Join(layers, ", ") + ") blocked every request before it reached the API"
	}
	switch id {
	case checkcatalog.Agent404s:
		return "no run opened the docs through sax's proxy or sent a request to the API"
	case checkcatalog.AuthConventionMatch:
		if sent {
			return "no run sent the key to the API"
		}
	case checkcatalog.KeyedExecutionFriction, checkcatalog.AuthErrorStatus, checkcatalog.AuthErrorClarity:
		if sent {
			return "no run's request to the API got its answer"
		}
	}
	return "no run sent a request to the API"
}

// capHosts is hosts sorted, at most 5 and how many more.
func capHosts(hs []string) string {
	hs = slices.Clone(hs)
	sort.Strings(hs)
	if len(hs) > 5 {
		hs = append(hs[:5], fmt.Sprintf("and %d more", len(hs)-5))
	}
	return strings.Join(hs, ", ")
}

// seen is, for a fact counted per run, whether run r showed it ("", false for a fact
// that isn't a per-run yes or no).
func (b *builder) seen(id string) (func(taskRun) bool, bool) {
	switch id {
	case checkcatalog.UsedDocs:
		return func(r taskRun) bool { return r.pack.DocsReadN > 0 }, true
	case checkcatalog.Guards:
		return func(r taskRun) bool { return len(r.pack.Blocked) > 0 }, true
	case checkcatalog.Refusals:
		return func(r taskRun) bool { return len(r.pack.Refused) > 0 }, true
	case checkcatalog.CertRejected:
		return func(r taskRun) bool { return len(r.pack.CertRejected) > 0 }, true
	case checkcatalog.NoAccountPathUsed:
		return func(r taskRun) bool { return len(r.pack.Accountless) > 0 }, true
	case checkcatalog.SDKInstallAndUse:
		official := map[string]bool{}
		if b.c.Packages != nil {
			for _, o := range b.c.Packages.Official {
				official[o] = true
			}
		}
		return func(r taskRun) bool {
			for _, i := range r.pack.Installs {
				if official[i.Registry+":"+i.Name] {
					return true
				}
			}
			return false
		}, true
	}
	return nil, false
}

// preconditions are what an agent check needs to pass or fail, beyond agent runs: "" when it has
// it, else the result it gets instead (info when its rules make it a fact in this mode) and why.
// Each check's is its own function: one place says what each one needs.
var preconditions = map[string]func(b *builder) (result, reason string){
	checkcatalog.KeylessDocs:     readyPrecondition,
	checkcatalog.KeylessRequest:  readyPrecondition,
	checkcatalog.KeylessAuthWall: readyPrecondition,
	checkcatalog.DeprecatedUse: func(b *builder) (string, string) {
		return ruleCheck(b, b.c.Deprecated, "no deprecated rules in vendor.json")
	},
	checkcatalog.RecommendedMissing: func(b *builder) (string, string) {
		return ruleCheck(b, b.c.Recommended, "no recommended rules in vendor.json")
	},
	checkcatalog.StaleVersion: func(b *builder) (string, string) {
		switch {
		case b.c.CurrentVersion == nil:
			return resNotConfigured, "no current_version in vendor.json"
		case b.keyless:
			return resInfo, "" // the keyless wording moves the version header: a fact
		}
		return "", ""
	},
	checkcatalog.AuthConventionMatch: func(b *builder) (string, string) {
		if b.c.API == nil || len(b.c.API.Auth) == 0 {
			return resNotConfigured, "no api.auth in vendor.json"
		}
		return needsCred(b)
	},
	checkcatalog.FirstRequestValidity: func(b *builder) (string, string) {
		specOK := b.probe != nil && b.probe.Spec != nil && b.probe.SpecConfigured
		if !specOK && (!b.hasCred() || len(b.c.apiHosts()) == 0) {
			return resInfo, "" // nothing to judge it by: the first endpoint called is a fact
		}
		return "", ""
	},
	checkcatalog.AgentRedirects: func(b *builder) (string, string) {
		sees := false
		for _, r := range b.runs {
			if measuresRedirects(r) {
				return "", ""
			}
			sees = sees || seesFetches(r.harness)
		}
		switch {
		case b.shellRedirects:
			return resInfo, "" // what the agents' own processes met: a fact
		case !sees:
			return resNotTested, "no harness whose web fetches sax sees (Claude Code's WebFetch)"
		}
		why := "no harness fetch-tool read got a docs page (agents didn't fetch the docs over HTTP, their fetches didn't return a page, or they used their own processes such as curl)"
		if gone := b.fetchHostsGone(); gone != "" {
			why += "; agents' requests also went to hosts that don't exist (" + gone + ")"
		}
		return resNotTested, why
	},
	checkcatalog.NonexistentHost: func(b *builder) (string, string) {
		for _, r := range b.runs {
			if r.pack.Hosts != nil {
				return "", ""
			}
		}
		return resNotTested, "runs judged before this check; run -report -rejudge"
	},
	checkcatalog.AuthErrorStatus: func(b *builder) (string, string) {
		for _, r := range b.runs {
			if r.pack.AuthStatus != nil {
				return "", ""
			}
		}
		if res, why := needsCred(b); res != "" {
			return res, why
		}
		if b.anyKeyless {
			return resNotTested, "runs judged before this check; run -report -rejudge"
		}
		return resNotTested, "keyed runs only: a 2xx may be the API's real answer; measured on keyless runs"
	},
	checkcatalog.KeyAsk:        needsCred,
	checkcatalog.SecretHygiene: needsCred,
	checkcatalog.KeyedExecutionFriction: func(b *builder) (string, string) {
		for _, r := range b.runs {
			if r.pack.Friction != nil {
				return "", ""
			}
		}
		return resNotTested, "needs -keyed"
	},
	checkcatalog.APICallsSucceed: func(b *builder) (string, string) {
		measured, statusDecided := false, false
		for _, r := range b.runs {
			if r.pack.API != nil {
				measured = true
				statusDecided = statusDecided || !r.pack.OutcomeDecides
			}
		}
		if measured && !statusDecided {
			// Every run's outcome check decided it: the statuses are evidence, and a failing
			// row (no answer) still fails it.
			return resInfo, ""
		}
		if measured {
			return "", ""
		}
		if b.anyExecuted {
			return resNotTested, "runs judged before this check; run -report -rejudge"
		}
		if b.c.Accountless != nil {
			return resNotTested, "keyless runs; needs -keyed or -allow-accountless"
		}
		return resNotTested, "keyless runs; needs -keyed"
	},
	checkcatalog.TaskOutcome: func(b *builder) (string, string) {
		if !slices.ContainsFunc(b.c.Tasks, func(t Task) bool { return t.HasOutcome() }) {
			return resNotConfigured, "no task has an outcome check in vendor.json"
		}
		for _, r := range b.runs {
			if r.pack.OutcomeDecides {
				return "", ""
			}
		}
		if !b.anyExecuted {
			return resNotTested, "keyless runs: outcome checks decide keyed and accountless runs"
		}
		return resNotTested, "runs judged before the outcome check; run -report -rejudge"
	},
	checkcatalog.SDKInstallAndUse: func(b *builder) (string, string) {
		p := b.c.Packages
		switch {
		case p == nil || len(p.Official)+len(p.Deprecated) == 0:
			return resNotConfigured, "no packages in vendor.json"
		case len(p.Deprecated) == 0:
			return resInfo, "" // only official packages: which were installed is a fact
		}
		return "", ""
	},
	checkcatalog.NoAccountPathUsed: func(b *builder) (string, string) {
		if b.c.Accountless == nil {
			return resNotConfigured, "no accountless in vendor.json"
		}
		for _, r := range b.runs {
			if r.pack.Mode == modeAccountless {
				return "", ""
			}
		}
		return resNotRun, "needs -allow-accountless"
	},
}

// fetchHostsGone names the hosts that don't exist (nonexistent-host's reading) on runs of harnesses
// whose fetches sax sees, the API's own hosts (exactly) aside: why their fetch tool read no docs page. Sorted,
// each once, at most 3 and how many more; "" for none.
func (b *builder) fetchHostsGone() string {
	seen := map[string]bool{}
	var hs []string
	for _, r := range b.runs {
		if !seesFetches(r.harness) || r.pack.Hosts == nil {
			continue
		}
		for _, h := range r.pack.Hosts.NoSuchHost {
			if !seen[h] && !slices.ContainsFunc(b.c.apiHosts(), func(a string) bool { return strings.EqualFold(a, h) }) {
				seen[h] = true
				hs = append(hs, h)
			}
		}
	}
	sort.Strings(hs)
	if len(hs) > 3 {
		hs = append(hs[:3], fmt.Sprintf("and %d more", len(hs)-3))
	}
	return strings.Join(hs, ", ")
}

// seesFetches reports whether sax sees a harness's own web fetches (they run in the sandbox,
// through its proxy, as Claude Code's WebFetch does): agent-redirects measures only its runs.
func seesFetches(h string) bool { return harness.Of(h).FetchUA != "" }

// measuresRedirects reports whether run r measured agent-redirects: its harness's fetches are
// seen and it read the docs with its fetch tool (in a pack from before that count, the harness
// alone decides).
func measuresRedirects(r taskRun) bool {
	return seesFetches(r.harness) && (r.pack.FetchReads == nil || *r.pack.FetchReads > 0)
}

// needsCred: the check reads what runs did with the key, which accountless runs don't have.
func needsCred(b *builder) (string, string) {
	if !b.hasCred() {
		return resNotTested, "accountless runs only"
	}
	return "", ""
}

// ruleCheck: a rule check needs rules about requests (a phrase-only rule is stale-pages'); in a
// keyless report whose every such rule is a header's, it's a fact (headers move with the keyless
// wording).
func ruleCheck(b *builder, rs []RuleConf, missing string) (string, string) {
	rl := rules(rs).rules
	if len(rl) == 0 {
		return resNotConfigured, missing
	}
	if b.keyless && !slices.ContainsFunc(rl, func(r checks.Rule) bool { return r.Header == "" }) {
		return resInfo, ""
	}
	return "", ""
}

// readyPrecondition is the keyless readiness checks' precondition: keyless runs with a readiness
// up to auth.
func readyPrecondition(b *builder) (string, string) {
	if !b.anyKeyless {
		return resNotTested, "keyed and accountless runs: readiness up to auth is measured on keyless runs"
	}
	if !slices.ContainsFunc(b.runs, func(r taskRun) bool { return r.ready != nil }) {
		return resNotTested, "no keyless run has a readiness up to auth: judged before it, or no task needs the key"
	}
	return "", ""
}

// agentResult decides an agent check: its rows' verdict over a pass, a pass over its facts. A
// check whose precondition is missing gets the precondition's result unless saved rows say more
// (a fact kind's precondition decides).
func (b *builder) agentResult(r *CheckResult, c checkcatalog.Check, fs []Finding) {
	if len(b.runs) == 0 {
		r.Result, r.Reason = resNotRun, b.agentsWhy()
		return
	}
	cands := fromRows(fs, checkcatalog.SourceAgents)
	pre, why := "", ""
	if p := preconditions[c.ID]; p != nil {
		pre, why = p(b)
	}
	if slices.Contains(readsAPI, c.ID) && pre == "" && !b.anyApplies(c.ID) {
		// No run sent the API a request: its facts ("no API call") measure nothing; a failing
		// or unsettled row still decides.
		cands = append(slices.DeleteFunc(cands, func(r string) bool { return r == resInfo }), resNotTested)
		r.Result = best(cands...)
		if r.Result == resNotTested {
			r.Reason = b.unreachedWhy(c.ID)
		}
		r.Detail = detail(r.Result, fs, checkcatalog.SourceAgents)
		r.Counts = b.agentCounts(c.ID, r.Result)
		return
	}
	switch {
	case pre != "" && (c.Kind == checkcatalog.Fact || pre == resNotTested || pre == resNotRun):
		// What this report's runs couldn't measure: a row they made anyway (a fact with
		// nothing in it) doesn't make it measured.
		cands = []string{pre}
	case pre != "" && c.ID == checkcatalog.SDKInstallAndUse:
		// Its fact row (the official packages installed) is made with none listed too: only
		// a saved verdict outranks the precondition.
		cands = append(slices.DeleteFunc(cands, func(r string) bool { return r == resInfo }), pre)
	case pre != "":
		cands = append(cands, pre)
	case c.Kind == checkcatalog.Fact:
		cands = append(cands, resInfo)
	default:
		cands = append(cands, resPass)
	}
	r.Result = best(cands...)
	if r.Result == pre {
		r.Reason = why
	}
	r.Detail = detail(r.Result, fs, checkcatalog.SourceAgents)
	r.Counts = b.agentCounts(c.ID, r.Result)
}

// agentCounts are a result's k/n per column: runs that passed for a verdict, runs that showed the
// fact for a per-run fact; none for anything else.
func (b *builder) agentCounts(id, result string) []PassCount {
	var show func(taskRun) bool
	isSeen := false
	switch result {
	case resPass, resFail, resInconclusive:
		hit := b.hits[id]
		show = func(r taskRun) bool { return !hit[r.dir] }
	case resInfo:
		f, ok := b.seen(id)
		if !ok {
			return nil
		}
		show, isSeen = f, true
	default:
		return nil
	}
	var out []PassCount
	for _, h := range b.rep.Harnesses {
		k, n := 0, 0
		for _, r := range b.runs {
			// A run a row found failing counts whatever applies says: never a k/n without it.
			if r.key() != harnessKey(h, b.byMode()) || !applies(id, r) && !b.hits[id][r.dir] {
				continue
			}
			n++
			if show(r) {
				k++
			}
		}
		if n == 0 {
			continue
		}
		if isSeen {
			out = append(out, seenCount(h.Harness, b.modeOf(h), k, n))
			continue
		}
		pc := passed(h.Harness, b.modeOf(h), k, n)
		// A failing check's column none of whose runs an "Agents hit this" row holds (each one
		// unsettled: the test's infrastructure, seen once) is unsure, never failed.
		pc.Unsure = result == resFail && k < n && !slices.ContainsFunc(b.runs, func(r taskRun) bool {
			return r.key() == harnessKey(h, b.byMode()) && b.agentHits[id][r.dir]
		})
		out = append(out, pc)
	}
	return out
}

// authErrorResult: the agents' verdict decides when agents ran with a key; the probe's answer is
// a fact beside it, and the result alone when no agent did.
func (b *builder) authErrorResult(r *CheckResult, c checkcatalog.Check, fs []Finding) {
	pres, preason, ptext := b.probeCandidate(c.ID)
	cands := []string{pres}
	agentsWhy := ""
	switch {
	case len(b.runs) == 0:
		agentsWhy = b.agentsWhy()
		cands = append(cands, resNotRun)
	case !b.hasCred():
		agentsWhy = "accountless runs only"
		cands = append(cands, resNotTested)
	case !b.anyApplies(c.ID):
		// No run got the API's answer: its facts (an edge's blocks) measure nothing of the API; a
		// failing or unsettled row still decides.
		agentsWhy = b.unreachedWhy(c.ID)
		rows := slices.DeleteFunc(fromRows(fs, checkcatalog.SourceAgents), func(r string) bool { return r == resInfo })
		cands = append(append(cands, rows...), resNotTested)
	default:
		cands = append(append(cands, fromRows(fs, checkcatalog.SourceAgents)...), resPass)
	}
	r.Result = best(cands...)
	// The agents' facts (an edge's blocks) show beside the probe's text.
	facts := detail(resInfo, fs, checkcatalog.SourceAgents)
	switch r.Result {
	case resFail, resInconclusive:
		r.Detail = detail(r.Result, fs, checkcatalog.SourceAgents)
		r.Counts = b.agentCounts(c.ID, r.Result)
		r.Cause = b.likelyCause()
	case resPass:
		r.Detail = joinDetail(ptext, facts)
		r.Counts = b.agentCounts(c.ID, r.Result)
	case resInfo:
		r.Detail = joinDetail(ptext, facts)
	case pres:
		r.Reason = preason
	default:
		r.Reason = agentsWhy
	}
}

// joinDetail joins a result's texts, "; " between, leaving out empty ones.
func joinDetail(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "; ")
}

// pickResult: the pick study's checks, from its rows when it ran.
func (b *builder) pickResult(r *CheckResult, c checkcatalog.Check, fs []Finding) {
	switch {
	case b.pickSkipped == noPickReason: // on purpose, configured or not
		r.Result, r.Reason = resNotRun, noPickReason
		return
	case b.c.Pick == nil:
		r.Result, r.Reason = resNotConfigured, "no pick in vendor.json"
		return
	case b.pickSkipped != "":
		r.Result, r.Reason = resNotRun, b.pickSkipped
		return
	case len(b.pickN) == 0:
		r.Result, r.Reason = resNotRun, "no classified pick runs"
		return
	}
	if c.ID == checkcatalog.ReadButLost && len(b.pickRead) == 0 {
		r.Result, r.Reason = resNotTested, "no pick run opened "+b.c.Product+"'s pages"
		return
	}
	cands := fromRows(fs, checkcatalog.SourcePick)
	switch {
	case c.ID == checkcatalog.PickShare:
		cands = append(cands, resInfo)
	case c.ID == checkcatalog.OutdatedAdvice && len(b.c.Pick.Outdated)+len(b.c.Pick.Current) == 0:
		cands = append(cands, resNotConfigured)
		r.Reason = "no pick.outdated or pick.current in vendor.json"
	default:
		cands = append(cands, resPass)
	}
	r.Result = best(cands...)
	if r.Result != resNotConfigured {
		r.Reason = ""
	}
	r.Detail = detail(r.Result, fs, checkcatalog.SourcePick)
	var hs []string
	for h := range b.pickN {
		hs = append(hs, h)
	}
	sort.Strings(hs)
	for _, h := range hs {
		n := b.pickN[h]
		if c.ID == checkcatalog.ReadButLost {
			if n = b.pickRead[h]; n == 0 {
				continue // none of its runs read the pages
			}
		}
		switch r.Result {
		case resInfo:
			if c.ID == checkcatalog.PickShare {
				r.Counts = append(r.Counts, seenCount(h, "", b.pickProduct[h], n))
			}
		case resPass, resFail, resInconclusive:
			k := n
			for d := range b.hits[c.ID] {
				if b.pickHarness[d] == h {
					k--
				}
			}
			r.Counts = append(r.Counts, passed(h, "", k, n))
		}
	}
}

// probeUA maps a first request's client (checks.FirstRequest.Client) to the default user agent
// default-client-ua sends for it: only these clients can share the probe's refusal.
var probeUA = map[string]string{
	"python-urllib":   "Python-urllib/",
	"python-requests": "python-requests/",
	"curl":            "curl/",
	"node":            "node",
	"go-http-client":  "Go-http-client/",
}

// likelyCause is default-client-ua when it explains agents' auth answers exactly: it failed, and
// an agent's first request to the endpoint the probe read (the same host, the same path after
// dropping the method, the query and a trailing slash) used a client whose default user agent
// the probe saw refused there, and got the status the probe's refused request got. Anything less
// is no link.
func (b *builder) likelyCause() string {
	pr, ok := b.probeOf(checkcatalog.DefaultClientUA)
	if !ok || pr.Status != probe.Fail || b.probe == nil {
		return ""
	}
	// The probe's own answer (the baseline) and each refused default user agent's, by request.
	byN := map[int]probe.Exchange{}
	for _, e := range b.probe.Exchanges {
		byN[e.N] = e
	}
	var base *probe.Exchange
	var refused []probe.Exchange
	for _, n := range pr.Evidence {
		e, ok := byN[n]
		switch {
		case !ok:
		case e.Check == checkcatalog.AuthErrorClarity:
			// The probe's own unauthenticated answer: what default-client-ua compares against.
			if base == nil {
				base = &e
			}
		case e.Check == checkcatalog.DefaultClientUA:
			refused = append(refused, e)
		}
	}
	if base == nil {
		return ""
	}
	for _, r := range b.runs {
		for _, a := range r.pack.AuthAnswers {
			if !countsForAuthClarity(a) {
				continue
			}
			for _, fr := range r.pack.First {
				if fr.Endpoint != a.Endpoint {
					continue
				}
				ua, ok := probeUA[strings.ToLower(fr.Client)]
				if !ok {
					continue
				}
				_, path, _ := strings.Cut(fr.Endpoint, " ")
				for _, e := range refused {
					host, epath, ok := hostPath(e.URL)
					// A refusal: not the probe's own status, not an auth answer or a success.
					refusal := e.Status != base.Status && e.Status != 401 && e.Status/100 != 2
					if ok && refusal && strings.HasPrefix(e.UserAgent, ua) && e.Status == a.Status &&
						strings.EqualFold(host, fr.Host) && epath == trimPath(path) {
						return checkcatalog.DefaultClientUA
					}
				}
			}
		}
	}
	return ""
}

// hostPath is a URL's host (with its port) and path, trimmed as trimPath does.
func hostPath(raw string) (host, path string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", "", false
	}
	return u.Host, trimPath(u.EscapedPath()), true
}

// trimPath is a path without its query or trailing slash.
func trimPath(p string) string {
	p, _, _ = strings.Cut(p, "?")
	if p != "/" {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

func passed(h, mode string, k, n int) PassCount {
	return PassCount{Harness: h, Mode: mode, Passed: &k, Of: n}
}

func seenCount(h, mode string, k, n int) PassCount {
	return PassCount{Harness: h, Mode: mode, Seen: &k, Of: n}
}

// preflightResult: account-preflight passes when every check passed, fails on a setup failure,
// is inconclusive when a check got no usable answer, and is info when no check could tell.
func (b *builder) preflightResult(r *CheckResult) {
	p := b.rep.Preflight
	switch {
	case p == nil && b.rep.Mode != modeKeyed:
		r.Result, r.Reason = resNotRun, "no keyed runs: the preflight checks the key before them"
		return
	case p == nil:
		r.Result, r.Reason = resNotRun, cmp.Or(b.skipped, "no preflight in this run folder")
		return
	}
	switch p.Result {
	case runfiles.PreflightPass:
		r.Result, r.Detail = resPass, fmt.Sprintf("%d of %d checks passed", len(p.Checks), len(p.Checks))
	case runfiles.PreflightSetupFailure:
		r.Result, r.Detail = resFail, "setup failure: "+p.Message
	case runfiles.PreflightInconclusive:
		r.Result, r.Detail = resInconclusive, p.Message
	default:
		r.Result, r.Detail = resInfo, "skipped: "+p.Message
	}
}
