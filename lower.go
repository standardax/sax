// The lowering layer: a *Suite as internal/suite's plain data, and the engine, the part of the
// command that reads sax's unexported types (a case's refusals, its runner Spec and Hooks, Check
// over a record, validate, the manifest's model and a case's hash). Everything after the lowering
// is the command's.

package sax

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"text/template"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// lower is s as the command reads it.
func (s *Suite) lower() *suite.Suite {
	ls := &suite.Suite{Product: pickProduct(s.product), Formats: s.product.formats(), Picks: pickStudies(s.picks),
		Budget: s.budget, VendorBudget: s.vendorBudget, Docs: s.product.Docs, PageSources: s.pageSources,
		Options: suite.Options{Judge: s.judge, Sandbox: s.sandbox, Inbox: s.inbox},
		Engine:  &engine{s: s, at: map[string]*Suite{}}, Offline: func(dir string) ([]string, []string) { return offlineFindings(s, dir) }}
	for _, c := range s.cases {
		ls.Cases = append(ls.Cases, caseInfo(c))
	}
	return ls
}

// caseInfo is a case's plain data.
func caseInfo(c Case) suite.CaseInfo {
	ci := suite.CaseInfo{CaseMeta: measure.CaseMeta{ID: c.ID, Summary: c.Summary, Labels: c.Labels, Tags: c.Tags,
		Pages: c.Pages, Sources: c.Sources, Skip: c.Skip, LimitUSD: c.Limits.USD,
		Charged: len(c.Limits.Charges) > 0, VendorUSD: c.Limits.CaseVendorUSD},
		Reference: c.Reference, Live: liveCredentials(c),
		Credentials: credSpecs(worldCredentials(c.World)), Person: personSpec(c.World)}
	ci.CredScopes = credScopes(c.World)
	switch {
	case len(c.Exclusive) > 0:
		ci.Serial = "the case names Exclusive resources"
	case len(runner.LockNames(nil, worldCredSpecs(c.World))) > 0:
		ci.Serial = "the case uses a stored MCP OAuth token"
	}
	for _, sk := range c.World.Skills {
		ci.Skills = append(ci.Skills, sk.Name)
	}
	return ci
}

// engine is suite.Engine over a *Suite.
type engine struct {
	s  *Suite
	mu sync.Mutex
	at map[string]*Suite // the suite read from each -suite-dir
}

// in is the suite with its directory set: a copy per directory, so runs in parallel share it.
func (e *engine) in(dir string) *Suite {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s, ok := e.at[dir]; ok {
		return s
	}
	cp := *e.s
	cp.dir = dir
	e.at[dir] = &cp
	return &cp
}

// caseOf is the case ref names: the suite's, or a pick study's agent run.
func caseOf(s *Suite, ref suite.CaseRef) (*Case, error) {
	if q := ref.Pick; q != nil {
		turns := 1
		if q.Followup != "" {
			turns = 2
		}
		return &Case{ID: q.ID, Summary: q.Summary, World: World{Repo: q.Repo},
			Limits:   Limits{Turns: turns, Timeout: q.Timeout},
			Wordings: []Wording{{ID: q.Prompt.ID, Text: templateLiteral(q.Prompt.Text)}}, // a prompt isn't a template
			Drive: func(d *Driver) {
				s := d.Start()
				// The follow-up only after an answer: an empty or failed first turn has none.
				if q.Followup != "" && strings.TrimSpace(s.Last().Text) != "" {
					s.Say(q.Followup, Named("followup"))
				}
			},
			Check: func(t *T, r *Record) {}}, nil
	}
	return s.caseByID(ref.ID)
}

func (e *engine) Refusals(ref suite.CaseRef, in suite.RefusalInput) error {
	c, err := caseOf(e.in(in.SuiteDir), ref)
	if err != nil {
		return err
	}
	if err := supportedFor(*c, in.Harness); err != nil {
		return &measure.Refused{Err: fmt.Errorf("case %s: %w", c.ID, err)}
	}
	if err := liveAllowed(*c, in.Live); err != nil {
		return &measure.Refused{Err: fmt.Errorf("case %s: %w", c.ID, err)}
	}
	if missing := backendRefusals(*c, in.Backend); len(missing) > 0 {
		return &measure.Refused{Err: fmt.Errorf("case %s: the sandbox can't support %s", c.ID, strings.Join(missing, ", "))}
	}
	if missing := inboxRefusals(*c, in.Inbox, in.Backend); len(missing) > 0 {
		return &measure.Refused{Err: fmt.Errorf("case %s: %s", c.ID, strings.Join(missing, "; "))}
	}
	// worldFindings holds exerciseFindings, which holds promptFindings.
	if f := append(worldFindings(*c), localFindings(*c)...); len(f) > 0 {
		return errors.New(strings.Join(f, "; "))
	}
	return nil
}

func (e *engine) WorldFindings(ref suite.CaseRef, suiteDir string) []string {
	c, err := caseOf(e.in(suiteDir), ref)
	if err != nil {
		return []string{err.Error()}
	}
	return append(worldFindings(*c), localFindings(*c)...)
}

// Judged reports whether a case's Check judges anything, and whether its judged assertions decide.
func (e *engine) Judged(ref suite.CaseRef, suiteDir string) (judged, deciding bool) {
	s := e.in(suiteDir)
	c, err := caseOf(s, ref)
	if err != nil {
		return false, false
	}
	if holdsJudgeInSource(suiteDir, c.ID) {
		return true, true
	}
	return hasJudges(*c, s), hasDecidingJudges(*c, s)
}

// holdsJudgeInSource reports whether the case's Drive or Check, in the suite's source, calls
// Holds on a sax.Judge (srcscan.HoldsJudge): a branch on the judge the empty record may not
// reach. False when the source can't be read.
func holdsJudgeInSource(suiteDir, id string) bool {
	src, err := srcscan.Load(cmp.Or(suiteDir, "."))
	if err != nil {
		return false
	}
	return src.HoldsJudge(src.CaseByID(id))
}

// JudgeRefusal is why judge can't grade the case's judged assertions: criteria (the evidence
// judge) need one generative judge (llm.CanJudgeEvidence). Nil when it can, or nothing needs it.
func (e *engine) JudgeRefusal(ref suite.CaseRef, suiteDir string, judge *llm.Engine) error {
	s := e.in(suiteDir)
	c, err := caseOf(s, ref)
	if err != nil || judge == nil || !usesCriteria(*c, s) {
		return nil
	}
	if err := llm.CanJudgeEvidence(judge.ForEvidence().Provider()); err != nil {
		return fmt.Errorf("case %s has criteria, and %w", c.ID, err)
	}
	return nil
}

func (e *engine) RunSpec(ref suite.CaseRef, spec runner.Spec, in suite.RunInput) (runner.Spec, runner.Hooks, error) {
	s := e.in(spec.SuiteDir)
	c, err := caseOf(s, ref)
	if err != nil {
		return spec, runner.Hooks{}, err
	}
	wording, err := pickWording(*c, in.Wording, in.RunIndex)
	if err != nil {
		return spec, runner.Hooks{}, err
	}
	w, judge, ctx := c.World, in.Judge, in.Ctx
	spec.CaseID, spec.WordingID = c.ID, wording.ID
	spec.Credentials, spec.MCP = worldCredSpecs(w), mcpSpecs(w)
	spec.Inboxes, spec.Registries, spec.Ports, spec.Browser = w.Inboxes, w.Registries, w.Ports, w.Browser
	spec.Services, spec.SetupFiles, spec.Person = serviceSpecs(w), w.SetupFiles, personSpec(w)
	spec.RenderGuards = func(tc runner.TemplateContext) ([]proxy.Guard, error) { return proxyGuards(w.Guards, tc) }
	spec.RenderEnv = worldEnv(w)
	spec.Timeout, spec.Turns, spec.USD = c.Limits.Timeout, c.Limits.Turns, c.Limits.USD
	spec.VendorUSD, spec.Charges = c.Limits.VendorUSD, proxyCharges(c.Limits.Charges)
	spec.GradeVendorUSD = c.Limits.GradeVendorUSD
	spec.MaxRequests = c.Limits.MaxRequests
	spec.Prepare, spec.Grading, spec.ReferenceLib, spec.ReferenceDir = w.Prepare, c.Grading, s.refLib, c.Reference
	if spec.Skills, err = runnerSkills(w.Skills); err != nil {
		return spec, runner.Hooks{}, err
	}
	spec.Repo, spec.Exclusive, spec.KeepDependencies = w.Repo, c.Exclusive, w.KeepDependencies
	if w.RepoGit != nil {
		g := runner.GitRepo(*w.RepoGit)
		spec.RepoGit = &g
	}
	var hooks runner.Hooks
	if c.Drive != nil {
		hooks.Drive = func(h runner.Handle) {
			playDrive(*c, &Driver{h: h, wording: wording, creds: w.Credentials, browser: browserWS(w), services: serviceAddrs(w), suite: s, judge: judge,
				keyless: spec.Keyless})
		}
	}
	if w.Reset != nil {
		hooks.Reset = func(h runner.SetupHandle) error { return w.Reset(&Setup{h: h}) }
	}
	spec.Exercise = exerciseSpec(c.Exercise)
	if c.VerifyRun != nil {
		hooks.Verify = func(h runner.SetupHandle, phase string) error { return c.VerifyRun(&Setup{h: h}, phase) }
	}
	if c.Grade != nil {
		hooks.Grade = func(h runner.GradeHandle) {
			c.Grade(&Grader{h: h, record: func(rc *rec.Record) *Record {
				rr := driveRecord(rc, h.RunDir(), h.Secrets(), s, judge)
				rr.ctx = ctx
				rr.sync = h.SyncLive
				return rr
			}})
		}
	}
	if w.Cleanup != nil {
		hooks.Cleanup = func(h runner.SetupHandle, rc *rec.Record) error {
			return w.Cleanup(&Setup{h: h}, newRecord(rc, h.RunDir(), h.Secrets()).withProduct(&s.product))
		}
	}
	return spec, hooks, nil
}

func (e *engine) Judge(ctx context.Context, ref suite.CaseRef, r *rec.Record, env suite.JudgeEnv) verdict.Run {
	s := e.in(env.SuiteDir)
	c, err := caseOf(s, ref)
	if err != nil {
		// No Check to run: the verdict decides nothing, so the run doesn't pass.
		return verdict.Run{Notes: []string{err.Error()}, Incomplete: "nothing decided: " + err.Error()}
	}
	rr := newRecord(r, env.RunDir, env.Secrets).withProduct(&s.product)
	rr.judge, rr.ctx, rr.red, rr.strip = env.Judge, ctx, env.Redactor, env.Strip
	exec := env.Exec
	if sv := env.Saved; sv != nil {
		cfg := offlineConfig(s, *c, env.RunDir, env.SuiteDir, sv.Image, r)
		cfg.CredEnv = runner.SavedCredEnv(r, cfg.Credentials, nil)
		cfg.Sandbox, cfg.Launcher = sv.Sandbox, sv.Launcher
		exec = runner.NewOffline(ctx, cfg).Exec
	}
	installExec(rr, exec)
	v := judgeCase(rr, *c, s)
	if ref.Pick != nil {
		v.Incomplete = "" // a pick run's Check is empty: its classification, not a verdict, is its result
		v.Pick, v.NoKeyedCall, v.NoKeyedCallExpected, v.AskedForKey = true, "", false, ""
		v.ReadyUpToAuth = nil
	}
	v.Notes = append(v.Notes, rr.takeNotes()...)
	return v
}

func (e *engine) Validate(in suite.ValidateInput) suite.Findings {
	s := e.in(in.SuiteDir)
	v := validateFor(s, in.Judge, in.Backend, in.Inbox)
	v.findings = append(v.findings, harnessFindings(s, in.Harnesses)...)
	tf, tw := toolChecks(s, in.SuiteDir, in.Backend)
	return suite.Findings{Needs: v.needs, Warnings: append(v.warnings, tw...), Findings: append(v.findings, tf...)}
}

func (e *engine) Manifest(ids []string, in suite.ManifestInput) (manifest.Manifest, error) {
	s := e.in(in.SuiteDir)
	var cases []Case
	if ids != nil {
		want := map[string]bool{}
		for _, id := range ids {
			if _, err := s.caseByID(id); err != nil {
				return manifest.Manifest{}, err
			}
			want[id] = true
		}
		cases = []Case{}
		for _, c := range s.cases {
			if want[c.ID] {
				cases = append(cases, c)
			}
		}
	}
	return buildManifest(s, cases, manifest.Options{SuiteDir: in.SuiteDir, ReferenceRun: in.ReferenceRun, CasesOnly: in.CasesOnly}), nil
}

func (e *engine) CaseHash(ref suite.CaseRef, suiteDir string, src *srcscan.Pkg) (hash, basis string, err error) {
	s := e.in(suiteDir)
	c, err := caseOf(s, ref)
	if err != nil {
		return "", "", err
	}
	return caseHash(s, *c, cmp.Or(suiteDir, "."), src)
}

// credScopes are a world's credentials' scopes, in declaration order.
func credScopes(w World) []pattern.Spec {
	var out []pattern.Spec
	for _, cr := range worldCredSpecs(w) {
		out = append(out, cr.Scope...)
	}
	return out
}

// driveRecord wraps a record of a run in progress for Drive and Grade: with the product, for
// Workspace.Secrets, and the run's judge, which Drive may branch on.
func driveRecord(rc *rec.Record, runDir string, secrets []string, s *Suite, judge *judgeEngine) *Record {
	rr := newRecord(rc, runDir, secrets)
	if s != nil {
		rr.withProduct(&s.product)
	}
	rr.judge = judge
	return rr
}

// pickWording is the run's wording: the one -wording names, else the run index's (runIndex mod
// the number of wordings, so repeated runs rotate through them), else the first.
func pickWording(c Case, wording string, runIndex int) (Wording, error) {
	if len(c.Wordings) == 0 {
		return Wording{}, fmt.Errorf("case %s has no wordings", c.ID)
	}
	if wording != "" {
		for _, w := range c.Wordings {
			if w.ID == wording {
				return w, nil
			}
		}
		return Wording{}, fmt.Errorf("case %s has no wording %q", c.ID, wording)
	}
	i := runIndex % len(c.Wordings)
	if i < 0 {
		i = 0
	}
	return c.Wordings[i], nil
}

// pickFindings are validate's findings for pick studies.
func pickFindings(s *Suite) []string {
	return measure.PickFindings(pickProduct(s.product), pickStudies(s.picks))
}

func pickProduct(p Product) measure.Product {
	return measure.Product{Name: p.Name, Aliases: p.Aliases, Domains: p.Domains, Ambiguous: p.Ambiguous, Vendor: p.Vendor, Siblings: pickPeers(p.Siblings)}
}

func pickPeers(ps []Peer) []measure.Peer {
	var out []measure.Peer
	for _, p := range ps {
		out = append(out, measure.Peer{Name: p.Name, Domains: p.Domains, Aliases: p.Aliases, NoPublicAPI: p.NoPublicAPI, Ambiguous: p.Ambiguous})
	}
	return out
}

func pickStudies(sts []PickStudy) []measure.Study {
	var out []measure.Study
	for _, st := range sts {
		ms := measure.Study{ID: st.ID, Segment: st.Segment, Peers: pickPeers(st.Peers), Current: st.Current, Outdated: st.Outdated,
			PlainTwin: st.PlainTwin, ResearchTwin: st.ResearchTwin, MemoryBaseline: st.MemoryBaseline, NoLLMPeer: st.NoLLMPeer, Repo: st.Repo, Followup: st.Followup, MinRuns: st.MinRuns, MaxRuns: st.MaxRuns, MaxUSD: st.MaxUSD, Candidates: st.Candidates}
		for _, p := range st.Prompts {
			ms.Prompts = append(ms.Prompts, measure.Prompt{ID: p.ID, Text: p.Text})
		}
		out = append(out, ms)
	}
	return out
}

// What sax hands internal/runner: the world as plain data, and offline Exec wired into the record
// Check reads.

// credSpec is a credential as the runner takes it.
func credSpec(c Credential) runner.CredentialSpec {
	s := runner.CredentialSpec{Name: c.Name, Secrets: c.Secrets, AgentEnv: c.AgentEnv, AgentTemplate: c.AgentTemplate,
		PlaceholderLike: c.PlaceholderLike, PlaceholderPrefix: c.PlaceholderPrefix, Placement: c.Placement, RequirePrefix: c.RequirePrefix}
	switch f := c.Flow.(type) {
	case nil, StaticKey:
		s.Flow = runner.FlowStatic
	case ClientCredentials:
		s.Flow = runner.FlowClientCredentials
		spec := f.TokenURL.spec()
		s.TokenURL = &spec
		s.PassTokens = f.PassTokens
	case Signing:
		s.Flow = runner.FlowSigning
	case AuthCode:
		s.Flow = runner.FlowAuthCode
		s.Account, s.Scopes, s.PassTokens = accountSpec(f.Account), f.Scopes, f.PassTokens
	case DeviceCode:
		s.Flow = runner.FlowDeviceCode
		s.Account = accountSpec(f.Account)
	case MCPOAuth:
		s.Flow = runner.FlowMCPOAuth
	default:
		s.Flow = fmt.Sprintf("%T", f) // refused by supported, and by the runner
	}
	for _, p := range c.Scope {
		s.Scope = append(s.Scope, p.spec())
	}
	return s
}

// proxyCharges are the case's declared charges as the proxy counts them.
func proxyCharges(cs []Charge) []proxy.Charge {
	var out []proxy.Charge
	for _, c := range cs {
		out = append(out, proxy.Charge{Method: c.Method, To: c.To.spec(), USD: c.USD, PerItem: c.PerItem, PerBody: c.PerBody, PerResponse: c.PerResponse, Unit: c.Unit})
	}
	return out
}

// chargeFindings are what's wrong with a case's vendor spend cap and charges.
func chargeFindings(c Case) []string {
	var out []string
	if !suite.ValidUSD(c.Limits.VendorUSD) {
		out = append(out, c.ID+": Limits.VendorUSD must be zero or more")
	}
	if c.Limits.VendorUSD > 0 && len(c.Limits.Charges) == 0 {
		out = append(out, c.ID+": Limits.VendorUSD caps spend counted with Charges, and the case declares none")
	}
	switch g := c.Limits.GradeVendorUSD; {
	case g < 0 || math.IsNaN(g) || math.IsInf(g, 0):
		out = append(out, c.ID+": Limits.GradeVendorUSD must be zero or more")
	case g > 0 && len(c.Limits.Charges) == 0:
		out = append(out, c.ID+": Limits.GradeVendorUSD caps grading's spend counted with Charges, and the case declares none")
	case g > 0 && c.Grade == nil:
		out = append(out, c.ID+": Limits.GradeVendorUSD is grading's allowance, and the case has no Grade to spend it")
	}

	if c.Limits.MaxRequests < 0 {
		out = append(out, c.ID+": Limits.MaxRequests must be zero (none) or more")
	}
	if !suite.ValidUSD(c.Limits.CaseVendorUSD) {
		out = append(out, c.ID+": Limits.CaseVendorUSD must be zero (none) or more")
	}
	if c.Limits.CaseVendorUSD > 0 && len(c.Limits.Charges) == 0 {
		out = append(out, c.ID+": Limits.CaseVendorUSD caps spend counted with Charges, and the case declares none")
	}
	for i, ch := range c.Limits.Charges {
		if ch.To.host == "" {
			out = append(out, fmt.Sprintf("%s: Limits.Charges[%d] has no pattern (To)", c.ID, i))
		}
		if !suite.ValidUSD(ch.USD) {
			out = append(out, fmt.Sprintf("%s: Limits.Charges[%d] must cost zero or more dollars", c.ID, i))
		}
		if n := countSet(ch.PerItem, ch.PerBody, ch.PerResponse); n > 1 {
			out = append(out, fmt.Sprintf("%s: Limits.Charges[%d] gives more than one of PerItem, PerBody and PerResponse: a charge is priced one way", c.ID, i))
		}
	}
	return out
}

// countSet is how many of ss aren't empty.
func countSet(ss ...string) int {
	n := 0
	for _, s := range ss {
		if s != "" {
			n++
		}
	}
	return n
}

// templateFindings are what's wrong with the world's credential templates: a value holding
// anything but {{.part}}, or naming no part, and a variable another credential or part already
// gives the agent.
func templateFindings(c Case) []string {
	var out []string
	owner := map[string]string{}
	creds := worldCredentials(c.World) // an MCP server's credential too
	for _, cr := range creds {
		for _, part := range slices.Sorted(maps.Keys(cr.AgentEnv)) {
			owner[cr.AgentEnv[part]] = cr.Name
		}
	}
	for _, cr := range creds {
		for _, name := range slices.Sorted(maps.Keys(cr.AgentTemplate)) {
			if _, err := runner.TemplateParts(cr.AgentTemplate[name]); err != nil {
				out = append(out, fmt.Sprintf("%s: credential %s, AgentTemplate %s: %v", c.ID, cr.Name, name, err))
			}
			if o, ok := owner[name]; ok {
				out = append(out, fmt.Sprintf("%s: credential %s, AgentTemplate %s: credential %s already gives the agent %s", c.ID, cr.Name, name, o, name))
			}
			owner[name] = cr.Name
		}
	}
	return out
}

// placementFindings are what's wrong with the world's credential placements: a part Secrets,
// AgentEnv or AgentTemplate names with none, a placement for no such part, a malformed one, one on
// a credential that's never swapped, and a remote MCP server's Header carrying a part in a header
// the part isn't placed in.
func placementFindings(c Case) []string {
	var out []string
	// A remote MCP server's Header carries the parts it names ({{.part}}) as placeholders, so
	// they need a placement too, even when only Setup.Issue sets them.
	headerParts := map[string]map[string]bool{}
	for _, s := range c.World.MCP {
		if s.Credential == nil || s.URL == "" {
			continue
		}
		for _, v := range s.Header {
			ps, _ := runner.TemplateParts(v)
			for _, p := range ps {
				if headerParts[s.Credential.Name] == nil {
					headerParts[s.Credential.Name] = map[string]bool{}
				}
				headerParts[s.Credential.Name][p] = true
			}
		}
	}
	for _, cr := range worldCredentials(c.World) {
		_, signing := cr.Flow.(Signing)
		_, oauth := cr.Flow.(MCPOAuth)
		if signing || oauth {
			if len(cr.Placement) > 0 {
				out = append(out, fmt.Sprintf("%s: credential %s: a %T credential is never swapped by a placement (drop Placement)", c.ID, cr.Name, cr.Flow))
			}
			continue
		}
		parts := maps.Clone(headerParts[cr.Name])
		if parts == nil {
			parts = map[string]bool{}
		}
		for p := range cr.Secrets {
			parts[p] = true
		}
		for p := range cr.AgentEnv {
			parts[p] = true
		}
		for _, t := range cr.AgentTemplate {
			ps, _ := runner.TemplateParts(t)
			for _, p := range ps {
				parts[p] = true
			}
		}
		for _, p := range slices.Sorted(maps.Keys(parts)) {
			if len(cr.Placement[p]) == 0 {
				out = append(out, fmt.Sprintf(`%s: credential %s part %s has no Placement: say where its value goes, e.g. Placement: map[string][]string{%q: {"header:Authorization"}} (or "basic:user", "query:api_key", "body:api_key"); placeholders are swapped only there`, c.ID, cr.Name, p, p))
			}
		}
		for _, p := range slices.Sorted(maps.Keys(cr.Placement)) {
			if !parts[p] {
				out = append(out, fmt.Sprintf("%s: credential %s: Placement names part %s, which neither Secrets, AgentEnv, AgentTemplate nor an MCP server's Header does", c.ID, cr.Name, p))
			}
			for _, pl := range cr.Placement[p] {
				if err := proxy.CheckPlacement(pl); err != nil {
					out = append(out, fmt.Sprintf("%s: credential %s part %s: %v", c.ID, cr.Name, p, err))
				}
			}
		}
	}
	for _, s := range c.World.MCP {
		cr := s.Credential
		if cr == nil || s.URL == "" {
			continue
		}
		if _, oauth := cr.Flow.(MCPOAuth); oauth {
			continue
		}
		for _, k := range slices.Sorted(maps.Keys(s.Header)) {
			ps, _ := runner.TemplateParts(s.Header[k])
			for _, p := range ps {
				if len(cr.Placement[p]) == 0 || placedInHeader(cr.Placement[p], k) {
					continue // none at all: the finding above
				}
				out = append(out, fmt.Sprintf("%s: MCP server %s: its Header %s carries credential %s part %s, which isn't placed there (add \"header:%s\" to its Placement)", c.ID, s.Name, k, cr.Name, p, k))
			}
		}
	}
	return out
}

// placedInHeader reports whether placements name header k.
func placedInHeader(placements []string, k string) bool {
	for _, pl := range placements {
		if name, ok := strings.CutPrefix(pl, "header:"); ok && strings.EqualFold(name, k) {
			return true
		}
	}
	return false
}

// credSpecs is credSpec over a world's credentials, in declaration order.
func credSpecs(cs []Credential) []runner.CredentialSpec {
	out := make([]runner.CredentialSpec, 0, len(cs))
	for _, c := range cs {
		out = append(out, credSpec(c))
	}
	return out
}

// standInInboxes are addresses for a world's inboxes before a run has made them (validate, the
// manifest's dry run): standInInbox's.
func standInInboxes(w World) map[string]string {
	out := map[string]string{}
	for _, n := range w.Inboxes {
		out[n] = standInInbox(n)
	}
	return out
}

// standInInbox is an inbox's address where no provider made one (validate, the manifest's dry
// run, Fake): <name>@ the default provider's domain, which names no tool.
func standInInbox(name string) string { return name + "@" + inbox.DefaultDomain }

// worldEnv renders World.Env for the runner.
func worldEnv(w World) func(runner.TemplateContext) (map[string]string, error) {
	return func(tc runner.TemplateContext) (map[string]string, error) {
		return renderEnvKeyless(w, tc.RunID, tc.RunDate, tc.Inboxes, tc.Services, tc.Keyless)
	}
}

// offlineConfig is offline Exec's view of a run of c, recorded in r.
func offlineConfig(s *Suite, c Case, runDir, suiteDir, image string, r *rec.Record) runner.OfflineConfig {
	cfg := runner.OfflineConfig{RunDir: runDir, Record: r, CaseID: c.ID, Image: image, WorkDir: agentDir(c.World),
		SuiteDir: suiteDir, Grading: c.Grading, Credentials: credSpecs(c.World.Credentials), RenderEnv: worldEnv(c.World),
		Services: serviceSpecs(c.World)}
	if s != nil {
		cfg.ReferenceLib = s.refLib
	}
	return cfg
}

// installExec wires offline Exec (the runner's) into the record Check reads.
func installExec(r *Record, exec func(runner.ExecSpec) runner.ExecResult) {
	r.execFn = func(cmd []string, c execConfig) ExecResult {
		res := exec(execSpec(cmd, c))
		if res.Note != "" {
			r.note(res.Note)
		}
		return ExecResult{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr, checks: res.Checks, unread: res.ChecksUnread}
	}
}

// execSpec is an Exec's command and options for the runner.
func execSpec(cmd []string, c execConfig) runner.ExecSpec {
	s := runner.ExecSpec{Argv: cmd, Env: c.env, Stdin: c.stdin, Dir: c.dir, Timeout: c.timeout, FreshPlaceholders: c.fresh}
	for _, cr := range c.creds {
		s.Creds = append(s.Creds, cr.Name)
	}
	return s
}

// agentDir is where the agent works in the sandbox: /work, or /work/<Folder> for a RepoGit.
func agentDir(w World) string {
	if w.RepoGit == nil {
		return runner.AgentDir(nil)
	}
	g := runner.GitRepo(*w.RepoGit)
	return runner.AgentDir(&g)
}

// runnerSkills is World.Skills for the runner; a Page skill is refused (checkSkill).
func runnerSkills(skills []Skill) ([]runner.Skill, error) {
	out := make([]runner.Skill, 0, len(skills))
	for _, s := range skills {
		if err := checkSkill(s); err != nil {
			return nil, err
		}
		out = append(out, runner.Skill{Name: s.Name, Dir: s.Dir})
	}
	return out, nil
}

// What a case needs that its sandbox backend can't guarantee: a run refuses it, validate reports
// it.

// backendRefusals lists what a case needs that its sandbox backend can't guarantee: without
// strict egress, anything that relies on the proxy being the only way out (credentials, guards,
// vendor spend caps, and the strict sandbox every case runs in); without sidecars, services, a
// browser and a person; with sidecars that aren't sealed, a browser and a person; without
// isolated sidecars and the agent's address, a local MCP server; without root exec,
// World.SetupFiles. Refusing is better than running such a case half-guarded.
func backendRefusals(c Case, b sandbox.Backend) []string {
	caps := b.Capabilities()
	w := c.World
	var out []string
	add := func(on bool, what, lacks string) {
		if on {
			out = append(out, fmt.Sprintf("%s (the %s sandbox backend has no %s)", what, b.Name(), lacks))
		}
	}
	if !caps.StrictEgress {
		const lacks = "strict egress: the agent could reach the network around the proxy"
		add(len(worldCredentials(w)) > 0, "credentials", lacks)
		add(len(w.Guards) > 0, "guards", lacks)
		add(c.Limits.VendorUSD > 0 || c.Limits.GradeVendorUSD > 0 || len(c.Limits.Charges) > 0, "vendor spend caps", lacks)
		add(true, "the strict sandbox every case runs in", lacks)
	}
	if !caps.Sidecars {
		const lacks = "sidecars"
		add(len(w.Services) > 0, "services", lacks)
		add(w.Browser, "a browser", lacks)
		add(w.Person != nil, "a simulated person", lacks)
	} else if !caps.SealedSidecars {
		const lacks = "sealed sidecars: a sidecar running the agent's code could reach the network around the proxy"
		add(w.Browser, "a browser", lacks)
		add(w.Person != nil, "a simulated person", lacks)
	}
	add(len(caps.Missing(runner.LocalMCPNeeds)) > 0 && slices.ContainsFunc(w.MCP, func(s MCPServer) bool { return s.URL == "" }), "a local MCP server",
		"isolated sidecars and the agent's address: the server runs in a container of its own, out of the agent's reach (give it a URL, or run on docker)")
	add(w.SetupFiles != "" && !caps.RootExec, "World.SetupFiles", "root exec: putting them in and taking them out runs as root")
	add(c.Grade != nil && !caps.RootExec, "Grade", "root exec: grading commands run on a snapshot only root can lock away from the agent")
	add(c.Exercise != nil && !caps.RootExec, "an exercise", "root exec: the exercise runs on a snapshot only root can lock away from the agent, and tries the app from out of its reach")
	return out
}

// sandboxWarnings are validate's warnings for what the sandbox backend runs but doesn't cap: a
// backend without a process limit ignores -agent-resources' pids.
func sandboxWarnings(backend string) []string {
	b, err := sandbox.Lookup(backend)
	if err != nil || b.Capabilities().ProcessLimit {
		return nil
	}
	return []string{fmt.Sprintf("the %s sandbox backend doesn't cap the agent's processes: -agent-resources' pids doesn't apply there (its memory and CPUs do)", b.Name())}
}

// sandboxFindings are validate's findings for what the suite's sandbox backend refuses.
func sandboxFindings(c Case, b sandbox.Backend) []string {
	var out []string
	for _, m := range backendRefusals(c, b) {
		out = append(out, fmt.Sprintf("%s: uses %s: a run refuses it", c.ID, m))
	}
	return out
}

// What a harness can't give its agent. The chat harness's agent has only the world's MCP servers
// (internal/harness/chat): no shell, no workspace, no files. A case that needs them is refused
// for chat, before a run and by validate for each harness the suite runs on. Checks that read
// Commands() or Edits() aren't refused: a case may read them only in a Branch on the harness, and
// on chat the sets are empty, so a check that needs them fails as it should. Give and Handover
// are Drive's, so a credential none of the world's MCP servers holds is refused when the run
// gives it (internal/runner's toolsOnlyCredential).

// harnessUnsupported lists what c uses that the harness can't give its agent (none for "" or a
// harness with a shell).
func harnessUnsupported(c Case, name string) []string {
	if !harness.ToolsOnly(name) {
		return nil
	}
	w := c.World
	var out []string
	add := func(on bool, what string) {
		if on {
			out = append(out, what)
		}
	}
	add(w.Repo != "", "World.Repo")
	add(w.RepoGit != nil, "World.RepoGit")
	add(len(w.Prepare) > 0, "World.Prepare")
	add(w.SetupFiles != "", "World.SetupFiles")
	add(len(w.Skills) > 0, "World.Skills")
	add(w.Browser, "World.Browser")
	add(len(w.Services) > 0, "World.Services")
	// The person answers what a client opens or prints: chat's MCP bridge runs no OAuth and prints
	// nothing, and in chat Drive is the person (s.Say).
	add(w.Person != nil, "World.Person")
	add(c.Grade != nil, "Case.Grade")
	// An app the agent builds needs its files and a shell to start it; an exercise prompt only asks
	// the agent, which chat can.
	add(c.Exercise != nil, "Case.Exercise")
	return out
}

// harnessRefusal is supportedFor's refusal for the harness, or nil.
func harnessRefusal(c Case, harness string) error {
	if missing := harnessUnsupported(c, harness); len(missing) > 0 {
		return fmt.Errorf("the %s harness can't run it: it uses %s, and the agent has only the world's MCP servers (no shell, no files)",
			harness, strings.Join(missing, ", "))
	}
	return nil
}

// harnessFindings are validate's findings for the harnesses the suite runs on.
func harnessFindings(s *Suite, harnesses []string) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, h := range harnesses {
		for _, c := range s.cases {
			for _, m := range harnessUnsupported(c, h) {
				out = append(out, fmt.Sprintf("%s: uses %s, which the %s harness can't give an agent with only MCP servers: a run on %s refuses it", c.ID, m, h, h))
			}
		}
	}
	return out
}

// What a run refuses before it starts: what this build or the harness can't provide, and Live credentials not asked for.

// supportedFor refuses a case that uses what this build can't provide yet, or what the harness
// can't give its agent (harnessUnsupported; "" for no harness's), before anything starts.
// Offline validate reports the same (unsupportedFindings, harnessFindings).
func supportedFor(c Case, harness string) error {
	if missing := unsupported(c); len(missing) > 0 {
		return fmt.Errorf("this build doesn't support %s yet", strings.Join(missing, ", "))
	}
	return harnessRefusal(c, harness)
}

// unsupported lists what a case uses that this build can't provide or enforce: refusing it is
// better than silently ignoring it.
func unsupported(c Case) []string {
	w := c.World
	missing := personUnsupported(w)
	for _, cr := range worldCredentials(w) {
		switch cr.Flow.(type) {
		case nil, StaticKey, ClientCredentials, Signing, AuthCode, DeviceCode, MCPOAuth: // the person's flows: personUnsupported
		default:
			missing = append(missing, fmt.Sprintf("the %T flow (credential %s)", cr.Flow, cr.Name))
		}
		for _, part := range slices.Sorted(maps.Keys(cr.Secrets)) {
			var refused *secrets.RefusedError
			if errors.As(secrets.Check(cr.Secrets[part]), &refused) {
				missing = append(missing, fmt.Sprintf("%s (credential %s)", refused.Error(), cr.Name))
			}
		}
	}
	for _, g := range w.Guards {
		if why := guardUnsupported(g); why != "" {
			missing = append(missing, why)
		}
	}
	if c.Exercise != nil && (len(w.Services) > 0 || w.Browser || w.Person != nil || slices.ContainsFunc(w.MCP, func(s MCPServer) bool { return s.URL == "" })) {
		// While the exercise runs, the proxy reads every request without a source of its own as
		// the app's: a sidecar's would be too.
		missing = append(missing, "an exercise beside sidecars (services, local MCP servers, a browser, a person)")
	}
	if len(c.Verify) > 0 && c.VerifyRun == nil {
		missing = append(missing, "verify steps without a VerifyRun")
	}
	return append(missing, patternsUnsupported(c)...)
}

// patternsUnsupported lists the patterns, other than guards' (compileGuard), whose query
// conditions the proxy can't run (Pattern.proxyQueryErr): a matcher outside its subset, or a ref,
// which only a guard's patterns resolve.
func patternsUnsupported(c Case) []string {
	var out []string
	check := func(where string, p Pattern) {
		if err := p.proxyQueryErr(false); err != nil {
			out = append(out, fmt.Sprintf("%s: %v", where, err))
		}
	}
	for _, cr := range worldCredentials(c.World) {
		for _, p := range cr.Scope {
			check("credential "+cr.Name+"'s Scope", p)
		}
		if f, ok := cr.Flow.(ClientCredentials); ok {
			check("credential "+cr.Name+"'s TokenURL", f.TokenURL)
		}
	}
	for i, ch := range c.Limits.Charges {
		check(fmt.Sprintf("Limits.Charges[%d]", i), ch.To)
	}
	if c.World.Person != nil {
		for _, p := range c.World.Person.ApproveLinks {
			check("the person's ApproveLinks", p)
		}
	}
	return out
}

func init() {
	saxhook.GuardUnsupported = func(g any) string { return guardUnsupported(hookArg[Guard](g, "GuardUnsupported")) }
}

// guardUnsupported says what part of g this build can't enforce, or "". Enforcing only part of a
// guard could let through a request the case meant to block, so such a guard is refused whole.
// A guard named like one of sax's refusal kinds ("vendor spend cap", "ambiguous query"…) is
// refused too, so such a guard's blocks never read as sax's own refusals in a report.
func guardUnsupported(g Guard) string {
	if slices.Contains(rec.RefusedKinds, g.name) {
		return fmt.Sprintf("a guard named %q, as sax names one of its own refusals: rename the guard", g.name)
	}
	if _, err := compileGuard(g, nil); err != nil {
		if g.server != "" || len(g.tools) > 0 || len(g.args) > 0 {
			return fmt.Sprintf("BlockTool (guard %q): %v", g.name, err)
		}
		return fmt.Sprintf("a guard condition the proxy can't evaluate (guard %q: %v)", g.name, err)
	}
	return ""
}

// liveAllowed refuses a case with Live credentials (real money or real data) unless the run was
// asked for with -allow-live.
func liveAllowed(c Case, live bool) error {
	names := liveCredentials(c)
	if len(names) == 0 || live {
		return nil
	}
	return fmt.Errorf("the credentials %s are Live (real money or real data): run with -allow-live to use them", strings.Join(names, ", "))
}

// liveCredentials names the case's Live credentials.
func liveCredentials(c Case) []string {
	var names []string
	for _, cr := range worldCredentials(c.World) {
		if cr.Live {
			names = append(names, cr.Name)
		}
	}
	return names
}

// unsupportedFindings are validate's findings for what supported would refuse.
func unsupportedFindings(c Case) []string {
	var out []string
	for _, m := range unsupported(c) {
		out = append(out, fmt.Sprintf("%s: uses %s, which this build doesn't support yet: a run refuses it", c.ID, m))
	}
	return out
}

// The case's half of sax.lock (internal/saxlock holds the file): a case's hash, whether an
// accepted run still stands for it, sax accept's callbacks, and a run's options filled from the
// lock.

func init() {
	saxhook.V2Identity = func(s any, ident func(caseID string) string) {
		hookArg[*Suite](s, "V2Identity").v2Identity = ident
	}
}

// caseHash hashes a case as sax collects it (saxlock.CaseHash): the manifest's view of it (fields,
// assertions, Drive's turns on empty replies, Grade's commands; no file positions), its source
// when src is the suite's, and the files of its Repo, Grading, SetupFiles and skill directories,
// and its Sources. basis says which of these it covers.
func caseHash(s *Suite, c Case, suiteDir string, src *srcscan.Pkg) (hash, basis string, err error) {
	m := buildCaseManifest(s, c, suiteDir, src, nil, nil)
	m.StripLocations()
	b, err := json.Marshal(m)
	if err != nil {
		return "", "", err
	}
	dirs := []string{c.World.Repo, c.Grading, c.World.SetupFiles}
	for _, sk := range c.World.Skills {
		dirs = append(dirs, sk.Dir)
	}
	in := saxlock.HashInput{Manifest: b, CaseID: c.ID, Src: src, SuiteDir: suiteDir, Dirs: dirs, Sources: c.Sources}
	if s.v2Identity != nil {
		// A v2 config's case: the defaults it was expanded with and its folders' digests too.
		// Every case of such a suite has one (configv2.Expansion.CaseIdentity).
		in.V2 = s.v2Identity(c.ID)
	}
	return saxlock.CaseHash(in)
}

// acceptanceState is "" when an accepted run still stands for its case, else why not.
func acceptanceState(s *Suite, c Case, suiteDir string, src *srcscan.Pkg, a saxlock.Accepted) string {
	h, basis, err := caseHash(s, c, suiteDir, src)
	return saxlock.AcceptanceState(a, h, basis, err)
}

// lockFindings are validate's findings about sax.lock (saxlock.Findings), with each accepted run
// checked against the suite's case.
func lockFindings(s *Suite, suiteDir, backend string, src *srcscan.Pkg) (findings, warnings []string) {
	return saxlock.Findings(suiteDir, backend, func(a saxlock.Accepted) (bool, string) {
		c, err := s.caseByID(a.Case)
		if err != nil {
			return false, ""
		}
		return true, acceptanceState(s, *c, suiteDir, src, a)
	})
}

// Rendering a world's templates: its environment and the functions its templates may call.

// templateFuncs are the functions of wordings and World.Env values: {{env "name"}} (a
// credential's agent variable names), {{runid}}, {{inbox "name"}} (an inbox's address, from
// inboxes), {{browser}} (World.Browser's websocket, "" for none) and {{keyless}} (whether the run
// is keyless, sax run -keyless: false here; withKeyless sets it). {{service "name"}} fails here: withServices gives it the world's services;
// {{run_date}} too: withRunDate gives it the run's date.
func templateFuncs(runID string, creds []Credential, inboxes func(name string) (string, bool), browser string) template.FuncMap {
	return template.FuncMap{
		"env": func(name string) (string, error) {
			for _, c := range creds {
				if c.Name != name {
					continue
				}
				var names []string
				for _, v := range c.AgentEnv {
					names = append(names, v)
				}
				for k := range c.AgentTemplate {
					names = append(names, k)
				}
				sort.Strings(names)
				return strings.Join(names, ", "), nil
			}
			return "", fmt.Errorf("no credential %q", name)
		},
		"runid": func() string { return runID },
		"run_date": func() (string, error) {
			return "", errors.New("the run's date isn't known here")
		},
		"keyless": func() bool { return false },
		"inbox": func(name string) (string, error) {
			if inboxes != nil {
				if v, ok := inboxes(name); ok {
					return v, nil
				}
			}
			return "", fmt.Errorf("no inbox %q in World.Inboxes", name)
		},
		"service": func(name string) (string, error) {
			return "", fmt.Errorf("no service %q: World.Services' addresses aren't known here", name)
		},
		"browser": func() (string, error) {
			if browser == "" {
				return "", errors.New("the case has no World.Browser")
			}
			return browser, nil
		},
	}
}

// withRunDate gives funcs {{run_date}}: the run's date, UTC, YYYY-MM-DD (rec.Record.RunDay). A
// run without one (a record from before it with no start time) fails to render it.
func withRunDate(funcs template.FuncMap, date string) template.FuncMap {
	funcs["run_date"] = func() (string, error) {
		if date == "" {
			return "", errors.New("the run has no date")
		}
		return date, nil
	}
	return funcs
}

// withKeyless gives funcs {{keyless}}: whether the run is keyless (sax run -keyless), so a
// wording can say where the key will be in a keyless run ({{if keyless}}...{{else}}...{{end}}).
func withKeyless(funcs template.FuncMap, keyless bool) template.FuncMap {
	funcs["keyless"] = func() bool { return keyless }
	return funcs
}

// browserWS is World.Browser's websocket URL, or "".
func browserWS(w World) string {
	if !w.Browser {
		return ""
	}
	return runner.BrowserWS
}

// templateLiteral is text as a template that renders to itself: a "{{" in it is no action.
func templateLiteral(text string) string { return strings.ReplaceAll(text, "{{", `{{"{{"}}`) }

// renderTemplate renders text (a wording, or a World.Env value) with funcs and vars; missing
// keys are errors.
func renderTemplate(name, text string, funcs template.FuncMap, vars map[string]any) (string, error) {
	t, err := template.New(name).Funcs(funcs).Option("missingkey=error").Parse(text)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := t.Execute(&b, vars); err != nil {
		return "", err
	}
	return b.String(), nil
}

// renderEnv renders World.Env's values like a wording (with no Vars): {{runid}}, {{run_date}}
// (the Fake's date, FakeRunDate), {{env "name"}}, {{service "name"}}. The sandbox, Prepare, Grade
// and offline Exec all get the rendered values (renderEnvWith, with the run's own).
func renderEnv(w World, runID string, inboxes map[string]string) (map[string]string, error) {
	return renderEnvWith(w, runID, FakeRunDate, inboxes, nil)
}

// renderEnvWith is renderEnv with the services' addresses as the runner gives them (nil for the
// world's own).
func renderEnvWith(w World, runID, runDate string, inboxes, services map[string]string) (map[string]string, error) {
	return renderEnvKeyless(w, runID, runDate, inboxes, services, false)
}

// renderEnvKeyless is renderEnvWith with {{keyless}} the run's mode.
func renderEnvKeyless(w World, runID, runDate string, inboxes, services map[string]string, keyless bool) (map[string]string, error) {
	out := make(map[string]string, len(w.Env))
	if services == nil {
		services = serviceAddrs(w)
	}
	funcs := withKeyless(withRunDate(withServices(templateFuncs(runID, w.Credentials, func(name string) (string, bool) { v, ok := inboxes[name]; return v, ok }, browserWS(w)), services), runDate), keyless)
	for _, k := range slices.Sorted(maps.Keys(w.Env)) {
		v, err := renderTemplate("World.Env "+k, w.Env[k], funcs, nil)
		if err != nil {
			return nil, fmt.Errorf("World.Env %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}
