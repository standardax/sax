package measure

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// writeQuoteRuns writes a case's runs on two harnesses: claude-code's pass; codex's 0 fails a
// require that matched nothing (a 400 with a long JSON body) and a judged check, 1 only the check.
func writeQuoteRuns(t *testing.T, dir string, body string) {
	t.Helper()
	req := verdict.Assertion{Kind: "require", Proves: true, Name: "priced a print job", Description: "a POST to api.x.example/quote, returning 2xx, happened", Applied: true}
	chk := verdict.Assertion{Kind: "require", Proves: true, Name: "reply explains the total", Description: "The reply states the total.", Source: verdict.SourceJudged,
		Role: verdict.RoleAdvises, Applied: true}
	failedChk := chk
	failedChk.Reason, failedChk.Evidence = "The reply gives no total.", []string{"[request 0]", "no total"}
	passed := func(a verdict.Assertion) verdict.Assertion { a.Pass = true; return a }
	for i := 0; i < 2; i++ {
		writeFailRun(t, filepath.Join(dir, "use_quote", "claude-code", fmt.Sprint(i)), rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "claude-code", Model: "claude-sonnet-5-5"}},
			&verdict.Run{Assertions: []verdict.Assertion{passed(req), passed(chk)}})
	}
	turns := []rec.Turn{{N: 1, Name: "start", Reply: "No total.\n\nThe sandbox said no."}}
	writeFailRun(t, filepath.Join(dir, "use_quote", "codex", "1"), rec.Record{Case: "use/quote", Wording: "cheapest", Harness: rec.Harness{Name: "codex", Model: "gpt-6.2-sol"},
		Turns: turns}, &verdict.Run{Assertions: []verdict.Assertion{passed(req), failedChk}})
	writeFailRun(t, filepath.Join(dir, "use_quote", "codex", "0"), rec.Record{Case: "use/quote", Wording: "task", Harness: rec.Harness{Name: "codex", Model: "gpt-6.2-sol"},
		Requests: []rec.Request{{Method: "POST", URL: "https://api.x.example/quote", Status: 400, Turn: "start", Body: []byte(body),
			RespBody: []byte(`["No shipping option found"]`)}},
		Turns: turns}, &verdict.Run{Assertions: []verdict.Assertion{req, failedChk}})
}

// The text, by assertion: the header counts runs, the table holds only what failed, each failing
// assertion says in how many runs it failed, then each sample run's evidence (the request's body
// as compact JSON hard-wrapped within 100 columns, the judge's reason, the reply, the files in
// the run's folder). No line is wider than 100 columns but a run's folder.
func TestFailuresTextLayout(t *testing.T) {
	dir := t.TempDir()
	body := `{"line_items": [{"quantity": 50, "page_count": 240, "pod_package_id": "0600X0900BWSTDPB060UW444MXX"}], "shipping_option": "GROUND", "shipping_address": {"city": "Mountain View", "state_code": "CA"}}`
	writeQuoteRuns(t, dir, body)
	out := failuresText(t, store.Local{}, []string{dir}, false)
	run := func(n string) string { return filepath.Join(dir, "use_quote", "codex", n) }
	for _, want := range []string{
		"use/quote — Failures\n4 runs read · 1 run failed requirements · 2 runs failed checks\n",
		"Failed requirements (decide pass/fail)\n  priced a print job ",
		"Failed checks (advisory)\n  reply explains the total (AI) ",
		"Req failed: priced a print job · 1 of 4 runs\n  " + run("0"),
		"    Last failed requests (turn start):\n      req 0: POST api.x.example/quote -> 400\n        sent: {\"line_items\":[{\"quantity\":50,",
		"        got:  [\"No shipping option found\"]\n",
		"Check failed: reply explains the total (AI) · 2 of 4 runs\n  " + run("0"),
		"    judge: The reply gives no total.\n    evidence: [request 0] · \"no total\"\n",
		"    Reply (turn start):\n      No total.\n      The sandbox said no.\n    Files: record.json, verdict.json\n",
		"\n  " + run("1"),
		"wording: cheapest\n",
		"Sample: 2 runs per harness (4 complete, 0 errors) · rules: -v · raw JSON: -json\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, "Req failed:") > strings.Index(out, "Check failed:") {
		t.Errorf("the requirement isn't first:\n%s", out)
	}
	if strings.Contains(out, "no production") || strings.Contains(out, "narration") || strings.Contains(out, "shown") {
		t.Errorf("a passing row, the narration or a cut:\n%s", out)
	}
	compact := strings.ReplaceAll(strings.ReplaceAll(body, ": ", ":"), ", ", ",")
	var sent strings.Builder
	for _, l := range strings.Split(out, "\n") {
		if textfmt.Width(l) > textfmt.LineWidth && !strings.HasPrefix(l, "  "+dir) {
			t.Errorf("wider than %d: %q", textfmt.LineWidth, l)
		}
		if s, ok := strings.CutPrefix(l, "        sent: "); ok {
			sent.WriteString(s)
		} else if sent.Len() > 0 && strings.HasPrefix(l, "              ") && !strings.Contains(sent.String(), "}}") {
			sent.WriteString(strings.TrimPrefix(l, "              "))
		}
	}
	if sent.String() != compact {
		t.Errorf("sent %q, want the compact body %q", sent.String(), compact)
	}
}

// -ascii marks results ok and !!; -v adds each failing row's description and the models' IDs.
func TestFailuresTextASCIIAndVerbose(t *testing.T) {
	dir := t.TempDir()
	writeQuoteRuns(t, dir, `{}`)
	var b strings.Builder
	if err := RunFailures(t.Context(), &b, Suite{}, store.Local{}, []string{dir}, ReportOptions{ASCII: true, Verbose: true}); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"use/quote - Failures", "ok 2/2                !! 1/2", "Check failed: reply explains the total (AI) | 2 of 4 runs",
		"(gpt-6.2-sol)", "    a POST to api.x.example/quote, returning 2xx, happened", "Sample: 2 runs per harness (4 complete, 0 errors) | raw JSON: -json"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.ContainsAny(out, "✅❌·") {
		t.Errorf("Unicode marks in -ascii:\n%s", out)
	}
}

// Past 32 KiB the text, like -json, leaves out sample runs (one per assertion kept longest), each
// whole, and says so; the table and each assertion's counts stay exact.
func TestFailuresTextDropsWholeSamples(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("the agent explained at length ", 60)
	var as []verdict.Assertion
	for k := 0; k < 20; k++ {
		as = append(as, verdict.Assertion{Kind: "require", Proves: true, Name: fmt.Sprintf("step %02d", k), Description: fmt.Sprintf("d%d", k), Applied: true})
	}
	for i := 0; i < 80; i++ {
		writeFailRun(t, filepath.Join(dir, "use_c", "codex", fmt.Sprintf("%02d", i)), rec.Record{Case: "use/c", Harness: rec.Harness{Name: "codex"},
			Turns:    []rec.Turn{{N: 1, Name: "start", Reply: long}},
			Commands: []rec.Command{{Line: "make", ExitCode: 2, Output: long, Turn: "start"}}},
			&verdict.Run{Assertions: as})
	}
	out := failuresText(t, store.Local{}, []string{dir}, false)
	if len(out) > failuresCap {
		t.Fatalf("%d bytes", len(out))
	}
	samples := strings.Count(out, "\n  "+filepath.Join(dir, "use_c", "codex")+string(filepath.Separator))
	if samples == 0 || samples >= 20*failureSamples || strings.Count(out, "    Files: ") != samples ||
		strings.Count(out, "    Reply (turn start):") != samples || strings.Count(out, "    Last failed commands (turn start):") != samples {
		t.Errorf("%d samples, not whole:\n%s", samples, out)
	}
	if strings.Count(out, " · 80 of 80 runs\n") != 20 || !strings.Contains(out, "step 00                 ❌ 0/80") ||
		!strings.Contains(out, " of 80 failing runs shown\n") {
		t.Errorf("the counts or the exact table:\n%s", out)
	}
	if i := strings.Index(out, "\nTruncated: sample runs, runs not counted or whole failures were left out to keep this under 32 KiB;"); i < 0 || i < strings.LastIndex(out, "Sample: ") {
		t.Errorf("no note at the end:\n%s", out)
	}
}

// A code assertion's reason (what sax saw fail the run: record.json's failures) shows in its
// sample as why:, in the text and the JSON; a judged one's stays judge:.
func TestFailuresShowCodeReasons(t *testing.T) {
	dir := t.TempDir()
	a := verdict.Assertion{Kind: "require", Proves: true, Description: `the MCP server "files" started (it answered initialize or took a tool call)`,
		Group: []string{"the run"}, Applied: true, Source: verdict.SourceCode, Reason: "MCP server files didn't start before the client gave up (31s)"}
	writeFailRun(t, filepath.Join(dir, "use_quote", "codex", "0"), rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "codex", Model: "gpt-6.2-sol"},
		Failures: []rec.Failure{{What: a.Description, Why: a.Reason}}}, &verdict.Run{Assertions: []verdict.Assertion{a}})
	out := failuresText(t, store.Local{}, []string{dir}, false)
	if !strings.Contains(out, "why: MCP server files didn't start before the client gave up (31s)") || strings.Contains(out, "judge: MCP server") {
		t.Errorf("text:\n%s", out)
	}
}
