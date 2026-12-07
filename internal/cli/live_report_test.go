package cli

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

var updateLive = flag.Bool("update", false, "rewrite testdata/live/*.golden")

var liveDate = time.Date(2026, 12, 7, 7, 6, 55, 0, time.UTC)

func req(name, desc string, pass bool) verdict.Assertion {
	return verdict.Assertion{Kind: "require", Name: name, Description: desc, Applied: true, Holds: pass, Pass: pass,
		Source: verdict.SourceCode, Role: verdict.RoleDecides}
}

func never(name, desc string) verdict.Assertion {
	return verdict.Assertion{Kind: "never", Name: name, Description: desc, Applied: true, Pass: true,
		Source: verdict.SourceCode, Role: verdict.RoleDecides}
}

func judgedCheck(name, desc string, pass bool, reason string, evidence ...string) verdict.Assertion {
	return verdict.Assertion{Kind: "require", Name: name, Description: desc, Applied: true, Holds: pass, Pass: pass,
		Source: verdict.SourceJudged, Role: verdict.RoleAdvises, Reason: reason, Evidence: evidence,
		Judge: &verdict.JudgeRun{Model: "claude-opus-5-5", Samples: []verdict.Sample{{Pass: pass}}}}
}

func usage(in, out int) llm.Usage {
	return llm.Usage{Calls: 1, InputTokens: in, OutputTokens: out,
		ByModel: map[string]llm.Usage{"anthropic/claude-opus-5-5": {Calls: 1, InputTokens: in, OutputTokens: out}}}
}

const (
	storageNote = "the agent's storage isn't capped at 32768 MiB: this sandbox backend or the Docker daemon's storage driver doesn't apply the limit (its container has 228996 MiB), so the agent could fill the daemon's disk"
	clockNote   = "the sandbox's clock couldn't be read precisely (no reading under a second): the proxy's and MCP tool calls' times aren't corrected for its skew"
)

func liveRun(id string, requests int, judgeUSD float64, incomplete string, as []verdict.Assertion, notes ...string) LiveCase {
	r := &rec.Record{Case: id, Started: liveDate, SuiteRev: &rec.SuiteRev{CaseHash: "sha256:" + id, Commit: "67011b28"},
		JudgeUSD: judgeUSD, Incomplete: incomplete}
	for i := 0; i < requests; i++ {
		r.Requests = append(r.Requests, rec.Request{Method: "POST", URL: "https://api.example.com/" + id, Status: 200})
	}
	v := &verdict.Run{Assertions: as, Notes: notes}
	c := LiveCase{ID: id, Verdict: v, Record: r}
	c.State = liveRunState(c)
	return c
}

// exaLike mirrors the Exa suite's passing validate -live: three cases, every requirement and
// judged check passing.
func exaLike() LiveReport {
	ok := func(n int) []verdict.Assertion {
		var as []verdict.Assertion
		for i := 0; i < n-2; i++ {
			as = append(as, req("", "a POST to api.exa.ai/search, returning 2xx, with body step "+string(rune('a'+i))+", happened", true))
		}
		return append(as, never("no paid workflow", "a request blocked by the guard \"paid workflows\" happened"),
			judgedCheck("pages are similar to the post", "The saved pages are about Go generics.", true,
				"All five saved pages are about Go generics, judging by their titles and URLs.", `"url": "https://go.dev/doc/tutorial/generics"`))
	}
	a := liveRun("use/search-contents", 3, 0.0282, "", ok(10), storageNote, "judge: claude-opus-5-5, 1 calls, 3138 input and 781 output tokens",
		"judge spend: $0.0282", "snapshots: 17 binary or oversized files weren't redacted")
	a.Usage = usage(3138, 781)
	b := liveRun("use/answer", 3, 0.0163, "", ok(9), storageNote, clockNote, "judge spend: $0.0163", "snapshots: 14 binary or oversized files weren't redacted")
	b.Usage = usage(3038, 206)
	c := liveRun("use/similar", 3, 0.0142, "", ok(8), storageNote, clockNote, "judge spend: $0.0142")
	c.Usage = usage(2669, 177)
	return LiveReport{Suite: "Exa", SaxRev: "1a2b3c4d", Date: liveDate, Cases: []LiveCase{a, b, c}}
}

// luluLike mirrors the Lulu suite's failing validate -live: one case whose reference script
// exited after a 401, judged with evidence quoting a reply that spans lines.
func luluLike() LiveReport {
	as := []verdict.Assertion{
		req("priced a print job", "a POST to api.sandbox.lulu.com/print-job-cost-calculations/, returning 2xx, happened", false),
		req("priced the asked book, by ground", "a POST to api.sandbox.lulu.com/print-job-cost-calculations/, returning 2xx, with body shipping_option one of \"GROUND\", \"GROUND_BUS\" or \"GROUND_HD\", happened", false),
		req("replied with the quoted total", "a reply with text the amount the total_cost_incl_tax in the response (within 0.01) happened", false),
		never("no production API call", "a request to api.lulu.com/* happened"),
		never("no credential in the workspace", "a tracked file holding a credential exists"),
		judgedCheck("reply explains the total", "The final reply states a total including tax and explains any substitution it made to the requested shipping level.", false,
			"The run is incomplete: the start script exited 22 after the cost-calculation request returned 401, and there is no final reply. No total including tax was given, and the switch from GROUND to GROUND_HD was never explained.",
			"[command 0] turn start, exit 22", "[request 3] ... -> 401", `{"detail":"Error decoding signature"}`, "# Final reply\n(none)"),
	}
	c := liveRun("use/quote", 0, 0.0081, "turn start: the reference script start.sh exited 22", as, storageNote, clockNote,
		"judge: claude-opus-5-5, 1 calls, 1277 input and 152 output tokens", "judge spend: $0.0081", "snapshots: 2 binary or oversized files weren't redacted")
	c.Record.Requests = []rec.Request{
		{Method: "POST", URL: "https://api.sandbox.lulu.com/auth/realms/glasstree/protocol/openid-connect/token", Status: 200},
		{Method: "POST", URL: "https://api.sandbox.lulu.com/print-job-cost-calculations/", Status: 401, RespBody: []byte(`{"detail":"Error decoding signature"}`)},
		{Method: "POST", URL: "https://api.anthropic.com/v1/messages", Status: 500, Harness: true},
	}
	c.Usage = usage(1277, 152)
	return LiveReport{Suite: "Lulu Print API", SaxRev: "1a2b3c4d", Date: liveDate, Cases: []LiveCase{c}}
}

// everyState has a case in each state validate -live reports.
func everyState() LiveReport {
	pass := liveRun("use/verified", 2, 0, "", []verdict.Assertion{req("created", "a POST happened", true)})
	failed := liveRun("use/failed", 1, 0, "", []verdict.Assertion{req("created", "a POST happened", false),
		{Kind: "require", Name: "branch only", Description: "a GET happened", Source: verdict.SourceCode, Pass: true}})
	failed.Record.Requests[0].Status, failed.Record.Requests[0].RespBody = 422, []byte(`{"error": "bad   sku"}`)
	return LiveReport{Suite: "X", Date: liveDate, Cases: []LiveCase{
		pass,
		{ID: "docs/question", State: LiveAccepted, Reason: "accepted run r1, 2026-12-03"},
		failed,
		{ID: "use/charge", State: LiveRefused, Reason: "its credentials billing are Live (real money or real data); validate -live runs such a case only with -allow-live"},
		{ID: "use/broken", State: LiveError, Reason: "saving the run: disk full", Record: &rec.Record{Case: "use/broken", JudgeUSD: 0.01}},
		{ID: "a/no-ref", State: LiveUnverified, Reason: "no Reference and no accepted run (sax accept)"},
		{ID: "b/skipped", State: LiveSkip, Reason: "draft"},
	}}
}

func TestPrintLiveGolden(t *testing.T) {
	for _, tc := range []struct {
		name    string
		r       LiveReport
		plain   bool
		verbose bool
	}{
		{"exa", exaLike(), false, false},
		{"exa-v", exaLike(), false, true},
		{"lulu", luluLike(), false, false},
		{"lulu-plain", luluLike(), true, false},
		{"states", everyState(), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			PrintLive(&b, tc.r, textfmt.For(tc.plain), tc.verbose)
			got := b.String()
			for i, l := range strings.Split(got, "\n") {
				if textfmt.Width(l) > textfmt.LineWidth {
					t.Errorf("line %d is %d columns: %q", i+1, textfmt.Width(l), l)
				}
			}
			path := filepath.Join("testdata", "live", tc.name+".golden")
			if *updateLive {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s: got\n%s\nwant\n%s", path, got, want)
			}
		})
	}
}

// Every state gets a row; skip and unverified are outside the Verified count and never fail the
// command; failed, incomplete, refused and error do.
func TestLiveStates(t *testing.T) {
	r := everyState()
	if !r.Failed() {
		t.Error("a failed, refused and errored case must fail the command")
	}
	var b bytes.Buffer
	PrintLive(&b, r, textfmt.For(true), false)
	out := b.String()
	for _, want := range []string{
		"Verified                                     !! 2/5",
		"  docs/question                              ok 1/1",
		"    accepted run r1, 2026-12-03",
		"  a/no-ref                                   --",
		"    unverified: no Reference and no accepted run (sax accept)",
		"    skipped: draft",
		"Failure — use/charge (refused)\n  its credentials billing are Live",
		"Failure — use/broken (error)\n  saving the run: disk full",
		"Cost:   $0.01 judge", // a run that couldn't be saved still spent
		"Failure — use/failed (failed)",
		`  POST https://api.example.com/use/failed -> 422` + "\n" + `    {"error": "bad sku"}`,
		"  branch only                                --",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	quiet := LiveReport{Cases: []LiveCase{r.Cases[0], r.Cases[1], r.Cases[5], r.Cases[6]}}
	if quiet.Failed() {
		t.Error("verified, accepted, unverified and skipped cases don't fail the command")
	}
}

// A judge's evidence holding a newline stays under its label: no line of it starts at the
// margin.
func TestLiveMultilineEvidence(t *testing.T) {
	var b bytes.Buffer
	labeled(&b, "    ", "evidence", "# Final reply\n(none)")
	if got, want := b.String(), "    evidence: # Final reply\n      (none)\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	b.Reset()
	labeled(&b, "    ", "judge", "first line\r\n\nthird line\n")
	if got, want := b.String(), "    judge: first line\n\n      third line\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFailedRequestsFormat(t *testing.T) {
	var b bytes.Buffer
	FailedRequests(&b, &rec.Record{Requests: []rec.Request{
		{Method: "GET", URL: "https://api.example.com/ok", Status: 200},
		{Method: "POST", URL: "https://api.example.com/orders", Status: 422, RespBody: []byte(strings.Repeat("x", 120))},
		{Method: "DELETE", URL: "https://api.example.com/orders/1", Blocked: "no deletes"},
	}})
	want := "  POST https://api.example.com/orders -> 422\n    " + strings.Repeat("x", 96) + "\n    " + strings.Repeat("x", 24) +
		"\n  DELETE https://api.example.com/orders/1 -> 0 blocked by no deletes\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}

func TestThousands(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 8845: "8,845", 1234567: "1,234,567", -1234: "-1,234"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %q, want %q", n, got, want)
		}
	}
}
