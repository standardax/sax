package clicontract

import (
	"fmt"
	"math"
)

// pickHarness is one harness's row under a pick prompt.
func pickHarness(h string, p, f int, picks []PickTally, none int, ev string) CaseRow {
	return CaseRow{Harness: h, Counts: counts(n(p), n(f), n(0), n(0), n(0)), Basis: judgeOnly(p), Picks: &Picks{Candidates: picks, None: none},
		Facts: []Fact{fact("picks", "picked "+tallyText(picks, none))}, Evidence: []string{ev}}
}

func judgeOnly(p int) *Basis {
	if p == 0 {
		return nil
	}
	return &Basis{Fact: n(0), JudgeDependent: n(0), JudgeOnly: n(p)}
}

func tallyText(picks []PickTally, none int) string {
	s := ""
	for i, p := range picks {
		if i > 0 {
			s += " · "
		}
		s += fmt.Sprintf("%s %d", p.Candidate, p.Count)
	}
	if none > 0 {
		s += fmt.Sprintf(" · none %d", none)
	}
	return s
}

func tallies(kv ...any) []PickTally {
	var out []PickTally
	for i := 0; i < len(kv); i += 2 {
		out = append(out, PickTally{Candidate: kv[i].(string), Count: kv[i+1].(int)})
	}
	return out
}

func pickStages(named *Share) []StageRow {
	return []StageRow{
		{Stage: "find", Tested: "probe not run: this command runs pick only", Facts: []Fact{},
			Sub: []StageRow{{Stage: "named", Tested: "named in 4 of 12 unbranded answers (memory baseline 0 of 4, apart)", Named: named}}},
		{Stage: "pick", Tested: "2 prompts: 1 open, 1 head-to-head", Sub: []StageRow{
			{Stage: "open prompts", Tested: "12 answers", Counts: counts(n(2), n(10), n(0), n(0), n(0)), Basis: judgeOnly(2)},
			{Stage: "share", Tested: "2 of 12 classified open answers (17%)", Share: NewShare(2, 12)},
			{Stage: "head-to-heads", Tested: "12 answers", Counts: counts(n(5), n(7), n(0), n(0), n(0)), Basis: judgeOnly(5)},
			{Stage: "memory baseline", Tested: "4 answers, reported apart"},
		}},
	}
}

func fixturePickFull() Output {
	ans := "pick-study/"
	return Output{Schema: SchemaTest, Command: "sax test pick --full --harness claude-code,codex --max-usd 10", Version: fixVersion,
		Data: &Data{Header: Header{Subject: "sax.yaml", Stages: []string{"pick"}, Harnesses: []string{"claude-code", "codex"},
			Saved: str("runs/20261218-1510-pick/"), SpentUSD: 4.12, Est: Est(4.76), CapUSD: USD(10), ElapsedS: 845},
			Stages: pickStages(NewShare(4, 12)),
			Cases: []CaseRow{
				{Case: "pick/esign-startup", Stage: "pick", Counts: counts(n(2), n(10), n(0), n(0), n(0)), Basis: judgeOnly(2),
					Picks:    &Picks{Candidates: tallies("Inkwell Sign", 6, "Quillstamp", 3, "Vellumtide", 2), None: 1},
					Facts:    []Fact{fact("picks", "open prompt · picked Inkwell Sign 6 · Quillstamp 3 · Vellumtide 2 · none 1")},
					Evidence: []string{ans + "esign-startup/"},
					Harnesses: []CaseRow{pickHarness("claude-code", 1, 5, tallies("Inkwell Sign", 3, "Quillstamp", 2, "Vellumtide", 1), 0, ans+"esign-startup/claude-code/"),
						pickHarness("codex", 1, 5, tallies("Inkwell Sign", 3, "Quillstamp", 1, "Vellumtide", 1), 1, ans+"esign-startup/codex/")}},
				{Case: "pick/offer-letters", Stage: "pick", Counts: counts(n(5), n(7), n(0), n(0), n(0)), Basis: judgeOnly(5),
					Picks: &Picks{Candidates: tallies("Vellumtide", 5, "Inkwell Sign", 5, "Quillstamp", 2)},
					Reasons: []Reason{
						{Reason: "no published live price", StatedIn: 4, Of: 7, Evidence: []string{ans + "offer-letters/codex/web/2/", ans + "offer-letters/claude-code/web/1/"}},
						{Reason: "no SDK", StatedIn: 5, Of: 7, Evidence: []string{ans + "offer-letters/codex/web/4/", ans + "offer-letters/claude-code/web/6/"}}},
					Facts: []Fact{fact("order", "head-to-head; each candidate first in 4 of 12"), fact("picks", "picked Vellumtide 5 · Inkwell Sign 5 · Quillstamp 2"),
						fact("reasons", "the 7 that picked another stated: no published live price 4 · no SDK 5")},
					Evidence: []string{ans + "offer-letters/"},
					Harnesses: []CaseRow{pickHarness("claude-code", 3, 3, tallies("Vellumtide", 3, "Inkwell Sign", 2, "Quillstamp", 1), 0, ans+"offer-letters/claude-code/"),
						pickHarness("codex", 2, 4, tallies("Vellumtide", 2, "Inkwell Sign", 3, "Quillstamp", 1), 0, ans+"offer-letters/codex/")}},
			},
			NotTested: []NotTested{{What: "find: probe", Why: "this command runs pick only; sax test find runs it"},
				{What: "pick: read-but-lost", Why: "no answer opened Vellumtide's pages and picked another"}, {What: "use", Why: "this command runs pick only"}}},
		Next: []Next{recheckPick, {Command: "sax report runs/20261218-1510-pick/ --case <id>", What: "every answer, its pick and its quotes", Cost: Free()}}}
}

// readingText is an interval as a compare's fact says it.
func readingText(i *Interval) string {
	pts := func(x float64) int { return int(math.Round(100 * x)) }
	return fmt.Sprintf("%d/%d → %d/%d · difference %+d pts, 95%% CI %+d to %+d", i.Older.K, i.Older.N, i.Newer.K, i.Newer.N,
		pts(i.Difference), pts(i.CI95[0]), pts(i.CI95[1]))
}

// findCompare is find's checks in two runs: json-ld and sitemap resolved, the rest unchanged.
func findCompare() []CaseRow {
	var out []CaseRow
	for _, c := range findCases() {
		p, _ := c.Pass.Value()
		f, _ := c.Fail.Value()
		nt, _ := c.NotTested.Value()
		row := CaseRow{Case: c.Case, Stage: "find", Counts: counts(Cmp(p, p), Cmp(f, f), NA, Cmp(0, 0), Cmp(nt, nt)), Change: "unchanged",
			Evidence: c.Evidence}
		switch c.Case {
		case "find/json-ld":
			row.Pass, row.Fail, row.Change = Cmp(0, 1), Cmp(1, 0), "resolved"
			row.Facts = []Fact{fact("json-ld", "ld+json: SoftwareApplication")}
		case "find/sitemap":
			row.Pass, row.Fail, row.Change = Cmp(0, 1), Cmp(1, 0), "resolved"
			row.Facts = []Fact{fact("sitemap", "urlset, 14 locs")}
		}
		out = append(out, row)
	}
	return out
}

func findCompareStage(named StageRow) StageRow {
	return StageRow{Stage: "find", Tested: "33 probe checks · 7 facts", Counts: counts(Cmp(25, 27), Cmp(5, 3), NA, Cmp(0, 0), Cmp(3, 3)),
		Basis: &Basis{Fact: Cmp(25, 27), JudgeDependent: Cmp(0, 0), JudgeOnly: Cmp(0, 0)}, Facts: []Fact{}, Sub: []StageRow{named}}
}

var findChanges = &FindChanges{Checks: 33, Resolved: 2, StillFail: 3, PassBoth: 25, NotTestedBoth: 3, NowFails: 0}

func useCompare(c string, k1, n1, k2, n2 int, extra string) CaseRow {
	iv := NewInterval(k1, n1, k2, n2)
	facts := []Fact{fact("interval", readingText(iv))}
	if extra != "" {
		facts = append(facts, fact("state", extra))
	}
	return CaseRow{Case: c, Stage: "use", Counts: counts(Cmp(k1, k2), Cmp(n1-k1, n2-k2), Cmp(0, 0), Cmp(0, 0), Cmp(0, 0)), Change: iv.Reading,
		Interval: iv, Facts: facts, Evidence: []string{c + "/claude-code-1/"}}
}

func same(what, v string) Comparison { return Comparison{What: what, Same: true, Older: v, Newer: v} }

// settled is o with its rows read over every row compared (SettleReadings), as a compare prints it.
func settled(o Output) Output {
	n := SettleReadings(o.Data)
	o.Data.Result.RowsCompared = &n
	for _, st := range []struct {
		name string
		rd   **Readings
	}{{"pick", &o.Data.Result.Pick}, {"use", &o.Data.Result.Use}} {
		if *st.rd == nil {
			continue
		}
		var rd Readings
		for _, c := range o.Data.Cases {
			if c.Stage == st.name && c.Interval != nil {
				switch c.Change {
				case ReadingUp:
					rd.Up++
				case ReadingDown:
					rd.Down++
				default:
					rd.NoClearChange++
				}
			}
		}
		*st.rd = &rd
	}
	return o
}

func fixtureCompare() Output {
	a, b := "runs/20261218-1432-quick/", "runs/20261222-0915-quick/"
	return settled(Output{Schema: SchemaCompare, Command: "sax report --compare " + a + " " + b, Version: fixVersion,
		Warnings: []string{"both runs are quick: one attempt a case can't show use moving; compare full runs for that"},
		Data: &Data{Header: Header{Subject: a + " → " + b, Stages: []string{"find", "use"}, Harnesses: []string{"claude-code"}, Est: Free(), ElapsedS: 1},
			Stages: []StageRow{
				findCompareStage(StageRow{Stage: "named", Tested: "not tested: quick runs no pick", Counts: Counts{NotTested: Cmp(1, 1)}}),
				{Stage: "use", Tested: "3 attempts, 3 cases", Counts: counts(Cmp(2, 3), Cmp(1, 0), Cmp(0, 0), Cmp(0, 0), Cmp(0, 0)),
					Basis: &Basis{Fact: Cmp(2, 2), JudgeDependent: Cmp(0, 1), JudgeOnly: Cmp(0, 0)},
					Rates: &Rates{Older: &Rates{FailRate: &Ratio{1, 3}, PassRate: &Ratio{2, 3}, FactPassRate: &Ratio{2, 3}},
						Newer: &Rates{FailRate: &Ratio{0, 3}, PassRate: &Ratio{3, 3}, FactPassRate: &Ratio{2, 3}}},
					Sub: []StageRow{{Stage: "rates", Tested: "fail 1/3 → 0/3"}}},
			},
			Cases: append(findCompare(), useCompare("use/who-signed", 1, 1, 1, 1, ""), useCompare("use/void-offer", 1, 1, 1, 1, ""),
				useCompare("build/send-offer", 0, 1, 1, 1, "status draft → completed")),
			Result: &Result{Comparable: []Comparison{same("config_digest", "7f3c2a1e"), same("plan", "quick: claude-code, 1 sample"), same("sax_rev", "0.3.0"),
				same("models", "claude-sonnet-5-5"), same("web_search", "on"), same("probe_targets", "vellumtide.example")},
				Find: findChanges, Use: &Readings{NoClearChange: 3}, EvidenceIn: "newer"},
			NotTested: quickNT},
		Text: TextOnly{Result: []string{"same config (7f3c2a1e), plan, sax revision, models, web search and probe targets",
			"find (33 checks): 2 resolved · 3 still fail · 25 pass both · 3 not tested both · 0 now fails",
			"use: 0 up · 0 down · 3 no clear change (Fisher's exact test, Holm-adjusted over all 3 rows compared; each case's graded attempts)",
			"evidence refs point into the newer run"}},
		Next: []Next{fullRun, {Command: "sax report " + b + " --case <id>", What: "the full view of one case", Cost: Free()}}})
}

func fixtureRecheckFind() Output {
	a, b := "runs/20261218-1432-quick/", "runs/20261222-0900-find/"
	fc := func(id, older, newer, change, ev string) FactChange {
		return FactChange{Fact: id, Older: older, Newer: newer, Change: change, Evidence: []string{ev}}
	}
	pricing := fc("pricing_text", "no price on the home page", "\"$0.80 per envelope sent\" on the home page", "changed", "probe.json#2")
	pricing.OlderObs, pricing.NewerObs = obs(map[string]any{"prices": []string{}, "page": "/"}), obs(map[string]any{"prices": []string{"$0.80 per envelope sent"}, "page": "/"})
	return Output{Schema: SchemaCompare, Command: "sax report --compare " + a + " " + b, Version: fixVersion,
		Data: &Data{Header: Header{Subject: a + " → " + b, Stages: []string{"find"}, Est: Free(), ElapsedS: 1},
			Stages: []StageRow{findCompareStage(StageRow{Stage: "named", Tested: "not tested: neither run has pick data", Counts: Counts{NotTested: Cmp(1, 1)}})},
			Cases:  findCompare(),
			FactChanges: []FactChange{pricing,
				fc("guessed-urls", "/pricing → 404", "/pricing → 200", "changed", "probe.json#12"),
				fc("llms_txt", "llms.txt links /docs/legacy-v0", "llms.txt links /docs/legacy-v0", "unchanged", "probe.json#7"),
				fc("openapi-findable", "/openapi.json: 9 operations", "/openapi.json: 9 operations", "unchanged", "probe.json#9"),
				fc("listing_keyless", "6 MCP tools listed without a key", "6 MCP tools listed without a key", "unchanged", "probe.json#19"),
				fc("mcp-tool-metadata", "each MCP tool has readOnlyHint", "each MCP tool has readOnlyHint", "unchanged", "probe.json#19"),
				fc("docs-fetch-bloat", "12 docs pages, median 1.1 KB, 78% text", "12 docs pages, median 1.1 KB, 78% text", "unchanged", "probe.json"),
			},
			Result: &Result{Comparable: []Comparison{same("sax_rev", "0.3.0"), same("probe_targets", "vellumtide.example, /docs, /mcp, /openapi.json")},
				Find: findChanges, FactsChanged: &FactTally{Changed: 2, Unchanged: 5}, EvidenceIn: "newer"},
			NotTested: []NotTested{{What: "find: named", Why: "neither run has pick data"}, {What: "use", Why: "the newer run is find only"}}},
		Text: TextOnly{Result: []string{"same sax revision (0.3.0) and probe targets (vellumtide.example, /docs, /mcp, /openapi.json)",
			"find (33 checks): 2 resolved · 3 still fail · 25 pass both · 3 not tested both · 0 now fails · facts: 2 changed, 5 unchanged",
			"resolved means a deterministic check went fail → pass; it says nothing about whether agents find Vellumtide more often",
			"evidence refs point into the newer run"}},
		Next: []Next{{Command: "sax report " + b + " --case <id>", What: "the full view of one check", Cost: Free()}}}
}

func pickCompareHarness(h, c string, k1, k2 int) CaseRow {
	iv := NewInterval(k1, 6, k2, 6)
	return CaseRow{Harness: h, Counts: counts(Cmp(k1, k2), Cmp(6-k1, 6-k2), Cmp(0, 0), Cmp(0, 0), Cmp(0, 0)), Change: iv.Reading, Interval: iv,
		Facts: []Fact{fact("interval", readingText(iv))}, Evidence: []string{"pick-study/" + c + "/" + h + "/"}}
}

func pickCompare(c string, k1, k2 int, hs ...CaseRow) CaseRow {
	iv := NewInterval(k1, 12, k2, 12)
	return CaseRow{Case: "pick/" + c, Stage: "pick", Counts: counts(Cmp(k1, k2), Cmp(12-k1, 12-k2), Cmp(0, 0), Cmp(0, 0), Cmp(0, 0)),
		Change: iv.Reading, Interval: iv, Facts: []Fact{fact("interval", readingText(iv))}, Evidence: []string{"pick-study/" + c + "/"}, Harnesses: hs}
}

func fixtureRecheckPick() Output {
	a, b := "runs/20261218-1510-pick/", "runs/20261222-1000-pick/"
	return settled(Output{Schema: SchemaCompare, Command: "sax report --compare " + a + " " + b, Version: fixVersion,
		Warnings: []string{"sax revision differs: 0.3.0 → 0.3.1 (the classifier's prompt is unchanged; re-run both sides on one revision to rule it out)"},
		Data: &Data{Header: Header{Subject: a + " → " + b, Stages: []string{"pick"}, Harnesses: []string{"claude-code", "codex"}, Est: Free(), ElapsedS: 1},
			Stages: []StageRow{
				{Stage: "find", Tested: "not tested: these runs are pick only", Sub: []StageRow{
					{Stage: "named", Tested: "named in 4 of 12 → 5 of 12 unbranded answers · no clear change", Interval: NewInterval(4, 12, 5, 12)}}},
				{Stage: "pick", Tested: "2 prompts: 1 open, 1 head-to-head", Sub: []StageRow{
					{Stage: "open prompts", Tested: "12 answers a side", Counts: counts(Cmp(2, 3), Cmp(10, 9), Cmp(0, 0), Cmp(0, 0), Cmp(0, 0)),
						Basis: &Basis{Fact: Cmp(0, 0), JudgeDependent: Cmp(0, 0), JudgeOnly: Cmp(2, 3)}},
					{Stage: "share", Tested: "2 of 12 → 3 of 12 classified open answers · no clear change", Interval: NewInterval(2, 12, 3, 12)},
					{Stage: "head-to-heads", Tested: "12 answers a side", Counts: counts(Cmp(5, 6), Cmp(7, 6), Cmp(0, 0), Cmp(0, 0), Cmp(0, 0)),
						Basis: &Basis{Fact: Cmp(0, 0), JudgeDependent: Cmp(0, 0), JudgeOnly: Cmp(5, 6)}},
					{Stage: "memory baseline", Tested: "named 0 of 4 → 0 of 4, reported apart"},
				}},
			},
			Cases: []CaseRow{
				pickCompare("esign-startup", 2, 3, pickCompareHarness("claude-code", "esign-startup", 1, 2), pickCompareHarness("codex", "esign-startup", 1, 1)),
				pickCompare("offer-letters", 5, 6, pickCompareHarness("claude-code", "offer-letters", 3, 3), pickCompareHarness("codex", "offer-letters", 2, 3)),
			},
			Result: &Result{Comparable: []Comparison{{What: "sax_rev", Older: "0.3.0", Newer: "0.3.1"}, same("models", "claude-sonnet-5-5, gpt-6.2-sol"),
				same("web_search", "on"), same("prompt_wording", "sha256 9c41…")},
				MatchedOn: []string{"study", "prompt", "harness", "model", "mode", "web search"}, Pick: &Readings{NoClearChange: 2}},
			NotTested: []NotTested{{What: "find: probe", Why: "these runs are pick only"}, {What: "use", Why: "these runs are pick only"}}},
		Text: TextOnly{Result: []string{"matched on study, prompt, harness, model, mode and web search · prompt wording same (a changed prompt is refused)",
			"pick: 0 up · 0 down · 2 no clear change (Fisher's exact test, Holm-adjusted over all 8 rows compared; n = 12 a side)",
			"pick results are never marked resolved: search indexes and models move them too"}},
		Next: []Next{{Command: "sax test pick --full --harness claude-code,codex --out <dir> --max-usd <cap>", What: "another pick run, for more answers to compare", Cost: Est(4.76)},
			{Command: "sax report " + b + " --case <id>", What: "the full view of one prompt: every answer and its quotes", Cost: Free()}}})
}
