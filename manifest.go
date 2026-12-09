package sax

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/srcscan"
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
		Exclusive: c.Exclusive, Wordings: manifestWordings(c.Wordings), Where: map[string]string{}}
	for name, f := range map[string]any{"Drive": c.Drive, "Check": c.Check, "Grade": c.Grade, "Reset": c.World.Reset, "Cleanup": c.World.Cleanup} {
		if at := funcWhere(f, suiteDir); at != "" {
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
	m.CredentialSpecs = credSpecsOf(worldCredentials(c.World), dry)
	for _, g := range c.World.Guards {
		m.GuardSpecs = append(m.GuardSpecs, guardSpecOf(g))
	}
	m.LimitSpec = limitSpecOf(c.Limits)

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
			Branch: st.armConds(r.arms), Custom: r.a.custom, Where: relWhere(r.file, r.line, suiteDir)}
		if r.a.eval == nil && am.Text == "" {
			am.Text = "(an empty assertion: the zero Assertion)"
		}
		if r.a.judged {
			am.Source = "judged"
		}
		if st.roleOf(r.a) == Advise {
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
	if src != nil {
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
		gm := manifest.Grade{Name: g.name, Command: commandText(g.cmd), Script: gradeScript(g.cmd, c, m.Where["Grade"])}
		if gr, ok := refGraded[g.name]; ok {
			for _, ch := range gr.Checks {
				gm.Checks = append(gm.Checks, ch.Name)
			}
		}
		m.Grade = append(m.Grade, gm)
	}

	// What it can't show.
	for _, a := range m.Assertions {
		if a.Custom {
			at := ""
			if a.Where != "" {
				at = ", asserted at " + a.Where
			}
			m.CantShow = append(m.CantShow, "custom code: "+a.Text+at)
		}
	}
	for _, g := range m.Grade {
		reported := "the checks it reports"
		if len(g.Checks) > 0 {
			reported = "the checks it reported (" + strings.Join(g.Checks, ", ") + ")"
		}
		m.CantShow = append(m.CantShow, fmt.Sprintf("grading command %q: what it checks beyond %s; its source is %s", g.Name, reported, g.Script))
	}
	if c.Grade != nil && len(dry.grades) == 0 {
		m.CantShow = append(m.CantShow, "Grade's commands: it ran none when Drive's replies were empty; its code is at "+orUnknown(m.Where["Grade"]))
	}
	switch {
	case c.Drive == nil:
	case src == nil:
		m.CantShow = append(m.CantShow, "Drive's other branches: the suite's source wasn't read, so turns Drive takes on other replies aren't shown; its code is at "+orUnknown(m.Where["Drive"]))
	case cs == nil:
		m.CantShow = append(m.CantShow, "Drive's other branches: the case's literal wasn't found in the suite's source, so turns Drive takes on other replies aren't shown; its code is at "+orUnknown(m.Where["Drive"]))
	case len(branches) > 0:
		m.CantShow = append(m.CantShow, "Drive's other branches: it branches at "+strings.Join(branches, ", ")+"; turns it takes on other replies aren't shown")
	}
	for _, name := range []string{"Reset", "Cleanup"} {
		if at := m.Where[name]; at != "" {
			m.CantShow = append(m.CantShow, fmt.Sprintf("what %s does (code run on the host, outside the sandbox): %s", name, at))
		}
	}
	return m
}

func orUnknown(s string) string {
	if s == "" {
		return "an unknown place"
	}
	return s
}

func strconvQuote(s string) string { return fmt.Sprintf("%q", s) }

// funcWhere is where a function (a literal or a named one) is defined, relative to the suite.
func funcWhere(f any, suiteDir string) string {
	v := reflect.ValueOf(f)
	if !v.IsValid() || v.Kind() != reflect.Func || v.IsNil() {
		return ""
	}
	fn := runtime.FuncForPC(v.Pointer())
	if fn == nil {
		return ""
	}
	file, line := fn.FileLine(fn.Entry())
	return relWhere(file, line, suiteDir)
}

func relWhere(file string, line int, suiteDir string) string {
	if file == "" {
		return ""
	}
	if abs, err := filepath.Abs(suiteDir); err == nil {
		if rel, err := filepath.Rel(abs, file); err == nil && !strings.HasPrefix(rel, "..") {
			file = rel
		}
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(file), line)
}

// commandText shows a command: argv joined, with an inline script (bash -c) by its size.
func commandText(cmd []string) string {
	for i, a := range cmd {
		if (a == "-c" || a == "-lc") && i+1 < len(cmd) && strings.Contains(cmd[i+1], "\n") {
			lines := strings.Count(strings.TrimSpace(cmd[i+1]), "\n") + 1
			return strings.Join(cmd[:i+1], " ") + fmt.Sprintf(" <an inline script of %d lines>", lines) + tailArgs(cmd[i+2:])
		}
	}
	return strings.Join(cmd, " ")
}

func tailArgs(a []string) string {
	if len(a) == 0 {
		return ""
	}
	return " " + strings.Join(a, " ")
}

// gradeScript is where a grading command's source is: a file under the case's Grading (named as
// /grading/... in the command), else inline in Grade.
func gradeScript(cmd []string, c Case, gradeAt string) string {
	for _, a := range cmd {
		if strings.HasPrefix(a, "/grading/") && c.Grading != "" {
			return filepath.ToSlash(filepath.Join(c.Grading, strings.TrimPrefix(a, "/grading/")))
		}
		if strings.HasPrefix(a, "/reference-lib/") {
			return "the suite's ReferenceLib: " + strings.TrimPrefix(a, "/reference-lib/")
		}
	}
	return "inline in Grade, at " + orUnknown(gradeAt)
}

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
