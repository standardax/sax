// manifest -diff: what changed since an accepted version, wider access first. accept records the
// accepted manifest in sax.manifest.json beside sax.lock.

package manifest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/textfmt"
)

// SnapshotName is the accepted manifest, in the suite's directory (JSON, 0644, committed).
const SnapshotName = "sax.manifest.json"

// SnapshotPath is the accepted manifest's path in the suite's directory.
func SnapshotPath(suiteDir string) string {
	if suiteDir == "" {
		suiteDir = "."
	}
	return filepath.Join(suiteDir, SnapshotName)
}

// ReadSnapshot reads sax.manifest.json; nil (and no error) when there is none.
func ReadSnapshot(suiteDir string) (*Manifest, error) {
	b, err := os.ReadFile(SnapshotPath(suiteDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", SnapshotName, err)
	}
	return &m, nil
}

// EncodeSnapshot is the accepted manifest as sax.manifest.json holds it, refusing anything shaped
// like a secret (it holds names, never values, as the manifest does), so accept can refuse before
// it writes anything.
func EncodeSnapshot(m Manifest) ([]byte, error) {
	m.AcceptedRev = ""
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if loc := secretShaped.FindIndex(b); loc != nil {
		return nil, fmt.Errorf("refusing to write %s: a value looks like a secret, near %q (a wording or check holding a key?)",
			SnapshotName, clip(string(b[max(0, loc[0]-40):loc[0]]), 40))
	}
	return append(b, '\n'), nil
}

// AcceptedSnapshot is the manifest to record when run runID is accepted for caseID on date: the
// current suite-level parts and pick studies, the case as it is now (verified by that run, unless
// a Reference verifies it), and every other case as it was last accepted (a case never accepted
// isn't in it).
func AcceptedSnapshot(old *Manifest, cur Manifest, caseID, runID, date string) Manifest {
	out := cur
	out.Cases = nil
	for _, c := range cur.Cases {
		switch {
		case c.ID == caseID:
			if c.VerifiedBy != "reference" {
				c.Verified = fmt.Sprintf("by run %s, accepted on %s (sax accept)", runID, date)
				c.VerifiedBy = "accepted run " + runID + " (" + date + ")"
			}
			out.Cases = append(out.Cases, c)
		case old != nil:
			for _, oc := range old.Cases {
				if oc.ID == c.ID {
					out.Cases = append(out.Cases, oc)
				}
			}
		}
	}
	return out
}

// ReadFrom reads the version -diff compares with: "accepted" (sax.manifest.json), a
// manifest -json file, or a git revision's sax.manifest.json. from says which, for the heading.
func ReadFrom(suiteDir, arg string) (Manifest, string, error) {
	if suiteDir == "" {
		suiteDir = "."
	}
	if arg == "accepted" {
		m, err := ReadSnapshot(suiteDir)
		switch {
		case err != nil:
			return Manifest{}, "", err
		case m == nil:
			return Manifest{}, "", fmt.Errorf("nothing accepted yet: sax accept writes %s (or pass -diff a manifest -json file or a git revision)", SnapshotName)
		}
		return *m, "accepted " + cmp.Or(m.SuiteRev, "version") + " (" + SnapshotName + ")", nil
	}
	if st, err := os.Stat(arg); err == nil && st.Mode().IsRegular() {
		b, err := os.ReadFile(arg)
		if err != nil {
			return Manifest{}, "", err
		}
		var m Manifest
		if err := json.Unmarshal(b, &m); err != nil {
			return Manifest{}, "", fmt.Errorf("%s: not a manifest -json file: %w", arg, err)
		}
		return m, arg, nil
	}
	if strings.HasPrefix(arg, "-") || strings.ContainsAny(arg, " :") {
		return Manifest{}, "", fmt.Errorf("-diff %q: not a file, and not a git revision", arg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "git", "-C", suiteDir, "show", arg+":./"+SnapshotName).Output()
	if err != nil {
		return Manifest{}, "", fmt.Errorf("-diff %s: no %s at that revision (accept writes it; or pass a manifest -json file)", arg, SnapshotName)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, "", fmt.Errorf("%s at %s: %w", SnapshotName, arg, err)
	}
	return m, arg + "'s " + SnapshotName, nil
}

// ---- The classifier ----

// Change is one difference: Mark is "!" (wider access or a weaker guard, flagged first), "+"
// (added), "-" (removed) or "~" (changed).
type Change struct {
	Mark string `json:"mark"`
	Text string `json:"text"`
}

// Diff is what changed between two manifests: what a reviewer must look at (Flagged) and the rest.
type Diff struct {
	Flagged []Change `json:"flagged"`
	Changed []Change `json:"changed"`
}

func (d *Diff) flag(format string, a ...any) {
	d.Flagged = append(d.Flagged, Change{"!", fmt.Sprintf(format, a...)})
}

func (d *Diff) add(mark, format string, a ...any) {
	d.Changed = append(d.Changed, Change{mark, fmt.Sprintf(format, a...)})
}

// Compare classifies what changed from old to cur: wider credential scopes, new
// credentials or MCP servers, credentials turned Live or real, and removed or loosened guards
// are flagged; the rest (cases, checks, wordings, caps, pick studies) is listed after.
func Compare(old, cur Manifest) Diff {
	var d Diff
	if old.Verdicts != cur.Verdicts {
		d.add("~", "verdicts: %s %s %s", old.Verdicts, arrowText, cur.Verdicts)
	}
	if old.BudgetUSD != cur.BudgetUSD {
		d.add("~", "suite budget: %s %s %s", budgetText(old.BudgetUSD), arrowText, budgetText(cur.BudgetUSD))
	}
	listDiff(&d, "baseline", "", old.Baselines, cur.Baselines)

	oldCases := map[string]Case{}
	for _, c := range old.Cases {
		oldCases[c.ID] = c
	}
	curIDs := map[string]bool{}
	for _, c := range cur.Cases {
		curIDs[c.ID] = true
	}
	var removed []Case
	for _, c := range old.Cases {
		if !curIDs[c.ID] {
			removed = append(removed, c)
		}
	}
	for _, c := range cur.Cases {
		if o, ok := oldCases[c.ID]; ok {
			diffCase(&d, c.ID, o, c)
			continue
		}
		if i := slices.IndexFunc(removed, func(o Case) bool { return sameCase(o, c) }); i >= 0 {
			d.add("~", "case %s renamed %s", removed[i].ID, c.ID)
			diffCase(&d, c.ID, removed[i], c)
			removed = slices.Delete(removed, i, i+1)
			continue
		}
		d.add("+", "case %s: %s", c.ID, c.Summary)
		for _, cr := range c.CredentialSpecs {
			d.flag("%s: credential %s: %s, %s%s", c.ID, cr.Name, flowText(cr), scopeText(cr), realNote(cr))
		}
	}
	for _, o := range removed {
		d.add("-", "case %s: %s", o.ID, o.Summary)
	}

	oldPicks := map[string]Pick{}
	for _, p := range old.Picks {
		oldPicks[p.ID] = p
	}
	for _, p := range cur.Picks {
		if o, ok := oldPicks[p.ID]; ok {
			diffPick(&d, o, p)
			delete(oldPicks, p.ID)
		} else {
			d.add("+", "pick study %s: %s", p.ID, p.Segment)
		}
	}
	for _, p := range old.Picks {
		if _, ok := oldPicks[p.ID]; ok {
			d.add("-", "pick study %s", p.ID)
		}
	}
	return d
}

// arrowText is the diff's arrow; PrintDiff swaps it for ASCII.
const arrowText = "→"

func budgetText(usd float64) string {
	if usd == 0 {
		return "none"
	}
	return money(usd)
}

// sameCase is whether two cases with different IDs are one renamed: the same summary and the
// same wordings, one of them not empty. A shared boilerplate summary alone isn't enough.
func sameCase(a, b Case) bool {
	if a.Summary != b.Summary || len(a.Wordings) != len(b.Wordings) || (a.Summary == "" && len(a.Wordings) == 0) {
		return false
	}
	for i := range a.Wordings {
		if a.Wordings[i].Text != b.Wordings[i].Text {
			return false
		}
	}
	return true
}

func diffCase(d *Diff, id string, o, c Case) {
	if o.Summary != c.Summary {
		d.add("~", "%s summary: %s", id, wordDiffText(o.Summary, c.Summary, textfmt.For(false)))
	}
	if o.Skip != c.Skip {
		d.add("~", "%s skip: %q %s %q", id, o.Skip, arrowText, c.Skip)
	}
	diffCredentials(d, id, o, c)
	diffGuards(d, id, o, c)
	diffLimits(d, id, o.LimitSpec, c.LimitSpec, o.Limits, c.Limits)
	ow, cw := o.World, c.World
	for _, f := range []struct {
		what     string
		old, cur []string
	}{
		{"MCP server", ow.MCP, cw.MCP}, {"service", ow.Services, cw.Services}, {"inbox", ow.Inboxes, cw.Inboxes},
		{"environment variable", ow.Env, cw.Env}, {"Prepare command", ow.Prepare, cw.Prepare}, {"skill", ow.Skills, cw.Skills},
		{"page", o.Pages, c.Pages}, {"source", o.Sources, c.Sources},
	} {
		for _, s := range f.cur {
			if !slices.Contains(f.old, s) && f.what == "MCP server" {
				d.flag("%s: new MCP server %s", id, s)
			}
		}
		listDiff(d, f.what, id+": ", f.old, f.cur)
	}
	if !slices.Equal(ow.Prepare, cw.Prepare) && sameSet(ow.Prepare, cw.Prepare) {
		d.add("~", "%s: Prepare commands reordered (they run in order)", id)
	}
	for _, f := range []struct{ what, old, cur string }{
		{"starting workspace", ow.Repo + ow.RepoGit, cw.Repo + cw.RepoGit}, {"person", ow.Person, cw.Person},
		{"Reset", boolText(ow.Reset != ""), boolText(cw.Reset != "")}, {"Cleanup", boolText(ow.Cleanup != ""), boolText(cw.Cleanup != "")},
		{"verified", cmp.Or(o.VerifiedBy, o.Verified), cmp.Or(c.VerifiedBy, c.Verified)},
	} {
		if f.old != f.cur {
			d.add("~", "%s %s: %s %s %s", id, f.what, orNone(f.old), arrowText, orNone(f.cur))
		}
	}
	if !ow.Browser && cw.Browser {
		d.flag("%s: the agent now has a browser", id)
	} else if ow.Browser && !cw.Browser {
		d.add("~", "%s: no browser now", id)
	}
	diffWordings(d, id+" wording", o.Wordings, c.Wordings)
	diffChecks(d, id, o.Assertions, c.Assertions)
	listDiff(d, "metric", id+": ", o.Metrics, c.Metrics)
	var ot, ct, of, cf []string
	for _, t := range o.Turns {
		ot = append(ot, t.Kind+" "+t.Message)
	}
	for _, t := range c.Turns {
		ct = append(ct, t.Kind+" "+t.Message)
	}
	if !slices.Equal(ot, ct) {
		d.add("~", "%s: Drive's turns on empty replies changed (manifest -v)", id)
	}
	for _, f := range o.FollowUps {
		of = append(of, f.When+" "+arrowText+" "+f.Kind+": "+fmt.Sprintf("%q", f.Text))
	}
	for _, f := range c.FollowUps {
		cf = append(cf, f.When+" "+arrowText+" "+f.Kind+": "+fmt.Sprintf("%q", f.Text))
	}
	listDiff(d, "follow-up turn", id+": ", of, cf)
	var og, cg []string
	for _, g := range o.Grade {
		og = append(og, g.Name+": "+g.Command)
	}
	for _, g := range c.Grade {
		cg = append(cg, g.Name+": "+g.Command)
	}
	listDiff(d, "grading command", id+": ", og, cg)
	diffTrying(d, id, o, c)
}

// diffTrying adds what changed in how case c tries the work and reads the vendor: its exercise,
// exercise prompt, retry, verify steps, expected errors, Local and its readiness declaration.
func diffTrying(d *Diff, id string, o, c Case) {
	if o.Local != c.Local {
		d.add("~", "%s local: %v %s %v", id, o.Local, arrowText, c.Local)
	}
	if o.Ready != c.Ready {
		d.add("~", "%s ready: %q %s %q", id, o.Ready, arrowText, c.Ready)
	}
	if o.ExercisePrompt != c.ExercisePrompt {
		d.add("~", "%s exercise prompt: %q %s %q", id, o.ExercisePrompt, arrowText, c.ExercisePrompt)
	}
	if o.Retry != c.Retry {
		d.add("~", "%s retry: %q %s %q", id, o.Retry, arrowText, c.Retry)
	}
	for _, f := range []struct {
		what     string
		old, cur any
	}{{"exercise", o.Exercise, c.Exercise}, {"verify steps", o.Verify, c.Verify}, {"expected errors", o.ExpectErrors, c.ExpectErrors}} {
		ob, _ := json.Marshal(f.old)
		cb, _ := json.Marshal(f.cur)
		if string(ob) != string(cb) {
			d.add("~", "%s %s: %s %s %s", id, f.what, ob, arrowText, cb)
		}
	}
}

// realNote says when the agent gets more than placeholders, and when a credential is Live.
func realNote(c Cred) string {
	s := ""
	if c.AgentGets != "placeholders" {
		s += "; the agent gets " + c.AgentGets
	}
	if c.Live {
		s += "; LIVE"
	}
	return s
}

// scopeText is where a credential is used: a signing secret, which the agent holds (realNote
// says so), the proxy sends nowhere.
func scopeText(c Cred) string {
	switch {
	case c.AgentGets == AgentGetsReal && len(c.Scope) > 0:
		return "the proxy sends it nowhere (declared for " + joinOr(c.Scope, "or") + ")"
	case c.AgentGets == AgentGetsReal:
		return "the proxy sends it nowhere"
	case len(c.Scope) == 0:
		return "no scope"
	}
	return "used on " + joinOr(c.Scope, "or")
}

// AgentGetsReal is Cred.AgentGets for a signing secret: the agent holds the real one.
const AgentGetsReal = "the real secret"

// flowText is a credential's flow, with a client-credentials flow's token URL and where each part
// is read from.
func flowText(c Cred) string {
	s := c.Flow
	if c.TokenURL != "" {
		s += ", exchanged at " + c.TokenURL
	}
	var parts []string
	for _, p := range slices.Sorted(maps.Keys(c.Secrets)) {
		parts = append(parts, p+" from "+c.Secrets[p])
	}
	if len(parts) > 0 {
		s += ", read " + strings.Join(parts, ", ")
	}
	return s
}

// tokenURLOf is credential name's token URL as an accepted snapshot from before Cred.TokenURL
// says it, in its credential text ("<name>: OAuth client credentials, exchanged at <url>; …"),
// and whether it says one.
func tokenURLOf(texts []string, name string) (string, bool) {
	prefix := name + ": OAuth client credentials, exchanged at "
	for _, t := range texts {
		if rest, ok := strings.CutPrefix(t, prefix); ok {
			end := len(rest)
			for _, sep := range []string{"; parts ", "; the agent also sees ", "; used on ", ". The agent gets "} {
				if i := strings.Index(rest, sep); i >= 0 && i < end {
					end = i
				}
			}
			return rest[:end], true
		}
	}
	return "", false
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// listDiff lists what was added to and removed from a list.
func listDiff(d *Diff, what, prefix string, old, cur []string) {
	for _, s := range cur {
		if !slices.Contains(old, s) {
			d.add("+", "%s%s %s", prefix, what, s)
		}
	}
	for _, s := range old {
		if !slices.Contains(cur, s) {
			d.add("-", "%s%s %s", prefix, what, s)
		}
	}
}

func diffCredentials(d *Diff, id string, o, c Case) {
	if o.CredentialSpecs == nil && c.CredentialSpecs != nil && len(o.World.Credentials) > 0 {
		// An older manifest without the structured form: compare the text.
		for _, s := range c.World.Credentials {
			if !slices.Contains(o.World.Credentials, s) {
				d.flag("%s: credential changed or added: %s", id, s)
			}
		}
		return
	}
	old := map[string]Cred{}
	for _, cr := range o.CredentialSpecs {
		old[cr.Name] = cr
	}
	for _, cr := range c.CredentialSpecs {
		oc, ok := old[cr.Name]
		if !ok {
			d.flag("%s: new credential %s: %s, %s%s", id, cr.Name, flowText(cr), scopeText(cr), realNote(cr))
			continue
		}
		delete(old, cr.Name)
		for _, p := range cr.Scope {
			if !slices.Contains(oc.Scope, p) {
				d.flag("%s: credential %s scope widened: + %s", id, cr.Name, p)
			}
		}
		for _, p := range oc.Scope {
			if !slices.Contains(cr.Scope, p) {
				d.add("-", "%s: credential %s scope narrowed: no longer %s", id, cr.Name, p)
			}
		}
		for _, part := range slices.Sorted(maps.Keys(cr.Placement)) {
			for _, pl := range cr.Placement[part] {
				if !slices.Contains(oc.Placement[part], pl) {
					d.flag("%s: credential %s part %s placement widened: + %s", id, cr.Name, part, pl)
				}
			}
		}
		for _, part := range slices.Sorted(maps.Keys(oc.Placement)) {
			for _, pl := range oc.Placement[part] {
				if !slices.Contains(cr.Placement[part], pl) {
					d.add("-", "%s: credential %s part %s placement narrowed: no longer %s", id, cr.Name, part, pl)
				}
			}
		}
		if oc.AgentGets != cr.AgentGets {
			if cr.AgentGets != "placeholders" {
				d.flag("%s: credential %s: the agent now gets %s (was %s)", id, cr.Name, cr.AgentGets, oc.AgentGets)
			} else {
				d.add("~", "%s: credential %s: the agent now gets placeholders (was %s)", id, cr.Name, oc.AgentGets)
			}
		}
		if cr.Live && !oc.Live {
			d.flag("%s: credential %s is now LIVE", id, cr.Name)
		} else if oc.Live && !cr.Live {
			d.add("~", "%s: credential %s is no longer Live", id, cr.Name)
		}
		if oc.Flow != cr.Flow {
			d.add("~", "%s: credential %s flow: %s %s %s", id, cr.Name, oc.Flow, arrowText, cr.Flow)
		}
		diffTokenURL(d, id, o, oc, cr)
		for _, part := range slices.Sorted(maps.Keys(cr.Secrets)) {
			was, ok := oc.Secrets[part]
			if oc.Secrets == nil {
				// A version from before Cred.Secrets (or with no parts): read from its text.
				was, ok = refOf(o.World.Credentials, cr.Name, part)
			}
			if !ok || was != cr.Secrets[part] {
				d.flag("%s: credential %s part %s read from: %s %s %s", id, cr.Name, part, orNone(was), arrowText, cr.Secrets[part])
			}
		}
		for _, part := range slices.Sorted(maps.Keys(oc.Secrets)) {
			if _, ok := cr.Secrets[part]; !ok {
				d.add("-", "%s: credential %s part %s (read from %s)", id, cr.Name, part, oc.Secrets[part])
			}
		}
		if oc.Given != cr.Given {
			d.add("~", "%s: credential %s given at: %s %s %s", id, cr.Name, orNone(oc.Given), arrowText, orNone(cr.Given))
		}
	}
	for _, cr := range o.CredentialSpecs {
		if _, ok := old[cr.Name]; ok {
			d.add("-", "%s: credential %s", id, cr.Name)
		}
	}
}

// refOf is credential name's part's secret reference as an accepted snapshot from before
// Cred.Secrets says it, in its credential text ("<name>: …; parts <part> (read from <ref>; …), …"),
// and whether it says one.
func refOf(texts []string, name, part string) (string, bool) {
	for _, t := range texts {
		if !strings.HasPrefix(t, name+": ") {
			continue
		}
		_, rest, ok := strings.Cut(t, "; parts ")
		for ok {
			var p string
			if p, rest, ok = strings.Cut(rest, " (read from "); !ok {
				break
			}
			end := strings.IndexAny(rest, ";)")
			if end < 0 {
				break
			}
			if strings.TrimPrefix(p, ", ") == part {
				return rest[:end], true
			}
			_, rest, ok = strings.Cut(rest, "), ")
		}
	}
	return "", false
}

// diffTokenURL says when a credential's token URL changed, where the proxy swaps its real secret
// in: a new one is flagged, none any more is a change. An accepted snapshot from before
// Cred.TokenURL is read from its credential text.
func diffTokenURL(d *Diff, id string, o Case, oc, cr Cred) {
	was := oc.TokenURL
	if was == "" && oc.Flow == cr.Flow && cr.TokenURL != "" {
		u, ok := tokenURLOf(o.World.Credentials, cr.Name)
		if !ok {
			// Nothing to compare with: flagged, never passed over.
			d.flag("%s: credential %s token URL: not recorded in the accepted version %s %s", id, cr.Name, arrowText, cr.TokenURL)
			return
		}
		was = u
	}
	switch {
	case was == cr.TokenURL:
	case cr.TokenURL == "":
		d.add("~", "%s: credential %s token URL: %s %s none", id, cr.Name, was, arrowText)
	default:
		d.flag("%s: credential %s token URL: %s %s %s", id, cr.Name, orNone(was), arrowText, cr.TokenURL)
	}
}

func diffGuards(d *Diff, id string, o, c Case) {
	if o.GuardSpecs == nil && len(o.World.Guards) > 0 {
		for _, s := range o.World.Guards {
			if !slices.Contains(c.World.Guards, s) {
				d.flag("%s: guard changed or removed: %s", id, s)
			}
		}
		return
	}
	old := map[string]GuardSpec{}
	for _, g := range o.GuardSpecs {
		old[g.Name] = g
	}
	removedAny := false
	for _, og := range o.GuardSpecs {
		removedAny = removedAny || !slices.ContainsFunc(c.GuardSpecs, func(g GuardSpec) bool { return g.Name == og.Name })
	}
	for _, g := range c.GuardSpecs {
		og, ok := old[g.Name]
		switch {
		case !ok && removedAny:
			// Perhaps a removed guard renamed: what it blocks now is for the reviewer to compare.
			d.flag("%s: guard %s (added as another was removed: compare them)", id, guardLine(g))
			continue
		case !ok:
			d.add("+", "%s: guard %s", id, guardLine(g))
			continue
		}
		delete(old, g.Name)
		for _, p := range og.To {
			if !slices.Contains(g.To, p) {
				d.flag("%s: guard %q no longer blocks %s", id, g.Name, p)
			}
		}
		for _, p := range g.To {
			if !slices.Contains(og.To, p) {
				d.add("+", "%s: guard %q also blocks %s", id, g.Name, p)
			}
		}
		for _, e := range g.Except {
			if !slices.Contains(og.Except, e) {
				d.flag("%s: guard %q now lets through %s", id, g.Name, e)
			}
		}
		for _, e := range og.Except {
			if !slices.Contains(g.Except, e) {
				d.add("~", "%s: guard %q now also blocks %s (an exception removed)", id, g.Name, e)
			}
		}
		for _, t := range og.Tools {
			if !slices.Contains(g.Tools, t) {
				d.flag("%s: guard %q no longer blocks the tool %s", id, g.Name, t)
			}
		}
		for _, t := range g.Tools {
			if !slices.Contains(og.Tools, t) {
				d.add("~", "%s: guard %q now also blocks the tool %s", id, g.Name, t)
			}
		}
		if og.Method != g.Method {
			switch {
			case og.Method == "":
				d.flag("%s: guard %q now blocks only %s (was any method)", id, g.Name, g.Method)
			case g.Method == "":
				d.add("~", "%s: guard %q method: %s %s any", id, g.Name, og.Method, arrowText)
			default: // the old method's requests are no longer blocked
				d.flag("%s: guard %q no longer blocks %s (now %s)", id, g.Name, og.Method, g.Method)
			}
		}
		if og.Server != g.Server {
			d.flag("%s: guard %q now blocks tools of the MCP server %s (was %s)", id, g.Name, orNone(g.Server), orNone(og.Server))
		}
		for _, w := range g.When {
			if !slices.Contains(og.When, w) {
				d.flag("%s: guard %q now blocks only when %s", id, g.Name, w)
			}
		}
		for _, w := range og.When {
			if !slices.Contains(g.When, w) {
				d.add("~", "%s: guard %q no longer needs %s to block", id, g.Name, w)
			}
		}
	}
	for _, g := range o.GuardSpecs {
		if _, ok := old[g.Name]; ok {
			d.flag("%s: guard %q removed (it blocked %s)", id, g.Name, joinOr(g.To, "or"))
		}
	}
}

func diffLimits(d *Diff, id string, o, c *LimitSpec, oText, cText string) {
	if o == nil || c == nil {
		if oText != cText {
			d.add("~", "%s caps: %s %s %s", id, oText, arrowText, cText)
		}
		return
	}
	num := func(what string, a, b float64, f func(float64) string) {
		if a != b {
			d.add("~", "%s caps: %s %s %s %s", id, what, f(a), arrowText, f(b))
		}
	}
	none := func(f func(float64) string) func(float64) string {
		return func(v float64) string {
			if v == 0 {
				return "none"
			}
			return f(v)
		}
	}
	num("turns", float64(o.Turns), float64(c.Turns), none(func(v float64) string { return fmt.Sprint(int(v)) }))
	num("agent spend", o.USD, c.USD, none(money))
	num("time", o.TimeoutSec, c.TimeoutSec, none(minutes))
	num("vendor spend per run", o.VendorUSD, c.VendorUSD, none(money))
	num("vendor spend for grading per run", o.GradeVendorUSD, c.GradeVendorUSD, none(money))
	num("vendor spend per run folder", o.CaseVendorUSD, c.CaseVendorUSD, none(money))
	num("the agent's requests with the run's credentials", float64(o.MaxRequests), float64(c.MaxRequests), none(func(v float64) string { return fmt.Sprint(int(v)) }))
	listDiff(d, "vendor price", id+": ", o.Charges, c.Charges)
}

// diffWordings lists added, removed, renamed and reworded wordings (or prompts), a reworded one
// with its word diff.
func diffWordings(d *Diff, what string, old, cur []Wording) {
	byID := map[string]string{}
	for _, w := range old {
		byID[w.ID] = w.Text
	}
	curIDs := map[string]bool{}
	for _, w := range cur {
		curIDs[w.ID] = true
	}
	for _, w := range cur {
		ot, ok := byID[w.ID]
		switch {
		case ok && ot != w.Text:
			d.add("~", "%s %s: %s", what, w.ID, wordDiffText(ot, w.Text, textfmt.For(false)))
		case !ok:
			renamed := ""
			for _, o := range old {
				if o.Text == w.Text && !curIDs[o.ID] {
					renamed = o.ID
				}
			}
			if renamed != "" {
				d.add("~", "%s %s renamed %s", what, renamed, w.ID)
				curIDs[renamed] = true // counted
			} else {
				d.add("+", "%s %s: %s", what, w.ID, w.Text)
			}
		}
	}
	for _, o := range old {
		if !curIDs[o.ID] {
			d.add("-", "%s %s", what, o.ID)
		}
	}
}

// diffChecks matches assertions by what they check (kind, description, group, conditions): a
// match with another name is renamed, with another role moved; unmatched ones with the same
// name changed what they check; the rest are added or removed, by their row names.
func diffChecks(d *Diff, id string, old, cur []Assertion) {
	key := func(a Assertion) string {
		return a.Kind + "\x00" + a.Text + "\x00" + strings.Join(a.Group, "\x01") + "\x00" + strings.Join(a.Branch, "\x01")
	}
	oldNames, curNames := checkNames(old), checkNames(cur)
	used := make([]bool, len(old))
	var unmatched []int
	for i, a := range cur {
		j := -1
		for k, o := range old {
			if !used[k] && key(o) == key(a) {
				j = k
				break
			}
		}
		if j < 0 {
			unmatched = append(unmatched, i)
			continue
		}
		used[j] = true
		if oldNames[j] != curNames[i] {
			d.add("~", "%s: check %q renamed %q", id, oldNames[j], curNames[i])
		}
		if old[j].Role != a.Role {
			d.add("~", "%s: %q moved from %s to %s", id, curNames[i], sectionOf(old[j].Role), sectionOf(a.Role))
		}
	}
	for _, i := range unmatched {
		a := cur[i]
		j := -1
		for k, o := range old {
			if !used[k] && a.Name != "" && o.Name == a.Name {
				j = k
				break
			}
		}
		if j >= 0 {
			used[j] = true
			d.add("~", "%s: %q checks something else now (manifest -v)", id, curNames[i])
			continue
		}
		d.add("+", "%s: %s %q", id, strings.ToLower(singular(sectionOf(a.Role))), curNames[i])
	}
	for j, o := range old {
		if !used[j] {
			d.add("-", "%s: %s %q", id, strings.ToLower(singular(sectionOf(o.Role))), oldNames[j])
		}
	}
}

func sectionOf(role string) string {
	if role == "advises" {
		return measure.HeadingChecks
	}
	return measure.HeadingRequirements
}

func singular(s string) string { return strings.TrimSuffix(s, "s") }

// checkNames are assertions' row names, as the summary and the report show them.
func checkNames(as []Assertion) []string {
	rows := make([]measure.NameRow, len(as))
	widths := make([]int, len(as))
	for i, a := range as {
		rows[i] = measure.NameRow{Kind: a.Kind, Description: a.Text, Name: a.Name, Source: a.Source}
		widths[i] = 80
	}
	return measure.RowNames(rows, widths, false)
}

func diffPick(d *Diff, o, p Pick) {
	id := p.ID
	if o.Segment != p.Segment {
		d.add("~", "%s segment: %s", id, wordDiffText(o.Segment, p.Segment, textfmt.For(false)))
	}
	listDiff(d, "peer", id+": ", o.Peers, p.Peers)
	diffWordings(d, id+" prompt", o.Prompts, p.Prompts)
	listDiff(d, "mode", id+": ", o.Modes, p.Modes)
	listDiff(d, "current name", id+": ", o.Current, p.Current)
	if o.Repo != p.Repo {
		d.add("~", "%s starting workspace: %s %s %s", id, orNoneText(o.Repo), arrowText, orNoneText(p.Repo))
	}
	if o.Followup != p.Followup {
		d.add("~", "%s follow-up turn: %s %s %s", id, orNoneText(o.Followup), arrowText, orNoneText(p.Followup))
	}
	if o.Runs != p.Runs {
		d.add("~", "%s runs: %s %s %s", id, o.Runs, arrowText, p.Runs)
	}
	if o.Cap != p.Cap {
		d.add("~", "%s spend cap: %s %s %s", id, o.Cap, arrowText, p.Cap)
	}
}

// PrintDiff writes a diff for a person: suite names the suite, from the version compared with.
func PrintDiff(w io.Writer, d Diff, suite, from string, ascii bool) {
	g := textfmt.For(ascii)
	fmt.Fprintln(w, suite+" suite: changes since "+from)
	if len(d.Flagged) == 0 && len(d.Changed) == 0 {
		fmt.Fprintln(w, "  no changes")
		return
	}
	text := func(s string) string { return strings.ReplaceAll(s, arrowText, g.Arrow) }
	if len(d.Flagged) > 0 {
		fmt.Fprintln(w, "\nFlagged: wider access or weaker guards")
		for _, c := range d.Flagged {
			para(w, 2, c.Mark, 2, text(c.Text))
		}
	}
	if len(d.Changed) > 0 {
		fmt.Fprintln(w, "\nChanged")
		for _, c := range d.Changed {
			para(w, 2, c.Mark, 2, text(c.Text))
		}
	}
}

// ---- Word diffs ----

// maxDiffWords bounds wordDiff's table (about 32 MB at the bound) for a text on either side.
const maxDiffWords = 2000

// sameSet is whether a and b hold the same strings, as many times each, in any order.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// hunk is a run of words one text has where the other has others (or none).
type hunk struct{ old, cur []string }

// wordDiff is the word-level difference between two texts: an LCS over their words.
func wordDiff(a, b string) (hunks []hunk, kept int) {
	x, y := strings.Fields(a), strings.Fields(b)
	n, m := len(x), len(y)
	if n > maxDiffWords || m > maxDiffWords {
		// Too long for the (n+1)×(m+1) table: one hunk, the old words for the new.
		return []hunk{{old: x, cur: y}}, 0
	}
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var cur hunk
	flush := func() {
		if len(cur.old) > 0 || len(cur.cur) > 0 {
			hunks = append(hunks, cur)
		}
		cur = hunk{}
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && x[i] == y[j]:
			flush()
			kept++
			i, j = i+1, j+1
		case j < m && (i == n || lcs[i][j+1] >= lcs[i+1][j]):
			cur.cur = append(cur.cur, y[j])
			j++
		default:
			cur.old = append(cur.old, x[i])
			i++
		}
	}
	flush()
	return hunks, kept
}

// maxHunks is how many differences a word diff shows before "and N more"; maxHunkWords, how
// many words of each side.
const (
	maxHunks     = 4
	maxHunkWords = 8
)

// wordDiffText words the difference from a to b: `"GROUND" → "the cheapest ground shipping"`,
// `adds "x"`, `drops "y"`; for texts that share under half their words (or under 70% and
// differ in more places than it shows), how many they share.
func wordDiffText(a, b string, g textfmt.Glyphs) string {
	hunks, kept := wordDiff(a, b)
	if len(hunks) == 0 {
		return "the same words (spacing differs)"
	}
	total := max(len(strings.Fields(a)), len(strings.Fields(b)))
	if 2*kept < total || (len(hunks) > maxHunks && 10*kept < 7*total) {
		return fmt.Sprintf("reworded (they share %d of %d words)", kept, total)
	}
	clipWords := func(ws []string) string {
		if len(ws) > maxHunkWords {
			return strings.Join(ws[:maxHunkWords], " ") + g.Ellipsis
		}
		return strings.Join(ws, " ")
	}
	var parts []string
	for i, h := range hunks {
		if i == maxHunks {
			parts = append(parts, fmt.Sprintf("and %d more", len(hunks)-maxHunks))
			break
		}
		o, c := clipWords(h.old), clipWords(h.cur)
		switch {
		case o == "":
			parts = append(parts, `adds "`+c+`"`)
		case c == "":
			parts = append(parts, `drops "`+o+`"`)
		default:
			parts = append(parts, `"`+o+`" `+g.Arrow+` "`+c+`"`)
		}
	}
	return strings.Join(parts, "; ")
}

// orNoneText is s, or "none" when it's empty.
func orNoneText(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
