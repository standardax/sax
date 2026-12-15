package measure

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// An unnamed row is its description on one line, with sax's own wording of a grading or command
// check or a Custom label taken off; a never one reads "never: …"; rows that read the same are
// numbered.
func TestShortNames(t *testing.T) {
	for _, tc := range []struct {
		kind, source, desc, want string
	}{
		{"require", "code", `grading "webhook" reported the check "stale timestamp rejected" ok`, "stale timestamp rejected"},
		{"require", "code", "the command `npm test` reported the check \"builds\" ok", "builds"},
		{"require", "code", `grading "build" passed`, "build passed"},
		{"require", "code", "the command `npm test` passed", "npm test passed"},
		{"never", "code", `grading "build" passed`, "never: build passed"},
		{"require", "code", "every url in research/sources.json is one the search returned in this run (custom: review the code)", "every url in research/sources.json is one the search returned in this run"},
		{"never", "code", "the body leaks a key (custom: review the code)", "never: the body leaks a key"},
		{"require", "judged", "The final reply states a total including tax.\n  It explains any substitution.", "The final reply states a total including tax. It explains any substitution."},
		{"never", "code", "a request blocked by a guard or the spend cap happened", "never: a request blocked by a guard or the spend cap happened"},
		{"never", "code", "a POST to api.paywise.example/*, returning 2xx, happened more than 5 times", "never: a POST to api.paywise.example/*, returning 2xx, happened more than 5 times"},
		{"require", "code", "either a POST to api.search.example/answer, returning 2xx, happened; or a POST to api.search.example/search, returning 2xx, happened", "either a POST to api.search.example/answer, returning 2xx, happened; or a POST to api.search.example/search, returning 2xx, happened"},
	} {
		got := blockNames([]assertionReport{{Kind: tc.kind, Source: tc.source, Description: tc.desc}}, []int{200}, "…")[0]
		if got != tc.want {
			t.Errorf("%s %q:\n got %q\nwant %q", tc.kind, tc.desc, got, tc.want)
		}
	}
	// Cut to the column; rows that then read the same are numbered, within the width.
	got := blockNames([]assertionReport{
		{Kind: "require", Description: `a file matching billing.md, with content containing "5,000", exists`},
		{Kind: "require", Description: `a file matching billing.md, with content containing "hobby", exists`},
		{Kind: "require", Description: `a reply happened`},
	}, []int{40, 40, 40}, "...")
	want := []string{`a file matching billing.md, with... (1)`, `a file matching billing.md, with... (2)`, "a reply happened"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("collisions:\n got %q\nwant %q", got, want)
	}
}

func TestModelName(t *testing.T) {
	for in, want := range map[string]string{
		"claude-sonnet-5-5":           "Sonnet 5.5",
		"claude-opus-4-5-20251101":    "Opus 4.5",
		"gpt-6.2-sol":                 "GPT-6.2 Sol",
		"gemini-4-neon-medium":        "Gemini 4 Neon Medium",
		"m":                           "m",
		"openai:gpt-x--":              "openai:gpt-x--",
		"claude-haiku-4-5":            "Haiku 4.5",
		"gemini-3.1-pro-preview":      "Gemini 3.1 Pro Preview",
		"accounts/fireworks/kimi-k2":  "Kimi K2", // a provider path: its last part
		"anthropic/claude-sonnet-5-5": "Sonnet 5.5",
		"openai/gpt-6.1-sol":          "GPT-6.1 Sol",
	} {
		if got := modelName(in); got != want {
			t.Errorf("modelName(%q) = %q, want %q", in, got, want)
		}
	}
}

// The Passed row shows counts, whatever the sample (no rates, no intervals). A wording sub-row
// shows only when the wordings' pass rates differ; an assertion that applied to no run gets no
// row, only a count under the block; an undecided one shows "?" with its count, and incomplete
// runs are counted apart in the header.
func TestChecklistRules(t *testing.T) {
	pass := verdict.Assertion{Kind: "require", Proves: true, Description: "a quote happened", Group: []string{"quoted"}, Applied: true, Holds: true, Pass: true}
	fail := pass
	fail.Holds, fail.Pass = false, false
	undecided := verdict.Assertion{Kind: "require", Proves: true, Description: "The reply is polite.", Source: verdict.SourceJudged, Role: verdict.RoleAdvises, Applied: true, Undecided: true}
	notApplied := verdict.Assertion{Kind: "require", Proves: true, Description: "a refund happened", Group: []string{"quoted"}}
	run := func(h, wording string, a verdict.Assertion, incomplete string) reportRun {
		v := verdict.Run{Assertions: []verdict.Assertion{a, undecided, notApplied}}
		return newReportRun("", nil, &v, &rec.Record{Case: "use/quote", Harness: rec.Harness{Name: h, Model: "claude-sonnet-5-5"}, Wording: wording, Incomplete: incomplete}, nil)
	}
	var runs []reportRun
	for i := 0; i < 6; i++ {
		a := pass
		if i == 5 {
			a = fail
		}
		runs = append(runs, run("claude-code", []string{"a", "b"}[i%2], a, ""))
	}
	runs = append(runs, run("claude-code", "a", pass, "turn start: no reply"))
	for i := 0; i < 3; i++ {
		runs = append(runs, run("codex", "a", pass, ""))
	}
	var b strings.Builder
	printChecklist(&b, buildReport(runs, nil, "case"), map[string]string{"use/quote": "Quotes a book"}, checklistOpts{plain: false})
	out := b.String()
	for _, want := range []string{
		"use/quote — Quotes a book\n",
		"runs: Claude Code 7, Codex 3 · not counted: Claude Code 1 incomplete (turn start 1)\n",
		"Passed                       ❌ 5/6                 ✅ 3/3\n",
		"  wording: a ", "  wording: b ",
		"Requirements (decide pass/fail)\n  Quoted\n    a quote happened ", "1 requirement didn't apply (their conditions held in no run); report -v lists them.\n",
		"Checks (advisory)\n  The reply is polite. (AI) ",
		"? 0/0 (+6 undecided)",
		"\nCost:   $0.00 total · $0.00 (Claude Code) · $0.00 (Codex) · $0.00 (judge)\n" +
			"Sample: 3 to 7 runs per harness (9 complete, 1 incomplete, 0 errors) · detail: -v, -failures, -runs\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("checklist lacks %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.Contains(line, "a refund happened"):
			t.Errorf("a check that applied to no run has a row: %q", line)
		case strings.HasPrefix(line, "  The reply is polite"):
			if strings.Count(line, "undecided") != 2 || strings.Contains(line, "✅") || strings.Contains(line, "❌") {
				t.Errorf("undecided: %q", line)
			}
		}
	}
	// No percentage or interval anywhere, whatever the sample.
	if strings.Contains(out, "%") || strings.Contains(out, "Wilson") {
		t.Errorf("a percentage or an interval:\n%s", out)
	}
	// A decided run that failed makes the undecided cell ❌.
	if got := assertionCell(textfmt.For(false), &assertionReport{AssertionReport: runfiles.AssertionReport{Applied: 3, Undecided: 1, Pass: rateOf(1, 2)}}); got != "❌ 1/2 (+1 undecided)" {
		t.Errorf("undecided with a failure: %q", got)
	}
	// Wordings that pass alike get no sub-rows.
	b.Reset()
	printChecklist(&b, buildReport(runs[6:], nil, "case"), nil, checklistOpts{plain: false})
	if strings.Contains(b.String(), "wording") {
		t.Errorf("wordings that don't differ are shown:\n%s", b.String())
	}
}

// A group's harnesses make one block wherever they come in the report.
func TestChecklistBlocksByGroup(t *testing.T) {
	ok := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "a quote happened", Applied: true, Holds: true, Pass: true}}}
	rep := report{GroupBy: "case"}
	for _, x := range [][2]string{{"a", "claude-code"}, {"b", "claude-code"}, {"a", "codex"}} {
		rep.Groups = append(rep.Groups, buildReport([]reportRun{newReportRun("", nil, &ok, &rec.Record{Case: x[0], Harness: rec.Harness{Name: x[1]}}, nil)}, nil, "case").Groups...)
	}
	var b strings.Builder
	printChecklist(&b, rep, nil, checklistOpts{plain: true})
	heads := 0
	for _, l := range strings.Split(b.String(), "\n") {
		if l == "a" {
			heads++
		}
	}
	if heads != 1 || !strings.Contains(b.String(), "Claude Code   Codex") || !strings.Contains(b.String(), "Total: 2 cases") {
		t.Errorf("blocks:\n%s", b.String())
	}
}

// Three harnesses with long model names and wide cells still fit 100 columns, in the checklist and
// in report -v.
func TestChecklistWidth(t *testing.T) {
	ok := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "a POST to api.example.com/v1/some/very/long/path/that/goes/on/and/on, returning 2xx, happened", Applied: true, Holds: true, Pass: true}},
		Metrics: []verdict.Metric{{Name: "level", Value: "A_VERY_LONG_CATEGORY_VALUE"}}}
	var runs []reportRun
	for _, h := range []string{"claude-code", "codex", "agy"} {
		for i := 0; i < 12; i++ {
			runs = append(runs, newReportRun("", nil, &ok, &rec.Record{Case: "c", Harness: rec.Harness{Name: h, Model: "some-provider-model-with-a-very-long-name-2026"}}, nil))
		}
	}
	var b strings.Builder
	printChecklist(&b, buildReport(runs, nil, "case"), nil, checklistOpts{plain: false})
	for _, l := range strings.Split(b.String(), "\n") {
		if width(l) > 100 {
			t.Errorf("%d columns: %q\n%s", width(l), l, b.String())
		}
	}
	// report -v keeps to 100: long cost, token and metric cells go on a second line.
	for i := range runs {
		runs[i].Tokens, runs[i].HasTokens = llm.Tokens{Input: 274175, Cached: 209973, Output: 2129, Reasoning: 17}, true
		runs[i].Judge = llm.Usage{Calls: 3, InputTokens: 23130, OutputTokens: 1182,
			ByModel: map[string]llm.Usage{"anthropic/claude-opus-5-5": {Calls: 3, InputTokens: 23130, OutputTokens: 1182}}}
		runs[i].Metrics = append(runs[i].Metrics, verdict.Metric{Name: "cost", Value: 0.0057 + float64(i)/1000})
	}
	b.Reset()
	printChecklist(&b, buildReport(runs, nil, "case"), nil, checklistOpts{verbose: true})
	for _, l := range strings.Split(b.String(), "\n") {
		if width(l) > 100 {
			t.Errorf("-v: %d columns: %q\n%s", width(l), l, b.String())
		}
	}
	if !strings.Contains(b.String(), "  judge (claude-opus-5-5) ") {
		t.Errorf("-v: no judge row:\n%s", b.String())
	}
}

// Line 2 names the sax revision every run recorded; mixed when they differ; nothing for runs from
// before sax recorded it.
func TestChecklistSaxRevision(t *testing.T) {
	ok := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "a quote happened", Applied: true, Holds: true, Pass: true}}}
	run := func(rev string) reportRun {
		return newReportRun("", nil, &ok, &rec.Record{Case: "c", Harness: rec.Harness{Name: "claude-code"}, SaxRev: rev}, nil)
	}
	for _, tc := range []struct {
		revs []string
		want string
	}{
		{[]string{"1a2b3c4d", "1a2b3c4d"}, "2 runs · sax 1a2b3c4d\n"},
		{[]string{"1a2b3c4d", "5e6f7a8b"}, "2 runs · mixed sax revisions (2)\n"},
		{[]string{"1a2b3c4d", ""}, "2 runs · mixed sax revisions (2)\n"},
		{[]string{"", ""}, "c\n2 runs\n"},
	} {
		var runs []reportRun
		for _, r := range tc.revs {
			runs = append(runs, run(r))
		}
		var b strings.Builder
		printChecklist(&b, buildReport(runs, nil, "case"), nil, checklistOpts{})
		if !strings.Contains(b.String(), tc.want) {
			t.Errorf("%q: lacks %q:\n%s", tc.revs, tc.want, b.String())
		}
	}
}

// A metric a run recorded twice counts once (its first value); report -v says how many runs did.
func TestChecklistMetricRecordedTwice(t *testing.T) {
	v := verdict.Run{Metrics: []verdict.Metric{{Name: "calls", Value: 1.0}, {Name: "calls", Value: 5.0}}}
	runs := []reportRun{
		newReportRun("", nil, &v, &rec.Record{Case: "c", Harness: rec.Harness{Name: "claude-code"}}, nil),
		newReportRun("", nil, &v, &rec.Record{Case: "c", Harness: rec.Harness{Name: "claude-code"}}, nil),
	}
	var b strings.Builder
	printChecklist(&b, buildReport(runs, nil, "case"), nil, checklistOpts{verbose: true})
	if !strings.Contains(b.String(), "  calls                         1.00 (med 1, 1–1)\n    recorded twice in 2 runs; the first value counts\n") {
		t.Errorf("-v:\n%s", b.String())
	}
}
