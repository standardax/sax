package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/refusal"
)

// consentStub stands in for every operation: it prints stdoutText and stderrText, writes the
// refusal record ref (if any) and the output records recs as the real sites do (nothing unless the
// command set their files), and exits code.
func consentStub(t *testing.T, code int, stdoutText, stderrText string, ref *refusal.Record, recs ...outrec.Record) *[]op {
	t.Helper()
	var ran []op
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		ran = append(ran, o)
		fmt.Fprint(stdout, stdoutText)
		fmt.Fprint(stderr, stderrText)
		if ref != nil {
			measure.WriteRefusal(*ref)
		}
		for _, r := range recs {
			measure.WriteRecord(r)
		}
		return code
	}
	return &ran
}

// The refusals a person could answer, as their sites record them.
var (
	// spendRec is the record the cost check itself writes for a config suite run with --max-usd 2 under an
	// estimate of $4.76: -max-usd sets no Budget (suiteBudgetOption), so a higher --max-usd answers it too.
	spendRec    = realSpendRefusal(2, 0, 4.76)
	spendNotice = spendRec.Notice
	liveNotice  = "sax-check: a credential is marked live: this command needs -allow-live, the person's own permission, and -live-notice\n" +
		"sax-check: LIVE KEY NOTICE: this command would use credentials marked live (real money or real data):\n" +
		"  credential vellumtide (VELLUMTIDE_LIVE_KEY)\n  guards: none\n  model spend cap: $10.00 (-max-usd); it doesn't cap what the key spends at the vendor\n" +
		"It runs only with -allow-live -live-notice 1a2b3c4d. Another credential, host, guard or cap needs a new notice.\n"
	liveRec = refusal.Record{Kind: refusal.KindLiveNotice, Code: "R-LIVE", Notice: liveNotice, NoticeHash: "1a2b3c4d",
		RequiredFlags: []string{"-allow-live", "-live-notice <code>"}, Codes: []string{"1a2b3c4d"}}
	codeNotice = "refused: config record runs each case's baseline and reference against the real product. Have a person review " +
		"sax config manifest and sax config plan, then pass the approval code manifest shows: -approve <code>. " +
		"A code from before any change to the config, its folders or sax doesn't match.\n"
	codeRec   = refusal.Record{Kind: refusal.KindApprovalCode, Code: "R-APPROVAL", Notice: codeNotice, RequiredFlags: []string{"-approve <code>"}}
	pricesNot = "sax: -prices sets prices the built-in table doesn't have: run again with -confirm-prices 9f8e7d6c to use them\n"
	pricesRec = refusal.Record{Kind: refusal.KindPrices, Code: "R-APPROVAL", Notice: pricesNot, RequiredFlags: []string{"-confirm-prices <code>"}, Codes: []string{"9f8e7d6c"}}
	capRec    = refusal.Record{Kind: refusal.KindCap, Code: "R-CAP", Notice: "refused: -max-usd 0 lets nothing paid run, -yes or not, and the estimate is about $1.04; nothing was run. Raise -max-usd to run it", CapUSD: outrec.USD(0)}
)

// realSpendRefusal is the refusal the cost check writes for a suite whose Budget is budget, run with -max-usd
// maxUSD, under an estimate of est (no terminal: nothing asks).
func realSpendRefusal(maxUSD, budget, est float64) refusal.Record {
	flags := cli.CostFlags{MaxUSD: maxUSD, MaxSet: true, NoConfirm: true}
	err := flags.Check(budget).Allow(io.Discard, est, false)
	var cr *measure.CostRefused
	if !errors.As(err, &cr) {
		panic(fmt.Sprintf("the cost check didn't refuse: %v", err))
	}
	return cr.Refusal()
}

// contractModes are the three views a golden pins: compact text, -v, and --format json.
var contractModes = []struct {
	suffix string
	pre    []string
	post   []string
}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}}

// runGolden runs line through entry in each mode and compares stdout with testdata/contract/
// <name><suffix>; it returns each mode's exit code and stderr.
func runGolden(t *testing.T, name string, line []string, wantExit int, setup func(t *testing.T)) {
	t.Helper()
	for _, m := range contractModes {
		t.Run(name+m.suffix, func(t *testing.T) {
			inConfigFolder(t)
			fixedClock(t)
			setup(t)
			var out, errb bytes.Buffer
			args := append(append(append([]string{}, m.pre...), line...), m.post...)
			code := entry(context.Background(), args, &out, &errb)
			if code != wantExit {
				t.Fatalf("exit %d, want %d; stdout %s; stderr %s", code, wantExit, out.String(), errb.String())
			}
			if m.suffix == ".json" {
				if errb.Len() != 0 {
					t.Errorf("--format json wrote stderr: %q", errb.String())
				}
				env := oneObject(t, out.String())
				if env.Exit != wantExit || env.OK != (wantExit == 0) {
					t.Errorf("envelope exit %d ok %v", env.Exit, env.OK)
				}
			}
			got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
			compareContractGolden(t, filepath.Join(contractDir, name+m.suffix), got)
		})
	}
}

// TestApprovalContractGolden pins a new form stopped by each refusal a person could answer:
// exit 2, the notice exactly as printed and the flags that answer it, in text and in one JSON
// envelope (data.approval); never an approval code. sax test use prints the contract: its
// approval is on sax.test.v1 when the run wrote data, else sax.approval.v1, and its estimate line
// (the run's progress) is on stderr; sax config record prints no contract of its own yet.
func TestApprovalContractGolden(t *testing.T) {
	for _, c := range []struct {
		name string
		line []string
		code int
		rec  refusal.Record
	}{
		{"approval-spend", []string{"test", "use", "--max-usd", "2"}, 3, spendRec},
		{"approval-spend-pick", []string{"test", "pick", "--max-usd", "2"}, 3, spendRec},
		{"approval-spend-test", []string{"test", "--max-usd", "2"}, 3, spendRec},
		{"approval-live", []string{"test", "use"}, 2, liveRec},
		{"approval-code", []string{"config", "record"}, 2, codeRec},
		{"approval-prices", []string{"fix", "build/send-offer", "-prices", "prices.json"}, 2, pricesRec},
	} {
		runGolden(t, c.name, c.line, 2, func(t *testing.T) {
			consentStub(t, c.code, "estimate: at most 3 runs (3 cases × 1 harness × 1), about $4.76\n", c.rec.Notice, &c.rec)
		})
	}
}

// An approval-code refusal's envelope never carries the code, and its next lines are what a
// person reads before passing one; the live notice's carries the code it printed.
func TestApprovalContractCodes(t *testing.T) {
	inConfigFolder(t)
	for _, c := range []struct {
		line  []string
		code  int
		rec   refusal.Record
		check func(env clicontract.Envelope) bool
	}{
		{[]string{"--format", "json", "config", "record"}, 2, codeRec, func(env clicontract.Envelope) bool {
			a := env.Data.Approval
			return a.Kind == "approval_code" && len(a.Codes) == 0 && a.RequiredFlags[0] == "-approve <code>" && len(env.Next) == 2 &&
				env.Next[0].Command == "sax config manifest" && env.Next[1].Command == "sax config plan" && env.Error.Code == "R-APPROVAL"
		}},
		{[]string{"--format", "json", "test", "use"}, 2, liveRec, func(env clicontract.Envelope) bool {
			a := env.Data.Approval
			return a.Kind == "live_notice" && a.Codes[0] == "1a2b3c4d" && a.NoticeHash == "1a2b3c4d" && env.Error.Code == "R-LIVE" &&
				a.Notice == strings.TrimRight(liveNotice, "\n")
		}},
		{[]string{"--format", "json", "test", "pick", "--max-usd", "2"}, 3, spendRec, func(env clicontract.Envelope) bool {
			return env.Data.Approval.Kind == "spend" && env.Next[0].Command == "sax test pick --dry-run" && *env.Data.Header.CapUSD == 2
		}},
	} {
		consentStub(t, c.code, "", c.rec.Notice, &c.rec)
		var out, errb bytes.Buffer
		if code := entry(context.Background(), c.line, &out, &errb); code != 2 || errb.Len() != 0 {
			t.Fatalf("%v: exit %d, stderr %q", c.line, code, errb.String())
		}
		env := oneObject(t, out.String())
		if env.Schema != clicontract.SchemaApproval || env.Error == nil || env.Error.Type != clicontract.TypeApproval || !c.check(env) {
			t.Errorf("%v: %s", c.line, out.String())
		}
		if strings.Contains(out.String(), "approve 1") {
			t.Errorf("an approval code leaked: %s", out.String())
		}
	}
}

// The reader rule: a record counts only when the exit is its kind's. A spend question the
// command went on past (exit 0), or a live notice with exit 1, prints as before; a hard cap stays
// exit 3 (R-CAP, type refused), never an approval.
func TestApprovalReaderRule(t *testing.T) {
	inConfigFolder(t)
	for _, c := range []struct {
		code int
		rec  refusal.Record
	}{{0, spendRec}, {1, liveRec}, {3, capRec}, {2, spendRec}} {
		consentStub(t, c.code, "LEGACY\n", "said\n", &c.rec)
		var out, errb bytes.Buffer
		if code := entry(context.Background(), []string{"test", "use"}, &out, &errb); code != c.code || out.String() != "LEGACY\n" {
			t.Errorf("%s exit %d: got exit %d, stdout %q", c.rec.Kind, c.code, code, out.String())
		}
	}
	// Under a contract builder, a cap's stop before any data is one sax.error.v1, R-CAP, exit 3.
	consentStub(t, 3, "", capRec.Notice+"\n", &capRec)
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "test", "use", "--dry-run"}, &out, &errb); code != 3 || out.Len() != 0 {
		t.Fatalf("cap: exit %d, stdout %q", code, out.String())
	}
	env := oneObject(t, errb.String())
	if env.Schema != clicontract.SchemaError || env.Error.Code != "R-CAP" || env.Error.Type != clicontract.TypeRefused || env.Exit != 3 {
		t.Errorf("cap: %s", errb.String())
	}
}

// Through a contract builder (validate --live, here refused before any reference ran) the
// approval is the same: sax.approval.v1 when the command had no data, exit 2.
func TestApprovalThroughBuilder(t *testing.T) {
	inConfigFolder(t)
	consentStub(t, 2, "", liveNotice, &liveRec)
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "validate", "--live"}, &out, &errb); code != 2 || errb.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if env := oneObject(t, out.String()); env.Schema != clicontract.SchemaApproval || env.Data.Approval.Kind != "live_notice" {
		t.Errorf("%s", out.String())
	}
	out.Reset()
	if code := entry(context.Background(), []string{"validate", "--live"}, &out, &errb); code != 2 ||
		!strings.Contains(out.String(), "answer with: -allow-live -live-notice <code>") || !strings.Contains(out.String(), "R-LIVE") {
		t.Errorf("text: exit %d\n%s", code, out.String())
	}
}

// Old forms keep their exits and output: the spend refusal stays exit 3 with no approval, since
// they never set the refusal file; sax-check's own JSON wrapper is untouched.
func TestApprovalOldFormsUnchanged(t *testing.T) {
	inConfigFolder(t)
	for _, line := range [][]string{
		{"suite", "-mode", "cases", "-config", "vendor.json", "--", "run", "-max-usd", "2"},
		{"-config", "vendor.json", "-max-usd", "2"},
	} {
		ran := consentStub(t, 3, "OLD STDOUT\n", spendNotice+"\n", &spendRec)
		var out, errb bytes.Buffer
		if code := entry(context.Background(), line, &out, &errb); code != 3 || out.String() != "OLD STDOUT\n" || len(*ran) != 1 {
			t.Errorf("%v: exit %d, stdout %q", line, code, out.String())
		}
		if os.Getenv(refusal.EnvVar) != "" || os.Getenv(outrec.EnvVar) != "" {
			t.Errorf("%v left a record file set", line)
		}
	}
}

// A new form never waits on stdin no person answers: --format json, or stdin or stderr not a
// terminal, sets SAX_NON_INTERACTIVE while it runs (and puts it back).
func TestNewFormsNonInteractive(t *testing.T) {
	inConfigFolder(t)
	t.Setenv(cli.NonInteractiveEnv, "")
	os.Unsetenv(cli.NonInteractiveEnv)
	for _, v := range []string{"CLAUDECODE", "CODEX_SANDBOX", "CURSOR_AGENT", "GEMINI_CLI", "SAX_AGENT"} {
		t.Setenv(v, "")
	}
	seen := ""
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		seen = os.Getenv(cli.NonInteractiveEnv)
		return 0
	}
	var out, errb bytes.Buffer
	entry(context.Background(), []string{"test", "use"}, &out, &errb)
	if seen != "1" {
		t.Errorf("sax test use (no terminal): SAX_NON_INTERACTIVE %q", seen)
	}
	if _, set := os.LookupEnv(cli.NonInteractiveEnv); set {
		t.Errorf("SAX_NON_INTERACTIVE left set after the command")
	}
}

// estimateRec is an estimate record, as RunEstimate, pick's and fix's write them.
func estimateRec(e outrec.Estimate) outrec.Record {
	return outrec.Record{Kind: outrec.KindEstimate, Estimate: &e}
}

// TestPlanContractGolden pins --dry-run's plan (sax.plan.v1) for sax test (quick), test use, test
// pick and fix, built from the estimates the operation recorded, never from its text.
func TestPlanContractGolden(t *testing.T) {
	use := estimateRec(outrec.Estimate{Stage: "use", Planned: "3 runs (3 cases × 1 harness × 1)", Harnesses: []string{"claude-code"},
		USD: outrec.USD(1.04), PricedAt: "a typical run at the model's price", CapUSD: outrec.USD(5), Cases: []outrec.Case{
			{Case: "use/who-signed", Plan: "claude-code · 1 run", USD: outrec.USD(0.18)},
			{Case: "use/void-offer", Plan: "claude-code · 1 run", USD: outrec.USD(0.22)},
			{Case: "build/send-offer", Plan: "claude-code · 1 run", USD: outrec.USD(0.64)}}})
	pick := estimateRec(outrec.Estimate{Stage: "pick", Planned: "study open: 12 to 24 runs", Harnesses: []string{"claude-code", "codex"},
		MinUSD: outrec.USD(2.38), MaxUSD: outrec.USD(4.76), PricedAt: "a typical run of each mode", CapUSD: outrec.USD(10)})
	fix := estimateRec(outrec.Estimate{Stage: "use", Planned: "build/send-offer: 1 recording run, then up to 20 pairs of live and your change",
		Harnesses: []string{"claude-code"}, USD: outrec.USD(9.02), PricedAt: "a typical run at the model's price", PerRunUSD: outrec.USD(0.22), Pairs: 20, CapUSD: outrec.USD(10)})
	key := outrec.Record{Kind: outrec.KindKey, Key: &outrec.Key{Ref: "vellumtide (VELLUMTIDE_LIVE_KEY)", Class: "live", LiveNotice: true}}
	for _, c := range []struct {
		name string
		line []string
		recs []outrec.Record
	}{
		{"plan-test", []string{"test", "--dry-run"}, []outrec.Record{use}},
		{"plan-use", []string{"test", "use", "--dry-run"}, []outrec.Record{use, key}},
		{"plan-pick", []string{"test", "pick", "--dry-run"}, []outrec.Record{pick}},
		{"plan-fix", []string{"fix", "build/send-offer", "--dry-run", "-n", "20"}, []outrec.Record{fix}},
	} {
		runGolden(t, c.name, c.line, 0, func(t *testing.T) {
			consentStub(t, 0, "estimate: LEGACY LINE\nestimate only: nothing was run\n", "", nil, c.recs...)
		})
	}
}

// doctorJSON is what doctor prints with -format json: its checks.
func doctorJSON(failed bool) string {
	checks := []doctorCheck{
		{Stages: []string{"pick", "use"}, Name: "docker", Status: "pass", Detail: "Docker's daemon answers"},
		{Stages: []string{"use"}, Name: "harness key claude-code", Status: "pass", Detail: "ANTHROPIC_API_KEY is set (its value is never printed)"},
		{Stages: []string{"use"}, Name: "sax.lock", Status: "warn", Detail: "missing: images, models and the judge aren't pinned", Fix: "sax config pin"},
	}
	if failed {
		checks[0] = doctorCheck{Stages: []string{"pick", "use"}, Name: "docker", Status: "fail", Detail: "Docker's daemon doesn't answer: Cannot connect to the Docker daemon", Fix: "start Docker"}
	}
	b, _ := json.Marshal(map[string]any{"ok": !failed, "for": []string{"find", "pick", "use"}, "config": "vendor.json", "checks": checks})
	return string(b) + "\n"
}

// TestDoctorContractGolden pins sax doctor (sax.doctor.v1): ready, and a failed check's E- code
// (exit 1). sax-check doctor keeps its earlier output, text and JSON.
func TestDoctorContractGolden(t *testing.T) {
	runGolden(t, "doctor", []string{"doctor"}, 0, func(t *testing.T) { consentStub(t, 0, doctorJSON(false), "", nil) })
	runGolden(t, "doctor-failed", []string{"doctor"}, 1, func(t *testing.T) { consentStub(t, 1, doctorJSON(true), "", nil) })
	t.Run("sax-check doctor", func(t *testing.T) {
		inConfigFolder(t)
		invokedAs = oldName
		t.Cleanup(func() { invokedAs = "sax" })
		ran := consentStub(t, 0, doctorJSON(false), "", nil)
		for _, line := range [][]string{{"doctor"}, {"doctor", "--format", "json"}} {
			var out, errb bytes.Buffer
			if code := entry(context.Background(), line, &out, &errb); code != 0 || out.String() != doctorJSON(false) {
				t.Errorf("%v: exit %d, stdout %q", line, code, out.String())
			}
		}
		if len(*ran) != 2 || len((*ran)[0].Args) != 0 || strings.Join((*ran)[1].Args, " ") != "--format json" {
			t.Errorf("ran %v", *ran)
		}
	})
}

// TestValidateContractGolden pins sax validate: offline with its findings (validate's own,
// recorded), the config's own V- error (exit 2, from config check's findings), and --live's
// references.
func TestValidateContractGolden(t *testing.T) {
	finding := func(state, where, msg string) outrec.Record {
		return outrec.Record{Kind: outrec.KindFinding, Item: &outrec.Item{State: state, Where: where, Message: msg}}
	}
	runGolden(t, "validate", []string{"validate"}, 1, func(t *testing.T) {
		consentStub(t, 1, "LEGACY\n", "", nil,
			finding("error", "", "case use/who-signed: assertion reply-holds can't be proven offline"),
			finding("warning", "use/void-offer", "no recorded sample: its checks have met only hand-written records"),
			finding("needs", "", "case build/send-offer: criteria (a judge decides them)"))
	})
	runGolden(t, "validate-error", []string{"validate"}, 2, func(t *testing.T) {
		if err := os.WriteFile("vendor.json", []byte(`{"product": {"name": "Vellumtide"}, "tasks": "not a list"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		consentStub(t, 2, "", "vendor.json: /tasks: want a list\n", nil)
	})
	ref := func(id, state, reason string) outrec.Record {
		return outrec.Record{Kind: outrec.KindReference, Item: &outrec.Item{Case: id, State: state, Message: reason, Dir: "refs/" + id}}
	}
	runGolden(t, "validate-live", []string{"validate", "--live"}, 1, func(t *testing.T) {
		consentStub(t, 1, "LEGACY\n", "", nil, ref("use/who-signed", "verified", ""),
			ref("use/void-offer", "failed", "status stayed sent: the void request answered 409"),
			ref("build/send-offer", "refused", "its credentials vellumtide are Live (real money or real data); validate -live runs such a case only with -allow-live"))
	})
}

// sax help --format json is sax.help.v1: every command, its arguments, what it does, spends and
// saves; sax help <topic> --format json keeps its document, and sax help's text is unchanged.
func TestHelpContract(t *testing.T) {
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"help", "--format", "json"}, &out, &errb); code != 0 || errb.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
	compareContractGolden(t, filepath.Join(contractDir, "help.json"), got)
	env := oneObject(t, out.String())
	if env.Schema != clicontract.SchemaHelp || len(env.Data.Commands) < 8 {
		t.Errorf("%s", out.String())
	}
	out.Reset()
	if code := entry(context.Background(), []string{"--format", "json", "help", "verify"}, &out, &errb); code != 0 || !strings.Contains(out.String(), `"topic":"verify"`) && !strings.Contains(out.String(), `"topic": "verify"`) {
		t.Errorf("help verify: exit %d %s", code, out.String())
	}
	out.Reset()
	if code := entry(context.Background(), []string{"help"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), commandTree[:40]) {
		t.Errorf("help text: %q", out.String())
	}
}

// Usage errors on the new forms these commands print are typed: U-FLAG, U-CONFLICT, U-COMMAND,
// U-NO-CONFIG, U-ARGS; environment failures E-*.
func TestUsageAndEnvCodes(t *testing.T) {
	for msg, want := range map[string]string{
		"test find takes no --full":                                    "U-FLAG",
		"--keyless and --no-account: give one (no key, or no account)": "U-CONFLICT",
		"discover isn't a command: it's now sax test find":             "U-COMMAND",
		"no config here: pass --config":                                "U-NO-CONFIG",
		"fix takes one case: sax fix <case> [change flags]":            "U-ARGS",
	} {
		if got := usageError(msg).Code; got != want {
			t.Errorf("%q: %s, want %s", msg, got, want)
		}
	}
	for msg, want := range map[string]string{
		"sandbox: the proxy's image sax-proxy:1 isn't on the Docker daemon (build it with make)": "E-IMAGE",
		"ANTHROPIC_API_KEY isn't set: the claude-code runs need it":                              "E-KEY-NOT-SET",
		"VELLUMTIDE_KEY (op://vault/item) doesn't resolve: not signed in":                        "E-KEY-UNRESOLVED",
		"docker: Cannot connect to the Docker daemon at unix:///var/run/docker.sock":             "E-DOCKER",
		"the proxy didn't build: go build failed":                                                "E-PROXY",
		"the judge said no": "",
	} {
		if got := envCodeOf(msg); got != want {
			t.Errorf("%q: %q, want %q", msg, got, want)
		}
	}
	inConfigFolder(t)
	consentStub(t, 0, "", "", nil)
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "test", "use", "--dry-run", "--keyless", "--no-account"}, &out, &errb); code != 2 || out.Len() != 0 {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
	if env := oneObject(t, errb.String()); env.Schema != clicontract.SchemaError || env.Error.Code != "U-CONFLICT" {
		t.Errorf("%s", errb.String())
	}
}

// The check's estimate and a live key's notice record what the plan shows: its task and pick runs
// by stage, and the live credential by name.
func TestCheckEstimateAndKeyRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "records.jsonl")
	t.Setenv(outrec.EnvVar, path)
	writeCheckEstimate(checkconfig.Estimate{Tasks: 1.5, PickAgents: 0.5, PickClassifier: 0.25, TaskRuns: 3, PickRuns: 6, Lines: []checkconfig.EstimateLine{
		{Kind: checkconfig.LineHarness, Harness: "claude-code", Model: "m", TaskRuns: 3, PickRuns: 6, USD: 2},
		{Kind: checkconfig.LineClassifier, Model: "c", PickRuns: 6, USD: 0.25}}}, []string{"claude-code"}, 5)
	writeLiveKey(LiveNotice{Code: "1a2b3c4d", Facts: []string{"credential vellumtide (VELLUMTIDE_LIVE_KEY)", "guards: none"}})
	recs, err := outrec.Read(path)
	if err != nil || len(recs) != 3 {
		t.Fatalf("%v %+v", err, recs)
	}
	if u := recs[0].Estimate; u.Stage != "use" || *u.USD != 1.5 || u.Planned != "3 task runs" || len(u.Cases) != 1 || *u.CapUSD != 5 {
		t.Errorf("use: %+v", u)
	}
	if p := recs[1].Estimate; p.Stage != "pick" || *p.USD != 0.75 || len(p.Cases) != 1 || p.Cases[0].Plan != "6 pick runs · m" {
		t.Errorf("pick: %+v", p)
	}
	if k := recs[2].Key; k.Ref != "vellumtide (VELLUMTIDE_LIVE_KEY)" || k.Class != "live" || !k.LiveNotice {
		t.Errorf("key: %+v", k)
	}
}

// A plan part of which couldn't be priced says so: its total counts only the priced part.
func TestPlanPartlyUnknown(t *testing.T) {
	inConfigFolder(t)
	consentStub(t, 0, "", "", nil, estimateRec(outrec.Estimate{Stage: "use", Planned: "2 runs", USD: outrec.USD(0.5), Unknown: true,
		PricedAt: "a typical run at the model's price; unknown for use/b on cursor", Cases: []outrec.Case{{Case: "use/a", Plan: "1 run", USD: outrec.USD(0.5)}, {Case: "use/b", Plan: "1 run"}}}))
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "test", "use", "--dry-run"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d %s", code, errb.String())
	}
	env := oneObject(t, out.String())
	if len(env.Warnings) != 1 || !strings.Contains(env.Warnings[0], "counts only the priced part") || env.Data.Plan.Cases[1].Est.Kind != clicontract.CostUnknown {
		t.Errorf("%s", out.String())
	}
}

// The spend refusal's record, from the real cost check with no person to ask, carries the text the
// command printed (the refusal), never the question no one saw; asked on a terminal and declined,
// the question.
func TestSpendNoticeIsWhatWasPrinted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refusal.json")
	t.Setenv(refusal.EnvVar, path)
	err := measure.CostCheck{MaxUSD: 2, Capped: true}.Allow(io.Discard, 4.76, false)
	rec, ok, rerr := refusal.Read(path)
	if err == nil || rerr != nil || !ok || rec.Kind != refusal.KindSpend || rec.Notice != err.Error() || strings.Contains(rec.Notice, "[y/N]") {
		t.Fatalf("not asked: %v %v %+v", err, rerr, rec)
	}
	err = measure.CostCheck{MaxUSD: 2, Capped: true, Confirm: func(string) bool { return false }}.Allow(io.Discard, 4.76, false)
	if rec, _, _ = refusal.Read(path); err == nil || !strings.HasSuffix(rec.Notice, "[y/N] ") {
		t.Errorf("asked: %+v", rec)
	}
}

// --dry-run=false is no plan: the command runs as typed, and its estimate's record never makes
// it a plan.
func TestDryRunFalseIsNoPlan(t *testing.T) {
	inConfigFolder(t)
	for _, line := range [][]string{{"test", "use", "--dry-run=false"}, {"fix", "use/a", "--dry-run=false"}} {
		if k := consentLineKey(line); k != "" {
			t.Errorf("%v: %q", line, k)
		}
	}
	ran := consentStub(t, 0, "RAN\n", "", nil, estimateRec(outrec.Estimate{Stage: "use", Planned: "1 run", USD: outrec.USD(1)}))
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"test", "use", "--dry-run=false"}, &out, &errb); code != 0 || out.String() != "RAN\n" || len(*ran) != 1 ||
		slicesContains((*ran)[0].Args, "-estimate-only") {
		t.Errorf("exit %d, stdout %q, ran %v", code, out.String(), *ran)
	}
}

func slicesContains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
