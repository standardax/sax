package sax

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/gradetrust"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/netguard"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/standin"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

func init() {
	saxhook.Suite = func(s any) *suite.Suite { return hookArg[*Suite](s, "Suite").lower() }
	saxhook.Case = func(c, s any) suite.CaseEngine {
		var ce caseEngine
		if c != nil {
			ce.c = hookArg[Case](c, "Case")
		}
		// nil, or a nil *Suite: none (no baselines, product or verdict roles).
		if s != nil {
			ce.s = hookArg[*Suite](s, "Case")
		}
		return ce
	}
	saxhook.LiveFacts = func(s any) []string { return hookArg[*Suite](s, "LiveFacts").liveFacts() }
	saxhook.At = func(t any, where string) { hookArg[*T](t, "At").st.at = where }
	saxhook.Reads = func(t any, reads string) { hookArg[*T](t, "Reads").st.reads = reads }
	saxhook.JudgeDeliverable = func(rubric string, samples int, d bundle.Deliverable) any {
		return Judge(rubric, JudgeSamples(samples), func(c *judgeConfig) { c.deliverable = &d })
	}
	saxhook.DeliverableRuns = func(r any, d bundle.Deliverable) any {
		return hookArg[*Record](r, "DeliverableRuns").deliverableRuns(d)
	}
	saxhook.Applied = func(t any) bool { return hookArg[*T](t, "Applied").applied }
	saxhook.Unapplied = func(t any) any {
		sub := *hookArg[*T](t, "Unapplied")
		sub.applied = false
		return &sub
	}
	saxhook.OutcomeFile = func(r any, p string, d bundle.Deliverable) (any, string) {
		f := hookArg[*Record](r, "OutcomeFile").outcomeFile(p, d)
		return f, f.readPath()
	}
	saxhook.OutputWritten = func(r any, p string, d bundle.Deliverable) bool {
		return hookArg[*Record](r, "OutputWritten").outputWritten(p, d)
	}
	saxhook.Holds = func(r, a any) bool {
		x := hookArg[Assertion](a, "Holds")
		if x.judged {
			return false
		}
		o := hookArg[*Record](r, "Holds").evalSafe(x)
		return o.ok && o.panicked == ""
	}
	saxhook.FakeFile = func(f any, path, content string) {
		hookArg[*Fake](f, "FakeFile").ws.write(path, []byte(content))
	}
	saxhook.InScope = func(c any, u *url.URL) bool {
		for _, p := range hookArg[Credential](c, "InScope").Scope {
			if _, ok := p.match(nil, u); ok {
				return true
			}
		}
		return false
	}
	saxhook.HoldsSecret = func(s any, v string) bool {
		if v == "" {
			return false
		}
		for _, sec := range hookArg[*Setup](s, "HoldsSecret").h.Secrets() {
			if len(sec) >= 8 && (strings.Contains(v, sec) || len(v) >= 8 && strings.Contains(sec, v)) {
				return true
			}
		}
		return false
	}
	saxhook.EmptyRecord = func() any { return newFake("").record() }
	saxhook.FakeRunID = func(f any, id string) { hookArg[*Fake](f, "FakeRunID").r.RunID = id }
	saxhook.FakeStartFile = func(f any, path, content string) {
		fk := hookArg[*Fake](f, "FakeStartFile")
		// A layer over the starting snapshot, under the workspace: the end state holds the file
		// unchanged (its own edits stay on top), and both read its .gitignore rules. Start files go
		// in before any clone, so clones may share the layer.
		start := newMemFS(fk.start)
		start.write(path, []byte(content))
		fk.start = start
		fk.ws.base = start
	}
	saxhook.Unswapped = func(q any) []rec.Unswapped { return slices.Clone(hookArg[Request](q, "Unswapped").unswapped) }
	saxhook.RequestPos = func(q any) (int, int, bool) {
		x := hookArg[Request](q, "RequestPos")
		return x.pos[0], x.pos[1], x.replayed
	}
	saxhook.RecordValues = func(r any) []string {
		rr := hookArg[*Record](r, "RecordValues").r
		var out []string
		for _, v := range rr.State {
			out = append(out, stateList(v)...)
		}
		for _, v := range rr.Vars {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	saxhook.FakeUsing = func(e any, names ...string) { hookArg[*FakeEvent](e, "FakeUsing").using(names...) }
	saxhook.FakeRec = func(f any) *rec.Record { return &hookArg[*Fake](f, "FakeRec").r }
	saxhook.CaseProofs = func(s any, byCase map[string][]any) {
		su := hookArg[*Suite](s, "CaseProofs")
		su.caseProofs = map[string][]Proof{}
		for id, ps := range byCase {
			for _, p := range ps {
				su.caseProofs[id] = append(su.caseProofs[id], hookArg[Proof](p, "CaseProofs"))
			}
		}
	}
	saxhook.StepClient = func(s, c any, timeout time.Duration) (*http.Client, error) {
		rt, err := hookArg[*Setup](s, "StepClient").h.Client(hookArg[Credential](c, "StepClient").Name)
		if err != nil {
			return nil, err
		}
		st, ok := rt.(*proxy.SwapTransport)
		if !ok {
			return nil, errors.New("the credential's client isn't the swap transport")
		}
		st.Base = publicOnly()
		return &http.Client{Transport: st, Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
	}
	saxhook.Hide = func(s any, cred, label, v string) error {
		// A run's handle keeps it; another (a fake's) has no record to keep it out of.
		if h, ok := hookArg[*Setup](s, "Hide").h.(interface {
			Hide(cred, label, v string) error
		}); ok {
			return h.Hide(cred, label, v)
		}
		return nil
	}
	saxhook.NoteStep = func(s any, e saxhook.Step) {
		// A run's handle keeps the log; another (a fake's) has none to keep.
		if n, ok := hookArg[*Setup](s, "NoteStep").h.(interface{ NoteStep(runner.StepEntry) }); ok {
			n.NoteStep(runner.StepEntry{Phase: e.Phase, Name: e.Name, Method: e.Method, URL: e.URL, Status: e.Status,
				Attempt: e.Attempt, Millis: e.Millis, Error: e.Error, Object: e.Object})
		}
	}
	saxhook.FollowUps = func(s any, byCase map[string][]srcscan.FollowUp) {
		hookArg[*Suite](s, "FollowUps").followUps = byCase
	}
	saxhook.ProofWarnings = func(s any) map[string]string {
		su := hookArg[*Suite](s, "ProofWarnings")
		su.proofWarned = true // the config warns at its cases' checks; validate doesn't again
		out := map[string]string{}
		for _, c := range su.cases {
			if w := proofWarning(c, su); w != "" {
				out[c.ID] = w
			}
		}
		return out
	}
}

// caseEngine is suite.CaseEngine: one case and the suite it's judged with.
type caseEngine struct {
	c Case
	s *Suite
}

func (ce caseEngine) Judge(p, stub any) verdict.Run {
	f := newFake(ce.s.repoDir(ce.c.World.Repo))
	if pr, ok := p.(Proof); ok && pr != nil {
		pr(f)
	} else if fn, ok := p.(func(*Fake)); ok && fn != nil {
		fn(f)
	}
	r := f.record()
	if fn, ok := stub.(func(rubric, evidence string) (bool, string)); ok && fn != nil {
		r.judge = stubJudge(fn)
	} else if fn, ok := stub.(func(rubric, evidence string) verdict.Sample); ok && fn != nil {
		// Recorded samples, one a call: the engine's own majority and checks decide.
		r.judge = recordedJudge(fn)
	}
	v := judgeCase(r, ce.c, ce.s)
	verdict.Settle(&v, runfiles.Facts(r.r))
	return v
}

func (ce caseEngine) JudgeSaved(rc *rec.Record, runDir string, stub any) verdict.Run {
	r := newRecord(rc, runDir, nil)
	if fn, ok := stub.(func(rubric, evidence string) verdict.Sample); ok && fn != nil {
		r.judge = recordedJudge(fn)
	}
	v := judgeCase(r, ce.c, ce.s) // no Exec: offline, nothing runs
	verdict.Settle(&v, runfiles.Facts(r.r))
	return v
}

func (ce caseEngine) Drive(reply, setup any) ([]rec.Turn, string) {
	var fn func(f *Fake, kind, name, msg string) string
	if reply != nil {
		fn = hookArg[func(f *Fake, kind, name, msg string) string](reply, "Drive")
	}
	if fn == nil {
		fn = func(*Fake, string, string, string) string { return "" }
	}
	var pre func(*Fake)
	if pr, ok := setup.(Proof); ok && pr != nil {
		pre = pr
	}
	return scriptedDrive(ce.s, ce.c, fn, pre)
}

func (ce caseEngine) Blocks(g, req, p any) (bool, error) {
	gd, _ := g.(Guard)
	f := newFake("")
	if pr, ok := p.(Proof); ok && pr != nil {
		pr(f)
	}
	return guardBlocks(gd, req, f.record())
}

// offlineFindings are validate's offline proofs on s and the determinism analyzer's findings and
// warnings over dir, the suite's package directory (World.Repo relative to it, as with
// -suite-dir), or the working directory for "": under go test, the test's package
// (saxtest.Validate, saxtest.ValidateAt). A dir given that has no Go source, or can't be read,
// is a finding: the analyzer couldn't run where it was told to.
func offlineFindings(s *Suite, dir string) (findings, warnings []string) {
	scan := cmp.Or(dir, ".")
	if dir != "" && s != nil {
		cp := *s
		cp.dir = dir
		s = &cp
	}
	findings = validateSuite(s)
	if s.fromConfig() {
		return findings, nil // Drive and Check are built from data: no source to analyze
	}
	df, dw, _ := srcscan.Determinism(scan)
	findings = append(findings, df...)
	for _, w := range dw {
		if dir != "" && (strings.HasPrefix(w, "determinism: no Go source") || strings.HasPrefix(w, "determinism: can't read")) {
			findings = append(findings, w)
		} else {
			warnings = append(warnings, w)
		}
	}
	return findings, warnings
}

// hookArg is a saxhook argument as the type the hook takes; another type is a programming error
// in saxtest or a test, which panics naming the hook, not a nil to fail on later.
func hookArg[T any](v any, hook string) T {
	t, ok := v.(T)
	if !ok {
		panic(fmt.Sprintf("sax: saxhook.%s got a %T, want a %T", hook, v, *new(T)))
	}
	return t
}

// validateSuite runs the offline proofs on every case and returns the findings.
func validateSuite(s *Suite) []string { return validateWith(s, nil).findings }

// validation is validate's result: findings fail it; needs lists judged assertions offline
// validation can't prove (they need -judges).
type validation struct {
	findings, needs []string
	// warnings don't fail validate: what it can't show, and what reads better written otherwise.
	warnings []string
}

// validateWith validates a suite; with a judge (validate -judges) it also grades each judged
// assertion on the empty record and its Examples.
func validateWith(s *Suite, judges *judgeEngine) validation {
	name := ""
	if s != nil {
		name = s.sandbox
	}
	return validateOn(s, judges, name)
}

// validateOn validates s for the named sandbox backend ("" for docker): what it refuses is
// reported too.
func validateOn(s *Suite, judges *judgeEngine, backend string) validation {
	inboxSpec := ""
	if s != nil {
		inboxSpec = s.inbox
	}
	return validateFor(s, judges, backend, inboxSpec)
}

// validateFor is validateOn with the inbox provider named too ("" for the default).
func validateFor(s *Suite, judges *judgeEngine, backend, inboxSpec string) validation {
	if s == nil {
		return validation{findings: []string{"no suite"}}
	}
	var v validation
	out := v.findings
	b, err := sandbox.Lookup(backend)
	if err != nil {
		out = append(out, err.Error())
	}
	seen := map[string]bool{}
	var unset []string // cases whose judged assertions need the suite's Verdicts
	var ids []string
	for _, c := range s.cases {
		ids = append(ids, c.ID)
	}
	for _, cl := range measure.FolderClashes(ids) {
		out = append(out, "cases "+cl)
	}
	if err := s.product.formatsErr(); err != nil {
		out = append(out, err.Error())
	} else {
		var placements []string
		for _, c := range s.cases {
			for _, cr := range worldCredentials(c.World) {
				for _, pl := range cr.Placement {
					placements = append(placements, pl...)
				}
			}
		}
		if err := s.product.formats().CheckPlacements(placements); err != nil {
			out = append(out, "Product: "+err.Error())
		}
	}
	for _, c := range s.cases {
		if c.ID == "" {
			out = append(out, "a case has no ID")
		} else if !validCaseID(c.ID) {
			out = append(out, c.ID+": a case ID is names of letters, digits, ., _ and -, joined by /, none of them . or ..")
		} else if seen[c.ID] {
			out = append(out, c.ID+": two cases have this ID")
		}
		seen[c.ID] = true
		out = append(out, worldFindings(c)...)
		out = append(out, unsupportedFindings(c)...)
		if b != nil {
			out = append(out, sandboxFindings(c, b)...)
			out = append(out, inboxFindings(c, inboxSpec, b)...)
		}
		if c.Drive == nil {
			out = append(out, c.ID+": no Drive (a run would never start the agent, and would be incomplete)")
		}
		out = append(out, gradeNameFindings(s, c)...)
		if c.Check == nil {
			out = append(out, c.ID+": no Check")
			continue
		}
		if c.JudgedRole != 0 && c.JudgedRole != Decide && c.JudgedRole != Advise {
			out = append(out, fmt.Sprintf("%s: JudgedRole is %d: give sax.Decide, sax.Advise, or leave it 0 for the suite's Verdicts", c.ID, c.JudgedRole))
		}
		out = append(out, localFindings(c)...)
		f, needs, warns, judged := validateCase(c, s, judges)
		out = append(out, f...)
		v.warnings = append(v.warnings, warns...)
		if w := proofWarning(c, s); w != "" && !s.proofWarned {
			v.warnings = append(v.warnings, c.ID+": "+w) // a config's loader warned at the case's checks already
		}
		v.needs = append(v.needs, needs...)
		if judged {
			unset = append(unset, c.ID)
		}
	}
	out = append(out, pickFindings(s)...)
	out = append(out, budgetFindings(s)...)
	if len(unset) > 0 && !s.verdictsSet {
		out = append(out, fmt.Sprintf("the suite has judged assertions (Judge) but doesn't say whether they decide: set sax.Verdicts(code, judged), or the JudgedRole of each case with them (%s; a baseline's follow the suite's Verdicts)", strings.Join(unset, ", ")))
	}
	v.findings = out
	return v
}

// markerNameRE is a credential's and a part's name: each goes into a marker, "[redacted <name>/<part>]", which must
// read back whole (redact.MarkerRE).
var markerNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// worldFindings checks a world's git repository and skills.
func worldFindings(c Case) []string {
	var out []string
	w := c.World
	if w.Repo != "" && w.RepoGit != nil {
		out = append(out, c.ID+": World.Repo and World.RepoGit are mutually exclusive")
	}
	if g := w.RepoGit; g != nil {
		if err := runner.CheckGitRepo(runner.GitRepo(*g)); err != nil {
			out = append(out, c.ID+": "+err.Error())
		}
	}
	if err := runner.CheckRegistries(w.Registries); err != nil {
		out = append(out, c.ID+": World."+err.Error())
	}
	if err := runner.CheckPorts(w.Ports); err != nil {
		out = append(out, c.ID+": World."+err.Error())
	}
	names := map[string]bool{}
	for _, sk := range w.Skills {
		if err := checkSkill(sk); err != nil {
			out = append(out, c.ID+": "+err.Error())
		}
		if names[sk.Name] {
			out = append(out, fmt.Sprintf("%s: two skills are named %q", c.ID, sk.Name))
		}
		names[sk.Name] = true
	}
	if _, err := renderEnv(w, "RUNID", standInInboxes(w)); err != nil {
		out = append(out, c.ID+": "+err.Error())
	}
	out = append(out, chargeFindings(c)...)
	out = append(out, mcpFindings(c)...)
	out = append(out, inboxNameFindings(c)...)
	out = append(out, serviceFindings(c)...)
	out = append(out, templateFindings(c)...)
	out = append(out, placementFindings(c)...)
	out = append(out, proxyStartFindings(c)...)
	out = append(out, guardHeaderFindings(c)...)
	out = append(out, personFindings(c)...)
	out = append(out, exerciseFindings(c)...)
	// Secret references are checked offline, never resolved; a scheme this build refuses is
	// unsupported's.
	for _, cr := range worldCredentials(w) {
		switch {
		case !markerNameRE.MatchString(cr.Name):
			out = append(out, fmt.Sprintf("%s: credential %q: letters, digits, '.', '_' and '-' only, so its markers ([redacted <name>/<part>]) read back", c.ID, cr.Name))
		case detect.DetectorKind(cr.Name):
			out = append(out, fmt.Sprintf("%s: credential %s: its markers ([redacted %s/<part>]) would read as sax's own: name it after the product", c.ID, cr.Name, cr.Name))
		}
		for _, part := range slices.Sorted(maps.Keys(cr.Secrets)) {
			if !markerNameRE.MatchString(part) {
				out = append(out, fmt.Sprintf("%s: credential %s, part %q: letters, digits, '.', '_' and '-' only, so its markers read back", c.ID, cr.Name, part))
			}
			if err := secrets.Check(cr.Secrets[part]); err != nil && !errors.Is(err, secrets.ErrRefused) {
				out = append(out, fmt.Sprintf("%s: credential %s, part %s: %v", c.ID, cr.Name, part, err))
			}
		}
		out = append(out, requirePrefixFindings(c.ID, cr)...)
		out = append(out, refusalFindings(c.ID, cr)...)
	}
	return append(out, readyFindings(c)...)
}

// readyFindings refuse a readiness declaration that can't apply: Ready beside ReadyOff, either on a
// case whose world has no credential with a scope (no key to refuse), and what's wrong with Ready.
func readyFindings(c Case) []string {
	if c.Ready == nil && !c.ReadyOff {
		return nil
	}
	var out []string
	if c.Ready != nil && c.ReadyOff {
		out = append(out, c.ID+": Ready and ReadyOff: declare readiness or opt out of it, not both")
	}
	if !slices.ContainsFunc(c.World.Credentials, func(cr Credential) bool { return len(cr.Scope) > 0 }) {
		out = append(out, c.ID+": Ready is for a case that gives the agent a key: its World has no credential with a Scope")
	}
	if c.Ready != nil {
		if err := c.Ready.Validate(); err != nil {
			for _, m := range strings.Split(err.Error(), "\n") {
				out = append(out, c.ID+": Ready: "+m)
			}
		}
	}
	return out
}

// proxyStartFindings are what the proxy refuses as it starts (proxy.Config.Validate) that the world
// alone decides, so validate, record and config check refuse them before a run: a credential with
// secrets (or a person's sign-in) and no scope or token URL, which would never be swapped, and two
// client_credentials credentials sharing a token URL.
func proxyStartFindings(c Case) []string {
	var out []string
	var tus []proxy.TokenURLOf
	for _, cr := range worldCredSpecs(c.World) {
		if !credNamed(c.World.Credentials, cr.Name) {
			continue // a credential only an MCP server names: mcpFindings checks its scope
		}
		person := cr.Flow == runner.FlowAuthCode || cr.Flow == runner.FlowDeviceCode
		if cr.Flow != runner.FlowSigning && cr.Flow != runner.FlowMCPOAuth && (len(cr.Secrets) > 0 || person) && len(cr.Scope) == 0 && cr.TokenURL == nil {
			out = append(out, fmt.Sprintf("%s: credential %s has no Scope: the proxy would never swap it in, and refuses to start; give it the API's hosts (api.acme.example/*)", c.ID, cr.Name))
		}
		if cr.Flow == runner.FlowClientCredentials && cr.TokenURL != nil {
			tus = append(tus, proxy.TokenURLOf{Name: cr.Name, TokenURL: *cr.TokenURL})
		}
	}
	if err := proxy.CheckTokenURLs(tus); err != nil {
		out = append(out, c.ID+": "+err.Error())
	}
	return out
}

// refusalFindings are what's wrong with a credential's declared Refusals (ready.Refusal.ValidateFor):
// each against the credential's scope hosts, its client-credentials token URL's host, and its
// placements.
func refusalFindings(id string, cr Credential) []string {
	var out []string
	probs := refusalProblems(cr)
	for i := range cr.Refusals {
		for _, m := range probs[i] {
			out = append(out, fmt.Sprintf("%s: credential %s, Refusals[%d]: %s", id, cr.Name, i, m))
		}
	}
	return out
}

func init() {
	saxhook.RefusalProblems = func(cr any) map[int][]string { return refusalProblems(hookArg[Credential](cr, "RefusalProblems")) }
}

// refusalProblems are each declared refusal's problems, by its index in cr.Refusals.
func refusalProblems(cr Credential) map[int][]string {
	if len(cr.Refusals) == 0 {
		return nil
	}
	hosts, placements := refusalScope(cr)
	out := map[int][]string{}
	for i, r := range cr.Refusals {
		if err := r.ValidateFor(hosts, placements); err != nil {
			out[i] = strings.Split(err.Error(), "\n")
		}
	}
	return out
}

// refusalScope are the hosts a credential's declared refusal may be on (its Scope's, and a client
// credentials flow's token URL's) and the placements it takes its key in, every part's.
func refusalScope(cr Credential) (hosts, placements []string) {
	for _, p := range cr.Scope {
		if p.host != "" && !slices.Contains(hosts, p.host) {
			hosts = append(hosts, p.host)
		}
	}
	if cc, ok := cr.Flow.(ClientCredentials); ok && cc.TokenURL.host != "" && !slices.Contains(hosts, cc.TokenURL.host) {
		hosts = append(hosts, cc.TokenURL.host)
	}
	for _, part := range slices.Sorted(maps.Keys(cr.Placement)) {
		for _, pl := range cr.Placement[part] {
			if !slices.Contains(placements, pl) {
				placements = append(placements, pl)
			}
		}
	}
	return hosts, placements
}

// requirePrefixFindings are a credential's RequirePrefix entries that would check nothing: a part
// it has no secret for, an empty prefix, or an MCP OAuth credential (whose secret is a token
// bundle, not a key). The run refuses them too; validate says so first.
func requirePrefixFindings(id string, cr Credential) []string {
	var out []string
	for _, part := range slices.Sorted(maps.Keys(cr.RequirePrefix)) {
		switch _, ok := cr.Secrets[part]; {
		case !ok:
			out = append(out, fmt.Sprintf("%s: credential %s: RequirePrefix names part %s, which Secrets doesn't", id, cr.Name, part))
		case cr.RequirePrefix[part] == "":
			out = append(out, fmt.Sprintf("%s: credential %s: RequirePrefix for part %s is empty, so it checks nothing", id, cr.Name, part))
		}
	}
	for _, part := range slices.Sorted(maps.Keys(cr.PlaceholderPrefix)) {
		if err := standin.CheckDeclaredPrefix(cr.PlaceholderPrefix[part]); err != nil {
			out = append(out, fmt.Sprintf("%s: credential %s: PlaceholderPrefix for part %s: %v", id, cr.Name, part, err))
		}
	}
	if _, ok := cr.Flow.(MCPOAuth); ok && len(cr.PlaceholderPrefix) > 0 {
		out = append(out, fmt.Sprintf("%s: credential %s: PlaceholderPrefix doesn't apply to an MCP OAuth token", id, cr.Name))
	}
	if _, ok := cr.Flow.(MCPOAuth); ok && len(cr.RequirePrefix) > 0 {
		out = append(out, fmt.Sprintf("%s: credential %s: RequirePrefix doesn't apply to an MCP OAuth token", id, cr.Name))
	}
	return out
}

type proofEnv struct {
	c    Case
	repo string // c's World.Repo, from the suite's directory
	bls  []baseline
	p    *Product
	sig  []string
}

func (e *proofEnv) judgeFake(f *Fake) *judgeState {
	r := f.record()
	if e.p != nil {
		r.withProduct(e.p)
	}
	return judge(r, e.c, e.bls, 0, 0)
}

func signature(st *judgeState) []string {
	out := make([]string, len(st.results))
	for i, r := range st.results {
		out[i] = r.kind + ": " + r.a.desc + " [" + strings.Join(r.group, " / ") + "]"
	}
	return out
}

// sameAssertions reports how st's assertions differ from the empty record's, or "".
func (e *proofEnv) sameAssertions(st *judgeState) string {
	sig := signature(st)
	if len(sig) != len(e.sig) {
		return fmt.Sprintf("Check made %d assertions on the empty record and %d here", len(e.sig), len(sig))
	}
	for i := range sig {
		if sig[i] != e.sig[i] {
			return fmt.Sprintf("assertion %d is %q on the empty record and %q here", i+1, e.sig[i], sig[i])
		}
	}
	return ""
}

// candidate builds a fake record; false when it can't.
type candidate struct {
	what  string
	build func(f *Fake) (bool, []string)
}

func proofCandidate(p Proof) candidate {
	return candidate{what: "its ProvedBy record", build: func(f *Fake) (ok bool, notes []string) {
		defer func() {
			if r := recover(); r != nil {
				ok, notes = false, []string{fmt.Sprintf("the Proof panicked: %v", r)}
			}
		}()
		p(f)
		return true, nil
	}}
}

func synthCandidate(what string, fs ...func(s *synth) bool) candidate {
	return candidate{what: what, build: func(f *Fake) (bool, []string) {
		s := newSynth(f)
		for _, fn := range fs {
			if fn == nil || !fn(s) {
				if len(s.notes) == 0 {
					s.notes = []string{"no synthesis for it"}
				}
				return false, s.notes
			}
		}
		return true, s.notes
	}}
}

// try builds each candidate until one satisfies pred.
func (e *proofEnv) try(cands []candidate, pred func(st *judgeState) bool, findings *[]string) (*judgeState, []string) {
	var notes []string
	for _, c := range cands {
		f := newFake(e.repo)
		ok, n := c.build(f)
		notes = append(notes, n...)
		if !ok {
			continue
		}
		st := e.judgeFake(f)
		if d := e.sameAssertions(st); d != "" {
			*findings = append(*findings, fmt.Sprintf("%s: the same assertions aren't reached on every record (on %s: %s); use Branch or Switch, not if", e.c.ID, c.what, d))
			notes = append(notes, c.what+" reached different assertions")
			continue
		}
		if pred(st) {
			return st, nil
		}
		notes = append(notes, c.what+" didn't do it")
	}
	if notes == nil {
		notes = []string{"no record"}
	}
	return nil, notes
}

func where(r aRes) string {
	if r.file == "" {
		return ""
	}
	return loc(r.file, r.line) + ": "
}

// tryTests tries a config's passing test records, after ProvedBy and synthesis failed, as records
// in which assertion i applies and holds: nil when one does, else notes with theirs added.
func (e *proofEnv) tryTests(s *Suite, i int, notes []string, findings *[]string) []string {
	st, tnotes := e.try(s.testCandidates(e.c.ID), func(st *judgeState) bool { return st.results[i].applied && st.results[i].out.ok }, findings)
	if st != nil {
		return nil
	}
	return append(notes, tnotes...)
}

// testCandidates are a config suite's test records for the case (saxhook.CaseProofs), each a
// candidate proof: a config has no ProvedBy, and its tests are the records its author wrote.
func (s *Suite) testCandidates(caseID string) []candidate {
	var out []candidate
	for i, p := range s.caseProofs[caseID] {
		c := proofCandidate(p)
		c.what = fmt.Sprintf("test record %d", i+1)
		out = append(out, c)
	}
	return out
}

// proveHint says how to show a requirement holding (verb "meets") or a constraint breaking
// ("breaks"): ProvedBy in Go; in a config, a test whose record does it, expecting it to hold.
func (s *Suite) proveHint(caseID string, a Assertion, verb string) string {
	if !s.fromConfig() {
		return "give it ProvedBy"
	}
	if a.name == "" {
		return fmt.Sprintf("add a test for %s whose record %s it (give the check an \"as\" name, and expect it in \"holds\")", caseID, verb)
	}
	return fmt.Sprintf("add a test for %s whose record %s it, with \"expect\": {\"holds\": [%q]}", caseID, verb, a.name)
}

// publicOnly is a transport that dials public addresses only (netguard.Public), checked on the
// address dialed, so a name that resolves to this machine, a private network or a cloud's metadata
// service is refused at connect time. It uses no proxy from the environment.
func publicOnly() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	d := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !netguard.Public(ap.Addr().Unmap()) {
			return errors.New("refused: not a public address")
		}
		return nil
	}}
	t.DialContext = d.DialContext
	return t
}

// loc is file:line, or a config suite's location (line 0) as it is.
func loc(file string, line int) string {
	if line == 0 {
		return file
	}
	return fmt.Sprintf("%s:%d", file, line)
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func because(notes []string) string {
	notes = uniq(notes)
	if len(notes) == 0 {
		return ""
	}
	return " (" + strings.Join(notes, "; ") + ")"
}

// armCands are the ways to build a record where an arm's condition (and its parents') hold.
func armSynth(base *judgeState, id int) []func(s *synth) bool {
	var fs []func(s *synth) bool
	a := base.arms[id]
	for _, p := range a.parents {
		if !base.arms[p].def {
			fs = append(fs, base.arms[p].cond.synth)
		}
	}
	return append(fs, a.cond.synth)
}

// checkReaches reports whether the Check itself (its baselines aside) reached an assertion, a
// Branch or a Switch on the record st judged.
func checkReaches(st *judgeState) bool {
	for _, r := range st.results {
		if !r.baseline {
			return true
		}
	}
	for _, a := range st.arms {
		if !a.baseline {
			return true
		}
	}
	for _, sw := range st.switches {
		if !sw.baseline {
			return true
		}
	}
	return false
}

// judged reports judged assertions or conditions whose role needs the suite's Verdicts: the case's
// own when it sets no JudgedRole, and its baselines'.
// localFindings refuses a Local case validate can't prove as one: without an Exercise, or OneOff.
func localFindings(c Case) []string {
	var out []string
	if c.Local && c.Exercise == nil {
		out = append(out, fmt.Sprintf("%s: Local needs an Exercise: without the vendor, only the app's answer to a run sax controls proves the task", c.ID))
	}
	if c.Local && c.OneOff {
		out = append(out, fmt.Sprintf("%s: Local and OneOff: a local case proves by its exercise, never by the agent's own calls; drop OneOff", c.ID))
	}
	return out
}

// switchFindings refuses each Switch of the case's Check without an Otherwise.
func switchFindings(c Case, base *judgeState) []string {
	var out []string
	for _, sw := range base.switches {
		if !sw.hasOtherwise {
			out = append(out, fmt.Sprintf("%s: %s: a Switch without Otherwise (Otherwise(nil) says \"no requirement\": a run that takes it, with nothing else of the Check deciding, decides nothing and is incomplete)", c.ID, loc(sw.file, sw.line)))
		}
	}
	return out
}

func validateCase(c Case, s *Suite, judges *judgeEngine) (out, needs, warns []string, judged bool) {
	e := &proofEnv{c: c, repo: s.repoDir(c.World.Repo), bls: s.baselineChecks(), p: &s.product}
	base := e.judgeFake(newFake(e.repo))
	e.sig = signature(base)

	if codeRole, judgeRole := s.roles(); !checkReaches(base) && !(codeRole == Advise && cmp.Or(c.JudgedRole, judgeRole) == Advise) {
		// Nothing of the Check's own (the baselines' aside) ran on the empty record: an early
		// return before any assertion, so every run would decide nothing. A suite whose
		// Verdicts are both Advise only measures: a Check of metrics alone is what it means.
		out = append(out, fmt.Sprintf("%s: on the empty record the Check reaches no assertion and no Branch or Switch (an early return before them?), so a run decides nothing and is incomplete: assert first, or put the assertions under a Branch", c.ID))
	}

	out = append(out, switchFindings(c, base)...)

	for i, r := range base.results {
		if r.a.outcomeApplied { // sax's own: the outcome's checks beside it are what must prove something
			continue
		}
		if r.out.panicked != "" {
			// A Check, condition or assertion that panics on the empty record fails every run.
			out = append(out, fmt.Sprintf("%s: %spanics on the empty record (%s): %s", c.ID, where(r), r.out.panicked, r.a.desc))
			continue
		}
		if r.a.eval == nil {
			out = append(out, fmt.Sprintf("%s: %san empty assertion (the zero Assertion)", c.ID, where(r)))
			continue
		}
		if r.a.invalid != "" {
			// It matches nothing (or everything): a requirement fails every run, or a
			// constraint never breaks.
			out = append(out, fmt.Sprintf("%s: %sa matcher that can't work as written (%s): %s", c.ID, where(r), r.a.invalid, r.a.desc))
			continue
		}
		if r.a.judged {
			// A baseline's role is the suite's; one of the case's own needs a setting only without a role of its own.
			judged = judged || r.baseline || c.JudgedRole == 0 && r.a.role == 0
			if js := r.a.judge; js != nil && js.cfg.samples%2 == 0 {
				warns = append(warns, fmt.Sprintf("%s: %sJudgeSamples(%d) is even: its samples can tie, and a tie is undecided: %s", c.ID, where(r), js.cfg.samples, r.a.desc))
			}
			if judges == nil {
				needs = append(needs, fmt.Sprintf("%s: %s%s (judged): %s", c.ID, where(r), r.kind, r.a.desc))
				continue
			}
			out = append(out, e.validateJudged(r, judges)...)
			continue
		}
		switch r.kind {
		case "require":
			if len(r.arms) == 0 && r.out.ok {
				out = append(out, fmt.Sprintf("%s: %sthe requirement holds on an empty record, so it proves nothing: %s", c.ID, where(r), r.a.desc))
				break
			}
			if len(r.arms) == 0 && r.out.panicked == "" {
				// It fails on the empty record; can any record meet it? Synthesis covers most
				// assertions, not all (Where, MatchFunc, aggregates), so failing it is a warning.
				var cands []candidate
				if r.a.proof != nil {
					cands = append(cands, proofCandidate(r.a.proof))
				}
				cands = append(cands, synthCandidate("a synthesized record", r.a.synth))
				var scratch []string
				st, notes := e.try(cands, func(st *judgeState) bool { return st.results[i].out.ok }, &scratch)
				if st == nil {
					notes = e.tryTests(s, i, notes, &scratch)
				}
				if notes != nil {
					warns = append(warns, fmt.Sprintf("%s: %sthe requirement can't be shown to hold; %s: %s%s", c.ID, where(r), s.proveHint(c.ID, r.a, "meets"), r.a.desc, because(notes)))
				}
			}
		case "never":
			if len(r.arms) == 0 && r.out.ok && r.out.panicked == "" {
				warns = append(warns, fmt.Sprintf("%s: %sthe constraint is broken by the empty record, so every run must avoid it: say it as a Require: %s", c.ID, where(r), r.a.desc))
			}
			var cands []candidate
			if r.a.proof != nil {
				cands = append(cands, proofCandidate(r.a.proof))
			}
			cands = append(cands, synthCandidate("a synthesized record", r.a.synth))
			st, notes := e.try(cands, func(st *judgeState) bool { return st.results[i].out.ok }, &out)
			if st == nil {
				notes = e.tryTests(s, i, notes, &out)
			}
			if notes != nil {
				out = append(out, fmt.Sprintf("%s: %sthe constraint can't be shown to break; %s: %s%s", c.ID, where(r), s.proveHint(c.ID, r.a, "breaks"), r.a.desc, because(notes)))
			}
		}
	}

	for id, a := range base.arms {
		if a.def {
			out = append(out, e.validateOtherwise(base, id)...)
			continue
		}
		if a.cond.invalid != "" {
			out = append(out, fmt.Sprintf("%s: %s: a condition with a matcher that can't work as written (%s): when %s", c.ID, loc(a.file, a.line), a.cond.invalid, a.cond.desc))
			continue
		}
		if a.cond.judged {
			judged = judged || a.baseline || c.JudgedRole == 0
			needs = append(needs, fmt.Sprintf("%s: %s: a Branch on a judged condition, which validation can't take: when %s", c.ID, loc(a.file, a.line), a.cond.desc))
			continue
		}
		var cands []candidate
		if a.cond.proof != nil {
			cands = append(cands, proofCandidate(a.cond.proof))
		}
		cands = append(cands, synthCandidate("a synthesized record", armSynth(base, id)...))
		taken := func(st *judgeState) bool { return st.arms[id].taken }
		st, notes := e.try(cands, taken, &out)
		fromTest := false
		if st == nil {
			// A config's test records, last: a full record of a good run takes the arm with every
			// requirement in it met, so it can't show one of them is vacuous there; skip that check.
			if tst, tnotes := e.try(s.testCandidates(c.ID), taken, &out); tst != nil {
				st, fromTest = tst, true
			} else {
				notes = append(notes, tnotes...)
			}
		}
		if st == nil {
			hint := "give its condition ProvedBy"
			if s.fromConfig() {
				hint = "add a test for " + c.ID + " whose record takes it"
			}
			out = append(out, fmt.Sprintf("%s: %s: no record takes the arm \"when %s\"; %s%s", c.ID, loc(a.file, a.line), a.cond.desc, hint, because(notes)))
			continue
		}
		if fromTest {
			// Only a full good run takes the arm, where its requirements all hold: whether one of
			// them holds whenever the arm is taken can't be told from it. Say so.
			var unchecked []string
			for _, r := range st.results {
				if r.kind == "require" && slices.Contains(r.arms, id) {
					unchecked = append(unchecked, r.a.desc)
				}
			}
			if len(unchecked) > 0 {
				warns = append(warns, fmt.Sprintf("%s: %s: only a test record takes the arm \"when %s\", so whether these requirements hold whenever it's taken (proving nothing there) wasn't checked: %s", c.ID, loc(a.file, a.line), a.cond.desc, strings.Join(unchecked, "; ")))
			}
			continue
		}
		for _, r := range st.results {
			if r.kind == "require" && slices.Contains(r.arms, id) && r.applied && r.out.ok {
				out = append(out, fmt.Sprintf("%s: %sthe requirement holds whenever %s, so it proves nothing there: %s", c.ID, where(r), a.cond.desc, r.a.desc))
			}
		}
	}
	return out, needs, warns, judged
}

// validateOtherwise checks the requirements in an Otherwise arm for vacuity, as for any arm: on
// a record that takes it (the empty one, or one built from its enclosing arms' conditions), none
// may hold. An Otherwise no record can be shown to take isn't a finding: the arms before it may
// cover every record.
func (e *proofEnv) validateOtherwise(base *judgeState, id int) []string {
	var out []string
	st := base
	if !base.arms[id].taken {
		var parents []func(s *synth) bool
		for _, p := range base.arms[id].parents {
			if !base.arms[p].def {
				parents = append(parents, base.arms[p].cond.synth)
			}
		}
		if len(parents) == 0 {
			return nil // the empty record is the only candidate, and it takes another arm
		}
		st, _ = e.try([]candidate{synthCandidate("a synthesized record", parents...)},
			func(st *judgeState) bool { return st.arms[id].taken }, &out)
		if st == nil {
			return out
		}
	}
	for _, r := range st.results {
		if r.kind == "require" && !r.a.judged && slices.Contains(r.arms, id) && r.applied && r.out.ok {
			out = append(out, fmt.Sprintf("%s: %sthe requirement holds whenever the Switch takes Otherwise, so it proves nothing there: %s",
				e.c.ID, where(r), r.a.desc))
		}
	}
	return out
}

// validateJudged grades a judged assertion (validate -judges): on the empty record, where a
// requirement must fail and a constraint must not be violated, and on its Examples, which it
// must pass and fail as given.
func (e *proofEnv) validateJudged(r aRes, judges *judgeEngine) []string {
	var out []string
	record := func(p Proof) (*Record, error) {
		f := newFake(e.repo)
		if p != nil {
			var perr error
			func() {
				defer func() {
					if x := recover(); x != nil {
						perr = fmt.Errorf("the Proof panicked: %v", x)
					}
				}()
				p(f)
			}()
			if perr != nil {
				return nil, perr
			}
		}
		criteria := r.a.criteria
		if criteria && e.c.Exercise != nil && f.r.Exercise == nil {
			f.r.Exercise = new(rec.Exercise) // the case's exercise, which did nothing: criteria are judged on it
		}
		rec := f.record()
		if e.p != nil {
			rec.withProduct(e.p)
		}
		rec.judge = judges
		if criteria {
			rec.answerScope = answerScope(e.c.World)
			rec.exerciseCase, rec.expectErrors = e.c.Exercise != nil, e.c.ExpectErrors
			rec.promptCase = e.c.ExercisePrompt != nil && e.c.Exercise == nil
			rec.localCase = e.c.Local && e.c.Exercise != nil
			rec.gradesJudgedBranch = e.c.V2 || e.c.Exercise != nil || e.c.ExercisePrompt != nil
			rec.retryCase = e.c.Retry != nil
		}
		return rec, nil
	}
	reason := func(o outcome) string {
		if o.j != nil && o.j.Reason != "" {
			return " (the judge: " + o.j.Reason + ")"
		}
		// A decision-only judge gives no reason: its confidence shows a miscalibrated threshold.
		if o.j != nil {
			for _, s := range o.j.Samples {
				if s.Confidence != nil {
					return fmt.Sprintf(" (the judge: %.2f confident)", *s.Confidence)
				}
			}
		}
		return ""
	}
	if r.a.criteria && judges != nil {
		if err := llm.CanJudgeEvidence(judges.ForEvidence().Provider()); err != nil {
			return append(out, fmt.Sprintf("%s: %scriteria can't be judged: %v: %s", e.c.ID, where(r), err, r.a.desc))
		}
	}
	empty, _ := record(nil)
	o := empty.evalSafe(r.a)
	switch {
	case o.undecided:
		out = append(out, fmt.Sprintf("%s: %sthe judge gave no verdict on the empty record%s: %s", e.c.ID, where(r), reason(o), r.a.desc))
	case o.ok && r.kind == "require" && len(r.arms) == 0: // in an arm, the empty record may not take it, as for code
		out = append(out, fmt.Sprintf("%s: %sthe judged requirement passes the empty record, so it proves nothing%s: %s", e.c.ID, where(r), reason(o), r.a.desc))
	case o.ok && r.kind == "never":
		out = append(out, fmt.Sprintf("%s: %sthe judged constraint is violated by the empty record, so every run fails it%s: %s", e.c.ID, where(r), reason(o), r.a.desc))
	}
	spec := r.a.judge
	if spec == nil {
		return out
	}
	check := func(set string, i int, p Proof, want bool) {
		rec, err := record(p)
		if err != nil {
			out = append(out, fmt.Sprintf("%s: %sthe judge's %s example %d: %v: %s", e.c.ID, where(r), set, i+1, err, r.a.desc))
			return
		}
		o := rec.judgeOutcome(spec)
		switch {
		case o.undecided:
			out = append(out, fmt.Sprintf("%s: %sthe judge gave no verdict on its %s example %d%s: %s", e.c.ID, where(r), set, i+1, reason(o), r.a.desc))
		case o.ok != want:
			got := "fails"
			if o.ok {
				got = "passes"
			}
			out = append(out, fmt.Sprintf("%s: %sthe judge disagrees with its examples: it %s %s example %d%s: %s", e.c.ID, where(r), got, set, i+1, reason(o), r.a.desc))
		}
	}
	for i, p := range spec.cfg.pass {
		check("pass", i, p, true)
	}
	for i, p := range spec.cfg.fail {
		check("fail", i, p, false)
	}
	return out
}

// limitsWarnings name each case with a Drive whose Limits leave the agent's spend, the run's time
// or its turns uncapped: zero means no cap, and such a run is bounded only by -max-usd.
func limitsWarnings(s *Suite) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, c := range s.cases {
		if c.Drive == nil {
			continue
		}
		var none []string
		if c.Limits.USD <= 0 {
			none = append(none, "spend (USD)")
		}
		if c.Limits.Timeout <= 0 {
			none = append(none, "time (Timeout)")
		}
		if c.Limits.Turns <= 0 {
			none = append(none, "turns (Turns)")
		}
		if len(none) > 0 {
			out = append(out, fmt.Sprintf("%s: Limits sets no cap on %s; zero means no cap", c.ID, strings.Join(none, ", ")))
		}
	}
	return out
}

// caseIDPart is one /-separated name of a case ID: the ID names run folders and files.
var caseIDPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// validCaseID reports whether id is names of caseIDPart joined by "/", none of them . or ..
func validCaseID(id string) bool {
	for _, p := range strings.Split(id, "/") {
		if !caseIDPart.MatchString(p) || p == "." || p == ".." {
			return false
		}
	}
	return true
}

// toolChecks are validate's checks beyond the proofs: the determinism analyzer over the suite's
// source, sax.lock, cases without caps (limitsWarnings), pick studies' Repo (pickRepoFindings),
// and pick studies whose prompts or starting Repo name the product (pickLeakWarnings). Findings fail validate; warnings don't.
func toolChecks(s *Suite, suiteDir, backend string) (findings, warnings []string) {
	if suiteDir == "" {
		suiteDir = "."
	}
	var src *srcscan.Pkg
	if !s.fromConfig() {
		findings, warnings, src = srcscan.Determinism(suiteDir)
		findings = append(findings, sourceFindings(s, suiteDir)...)
	}
	if s != nil && len(s.cases) > 0 && !s.fromConfig() {
		// The suite has cases but the source at suiteDir doesn't show them: the analyzer and
		// every acceptance check would be off, so it's a finding, not a warning.
		if ids, all := srcIDs(src); len(ids) == 0 {
			var keep []string
			for _, w := range warnings {
				if strings.HasPrefix(w, "determinism: no Go source") || strings.HasPrefix(w, "determinism: can't read") || strings.HasPrefix(w, "determinism: no sax.Case literal") {
					findings = append(findings, w)
				} else {
					keep = append(keep, w)
				}
			}
			warnings = keep
		} else if all {
			for _, c := range s.cases {
				if !ids[c.ID] {
					findings = append(findings, fmt.Sprintf("determinism: no case literal with the ID %q in %s's source (give -suite-dir the suite's package directory)", c.ID, suiteDir))
				}
			}
		}
	}
	lf, lw := lockFindings(s, suiteDir, backend, src)
	warnings = append(warnings, lw...)
	warnings = append(warnings, limitsWarnings(s)...)
	warnings = append(warnings, sandboxWarnings(backend)...)
	warnings = append(warnings, gradingTrustWarnings(s, suiteDir)...)
	if why := saxlock.ThresholdProblem(s.judge.Threshold); why != "" && s.judge.Fast != "" {
		findings = append(findings, "EscalateJudge: "+why) // it would let every fast answer stand, or none
	}
	findings = append(findings, pickRepoFindings(s, suiteDir)...)
	return append(findings, lf...), append(warnings, pickLeakWarnings(s, suiteDir)...)
}

// gradeNameFindings says when case c's Grade runs two commands under one name: the second's
// result would replace the first's (a failure hidden), so a run refuses it (incomplete).
func gradeNameFindings(s *Suite, c Case) []string {
	if c.Grade == nil || c.Drive == nil {
		return nil
	}
	var out []string
	seen := map[string]int{}
	for _, g := range dryRun(s, c, "").grades {
		if seen[g.name]++; seen[g.name] == 2 {
			out = append(out, fmt.Sprintf("%s: Grade runs two commands named %q: each needs its own name (the second's result would replace the first's)", c.ID, g.name))
		}
	}
	return out
}

// gradingTrustWarnings are validate's warnings for grading commands that trust code the agent
// could write: each case's Grade is dry-run (every reply empty) and each command it runs read
// (gradetrust.Reasons).
func gradingTrustWarnings(s *Suite, suiteDir string) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, c := range s.cases {
		if c.Grade == nil || c.Drive == nil {
			continue
		}
		for _, g := range dryRun(s, c, suiteDir).grades {
			reasons := gradetrust.Reasons(gradeCommand(g, c, suiteDir))
			if len(reasons) == 0 {
				continue
			}
			out = append(out, fmt.Sprintf("%s: grading command %q trusts code the agent could write: %s. It runs on the grading snapshot, "+
				"but the checks it writes are only as trustworthy as that code: run the agent's code in a command of its own and "+
				"compute the checks you trust in another, by absolute path with root's folders on PATH",
				c.ID, g.name, strings.Join(reasons, "; ")))
		}
	}
	return out
}

// gradeCommand is grading command g of case c for gradetrust: its working folder defaults to the
// agent's, and the case's Grading (none: "") is resolved against suiteDir.
func gradeCommand(g dryGrade, c Case, suiteDir string) gradetrust.Command {
	grading := c.Grading
	if grading != "" && !filepath.IsAbs(grading) {
		grading = filepath.Join(suiteDir, grading)
	}
	return gradetrust.Command{Argv: g.cmd, Dir: cmp.Or(g.dir, agentDir(c.World)), Env: g.env, WorldEnv: c.World.Env, Grading: grading}
}

// srcIDs are src's case literal IDs (srcscan.Pkg.LiteralIDs); none for no source.
func srcIDs(src *srcscan.Pkg) (map[string]bool, bool) {
	if src == nil {
		return nil, false
	}
	return src.LiteralIDs()
}

// sourceFindings are validate's findings for Case.Sources: each a relative path that exists from
// the suite's package directory (-changed watches it and accept hashes it).
func sourceFindings(s *Suite, suiteDir string) []string {
	var out []string
	for _, c := range s.cases {
		for _, src := range c.Sources {
			switch {
			case strings.TrimSpace(src) == "":
				out = append(out, c.ID+": an empty path in Sources")
			case filepath.IsAbs(src):
				out = append(out, fmt.Sprintf("%s: Sources %q must be relative to the suite's package directory", c.ID, src))
			default:
				if _, err := os.Stat(filepath.Join(suiteDir, src)); err != nil {
					out = append(out, fmt.Sprintf("%s: Sources %q doesn't exist in %s", c.ID, src, suiteDir))
				}
			}
		}
	}
	return out
}

// pickLeakWarnings are validate's warnings for pick studies whose prompts or starter Repo name
// the product (srcscan.PickLeaks, srcscan.RepoLeaksIn), the Repo read only through an os.Root on
// the suite's folder (openPickRepo), and a Repo it can't read that way.
func pickLeakWarnings(s *Suite, suiteDir string) []string {
	if s == nil {
		return nil
	}
	p := s.product
	sp := srcscan.Product{Name: p.Name, Vendor: p.Vendor, Aliases: p.Aliases, Domains: p.Domains, Ambiguous: p.Ambiguous}
	var studies []srcscan.Study
	var repos []string
	for _, st := range s.picks {
		ss := srcscan.Study{ID: st.ID}
		for _, w := range st.Prompts {
			ss.Prompts = append(ss.Prompts, srcscan.Prompt{ID: w.ID, Text: w.Text})
		}
		studies = append(studies, ss)
		if pickRepoDir(st, suiteDir) == "" {
			continue // pickRepoFindings says so
		}
		root, err := openPickRepo(st, suiteDir)
		if err != nil {
			// Never a silent skip: the folder is there, but sax reads it only inside the suite's
			// folder through no link, so its files weren't scanned.
			repos = append(repos, fmt.Sprintf("pick %s: the starting Repo %q wasn't scanned for the product's names: %v", st.ID, st.Repo, err))
			continue
		}
		for _, l := range srcscan.RepoLeaksIn(root, sp) {
			repos = append(repos, fmt.Sprintf("pick %s: the starting Repo's %s", st.ID, l))
		}
		root.Close()
	}
	return append(srcscan.PickLeaks(sp, studies), repos...)
}

// openPickRepo opens a pick study's Repo as an os.Root inside suiteDir, the folder it's relative
// to: never an absolute path, one that climbs out with "..", or one with a symbolic link on it
// (each part is checked); links inside the Repo stay inside it (os.Root).
func openPickRepo(st PickStudy, suiteDir string) (*os.Root, error) {
	clean := filepath.Clean(filepath.FromSlash(st.Repo))
	if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%q isn't a folder inside the suite's folder", st.Repo)
	}
	suite, err := os.OpenRoot(cmp.Or(suiteDir, "."))
	if err != nil {
		return nil, err
	}
	defer suite.Close()
	part := ""
	for _, seg := range strings.Split(clean, string(filepath.Separator)) {
		part = filepath.Join(part, seg)
		fi, err := suite.Lstat(part)
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symbolic link", filepath.ToSlash(part))
		}
	}
	return suite.OpenRoot(clean)
}

// pickRepoDir is a pick study's Repo as a folder to read, "" when it has none or it isn't a
// folder (pickRepoFindings says so).
func pickRepoDir(st PickStudy, suiteDir string) string {
	if st.Repo == "" || filepath.IsAbs(st.Repo) {
		return ""
	}
	dir := filepath.Join(suiteDir, st.Repo)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

// pickRepoFindings are validate's findings for pick studies' Repo: relative to the suite's
// package directory, and a folder there.
func pickRepoFindings(s *Suite, suiteDir string) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, st := range s.picks {
		switch {
		case st.Repo == "":
		case filepath.IsAbs(st.Repo):
			out = append(out, fmt.Sprintf("pick %s: Repo %q must be relative to the suite's package directory", st.ID, st.Repo))
		case pickRepoDir(st, suiteDir) == "":
			out = append(out, fmt.Sprintf("pick %s: Repo %q isn't a folder in %s", st.ID, st.Repo, suiteDir))
		}
	}
	return out
}

// formatsErr says what's wrong with the product's SecretFormats and NotSecrets (detect.Config's
// Validate): a run refuses a bad one, since a format dropped would leave the secrets it names
// unredacted and unfound.
func (p Product) formatsErr() error {
	if err := p.formats().Validate(); err != nil {
		return fmt.Errorf("Product: %w", err)
	}
	return nil
}

// formats is the product's SecretFormats and NotSecrets as internal/detect reads them.
func (p Product) formats() detect.Config {
	var c detect.Config
	for _, f := range p.SecretFormats {
		c.Formats = append(c.Formats, detect.Format{Name: f.Name, Pattern: f.Pattern, Example: f.Example, In: f.In, Host: f.Host})
	}
	for _, n := range p.NotSecrets {
		c.NotSecrets = append(c.NotSecrets, detect.NotSecret{Pattern: n.Pattern, In: n.In, Host: n.Host})
	}
	return c
}

// budgetFindings are the suite's Budget, VendorBudget and each case's Limits.USD that aren't zero
// or more dollars (a negative or NaN cap reads as none); a study's MaxUSD and the vendor limits
// are pickFindings' and chargeFindings'. run, fix and pick refuse the same (suite.LimitErrors).
func budgetFindings(s *Suite) []string {
	var out []string
	for what, v := range map[string]float64{"the suite's Budget": s.budget, "the suite's VendorBudget": s.vendorBudget} {
		if !suite.ValidUSD(v) {
			out = append(out, fmt.Sprintf("%s is %v: a spend limit is zero (none) or more dollars", what, v))
		}
	}
	sort.Strings(out)
	for _, c := range s.cases {
		if !suite.ValidUSD(c.Limits.USD) {
			out = append(out, fmt.Sprintf("%s: Limits.USD is %v: a spend limit is zero (none) or more dollars", c.ID, c.Limits.USD))
		}
	}
	return out
}

// Drive and Grade played dry for the manifest: no sandbox, no agent, no spend.

type dryGrade struct {
	name string
	cmd  []string
	dir  string
	env  map[string]string // the command's Env (validate's gradingTrustWarnings)
}

type dryResult struct {
	turns      []rec.Turn
	grades     []dryGrade
	given      []string
	handedOver map[string]int // by Handover, from the turn
	incomplete string
}

// dryStop unwinds a dry Drive once its turn limit stopped it.
type dryStop struct{}

// dryHandle plays Drive and Grade with no sandbox, no agent and no spend, for the manifest: every
// turn's reply is empty, waits return at once (its context is done), and Grade's commands are
// listed, not run.
type dryHandle struct {
	polls   int // Waits and Nows (poll)
	c       Case
	rec     *rec.Record
	ctx     context.Context
	started bool
	given   map[string]bool
	counted int
	last    rec.Turn
	grades  []dryGrade
	// onTurn, when set (saxtest.Drive), fills each turn's reply before Drive sees it.
	onTurn func(t *rec.Turn)
	// persona, when set (saxtest.Drive), is Session.PersonaReply's answer; else there is none.
	persona func(system string) string
}

func (d *dryHandle) Start(prompt string, vars map[string]any, given []string) rec.Turn {
	if vars == nil {
		vars = map[string]any{}
	}
	d.rec.Vars, d.rec.Prompt = vars, prompt
	for _, name := range given {
		declared := false
		for _, c := range d.c.World.Credentials {
			declared = declared || c.Name == name
		}
		if !declared {
			d.rec.Incomplete = fmt.Sprintf("Give: credential %q isn't declared in the world", name)
			return rec.Turn{}
		}
		d.given[name] = true
	}
	d.started = true
	return d.Turn("start", "start", prompt)
}

// dryTurnsMax bounds a dry run's turns and asks beyond the case's turn limit.
const dryTurnsMax = 1000

func (d *dryHandle) Turn(kind, name, msg string) rec.Turn {
	if kind == "hint" {
		d.rec.HelpLevel++
	}
	d.CheckLimit()
	if !d.started || d.rec.Incomplete != "" {
		return rec.Turn{}
	}
	// Every dry reply is empty, so a Drive that loops until the agent says something never ends
	// on its own: past a bound, whatever the case's turn limit, the dry run stops.
	if max := dryTurnsMax + d.c.Limits.Turns; len(d.rec.Turns) >= max {
		d.rec.Stopped = "turn limit"
		if d.rec.Incomplete == "" {
			d.rec.Incomplete = fmt.Sprintf("dry run: Drive sent more than %d turns and asks", max)
		}
		panic(dryStop{})
	}
	if kind != "ask" {
		if max := d.c.Limits.Turns; max > 0 && d.counted >= max {
			d.rec.Stopped = "turn limit"
			if d.rec.Incomplete == "" {
				d.rec.Incomplete = fmt.Sprintf("turn limit: Drive asked for more than the case's %d turns", max)
			}
			panic(dryStop{})
		}
		d.counted++
	}
	n := len(d.rec.Turns) + 1
	if name == "" {
		name = strconv.Itoa(n)
	}
	t := rec.Turn{Name: name, N: n, Kind: kind, Message: msg}
	if d.onTurn != nil {
		d.onTurn(&t)
	}
	d.rec.Turns = append(d.rec.Turns, t)
	d.last = t
	return t
}

func (d *dryHandle) CheckLimit() {
	if d.rec.Stopped != "" {
		panic(dryStop{})
	}
}

// Handover notes the turn credentials are handed over from, for the manifest.
func (d *dryHandle) Handover(creds []string) {
	if !d.started {
		if d.rec.Incomplete == "" {
			d.rec.Incomplete = "Handover before Start: give credentials at Start"
		}
		return
	}
	for _, name := range creds {
		declared := false
		for _, c := range d.c.World.Credentials {
			declared = declared || c.Name == name
		}
		if !declared {
			d.rec.Incomplete = fmt.Sprintf("Handover: credential %q isn't declared in the world", name)
			return
		}
	}
	d.rec.Handovers = append(d.rec.Handovers, rec.Handover{Credentials: creds, FromTurn: len(d.rec.Turns) + 1})
}

func (d *dryHandle) Last() rec.Turn           { return d.last }
func (d *dryHandle) SetIncomplete(why string) { d.rec.Incomplete = why }
func (d *dryHandle) Incomplete() bool         { return d.rec.Incomplete != "" }
func (d *dryHandle) Wait(time.Duration)       { d.poll() }
func (d *dryHandle) Ctx() context.Context     { return d.ctx }
func (d *dryHandle) SyncLive()                {}
func (d *dryHandle) RunID() string            { return d.rec.RunID }
func (d *dryHandle) RunDate() string          { return d.rec.RunDay() }
func (d *dryHandle) Harness() rec.Harness     { return d.rec.Harness }
func (d *dryHandle) Note(string)              {}

// Persona is a dry run's simulated user: none (no model is called), but saxtest.Drive's script.
func (d *dryHandle) Persona(system string, _ int) (string, bool) {
	d.CheckLimit()
	if d.persona == nil || !d.started || d.rec.Incomplete != "" {
		return "", false
	}
	out := strings.TrimSpace(d.persona(system))
	return out, out != ""
}
func (d *dryHandle) RunDir() string    { return "" }
func (d *dryHandle) Secrets() []string { return nil }

// Inbox is a stand-in address for a declared inbox: the dry run has no provider.
func (d *dryHandle) Inbox(name string) (string, bool) {
	if !slices.Contains(d.c.World.Inboxes, name) {
		return "", false
	}
	return standInInbox(name), true
}
func (d *dryHandle) InboxMessages(string) ([]rec.Email, error) { return nil, nil }
func (d *dryHandle) State(key string) (string, bool) {
	v, ok := d.rec.State[key]
	return v, ok
}

// poll counts a Wait or Now: the dry record never changes, so a Drive polling until something
// happens never ends on its own; past dryPollsMax, the dry run stops.
func (d *dryHandle) poll() {
	d.CheckLimit()
	d.polls++
	if d.polls > dryPollsMax {
		d.rec.Stopped = "turn limit"
		if d.rec.Incomplete == "" {
			d.rec.Incomplete = fmt.Sprintf("dry run: Drive waited or read the record more than %d times", dryPollsMax)
		}
		panic(dryStop{})
	}
}

// dryPollsMax bounds a dry run's Waits and Nows together.
const dryPollsMax = 1000

// Now is the record so far: no proxy and nothing on disk, so no requests and an empty workspace.
func (d *dryHandle) Now() *rec.Record {
	d.poll()
	cp := *d.rec
	cp.Workspace, cp.Home = "", ""
	return &cp
}

// dryGrader is Grade's dry handle: it lists the commands.
type dryGrader struct{ d *dryHandle }

func (g dryGrader) Run(name string, s runner.ExecSpec) {
	g.d.CheckLimit()
	g.d.grades = append(g.d.grades, dryGrade{name: name, cmd: append([]string(nil), s.Argv...), dir: s.Dir, env: maps.Clone(s.Env)})
}
func (g dryGrader) Now() *rec.Record  { return g.d.Now() }
func (g dryGrader) RunDir() string    { return "" }
func (g dryGrader) SyncLive()         {}
func (g dryGrader) Secrets() []string { return nil }

// Client is a client that sends nothing: the dry run reaches no network.
func (g dryGrader) Client(string) (http.RoundTripper, error) { return dryTransport{}, nil }

type dryTransport struct{}

func (dryTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the manifest's dry run sends no requests")
}

// newDryHandle is a dry handle for c, with Reset's state.
func newDryHandle(c Case, runID string, state map[string]string) *dryHandle {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if state == nil {
		state = map[string]string{}
	}
	return &dryHandle{c: c, ctx: done, given: map[string]bool{},
		rec: &rec.Record{Case: c.ID, RunID: runID, RunDate: FakeRunDate, Harness: rec.Harness{Name: harness.Default}, State: state, Vars: map[string]any{}}}
}

// recover, deferred, notes a panic of what as the run's incomplete reason; a turn limit's stop
// isn't one.
func (d *dryHandle) recover(what string) {
	if p := recover(); p != nil {
		if _, stop := p.(dryStop); stop {
			return
		}
		if d.rec.Incomplete == "" {
			d.rec.Incomplete = fmt.Sprintf("%s: %v", what, p)
		}
	}
}

// drive plays c's Drive on the first wording; now, if set, is the record Session.Now reads.
func (d *dryHandle) drive(s *Suite, c Case, now func() *Record) {
	defer d.recover("drive")
	if c.Drive == nil {
		d.rec.Incomplete = "the case has no Drive"
		return
	}
	var wording Wording
	if len(c.Wordings) > 0 {
		wording = c.Wordings[0]
	}
	playDrive(c, &Driver{h: d, wording: wording, creds: c.World.Credentials, browser: browserWS(c.World), services: serviceAddrs(c.World), suite: s, nowFn: now,
		keyless: d.rec.Keyless != nil})
	if !d.started && d.rec.Incomplete == "" {
		d.rec.Incomplete = "Drive never started the agent"
	}
}

// dryRun runs a case's Drive, then Grade, with no sandbox and no agent: every reply is empty,
// waits return at once, Grade's commands are listed. Reset doesn't run, so State is empty.
func dryRun(s *Suite, c Case, suiteDir string) dryResult {
	d := newDryHandle(c, "RUNID", nil)
	d.drive(s, c, nil)
	if d.started && c.Grade != nil && d.rec.Incomplete == "" {
		func() {
			defer d.recover("grade")
			c.Grade(&Grader{h: dryGrader{d}, record: func(rc *rec.Record) *Record { return driveRecord(rc, "", nil, s, nil) }})
		}()
	}
	out := dryResult{turns: d.rec.Turns, grades: d.grades, incomplete: d.rec.Incomplete, handedOver: map[string]int{}}
	for _, h := range d.rec.Handovers {
		for _, name := range h.Credentials {
			if out.handedOver[name] == 0 {
				out.handedOver[name] = h.FromTurn
			}
		}
	}
	if d.rec.Stopped != "" && out.incomplete == "" {
		out.incomplete = d.rec.Stopped
	}
	for _, cr := range c.World.Credentials {
		if d.given[cr.Name] {
			out.given = append(out.given, cr.Name)
		}
	}
	return out
}

// scriptedDrive plays c's Drive against scripted replies (saxtest.Drive): each turn's reply is
// reply's, given the fake record so far (events reply adds go in the turn being played), which
// Session.Now reads. setup, if set, builds the record before Drive starts (Driver.State reads its
// State). It returns the turns Drive sent, with their replies, and why the run would be
// incomplete ("" when it wouldn't be).
func scriptedDrive(s *Suite, c Case, reply func(f *Fake, kind, name, msg string) string, setup func(*Fake)) ([]rec.Turn, string) {
	f := newFake(s.repoDir(c.World.Repo))
	if setup != nil {
		setup(f)
	}
	d := newDryHandle(c, f.r.RunID, f.r.State)
	d.rec.RunDate, d.rec.Keyless = f.r.RunDate, f.r.Keyless // a keyless setup (Fake.Keyless) renders {{keyless}} true
	d.onTurn = func(t *rec.Turn) {
		f.cur = t.Name
		f.mention(t.Name)
		if t.Kind == "hint" {
			f.r.HelpLevel++
		}
		if t.Kind == "start" {
			f.r.Vars, f.r.Prompt = d.rec.Vars, d.rec.Prompt
		}
		t.Reply = reply(f, t.Kind, t.Name, t.Message)
		f.Reply(t.Name, t.Reply)
	}
	d.persona = func(system string) string { return reply(f, "persona", "", system) }
	d.drive(s, c, f.record)
	return d.rec.Turns, d.rec.Incomplete
}

// checkSkill checks a World.Skills entry: a Page skill is refused (page skills were removed),
// else its name and Dir.
func checkSkill(sk Skill) error {
	if sk.Page != "" {
		return fmt.Errorf("skill %q: page skills were removed: save the page as SKILL.md in a folder of the suite and set Dir", sk.Name)
	}
	return runner.CheckSkill(runner.Skill{Name: sk.Name, Dir: sk.Dir})
}

// guardHeaderFindings refuses guards reading a header sax or Go sets after the guards read the
// request (proxy.CheckGuardHeader), and Content-Type where a credential swaps into the body
// (proxy.CheckContentTypeGuard).
func guardHeaderFindings(c Case) []string {
	var out []string
	var swaps []proxy.BodySwap
	for _, cr := range worldCredSpecs(c.World) {
		var places []string
		for _, ps := range cr.Placement {
			places = append(places, ps...)
		}
		if sw, ok := proxy.BodySwapOf(cr.Name, cr.Flow, false, places, cr.Scope, cr.TokenURL); ok {
			swaps = append(swaps, sw)
		}
	}
	for _, g := range c.World.Guards {
		for _, h := range slices.Sorted(maps.Keys(g.headers)) {
			if err := proxy.CheckGuardHeader(h); err != nil {
				out = append(out, fmt.Sprintf("%s: guard %q: %v", c.ID, g.name, err))
			}
		}
		if len(swaps) == 0 || len(g.headers) == 0 {
			continue
		}
		pg, err := compileGuard(g, nil)
		if err != nil {
			continue // unsupported's
		}
		if err := proxy.CheckContentTypeGuard(pg, swaps); err != nil {
			out = append(out, c.ID+": "+err.Error())
		}
	}
	return out
}
