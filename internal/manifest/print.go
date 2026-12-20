// The manifest as text.

package manifest

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/textfmt"
)

// PrintFull writes the full text (manifest -v); ascii words the wordings' differences with ->
// and ... .
func PrintFull(w io.Writer, m Manifest, ascii bool) {
	fmt.Fprintf(w, "suite %s\n", m.Suite)
	fmt.Fprintf(w, "  verdicts: %s\n", m.Verdicts)
	if m.BudgetUSD > 0 {
		fmt.Fprintf(w, "  budget: $%.2f of agent spend per invocation\n", m.BudgetUSD)
	}
	if len(m.Baselines) > 0 {
		fmt.Fprintf(w, "  baselines (every case's Check also runs these, unless it opts out): %s\n", strings.Join(m.Baselines, ", "))
	}
	fmt.Fprintf(w, "  source: %s\n", m.Source)
	fmt.Fprintf(w, "  sax.lock: %s\n", m.Lock)
	for _, c := range m.Cases {
		fmt.Fprintln(w)
		printCase(w, c, ascii)
	}
	for _, p := range m.Picks {
		fmt.Fprintln(w)
		printPickManifest(w, p)
	}
}

// PrintCase writes one case's full text.
func PrintCase(w io.Writer, c Case) { printCase(w, c, false) }

func printCase(w io.Writer, c Case, ascii bool) {
	fmt.Fprintf(w, "case %s\n", c.ID)
	fmt.Fprintf(w, "  %s\n", c.Summary)
	if c.Skip != "" {
		fmt.Fprintf(w, "  SKIPPED: %s\n", c.Skip)
	}
	fmt.Fprintln(w, "\n  From the case's fields:")
	if len(c.Labels) > 0 {
		var ls []string
		for _, k := range slices.Sorted(maps.Keys(c.Labels)) {
			ls = append(ls, k+"="+c.Labels[k])
		}
		fmt.Fprintf(w, "    labels: %s\n", strings.Join(ls, ", "))
	}
	if len(c.Tags) > 0 {
		fmt.Fprintf(w, "    tags: %s\n", strings.Join(c.Tags, ", "))
	}
	list(w, "    ", "pages", c.Pages)
	list(w, "    ", "sources", c.Sources)
	if c.Ready != "" {
		fmt.Fprintf(w, "    readiness: %s\n", c.Ready)
	}
	wd := c.World
	fmt.Fprintf(w, "    sandbox: %s\n", wd.Sandbox)
	if wd.Repo != "" {
		fmt.Fprintf(w, "    starting workspace: %s\n", wd.Repo)
	} else if wd.RepoGit != "" {
		fmt.Fprintf(w, "    starting workspace: git %s\n", wd.RepoGit)
	} else {
		fmt.Fprintln(w, "    starting workspace: empty")
	}
	list(w, "    ", "skills", wd.Skills)
	if len(wd.Env) > 0 {
		fmt.Fprintf(w, "    environment (names; values not shown): %s\n", strings.Join(wd.Env, ", "))
	}
	if wd.SetupFiles != "" {
		fmt.Fprintf(w, "    setup files: %s at /setup\n", wd.SetupFiles)
	}
	list(w, "    ", "prepare", wd.Prepare)
	list(w, "    ", "services", wd.Services)
	if len(wd.Credentials) == 0 {
		fmt.Fprintln(w, "    credentials: none")
	}
	list(w, "    ", "credentials", wd.Credentials)
	if len(wd.Guards) == 0 {
		fmt.Fprintln(w, "    guards: none")
	}
	list(w, "    ", "guards", wd.Guards)
	list(w, "    ", "MCP servers", wd.MCP)
	list(w, "    ", "inboxes", wd.Inboxes)
	if wd.Person != "" {
		fmt.Fprintf(w, "    person: %s\n", wd.Person)
	}
	if wd.Browser {
		fmt.Fprintln(w, "    browser: yes")
	}
	if wd.Reset != "" {
		fmt.Fprintf(w, "    reset: %s\n", wd.Reset)
	}
	if wd.Cleanup != "" {
		fmt.Fprintf(w, "    cleanup: %s\n", wd.Cleanup)
	}
	if len(c.Exclusive) > 0 {
		fmt.Fprintf(w, "    never overlaps runs sharing: %s\n", strings.Join(c.Exclusive, ", "))
	}
	fmt.Fprintf(w, "    limits: %s\n", c.Limits)
	fmt.Fprintln(w, "    wordings:")
	for i, wo := range c.Wordings {
		fmt.Fprintf(w, "      %s: %s\n", wo.ID, wo.Text)
		if i > 0 {
			fmt.Fprintf(w, "        differs from %s: %s\n", c.Wordings[0].ID, wordDiffText(c.Wordings[0].Text, wo.Text, textfmt.For(ascii)))
		}
	}
	fmt.Fprintf(w, "    verified: %s\n", c.Verified)

	fmt.Fprintln(w, "\n  From Check's assertions (Check run on an empty record):")
	var path []string
	for _, a := range c.Assertions {
		var heads []string
		for _, g := range a.Group {
			heads = append(heads, fmt.Sprintf("in %q:", g))
		}
		for _, b := range a.Branch {
			heads = append(heads, b+":")
		}
		common := 0
		for common < len(path) && common < len(heads) && path[common] == heads[common] {
			common++
		}
		for i := common; i < len(heads); i++ {
			fmt.Fprintf(w, "    %s%s\n", strings.Repeat("  ", i), heads[i])
		}
		path = heads
		kind := map[string]string{"require": "requires", "never": "never"}[a.Kind]
		text := a.Text
		if a.Name != "" {
			text = fmt.Sprintf("%q: %s", a.Name, a.Text)
		}
		fmt.Fprintf(w, "    %s%-8s [%s, %s]  %s\n", strings.Repeat("  ", len(heads)), kind, a.Source, a.Role, text)
	}
	if len(c.Assertions) == 0 {
		fmt.Fprintln(w, "    (none)")
	}
	if len(c.Metrics) > 0 {
		fmt.Fprintf(w, "    metrics (reported, never part of the verdict): %s\n", strings.Join(c.Metrics, "; "))
	}

	fmt.Fprintf(w, "\n  From Drive's turns (%s):\n", c.TurnsFrom)
	for _, t := range c.Turns {
		name := ""
		if t.Name != t.Kind && t.Name != fmt.Sprint(t.N) {
			name = fmt.Sprintf(" %q", t.Name)
		}
		fmt.Fprintf(w, "    %d. %s%s: %s\n", t.N, t.Kind, name, t.Message)
		if t.Reply != "" {
			fmt.Fprintf(w, "       reply: %s\n", strings.ReplaceAll(t.Reply, "\n", " "))
		}
	}
	if len(c.Turns) == 0 {
		fmt.Fprintln(w, "    (no turns)")
	}
	if c.DriveNote != "" {
		fmt.Fprintf(w, "    %s\n", c.DriveNote)
	}
	if len(c.Grade) > 0 {
		fmt.Fprintln(w, "\n  Grade's commands (run in the sandbox after the session, before Cleanup):")
	}
	for _, g := range c.Grade {
		line := fmt.Sprintf("    %s: %s", g.Name, g.Command)
		if len(g.Checks) > 0 {
			line += "; reported " + strings.Join(g.Checks, ", ")
		}
		fmt.Fprintln(w, line)
	}

	printTrying(w, c)

	fmt.Fprintln(w, "\n  What this can't show:")
	for _, s := range c.CantShow {
		fmt.Fprintf(w, "    - %s\n", s)
	}
	if len(c.CantShow) == 0 {
		fmt.Fprintln(w, "    (nothing: no custom code, no grading scripts, no Drive branches)")
	}
}

func list(w io.Writer, indent, label string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(w, "%s%s:\n", indent, label)
	for _, it := range items {
		fmt.Fprintf(w, "%s  %s\n", indent, it)
	}
}

func printPickManifest(w io.Writer, p Pick) {
	fmt.Fprintf(w, "pick study %s\n", p.ID)
	fmt.Fprintf(w, "  segment: %s\n", p.Segment)
	list(w, "  ", "peers", p.Peers)
	fmt.Fprintln(w, "  prompts:")
	for _, pr := range p.Prompts {
		fmt.Fprintf(w, "    %s: %s\n", pr.ID, pr.Text)
	}
	list(w, "  ", "modes", p.Modes)
	if len(p.Current) > 0 {
		fmt.Fprintf(w, "  current versions and setup paths (a recommendation naming another is flagged as outdated): %s\n", strings.Join(p.Current, ", "))
	}
	if p.Repo != "" {
		fmt.Fprintf(w, "  starting workspace: %s\n", p.Repo)
	}
	if p.Followup != "" {
		fmt.Fprintf(w, "  follow-up turn after the answer (agent modes): %s\n", p.Followup)
	}
	fmt.Fprintf(w, "  runs: %s\n", p.Runs)
	fmt.Fprintf(w, "  spend cap: %s\n", p.Cap)
}

// printTrying prints a case's exercise, verify steps and expected errors, when it has them.
func printTrying(w io.Writer, c Case) {
	if x := c.Exercise; x != nil {
		fmt.Fprintf(w, "\n  Exercise (after the session, the agent's processes stopped): start %s; ready %s (within %s); settle %s\n",
			strings.Join(x.Start, " "), x.Ready, x.ReadyWithin, x.Settle)
		for _, q := range x.Requests {
			line := fmt.Sprintf("    %s: %s %s (within %s)", q.ID, q.Method, q.URL, q.Within)
			if q.Body != "" {
				line += " body " + q.Body
			}
			fmt.Fprintln(w, line)
		}
		if len(x.AppState) > 0 {
			fmt.Fprintf(w, "    the app's files read before it starts and after the window closes: %s\n", strings.Join(x.AppState, ", "))
		}
	}
	if len(c.Verify) > 0 {
		fmt.Fprintln(w, "\n  Verify steps (sax's reads of the vendor's state, before and after):")
	}
	for _, v := range c.Verify {
		line := "    " + v.Name
		if v.Spec != "" {
			line += ": " + v.Spec
		}
		fmt.Fprintln(w, line)
	}
	if c.ExercisePrompt != "" {
		fmt.Fprintf(w, "\n  Exercise prompt (a turn after the drive's, on a last reply that doesn't ask): %q\n", c.ExercisePrompt)
	}
	if c.Retry != "" {
		fmt.Fprintf(w, "\n  Retry (one turn, when this doesn't hold on the conversation): %s\n", c.Retry)
	}
	if len(c.ExpectErrors) > 0 {
		fmt.Fprintln(w, "\n  Expected errors (the task asks for them on purpose):")
	}
	for _, e := range c.ExpectErrors {
		line := fmt.Sprintf("    %s: %v", e.Endpoint, e.Statuses)
		if e.Why != "" {
			line += " (" + e.Why + ")"
		}
		fmt.Fprintln(w, line)
	}
}
