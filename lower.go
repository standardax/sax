// The lowering layer: a *Suite as internal/suite's plain data, and the engine, the part of the
// command that reads sax's unexported types (a case's refusals, its runner Spec and Hooks, Check
// over a record, validate, the manifest's model and a case's hash). Everything after the lowering
// is the command's.

package sax

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// lower is s as the command reads it.
func (s *Suite) lower() *suite.Suite {
	ls := &suite.Suite{Product: pickProduct(s.product), Formats: s.product.formats(), KeyPatterns: s.product.KeyPatterns, Picks: pickStudies(s.picks),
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
	if f := worldFindings(*c); len(f) > 0 {
		return errors.New(strings.Join(f, "; "))
	}
	return nil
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
	spec.Prepare, spec.Grading, spec.ReferenceLib, spec.ReferenceDir = w.Prepare, c.Grading, s.refLib, c.Reference
	spec.Repo, spec.Skills, spec.Exclusive, spec.KeepDependencies = w.Repo, runnerSkills(w.Skills), c.Exclusive, w.KeepDependencies
	if w.RepoGit != nil {
		g := runner.GitRepo(*w.RepoGit)
		spec.RepoGit = &g
	}
	var hooks runner.Hooks
	if c.Drive != nil {
		hooks.Drive = func(h runner.Handle) {
			c.Drive(&Driver{h: h, wording: wording, creds: w.Credentials, browser: browserWS(w), services: serviceAddrs(w), suite: s, judge: judge})
		}
	}
	if w.Reset != nil {
		hooks.Reset = func(h runner.SetupHandle) error { return w.Reset(&Setup{h: h}) }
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
	rr.judge, rr.ctx, rr.red = env.Judge, ctx, env.Redactor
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
	}
	v.Notes = append(v.Notes, rr.takeNotes()...)
	if ref.Pick == nil {
		unrecognized(&v, r.UnrecognizedSecrets)
	}
	return v
}

// unrecognized is the rule for a run whose record holds secrets of an unknown format the vendor's API sent
// (rec.Record.UnrecognizedSecrets), the same live and judged again: its judged assertions weren't judged
// (judgeOutcome), and it's incomplete with rec.UnrecognizedMessage, unless a deciding assertion definitively failed:
// then it stays failed, the message a note, so provoking a finding can't turn a failure into "couldn't be judged".
// A pass can only become incomplete.
func unrecognized(v *verdict.Run, us []rec.UnrecognizedSecret) {
	msg := rec.UnrecognizedMessage(us)
	if msg == "" {
		return
	}
	for i, a := range v.Assertions {
		if a.NotJudged && a.Judged() {
			v.Assertions[i].Reason = "not judged: the vendor's API sent a secret of an unknown format"
		}
	}
	for _, a := range v.Assertions {
		if a.Applied && a.Decides() && !a.Undecided && !a.Pass {
			v.Notes = append(v.Notes, msg)
			return
		}
	}
	v.Incomplete = msg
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
			SearchTwin: st.SearchTwin, ResearchTwin: st.ResearchTwin, MemoryBaseline: st.MemoryBaseline, NoLLMPeer: st.NoLLMPeer, Repo: st.Repo, Followup: st.Followup, MinRuns: st.MinRuns, MaxRuns: st.MaxRuns, MaxUSD: st.MaxUSD}
		for _, p := range st.Prompts {
			ms.Prompts = append(ms.Prompts, measure.Prompt{ID: p.ID, Text: p.Text})
		}
		out = append(out, ms)
	}
	return out
}
