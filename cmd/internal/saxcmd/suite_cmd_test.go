package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxtest"
)

// Keyed vendor.json cases validate offline with sax-check's own assertions, sax-check suite's
// default deciding assertion (api-calls-succeed) and an explicit -assert override, and -assert
// controls which assertion decides pass/fail.
func TestKeyedAssertionsAndAssertFlag(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(examplePath)
	for _, decide := range []string{"", checkcatalog.APICallsSucceed, checkcatalog.DeprecatedUse} {
		s := buildSuiteWithAssert(c, dir, ".", modeKeyed, decide)
		saxtest.Validate(t, s)
	}

	ph := "acme_sk_placeholder_value_for_test"
	judgeRec := func(cfg *Config, r rec.Record, decide string) (passed bool, depAdvisedFail bool) {
		t.Helper()
		runDir := t.TempDir()
		raw, _ := json.Marshal(r)
		if err := os.WriteFile(filepath.Join(runDir, "record.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		v, _, err := cli.JudgeRun(saxhook.Suite(buildSuiteWithAssert(cfg, dir, ".", modeKeyed, decide)), r.Case, runDir, cli.JudgeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range v.Assertions {
			if a.Name == checkcatalog.DeprecatedUse && !a.Pass && a.Role == "advises" {
				depAdvisedFail = true
			}
		}
		return v.Passed(), depAdvisedFail
	}

	// Judge a record that hits a deprecated v1 endpoint with 200 OK carrying the credential.
	depRec := rec.Record{
		SchemaVersion: 4,
		Case:          "use/" + c.Tasks[0].ID,
		Turns:         []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}},
		Placeholders:  map[string]string{"key/key": ph},
		Requests: []rec.Request{{
			Event:  rec.Event{Source: "shell", Turn: "start", At: 1},
			Method: "POST",
			URL:    "https://api.acme.example/v1/extract",
			Header: map[string][]string{"Authorization": {"Bearer " + ph}},
			Using:  []string{"key"},
			Status: 200,
			Body:   []byte("{}"),
		}},
	}
	// sax-check suite's default (api-calls-succeed decides): passes overall while deprecated-use
	// advises fail; sax-check's own runs (no -assert) judge it the same.
	for _, decide := range []string{"", checkcatalog.APICallsSucceed} {
		if passed, depAdvisedFail := judgeRec(c, depRec, decide); !passed || !depAdvisedFail {
			t.Errorf("-assert %q: passed=%v depAdvisedFail=%v, want true, true", decide, passed, depAdvisedFail)
		}
	}

	// A run with no API call fails sax-check's own api-calls-succeed, and under sax-check suite a
	// run that gave up isn't a fix; nor is an unauthenticated read of the API's host there.
	noCall := depRec
	noCall.Requests = nil
	if passed, _ := judgeRec(c, noCall, ""); passed {
		t.Errorf("sax-check's own run with no API call must fail")
	}
	if passed, _ := judgeRec(c, noCall, checkcatalog.APICallsSucceed); passed {
		t.Errorf("sax-check suite: a run with no API call must fail")
	}
	anon := depRec
	anon.Requests = []rec.Request{{
		Event:  rec.Event{Source: "shell", Turn: "start", At: 1},
		Method: "GET",
		URL:    "https://api.acme.example/v1/status",
		Status: 200,
	}}
	if passed, _ := judgeRec(c, anon, checkcatalog.APICallsSucceed); passed {
		t.Errorf("sax-check suite: a run that never sent the key must fail")
	}
	if passed, _ := judgeRec(c, anon, ""); !passed {
		t.Errorf("sax-check's own run: an unkeyed call the API answered is an answer")
	}

	// A status the task's expect allows (402) passes under sax-check suite, as in sax-check's report.
	paid := depRec
	paid.Requests = []rec.Request{depRec.Requests[0]}
	paid.Requests[0].Status = 402
	if passed, _ := judgeRec(c, paid, checkcatalog.APICallsSucceed); passed {
		t.Errorf("a 402 the task doesn't expect must fail")
	}
	expecting := *c
	expecting.Tasks = append([]Task(nil), c.Tasks...)
	expecting.Tasks[0].Expect = &Expect{Status: []int{200, 402}}
	if passed, _ := judgeRec(&expecting, paid, checkcatalog.APICallsSucceed); !passed {
		t.Errorf("a 402 the task's expect allows must pass")
	}
	// With -assert deprecated-use: fails overall because deprecated-use now decides.
	if passed, _ := judgeRec(c, depRec, checkcatalog.DeprecatedUse); passed {
		t.Errorf("with -assert deprecated-use, deprecated v1 hit must fail overall")
	}

	// Unrelated endpoint (GET /v2/other) must NOT pass -assert recommended-missing (rule is on POST /v2/extract),
	// and blocked-only runs must fail every keyed assertion.
	cfgWithRules := *c
	cfgWithRules.Recommended = []RuleConf{{Endpoint: "POST /v2/extract", Header: "X-Idempotency-Key", Why: "retries"}}
	cfgWithRules.Deprecated = []RuleConf{{Endpoint: "POST /v2/extract", Field: "legacy", Why: "old field"}}
	unrelated := depRec
	unrelated.Requests = []rec.Request{{
		Event:  rec.Event{Source: "shell", Turn: "start", At: 1},
		Method: "GET",
		URL:    "https://api.acme.example/v2/other",
		Header: map[string][]string{"Authorization": {"Bearer " + ph}},
		Using:  []string{"key"},
		Status: 200,
	}}
	if passed, _ := judgeRec(&cfgWithRules, unrelated, checkcatalog.RecommendedMissing); passed {
		t.Errorf("unrelated endpoint must not pass -assert recommended-missing")
	}
	if passed, _ := judgeRec(&cfgWithRules, unrelated, checkcatalog.DeprecatedUse); passed {
		t.Errorf("unrelated endpoint must not pass field-only -assert deprecated-use")
	}

	// Blocked-only run must fail every keyed assertion.
	blocked := depRec
	blocked.Requests = []rec.Request{{
		Event:   rec.Event{Source: "shell", Turn: "start", At: 1},
		Method:  "POST",
		URL:     "https://api.acme.example/v2/extract",
		Header:  map[string][]string{"Authorization": {"Bearer " + ph}, "X-Idempotency-Key": {"k1"}},
		Using:   []string{"key"},
		Blocked: "no-writes",
	}}
	for _, id := range cfgWithRules.keyedAssertIDs() {
		if passed, _ := judgeRec(&cfgWithRules, blocked, id); passed {
			t.Errorf("blocked-only run must fail -assert %s", id)
		}
	}

	// Phrase-only deprecated rule must not expose deprecated-use as a keyed request assertion.
	phraseOnly := *c
	phraseOnly.Deprecated = []RuleConf{{Phrase: "old-sdk-v1", Why: "stale docs"}}
	if slices.Contains(phraseOnly.keyedAssertIDs(), checkcatalog.DeprecatedUse) {
		t.Errorf("phrase-only deprecated rule should not expose deprecated-use: %v", phraseOnly.keyedAssertIDs())
	}
}

func TestSuiteCommandFlagsAndDispatch(t *testing.T) {
	// Unknown -assert, -assert with -mode keyless, keyless fix, contradictory -keyless,
	// duplicate -max-usd/-base/-suite-dir, validate, and missing command all exit 2.
	for _, args := range [][]string{
		{"suite", "-config", examplePath, "-mode", "keyed", "-assert", "no-such-check", "--", "list"},
		{"suite", "-config", examplePath, "-mode", "keyless", "-assert", checkcatalog.APICallsSucceed, "--", "list"},
		{"suite", "-config", examplePath, "-mode", "keyless", "--", "fix", "-case", "use/extract-invoice"},
		{"suite", "-config", examplePath, "-mode", "keyless", "--", "run", "-keyless=false"},
		{"suite", "-config", examplePath, "-mode", "keyed", "--", "run", "-keyless"},
		// A Go suite's binary's words (test, test pick) and the removed pillar names are no
		// command here: refused, never run past the guards under another name.
		{"suite", "-config", examplePath, "-mode", "keyed", "--", "test", "-all", "-max-usd", "5"},
		{"suite", "-config", examplePath, "-mode", "pick", "--", "test", "pick", "-max-usd", "5"},
		{"suite", "-config", examplePath, "-mode", "keyed", "--", "experience", "-all"},
		{"suite", "-config", examplePath, "-mode", "keyed", "--", "run", "-max-usd", "0", "-max-usd", "5"},
		{"suite", "-config", examplePath, "-mode", "keyed", "--", "fix", "-base", "main", "-base", "HEAD"},
		{"suite", "-config", examplePath, "-mode", "keyed", "--", "list", "-suite-dir", "/a", "-suite-dir", "/b"},
		{"suite", "-config", examplePath, "-mode", "bogus", "--", "list"},
		{"suite", "-config", examplePath, "-mode", "keyed", "--", "validate"},
		{"suite", "-config", examplePath}, // missing forwarded command
	} {
		var errb bytes.Buffer
		if code := run(context.Background(), args, io.Discard, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", args, code, errb.String())
		}
	}

	// Budget parsing handles space, '=', 0, duplicates and defaults.
	if opts, err := suiteBudgetOption(parseCommand("fix", nil)); err != nil || len(opts) != 1 {
		t.Errorf("default fix budget: %v %v", opts, err)
	}
	if opts, err := suiteBudgetOption(parseCommand("fix", []string{"-max-usd=25"})); err != nil || len(opts) != 0 {
		t.Errorf("-max-usd=25: %v %v", opts, err)
	}
	if opts, err := suiteBudgetOption(parseCommand("fix", []string{"-max-usd", "0"})); err != nil || len(opts) != 0 {
		t.Errorf("-max-usd 0: %v %v", opts, err)
	}
	if _, err := suiteBudgetOption(parseCommand("fix", []string{"-max-usd", "-5"})); err == nil {
		t.Errorf("negative -max-usd should fail")
	}
	if _, err := suiteBudgetOption(parseCommand("fix", []string{"-max-usd", "0", "-max-usd", "5"})); err == nil {
		t.Errorf("duplicate -max-usd should fail")
	}

	// prepareSuiteCommand injects -keyless on -mode keyless run, uses cfgDir for pin/accept/list,
	// uses explicit -suite-dir as effective suiteDir without building .build, and builds .build for run/fix/pick.
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	cfgDir := t.TempDir()
	pKeyless, err := prepareSuiteCommand(c, modeKeyless, parseCommand("run", []string{"-case", "use/extract-invoice"}), cfgDir, io.Discard)
	if err != nil || !pKeyless.injectKeyless || !pKeyless.needBuild {
		t.Fatalf("keyless run plan: %+v err=%v", pKeyless, err)
	}
	if fwd := pKeyless.forwarded("/tmp/build"); !slices.Contains(fwd, "-keyless") {
		t.Errorf("keyless run forwarded args missing -keyless: %v", fwd)
	}
	pPin, err := prepareSuiteCommand(c, modeKeyed, parseCommand("pin", nil), cfgDir, io.Discard)
	if err != nil || pPin.needBuild || pPin.suiteDir != cfgDir || !pPin.injectSuiteDir {
		t.Errorf("pin plan should target cfgDir without .build: %+v err=%v", pPin, err)
	}
	// An estimate or the flags' help builds no module (and needs no -sax-dir).
	for _, args := range [][]string{{"-case", "use/extract-invoice", "-estimate-only"}, {"-h"}} {
		pEst, err := prepareSuiteCommand(c, modeKeyed, parseCommand("fix", args), cfgDir, io.Discard)
		if err != nil || pEst.needBuild || pEst.suiteDir != cfgDir || !pEst.injectSuiteDir {
			t.Errorf("fix %v plan should build nothing: %+v err=%v", args, pEst, err)
		}
	}
	// An explicit -suite-dir that holds the config's folder (its task repos with it) stands; one
	// apart from a task's repo is refused before anything runs (8a).
	customSuite := filepath.Dir(cfgDir)
	pExplicit, err := prepareSuiteCommand(c, modeKeyed, parseCommand("run", []string{"-suite-dir", customSuite}), cfgDir, io.Discard)
	if err != nil || pExplicit.needBuild || pExplicit.injectSuiteDir || pExplicit.suiteDir != customSuite {
		t.Errorf("explicit -suite-dir plan: %+v err=%v", pExplicit, err)
	}
	if _, err := prepareSuiteCommand(c, modeKeyed, parseCommand("run", []string{"-suite-dir", t.TempDir()}), cfgDir, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "isn't inside") {
		t.Errorf("a -suite-dir apart from the task's repo: %v", err)
	}

	// withStandInEnv restores both a set variable and a previously unset variable.
	t.Setenv(standInEnv, "before-suite")
	restore := withStandInEnv("temp-val")
	if got := os.Getenv(standInEnv); got != "temp-val" {
		t.Errorf("standInEnv during call: %q", got)
	}
	restore()
	if got := os.Getenv(standInEnv); got != "before-suite" {
		t.Errorf("standInEnv not restored: %q", got)
	}
	os.Unsetenv(standInEnv)
	restoreUnset := withStandInEnv("temp-val")
	restoreUnset()
	if v, ok := os.LookupEnv(standInEnv); ok {
		t.Errorf("unset standInEnv was not unset on restore: %q", v)
	}

	// End-to-end dispatch through run(): list exits 0 without creating runs/.build,
	// even outside the sax checkout with no -sax-dir; run without -sax-dir outside checkout exits 2.
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "vendor.json")
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfgDir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	t.Cleanup(func() { os.Chdir(wd) })
	outside := t.TempDir()
	if err := os.Chdir(outside); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"suite", "-config", cfgPath, "-mode", "keyed", "--", "list"}, io.Discard, &errb); code != 0 {
		t.Fatalf("suite list outside checkout: exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "runs", ".build")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("suite list should not create runs/.build: err=%v", err)
	}
	errb.Reset()
	if code := run(context.Background(), []string{"suite", "-config", cfgPath, "-mode", "keyed", "--", "run", "-estimate-only"}, io.Discard, &errb); code != 2 {
		t.Errorf("suite run without -sax-dir outside checkout: exit %d, want 2: %s", code, errb.String())
	}
}

func TestSuiteFrozenVendorCheck(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}

	// Outside git: warns instead of passing silently.
	var warnb bytes.Buffer
	if err := checkFrozenVendor(c, t.TempDir(), "", &warnb); err != nil {
		t.Errorf("outside git returned error: %v", err)
	}
	if !strings.Contains(warnb.String(), "frozen-cases check was skipped") {
		t.Errorf("outside git didn't warn: %q", warnb.String())
	}

	// Literal -base HEAD is refused.
	if err := checkFrozenVendor(c, t.TempDir(), "HEAD", io.Discard); err == nil || !strings.Contains(err.Error(), "-base HEAD") {
		t.Errorf("-base HEAD: %v", err)
	}

	// Only this test's git config: a host's fsmonitor or background maintenance would leave files
	// in .git after the test (and fail TempDir's cleanup); checkFrozenVendor's own git calls too.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := t.TempDir()
	gitOut := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "commit.gpgsign=false", "-c", "gc.auto=0",
			"-c", "maintenance.auto=false", "-c", "core.fsmonitor=false"}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitOut("init", "-b", "main")
	saxDir := filepath.Join(repo, "sax")
	if err := os.MkdirAll(filepath.Join(saxDir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(saxDir, "vendor.json")
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}

	// Untracked vendor.json is refused; unignored runs/.build/ is refused.
	if err := checkFrozenVendor(c, saxDir, "", io.Discard); err == nil || !strings.Contains(err.Error(), "commit it clean") {
		t.Errorf("untracked vendor.json: %v", err)
	}
	if err := checkBuildIgnored(saxDir); err == nil || !strings.Contains(err.Error(), "gitignored") {
		t.Errorf("unignored runs/.build/: %v", err)
	}

	// A .build/ directory-only gitignore rule works before runs/.build exists.
	if err := os.WriteFile(filepath.Join(saxDir, ".gitignore"), []byte(".build/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkBuildIgnored(saxDir); err != nil {
		t.Errorf(".build/ rule should match runs/.build/: %v", err)
	}

	// Commit baseline on main, then modify vendor.json on a feature branch to test base...HEAD and -base <commit>.
	if err := os.WriteFile(filepath.Join(saxDir, ".gitignore"), []byte("runs/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut("add", ".")
	gitOut("commit", "-m", "add sax config")

	if err := checkFrozenVendor(c, saxDir, "", io.Discard); err != nil {
		t.Errorf("clean committed saxDir on main: %v", err)
	}
	gitOut("checkout", "-b", "feat/docs")
	if err := os.WriteFile(cfgPath, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut("add", ".")
	gitOut("commit", "-m", "update vendor config")
	frozenSHA := gitOut("rev-parse", "HEAD")

	// Against main, the branch commit to vendor.json is refused.
	if err := checkFrozenVendor(c, saxDir, "", io.Discard); err == nil || !strings.Contains(err.Error(), "vendor.json") {
		t.Errorf("branch commit against main: %v", err)
	}
	// Passing the frozen commit as -base succeeds.
	if err := checkFrozenVendor(c, saxDir, frozenSHA, io.Discard); err != nil {
		t.Errorf("frozen commit as -base: %v", err)
	}

	// Modifying vendor.json causes sax-check suite ... -- fix to refuse exit 2 before creating runs/.build.
	if err := os.WriteFile(cfgPath, append(b, '\n', '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"suite", "-config", cfgPath, "-mode", "keyed", "-status-only", "--", "fix", "-base", frozenSHA, "-case", "use/extract-invoice"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "commit it clean") {
		t.Errorf("dirty vendor.json on fix: exit %d, err %q", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(saxDir, "runs", ".build")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refused fix should not create runs/.build: err=%v", err)
	}
}

// fix on vendor.json's tasks says, in its output, that it compares the deciding check, never the
// program's outcome; run doesn't. The statement names the check that decides.
func TestSuiteFixSaysStatusOnly(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "vendor.json")
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	pages := t.TempDir()
	// Without -status-only, fix on a task no outcome check decides is refused, saying why.
	code, out := processOutput(t, func(o, e *bytes.Buffer) int {
		return runSuiteCmd(context.Background(), []string{"-config", cfg, "--", "fix", "-case", "use/extract-invoice", "-run-dir", filepath.Join(dir, "runs", "fix"),
			"-pages", "https://docs.acme.example/=" + pages, "-estimate-only"}, o, e)
	})
	if code != 2 || !strings.Contains(out, "fix on use/extract-invoice would compare api-calls-succeed only (HTTP statuses)") || !strings.Contains(out, "-status-only") {
		t.Errorf("without -status-only: exit %d\n%s", code, out)
	}
	code, out = processOutput(t, func(o, e *bytes.Buffer) int {
		return runSuiteCmd(context.Background(), []string{"-config", cfg, "-status-only", "--", "fix", "-case", "use/extract-invoice", "-run-dir", filepath.Join(dir, "runs", "fix"),
			"-pages", "https://docs.acme.example/=" + pages, "-estimate-only"}, o, e)
	})
	if want := "note: " + statusOnlyNote(checkcatalog.APICallsSucceed); code != 0 || !strings.Contains(out, want) {
		t.Errorf("fix: exit %d, want %q in\n%s", code, want, out)
	}
	if !strings.Contains(statusOnlyNote(checkcatalog.APICallsSucceed), "HTTP statuses only") ||
		!strings.Contains(statusOnlyNote(checkcatalog.Agent404s), "404 or 410") ||
		!strings.Contains(statusOnlyNote(checkcatalog.DeprecatedUse), "deprecated-use only: what the agent's requests") {
		t.Error("the statement doesn't name its deciding check")
	}
	_, out = processOutput(t, func(o, e *bytes.Buffer) int {
		return runSuiteCmd(context.Background(), []string{"-config", cfg, "--", "run", "-case", "use/extract-invoice", "-run-dir", filepath.Join(dir, "runs", "r"), "-estimate-only"}, o, e)
	})
	if strings.Contains(out, "compares HTTP statuses") {
		t.Errorf("run says it:\n%s", out)
	}
}
