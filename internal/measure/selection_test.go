package measure

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

func selSuite(sources func(string) []string) Suite {
	cs := []CaseMeta{
		{ID: "use/quote", Labels: map[string]string{"tier": "smoke", "owner": "api"}, Tags: []string{"pricing"},
			Pages: []string{"https://docs.example.com/docs/pricing/quote/"}},
		{ID: "use/order", Labels: map[string]string{"tier": "full", "owner": "api"}, Tags: []string{"orders", "install"},
			Pages: []string{"/docs/orders.md"}},
		{ID: "docs/install", Labels: map[string]string{"tier": "smoke", "owner": "docs"}, Tags: []string{"install"},
			Pages: []string{"install"}},
		{ID: "docs/draft", Labels: map[string]string{"tier": "smoke"}, Skip: "the test project isn't ready",
			Pages: []string{"install"}},
	}
	return Suite{Cases: cs, Docs: "https://docs.example.com/docs/", PageSources: sources}
}

func ids(s Suite, at []int) []string {
	var out []string
	for _, i := range at {
		out = append(out, s.Cases[i].ID)
	}
	return out
}

func TestSelectByLabelsTagsPages(t *testing.T) {
	s := selSuite(nil)
	for _, tc := range []struct {
		name         string
		sel          Selection
		run, skipped []string
	}{
		{"labels AND", Selection{labels: multiFlag{"tier=smoke", "owner=api"}}, []string{"use/quote"}, nil},
		{"one key's values OR", Selection{labels: multiFlag{"tier=smoke", "tier=full"}}, []string{"use/quote", "use/order", "docs/install"}, []string{"docs/draft"}},
		{"one key OR, keys AND", Selection{labels: multiFlag{"owner=docs", "tier=full", "owner=api"}}, []string{"use/order"}, nil},
		{"pages OR", Selection{pages: multiFlag{"pricing/quote", "orders"}}, []string{"use/quote", "use/order"}, nil},
		{"kinds AND", Selection{labels: multiFlag{"tier=smoke", "tier=full"}, tags: multiFlag{"install"}, pages: multiFlag{"install", "orders"}}, []string{"use/order", "docs/install"}, nil},
		{"label", Selection{labels: multiFlag{"tier=smoke"}}, []string{"use/quote", "docs/install"}, []string{"docs/draft"}},
		{"tags OR", Selection{tags: multiFlag{"pricing", "orders"}}, []string{"use/quote", "use/order"}, nil},
		{"label and tag", Selection{labels: multiFlag{"owner=api"}, tags: multiFlag{"install"}}, []string{"use/order"}, nil},
		{"page as a path", Selection{pages: multiFlag{"pricing/quote"}}, []string{"use/quote"}, nil},
		{"page as a URL", Selection{pages: multiFlag{"https://docs.example.com/docs/orders"}}, []string{"use/order"}, nil},
		{"page with docs prefix", Selection{pages: multiFlag{"docs/install.mdx"}}, []string{"docs/install"}, []string{"docs/draft"}},
	} {
		var warned strings.Builder
		tc.sel.warn = &warned
		run, skipped, err := s.Select(tc.sel)
		if err != nil {
			t.Fatal(err)
		}
		if warned.Len() > 0 {
			t.Errorf("%s: warned %q", tc.name, warned.String())
		}
		if !reflect.DeepEqual(ids(s, run), tc.run) || !reflect.DeepEqual(ids(s, skipped), tc.skipped) {
			t.Errorf("%s: run %v skipped %v", tc.name, ids(s, run), ids(s, skipped))
		}
	}
	if _, _, err := s.Select(Selection{labels: multiFlag{"tier"}}); err == nil {
		t.Error("a label without = should be refused")
	}
}

func TestNormPage(t *testing.T) {
	s := selSuite(nil)
	same := [][]string{
		{"https://docs.example.com/docs/pricing/quote/", "pricing/quote", "/docs/pricing/quote", "pricing/quote.md", "./pricing/quote/index.html"},
		{"https://other.example.com/x", "other.example.com/x"},
	}
	for _, group := range same {
		for _, p := range group[1:] {
			if a, b := s.normPage(group[0]), s.normPage(p); a != b {
				t.Errorf("%q -> %q, %q -> %q", group[0], a, p, b)
			}
		}
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSelectChanged(t *testing.T) {
	repo := repoDir(t)
	git(t, repo, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(repo, "contents/docs/install.mdx"), "v1")
	writeFile(t, filepath.Join(repo, "src/pricing/quote.tsx"), "v1")
	writeFile(t, filepath.Join(repo, "contents/docs/orders.md"), "v1")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "base")
	git(t, repo, "checkout", "-q", "-b", "feature")
	writeFile(t, filepath.Join(repo, "src/pricing/quote.tsx"), "v2") // committed on the branch
	git(t, repo, "commit", "-q", "-am", "change the quote component")

	sources := func(file string) []string {
		if strings.HasPrefix(file, "src/pricing/") {
			return []string{"https://docs.example.com/docs/pricing/quote"}
		}
		return nil
	}
	s := selSuite(sources)
	sel := Selection{changed: "main", repo: repo}
	run, _, err := s.Select(sel)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids(s, run), []string{"use/quote"}) {
		t.Fatalf("committed change through PageSources: %v", ids(s, run))
	}

	// An uncommitted edit of a page's own file selects it by path; an untracked file too.
	writeFile(t, filepath.Join(repo, "contents/docs/install.mdx"), "v2")
	writeFile(t, filepath.Join(repo, "docs/orders.md"), "new")
	run, skipped, err := s.Select(sel)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids(s, run), []string{"use/quote", "use/order", "docs/install"}) || !reflect.DeepEqual(ids(s, skipped), []string{"docs/draft"}) {
		t.Fatalf("run %v skipped %v", ids(s, run), ids(s, skipped))
	}
	if _, _, err := s.Select(Selection{changed: "no-such-base", repo: repo}); err == nil {
		t.Fatal("an unknown base should be an error")
	}
}

func TestRunSelectionSummary(t *testing.T) {
	s := selSuite(nil)
	dir := t.TempDir()
	var got []RunReq
	fake := func(_ context.Context, q RunReq) (Result, error) {
		got = append(got, q)
		v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Applied: true, Pass: q.Case != "docs/install"}}}
		return Result{Verdict: v, Record: &rec.Record{Case: q.Case, CostUSD: 1.25, AgentUSD: 1.25}}, nil
	}
	var b strings.Builder
	ok := RunSelection(context.Background(), &b, s, Selection{labels: multiFlag{"tier=smoke"}}, dir, "claude-code", "owner", fake)
	if !ok {
		t.Fatal("a failed case is a result: the selection should succeed")
	}
	if len(got) != 2 || got[0].RunDir != filepath.Join(dir, "use_quote") || got[1].RunDir != filepath.Join(dir, "docs_install") {
		t.Fatalf("runs %+v", got)
	}
	out := b.String()
	// Skipped cases first, a line per run as it ends, the checklist grouped by the label, the tally.
	for _, want := range []string{"SKIPPED    docs/draft  the test project isn't ready", "PASSED     use/quote  claude-code  wording",
		"FAILED     docs/install  claude-code  wording", "owner=api", "owner=docs", "1 of 2 passed, 1 skipped"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "SKIPPED") > strings.Index(out, "PASSED") || strings.Contains(out, "#0") || strings.Contains(out, "summary") {
		t.Errorf("skipped not first, a single run numbered, or the old summary:\n%s", out)
	}
}

// budgetSuite has three cases tagged b, and the budget.
func budgetSuite(budget float64) Suite {
	s := Suite{Budget: budget}
	for _, id := range []string{"b/one", "b/two", "b/three"} {
		s.Cases = append(s.Cases, CaseMeta{ID: id, Tags: []string{"b"}})
	}
	return s
}

func TestSelectionBudget(t *testing.T) {
	s := budgetSuite(5)
	var lefts []float64
	run := func(_ context.Context, q RunReq) (Result, error) {
		if !q.BudgetSet {
			t.Fatal("a selection run should carry what's left of the budget")
		}
		lefts = append(lefts, q.BudgetLeft)
		return Result{Record: &rec.Record{Case: q.Case, CostUSD: 3, AgentUSD: 3}}, nil
	}
	var b bytes.Buffer
	dir := t.TempDir()
	ok := RunSelection(context.Background(), &b, s, Selection{tags: multiFlag{"b"}}, dir, "claude-code", "", run)
	if ok {
		t.Fatal("a selection the budget cut short didn't pass")
	}
	// Each case the budget left unrun is in selection.json with its count (1: a selection runs a
	// case once).
	if raw, err := os.ReadFile(filepath.Join(dir, SelectionFileName)); err != nil {
		t.Fatal(err)
	} else if f, err := ReadSelection(raw); err != nil || len(f.Skipped) != 1 || f.Skipped[0].Kind != SkipBudget || f.Skipped[0].NotRun != 1 {
		t.Fatalf("selection.json: %v %s", err, raw)
	}
	if len(lefts) != 2 || lefts[0] != 5 || lefts[1] != 2 {
		t.Fatalf("runs and budget left: %v", lefts)
	}
	out := b.String()
	if !strings.Contains(out, "budget reached: $6.00 spent of the suite's $5.00") || !strings.Contains(out, "NOT RUN") ||
		!strings.Contains(out, "spent $6.00 of the suite's budget of $5.00") {
		t.Fatalf("output:\n%s", out)
	}
}

// A run whose spend is unknown (no price for its Codex model) stops a selection with a budget
// from starting more runs, and says why; without a budget it's only a warning.
func TestSelectionBudgetUnpriced(t *testing.T) {
	var ran []string
	run := func(_ context.Context, q RunReq) (Result, error) {
		ran = append(ran, q.Case)
		return Result{Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: "codex"}, Turns: make([]rec.Turn, 1)}, Unpriced: "gpt-x"}, nil
	}

	var b bytes.Buffer
	ok := RunSelection(context.Background(), &b, budgetSuite(5), Selection{tags: multiFlag{"b"}}, t.TempDir(), "claude-code", "", run)
	out := b.String()
	if ok || len(ran) != 1 {
		t.Fatalf("ok %v, ran %v", ok, ran)
	}
	for _, want := range []string{"budget can't be checked: case b/one's agent spend is unknown (model gpt-x", "NOT RUN",
		"1 run's spend is unknown"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}

	ran, b = nil, bytes.Buffer{}
	ok = RunSelection(context.Background(), &b, budgetSuite(0), Selection{tags: multiFlag{"b"}}, t.TempDir(), "claude-code", "", run)
	out = b.String()
	if !ok || len(ran) != 3 || strings.Contains(out, "NOT RUN") || !strings.Contains(out, "3 runs' spend is unknown") {
		t.Fatalf("without a budget: ok %v, ran %v:\n%s", ok, ran, out)
	}
}

// S2-SA6-6: a run with a model call the proxy couldn't meter (its record's HarnessUnmetered, no
// model named) stops a selection with a budget too, and is counted among the unknown spends.
func TestSelectionBudgetHarnessUnmetered(t *testing.T) {
	var ran []string
	run := func(_ context.Context, q RunReq) (Result, error) {
		ran = append(ran, q.Case)
		return Result{Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: "codex"}, Turns: make([]rec.Turn, 1),
			AgentUSD: 0.1, CostUSD: 0.1, HarnessUnmetered: 1}}, nil
	}
	var b bytes.Buffer
	ok := RunSelection(context.Background(), &b, budgetSuite(5), Selection{tags: multiFlag{"b"}}, t.TempDir(), "claude-code", "", run)
	out := b.String()
	if ok || len(ran) != 1 {
		t.Fatalf("ok %v, ran %v:\n%s", ok, ran, out)
	}
	for _, want := range []string{"1 model call(s) the proxy couldn't meter", "NOT RUN", "1 run's spend is unknown"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
}

// An unpriced judge makes a run's spend unknown too: under a budget it stops the selection like
// an unpriced agent, rather than counting the judging as $0.
func TestSelectionBudgetJudgeUnpriced(t *testing.T) {
	var ran []string
	run := func(_ context.Context, q RunReq) (Result, error) {
		ran = append(ran, q.Case)
		return Result{Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: "claude-code"}, Turns: make([]rec.Turn, 1),
			AgentUSD: 0.1, CostUSD: 0.1, JudgeUnpriced: "judge-x"}}, nil
	}
	var b bytes.Buffer
	ok := RunSelection(context.Background(), &b, budgetSuite(5), Selection{tags: multiFlag{"b"}}, t.TempDir(), "claude-code", "", run)
	if out := b.String(); ok || len(ran) != 1 || !strings.Contains(out, "judge had no price for model judge-x") {
		t.Fatalf("ok %v, ran %v:\n%s", ok, ran, out)
	}
}

// A -label, -tag or -page that no case of the suite matches is a warning, not an error: the other
// values still select.
func TestSelectWarnsOnUnmatched(t *testing.T) {
	s := selSuite(nil)
	var warned strings.Builder
	sel := Selection{labels: multiFlag{"tier=smoke", "tier=nightly"}, tags: multiFlag{"pricing", "nope"},
		pages: multiFlag{"pricing/quote", "missing/page"}, warn: &warned}
	run, _, err := s.Select(sel)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids(s, run), []string{"use/quote"}) {
		t.Fatalf("run %v", ids(s, run))
	}
	want := "warning: -label tier=nightly matches no case\nwarning: -tag nope matches no case\nwarning: -page missing/page matches no case's Pages\n"
	if warned.String() != want {
		t.Fatalf("warnings %q, want %q", warned.String(), want)
	}
	ch, err := s.Choose(sel)
	if err != nil || len(ch.Warnings) != 3 {
		t.Fatalf("Choose: %+v %v", ch, err)
	}
}

// Case.Sources, relative to the suite directory, select a case under -changed when one of them,
// or a file under one that's a directory, changed. The repository's root is found from the suite
// directory, so -repo isn't needed, and untracked files are listed from the root, wherever the
// suite directory is. -repo still reads another repository.
func TestSelectChangedSources(t *testing.T) {
	repo := repoDir(t)
	git(t, repo, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(repo, "contents/docs/install.eval.yaml"), "v1")
	writeFile(t, filepath.Join(repo, "evals/shared/criteria.yaml"), "v1")
	writeFile(t, filepath.Join(repo, "evals/sax/main.go"), "package main")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "base")
	suiteDir := filepath.Join(repo, "evals", "sax")
	s := Suite{Dir: suiteDir, Docs: "https://docs.example.com/docs/", Cases: []CaseMeta{
		{ID: "install", Pages: []string{"install"}, Sources: []string{"../../contents/docs/install.eval.yaml", "../shared"}},
		{ID: "other", Pages: []string{"other"}, Sources: []string{"../../contents/docs/other.eval.yaml"}},
	}}
	sel := Selection{changed: "main"}
	pick := func(sel Selection) []string {
		t.Helper()
		run, _, err := s.Select(sel)
		if err != nil {
			t.Fatal(err)
		}
		return ids(s, run)
	}
	if got := pick(sel); len(got) != 0 {
		t.Fatalf("nothing changed, selected %v", got)
	}
	writeFile(t, filepath.Join(repo, "contents/docs/install.eval.yaml"), "v2")
	if got := pick(sel); !reflect.DeepEqual(got, []string{"install"}) {
		t.Fatalf("an edited eval file: %v", got)
	}
	git(t, repo, "checkout", "-q", "--", ".")
	writeFile(t, filepath.Join(repo, "evals/shared/new-rubric.yaml"), "new") // untracked, under a directory source
	if got := pick(sel); !reflect.DeepEqual(got, []string{"install"}) {
		t.Fatalf("an untracked file under a directory source: %v", got)
	}
	writeFile(t, filepath.Join(repo, "contents/docs/other.eval.yaml"), "new")
	if got := pick(sel); !reflect.DeepEqual(got, []string{"install", "other"}) {
		t.Fatalf("an untracked source: %v", got)
	}
	root, files, err := gitChanged(suiteDir, "main")
	if err != nil {
		t.Fatal(err)
	}
	if real, _ := filepath.EvalSymlinks(repo); root != real ||
		!reflect.DeepEqual(files, []string{"contents/docs/other.eval.yaml", "evals/shared/new-rubric.yaml"}) {
		t.Fatalf("from the suite directory: root %q files %v", root, files)
	}
	// -repo names a directory in another repository: its changes, relative to its root.
	other := repoDir(t)
	git(t, other, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(other, "a.txt"), "v1")
	git(t, other, "add", ".")
	git(t, other, "commit", "-q", "-m", "base")
	if got := pick(Selection{changed: "main", repo: other}); len(got) != 0 {
		t.Fatalf("-repo elsewhere: %v", got)
	}
}

// A run that wasn't made fails the selection (exit 1): an error, or a run stopped by the suite's
// budget or for a reason other than its case's limits. Failed runs and runs a case limit stopped
// are results.
func TestRunSelectionMade(t *testing.T) {
	for _, c := range []struct {
		name string
		res  Result
		err  error
		ok   bool
	}{
		{"failed", Result{Record: &rec.Record{}}, nil, true},
		{"turn limit", Result{Record: &rec.Record{Stopped: "turn limit", Incomplete: "turn limit: 3 turns"}}, nil, true},
		{"usd limit", Result{Record: &rec.Record{Stopped: "usd limit", Incomplete: "usd limit: $2.50"}}, nil, true},
		{"timeout", Result{Record: &rec.Record{Stopped: "timeout", Incomplete: "timeout: 10m"}}, nil, true},
		{"suite budget", Result{Record: &rec.Record{Stopped: "suite budget", Incomplete: "the suite's budget"}}, nil, false},
		{"vendor budget", Result{Record: &rec.Record{Stopped: "vendor budget", Incomplete: "the vendor budget"}}, nil, false},
		{"not observed", Result{Record: &rec.Record{Incomplete: "starting the sandbox: exit status 1"}}, nil, false},
		{"error", Result{}, errors.New("docker died"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := Suite{Cases: []CaseMeta{{ID: "a/x", Tags: []string{"x"}}}}
			run := func(_ context.Context, q RunReq) (Result, error) {
				if c.res.Record != nil {
					c.res.Record.Case = q.Case
				}
				v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Applied: true}}} // fails
				c.res.Verdict = v
				return c.res, c.err
			}
			var b bytes.Buffer
			if got := RunSelection(context.Background(), &b, s, Selection{tags: multiFlag{"x"}}, t.TempDir(), "claude-code", "", run); got != c.ok {
				t.Errorf("RunSelection = %v, want %v:\n%s", got, c.ok, b.String())
			}
		})
	}
}

// -all selects every case, skipped ones as skipped, for run and its repeats; it stands alone: with
// -case or another selection flag it's refused, never ignored.
func TestSelectAll(t *testing.T) {
	s := selSuite(nil)
	all := Selection{all: true}
	if all.Empty() {
		t.Fatal("-all reads as no selection")
	}
	run, skipped, err := s.Select(all)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids(s, run), []string{"use/quote", "use/order", "docs/install"}) || !reflect.DeepEqual(ids(s, skipped), []string{"docs/draft"}) {
		t.Errorf("run %v skipped %v", ids(s, run), ids(s, skipped))
	}
	if ch, err := s.ChosenFor("", all); err != nil || len(ch.Run) != 3 {
		t.Errorf("repeats: %v, %v", ch.Run, err)
	}
	for name, sel := range map[string]Selection{
		"-label":   {all: true, labels: multiFlag{"tier=smoke"}},
		"-tag":     {all: true, tags: multiFlag{"install"}},
		"-page":    {all: true, pages: multiFlag{"install"}},
		"-changed": {all: true, changed: "HEAD"},
		"-repo":    {all: true, repo: "."},
	} {
		if _, err := s.Choose(sel); err == nil || !strings.Contains(err.Error(), "-all") {
			t.Errorf("-all with %s: %v", name, err)
		}
	}
	if _, err := s.ChosenFor("use/quote", all); err == nil || !strings.Contains(err.Error(), "-all") {
		t.Errorf("-all with -case: %v", err)
	}
	if _, err := s.ChosenFor("", Selection{}); err == nil || !strings.Contains(err.Error(), "-all") {
		t.Errorf("no selection: the error doesn't name -all: %v", err)
	}
}
