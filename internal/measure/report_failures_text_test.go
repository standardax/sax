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
	req := verdict.Assertion{Kind: "require", Name: "priced a print job", Description: "a POST to api.x.example/quote, returning 2xx, happened", Applied: true}
	chk := verdict.Assertion{Kind: "require", Name: "reply explains the total", Description: "The reply states the total.", Source: verdict.SourceJudged,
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

// The text: the header counts runs, the table holds only what failed, a run that failed a
// requirement comes before one that failed only a check, the request's body is compact JSON
// hard-wrapped within 100 columns, the run's files are relative to one Base: line, and no line
// is wider than 100 columns.
func TestFailuresTextLayout(t *testing.T) {
	dir := t.TempDir()
	body := `{"line_items": [{"quantity": 50, "page_count": 240, "pod_package_id": "0600X0900BWSTDPB060UW444MXX"}], "shipping_option": "GROUND", "shipping_address": {"city": "Mountain View", "state_code": "CA"}}`
	writeQuoteRuns(t, dir, body)
	out := failuresText(t, store.Local{}, []string{dir}, false)
	for _, want := range []string{
		"use/quote — Failures\n4 runs read · 1 run failed requirements · 2 runs failed checks\n",
		"Failed requirements (decide pass/fail)\n  priced a print job ",
		"Failed checks (advisory)\n  reply explains the total (AI) ",
		"  codex/0 · gpt-6.2-sol · wording: task · ❌ failed 1 requirement, 1 check\n    Failed reqs:  priced a print job\n",
		"    Last failed requests (turn start):\n      req 0: POST api.x.example/quote -> 400\n        sent: {\"line_items\":[{\"quantity\":50,",
		"        got:  [\"No shipping option found\"]\n",
		"    Check failed: reply explains the total (AI)\n      judge: The reply gives no total.\n      evidence: [request 0] · \"no total\"\n",
		"    Reply (turn start):\n      No total.\n      The sandbox said no.\n    Files: codex/0/{record.json, verdict.json}\n",
		"  codex/1 · gpt-6.2-sol · wording: cheapest · ✅ passed requirements · ❌ failed 1 check\n",
		"Base:   " + dir + string(filepath.Separator) + "use_quote" + string(filepath.Separator) + "\nCost:   ",
		"Sample: 2 runs per harness (4 complete, 0 errors) · rules: -v · raw JSON: -json\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, "codex/0 ·") > strings.Index(out, "codex/1 ·") {
		t.Errorf("the run that failed only a check isn't last:\n%s", out)
	}
	if strings.Contains(out, "no production") || strings.Contains(out, "narration") {
		t.Errorf("a passing row or the narration:\n%s", out)
	}
	compact := strings.ReplaceAll(strings.ReplaceAll(body, ": ", ":"), ", ", ",")
	var sent strings.Builder
	for _, l := range strings.Split(out, "\n") {
		if textfmt.Width(l) > textfmt.LineWidth && !strings.HasPrefix(l, "Base:") {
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
	for _, want := range []string{"use/quote - Failures", "!! failed 1 requirement, 1 check", "ok passed requirements | !! failed 1 check",
		"(gpt-6.2-sol)", "    a POST to api.x.example/quote, returning 2xx, happened", "Sample: 2 runs per harness (4 complete, 0 errors) | raw JSON: -json"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.ContainsAny(out, "✅❌·") {
		t.Errorf("Unicode marks in -ascii:\n%s", out)
	}
}

// Past 32 KiB the text leaves out whole run blocks from the end, never part of one, and says how
// many; the table above them stays exact.
func TestFailuresTextDropsWholeRuns(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("the agent explained at length ", 60)
	for i := 0; i < 80; i++ {
		writeFailRun(t, filepath.Join(dir, "use_c", "codex", fmt.Sprintf("%02d", i)), rec.Record{Case: "use/c", Harness: rec.Harness{Name: "codex"},
			Turns: []rec.Turn{{N: 1, Name: "start", Reply: long}}},
			&verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Name: "did it", Description: "d", Applied: true}}})
	}
	out := failuresText(t, store.Local{}, []string{dir}, false)
	if len(out) > failuresCap {
		t.Fatalf("%d bytes", len(out))
	}
	shown := strings.Count(out, "\n  codex/")
	if shown == 0 || shown == 80 || strings.Count(out, "    Files: ") != shown || strings.Count(out, "    Reply (turn start):") != shown {
		t.Errorf("%d run blocks shown, not whole:\n%s", shown, out)
	}
	if !strings.Contains(out, fmt.Sprintf("Truncated: %d run blocks left out", 80-shown)) || !strings.Contains(out, "did it                  ❌ 0/80") {
		t.Errorf("the note or the exact table:\n%s", out)
	}
	if !strings.Contains(out, "\n  codex/00 ·") || strings.Contains(out, "\n  codex/79 ·") {
		t.Errorf("not left out from the end:\n%s", out)
	}
}

// Base: is the folder every run folder is in, when there's one past the root.
func TestCommonParent(t *testing.T) {
	sep := string(filepath.Separator)
	j := func(p ...string) string { return sep + filepath.Join(p...) }
	for _, c := range []struct {
		dirs []string
		want string
	}{
		{[]string{j("r", "cases", "q", "codex", "0"), j("r", "cases", "q", "claude-code", "1")}, j("r", "cases", "q")},
		{[]string{j("r", "runs", "fail")}, j("r", "runs")},
		{[]string{j("a", "x"), j("b", "y")}, ""},
		{[]string{filepath.Join("a", "x"), filepath.Join("b", "y")}, ""},
		{[]string{j("r", "ab", "1"), j("r", "a", "2")}, j("r")},
	} {
		if got := commonParent(c.dirs); got != c.want {
			t.Errorf("commonParent(%q) = %q, want %q", c.dirs, got, c.want)
		}
	}
}

// A code assertion's reason (what sax saw fail the run: record.json's failures) shows in its
// sample as why:, in the text and the JSON; a judged one's stays judge:.
func TestFailuresShowCodeReasons(t *testing.T) {
	dir := t.TempDir()
	a := verdict.Assertion{Kind: "require", Description: `the MCP server "files" started (it answered initialize or took a tool call)`,
		Group: []string{"the run"}, Applied: true, Source: verdict.SourceCode, Reason: "MCP server files didn't start before the client gave up (31s)"}
	writeFailRun(t, filepath.Join(dir, "use_quote", "codex", "0"), rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "codex", Model: "gpt-6.2-sol"},
		Failures: []rec.Failure{{What: a.Description, Why: a.Reason}}}, &verdict.Run{Assertions: []verdict.Assertion{a}})
	out := failuresText(t, store.Local{}, []string{dir}, false)
	if !strings.Contains(out, "why: MCP server files didn't start before the client gave up (31s)") || strings.Contains(out, "judge: MCP server") {
		t.Errorf("text:\n%s", out)
	}
}
