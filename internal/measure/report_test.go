package measure

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// writeRun writes a run folder as sax run would: record.json and verdict.json.
func writeRun(t *testing.T, dir string, r rec.Record, v *verdict.Run) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "record.json"), r); err != nil {
		t.Fatal(err)
	}
	if v != nil {
		if err := writeJSON(filepath.Join(dir, "verdict.json"), v); err != nil {
			t.Fatal(err)
		}
	}
	// A run folder's own subfolders (the workspace) are never read as runs.
	_ = os.MkdirAll(filepath.Join(dir, "work", "nested"), 0o755)
	_ = writeJSON(filepath.Join(dir, "work", "nested", "record.json"), rec.Record{Case: "decoy"})
}

func fixtureVerdict(pass bool, level any, advisePass bool) verdict.Run {
	return verdict.Run{
		Assertions: []verdict.Assertion{
			{Kind: "require", Proves: true, Description: "a quote happened", Applied: true, Holds: pass, Pass: pass, Source: "code", Role: "decides"},
			{Kind: "never", Description: "production was called", Applied: true, Pass: true, Source: "code", Role: "decides"},
			{Kind: "require", Proves: true, Description: "explains the substitution", Applied: true, Pass: advisePass, Holds: advisePass, Source: "judged", Role: "advises"},
		},
		Metrics: []verdict.Metric{
			{Name: "shipping level", Value: level},
			{Name: "asked", Value: !pass},
			{Name: "searches", Value: 2.0},
		},
	}
}

func TestReportAggregates(t *testing.T) {
	root := t.TempDir()
	// use/quote on Claude Code: 7 runs over two wordings, one stopped by its timeout, one that
	// couldn't be judged.
	levels := []any{"GROUND_HD", "GROUND_HD", "GROUND_BUS", "none", "GROUND_HD", "GROUND_HD"}
	passes := []bool{true, true, false, false, true, true}
	for i := range levels {
		w := []string{"task", "cheapest"}[i%2]
		v := fixtureVerdict(passes[i], levels[i], i%3 != 0)
		writeRun(t, filepath.Join(root, "use_quote", "claude-code", fmt.Sprint(i)),
			rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "claude-code", Model: "claude-sonnet-5-5"}, Wording: w, CostUSD: 0.5, AgentUSD: 0.5}, &v)
	}
	writeRun(t, filepath.Join(root, "use_quote", "claude-code", "6"),
		rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "claude-code"}, Wording: "task", Incomplete: "timeout: the run passed", Stopped: "timeout", CostUSD: 1, AgentUSD: 1},
		&verdict.Run{})
	// Codex: three runs, with their tokens, their model unpriced.
	for i := 0; i < 3; i++ {
		v := fixtureVerdict(true, "GROUND_BUS", true)
		v.Notes = []string{"codex turn start: 1000 input (200 cached), 50 output (10 reasoning) tokens", "no price for model gpt-x: the run's cost is left at $0"}
		if i == 0 {
			v.Metrics = v.Metrics[:2] // no "searches": a run without a value
		}
		writeRun(t, filepath.Join(root, "use_quote", "codex", fmt.Sprint(i)),
			rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "codex", Model: "gpt-x"}, Wording: "task", AgentUnpriced: "gpt-x",
				Turns: []rec.Turn{{Name: "start", N: 1, Usage: &rec.Usage{Input: 1000, Cached: 200, Output: 50, Reasoning: 10}}}}, &v)
	}
	// Another case with a label, and a run without verdict.json.
	writeRun(t, filepath.Join(root, "use_other", "claude-code", "0"),
		rec.Record{Case: "use/other", Harness: rec.Harness{Name: "claude-code"}, Wording: "w"}, nil)

	s := Suite{Cases: []CaseMeta{
		{ID: "use/quote", Labels: map[string]string{"tier": "smoke"}},
		{ID: "use/other", Labels: map[string]string{"tier": "full"}},
	}}
	runs, picks, err := loadRuns([]string{root}, s.Labels())
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 11 || len(picks) != 0 {
		t.Fatalf("loaded %d runs, %d picks", len(runs), len(picks))
	}
	rep := buildReport(runs, nil, "")
	if len(rep.Groups) != 3 {
		t.Fatalf("groups: %d", len(rep.Groups))
	}
	var cc, cx, other groupReport
	for _, g := range rep.Groups {
		switch {
		case g.Group == "use/quote" && g.Harness == "claude-code":
			cc = g
		case g.Group == "use/quote" && g.Harness == "codex":
			cx = g
		case g.Group == "use/other":
			other = g
		}
	}
	if cc.Runs != 7 || cc.Incomplete != 1 || cc.Pass.K != 4 || cc.Pass.N != 6 || cc.Stopped["timeout"] != 1 {
		t.Fatalf("claude-code: %+v", cc)
	}
	if lo, hi := wilson(4, 6); cc.Pass.Lo != lo || cc.Pass.Hi != hi || cc.Pass.TooFew {
		t.Errorf("interval %+v", cc.Pass)
	}
	if len(cc.Wordings) != 2 || cc.Wordings[0].Wording != "cheapest" || cc.Wordings[0].Pass.N != 3 || cc.Wordings[1].Incomplete != 1 {
		t.Errorf("wordings %+v", cc.Wordings)
	}
	if len(cc.Deciding) != 2 || len(cc.Advising) != 1 {
		t.Fatalf("deciding %d advising %d", len(cc.Deciding), len(cc.Advising))
	}
	if a := cc.Deciding[0]; a.Description != "a quote happened" || a.Pass.K != 4 || a.Pass.N != 6 {
		t.Errorf("deciding %+v", a)
	}
	if a := cc.Advising[0]; a.Source != "judged" || a.Pass.K != 4 || a.Pass.N != 6 {
		t.Errorf("advising %+v", a)
	}
	var level, asked, searches metricReport
	for _, m := range cc.Metrics {
		switch m.Name {
		case "shipping level":
			level = m
		case "asked":
			asked = m
		case "searches":
			searches = m
		}
	}
	if level.Type != "category" || len(level.Categories) != 3 || level.Categories[0].Value != "GROUND_HD" || level.Categories[0].N != 4 ||
		level.Categories[0].Share != 4.0/6 {
		t.Errorf("categorical: %+v", level)
	}
	if asked.Type != "bool" || asked.Bool.K != 2 || asked.Bool.N != 6 {
		t.Errorf("bool: %+v", asked)
	}
	if searches.Type != "number" || searches.Number.Mean != 2 || searches.Number.N != 6 {
		t.Errorf("number: %+v", searches)
	}
	if cc.Cost.TotalUSD != 4 || cc.Cost.PerRun.Max != 1 {
		t.Errorf("cost %+v", cc.Cost)
	}
	if !cx.Pass.TooFew || cx.Cost.TokenRuns != 3 || cx.Cost.Tokens.Input != 3000 || cx.Cost.Unpriced != 3 {
		t.Errorf("codex %+v", cx)
	}
	for _, m := range cx.Metrics {
		if want := map[string]int{"searches": 1}[m.Name]; m.Missing != want {
			t.Errorf("codex %s: %d runs without a value, want %d", m.Name, m.Missing, want)
		}
	}
	if searches.Missing != 0 {
		t.Errorf("claude-code searches: %d runs without a value", searches.Missing)
	}
	if other.Errors != 1 || other.Pass.N != 0 {
		t.Errorf("a run without verdict.json is counted apart: %+v", other)
	}

	// Grouped by a label.
	rep = buildReport(runs, nil, "tier")
	names := map[string]int{}
	for _, g := range rep.Groups {
		names[g.Group+" "+g.Harness] = g.Runs
	}
	if names["tier=smoke claude-code"] != 7 || names["tier=smoke codex"] != 3 || names["tier=full claude-code"] != 1 {
		t.Errorf("groups by label: %v", names)
	}

	// The text and the JSON.
	var b bytes.Buffer
	if err := RunReport(&b, s, []string{root}, ReportOptions{GroupBy: "case", Verbose: true}); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"use/quote\nruns: Claude Code 7, Codex 3 · not counted: Claude Code 1 incomplete (timeout 1)\n",
		"Passed                                        ❌ 4/6                      ✅ 3/3\n",
		"  wording: cheapest ",
		"  shipping level                              GROUND_HD (4/6), +2 more    GROUND_BUS (3/3)\n",
		"Checks (advisory)\n  explains the substitution (AI) [require · judged]\n",
		"  searches                                    2.00 (med 2, 2–2)           2.00 (med 2, 2–2)\n    no value in 1 run (Codex)\n",
		"Sample: 1 run (0 complete, 1 error)\n",
		"(3 runs' agent spend\n        unknown, counted as $0)",
		"  agent input tokens (cached)                 –                           3,000 (600 cached)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report text lacks %q:\n%s", want, out)
		}
	}
	b.Reset()
	if err := RunReport(&b, s, []string{root}, ReportOptions{GroupBy: "case", JSON: true}); err != nil {
		t.Fatal(err)
	}
	var back report
	if err := json.Unmarshal(b.Bytes(), &back); err != nil || len(back.Groups) != 3 {
		t.Fatalf("JSON: %v %d", err, len(back.Groups))
	}
}

// report shows the agent's and the judge's spend apart, and the total.
func TestReportSplitsAgentAndJudgeSpend(t *testing.T) {
	ok := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Applied: true, Holds: true, Pass: true}}}
	runs := []reportRun{
		newReportRun("a", nil, &ok, &rec.Record{Case: "c", Harness: rec.Harness{Name: "claude-code"}, CostUSD: 1.5, AgentUSD: 1, JudgeUSD: 0.5}, nil),
		newReportRun("b", nil, &ok, &rec.Record{Case: "c", Harness: rec.Harness{Name: "claude-code"}, CostUSD: 2, AgentUSD: 2}, nil),
		newReportRun("c", nil, &ok, &rec.Record{Case: "c", Harness: rec.Harness{Name: "claude-code"}, CostUSD: 1, AgentUSD: 1, JudgeUnpriced: "judge-x"}, nil),
	}
	rep := buildReport(runs, nil, "case")
	c := rep.Groups[0].Cost
	if c.TotalUSD != 4.5 || c.AgentUSD != 4 || c.JudgeUSD != 0.5 || c.JudgeUnpriced != 1 {
		t.Fatalf("cost %+v", c)
	}
	var b strings.Builder
	printChecklist(&b, rep, nil, checklistOpts{verbose: true})
	if !strings.Contains(b.String(), "  total spend (agent + judge)   $4.50 ($4.00 + $0.50)") || !strings.Contains(b.String(), "Cost:   $4.50 total · $4.00 (Claude Code) · $0.50 (judge) (1 run's judging spend unknown, counted as\n") {
		t.Fatalf("report:\n%s", b.String())
	}
}

// A never assertion reads "never: …", in report and fix.
func TestNeverAssertionWording(t *testing.T) {
	never := assertionReport{Kind: "never", Description: "production was called", Applied: 8, Pass: rateOf(8, 8)}
	// report -v's description says it's a never assertion.
	var b strings.Builder
	t1 := table{}
	checkRows(&t1, textfmt.For(false), []column{{pass: rateOf(8, 8), deciding: []assertionReport{never}}}, true)
	t1.print(&b, "…")
	if !strings.Contains(b.String(), "  never: production was called [never · code]  ✅ 8/8\n    never: production was called\n") {
		t.Fatalf("report -v:\n%s", b.String())
	}
	// fix's checklist names it the same, passed in both arms.
	b.Reset()
	printFixReport(&b, FixOutput{Baseline: fixArmReport{Deciding: fileAssertions([]assertionReport{never})}, Cand: fixArmReport{Deciding: fileAssertions([]assertionReport{never})}}, false)
	if !regexp.MustCompile(`(?m)^  never: production was called +✅ 8/8 +✅ 8/8$`).MatchString(b.String()) {
		t.Fatalf("fix:\n%s", b.String())
	}
}

// A record's Turn.Usage is its tokens; the note a release keeps beside it isn't counted again.
func TestReportReadsStructuredUsage(t *testing.T) {
	v := fixtureVerdict(true, "GROUND_BUS", true)
	v.Notes = []string{"codex turn start: 1000 input (200 cached), 50 output (10 reasoning) tokens"}
	r := &rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "codex"}, Turns: []rec.Turn{
		{Name: "start", N: 1, Usage: &rec.Usage{Input: 1000, Cached: 200, Output: 50, Reasoning: 10}},
		{Name: "2", N: 2, Usage: &rec.Usage{Input: 10, Cached: 1, Output: 5, Reasoning: 1}},
	}}
	got := newReportRun("", nil, &v, r, nil)
	if !got.HasTokens || got.Tokens != (llm.Tokens{Input: 1010, Cached: 201, Output: 55, Reasoning: 11}) {
		t.Fatalf("tokens %+v (has %v)", got.Tokens, got.HasTokens)
	}
	// A record without Usage has no tokens, whatever its notes say.
	got = newReportRun("", nil, &v, &rec.Record{Case: "use/quote"}, nil)
	if got.HasTokens || got.Tokens != (llm.Tokens{}) {
		t.Fatalf("tokens from the notes: %+v", got.Tokens)
	}
}

// TestPrintRunTimeout: a run the timeout stopped prints as incomplete, saying so.
func TestPrintRunTimeout(t *testing.T) {
	var b bytes.Buffer
	PrintRun(&b, &rec.Record{Case: "limits/timeout", Stopped: "timeout", Incomplete: "timeout: the run took longer than 200ms"}, verdict.Run{})
	if !strings.Contains(b.String(), "INCOMPLETE (stopped by the timeout)") {
		t.Fatalf("PrintRun: %s", b.String())
	}
}

// report, -failures and -reclassify read run files as results does: a null verdict.json or
// classification.json, or a record.json of a newer schema, is refused, never read as an empty
// (passed) value.
func TestRunFilesCheckedAsResultsDoes(t *testing.T) {
	for _, tc := range []struct{ file, body string }{
		{"verdict.json", "null"},
		{"record.json", `{"case":"use/x","schema_version":99}`},
		{"classification.json", " null "},
	} {
		root := t.TempDir()
		dir := filepath.Join(root, "use_x", "claude-code", "0")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if tc.file != "classification.json" {
			os.WriteFile(filepath.Join(dir, "record.json"), []byte(`{"case":"use/x","schema_version":4}`), 0o600)
			os.WriteFile(filepath.Join(dir, "verdict.json"), []byte(`{"assertions":[],"schema_version":4}`), 0o600)
		}
		os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.body), 0o600)
		if _, _, err := loadRuns([]string{root}, nil); err == nil {
			t.Errorf("%s %s: read", tc.file, tc.body)
		}
		if tc.file == "classification.json" {
			if _, _, err := readPickRuns(root); err == nil {
				t.Errorf("readPickRuns: a null classification.json read")
			}
		}
	}
}

// report and -reclassify find runs as every reader does (runfiles.CommittedRuns): a pick study
// saved in an agent's workspace (its snapshot, or the live workspace of a run that crashed) is
// never read, counted, charged for or rewritten.
func TestNestedPickRunsUnread(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const cl = `{"schema_version":4,"study":"s","prompt":"p","harness":"memory","mode":"memory","classified":true}`
	write("s/p/memory/0/classification.json", cl)
	write("s/p/claude-code/0/record.json", `{"case":"pick/s","schema_version":4}`)
	write("s/p/claude-code/0/classification.json", cl)
	write("s/p/claude-code/0/snap/work/saved/0/classification.json", cl)
	write("s/p/claude-code/1/proxy/out/ca.pem", "ca")
	write("s/p/claude-code/1/work/saved/0/classification.json", cl)
	runs, _, err := readPickRuns(root)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, r := range runs {
		rel, _ := filepath.Rel(root, r.Dir)
		dirs = append(dirs, filepath.ToSlash(rel))
	}
	if strings.Join(dirs, ",") != "s/p/claude-code/0,s/p/memory/0" {
		t.Errorf("read %v", dirs)
	}
	_, picks, err := loadRuns([]string{root}, nil)
	if err != nil || len(picks) != 2 {
		t.Errorf("report read %d pick runs: %v", len(picks), err)
	}
}

// The report's cost line names the models a run's spend was priced for at a price from -prices
// (record.json's custom_prices), each once, and only in the blocks whose runs used one.
func TestCostLineNamesCustomPrices(t *testing.T) {
	root := t.TempDir()
	for i := range 2 {
		v := fixtureVerdict(true, "GROUND_HD", true)
		writeRun(t, filepath.Join(root, "use_quote", "codex", fmt.Sprint(i)), rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "codex", Model: "gpt-mini-x"},
			CostUSD: 0.1, AgentUSD: 0.1, CustomPrices: []rec.CustomPrice{{Model: "gpt-mini-x", Price: "gpt-mini-x: not in sax's table: ..."}}}, &v)
	}
	v := fixtureVerdict(true, "GROUND_HD", true)
	writeRun(t, filepath.Join(root, "use_quote", "claude-code", "0"), rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "claude-code", Model: "claude-sonnet-5-5"},
		CostUSD: 0.2, AgentUSD: 0.2}, &v)
	runs, _, err := loadRuns([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep := buildReport(runs, nil, "")
	var cx, cc []groupReport
	for _, g := range rep.Groups {
		if g.Harness == "codex" {
			cx = append(cx, g)
		} else {
			cc = append(cc, g)
		}
	}
	if got := costLine(cx, textfmt.Glyphs{Sep: "|"}); !strings.HasSuffix(got, " (priced from -prices, not sax's table: gpt-mini-x)") {
		t.Errorf("codex: %q", got)
	}
	if got := costLine(cc, textfmt.Glyphs{Sep: "|"}); strings.Contains(got, "-prices") {
		t.Errorf("claude code: %q", got)
	}
}

// The Passed row says how many runs weren't graded when none was, never "--" beside requirements
// that passed; a column whose runs were void stays "--".
func TestPassedCellNotGraded(t *testing.T) {
	req := assertionReport{Kind: "require", Description: "read the answer", Applied: 1, Pass: rateOf(1, 1)}
	t1 := table{}
	checkRows(&t1, textfmt.For(false), []column{{notGraded: 1, deciding: []assertionReport{req}}, {deciding: []assertionReport{req}}}, false)
	if len(t1.rows) == 0 || t1.rows[0].label != "Passed" || strings.Join(t1.rows[0].cells, "|") != "1 not graded|"+textfmt.For(false).None {
		t.Fatalf("Passed row: %+v", t1.rows)
	}
}
