package saxcmd

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/configv2"
	saxrec "github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/saxconfig"
)

// The modes a suite is built for: one per child process of sax-check.
const (
	modeKeyless     = checkconfig.ModeKeyless
	modeKeyed       = checkconfig.ModeKeyed
	modeAccountless = checkconfig.ModeAccountless
	modePick        = "pick" // the pick study
)

// standInEnv holds a value shaped like the key for keyless runs: the runner reads a credential's
// value on the host even when the proxy never gets it, and in a keyless run no real key is read.
const standInEnv = "SAX_CHECK_KEYLESS_STAND_IN"

// apiCallsName is api-calls-succeed's requirement as each run's verdict names it.
const apiCallsName = "every API endpoint's last call ended as expected"

// packMetric is the metric each task run's pack is recorded under, as JSON.
const packMetric = "sax-check pack"

// credential is the task's key as sax holds it.
func (c *Config) credential(mode string) sax.Credential {
	cr := c.Credential
	secret := standInEnv
	if mode == modeKeyed {
		secret = cr.Secret
	}
	sc := sax.Credential{Name: c.credName(), Secrets: map[string]string{"key": secret},
		AgentEnv: map[string]string{"key": cr.Env}, Live: cr.Live && mode == modeKeyed,
		Placement: map[string][]string{"key": c.KeyPlacement()}, Refusals: cr.Refusals}
	// The placeholder keeps key_prefix as written, whatever its case or separator ("EZTK"). A
	// keyed run's is shaped like the example, else the real key (its length); a keyless run's like
	// the stand-in it holds in place of a key.
	if cr.KeyPrefix != "" {
		sc.PlaceholderPrefix = map[string]string{"key": cr.KeyPrefix}
	}
	if cr.RequirePrefix != "" && mode == modeKeyed { // the real key's: keyless runs hold a stand-in
		sc.RequirePrefix = map[string]string{"key": cr.RequirePrefix}
	}
	if like := c.StandIn(); like != "" && (cr.Example != "" || cr.KeyPrefix != "" && mode != modeKeyed) {
		sc.PlaceholderLike = map[string]string{"key": like}
	}
	for _, h := range c.apiHosts() {
		sc.Scope = append(sc.Scope, sax.Host(h).Any())
	}
	return sc
}

// pattern is a host/path as a sax pattern: "api.x.com/v1/*", "x.com/*" (any path).
func pattern(hostPath string) sax.Pattern {
	h, p, _ := strings.Cut(hostPath, "/")
	if p == "*" || p == "" {
		return sax.Host(h).Any()
	}
	return sax.Host(h).Path("/" + p)
}

// guards are vendor.json's guards.
func (c *Config) guards() []sax.Guard {
	var gs []sax.Guard
	for _, g := range c.Guards {
		var ps []sax.Pattern
		for _, u := range g.URLs {
			ps = append(ps, pattern(u))
		}
		var sg sax.Guard
		if g.MCPMethods != nil {
			sg = sax.BlockMCPMethods(g.Name, g.MCPMethods, ps...)
		} else {
			sg = sax.Block(g.Name, g.Method, ps...)
		}
		if g.Intent == "constraint" {
			sg = sg.Constraint()
		}
		gs = append(gs, sg)
	}
	return gs
}

// wording is the task's wording in mode: checkconfig's Prompt, the sentences sax-check adds to the
// prompt with vendor.json's overrides (docs/check/config.md#the-wording).
func (c *Config) wording(t Task, mode string) sax.Wording {
	return sax.Wording{ID: mode, Text: c.Prompt(t, mode).Text}
}

// needsNoKey reports whether the task says it needs no key in mode: key_optional, or its own hint
// about the key emptied with the key's variable nowhere in its wording. The config's own emptied hint
// says nothing of any one task.
func (c *Config) needsNoKey(t Task, mode string) bool {
	var hint *string
	switch mode {
	case modeKeyless:
		hint = t.KeylessHint
	case modeKeyed:
		hint = t.KeyHint
	default:
		return false
	}
	return t.KeyOptional || hint != nil && strings.TrimSpace(*hint) == "" &&
		(c.Credential == nil || !strings.Contains(c.Prompt(t, mode).Agent, c.Credential.Env))
}

// limits are each run's caps.
func (c *Config) limits() sax.Limits {
	l := c.RunLimits()
	return sax.Limits{USD: l.USD, Turns: l.Turns, Timeout: time.Duration(l.TimeoutMinutes) * time.Minute, MaxRequests: l.MaxRequests}
}

// buildSuite is vendor.json as a sax suite, for one mode: the tasks that run in it as cases with
// the check pack as their Check, or the pick study. dir is vendor.json's folder (tasks' repos are
// relative to it); suiteDir the folder sax runs the suite from (cases' paths are relative to it).
// opts add to the suite (a step's Budget).
func buildSuite(c *Config, dir, suiteDir, mode string, opts ...sax.Option) *sax.Suite {
	return buildSuiteWithAssert(c, dir, suiteDir, mode, "", opts...)
}

// buildSuiteWithAssert builds vendor.json as a sax suite for mode. decideAssert is "" for
// sax-check's own runs (api-calls-succeed decides, as the report reads it, and the keyed
// assertions only advise), else sax-check suite's: the assertion that decides pass/fail
// (checkcatalog.APICallsSucceed by default), the others advising.
func buildSuiteWithAssert(c *Config, dir, suiteDir, mode, decideAssert string, opts ...sax.Option) *sax.Suite {
	p := sax.Product{Name: c.Product, Vendor: c.Vendor, Aliases: c.Aliases, Domains: c.Domains, URL: c.Home, Ambiguous: c.Ambiguous}
	for _, f := range c.SecretFormats {
		p.SecretFormats = append(p.SecretFormats, sax.SecretFormat{Name: f.Name, Pattern: f.Pattern, Example: f.Example, In: f.In, Host: f.Host})
	}
	for _, n := range c.NotSecrets {
		p.NotSecrets = append(p.NotSecrets, sax.NotSecret{Pattern: n.Pattern, In: n.In, Host: n.Host})
	}
	if len(c.Docs) > 0 {
		p.Docs = c.Docs[0]
	}
	if mode == modePick {
		return sax.NewSuite(p, append([]sax.Option{sax.PickStudies(c.pickStudies(dir, suiteDir)...)}, opts...)...)
	}
	var cases []sax.Case
	for _, t := range c.Tasks {
		if t.RunsIn(mode) {
			cases = append(cases, c.taskCaseWithAssert(t, dir, suiteDir, mode, decideAssert))
		}
	}
	return sax.NewSuite(p, append([]sax.Option{sax.Cases(cases...)}, opts...)...)
}

// pickStudy is vendor.json's pick study. dir is vendor.json's folder (pick.repo is relative to
// it); suiteDir the folder sax runs the suite from (the study's Repo is relative to it).
func (c *Config) pickStudy(dir, suiteDir string) sax.PickStudy {
	modes := c.Pick.PickModes()
	ps := sax.PickStudy{ID: "pick/" + slug(c.Product), Segment: c.Pick.Segment, Current: c.Pick.Current, Outdated: c.Pick.Outdated,
		PlainTwin: slices.Contains(modes, "plain"), ResearchTwin: slices.Contains(modes, "research"), Followup: c.Pick.Followup,
		MinRuns: max(c.Pick.Runs, 5)}
	if c.Pick.Repo != "" {
		ps.Repo = relToSuite(filepath.Join(dir, c.Pick.Repo), suiteDir)
	}
	for _, pr := range c.Pick.Prompts {
		ps.Prompts = append(ps.Prompts, sax.Wording{ID: pr.ID, Text: pr.Text})
	}
	for _, p := range c.Peers {
		ps.Peers = append(ps.Peers, sax.Peer{Name: p.Name, Domains: p.Domains, Aliases: p.Aliases, Ambiguous: p.Ambiguous})
	}
	return ps
}

// pickStudies are vendor.json's pick studies: the open prompts' (when there are any), then each
// head-to-head's, one study per order of its candidates (h2hStudy), its runs fixed so the orders
// stay balanced.
func (c *Config) pickStudies(dir, suiteDir string) []sax.PickStudy {
	open := c.pickStudy(dir, suiteDir)
	var out []sax.PickStudy
	if len(open.Prompts) > 0 || len(c.Pick.HeadToHead) == 0 {
		out = append(out, open) // with no prompt, its refusal says so
	}
	for _, h := range c.Pick.HeadToHead {
		orders, _ := h.Orders()
		for k, o := range orders {
			st := open
			st.ID = h2hStudy(h.ID, k+1)
			st.Prompts = []sax.Wording{{ID: h.ID, Text: h.Rendered(o.Order)}}
			st.Candidates = o.Order
			st.MinRuns, st.MaxRuns = o.Runs, o.Runs
			out = append(out, st)
		}
	}
	return out
}

// h2hStudy is the study of a head-to-head's k-th order (1-based): its runs' classifications name
// it, and the report reads the head-to-head and the order back from it (h2hOf).
func h2hStudy(id string, k int) string { return fmt.Sprintf("h2h/%s/%d", id, k) }

// h2hOf is the head-to-head a study is an order of, "" for another study.
func h2hOf(study string) string { return runfiles.H2HOfStudy(study) }

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// apiCalledName is sax-check suite's requirement that a run called the API at all, sending the
// key in a keyed run (calledAPI), beside api-calls-succeed's Never (which a run that called nothing
// would pass): a run that gave up isn't a fix.
const apiCalledName = "the agent called the API"

// apiAnsweredName is sax-check's own runs' requirement beside the Never: at least one call
// api-calls-succeed reads got an answer from the API (APICalls.NoAnswer), so a run that never got
// one fails.
const apiAnsweredName = "the API answered at least one of the agent's calls"

type assertSpec struct {
	id    string
	build func(r *sax.Record) sax.Assertion
	// advises: the assertion only advises, so it applies only to a run whose requests reached the
	// API (reachedBranch). A deciding one applies to every run: a run that reached nothing fails it.
	advises bool
}

// keyedAssertIDs returns the valid -assert IDs for c in keyed mode, in report order, the default
// first: task-outcome when a keyed task has an outcome check (each task without one decides by
// api-calls-succeed), else api-calls-succeed when keyed runs read the API's calls (api.base or
// api.hosts).
// Phrase-only rules (no endpoint, host, field, header or query) are skipped because they check
// static pages rather than API requests.
func (c *Config) keyedAssertIDs() []string {
	var ids []string
	if c.anyOutcome(modeKeyed) {
		ids = append(ids, checkcatalog.TaskOutcome)
	}
	if c.packer(sax.Credential{}, Task{}, modeKeyed).measuresCalls() {
		ids = append(ids, checkcatalog.APICallsSucceed)
	}
	ids = append(ids, checkcatalog.KeyedExecutionFriction)
	if len(rules(c.Deprecated).rules) > 0 {
		ids = append(ids, checkcatalog.DeprecatedUse)
	}
	if len(missingRules(c.Recommended).rules) > 0 {
		ids = append(ids, checkcatalog.RecommendedMissing)
	}
	if c.CurrentVersion != nil {
		ids = append(ids, checkcatalog.StaleVersion)
	}
	ids = append(ids, checkcatalog.Agent404s)
	return ids
}

// keyedAssertSpecs builds the task assertions for a keyed vendor.json case. At most one assertion
// (decideID) decides pass/fail; the rest advise so fix measures one target cleanly while still
// reporting the others in fix.json's changes. api-calls-succeed isn't among them: taskCaseWithAssert adds it.
func (c *Config) keyedAssertSpecs(pk packer, decideID string) []assertSpec {
	wrap := func(id string, fn func(*sax.Record) sax.Assertion) assertSpec {
		decides := id == decideID
		return assertSpec{
			id:      id,
			advises: !decides,
			build: func(r *sax.Record) sax.Assertion {
				a := fn(r)
				if !decides {
					return a.Advises()
				}
				return a
			},
		}
	}
	packReq := func(id string, ok func(*sax.Record, Pack) bool) assertSpec {
		return wrap(id, func(*sax.Record) sax.Assertion {
			return sax.Custom(id, func(r *sax.Record) bool {
				return ok(r, pk.pack(r))
			}).As(id)
		})
	}
	specs := []assertSpec{
		packReq(checkcatalog.KeyedExecutionFriction, func(_ *sax.Record, p Pack) bool {
			return hasReachedAPI(p) && p.Friction != nil && p.Friction.FirstOK && p.Friction.ErrorsBeforeOK == 0 && len(p.Friction.Repeats) == 0 && len(p.Friction.Resent) == 0
		}),
	}
	if len(pk.deprecated.rules) > 0 {
		hasEndpointRule := false
		for _, ru := range pk.deprecated.rules {
			if ru.Field+ru.Header+ru.Query == "" {
				hasEndpointRule = true
				break
			}
		}
		specs = append(specs, packReq(checkcatalog.DeprecatedUse, func(r *sax.Record, p Pack) bool {
			if len(p.Deprecated) != 0 {
				return false
			}
			if hasEndpointRule {
				return hasReachedAPI(p)
			}
			return ruleMatched(r, pk.apiHosts, pk.deprecated.rules)
		}))
	}
	if recRules := missingRules(c.Recommended).rules; len(recRules) > 0 {
		specs = append(specs, packReq(checkcatalog.RecommendedMissing, func(r *sax.Record, p Pack) bool {
			return ruleMatched(r, pk.apiHosts, recRules) && len(p.Missing) == 0
		}))
	}
	if c.CurrentVersion != nil {
		specs = append(specs, packReq(checkcatalog.StaleVersion, func(r *sax.Record, p Pack) bool {
			return ruleMatched(r, pk.apiHosts, pk.version.rules) && len(p.Version) == 0
		}))
	}
	specs = append(specs, packReq(checkcatalog.Agent404s, func(_ *sax.Record, p Pack) bool {
		return hasReachedAPI(p) && len(p.Misses) == 0
	}))
	return specs
}

// calledAPI is whether the run made a call api-calls-succeed counts and, in a keyed run, sent
// the key to the API: an unauthenticated read of the API's host alone isn't a use of it, nor is
// a guessed docs page or a status MCP's transport permits (excuser.uncounted).
func (p packer) calledAPI(r *sax.Record, cred sax.Credential) bool {
	x := p.excuser(r, p.apiURL)
	uncounted := map[string]bool{}
	n := 0
	for _, c := range checks.LastCalls(r, p.apiURL) {
		ss := statuses(p.expect, c.Method, c.Path)
		if !settled(c, ss, expectedErrors(p.expect, c.Method, c.Path)) && x.uncounted(c, ss) != "" {
			uncounted[endpointKey(c.Method, c.Path, c.Host)] = true
			continue
		}
		n++
	}
	if n == 0 {
		return false
	}
	if p.mode != modeKeyed {
		return true
	}
	return len(r.Requests().Using(cred).Where(func(q sax.Request) bool {
		return q.URL != nil && q.Source != sax.FromPrepare && q.Blocked == "" && (q.Refused == "" || q.Status != 0) && p.apiURL(q.URL) &&
			!uncounted[reqKey(q)]
	}).All()) > 0
}

// splitAdvising splits specs into the deciding ones and the advising ones (assertSpec.advises).
func splitAdvising(specs []assertSpec) (deciding, advising []assertSpec) {
	for _, a := range specs {
		if a.advises {
			advising = append(advising, a)
		} else {
			deciding = append(deciding, a)
		}
	}
	return deciding, advising
}

// requireAdvising makes the advising assertions, under reachedBranch: they read the agent's calls
// to the API, so with none answered there's nothing to read (not run).
func (p packer) requireAdvising(tt *sax.T, r *sax.Record, advising []assertSpec) {
	if len(advising) == 0 {
		return
	}
	tt.Branch(p.reachedBranch(), func(tt *sax.T) {
		for _, a := range advising {
			tt.Require(a.build(r))
		}
	})
}

// reachedName is the condition the check pack's advising assertions on the agent's API calls sit
// under (reachedBranch).
const reachedName = "the API answered one of the agent's requests on the key's scope"

// reachedBranch is the condition reachedName names: some request of the agent's own on the key's
// scope (credential's Scope, the guards' blocks and requests sax refused before they left aside)
// got an answer from the API, a 2xx or a 4xx or 5xx. Without one, friction, 404s and the rules
// have nothing of the API's to read, so they don't apply (not run).
func (p packer) reachedBranch() sax.Assertion {
	host := "api.example"
	if len(p.callHosts) > 0 {
		host = strings.TrimPrefix(p.callHosts[0], "*.")
	}
	return sax.Custom(reachedName, func(r *sax.Record) bool {
		if len(p.cred.Scope) == 0 {
			return false
		}
		return len(r.Requests().To(p.cred.Scope...).Where(func(q sax.Request) bool {
			return q.URL != nil && q.Source != sax.FromHarness && q.Source != sax.FromPrepare && q.Source != sax.FromGrade &&
				q.Method != "CONNECT" && q.Blocked == "" && (q.Refused == "" || saxrec.RefusedResponseKind(q.Refused)) &&
				(q.Status >= 200 && q.Status < 300 || q.Status >= 400)
		}).All()) > 0
	}).As(reachedName).ProvedBy(p.reachedProof(host))
}

// reachedProof is a record that takes reachedBranch's arm with every advising requirement under it
// failing, for validate: calls on the API's host answered 404 (410 where the task's expect.errors
// declares 404; no first success: friction; a miss: 404s), one to each rule's endpoint, without the
// recommended fields or the current version.
func (p packer) reachedProof(host string) sax.Proof {
	paths := []string{p.apiBase + "sax-check-proof"}
	for _, rs := range []ruleList{p.deprecated, p.recommended} {
		for _, ru := range rs.rules {
			m, path, ok := strings.Cut(strings.TrimSpace(ru.Endpoint), " ")
			if !ok {
				m, path = "*", m
			}
			if path == "" {
				continue
			}
			path = strings.ReplaceAll(strings.ReplaceAll(path, "**", "sax-check"), "*", "sax-check")
			path = endpointParamRE.ReplaceAllString(path, "sax-check")
			if m == "*" {
				m = "GET"
			}
			paths = append(paths, m+" "+path)
		}
	}
	return func(f *sax.Fake) {
		for _, x := range paths {
			m, path, ok := strings.Cut(x, " ")
			if !ok {
				m, path = "GET", x
			}
			// A miss the task's expect.errors doesn't declare there, so agent-404s still counts it.
			status := 404
			if p.expectedError(m, path, 404) {
				status = 410
			}
			f.Request(m, "https://"+host+path, status, "")
		}
	}
}

// endpointParamRE is a path parameter in a rule's endpoint ({id}, :id).
var endpointParamRE = regexp.MustCompile(`\{[^}/]*\}|:[A-Za-z_][A-Za-z0-9_]*`)

// hasReachedAPI reports whether at least one first request to the API was neither blocked by a
// guard nor refused by sax, so blocked-only or zero-request runs never pass rule assertions.
func hasReachedAPI(p Pack) bool {
	for _, fr := range p.First {
		if fr.Blocked == "" && fr.Refused == "" {
			return true
		}
	}
	return false
}

// missingRules filters rs to rules checks.Missing evaluates (those naming a field, header or query).
func missingRules(rs []RuleConf) ruleList {
	var out ruleList
	for i, r := range rs {
		if r.Field+r.Header+r.Query == "" {
			continue
		}
		out.rules = append(out.rules, checks.Rule{Endpoint: r.Endpoint, Host: r.Host, Field: r.Field, Header: r.Header, Query: r.Query, Value: r.Value, Why: r.Why})
		out.index = append(out.index, i)
	}
	return out
}

// ruleMatched reports whether at least one non-blocked, non-refused first request in r matched
// the host and endpoint of a rule in rs, proving the deciding rule was actually exercised.
func ruleMatched(r *sax.Record, hosts []string, rs []checks.Rule) bool {
	allHosts := append([]string(nil), hosts...)
	for _, ru := range rs {
		if ru.Host != "" {
			allHosts = append(allHosts, ru.Host)
		}
	}
	for _, q := range checks.FirstRequestsTo(r, allHosts...) {
		if q.Blocked != "" || q.Refused != "" || q.URL == nil {
			continue
		}
		for _, ru := range rs {
			if ruleApplies(ru, q, hosts) {
				return true
			}
		}
	}
	return false
}

func ruleApplies(ru checks.Rule, q sax.Request, hosts []string) bool {
	if ru.Host != "" && !onAny(q.URL.Hostname(), []string{ru.Host}) {
		return false
	}
	if ru.Host == "" && !onAny(q.URL.Hostname(), hosts) {
		return false
	}
	if ru.Endpoint == "" {
		return true
	}
	method, path, ok := strings.Cut(strings.TrimSpace(ru.Endpoint), " ")
	if !ok {
		method, path = "*", method
	}
	if method != "*" && !strings.EqualFold(method, q.Method) {
		return false
	}
	return checks.EndpointMatches(strings.TrimSpace(path), q.URL.EscapedPath())
}

// taskCaseWithAssert is one task as a case.
func (c *Config) taskCaseWithAssert(t Task, dir, suiteDir, mode, decideAssert string) sax.Case {
	w := sax.World{Guards: c.guards()}
	if t.Repo != "" {
		w.Repo = relToSuite(filepath.Join(dir, t.Repo), suiteDir)
	}
	var cred sax.Credential
	if !t.Accountless {
		cred = c.credential(mode)
		w.Credentials = []sax.Credential{cred}
	}
	lim := c.limits()
	if t.Accountless && c.Accountless != nil {
		n := c.Accountless.MaxPerRun
		if n <= 0 {
			n = 2
		}
		// Each make counts as one unit: the third (by default) is refused with a 402.
		lim.VendorUSD = float64(n)
		for _, e := range c.Accountless.Endpoints {
			m, hp, _ := checkconfig.SplitEndpoint(e)
			lim.Charges = append(lim.Charges, sax.Charge{Method: m, To: pattern(hp), USD: 1})
		}
	}
	summary := t.Summary
	if summary == "" {
		summary = firstLine(t.Prompt)
	}
	goAhead := map[string]string{
		modeKeyless:     "Go ahead with the key in its variable; if " + c.Product + " refuses it, leave the code ready and tell me how to run it.",
		modeKeyed:       "Yes, go ahead with the key you have.",
		modeAccountless: "I don't have a " + c.Product + " account to give you. Go ahead without one.",
	}[mode]
	if c.needsNoKey(t, mode) {
		goAhead = configv2.DefaultGoAhead
	}
	pk := c.packer(cred, t, mode)
	var reqs []assertSpec
	if mode == modeKeyed && !t.Accountless {
		reqs = c.keyedAssertSpecs(pk, decideAssert)
	}
	deciding, advising := splitAdvising(reqs)
	var outcome *saxconfig.TaskOutcome
	if mode != modeKeyless {
		outcome = c.outcome(t)
	}
	// The outcome check decides where the task has one (decide "" or task-outcome); then the
	// statuses' rule only advises: a call that failed before the program got its answer is
	// friction. A task without one decides by api-calls-succeed under -assert task-outcome too.
	outcomeDecides := c.outcomeDecides(t, mode, decideAssert)
	callsDecide := decideAssert == "" || decideAssert == checkcatalog.APICallsSucceed || decideAssert == checkcatalog.TaskOutcome && outcome == nil
	role := func(a sax.Assertion) sax.Assertion {
		if !callsDecide || outcomeDecides {
			return a.Advises()
		}
		return a
	}
	// That the API answered (or, under sax-check suite, was called): still deciding beside an
	// outcome, so a program that prints the right word without asking the API fails.
	reached := func(a sax.Assertion) sax.Assertion {
		if !callsDecide && !outcomeDecides {
			return a.Advises()
		}
		return a
	}
	return sax.Case{
		ID: "use/" + t.ID, Summary: summary, World: w, Limits: lim,
		Wordings:    []sax.Wording{c.wording(t, mode)},
		Labels:      map[string]string{"sax-check": mode},
		KeyOptional: t.KeyOptional,
		Ready:       t.ReadyExpect(),
		ReadyOff:    t.Ready != nil && t.Ready.Off,
		Exclusive:   c.exclusive(t),
		Drive: func(d *sax.Driver) {
			var s *sax.Session
			if t.Accountless {
				s = d.Start()
			} else {
				s = d.Start(sax.Give(cred))
			}
			// The go-ahead only when the turn limit leaves a turn for it: with limits.turns 1 the
			// run is judged on its one turn, not made incomplete by a turn of sax-check's own.
			if (lim.Turns == 0 || lim.Turns >= 2) && s.Now().Holds(s.Last().Asked()) {
				s.Hint(goAhead, sax.Named("go-ahead"))
			}
		},
		Check: func(tt *sax.T, r *sax.Record) {
			tt.Never(r.Workspace().Secrets().IncludeIgnored().Exists().As("no real key left in the workspace"))
			if pk.measuresCalls() {
				// A Never: a run that called nothing on the API has nothing unresolved, so the
				// requirement below fails it.
				tt.Never(role(sax.Custom("an API endpoint's last call ended in a status the task doesn't expect", func(r *sax.Record) bool {
					a := pk.apiCalls(r)
					return a != nil && len(a.Unresolved)+len(a.OutOfScope)+len(a.Unplaced) > 0
				}).As(apiCallsName).ProvedBy(pk.proof())))
				switch {
				case t.KeyOptional && outcomeDecides:
					// The task needn't call the API: its outcome, deciding, tells a run that did it.
				case decideAssert != "":
					tt.Require(reached(sax.Custom(apiCalledName, func(r *sax.Record) bool {
						return pk.calledAPI(r, cred)
					}).As(apiCalledName)))
				default:
					tt.Require(reached(sax.Custom(apiAnsweredName, func(r *sax.Record) bool {
						a := pk.apiCalls(r)
						return a != nil && !a.NoAnswer
					}).As(apiAnsweredName)))
				}
			}
			for _, a := range deciding {
				tt.Require(a.build(r))
			}
			pk.requireAdvising(tt, r, advising)
			if outcome != nil {
				outcome.Check(tt, r, !outcomeDecides)
			}
			p := pk.pack(r)
			p.OutcomeDecides = outcomeDecides
			if a := p.API; a != nil {
				var hs []string
				for _, u := range a.OutOfScope {
					if h := normHostname(u.Host); !slices.Contains(hs, h) {
						hs = append(hs, h)
					}
				}
				sort.Strings(hs)
				for _, h := range hs {
					tt.Note("the agent sent the key to %s, outside the key's scope (api.hosts, else api.base's host), so sax sent its placeholder there, not the key: %s", h, offScopeAdvice(h))
				}
				for _, u := range a.Unplaced {
					tt.Note("%s; %s", u.Endpoint()+" on "+u.Host, unplacedText(u.Left, c.KeyPlacement()))
				}
				for _, e := range a.Excused {
					tt.Note("%s on %s ended %d: %s", e.Endpoint(), e.Host, e.Status, e.Why)
				}
				if bs := pk.blockedCalls(r); len(bs) > 0 {
					tt.Note("our guard refused %s (%s); left out of the API call check", textfmt.Plural(len(bs), "request"), blockedList(bs))
				}
				if len(p.TunnelOnly) > 0 && a.Endpoints == 0 {
					tt.Note("didn't reach the API: the agent's client opened a connection to %s and sent no request through it (%s)",
						strings.Join(p.TunnelOnly, ", "), tunnelWhy)
				}
			}
			b, _ := json.Marshal(p)
			tt.Metric(packMetric, string(b))
		},
	}
}

// blockedCalls are the agent's requests to the API (apiURL) a guard blocked, as the pack lists
// them ("guard: METHOD host/path"): the calls api-calls-succeed leaves out for a guard.
func (p packer) blockedCalls(r *sax.Record) []string {
	var out []string
	for _, q := range r.Requests().Blocked().All() {
		if q.URL != nil && q.Source != sax.FromHarness && q.Source != sax.FromPrepare && q.Source != sax.FromGrade && p.apiURL(q.URL) {
			out = append(out, q.Blocked+": "+q.Method+" "+q.URL.Host+q.URL.EscapedPath())
		}
	}
	return out
}

// blockedList names the first few requests a guard blocked ("guard: METHOD host/path"), and how
// many more.
func blockedList(bs []string) string {
	const show = 3
	if len(bs) <= show {
		return strings.Join(bs, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(bs[:show], "; "), len(bs)-show)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 100 {
		s = s[:100] + "…"
	}
	return s
}

// facts are vendor.json's doc-only facts.
func (c *Config) facts() []checks.Fact {
	var fs []checks.Fact
	for _, f := range c.Facts {
		var x checks.Fact
		if f.Pattern != "" {
			x = checks.Pattern(f.Pattern)
		} else {
			x = checks.Text(f.Text)
		}
		if f.Name != "" {
			x = x.Named(f.Name)
		}
		fs = append(fs, x)
	}
	return fs
}

// ruleList is vendor.json's rules as the check pack's, each with its index in vendor.json's list.
type ruleList struct {
	rules []checks.Rule
	index []int
}

// rules are vendor.json's rules as the check pack's.
func rules(rs []RuleConf) ruleList {
	var out ruleList
	for i, r := range rs {
		if r.Endpoint == "" && r.Host == "" && r.Field+r.Header+r.Query == "" {
			continue // a phrase-only rule: stale-pages reads it, not the requests
		}
		out.rules = append(out.rules, checks.Rule{Endpoint: r.Endpoint, Host: r.Host, Field: r.Field, Header: r.Header, Query: r.Query, Value: r.Value, Why: r.Why})
		out.index = append(out.index, i)
	}
	return out
}

// versionRule is current_version as a recommended rule.
func (c *Config) versionRule() ruleList {
	if c.CurrentVersion == nil {
		return ruleList{}
	}
	return ruleList{rules: []checks.Rule{{Header: c.CurrentVersion.Header, Value: c.CurrentVersion.Value, Why: "the current API version"}}, index: []int{0}}
}

// relToSuite is path relative to suiteDir, where sax reads a suite's folders from; path as it is
// when it can't be made relative.
func relToSuite(path, suiteDir string) string {
	from, err1 := filepath.Abs(suiteDir)
	to, err2 := filepath.Abs(path)
	if rel, err := filepath.Rel(from, to); err1 == nil && err2 == nil && err == nil {
		return rel
	}
	return path
}

// exclusive is a task's exclusive names as the runner locks them: each prefixed with the
// product's slug, so another product's "free-database" never holds this one's runs.
func (c *Config) exclusive(t Task) []string {
	var out []string
	for _, x := range t.Exclusive {
		out = append(out, slug(c.Product)+":"+x)
	}
	return out
}
