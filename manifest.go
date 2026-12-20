package sax

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/ready"
)

// sax manifest: every case in plain words, for a person to approve, from three sources, each
// named: the case's fields; Check's assertions, reached by running Check on an empty record; and
// Drive's turns, from a saved Reference run or Drive run with every reply empty. Then what the
// manifest can't show, so review goes where it stops.

func buildManifest(s *Suite, cases []Case, o manifest.Options) manifest.Manifest {
	if o.SuiteDir == "" {
		o.SuiteDir = "."
	}
	if cases == nil {
		cases = s.cases
	}
	m := manifest.Manifest{Suite: s.product.Name, Verdicts: verdictsText(s), BudgetUSD: s.budget}
	if commit, dirty := srcscan.GitRev(o.SuiteDir); commit != "" {
		m.SuiteRev = commit
		if dirty {
			m.SuiteRev += "-dirty"
		}
	}
	if acc, err := manifest.ReadSnapshot(o.SuiteDir); err == nil && acc != nil {
		m.AcceptedRev = cmp.Or(acc.SuiteRev, "unknown")
	}
	for _, b := range s.baselines {
		m.Baselines = append(m.Baselines, b.name)
	}
	src, err := srcscan.Load(o.SuiteDir)
	switch {
	case err == nil:
		m.Source = "read from " + o.SuiteDir
	case err == srcscan.ErrNoSource:
		m.Source = "not found in " + o.SuiteDir + " (pass -suite-dir): Drive's branches and the code's own hashes aren't shown"
	default:
		m.Source = fmt.Sprintf("can't be read in %s (%v)", o.SuiteDir, err)
	}
	if err != nil {
		src = nil
	}
	lock, lerr := saxlock.Read(o.SuiteDir)
	switch {
	case lerr != nil:
		m.Lock = lerr.Error()
	case lock == nil:
		m.Lock = "none (sax pin writes one)"
	default:
		m.Lock, m.Pinned = lockText(lock), lockShort(lock)
	}
	for _, c := range cases {
		var ref *rec.Record
		if o.ReferenceRun != "" {
			ref = loadReferenceRun(o.ReferenceRun, c.ID)
		}
		m.Cases = append(m.Cases, buildCaseManifest(s, c, o.SuiteDir, src, lock, ref))
	}
	for _, st := range s.picks {
		if !o.CasesOnly {
			m.Picks = append(m.Picks, buildPickManifest(st, s.budget))
		}
	}
	return m
}

// lockShort is the lock in short, for the summary's header: each harness with the version its
// image reports ("claude-code 2.1.336"), or the judge when it pins no harness.
func lockShort(l *saxlock.File) string {
	var parts []string
	names := make([]string, 0, len(l.Harnesses))
	for n := range l.Harnesses {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := n
		if v, _, _ := strings.Cut(l.Harnesses[n].Version, " "); v != "" {
			p += " " + v
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return strings.TrimSpace("judge " + l.Judge.Model)
	}
	return strings.Join(parts, ", ")
}

func lockText(l *saxlock.File) string {
	var parts []string
	names := make([]string, 0, len(l.Harnesses))
	for n := range l.Harnesses {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		h := l.Harnesses[n]
		p := n + " " + h.Image
		if h.Version != "" {
			p += " (" + h.Version + ")"
		}
		if h.Model != "" {
			p += ", model " + h.Model
		}
		parts = append(parts, p)
	}
	if l.Judge.Model != "" {
		parts = append(parts, "judge "+l.Judge.Model)
	}
	return strings.Join(parts, "; ")
}

func verdictsText(s *Suite) string {
	if !s.verdictsSet {
		return "not set: code assertions decide"
	}
	role := func(r Role) string {
		if r == Advise {
			return "advise"
		}
		return "decide"
	}
	return fmt.Sprintf("code assertions %s; judged assertions %s", role(s.codeRole), role(s.judgeRole))
}

// loadReferenceRun reads a saved run of a case: dir itself, or dir/<case ID with / as _>.
func loadReferenceRun(dir, caseID string) *rec.Record {
	for _, d := range []string{dir, filepath.Join(dir, strings.ReplaceAll(caseID, "/", "_"))} {
		b, err := os.ReadFile(filepath.Join(d, "record.json"))
		if err != nil {
			continue
		}
		var r rec.Record
		if json.Unmarshal(b, &r) == nil && r.Case == caseID {
			return &r
		}
	}
	return nil
}

func buildCaseManifest(s *Suite, c Case, suiteDir string, src *srcscan.Pkg, lock *saxlock.File, ref *rec.Record) manifest.Case {
	m := manifest.Case{ID: c.ID, Summary: c.Summary, Skip: c.Skip, Labels: c.Labels, Tags: c.Tags, Pages: c.Pages, Sources: c.Sources,
		Exclusive: c.Exclusive, Wordings: manifestWordings(c.Wordings), Where: map[string]string{}, OneOff: c.OneOff, KeyOptional: c.KeyOptional,
		Local: c.Local, Ready: readyText(c)}
	for name, f := range map[string]any{"Drive": c.Drive, "Check": c.Check, "Grade": c.Grade, "Reset": c.World.Reset, "Cleanup": c.World.Cleanup} {
		if at := manifest.FuncWhere(f, suiteDir); at != "" {
			m.Where[name] = at
		}
	}

	// Drive and Grade, dry: what they ask for when every reply is empty.
	dry := dryRun(s, c, suiteDir)
	m.World = worldText(c.World, dry.given, m.Where)
	for i, cr := range worldCredentials(c.World) {
		if n := dry.handedOver[cr.Name]; n > 0 && !inList(dry.given, cr.Name) {
			m.World.Credentials[i] = strings.TrimSuffix(m.World.Credentials[i], notGiven) + fmt.Sprintf("; handed over from turn %d", n)
		}
	}
	m.Limits = limitsText(c.Limits)
	m.CredentialSpecs = credSpecsOf(c.World, dry)
	for _, g := range c.World.Guards {
		m.GuardSpecs = append(m.GuardSpecs, guardSpecOf(g))
	}
	m.LimitSpec = limitSpecOf(c.Limits)
	trying(&m, s, c)

	switch {
	case c.Reference != "":
		m.Verified = "by the Reference scripts in " + c.Reference + " (sax validate -live)"
		m.VerifiedBy = "reference"
	default:
		if a, ok := lock.AcceptedRun(c.ID); ok {
			m.Verified = fmt.Sprintf("by run %s, accepted on %s (sax accept)", a.RunID, a.Date)
			m.VerifiedBy = "accepted run " + a.RunID + " (" + a.Date + ")"
		} else {
			m.Verified = "unverified: no Reference and no accepted run"
			m.VerifiedBy = "unverified"
		}
	}

	// Check on an empty record.
	codeRole, judgeRole := s.roles()
	st := judge(newFake(s.repoDir(c.World.Repo)).record().withProduct(&s.product), c, s.baselineChecks(), codeRole, judgeRole)
	for _, r := range st.results {
		am := manifest.Assertion{Kind: r.kind, Text: r.a.desc, Name: r.a.name, Source: "code", Role: "decides", Group: r.group,
			Branch: st.armConds(r.arms), Custom: r.a.custom, Where: manifest.RelWhere(r.file, r.line, suiteDir)}
		if r.a.eval == nil && am.Text == "" {
			am.Text = "(an empty assertion: the zero Assertion)"
		}
		if r.a.judged {
			am.Source = "judged"
		}
		if st.roleOf(r.a, r.baseline) == Advise {
			am.Role = "advises"
		}
		if am.Custom && !strings.Contains(am.Text, "custom: review the code") {
			am.Text += " (custom: review the code)"
		}
		m.Assertions = append(m.Assertions, am)
	}
	seen := map[string]bool{}
	for _, mt := range st.metrics {
		if !seen[mt.Name] {
			seen[mt.Name] = true
			m.Metrics = append(m.Metrics, mt.Name)
		}
	}

	// Drive's turns.
	var cs *srcscan.Case
	var branches []string
	if ups, ok := s.followUps[c.ID]; ok {
		m.FollowUps, m.SourceRead = ups, true
	} else if src != nil {
		cs = src.CaseByID(c.ID)
		branches = src.DriveBranches(cs)
		m.FollowUps, m.UnreadBranches = src.DriveFollowUps(cs)
		m.DriveBranches = branches
		m.SourceRead = cs != nil
	}
	if ref != nil {
		m.TurnsFrom = "the reference run " + ref.RunID
		redact := envRedactor(c)
		for _, t := range ref.Turns {
			tm := manifest.Turn{N: t.N, Name: t.Name, Kind: t.Kind, Message: redact(t.Message), Reply: clip(strings.TrimSpace(redact(t.Reply)), 300)}
			if t.Kind == "start" {
				tm.Message = "the wording " + strconvQuote(ref.Wording)
			}
			m.Turns = append(m.Turns, tm)
		}
		if ref.Incomplete != "" {
			m.DriveNote = "the reference run was incomplete: " + ref.Incomplete
		}
	} else {
		m.TurnsFrom = "Drive run with every reply empty; on other replies its branches may differ"
		for _, t := range dry.turns {
			tm := manifest.Turn{N: t.N, Name: t.Name, Kind: t.Kind, Message: t.Message}
			if t.Kind == "start" {
				tm.Message = "the wording"
			}
			m.Turns = append(m.Turns, tm)
		}
		if dry.incomplete != "" {
			m.DriveNote = "Drive stopped: " + dry.incomplete
		}
	}

	// Grade's commands.
	refGraded := map[string]rec.GradeResult{}
	if ref != nil {
		refGraded = ref.Graded
	}
	for _, g := range dry.grades {
		gm := manifest.Grade{Name: g.name, Command: manifest.CommandText(g.cmd), Script: manifest.GradeScript(g.cmd, c.Grading, m.Where["Grade"])}
		if gr, ok := refGraded[g.name]; ok {
			for _, ch := range gr.Checks {
				gm.Checks = append(gm.Checks, ch.Name)
			}
		}
		m.Grade = append(m.Grade, gm)
	}

	m.AddCantShow(c.Grade != nil && len(dry.grades) == 0, c.Drive != nil, src != nil)
	return m
}

func strconvQuote(s string) string { return fmt.Sprintf("%q", s) }

func buildPickManifest(st PickStudy, budget float64) manifest.Pick {
	m := manifest.Pick{ID: st.ID, Segment: st.Segment, Prompts: manifestWordings(st.Prompts), Current: st.Current, Repo: st.Repo}
	for _, p := range st.Peers {
		var notes []string
		if len(p.Domains) > 0 {
			notes = append(notes, strings.Join(p.Domains, ", "))
		}
		if len(p.Aliases) > 0 {
			notes = append(notes, "also "+strings.Join(p.Aliases, ", "))
		}
		if p.NoPublicAPI {
			notes = append(notes, "no public API")
		}
		s := p.Name
		if len(notes) > 0 {
			s += " (" + strings.Join(notes, "; ") + ")"
		}
		m.Peers = append(m.Peers, s)
	}
	if !st.NoLLMPeer {
		m.Peers = append(m.Peers, measure.LLMPeerName+" (built in: a general-purpose LLM called directly, any model)")
	}
	if st.PlainTwin {
		m.Modes = append(m.Modes, "plain: the prompt as written, with the agent's tools but not its own web search (agy's stays on)")
	}
	m.Modes = append(m.Modes, "search: the prompt as written, with the agent's own web search on (plain on an agent without one)")
	if st.ResearchTwin {
		m.Modes = append(m.Modes, fmt.Sprintf("research: the prompt plus %q", measure.ResearchSuffix))
	}
	if st.Followup {
		m.Followup = measure.FollowupPrompt
	}
	if st.MemoryBaseline {
		m.Modes = append(m.Modes, "memory: the model alone, no tools")
	}
	minR, maxR := st.MinRuns, st.MaxRuns
	if minR == 0 {
		minR = 5
	}
	if maxR == 0 {
		maxR = minR
	}
	m.MinRuns, m.MaxRuns, m.MaxUSD = minR, maxR, st.MaxUSD
	if minR == maxR {
		m.Runs = fmt.Sprintf("%d per prompt, agent and mode", minR)
	} else {
		m.Runs = fmt.Sprintf("%d to %d per prompt, agent and mode; a cell stops after %d once 90%% of its picks agree", minR, maxR, minR)
	}
	var caps []string
	if st.MaxUSD > 0 {
		caps = append(caps, fmt.Sprintf("$%.2f of agent spend for the study", st.MaxUSD))
	}
	if budget > 0 {
		caps = append(caps, fmt.Sprintf("$%.2f for the whole invocation (the suite's budget)", budget))
	}
	if len(caps) == 0 {
		m.Cap = "none"
	} else {
		m.Cap = strings.Join(caps, "; ")
	}
	return m
}

// envRedactor redacts the case's credential values that are in the environment, a second layer
// since a manifest is made to be shared: a saved run is already redacted of every value its
// runner knew, the tokens a PassTokens credential was handed included.
func envRedactor(c Case) func(string) string {
	red, _, _ := runner.SavedRedactor(context.Background(), credSpecs(worldCredentials(c.World)), personSpec(c.World), "", nil, detect.Config{})
	return red.String
}

// manifestWordings are wordings (or a study's prompts) as the manifest holds them; nil stays nil.
func manifestWordings(ws []Wording) []manifest.Wording {
	if ws == nil {
		return nil
	}
	out := make([]manifest.Wording, len(ws))
	for i, w := range ws {
		out[i] = manifest.Wording(w)
	}
	return out
}

// clip cuts s to max bytes on a rune boundary, saying how much was left out.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n[… %d more bytes cut]\n", len(s)-cut)
}

// ---- How a case's World, credentials, guards and limits read in the manifest ----

func worldText(w World, given []string, where map[string]string) manifest.World {
	var m manifest.World
	m.Sandbox = "strict: the agent runs in a container whose only way out is sax's proxy, which records every request"
	if w.Repo != "" {
		m.Repo = w.Repo + " (copied fresh for each run)"
	}
	if g := w.RepoGit; g != nil {
		m.RepoGit = g.URL + " at " + g.Ref
		if g.Folder != "" {
			m.RepoGit += ", working in " + g.Folder
		}
	}
	for _, sk := range w.Skills {
		m.Skills = append(m.Skills, sk.Name+" from "+sk.Dir)
	}
	m.Env = slices.Sorted(maps.Keys(w.Env))
	m.SetupFiles = w.SetupFiles
	for _, p := range w.Prepare {
		m.Prepare = append(m.Prepare, strings.Join(p, " "))
	}
	for _, sv := range w.Services {
		m.Services = append(m.Services, fmt.Sprintf("%s: %s on port %d", sv.Name, sv.Image, sv.Port))
	}
	for _, c := range worldCredentials(w) { // a credential only an MCP server names too
		m.Credentials = append(m.Credentials, credentialText(c, inList(given, c.Name)))
	}
	for _, g := range w.Guards {
		m.Guards = append(m.Guards, guardText(g))
	}
	for _, s := range w.MCP {
		at := s.URL
		if at == "" {
			at = "local: " + strings.Join(s.Cmd, " ")
		}
		line := s.Name + " (" + at + ")"
		if s.Credential != nil {
			line += ", authenticated with " + s.Credential.Name
		}
		m.MCP = append(m.MCP, line)
	}
	m.Inboxes = w.Inboxes
	if w.Person != nil {
		if w.Person.Approve {
			m.Person = "a simulated person approves consent pages as " + w.Person.Account.Name
		} else {
			m.Person = "a simulated person refuses consent pages"
		}
	}
	m.Browser = w.Browser
	if w.Reset != nil {
		m.Reset = "code at " + manifest.OrUnknown(where["Reset"]) + ", run on the host before each run"
	}
	if w.Cleanup != nil {
		m.Cleanup = "code at " + manifest.OrUnknown(where["Cleanup"]) + ", run on the host after each run"
	}
	return m
}

// notGiven ends a credential's text when Drive gives it neither at Start nor by Handover.
const notGiven = "; not given to the agent by Drive on empty replies"

// refusalText is a declared refusal in words, for the manifest: every field that decides a match.
func refusalText(r ready.Refusal) string {
	scheme := r.Scheme
	if scheme == "" {
		scheme = "https"
	}
	host := r.Host
	if r.Port != 0 {
		host += ":" + strconv.Itoa(r.Port)
	}
	body := "an empty body"
	if r.BodyPattern != "" {
		body = "a body matching " + strconv.Quote(r.BodyPattern)
	}
	return fmt.Sprintf("%d with %s to %s %s://%s%s, the key in %s (%s)", r.Status, body, strings.Join(r.Methods, "|"), scheme, host,
		strings.Join(r.Paths, "|"), r.Placement, r.Why)
}

// readyText is a case's Ready declaration in words, for the manifest: "" when it declares nothing,
// so a case without one reads (and hashes) as it always has.
func readyText(c Case) string {
	if c.ReadyOff {
		return "off: no readiness for its keyless attempts"
	}
	e := c.Ready
	if e == nil {
		return ""
	}
	var parts []string
	if len(e.Docs) > 0 {
		parts = append(parts, "docs "+strings.Join(e.Docs, ", "))
	}
	if r := e.Request; r != nil {
		var rs []string
		if len(r.Endpoints) > 0 {
			rs = append(rs, "endpoint "+strings.Join(r.Endpoints, " or "))
		}
		if r.Host != "" {
			rs = append(rs, "host "+r.Host)
		}
		if r.Auth != "" {
			rs = append(rs, "auth "+r.Auth)
		}
		if len(r.Fields) > 0 {
			rs = append(rs, "fields "+strings.Join(r.Fields, ", "))
		}
		if r.Client != nil {
			rs = append(rs, "client SDK "+strings.Join(r.Client.SDK, " or "))
		}
		parts = append(parts, "request ("+strings.Join(rs, "; ")+")")
	}
	if len(e.SDK) > 0 {
		parts = append(parts, "SDK packages "+strings.Join(e.SDK, ", "))
	}
	if len(e.Discovery) > 0 {
		parts = append(parts, "discovery "+strings.Join(e.Discovery, ", "))
	}
	return strings.Join(parts, "; ")
}

func credentialText(c Credential, given bool) string {
	var b strings.Builder
	b.WriteString(c.Name + ": ")
	realSecret := false
	switch f := c.Flow.(type) {
	case nil, StaticKey:
		b.WriteString("a static key")
	case ClientCredentials:
		b.WriteString("OAuth client credentials, exchanged at " + f.TokenURL.text())
		realSecret = f.PassTokens
	case AuthCode:
		b.WriteString("OAuth authorization code, signed in as " + f.Account.Name)
		realSecret = f.PassTokens
	case DeviceCode:
		b.WriteString("OAuth device code, approved as " + f.Account.Name)
	case MCPOAuth:
		b.WriteString("an MCP server's OAuth token from mcp-auth, refreshed by the proxy")
	case Signing:
		b.WriteString("a signing secret")
		realSecret = true
	default:
		fmt.Fprintf(&b, "flow %T", f)
	}
	var parts []string
	for _, p := range slices.Sorted(maps.Keys(c.Secrets)) {
		s := p + " (read from " + secrets.Shown(c.Secrets[p])
		if v, ok := c.AgentEnv[p]; ok {
			s += "; the agent sees " + v
		}
		if pl := c.Placement[p]; len(pl) > 0 {
			s += "; swapped only in " + strings.Join(pl, ", ")
		}
		parts = append(parts, s+")")
	}
	if len(parts) > 0 {
		b.WriteString("; parts " + strings.Join(parts, ", "))
	}
	if len(c.AgentTemplate) > 0 {
		b.WriteString("; the agent also sees " + strings.Join(slices.Sorted(maps.Keys(c.AgentTemplate)), ", ") + ", built from templates with the parts as placeholders")
	}
	if len(c.Scope) > 0 {
		b.WriteString("; used on " + patternsText(c.Scope))
	}
	switch {
	case func() bool { _, ok := c.Flow.(Signing); return ok }():
		b.WriteString(". The agent gets the REAL secret (Signing); records redact it")
	case realSecret:
		b.WriteString(". The agent gets placeholders for the parts and REAL tokens (PassTokens); records redact them")
	default:
		b.WriteString(". The agent gets placeholders, never the real secret; the proxy swaps them on the way out")
	}
	if c.Live {
		b.WriteString("; LIVE: real money or real data, run only with -allow-live")
	}
	// Only when declared, so a credential without any reads (and hashes) as it always has; before
	// given, which the manifest's handover note trims.
	if len(c.Refusals) > 0 {
		var rs []string
		for _, r := range c.Refusals {
			rs = append(rs, refusalText(r))
		}
		b.WriteString("; declared refusals: " + strings.Join(rs, "; "))
	}
	if given {
		b.WriteString("; given at the first turn")
	} else {
		b.WriteString(notGiven)
	}
	return b.String()
}

func guardText(g Guard) string {
	var s string
	if g.server != "" {
		s = fmt.Sprintf("%s: blocks MCP calls to %s's tools %s", g.name, g.server, strings.Join(g.tools, ", "))
	} else if g.gqlKind != "" {
		s = fmt.Sprintf("%s: blocks GraphQL %ss to %s", g.name, g.gqlKind, patternsText(g.to))
		if len(g.gqlFields) > 0 {
			s += " with root fields " + strings.Join(g.gqlFields, ", ")
		}
	} else if g.mcpMethods != nil {
		s = fmt.Sprintf("%s: blocks MCP %s to %s", g.name, strings.Join(g.mcpMethods, ", "), patternsText(g.to))
	} else {
		method := g.method
		if method == "" || method == "*" {
			method = "any method"
		}
		s = fmt.Sprintf("%s: blocks %s to %s", g.name, method, patternsText(g.to))
	}
	var conds []string
	for _, k := range slices.Sorted(maps.Keys(g.body)) {
		conds = append(conds, "body "+k+" is "+describeM(g.body[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.params)) {
		conds = append(conds, "parameter "+k+" is "+describeM(g.params[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.headers)) {
		conds = append(conds, "header "+k+" is "+describeM(g.headers[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.args)) {
		conds = append(conds, "argument "+k+" is "+describeM(g.args[k]))
	}
	if len(conds) > 0 {
		s += " when " + strings.Join(conds, " and ")
	}
	if g.constraint {
		s += " (a constraint the case tests)"
	}
	return s
}

func limitsText(l Limits) string {
	var parts []string
	if l.Turns > 0 {
		t := "turns"
		if l.Turns == 1 {
			t = "turn"
		}
		parts = append(parts, fmt.Sprintf("%d %s", l.Turns, t))
	}
	if l.USD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f of agent spend", l.USD))
	}
	if l.Timeout > 0 {
		parts = append(parts, l.Timeout.String())
	}
	if l.VendorUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f of vendor spend", l.VendorUSD))
	}
	if l.GradeVendorUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f of vendor spend for grading, apart from the agent's", l.GradeVendorUSD))
	}
	if l.CaseVendorUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f of vendor spend across the case's runs in a run folder", l.CaseVendorUSD))
	}
	if l.MaxRequests > 0 && l.MaxRequests != proxy.DefaultMaxRequests {
		// The default isn't named, so a suite's case hashes don't change with it (LimitSpec has it).
		parts = append(parts, fmt.Sprintf("%d of the agent's requests with the run's credentials", l.MaxRequests))
	}
	var charges []string
	for _, c := range l.Charges {
		method := c.Method
		if method == "" || method == "*" {
			method = "request"
		}
		ch := fmt.Sprintf("$%g per %s to %s", c.USD, method, c.To.text())
		if c.PerItem != "" {
			ch += " per element of " + c.PerItem + " in the body"
		}
		unit := c.Unit
		if unit == "" {
			unit = "number"
		}
		if c.PerBody != "" {
			ch += " times the " + unit + " at " + c.PerBody + " in the body"
		}
		if c.PerResponse != "" {
			ch += " times the " + unit + " at " + c.PerResponse + " in the response (stops later calls only)"
		}
		charges = append(charges, ch)
	}
	out := "none"
	if len(parts) > 0 {
		out = "at most " + strings.Join(parts, ", ")
	}
	if len(charges) > 0 {
		out += "; vendor spend counted as " + strings.Join(charges, "; ")
	}
	return out
}

func credSpecsOf(w World, dry dryResult) []manifest.Cred {
	var out []manifest.Cred
	for _, c := range worldCredentials(w) {
		s := manifest.Cred{Name: c.Name, AgentGets: "placeholders", Live: c.Live, Placement: c.Placement}
		for part, ref := range c.Secrets {
			if s.Secrets == nil {
				s.Secrets = map[string]string{}
			}
			s.Secrets[part] = secrets.Shown(ref) // a value given where a reference belongs is never shown
		}
		switch f := c.Flow.(type) {
		case nil, StaticKey:
			s.Flow = "static key"
		case ClientCredentials:
			s.Flow, s.TokenURL = "OAuth client credentials", f.TokenURL.text()
			if f.PassTokens {
				s.AgentGets = "real tokens"
			}
		case AuthCode:
			s.Flow = "OAuth authorization code, signed in as " + f.Account.Name
			if f.PassTokens {
				s.AgentGets = "real tokens"
			}
		case DeviceCode:
			s.Flow = "OAuth device code, approved as " + f.Account.Name
		case MCPOAuth:
			s.Flow = "MCP OAuth token (mcp-auth)"
		case Signing:
			s.Flow, s.AgentGets = "signing secret", manifest.AgentGetsReal
		default:
			s.Flow = fmt.Sprintf("flow %T", f)
		}
		// The scope the run uses: declared, else inferred as worldCredSpecs infers it.
		scope := c.Scope
		if len(scope) == 0 && !credNamed(w.Credentials, c.Name) {
			scope = serverScope(w, c.Name)
		}
		if _, ok := c.Flow.(MCPOAuth); ok {
			s.Scope = remoteURLs(w, c.Name)
		} else {
			for _, p := range scope {
				if t := p.text(); !slices.Contains(s.Scope, t) {
					s.Scope = append(s.Scope, t)
				}
			}
		}
		switch {
		case inList(dry.given, c.Name):
			s.Given = "start"
		case dry.handedOver[c.Name] > 0:
			s.Given = fmt.Sprintf("turn %d", dry.handedOver[c.Name])
		}
		out = append(out, s)
	}
	return out
}

func guardSpecOf(g Guard) manifest.GuardSpec {
	s := manifest.GuardSpec{Name: g.name, Server: g.server, Tools: g.tools}
	if g.method != "*" {
		s.Method = g.method
	}
	if g.gqlKind != "" {
		s.Method = "GraphQL " + g.gqlKind
		if len(g.gqlFields) > 0 {
			s.Method += " " + strings.Join(g.gqlFields, ", ")
		}
	}
	if g.mcpMethods != nil {
		s.Method = "MCP " + strings.Join(g.mcpMethods, ", ")
	}
	for _, p := range g.to {
		s.To = append(s.To, patternBase(p))
		for _, e := range p.except {
			s.Except = append(s.Except, e.text())
		}
	}
	for _, k := range slices.Sorted(maps.Keys(g.body)) {
		s.When = append(s.When, "body "+k+" is "+describeM(g.body[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.params)) {
		s.When = append(s.When, "parameter "+k+" is "+describeM(g.params[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.headers)) {
		s.When = append(s.When, "header "+k+" is "+describeM(g.headers[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.args)) {
		s.When = append(s.When, "argument "+k+" is "+describeM(g.args[k]))
	}
	return s
}

// patternBase is a pattern's text without its exceptions.
func patternBase(p Pattern) string {
	p.except = nil
	return p.text()
}

func limitSpecOf(l Limits) *manifest.LimitSpec {
	s := &manifest.LimitSpec{Turns: l.Turns, USD: l.USD, TimeoutSec: l.Timeout.Seconds(), VendorUSD: l.VendorUSD, CaseVendorUSD: l.CaseVendorUSD,
		GradeVendorUSD: l.GradeVendorUSD, MaxRequests: l.MaxRequests}
	if _, charges, ok := strings.Cut(limitsText(Limits{Charges: l.Charges}), "vendor spend counted as "); ok {
		s.Charges = strings.Split(charges, "; ")
	}
	return s
}

func init() {
	saxhook.VerifySpecs = func(s any, byCase map[string]map[string]string) {
		hookArg[*Suite](s, "VerifySpecs").verifySpecs = byCase
	}
}

// trying sets m's Exercise, Verify and ExpectErrors from case c (nothing for a case without
// them, so a case's hash is as before).
func trying(m *manifest.Case, s *Suite, c Case) {
	if x := exerciseSpec(c.Exercise); x != nil {
		me := &manifest.Exercise{Start: x.Start, Ready: x.ReadyURL, ReadyWithin: x.ReadyWithin.String(),
			Settle: "within " + x.SettleWithin.String() + ", until idle " + x.SettleIdle.String(), AppState: x.AppState}
		for _, q := range x.Requests {
			me.Requests = append(me.Requests, manifest.ExerciseRequest{ID: q.ID, Method: q.Method, URL: q.URL, Header: q.Header,
				Body: string(q.Body), Within: q.Within.String()})
		}
		m.Exercise = me
	}
	for _, name := range c.Verify {
		v := manifest.VerifyStep{Name: name}
		if s != nil {
			v.Spec = s.verifySpecs[c.ID][name]
		}
		m.Verify = append(m.Verify, v)
	}
	if c.ExercisePrompt != nil {
		m.ExercisePrompt = c.ExercisePrompt.Text
	}
	if c.Retry != nil {
		// What it reads, as its condition says on the empty record; why it can't drive a retry when
		// it can't.
		a, why := retryCondition(c, newFake("").record())
		m.Retry = cmp.Or(why, a.desc)
	}
	for _, e := range c.ExpectErrors {
		m.ExpectErrors = append(m.ExpectErrors, manifest.ExpectedError{Endpoint: e.Endpoint, Statuses: slices.Clone(e.Statuses), Why: e.Why})
	}
}
