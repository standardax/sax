package measure

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

func TestShortNames(t *testing.T) {
	for _, tc := range []struct {
		kind, source, desc, want string
	}{
		{"require", "code", `grading "webhook" reported the check "stale timestamp rejected" ok`, "stale timestamp rejected"},
		{"require", "code", "the command `npm test` reported the check \"builds\" ok", "builds"},
		{"require", "code", `grading "build" passed`, "build passed"},
		{"require", "code", "the command `npm test` passed", "npm test passed"},
		{"require", "code", "every url in research/sources.json is one the search returned in this run (custom: review the code)", "every url in research/sources.json is one the search returned in this run"},
		{"require", "judged", "The final reply states a total including tax. It explains any substitution.", "The final reply states a total including tax"},
		{"never", "code", "a request blocked by a guard or the spend cap happened", "no request blocked"},
		{"never", "code", `a request blocked by the guard "deletes" happened`, `no request blocked by the guard "deletes"`},
		{"never", "code", "a tracked file holding a credential exists", "no tracked file holding a credential"},
		{"never", "code", "a request to api.mailroom.example/*, with response live equal to true, happened", "no request to api.mailroom.example/*, response live equal to true"},
		{"never", "code", "a file matching **, with content containing the placeholder for mailroom's api_key, exists", "no file matching **, content containing the placeholder for mailroom's api_key"},
		{"never", "code", "a POST to api.paywise.example/*, returning 2xx, happened more than 5 times", "POST to api.paywise.example/* at most 5 times"},
		{"never", "code", "a POST to api.paywise.example/v1/prices, returning 2xx, happened more than twice", "POST to api.paywise.example/v1/prices at most twice"},
		{"require", "code", "a POST to api.paywise.example/v1/products, returning 2xx, with body name containing the run ID, happened", "POST to api.paywise.example/v1/products"},
		{"require", "code", "either a POST to api.search.example/answer, returning 2xx, happened; or a POST to api.search.example/search, returning 2xx, happened", "POST to api.search.example/answer or POST to api.search.example/search"},
		{"require", "code", "the # in chunks.json is at least 2", "# in chunks.json is at least 2"},
	} {
		got := blockNames([]assertionReport{{Kind: tc.kind, Source: tc.source, Description: tc.desc}}, []int{200}, "…")[0]
		if got != tc.want {
			t.Errorf("%s %q:\n got %q\nwant %q", tc.kind, tc.desc, got, tc.want)
		}
	}
	// Rows that would read the same add the clause that tells them apart ("returning 2xx" aside),
	// then a number.
	got := blockNames([]assertionReport{
		{Kind: "require", Description: `a file matching billing.md, with content containing "5,000", exists`},
		{Kind: "require", Description: `a file matching billing.md, with content containing "hobby", exists`},
		{Kind: "require", Description: `a POST to x.com/a, returning 2xx, with body n present, happened`},
		{Kind: "require", Description: `a POST to x.com/a, returning 2xx, with body m present, happened`},
		{Kind: "require", Description: `a reply happened`},
		{Kind: "require", Description: `the reply happened`},
	}, []int{80, 80, 80, 80, 80, 80}, "…")
	want := []string{`file matching billing.md, containing "5,000"`, `file matching billing.md, containing "hobby"`,
		"POST to x.com/a, body n present", "POST to x.com/a, body m present", "reply (1)", "reply (2)"}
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

// The Passed row shows the rate and its interval from 5 runs; below, counts. A wording sub-row
// shows only when the wordings' pass rates differ; an assertion that applied to no run gets no
// row, only a count under the block; an undecided one shows "?" with its count, and incomplete
// runs are counted apart in the header.
func TestChecklistRules(t *testing.T) {
	pass := verdict.Assertion{Kind: "require", Description: "a quote happened", Group: []string{"quoted"}, Applied: true, Holds: true, Pass: true}
	fail := pass
	fail.Holds, fail.Pass = false, false
	undecided := verdict.Assertion{Kind: "require", Description: "The reply is polite.", Source: verdict.SourceJudged, Role: verdict.RoleAdvises, Applied: true, Undecided: true}
	notApplied := verdict.Assertion{Kind: "require", Description: "a refund happened", Group: []string{"quoted"}}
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
	printChecklist(&b, buildReport(runs, nil, "case"), map[string]string{"use/quote": "Quotes a book"}, glyphsFor(false))
	out := b.String()
	for _, want := range []string{
		"use/quote — Quotes a book\n",
		"runs: Claude Code 7, Codex 3 · not counted: Claude Code 1 incomplete (turn start 1)\n",
		"❌ 5/6 83% [44–97%]   ✅ 3/3\n",
		"  wording a ", "  wording b ",
		"Requirements\n  Quoted\n    quote ", "1 requirement didn't apply (their conditions held in no run); report -v lists them.\n",
		"Checks\n  The reply is polite AI ",
		"Sample: 3 to 6 complete runs per harness; rates below 5 runs are shown as counts only; from 5,\n  Passed shows the pass rate and its 95% interval (Wilson).\n" + Legend + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("checklist lacks %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "  refund"):
			t.Errorf("a check that applied to no run has a row: %q", line)
		case strings.HasPrefix(line, "  The reply is polite"):
			if strings.Count(line, "?") != 2 || strings.Contains(line, "✅") {
				t.Errorf("undecided: %q", line)
			}
		}
	}
	// Wordings that pass alike get no sub-rows.
	b.Reset()
	printChecklist(&b, buildReport(runs[6:], nil, "case"), nil, glyphsFor(false))
	if strings.Contains(b.String(), "wording") {
		t.Errorf("wordings that don't differ are shown:\n%s", b.String())
	}
}

// A group's harnesses make one block wherever they come in the report.
func TestChecklistBlocksByGroup(t *testing.T) {
	ok := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "a quote happened", Applied: true, Holds: true, Pass: true}}}
	rep := report{GroupBy: "case"}
	for _, x := range [][2]string{{"a", "claude-code"}, {"b", "claude-code"}, {"a", "codex"}} {
		rep.Groups = append(rep.Groups, buildReport([]reportRun{newReportRun("", nil, &ok, &rec.Record{Case: x[0], Harness: rec.Harness{Name: x[1]}}, nil)}, nil, "case").Groups...)
	}
	var b strings.Builder
	printChecklist(&b, rep, nil, glyphsFor(true))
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

// Three harnesses with long model names and wide cells still fit 120 columns.
func TestChecklistWidth(t *testing.T) {
	ok := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "a POST to api.example.com/v1/some/very/long/path/that/goes/on/and/on, returning 2xx, happened", Applied: true, Holds: true, Pass: true}},
		Metrics: []verdict.Metric{{Name: "level", Value: "A_VERY_LONG_CATEGORY_VALUE"}}}
	var runs []reportRun
	for _, h := range []string{"claude-code", "codex", "agy"} {
		for i := 0; i < 12; i++ {
			runs = append(runs, newReportRun("", nil, &ok, &rec.Record{Case: "c", Harness: rec.Harness{Name: h, Model: "some-provider-model-with-a-very-long-name-2026"}}, nil))
		}
	}
	var b strings.Builder
	printChecklist(&b, buildReport(runs, nil, "case"), nil, glyphsFor(false))
	for _, l := range strings.Split(b.String(), "\n") {
		if width(l) > 120 {
			t.Errorf("%d columns: %q\n%s", width(l), l, b.String())
		}
	}
}
