package clicontract

import (
	"fmt"
	"math"
	"strings"
)

// eValue is fix's paired Beta-Binomial e-value for w wins and l losses: 2^m / ((m+1) · C(m, w)).
func eValue(w, l int) float64 {
	m := w + l
	lc, _ := math.Lgamma(float64(m + 1))
	lw, _ := math.Lgamma(float64(w + 1))
	ll, _ := math.Lgamma(float64(l + 1))
	return math.Round(100*math.Exp(float64(m)*math.Ln2-math.Log(float64(m+1))-(lc-lw-ll))) / 100
}

// fixUse is a fix of build/send-offer over seq's pairs (live, your change), stopping at E ≥ 20.
func fixUse(folder, from string, differs []string, seq [][2]string, spent, elapsed float64) Output {
	var pairs []PairRow
	w, l, lp, cp := 0, 0, 0, 0
	outcomes := map[[2]string]string{{"fail", "pass"}: "change_better", {"pass", "fail"}: "live_better", {"pass", "pass"}: "both_pass", {"fail", "fail"}: "both_fail"}
	for i, s := range seq {
		if s[0] != s[1] {
			if s[1] == "pass" {
				w++
			} else {
				l++
			}
		}
		np := 0
		if s[0] == "pass" {
			lp++
			np++
		}
		if s[1] == "pass" {
			cp++
			np++
		}
		var facts []Fact
		if s[0] == "fail" {
			facts = append(facts, fact("live", "live: status draft, expected completed"))
		}
		if s[1] == "fail" {
			facts = append(facts, fact("your_change", "your change: status draft, expected completed"))
		}
		var basis *Basis
		if np > 0 {
			basis = &Basis{Fact: n(0), JudgeDependent: n(np), JudgeOnly: n(0)}
		}
		e := eValue(w, l)
		pairs = append(pairs, PairRow{Pair: i + 1, Live: s[0], YourChange: s[1], Outcome: outcomes[s], E: e, Basis: basis, Facts: facts,
			Evidence: []string{fmt.Sprintf("baseline/%d/", i), fmt.Sprintf("candidate/%d/", i)}})
		if e >= 20 {
			break
		}
	}
	np := len(pairs)
	e := pairs[np-1].E
	res := &FixResult{Settled: e >= 20, PairsRun: np, E: e, SettlesAt: 20, MaxPairs: 20, Statistic: "paired Beta-Binomial e-value",
		YourChange: PassOf{cp, np}, Live: PassOf{lp, np}, Discordant: Discordant{w, l},
		Change:        FixChange{Pages: "https://vellumtide.example/", From: from, Differs: differs},
		PagesExposure: &PagesExposure{Fetched: np, Runs: np, Hosts: []string{"vellumtide.example"}}}
	res.Direction = "not_settled"
	lines := []string{fmt.Sprintf("change: --pages https://vellumtide.example/ from %s (differs: %s)", from, strings.Join(differs, ", "))}
	switch {
	case res.Settled && w > l:
		res.Direction = "better"
		lines = append(lines, fmt.Sprintf("better: settled after %d pairs, E = %.2f ≥ 20 (paired Beta-Binomial e-value over discordant pairs)", np, e))
	case res.Settled:
		res.Direction = "worse"
	default:
		lines = append(lines, fmt.Sprintf("not settled after %d pairs (-n %d): E = %.2f < 20 (paired Beta-Binomial e-value over discordant pairs)", np, np, e))
	}
	lines = append(lines, fmt.Sprintf("your change passed %d of %d · live passed %d of %d · change better %d, live better %d", cp, np, lp, np, w, l),
		fmt.Sprintf("every candidate run fetched the changed pages (%d of %d, through the proxy)", np, np))
	if !res.Settled {
		lines = append(lines, "sax can't tell from these pairs whether this change makes build/send-offer pass more often")
	}
	next := []Next{{Command: "sax report " + folder + " --pair <n>", What: "one pair's evidence", Cost: Free()}}
	if res.Settled {
		next = append(next, Next{Command: "sax test use --full --harness claude-code,codex --max-usd <cap>", What: "every use case on both harnesses", Cost: Est(5.10)})
	} else {
		next = append(next, Next{Command: "sax fix build/send-offer --harness claude-code --pages https://vellumtide.example/=" + from + " -n 40 --max-usd <cap>",
			What: "the same, up to 40 pairs ($1.28 a pair)", Cost: Range(10.24, 51.20)})
	}
	return Output{Schema: SchemaFix, Command: "sax fix build/send-offer --harness claude-code --pages https://vellumtide.example/=" + from + " --max-usd 26",
		Version: fixVersion,
		Data: &Data{Header: Header{Subject: "build/send-offer", Stages: []string{"use"}, Harnesses: []string{"claude-code"}, Saved: str(folder),
			SpentUSD: spent, Est: Range(10.24, 25.60), CapUSD: USD(26), ElapsedS: elapsed},
			Pairs: pairs, Result: &Result{FixResult: res},
			NotTested: []NotTested{signupNT, {What: "codex", Why: "--harness claude-code"}, {What: "other cases", Why: "fix runs one case"}}},
		Text: TextOnly{Result: lines}, Next: next}
}

func fixtureFixUse() Output {
	seq := [][2]string{{"fail", "pass"}, {"fail", "pass"}, {"pass", "pass"}}
	for range 6 {
		seq = append(seq, [2]string{"fail", "pass"})
	}
	return fixUse("runs/20261218-1620-fix-build-send-offer/", "../docs-site/out", []string{"/docs/envelopes", "/docs/legacy-v0", "/llms.txt"}, seq, 9.00, 2460)
}

func fixtureFixUseUnsettled() Output {
	var seq [][2]string
	for _, s := range strings.Fields("pp fp ff pf fp pp fp ff pp pf fp pp ff fp pp pf ff pp fp ff") {
		st := func(b byte) string {
			if b == 'p' {
				return "pass"
			}
			return "fail"
		}
		seq = append(seq, [2]string{st(s[0]), st(s[1])})
	}
	return fixUse("runs/20261218-1750-fix-build-send-offer/", "../docs-site/out-b", []string{"/docs/quickstart"}, seq, 19.80, 5520)
}

func fixtureDryRun() Output {
	return Output{Schema: SchemaPlan, Command: "sax test --harness claude-code --dry-run", Version: fixVersion,
		Data: &Data{Header: Header{Subject: "sax.yaml (quick)", Stages: []string{"find", "use"}, Harnesses: []string{"claude-code"}, Est: Est(1.04),
			CapUSD: USD(5)},
			Plan: &Plan{
				Stages: []PlanStage{{Stage: "find", Planned: "33 probe checks", Est: Free(), PricedAt: "—"},
					{Stage: "use", Planned: "3 attempts, 3 cases", Est: Est(1.04), PricedAt: "p90: $0.18 + $0.22 + $0.55; judge 3 × $0.03"}},
				Cases: []PlanCase{{Case: "use/who-signed", Plan: "claude-code · 1 sample", Est: Est(0.18)},
					{Case: "use/void-offer", Plan: "claude-code · 1 sample", Est: Est(0.22)},
					{Case: "build/send-offer", Plan: "claude-code · 1 sample · judge 3 samples", Est: Est(0.64)}},
				Total: PlanTotal{Est: Est(1.04), CapUSD: USD(5), CapFrom: "quick's default"},
				Key:   &PlanKey{Ref: "VELLUMTIDE_TEST_KEY", Class: "test"}},
			NotTested: quickNT},
		Next: []Next{{Command: "sax test --harness claude-code --max-usd <cap>", What: "runs this plan (quick's default cap is $5.00)", Cost: Est(1.04)},
			{Command: "sax test --full --harness claude-code,codex --dry-run", What: "the plan for every case and harness, and the pick study", Cost: Free()}}}
}

func fixtureDoctor() Output {
	checks := []CheckRow{{"docker", "ok", "Docker 28.1 running · 14 GB free", ""},
		{"images", "ok", "sax-agent:0.3.0 (claude-code 2.1.335, codex 0.98.0) · sax-proxy:0.3.0", ""},
		{"proxy", "ok", "built (sax 0.3.0)", ""},
		{"ANTHROPIC_API_KEY", "ok", "claude-code · judge (anthropic/claude-opus-5-5) · pick classifier", ""},
		{"OPENAI_API_KEY", "ok", "codex", ""},
		{"VELLUMTIDE_TEST_KEY", "ok", "api.secret · class test · starts with vt_test_ (never printed)", ""},
		{"sax.lock", "warn", "missing: images, models and the judge aren't pinned", "sax config pin"},
		{"stage find", "ok", "ready", ""}, {"stage pick", "ok", "ready", ""}, {"stage use", "ok", "ready", ""}}
	return Output{Schema: SchemaDoctor, Command: "sax doctor", Version: fixVersion,
		Data: &Data{Header: Header{Subject: "this machine, sax.yaml", Stages: []string{"find", "pick", "use"}, Harnesses: []string{"claude-code", "codex"},
			Est: Free(), ElapsedS: 3}, Checks: checks,
			NotTested: []NotTested{{What: "the agents themselves", Why: "doctor runs nothing; --test-run sends each one a one-line prompt"}}},
		Next: []Next{{Command: "sax config pin", What: "write sax.lock: pin images, models and the judge", Cost: Free()},
			{Command: "sax doctor --test-run", What: "one one-line prompt to each agent", Cost: Est(0.02)},
			{Command: "sax validate", What: "check sax.yaml, offline", Cost: Free()}}}
}

func fixtureValidate() Output {
	return Output{Schema: SchemaValidate, Command: "sax validate", Version: fixVersion, Exit: 2,
		Error: NewError("V-UNCORRELATED", "app_calls isn't tied to the exercise.", "sax.yaml:104:9 cases[2].verify[0]",
			"match {{run.token}} in sent, or put it in a request's phase"),
		Data: &Data{Header: Header{Subject: "sax.yaml (the agent's first draft)", Est: Free(), ElapsedS: 0.4},
			Findings: []Finding{
				{Code: "V-UNCORRELATED", State: "error", Where: "sax.yaml:104:9 cases[2].verify[0]", Message: "app_calls isn't tied to the exercise.",
					Hint: "match {{run.token}} in sent, or put it in a request's phase"},
				{Code: "W-TASK-NAMES", State: "warning", Where: "sax.yaml:59:5 cases[1].task",
					Message: "the task names /v1/envelopes/{id}/void: a task that names endpoints tests copying.", Hint: "say what the developer wants"}},
			NotTested: []NotTested{{What: "the product, judges", Why: "offline: no model, judge or vendor called (--live, --judges)"}}},
		Next: []Next{{Command: "sax help verify", What: "how verify facts prove, with a passing and a failing example", Cost: Free()}}}
}

func fixtureValidateLive() Output {
	ref := func(c, state, f, ev string) Reference {
		return Reference{Case: c, State: state, Facts: []Fact{fact("reference", f)}, Evidence: []string{ev}}
	}
	return Output{Schema: SchemaValidate, Command: "sax validate --live", Version: fixVersion,
		Data: &Data{Header: Header{Subject: "sax.yaml", Stages: []string{"use"}, Saved: str("runs/20261218-1418-validate-live/"), Est: Free(), ElapsedS: 130},
			References: []Reference{ref("use/who-signed", "pass", "setup ok (2 requests) · reads and reply hold", "reference/use-who-signed/"),
				ref("use/void-offer", "pass", "setup ok (2 requests) · status sent → voided", "reference/use-void-offer/"),
				ref("build/send-offer", "pass", "untouched starter starts (/health 200 in 4 s) · reference: app_calls and status completed hold", "reference/build-send-offer/")},
			NotTested: []NotTested{{What: "use: criteria (build/send-offer)", Why: "--judges runs the judge"}}},
		Next: []Next{{Command: "sax config record", What: "record the references as samples (asks for an approval code)", Cost: Est(0.18)},
			{Command: "sax validate --live --judges", What: "also runs the criteria judge", Cost: Est(0.09)}}}
}

func fixtureErr() Output {
	return Output{Schema: SchemaError, Command: "sax test use", Version: fixVersion, Exit: 1, Preflight: true,
		Error: NewError("E-KEY-NOT-SET", "api.secret names VELLUMTIDE_TEST_KEY, which isn't set.", "sax.yaml:10:11 api.secret",
			"set VELLUMTIDE_TEST_KEY to a vt_test_ key, or point api.secret at op://… or gcpsm://…",
			"sax doctor --for use checks every key without running anything"),
		Data: &Data{Header: Header{Subject: "sax.yaml", Stages: []string{"use"}, Harnesses: []string{"claude-code", "codex"}, Est: Free()},
			NotTested: []NotTested{{What: "everything", Why: "refused before any run started"}}},
		Next: []Next{{Command: "sax doctor --for use", What: "checks what use needs: Docker, images, model keys, VELLUMTIDE_TEST_KEY", Cost: Free()}}}
}

// fixtureApprovalSpend is a paid run refused under --non-interactive: its estimate is over the
// cap, and a person names a higher one.
func fixtureApprovalSpend() Output {
	notice := "est $4.76 for 24 pick runs and their classifier is over --max-usd 2 ($2.00).\nrun again with a cap of at least $4.76 to spend it."
	return Output{Schema: SchemaTest, Command: "sax test pick --full --harness claude-code,codex --max-usd 2 --non-interactive", Version: fixVersion, Exit: 2,
		Error: NewError("R-APPROVAL", "est $4.76 is over the cap of $2.00", "--max-usd 2"),
		Data: &Data{Header: Header{Subject: "sax.yaml", Stages: []string{"pick"}, Harnesses: []string{"claude-code", "codex"}, Est: Est(4.76), CapUSD: USD(2)},
			Approval:  &Approval{Kind: ApprovalSpend, Notice: notice, RequiredFlags: []string{"-yes", CapFlag}, Answer: AnswerAnyOne, Est: &Cost{Kind: CostEst, USD: USD(4.76)}, CapFlag: CapFlag},
			NotTested: []NotTested{{What: "everything", Why: "waiting for a person's answer: nothing ran"}}},
		Next: []Next{{Command: "sax test pick --full --harness claude-code,codex --dry-run", What: "the plan and its estimate", Cost: Free()}}}
}

// fixtureApprovalCode is sax config record refused for its approval code: the code is never
// printed or carried; the person reads the manifest and the plan first.
func fixtureApprovalCode() Output {
	notice := "recording samples runs the references against the live product with the config's key.\nread sax config manifest and sax config plan, then pass the code the plan prints."
	return Output{Schema: SchemaApproval, Command: "sax config record", Version: fixVersion, Exit: 2,
		Error: NewError("R-APPROVAL", "sax config record needs -approve <code>", ""),
		Data: &Data{Header: Header{Subject: "sax.yaml", Stages: []string{"use"}, Est: Est(0.18)},
			Approval: &Approval{Kind: ApprovalApprovalCode, Notice: notice, RequiredFlags: []string{"-approve <code>"}, Answer: AnswerAll, Codes: []string{},
				Est: &Cost{Kind: CostEst, USD: USD(0.18)}, CapFlag: CapFlag},
			NotTested: []NotTested{{What: "everything", Why: "waiting for a person's answer: nothing ran"}}},
		Next: []Next{{Command: "sax config manifest", What: "what recording would run, case by case", Cost: Free()},
			{Command: "sax config plan", What: "the plan and the approval code a person passes", Cost: Free()}}}
}

// fixtures are every fixture by its golden's name.
var fixtures = map[string]func() Output{
	"quick": fixtureQuick, "use-full": fixtureUseFull, "pick-full": fixturePickFull, "report": fixtureReport,
	"compare": fixtureCompare, "recheck-find": fixtureRecheckFind, "recheck-pick": fixtureRecheckPick,
	"fix-use": fixtureFixUse, "fix-use-unsettled": fixtureFixUseUnsettled, "ci": fixtureCI, "dryrun": fixtureDryRun,
	"doctor": fixtureDoctor, "validate": fixtureValidate, "validate-live": fixtureValidateLive, "err": fixtureErr,
	"test-domain": fixtureTestDomain, "approval-spend": fixtureApprovalSpend, "approval-code": fixtureApprovalCode,
}
