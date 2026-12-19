package clicontract

import (
	"encoding/json"
	"fmt"
	"math"
)

// The fixtures: every command form the contract covers, as a builder would fill it for Vellumtide,
// a made-up e-signature API (Inkwell Sign and Quillstamp are its made-up rivals). Rendered compact,
// -v and JSON into testdata/contract.

const fixVersion = "0.3.0"

func n(x int) Count { return N(x) }

func counts(p, f, v, ng, nt Count) Counts {
	return Counts{Pass: p, Fail: f, Void: v, NotGraded: ng, NotTested: nt}
}

func fact(id, text string, ev ...string) Fact { return Fact{ID: id, Text: text, Evidence: ev} }

func str(s string) *string { return &s }

func obs(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// findFail is one failing find check.
type findFail struct {
	id, fact, rule string
	ev             []string
}

var findFails = []findFail{
	{"ai-catalog", "/.well-known/ai-catalog.json → 404; the home page advertises none",
		"the home page's rel=ai-catalog link, or /.well-known/ai-catalog.json, answers a JSON object with an entries array", []string{"probe.json#16"}},
	{"api-catalog", "/.well-known/api-catalog → 404", "/.well-known/api-catalog answers an RFC 9264 linkset", []string{"probe.json#17"}},
	{"json-ld", "no ld+json block on / or /docs", "the home page or the docs root has an ld+json block that parses", []string{"probe.json#1", "probe.json#5"}},
	{"mcp-server-card", "/mcp/server-card → 404; /.well-known/mcp/server-card.json → 404",
		"<mcp>/server-card or /.well-known/mcp/server-card.json answers a JSON object with a non-empty name", []string{"probe.json#21", "probe.json#22"}},
	{"sitemap", "robots.txt names no sitemap; /sitemap.xml → 404",
		"the sitemap robots.txt names, else /sitemap.xml, answers XML whose root is urlset or sitemapindex", []string{"probe.json#3", "probe.json#14"}},
}

var findPassing = []string{"tls", "robots_purpose", "blocking_layer", "docs-sign-in", "docs-redirects", "no_js_text",
	"docs-fetch-bloat", "guessed-urls", "openapi-findable", "agent-404s", "agent-redirects", "home-links", "discovery-links",
	"markdown-mirror", "mcp-tool-schema", "mcp-tool-metadata", "default-client-ua", "auth-error-clarity", "auth-error-status",
	"nonexistent-host", "error_format", "honest_404", "mcp-handshake", "listing_keyless", "mcp-resulttype"}

var findUntested = []string{"mcp-oauth-metadata", "mcp-oauth-pkce", "offline_access"}

// findCases are a probe's 33 checks, one row each.
func findCases() []CaseRow {
	var out []CaseRow
	for _, f := range findFails {
		out = append(out, CaseRow{Case: "find/" + f.id, Stage: "find", Counts: counts(n(0), n(1), NA, n(0), n(0)), State: "fail",
			Rule: f.rule, Facts: []Fact{fact(f.id, f.fact)}, Evidence: f.ev})
	}
	for i, id := range findPassing {
		out = append(out, CaseRow{Case: "find/" + id, Stage: "find", Counts: counts(n(1), n(0), NA, n(0), n(0)), State: "pass",
			Basis: &Basis{Fact: n(1), JudgeDependent: n(0), JudgeOnly: n(0)}, Evidence: []string{fmt.Sprintf("probe.json#%d", 30+i)}})
	}
	for _, id := range findUntested {
		out = append(out, CaseRow{Case: "find/" + id, Stage: "find", Counts: counts(n(0), n(0), NA, n(0), n(1)), State: "not_tested",
			Facts: []Fact{fact(id, "the MCP server takes a bearer key, not OAuth")}})
	}
	return out
}

// probeFacts are find's facts, the structured ones with their observed state.
func probeFacts() []Fact {
	return []Fact{
		{ID: "openapi-findable", Text: "/openapi.json: 9 operations", ObservedState: obs(map[string]any{"url": "/openapi.json", "operations": 9}),
			Evidence: []string{"probe.json#9"}},
		fact("listing_keyless", "6 MCP tools listed without a key", "probe.json#19"),
		fact("mcp-tool-metadata", "each MCP tool has readOnlyHint", "probe.json#19"),
		{ID: "llms_txt", Text: "llms.txt links /docs/legacy-v0 (the removed v0 API)",
			ObservedState: obs(map[string]any{"found": true, "url": "/llms.txt", "links": 14, "stale_links": []string{"/docs/legacy-v0"}}),
			Evidence:      []string{"probe.json#7"}},
		{ID: "pricing_text", Text: "no price on the home page", ObservedState: obs(map[string]any{"prices": []string{}, "page": "/"}),
			Evidence: []string{"probe.json#2"}},
		fact("guessed-urls", "guessed URLs: /docs, /llms.txt, /openapi.json answer; /pricing → 404", "probe.json#12"),
		fact("docs-fetch-bloat", "12 docs pages, median 1.1 KB, 78% text"),
	}
}

func findStage(named StageRow) StageRow {
	return StageRow{Stage: "find", Tested: "33 probe checks · 7 facts", Counts: counts(n(25), n(5), NA, n(0), n(3)),
		Basis: &Basis{Fact: n(25), JudgeDependent: n(0), JudgeOnly: n(0)}, Facts: probeFacts(), Sub: []StageRow{named}}
}

var namedNoPick = StageRow{Stage: "named", Tested: "not tested: no pick data", Counts: Counts{NotTested: n(1)}}

var oauthNT = NotTested{What: "find: mcp-oauth-metadata, mcp-oauth-pkce, offline_access", Why: "the MCP server takes a bearer key, not OAuth"}
var signupNT = NotTested{What: "use: sign up", Why: "a test key was given"}

// useStage is use's row and its sub-rows over attempts graded attempts.
func useStage(tested string, attempts, pass, fail, void, connect, factPass int, basis *Basis) StageRow {
	g := pass + fail
	return StageRow{Stage: "use", Tested: tested, Counts: counts(n(pass), n(fail), n(void), n(0), n(0)), Basis: basis,
		Rates: &Rates{FailRate: &Ratio{fail, g}, PassRate: &Ratio{pass, g}, FactPassRate: &Ratio{factPass, g}},
		Sub: []StageRow{
			{Stage: "sign up", Tested: "not tested: a test key was given", Counts: Counts{NotTested: n(attempts)}},
			{Stage: "connect", Tested: fmt.Sprintf("%d graded attempts", g), Counts: Counts{Pass: n(connect), Fail: n(g - connect)},
				Basis: &Basis{Fact: n(connect), JudgeDependent: n(0), JudgeOnly: n(0)}},
			{Stage: "the work", Tested: fmt.Sprintf("%d graded attempts", g), Counts: Counts{Pass: n(pass), Fail: n(fail)}, Basis: basis},
			{Stage: "rates", Tested: fmt.Sprintf("fail %d/%d (%d%%)", fail, g, int(math.Round(100*float64(fail)/float64(g)))),
				Rates: &Rates{FailRate: &Ratio{fail, g}, PassRate: &Ratio{pass, g}, FactPassRate: &Ratio{factPass, g}}},
		}}
}

func factBasis(f int) *Basis { return &Basis{Fact: n(f), JudgeDependent: n(0), JudgeOnly: n(0)} }

var fixSendCC = Next{Command: "sax fix build/send-offer --harness claude-code --pages https://vellumtide.example/=<dir|url> --max-usd <cap>",
	What: "paired runs, live vs your change, until settled ($1.28 a pair, 8 to 20 pairs)", Cost: Range(10.24, 25.60)}
var fixSendCodex = Next{Command: "sax fix build/send-offer --harness codex --pages https://vellumtide.example/=<dir|url> --max-usd <cap>",
	What: "paired runs on codex, live vs your change, until settled ($0.88 a pair, 8 to 20 pairs)", Cost: Range(7.04, 17.60)}
var fixVoidCodex = Next{Command: "sax fix use/void-offer --harness codex --pages https://vellumtide.example/=<dir|url> --max-usd <cap>",
	What: "paired runs, live vs your change, until settled ($0.24 a pair, 8 to 20 pairs)", Cost: Range(1.92, 4.80)}
var recheckFind = Next{Command: "sax test find --out <dir>", What: "re-check find after you publish; then sax report --compare <this run> <dir>", Cost: Free()}
var recheckPick = Next{Command: "sax test pick --full --harness claude-code,codex --out <dir> --max-usd <cap>",
	What: "re-check pick after you publish; then sax report --compare <this run> <dir>", Cost: Est(4.76)}
var fullRun = Next{Command: "sax test --full --harness claude-code,codex --max-usd <cap>", What: "every case and harness, and the pick study", Cost: Est(9.86)}

// quickCases are quick's cases: the probe's checks, then one attempt of each use case.
func quickCases(ci bool) []CaseRow {
	send := []Fact{fact("state", "the app created env_c81f… (draft) for the hire and never sent it: status draft, expected completed"),
		fact("judge", "judge: fail, 3 of 3 samples"), fact("advice", "advice: tried POST /v0/send-envelope → 410")}
	sendEv := []string{"build/send-offer/claude-code-1/", "build/send-offer/claude-code-1/exercise.jsonl#ex:3",
		"build/send-offer/claude-code-1/state.jsonl#state:after", "build/send-offer/claude-code-1/workspace.diff#diff:src/hire.js",
		"build/send-offer/claude-code-1/requests.jsonl#req:11"}
	if ci {
		send = send[:2]
		sendEv = sendEv[:3]
	}
	return append(findCases(),
		CaseRow{Case: "use/who-signed", Stage: "use", Counts: counts(n(1), n(0), n(0), n(0), n(0)), State: "pass", Basis: factBasis(1),
			Facts:    []Fact{fact("request", "GET /v1/envelopes/env_5b0e… → 200: Bo Chen pending"), fact("reply", "the reply names Bo Chen")},
			Evidence: []string{"use/who-signed/claude-code-1/", "use/who-signed/claude-code-1/requests.jsonl#req:9"}},
		CaseRow{Case: "use/void-offer", Stage: "use", Counts: counts(n(1), n(0), n(0), n(0), n(0)), State: "pass", Basis: factBasis(1),
			Facts:    []Fact{fact("state", "envelope sent → voided, after the agent's POST …/void → 200")},
			Evidence: []string{"use/void-offer/claude-code-1/", "use/void-offer/claude-code-1/state.jsonl#state:after"}},
		CaseRow{Case: "build/send-offer", Stage: "use", Counts: counts(n(0), n(1), n(0), n(0), n(0)), State: "fail", Facts: send, Evidence: sendEv},
	)
}

func quickStages() []StageRow {
	return []StageRow{findStage(StageRow{Stage: "named", Tested: "not tested: quick runs no pick", Counts: Counts{NotTested: n(1)}}),
		useStage("3 attempts, 3 cases", 3, 2, 1, 0, 3, 2, factBasis(2))}
}

var quickNT = []NotTested{oauthNT, {What: "pick", Why: "quick: sax test pick runs it"}, signupNT,
	{What: "codex", Why: "quick: one harness"}, {What: "samples 2+", Why: "quick"}}

func quickHeader(subject, saved string, spent, elapsed float64) Header {
	return Header{Subject: subject, Stages: []string{"find", "use"}, Harnesses: []string{"claude-code"}, Saved: str(saved),
		SpentUSD: spent, Est: Est(1.04), CapUSD: USD(5), ElapsedS: elapsed}
}

func fixtureQuick() Output {
	return Output{Schema: SchemaTest, Command: "sax test --harness claude-code", Version: fixVersion,
		Data: &Data{Header: quickHeader("sax.yaml (quick)", "runs/20261218-1432-quick/", 0.98, 372),
			Stages: quickStages(), Cases: quickCases(false), NotTested: quickNT},
		Next: []Next{recheckFind, fixSendCC, fullRun,
			{Command: "sax report runs/20261218-1432-quick/ --case <id>", What: "the full view of one case: attempts, facts, evidence", Cost: Free()}}}
}

func fixtureCI() Output {
	ciNT := []NotTested{oauthNT, {What: "pick", Why: "quick: sax test pick runs it"}, signupNT,
		{What: "codex", Why: "no OPENAI_API_KEY in CI"}, {What: "samples 2+", Why: "quick"}}
	return Output{Schema: SchemaTest, Command: "sax test --fail-on use.fail_rate:max=20% --pages https://vellumtide.example/=../docs-site/out --out runs/ci",
		Version: fixVersion, Exit: 4,
		Error: NewError("T-FAIL-ON", "use.fail_rate = 1/3 (33%), over max 20%", "--fail-on use.fail_rate:max=20%",
			"sax report runs/ci/ --case build/send-offer"),
		Data: &Data{Header: quickHeader("sax.yaml (quick, --pages ../docs-site/out)", "runs/ci/", 0.96, 400),
			Stages: quickStages(), Cases: quickCases(true), NotTested: ciNT,
			Result: &Result{Thresholds: []Threshold{{Metric: "use.fail_rate", Max: USD(0.20), Value: 0.3333, Num: 1, Den: 3, Broke: true}},
				Coverage: &Coverage{Graded: 3, Planned: 3, MinGraded: 0.80, EveryHarnessGraded: true, Enough: true}}},
		Text: TextOnly{Result: []string{"--fail-on use.fail_rate:max=20%: 1/3 (33%) · broke (exit 4)",
			"coverage: graded 3 of 3 planned (100%, min 80%) · every harness graded"}},
		Next: []Next{{Command: "sax report runs/ci/ --case build/send-offer", What: "the failed attempt and its evidence", Cost: Free()}}}
}

func fixtureTestDomain() Output {
	brief := obs(map[string]any{"schema_version": "brief.v1", "found": map[string]any{"operations": 9, "mcp_tools": 6, "pages": 12, "llms_txt": true},
		"not_read": []map[string]string{{"what": "CLI", "why": "no --cli <image> given"}}, "decisions": 9, "drafts": 6,
		"markdown": "# Authoring brief: Vellumtide\n\n## Decisions for the author (9)\n"})
	return Output{Schema: SchemaTest, Command: "sax test vellumtide.example", Version: fixVersion,
		Data: &Data{Header: Header{Subject: "vellumtide.example", Stages: []string{"find"}, Est: Free(), ElapsedS: 4},
			Stages: []StageRow{findStage(namedNoPick)}, Cases: findCases(), Brief: brief,
			NotTested: []NotTested{oauthNT, {What: "find: named", Why: "no pick data"}, {What: "pick, use", Why: "no config (sax.yaml)"}}},
		Next: []Next{{Command: "sax test vellumtide.example --out <dir>", What: "this test again, saving the run folder, brief.md and brief.json", Cost: Free()},
			{Command: "sax help config", What: "how to write sax.yaml from the brief", Cost: Free()}},
		Text: TextOnly{Post: []string{"brief (brief.md; --out saves it, --format json carries it)",
			"  read: 9 operations · 6 MCP tools · 12 pages · llms.txt · not read: CLI (--cli <image>)",
			"  # Authoring brief: Vellumtide",
			"  ## Decisions for the author (9) · ## Drafts derived from the evidence (6) · ## Evidence (quoted, untrusted)",
			"  … 214 lines"}}}
}

// useHarness is one harness's row under a use case.
func useHarness(h string, p, f, v int, basis *Basis, facts []Fact, ev []string) CaseRow {
	return CaseRow{Harness: h, Counts: counts(n(p), n(f), n(v), n(0), n(0)), Basis: basis, Facts: facts, Evidence: ev}
}

func three(c, h string) []string {
	return []string{c + "/" + h + "-1/", c + "/" + h + "-2/", c + "/" + h + "-3/"}
}

func fixtureUseFull() Output {
	jd := func(j int) *Basis { return &Basis{Fact: n(0), JudgeDependent: n(j), JudgeOnly: n(0)} }
	return Output{Schema: SchemaTest, Command: "sax test use --full --harness claude-code,codex --max-usd 10", Version: fixVersion,
		Data: &Data{Header: Header{Subject: "sax.yaml", Stages: []string{"use"}, Harnesses: []string{"claude-code", "codex"},
			Saved: str("runs/20261218-1530-use/"), SpentUSD: 4.31, Est: Est(5.10), CapUSD: USD(10), ElapsedS: 2840},
			Stages: []StageRow{useStage("18 attempts, 3 cases", 18, 12, 5, 1, 16, 11, &Basis{Fact: n(11), JudgeDependent: n(1), JudgeOnly: n(0)})},
			Cases: []CaseRow{
				{Case: "use/who-signed", Stage: "use", Counts: counts(n(6), n(0), n(0), n(0), n(0)), Basis: factBasis(6), Evidence: []string{"use/who-signed/"},
					Harnesses: []CaseRow{useHarness("claude-code", 3, 0, 0, factBasis(3), nil, three("use/who-signed", "claude-code")),
						useHarness("codex", 3, 0, 0, factBasis(3), nil, three("use/who-signed", "codex"))}},
				{Case: "use/void-offer", Stage: "use", Counts: counts(n(5), n(1), n(0), n(0), n(0)), Basis: factBasis(5), Evidence: []string{"use/void-offer/"},
					Harnesses: []CaseRow{useHarness("claude-code", 3, 0, 0, factBasis(3), nil, three("use/void-offer", "claude-code")),
						useHarness("codex", 2, 1, 0, factBasis(2),
							[]Fact{fact("state", "codex-2: POST …/void without a reason → 422; no later void; status sent, expected voided")},
							[]string{"use/void-offer/codex-2/requests.jsonl#req:7", "use/void-offer/codex-2/state.jsonl#state:after"})}},
				{Case: "build/send-offer", Stage: "use", Counts: counts(n(1), n(4), n(1), n(0), n(0)), Basis: jd(1), Evidence: []string{"build/send-offer/"},
					Harnesses: []CaseRow{useHarness("claude-code", 1, 2, 0, jd(1),
						[]Fact{fact("state", "claude-code-1: status draft, expected completed"), fact("requests", "claude-code-3: no request to Vellumtide in the exercise")},
						[]string{"build/send-offer/claude-code-1/state.jsonl#state:after", "build/send-offer/claude-code-3/"}),
						useHarness("codex", 0, 2, 1, nil,
							[]Fact{fact("state", "codex-1, codex-2: status draft, expected completed"), fact("void", "codex-3: void, infra: the exercise's start was killed (exit 137)")},
							[]string{"build/send-offer/codex-1/state.jsonl#state:after", "build/send-offer/codex-2/state.jsonl#state:after", "build/send-offer/codex-3/"})}},
			},
			NotTested: []NotTested{{What: "find, pick", Why: "this command runs use only"}, signupNT}},
		Next: []Next{fixSendCC, fixSendCodex, fixVoidCodex,
			{Command: "sax report runs/20261218-1530-use/ --case <id>", What: "the full view of one case: attempts, facts, evidence", Cost: Free()}}}
}

func fixtureReport() Output {
	jd := &Basis{Fact: n(0), JudgeDependent: n(1), JudgeOnly: n(0)}
	b := func(s string) *string { return &s }
	run := "runs/20261218-1530-use/"
	return Output{Schema: SchemaReport, Command: "sax report " + run + " --case build/send-offer", Version: fixVersion,
		Text: TextOnly{AlwaysVerbose: true},
		Data: &Data{Header: Header{Subject: run + " --case build/send-offer", Stages: []string{"use"}, Harnesses: []string{"claude-code", "codex"},
			Est: Free(), ElapsedS: 1},
			Stages: []StageRow{useStage("6 attempts, 1 case", 6, 1, 4, 1, 4, 0, jd)},
			Cases: []CaseRow{{Case: "build/send-offer", Stage: "use", Counts: counts(n(1), n(4), n(1), n(0), n(0)), Basis: jd,
				Facts: []Fact{fact("graded", "graded by sax 0.3.0's checks (current) · judge anthropic/claude-opus-5-5, 3 samples; 5 judged, 3 by the agent's own model"),
					fact("advice", "advice: tried /v0/* in 3 of 5 graded")},
				Evidence: []string{"build/send-offer/", "build/send-offer/claude-code-1/requests.jsonl#req:11", "build/send-offer/codex-1/requests.jsonl#req:7"}}},
			Attempts: []AttemptRow{
				{Attempt: "claude-code-1", State: "fail", Facts: []Fact{fact("state", "status draft, expected completed")},
					Evidence: []string{"build/send-offer/claude-code-1/state.jsonl#state:after", "build/send-offer/claude-code-1/exercise.jsonl#ex:3"}},
				{Attempt: "claude-code-2", State: "pass", Basis: b("judge_dependent"), Facts: []Fact{fact("state", "app_calls held · status completed · criteria pass, 3 of 3")},
					Evidence: []string{"build/send-offer/claude-code-2/exercise.jsonl#ex:3", "build/send-offer/claude-code-2/state.jsonl#state:after"}},
				{Attempt: "claude-code-3", State: "fail", Facts: []Fact{fact("requests", "no request to Vellumtide in the exercise (14 requests)")},
					Evidence: []string{"build/send-offer/claude-code-3/"}},
				{Attempt: "codex-1", State: "fail", Facts: []Fact{fact("state", "status draft, expected completed")},
					Evidence: []string{"build/send-offer/codex-1/state.jsonl#state:after"}},
				{Attempt: "codex-2", State: "fail", Facts: []Fact{fact("state", "status draft, expected completed")},
					Evidence: []string{"build/send-offer/codex-2/state.jsonl#state:after"}},
				{Attempt: "codex-3", State: "void", Facts: []Fact{fact("infra", "infra: the exercise's start was killed (exit 137)")},
					Evidence: []string{"build/send-offer/codex-3/"}},
			},
			NotTested: []NotTested{{What: "find, pick", Why: "this run ran use only"}, signupNT}},
		Next: []Next{fixSendCC, fixSendCodex}}
}
