package measure

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/standardax/sax/internal/verdict"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Selection picks cases by their metadata. Flags of one kind widen: any of the -tag values, any
// of the -page values, and for each label key any of its -label values. Kinds narrow: a case must
// match every kind given (each label key being its own), and -changed. -all (run's only, AllFlag)
// picks every case and stands alone.
type Selection struct {
	all     bool
	ids     multiFlag // case IDs
	labels  multiFlag // k=v
	tags    multiFlag
	pages   multiFlag
	changed string // a base revision
	repo    string // a directory in the repository -changed reads ("": the suite's)

	warn io.Writer // where Select's warnings go (nil: standard error)
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// Flags registers the selection's flags.
func (sel *Selection) Flags(fs *flag.FlagSet) {
	fs.Var(&sel.ids, "id", "select the case with this ID (repeatable; any matches)")
	fs.Var(&sel.labels, "label", "select cases with this label, k=v (repeatable: values of one key widen, different keys narrow)")
	fs.Var(&sel.tags, "tag", "select cases with this tag (repeatable; any matches)")
	fs.Var(&sel.pages, "page", "select cases that depend on this docs page, a URL or a path under Product.Docs (repeatable; any matches)")
	fs.StringVar(&sel.changed, "changed", "", "select cases whose pages or Sources changed between this base revision and the working tree")
	fs.StringVar(&sel.repo, "repo", "", "with -changed: a directory in the repository to read (default: the suite directory's repository, found with git rev-parse --show-toplevel)")
}

// AllFlag registers -all, for a command where a selection of none isn't every case (run).
func (sel *Selection) AllFlag(fs *flag.FlagSet) {
	fs.BoolVar(&sel.all, "all", false, "select every case of the suite (skipped ones are still skipped); not with -case or another selection flag")
}

// All says -all was given.
func (sel Selection) All() bool { return sel.all }

// Empty says no selection was given.
func (sel Selection) Empty() bool {
	return !sel.all && len(sel.ids) == 0 && len(sel.labels) == 0 && len(sel.tags) == 0 && len(sel.pages) == 0 && sel.changed == ""
}

// CaseWithSelection refuses -case beside a selection: -case runs one case, and a selection given
// with it would be dropped unsaid (-case a -id b runs a alone). nil without -case.
func CaseWithSelection(id string, sel Selection) error {
	switch {
	case id == "" || sel.Empty():
		return nil
	case sel.all:
		return errors.New("-all selects every case: give -case or -all, not both")
	}
	return errors.New("-case runs one case: give -case or a selection (-id, -label, -tag, -page, -changed), not both")
}

// NoSelection is the refusal when neither -case nor a selection was given.
const NoSelection = "give -case or a selection (-all, -id, -label, -tag, -page, -changed)"

// Chosen is what a selection chose, as indexes into Suite.Cases in suite order: the cases that
// run, those skipped (Case.Skip), and warnings (a -label, -tag or -page no case matches).
type Chosen struct {
	Run, Skipped []int
	Warnings     []string
}

// Select returns the selected cases that run and those skipped (Case.Skip), as indexes into
// s.Cases, in suite order, and prints Choose's warnings (to standard error).
func (s Suite) Select(sel Selection) (run, skipped []int, err error) {
	ch, err := s.Choose(sel)
	if err != nil {
		return nil, nil, err
	}
	w := sel.warn
	if w == nil {
		w = os.Stderr
	}
	for _, m := range ch.Warnings {
		fmt.Fprintln(w, "warning:", m)
	}
	return ch.Run, ch.Skipped, nil
}

// Choose applies the selection. A -label, -tag or -page that matches no case of the suite is a
// warning, not an error: the other values still select.
func (s Suite) Choose(sel Selection) (Chosen, error) {
	var ch Chosen
	if sel.all && (len(sel.ids) > 0 || len(sel.labels) > 0 || len(sel.tags) > 0 || len(sel.pages) > 0 || sel.changed != "" || sel.repo != "") {
		return ch, errors.New("-all selects every case: give it without -id, -label, -tag, -page, -changed or -repo")
	}
	labels := map[string][]string{}
	for _, kv := range sel.labels {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return ch, fmt.Errorf("-label wants key=value, not %q", kv)
		}
		labels[k] = append(labels[k], v)
	}
	var pages map[string]bool
	if len(sel.pages) > 0 {
		pages = map[string]bool{}
		for _, p := range sel.pages {
			pages[s.normPage(p)] = true
		}
	}
	ch.Warnings = s.unmatched(sel)
	var changedPages map[string]bool
	var changedFiles []string
	var sources [][]string
	if sel.changed != "" {
		repo := sel.repo
		if repo == "" {
			repo = s.Dir
		}
		root, files, err := gitChanged(repo, sel.changed)
		if err != nil {
			return ch, err
		}
		changedFiles = files
		changedPages = map[string]bool{}
		for _, f := range changedFiles {
			if s.PageSources != nil {
				for _, p := range s.PageSources(f) {
					changedPages[s.normPage(p)] = true
				}
			}
		}
		if sources, err = s.sourcesFromRoot(root); err != nil {
			return ch, err
		}
	}
	for i, c := range s.Cases {
		if !matchLabels(c, labels) || !matchTags(c, sel.tags) || len(sel.ids) > 0 && !slices.Contains(sel.ids, c.ID) {
			continue
		}
		if pages != nil && !s.casePagesIn(c, pages) {
			continue
		}
		if changedPages != nil && !s.caseChanged(c, changedPages, changedFiles) && !sourceChanged(sources, i, changedFiles) {
			continue
		}
		if c.Skip != "" {
			ch.Skipped = append(ch.Skipped, i)
		} else {
			ch.Run = append(ch.Run, i)
		}
	}
	return ch, nil
}

// unmatched lists the selection's -label, -tag and -page values no case of the suite has.
func (s Suite) unmatched(sel Selection) []string {
	var out []string
	for _, id := range sel.ids {
		if !slices.ContainsFunc(s.Cases, func(c CaseMeta) bool { return c.ID == id }) {
			out = append(out, fmt.Sprintf("-id %s matches no case", id))
		}
	}
	for _, kv := range sel.labels {
		k, v, _ := strings.Cut(kv, "=")
		found := false
		for _, c := range s.Cases {
			if got, ok := c.Labels[k]; ok && got == v {
				found = true
				break
			}
		}
		if !found {
			out = append(out, fmt.Sprintf("-label %s matches no case", kv))
		}
	}
	for _, t := range sel.tags {
		if !slices.ContainsFunc(s.Cases, func(c CaseMeta) bool { return slices.Contains(c.Tags, t) }) {
			out = append(out, fmt.Sprintf("-tag %s matches no case", t))
		}
	}
	for _, p := range sel.pages {
		want := map[string]bool{s.normPage(p): true}
		if !slices.ContainsFunc(s.Cases, func(c CaseMeta) bool { return s.casePagesIn(c, want) }) {
			out = append(out, fmt.Sprintf("-page %s matches no case's Pages", p))
		}
	}
	return out
}

// sourcesFromRoot is each case's Sources (relative to the suite directory, s.Dir) as paths
// relative to the repository's root, by case index. A source outside the repository is left out.
func (s Suite) sourcesFromRoot(root string) ([][]string, error) {
	out := make([][]string, len(s.Cases))
	dir := s.Dir
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	for i, c := range s.Cases {
		var rel []string
		for _, src := range c.Sources {
			r, err := filepath.Rel(root, filepath.Join(abs, filepath.FromSlash(src)))
			if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
				continue // outside the repository: no change there is listed
			}
			rel = append(rel, filepath.ToSlash(r))
		}
		out[i] = rel
	}
	return out, nil
}

// sourceChanged: a changed file (relative to the repository's root) is one of the case's
// Sources, or under one that is a directory.
func sourceChanged(sources [][]string, i int, files []string) bool {
	if i >= len(sources) {
		return false
	}
	for _, src := range sources[i] {
		if src == "." {
			return len(files) > 0
		}
		for _, f := range files {
			if f == src || strings.HasPrefix(f, src+"/") {
				return true
			}
		}
	}
	return false
}

// matchLabels: for every key given, the case's label is one of its values.
func matchLabels(c CaseMeta, want map[string][]string) bool {
	for k, vs := range want {
		got, ok := c.Labels[k]
		if !ok || !slices.Contains(vs, got) {
			return false
		}
	}
	return true
}

func matchTags(c CaseMeta, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		for _, t := range c.Tags {
			if t == w {
				return true
			}
		}
	}
	return false
}

func (s Suite) casePagesIn(c CaseMeta, pages map[string]bool) bool {
	for _, p := range c.Pages {
		if pages[s.normPage(p)] {
			return true
		}
	}
	return false
}

// caseChanged: one of the case's pages is affected, through PageSources or because a changed
// file's path is the page's (a file docs/x.md for the page docs/x, or a path ending in it).
func (s Suite) caseChanged(c CaseMeta, changedPages map[string]bool, files []string) bool {
	for _, p := range c.Pages {
		np := s.normPage(p)
		if changedPages[np] {
			return true
		}
		for _, f := range files {
			nf := normPath(f)
			if nf == np || strings.HasSuffix(nf, "/"+np) {
				return true
			}
		}
	}
	return false
}

// normPage makes a page comparable: a URL under Product.Docs becomes its path below the docs
// root, as a path under the docs does; any other URL becomes host/path. Extensions (.md, .mdx,
// .html), a trailing /index and slashes are dropped.
func (s Suite) normPage(p string) string {
	p = strings.TrimSpace(p)
	if u, err := url.Parse(p); err == nil && u.Scheme != "" && u.Host != "" {
		full := strings.ToLower(u.Host) + "/" + strings.Trim(u.Path, "/")
		if root := docsRoot(s.Docs); root != "" {
			if full == root {
				return ""
			}
			if strings.HasPrefix(full, root+"/") {
				return normPath(strings.TrimPrefix(full, root+"/"))
			}
		}
		return normPath(full)
	}
	if root := docsRoot(s.Docs); root != "" {
		if u, err := url.Parse(s.Docs); err == nil {
			// A path given from the host's root ("/api-docs/docs/x") is under the docs too.
			rp := strings.Trim(u.Path, "/")
			q := strings.Trim(p, "/")
			if rp != "" && strings.HasPrefix(q, rp+"/") {
				return normPath(strings.TrimPrefix(q, rp+"/"))
			}
		}
	}
	return normPath(p)
}

func docsRoot(docs string) string {
	u, err := url.Parse(docs)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Host)+"/"+strings.Trim(u.Path, "/"), "/")
}

func normPath(p string) string {
	p = filepath.ToSlash(strings.TrimSpace(p))
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	p = strings.TrimPrefix(p, "./")
	p = strings.Trim(p, "/")
	for _, ext := range []string{".mdx", ".md", ".html", ".htm"} {
		if strings.HasSuffix(strings.ToLower(p), ext) {
			p = p[:len(p)-len(ext)]
			break
		}
	}
	if p == "index" {
		return ""
	}
	p = strings.TrimSuffix(p, "/index")
	return p
}

// gitChanged lists the files changed between base and the working tree in the repository holding
// dir ("" for the current directory): committed since the merge base (base...HEAD), staged,
// unstaged and untracked, each relative to the repository's root, which it returns too.
func gitChanged(dir, base string) (root string, files []string, err error) {
	if strings.HasPrefix(base, "-") {
		return "", nil, fmt.Errorf("-changed: refusing the base %q", base)
	}
	if dir == "" {
		dir = "."
	}
	run := func(in string, args ...string) ([]string, error) {
		cmd := exec.Command("git", append([]string{"-C", in}, args...)...)
		out, err := cmd.Output()
		if err != nil {
			msg := ""
			if ee, ok := err.(*exec.ExitError); ok {
				msg = strings.TrimSpace(string(ee.Stderr))
			}
			return nil, fmt.Errorf("git %s: %v %s", strings.Join(args, " "), err, msg)
		}
		var lines []string
		for _, l := range strings.Split(string(out), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				lines = append(lines, l)
			}
		}
		return lines, nil
	}
	top, err := run(dir, "rev-parse", "--show-toplevel")
	if err != nil || len(top) != 1 {
		return "", nil, fmt.Errorf("-changed: %s isn't in a git repository: %v", dir, err)
	}
	root = top[0]
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	seen := map[string]bool{}
	var all []string
	for _, args := range [][]string{
		{"diff", "--name-only", base + "...HEAD", "--"},
		{"diff", "--name-only", "HEAD", "--"},
		{"ls-files", "--others", "--exclude-standard", "--full-name"},
	} {
		fs, err := run(root, args...)
		if err != nil {
			return "", nil, err
		}
		for _, f := range fs {
			if !seen[f] {
				seen[f] = true
				all = append(all, f)
			}
		}
	}
	sort.Strings(all)
	return root, all, nil
}

// CasesFor is the cases run repeats, as indexes into s.Cases: the one -case names (refused when
// skipped), else the selection's, skipped ones left out.
func (s Suite) CasesFor(id string, sel Selection) ([]int, error) {
	ch, err := s.ChosenFor(id, sel)
	return ch.Run, err
}

// ChosenFor is what run repeats: the one case -case names (refused when skipped), else the
// selection's cases, with the skipped ones and the selection's warnings (printed, as Select does).
func (s Suite) ChosenFor(id string, sel Selection) (Chosen, error) {
	if id != "" {
		if err := CaseWithSelection(id, sel); err != nil {
			return Chosen{}, err
		}
		run, err := s.caseFor(id)
		return Chosen{Run: run}, err
	}
	if sel.Empty() {
		return Chosen{}, errors.New(NoSelection)
	}
	ch, err := s.Choose(sel)
	if err != nil {
		return ch, err
	}
	w := sel.warn
	if w == nil {
		w = os.Stderr
	}
	for _, m := range ch.Warnings {
		fmt.Fprintln(w, "warning:", m)
	}
	if len(ch.Run) == 0 {
		return ch, fmt.Errorf("the selection has no cases to run")
	}
	return ch, nil
}

func (s Suite) caseFor(id string) ([]int, error) {
	for i, c := range s.Cases {
		if c.ID == id {
			if c.Skip != "" {
				return nil, fmt.Errorf("case %s is skipped: %s", c.ID, c.Skip)
			}
			return []int{i}, nil
		}
	}
	return nil, fmt.Errorf("no case %q", id)
}

// selRow is one case's outcome in a selection's summary.
type selRow struct {
	c       CaseMeta
	verdict string // PASSED, FAILED, INCOMPLETE, ERROR, SKIPPED, REFUSED, NOT RUN (the budget was spent)
	detail  string
	cost    float64
	dir     string
}

// RunChosen runs each case of a selection's choice once, in its own folder under runDir, and
// prints the summary. Its error is for the exit code: a usage error or a Refused before anything
// ran (no run folder, cases whose folders clash, an unreadable vendor spend ledger); a RunFailed
// when a run couldn't be made (Made), a budget or an interruption left cases unrun or the
// selection couldn't be saved. A failed run is a result.
func RunChosen(ctx context.Context, w io.Writer, s Suite, ch Chosen, runDir, harness, group string, run RunFunc) error {
	if err := budgetsRefused(s, ch.Run); err != nil {
		return err
	}
	if runDir == "" {
		return errors.New("a run folder is required")
	}
	if cl := s.caseClashes(); len(cl) > 0 {
		return &Refused{Err: errors.New("cases " + strings.Join(cl, "; "))}
	}
	for _, m := range ch.Warnings {
		fmt.Fprintln(w, "warning:", m)
	}
	selected, skippedAt := ch.Run, ch.Skipped
	file := newSelectionFile("run", s, selected, skippedAt, ch.Warnings)
	var rows []selRow
	var results []reportRun // the runs made, for the checklist
	labels := s.Labels()
	ok := true
	failed := false // something other than a spend cap left the selection short (exit 1, not 3)
	undecided := 0  // runs saved, spend known, undecided or a registry's or a provider's fault alone (Continuable)
	cases := s.metas(selected)
	skipped := s.metas(skippedAt)
	printSkipped(w, skipped)
	spent, unpriced, budgetSaid := 0.0, 0, false
	ledger, err := loadLedger(runDir)
	if err != nil {
		return &Refused{Err: fmt.Errorf("the vendor spend ledger: %w", err)}
	}
	ledgerErr := "" // the ledger couldn't be read or written: no more runs
	unknown := ""   // with a budget: why the spend so far is unknown (unpricedWhy)
	for _, c := range cases {
		if ctx.Err() != nil {
			// Interrupted: the remaining cases aren't started.
			rows = append(rows, selRow{c: c, verdict: "NOT RUN", detail: "interrupted"})
			fmt.Fprintln(w, notRunLine(rows[len(rows)-1]))
			file.Skipped = append(file.Skipped, SelSkip{Case: c.ID, Kind: SkipInterrupted, Reason: "interrupted", NotRun: 1})
			ok, failed = false, true
			continue
		}
		if s.Budget > 0 && unknown != "" {
			// The budget can't be checked against a spend that isn't known: no new runs.
			if !budgetSaid {
				budgetSaid = true
				fmt.Fprintf(w, "budget can't be checked: %s, so the spend so far is unknown; the remaining cases aren't run\n", unknown)
			}
			rows = append(rows, selRow{c: c, verdict: "NOT RUN", detail: "the suite's budget can't be checked: " + unknown})
			fmt.Fprintln(w, notRunLine(rows[len(rows)-1]))
			file.Skipped = append(file.Skipped, SelSkip{Case: c.ID, Kind: SkipBudget, Reason: "the suite's budget can't be checked: " + unknown, NotRun: 1})
			ok, failed = false, true
			continue
		}
		if s.Budget > 0 && spent >= s.Budget {
			// The suite's Budget caps one invocation's model spend: no new runs once it's reached.
			if !budgetSaid {
				budgetSaid = true
				fmt.Fprintf(w, "budget reached: $%.2f spent of the suite's $%.2f; the remaining cases aren't run\n", spent, s.Budget)
			}
			rows = append(rows, selRow{c: c, verdict: "NOT RUN", detail: "the suite's budget is spent"})
			fmt.Fprintln(w, notRunLine(rows[len(rows)-1]))
			file.Skipped = append(file.Skipped, SelSkip{Case: c.ID, Kind: SkipBudget,
				Reason: fmt.Sprintf("the suite's budget is spent ($%.2f of $%.2f)", spent, s.Budget), NotRun: 1})
			ok = false
			continue
		}
		q := RunReq{Case: c.ID, RunDir: filepath.Join(runDir, safeName(c.ID))} // each case runs once: Index 0
		if s.Budget > 0 {
			q.BudgetLeft, q.BudgetSet = s.Budget-spent, true
		}
		if ledgerErr != "" {
			rows = append(rows, selRow{c: c, verdict: "NOT RUN", detail: ledgerErr})
			fmt.Fprintln(w, notRunLine(rows[len(rows)-1]))
			file.Skipped = append(file.Skipped, SelSkip{Case: c.ID, Kind: SkipBudget, Reason: ledgerErr, NotRun: 1})
			continue
		}
		left, set, why := vendorLeft(s, c, ledger)
		if why != "" {
			// A vendor budget across runs is spent: the run isn't started (stopped, not failed).
			rows = append(rows, selRow{c: c, verdict: "NOT RUN", detail: why})
			fmt.Fprintln(w, notRunLine(rows[len(rows)-1]))
			file.Skipped = append(file.Skipped, SelSkip{Case: c.ID, Kind: SkipBudget, Reason: why, NotRun: 1})
			ok = false
			continue
		}
		q.VendorLeft, q.VendorSet = left, set
		res, err := run(ctx, q)
		r, model := res.Record, res.Unpriced
		if r != nil {
			spent += r.AgentUSD + r.JudgeUSD // the agent's and the judge's spend, against the suite's budget
		}
		if why := unpricedWhy(c.ID, res); why != "" {
			if model != "" || r != nil && r.AgentSpendUnknown() {
				unpriced++
			}
			if unknown == "" {
				unknown = why
			}
		}
		file.noteRun(runDir, c.ID, "", q.RunDir, res, err)
		if err := ledger.add(ctx, c.ID, vendorCost(res)); err != nil {
			// Its spend can't be kept: no run starts without it counted.
			fmt.Fprintln(w, "sax: the vendor spend ledger:", err)
			ledgerErr = "the vendor spend ledger couldn't be updated: " + err.Error()
			ok, failed = false, true
		}
		row, rr := selectionOutcome(w, c, q.RunDir, labels[c.ID], harness, res, err)
		if rr != nil {
			results = append(results, *rr)
		}
		// Failed runs and runs a case limit stopped are results; a run that couldn't be made (an
		// error, no record, a budget's stop) fails the command. A refusal doesn't.
		und, notMade, fail := chosenOutcome(row, res, err)
		if und {
			undecided++
		}
		ok, failed = ok && !notMade, failed || fail
		rows = append(rows, row)
	}
	if len(results) > 0 {
		fmt.Fprintln(w)
		rep := buildReport(results, nil, group)
		printChecklist(w, rep, caseSummaries(s, rep), checklistOpts{plain: PlainTerminal()})
	}
	for _, c := range skipped {
		rows = append(rows, selRow{c: c, verdict: "SKIPPED", detail: c.Skip})
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, selectionTally(rows))
	if err := WriteSelection(runDir, file); err != nil {
		fmt.Fprintln(w, "sax:", err)
		ok, failed = false, true
	}
	if s.Budget > 0 {
		fmt.Fprintf(w, "spent $%.2f of the suite's budget of $%.2f (agents' and judges' spend)\n", spent, s.Budget)
	}
	printVendorSpend(w, s, ledger)
	if n := unknownSpendNote(unpriced); n != "" {
		fmt.Fprintln(w, n)
	}
	return chosenErr(ok, failed, undecided > 0, unpriced == 0 && unknown == "" && !ledger.uncounted())
}

// chosenOutcome classes one selection run for RunChosen's exit: undecided (Continuable: undecided
// or a registry's fault, the command still exiting 1), or not made (an error, no record, a budget's stop, an
// incomplete run), and failed when that isn't a spend cap's stop alone. A refusal is neither.
func chosenOutcome(row selRow, res Result, err error) (undecided, notMade, failed bool) {
	r := res.Record
	switch {
	case row.verdict == "REFUSED":
	case Continuable(res, err):
		undecided = true
	case r == nil || !Made(r.Stopped, Incomplete(r, &res.Verdict), err):
		notMade = true
		failed = r == nil || err != nil || !StoppedByCap(r)
	}
	return undecided, notMade, failed
}

// chosenErr is RunChosen's outcome: nil when every run was made; errCapStopped when a spend cap
// alone left it short, every spend known; errUndecided when every other run was made and every
// spend is known (spendKnown) but some were undecided; else errNotAllMade.
func chosenErr(ok, failed, undecided, spendKnown bool) error {
	switch {
	case !ok && !failed && spendKnown && !undecided:
		return errCapStopped // a spend cap alone left cases unrun or stopped runs
	case !ok:
		return errNotAllMade
	case undecided && spendKnown:
		return errUndecided // every other run made, every spend known: only undecided ones
	case undecided:
		return errNotAllMade // undecided, but a spend isn't known: a failure
	}
	return nil
}

// selectionOutcome is one selection run's row in the tally and its run for the checklist (nil when
// refused), its line printed as it ends (repeatLine; a refusal's notRunLine).
func selectionOutcome(w io.Writer, c CaseMeta, dir string, labels map[string]string, harness string, res Result, err error) (selRow, *reportRun) {
	v, r := res.Verdict, res.Record
	row := selRow{c: c, dir: dir}
	if why := refusal(err); why != "" {
		row.verdict, row.detail, row.dir = "REFUSED", why, ""
		fmt.Fprintln(w, notRunLine(row))
		return row, nil
	}
	rr := newReportRun(dir, labels, &v, r, err)
	if rr.Case == "" {
		rr.Case = c.ID
	}
	if rr.Harness == "" {
		rr.Harness = harness // a run with no record still names its harness
	}
	switch {
	case err != nil:
		row.verdict, row.detail = "ERROR", err.Error()
	case r == nil: // a run that returned no record and no error made nothing to report
		row.verdict, row.detail = "ERROR", "the run returned no record"
		rr.Error = row.detail
	default:
		row.cost, row.verdict = r.CostUSD, StateWord(rr.State)
		if rr.State == verdict.StateNotGraded || rr.State == verdict.StateVoid {
			row.detail = rr.StateWhy
		}
		if inc := Incomplete(r, &v); inc != "" {
			row.verdict, row.detail = "INCOMPLETE", inc
		}
	}
	fmt.Fprintln(w, repeatLine(rr, -1))
	return row, &rr
}

// printSkipped lists the cases a selection skips, before anything runs.
func printSkipped(w io.Writer, skipped []CaseMeta) {
	for _, c := range skipped {
		fmt.Fprintln(w, notRunLine(selRow{c: c, verdict: "SKIPPED", detail: c.Skip}))
	}
}

// notRunLine is a case that didn't run (SKIPPED, REFUSED, NOT RUN) as a line, aligned with the
// runs' lines (repeatLine).
func notRunLine(r selRow) string {
	return strings.TrimRight(fmt.Sprintf("%-10s %s  %s", r.verdict, r.c.ID, r.detail), " ")
}

// selectionTally is a selection's last line: how many rated runs (pass or fail) passed, and how many
// runs weren't graded, were void or had no verdict, weren't complete, couldn't be made, didn't run,
// were skipped or refused.
func selectionTally(rows []selRow) string {
	n := map[string]int{}
	for _, r := range rows {
		n[r.verdict]++
	}
	s := fmt.Sprintf("%d of %d passed", n["PASSED"], n["PASSED"]+n["FAILED"])
	for _, k := range []struct{ verdict, say string }{{"NOT GRADED", "not graded"}, {"VOID", "void"}, {"NO VERDICT", "no verdict"},
		{"INCOMPLETE", "incomplete"}, {"ERROR", "couldn't be made"},
		{"NOT RUN", "not run"}, {"SKIPPED", "skipped"}, {"REFUSED", "refused"}} {
		if n[k.verdict] > 0 {
			s += fmt.Sprintf(", %d %s", n[k.verdict], k.say)
		}
	}
	return s
}

// metas are the cases at the indexes.
func (s Suite) metas(at []int) []CaseMeta {
	out := make([]CaseMeta, 0, len(at))
	for _, i := range at {
		out = append(out, s.Cases[i])
	}
	return out
}

// budgetsRefused refuses a suite's Budget or VendorBudget, or a chosen case's spend limit or vendor
// cap, that isn't zero (none) or a finite positive amount: a direct Go caller's -1 or NaN would
// otherwise cap nothing, since every check is "> 0".
func budgetsRefused(s Suite, cases []int) error {
	type cap struct {
		what string
		usd  float64
	}
	caps := []cap{{"the suite's budget", s.Budget}, {"the suite's vendor budget", s.VendorBudget}}
	for _, i := range cases {
		if i >= 0 && i < len(s.Cases) {
			c := s.Cases[i]
			caps = append(caps, cap{c.ID + "'s spend limit", c.LimitUSD}, cap{c.ID + "'s vendor cap", c.VendorUSD})
		}
	}
	for _, c := range caps {
		if !(c.usd >= 0) || math.IsInf(c.usd, 0) {
			return &Refused{Err: fmt.Errorf("%s ($%v) must be zero (none) or more", c.what, c.usd)}
		}
	}
	return nil
}
