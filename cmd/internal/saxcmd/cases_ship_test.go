package saxcmd

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxconfig"
)

// shipConfig is a small config suite with one case and, in TESTS, its tests.
const shipConfig = `{
  "product": "Acme Notes", "domains": ["notes.example"], "home": "https://notes.example/",
  "docs": ["https://docs.notes.example/"],
  "patterns": {"api": "api.notes.example/*", "notes": "api.notes.example/v1/notes"},
  "credentials": [{"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_KEY"},
    "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]}],
  "cases": [{"id": "use/note", "limits": {"turns": 2, "usd": USD, "timeout_minutes": 5},
    "wordings": [{"id": "task", "text": "Make a note with the key in {{env \"acme\"}}."}],
    "checks": [
      {"require": {"as": "made a note", "exists": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}},
      {"never": {"as": "nothing blocked", "exists": {"or": [{"requests": {"blocked": true}}, {"requests": {"refused": true}}]}}}
    ]}]TESTS
}`

// shipDir writes shipConfig (with usd and tests) and files into a new folder: its vendor.json path.
func shipDir(t *testing.T, usd, tests string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	cfg := strings.NewReplacer("USD", usd, "TESTS", tests).Replace(shipConfig)
	if err := os.WriteFile(filepath.Join(dir, "vendor.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "vendor.json")
}

func casesRun(t *testing.T, cfg string, args ...string) (int, string) {
	t.Helper()
	return processOutput(t, func(out, errOut *bytes.Buffer) int {
		return runSuiteCmd(context.Background(), append([]string{"-mode", "cases", "-config", cfg, "--"}, args...), out, errOut)
	})
}

// report and mcp-auth take no suite folder: cases mode doesn't give them one, as the other modes
// don't (takesSuiteDir).
func TestCasesReportTakesNoSuiteDir(t *testing.T) {
	cfg := shipDir(t, "1", "", nil)
	code, out := casesRun(t, cfg, "report", t.TempDir())
	if strings.Contains(out, "-suite-dir") {
		t.Errorf("report got -suite-dir: exit %d\n%s", code, out)
	}
}

// A paid command in cases mode is capped as in the other modes: with no -max-usd and no budget
// in the config, at sax-check's default; a config's own budget stands.
func TestCasesDefaultBudget(t *testing.T) {
	budget := func(cfg, cmd string, args ...string) float64 {
		t.Helper()
		c, err := saxconfig.Open(cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := capCases(c, parseCommand(cmd, args)); err != nil {
			t.Fatal(err)
		}
		return saxhook.Suite(c.Suite).Budget
	}
	cfg := shipDir(t, "4", "", nil)
	for _, cmd := range []string{"run", "fix", "pick"} {
		if got := budget(cfg, cmd); got != suiteDefaultBudgetUSD {
			t.Errorf("%s with no budget: %v, want %v", cmd, got, suiteDefaultBudgetUSD)
		}
	}
	// -max-usd caps the command itself (forwarded), never as a Budget: a Budget is a cap a higher -max-usd
	// doesn't raise, so the spend refusal would offer only -yes.
	if got := budget(cfg, "run", "-max-usd", "25"); got != 0 {
		t.Errorf("run -max-usd 25: Budget %v, want none", got)
	}
	if cc := (cli.CostFlags{MaxUSD: 25, MaxSet: true, NoConfirm: true}).Check(budget(cfg, "run", "-max-usd", "25")); cc.BudgetCap || cc.MaxUSD != 25 {
		t.Errorf("run -max-usd 25: the cost check %+v", cc)
	}
	if got := budget(cfg, "manifest"); got != 0 {
		t.Errorf("manifest: %v", got)
	}
	b, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, bytes.Replace(b, []byte(`"cases"`), []byte(`"budget": 4, "cases"`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := budget(cfg, "run"); got != 4 {
		t.Errorf("the config's budget: %v", got)
	}
}

// validate says, per case, whether a recorded run grounds it, and -require-samples fails a case
// without one; samples import is the way to get one.
func TestCasesRecordedSamples(t *testing.T) {
	cfg := shipDir(t, "1", `,
  "tests": [{"name": "a note", "case": "use/note", "record": {"requests": [
      {"method": "POST", "url": "https://api.notes.example/v1/notes", "status": 201, "response": "{}"}]},
    "expect": {"passed": true}}]`, nil)
	code, out := casesRun(t, cfg, "validate")
	if code != 0 || !strings.Contains(out, "use/note: no recorded sample") || !strings.Contains(out, "samples import") {
		t.Errorf("validate: exit %d\n%s", code, out)
	}
	code, out = casesRun(t, cfg, "validate", "-require-samples")
	if code != 1 || !strings.Contains(out, "use/note: no recorded sample") {
		t.Errorf("validate -require-samples without one: exit %d\n%s", code, out)
	}
	sample := `{"requests": [{"method": "POST", "url": "https://api.notes.example/v1/notes", "status": 201, "response": "{\"id\": \"n1\"}", "using": ["acme"]}]}`
	cfg = shipDir(t, "1", `,
  "tests": [{"name": "a real run", "case": "use/note", "record_file": "samples/note.json", "expect": {"passed": true}}]`,
		map[string]string{"samples/note.json": sample})
	code, out = casesRun(t, cfg, "validate", "-require-samples")
	if code != 0 || !strings.Contains(out, "use/note: 1 recorded sample") {
		t.Errorf("validate -require-samples with one: exit %d\n%s", code, out)
	}
	// A recorded run whose test fails grounds nothing.
	cfg = shipDir(t, "1", `,
  "tests": [{"name": "a real run", "case": "use/note", "record_file": "samples/note.json", "expect": {"passed": false}}]`,
		map[string]string{"samples/note.json": sample})
	if code, out := casesRun(t, cfg, "validate", "-require-samples"); code != 1 || !strings.Contains(out, "use/note: no recorded sample") {
		t.Errorf("a failing sample counted: exit %d\n%s", code, out)
	}
}

// Flags cases mode handles as the other modes do: -assert is refused (a config's cases decide by
// their own checks), validate -h prints validate's flags and runs no test, --suite-dir isn't given
// twice, -require-samples doesn't go with -live, and fix refuses -base HEAD.
func TestCasesFlags(t *testing.T) {
	cfg := shipDir(t, "1", "", nil)
	run := func(pre []string, args ...string) (int, string) {
		t.Helper()
		return processOutput(t, func(out, errOut *bytes.Buffer) int {
			a := append(append([]string{"-mode", "cases", "-config", cfg}, pre...), "--")
			return runSuiteCmd(context.Background(), append(a, args...), out, errOut)
		})
	}
	if code, out := run([]string{"-assert", "api-calls-succeed"}, "manifest"); code != 2 || !strings.Contains(out, "-assert") {
		t.Errorf("-assert: exit %d\n%s", code, out)
	}
	if code, out := run(nil, "validate", "-h"); code != 0 || strings.Contains(out, "recorded sample") || !strings.Contains(out, "-live") {
		t.Errorf("validate -h: exit %d\n%s", code, out)
	}
	if code, out := run(nil, "list", "--suite-dir", filepath.Dir(cfg)); code != 0 || !strings.Contains(out, "use/note") {
		t.Errorf("list --suite-dir: exit %d\n%s", code, out)
	}
	if code, out := run(nil, "validate", "-live", "-require-samples"); code != 2 || !strings.Contains(out, "-require-samples") {
		t.Errorf("validate -live -require-samples: exit %d\n%s", code, out)
	}
	if code, out := run(nil, "fix", "-case", "use/note", "-base", "HEAD", "-pages", "https://docs.notes.example/="+t.TempDir(), "-estimate-only"); code != 2 || !strings.Contains(out, "-base") {
		t.Errorf("fix -base HEAD: exit %d\n%s", code, out)
	}
}

// A case marked skip needs no recorded sample.
func TestCasesSkippedCaseNeedsNoSample(t *testing.T) {
	cfg := shipDir(t, "1", "", nil)
	b, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, bytes.Replace(b, []byte(`"id": "use/note",`), []byte(`"id": "use/note", "skip": "the sandbox is down",`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := casesRun(t, cfg, "validate", "-require-samples")
	if strings.Contains(out, "no recorded sample") || strings.Contains(out, "-require-samples:") {
		t.Errorf("a skipped case: exit %d\n%s", code, out)
	}
}

// -inventory runs the pick prompts' echo check on a config's pick studies, as -mode pick does
// for sax-check's pick: a prompt sharing six words in a row with the vendor's pages is a note,
// never a refusal.
func TestCasesPickInventory(t *testing.T) {
	cfg := shipDir(t, "1", `,
  "picks": [{"id": "pick/notes", "prompts": [{"id": "p", "text": "which notes api keeps every note safe and synced forever for my app?"}]}]`, nil)
	sc, err := saxconfig.Open(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeEchoInventory(t, dir, &Config{Config: *sc.Vendor}, "Acme keeps every note safe and synced forever, on every device.")
	inv := filepath.Join(dir, "inventory.json")
	code, out := processOutput(t, func(o, e *bytes.Buffer) int {
		return runSuiteCmd(context.Background(), []string{"-mode", "cases", "-config", cfg, "-inventory", inv, "--", "pick", "-estimate-only"}, o, e)
	})
	// The pick command runs past the note (this config has no peers, which it refuses).
	if !strings.Contains(out, "note: pick prompt pick/notes/p shares \"keeps every note safe and synced\" with https://www.acme.example/customers/riverbank (a page of the vendor's site)") ||
		!strings.Contains(out, "no peers") {
		t.Errorf("a prompt sharing wording: exit %d\n%s", code, out)
	}
}

// sax-check's probe, crawl and tasks read a vendor.json that also holds cases: its own fields.
func TestLoadConfigReadsACasesConfig(t *testing.T) {
	if _, err := LoadConfig("../../../docs/check/config-suites-example.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig("../../../examples/config/vendor.json"); err != nil {
		t.Fatal(err)
	}
}

// A config's budget can only lower the cap: a config asking for more than -max-usd or the
// default gets the lower one.
func TestCasesConfigBudgetOnlyLowers(t *testing.T) {
	cfg := shipDir(t, "4", "", nil)
	b, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, bytes.Replace(b, []byte(`"cases"`), []byte(`"budget": 1000000, "cases"`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := saxconfig.Open(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := capCases(c, parseCommand("run", nil)); err != nil {
		t.Fatal(err)
	}
	if got := saxhook.Suite(c.Suite).Budget; got != suiteDefaultBudgetUSD {
		t.Errorf("a config budget of 1,000,000: cap %v, want %v", got, suiteDefaultBudgetUSD)
	}
}

// fix's -base refusal resolves the revision: any name for HEAD's commit is refused.
func TestCasesFixBaseResolved(t *testing.T) {
	cfg := shipDir(t, "1", "", nil)
	dir := filepath.Dir(cfg)
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.email=a@b.example", "-c", "user.name=a", "commit", "-q", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	for _, base := range []string{"HEAD~0", "@"} {
		code, out := casesRun(t, cfg, "fix", "-case", "use/note", "-base", base, "-pages", "https://docs.notes.example/="+t.TempDir(), "-estimate-only")
		if code != 2 || !strings.Contains(out, "-base") {
			t.Errorf("-base %s: exit %d\n%s", base, code, out)
		}
	}
}

// -estimate-only=false is a real run: the proxy is still built away from the config's folder.
func TestCasesEstimateFlagValue(t *testing.T) {
	if parseCommand("run", []string{"-estimate-only=false"}).on("estimate-only") || !parseCommand("run", []string{"-estimate-only"}).on("estimate-only") {
		t.Error("estimateOnly reads the flag's presence, not its value")
	}
}

// A vendor.json whose guards are in the config-suite form loads for the static probe, but
// sax-check's modes that run agents refuse it, never running them unguarded.
func TestConfigGuardsRefuseAgentModes(t *testing.T) {
	cfg := shipDir(t, "1", "", nil)
	b, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, bytes.Replace(b, []byte(`"cases"`), []byte(`"guards": [{"name": "no big", "method": "POST", "urls": ["@notes"], "when": {"size": {"gte": 100}}}], "cases"`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	if code := refuseBeforeProbe(c, options{}, &errb); code != 2 || !strings.Contains(errb.String(), "-mode cases") {
		t.Errorf("agent runs: exit %d: %s", code, errb.String())
	}
	if code := refuseBeforeProbe(c, options{staticOnly: true}, &errb); code != 0 {
		t.Errorf("the static probe: exit %d", code)
	}
}

// A guard scoped to some cases is the config-suite form too: every way into a keyed run refuses
// it (sax-check, its steps, a keyed live notice), and -mode cases reads it.
func TestScopedGuardsRefuseAgentModes(t *testing.T) {
	cfg := shipDir(t, "1", "", nil)
	b, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, bytes.Replace(b, []byte(`"cases"`), []byte(`"guards": [{"name": "no writes", "method": "POST", "urls": ["api.notes.example/v1/notes"], "cases": ["use/note"]}], "cases"`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	if code := refuseBeforeProbe(c, options{}, &errb); code != 2 || !strings.Contains(errb.String(), "case scopes") {
		t.Errorf("agent runs: exit %d: %s", code, errb.String())
	}
	for _, step := range []string{"run", "fix", "pick"} {
		if err := stepGuardsLeft(c, []string{step}); err == nil {
			t.Errorf("step %s ran", step)
		}
	}
	if err := stepGuardsLeft(c, []string{"judge"}); err != nil {
		t.Errorf("judge, which runs no agent: %v", err)
	}
	if _, err := liveSuite(cfg, modeKeyed); err == nil {
		t.Error("a keyed live notice for guards the keyed run refuses")
	}
	if _, err := liveSuite(cfg, modeCases); err != nil {
		t.Errorf("-mode cases: %v", err)
	}
}

// samples import writes inside the config's folder only, and never through a symlink out of it.
func TestSamplesWriteInsideTheFolder(t *testing.T) {
	cfg := shipDir(t, "1", "", nil)
	dir := filepath.Dir(cfg)
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "out")); err != nil {
		t.Skip(err)
	}
	rec := filepath.Join(t.TempDir(), "record.json")
	os.WriteFile(rec, []byte(`{"case": "use/note", "run_id": "r1", "turns": [{"name": "start", "reply": "ok"}]}`), 0o644)
	for _, o := range []string{"out/x.json", "../x.json", filepath.Join(t.TempDir(), "x.json")} {
		if code, out := casesRun(t, cfg, "samples", "import", rec, "-o", o); code == 0 {
			t.Errorf("-o %s: exit 0\n%s", o, out)
		}
	}
	if code, out := casesRun(t, cfg, "samples", "import", rec, "-o", "samples/x.json"); code != 0 {
		t.Errorf("-o samples/x.json: exit %d\n%s", code, out)
	}
	// Never over the config itself, or a hard link to it under another name.
	before := mustRead(t, cfg)
	if code, out := casesRun(t, cfg, "samples", "import", rec, "-o", filepath.Base(cfg)); code != 2 || !strings.Contains(out, "one of the config's own files") {
		t.Errorf("-o the config: exit %d\n%s", code, out)
	}
	if err := os.Link(cfg, filepath.Join(dir, "samples", "linked.json")); err == nil {
		if code, out := casesRun(t, cfg, "samples", "import", rec, "-o", "samples/linked.json"); code != 2 {
			t.Errorf("-o a hard link to the config: exit %d\n%s", code, out)
		}
	}
	if mustRead(t, cfg) != before {
		t.Fatal("the config was written over")
	}
	// A sample already there is replaced, never written through: a hard link to it elsewhere
	// keeps what it held.
	outside := filepath.Join(t.TempDir(), "kept.json")
	if err := os.Link(filepath.Join(dir, "samples", "x.json"), outside); err == nil {
		kept := mustRead(t, outside)
		rec2 := filepath.Join(t.TempDir(), "record.json")
		os.WriteFile(rec2, []byte(`{"case": "use/note", "run_id": "r2", "turns": [{"name": "start", "reply": "another reply"}]}`), 0o644)
		code, out := casesRun(t, cfg, "samples", "import", rec2, "-o", "samples/x.json")
		if code != 0 || mustRead(t, outside) != kept || mustRead(t, filepath.Join(dir, "samples", "x.json")) == kept {
			t.Errorf("over a hard-linked sample: exit %d\n%s", code, out)
		}
	}
	// A private sample stays private when it's replaced.
	os.Chmod(filepath.Join(dir, "samples", "x.json"), 0o600)
	if code, out := casesRun(t, cfg, "samples", "import", rec, "-o", "samples/x.json"); code != 0 {
		t.Errorf("over a private sample: exit %d\n%s", code, out)
	}
	if fi, err := os.Stat(filepath.Join(dir, "samples", "x.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the private sample's mode: %v %v", fi.Mode(), err)
	}
	for _, e := range mustList(t, filepath.Join(dir, "samples")) {
		if strings.Contains(e, ".sax-sample-") {
			t.Errorf("a staged file was left: %s", e)
		}
	}
}
