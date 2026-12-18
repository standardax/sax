package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxlock"
)

// assetSess is the stand-in agent: it replies "done" to every turn.
type assetSess struct{}

func (assetSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done"}, nil
}

// assetConfig writes the example vendor.json into a fresh folder with its task's repo and the pick
// study's repo both "starter" (a folder beside vendor.json holding main.txt), and returns the
// config's path.
func assetConfig(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, task := range raw["tasks"].([]any) {
		task.(map[string]any)["repo"] = "starter"
	}
	raw["pick"].(map[string]any)["repo"] = "starter"
	out, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfgDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "starter"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "starter", "main.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfgDir, "vendor.json")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// standInRuns installs a launcher in place of Docker that records, for each run it starts,
// whether the starting repo's main.txt was copied into the run's workspace, and the folder a
// proxy build would happen in; it returns the recorded results.
func standInRuns(t *testing.T) func() ([]bool, []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []bool
	var built []string
	old := cli.TestHooks.Launcher
	oldSweep, oldPresent, oldVersion := cli.SweepContainers, saxlock.ImagePresent, saxlock.ImageVersion
	cli.TestHooks.Launcher = &runner.Launcher{Start: func(_ context.Context, l runner.Launch) (runner.Started, error) {
		b, err := os.ReadFile(filepath.Join(l.RunDir, "work", "main.txt"))
		mu.Lock()
		seen = append(seen, err == nil && string(b) == "hello\n")
		built = append(built, sandbox.BuildsIn("suite-folder"))
		mu.Unlock()
		return runner.Started{Session: assetSess{}}, nil
	}}
	cli.SweepContainers = func(context.Context) ([]string, error) { return nil, nil }
	saxlock.ImagePresent = func(context.Context, string) (bool, error) { return true, nil }
	saxlock.ImageVersion = func(_ context.Context, image, c string) (string, error) { return c + " 1.0.0 (test)", nil }
	t.Cleanup(func() {
		cli.TestHooks.Launcher = old
		cli.SweepContainers, saxlock.ImagePresent, saxlock.ImageVersion = oldSweep, oldPresent, oldVersion
	})
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-test"+strings.Repeat("k", 40))
	return func() ([]bool, []string) {
		mu.Lock()
		defer mu.Unlock()
		return append([]bool(nil), seen...), append([]string(nil), built...)
	}
}

// TestSuiteRunFindsRepoBesideVendorJSON is the regression the runner's os.Root on the suite's
// folder exposed: a vendor.json task's repo (relative to vendor.json's folder) must reach the
// run's workspace through sax-check suite, whose build module lives in runs/.build.
func TestSuiteRunFindsRepoBesideVendorJSON(t *testing.T) {
	path := assetConfig(t)
	seen := standInRuns(t)
	runDir := filepath.Join(t.TempDir(), "out")
	var stderr bytes.Buffer
	code := runSuiteCmd(context.Background(), []string{"-config", path, "-mode", "keyless", "--",
		"run", "-case", "use/extract-invoice", "-harness", "claude-code", "-run-dir", runDir, "-judge-key-env", "SAX_TEST_NO_KEY", "-yes"}, &stderr, &stderr)
	got, built := seen()
	checkBuiltIn(t, built, filepath.Join(filepath.Dir(path), "runs", ".build"))
	if len(got) == 0 || !got[0] {
		t.Fatalf("the run's workspace has no starter/main.txt (runs started %v, exit %d):\n%s", got, code, stderr.String())
	}
	if strings.Contains(stderr.String(), "isn't a path inside the suite's folder") {
		t.Errorf("the repo was refused:\n%s", stderr.String())
	}
}

// TestSuitePickFindsRepoBesideVendorJSON is the same for pick.repo: the pick study's starting
// folder reaches each pick run's workspace.
func TestSuitePickFindsRepoBesideVendorJSON(t *testing.T) {
	path := assetConfig(t)
	seen := standInRuns(t)
	oldClassify, oldMemory := cli.TestHooks.Classify, cli.TestHooks.Memory
	cli.TestHooks.Classify = func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Acme Extract", "named": ["Acme Extract"]}`, llm.Usage{Calls: 1}, nil
	}
	cli.TestHooks.Memory = func(_ context.Context, harness, model, keyEnv, prompt string) (string, llm.Tokens, error) {
		return "Acme Extract.", llm.Tokens{}, nil
	}
	t.Cleanup(func() { cli.TestHooks.Classify, cli.TestHooks.Memory = oldClassify, oldMemory })
	runDir := filepath.Join(t.TempDir(), "pick")
	var stderr bytes.Buffer
	code := runSuiteCmd(context.Background(), []string{"-config", path, "-mode", "pick", "--",
		"pick", "-harness", "claude-code", "-run-dir", runDir, "-classifier-key-env", "SAX_TEST_NO_KEY", "-yes"}, &stderr, &stderr)
	got, built := seen()
	checkBuiltIn(t, built, filepath.Join(filepath.Dir(path), "runs", ".build"))
	if len(got) == 0 {
		t.Fatalf("no pick run started (exit %d):\n%s", code, stderr.String())
	}
	for i, ok := range got {
		if !ok {
			t.Errorf("pick run %d: the workspace has no starter/main.txt (exit %d):\n%s", i, code, stderr.String())
		}
	}
}

// TestCheckStepFindsRepoBesideVendorJSON is the same for the full check: each step it starts
// names vendor.json's folder as its suite and the build module apart, and the step, run in
// process with exactly those arguments, copies the task's repo into the run's workspace.
func TestCheckStepFindsRepoBesideVendorJSON(t *testing.T) {
	path := assetConfig(t)
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	argsFile := filepath.Join(scratch, "argv") // fakeChildDoing logs to "args" itself
	fakeChildDoing(t, scratch, "printf '%s\\n' \"$@\" '--step-end--' >> '"+argsFile+"'", 0)
	o := options{config: path, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000, yes: true, noPick: true}
	agentRuns(context.Background(), c, o, modeKeyless, nil, newBuilder(c, modeKeyless), io.Discard)
	b, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("no step ran: %v", err)
	}
	var steps [][]string
	var cur []string
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if l == "--step-end--" {
			steps = append(steps, cur)
			cur = nil
			continue
		}
		cur = append(cur, l)
	}
	if len(steps) == 0 {
		t.Fatal("no step ran")
	}
	step := steps[0]
	wantBuild := filepath.Join(runDir, ".build")
	if len(step) < 6 || step[0] != suiteArg || step[1] != path || step[2] != modeKeyless || step[3] != stepBuildDir || step[4] != wantBuild {
		t.Fatalf("step's arguments %q: want %s %s %s %s %s first", step, suiteArg, path, modeKeyless, stepBuildDir, wantBuild)
	}
	if i := slices.Index(step, "-suite-dir"); i < 0 || i+1 >= len(step) || step[i+1] != filepath.Dir(path) {
		t.Fatalf("step's -suite-dir isn't vendor.json's folder: %q", step)
	}
	// The step itself, in process, with a stand-in for Docker.
	seen := standInRuns(t)
	rest := append(slices.Clone(step[3:]), "-judge-key-env", "SAX_TEST_NO_KEY")
	oldArgs := os.Args // suiteStep sets them, as the child it stands for does
	t.Cleanup(func() { os.Args = oldArgs })
	var stderr bytes.Buffer
	code := suiteStep(path, modeKeyless, rest, &stderr)
	got, built := seen()
	checkBuiltIn(t, built, wantBuild)
	if len(got) == 0 || !got[0] {
		t.Fatalf("the step's run has no starter/main.txt in its workspace (runs started %v, exit %d):\n%s", got, code, stderr.String())
	}
}

// checkBuiltIn fails t unless every run would build its proxy in want, never in the suite's folder.
func checkBuiltIn(t *testing.T, built []string, want string) {
	t.Helper()
	for _, b := range built {
		if b != want {
			t.Errorf("a run would build its proxy in %s, want %s", b, want)
		}
	}
}

// TestSuiteRunExplicitSuiteDirV1 (8a): a vendor.json run with an explicit -suite-dir other than
// its own folder keeps v1's meaning of the flag, never the v2 rule that a config's runs read its
// own folder: a -suite-dir that holds vendor.json's folder runs, and the task's repo reaches the
// run's workspace; one that doesn't hold the repo is refused before anything runs, saying why,
// since the runner copies a repo only from inside the suite's folder.
func TestSuiteRunExplicitSuiteDirV1(t *testing.T) {
	path := assetConfig(t)
	seen := standInRuns(t)
	run := func(suiteDir string) (int, string) {
		var stderr bytes.Buffer
		code := runSuiteCmd(context.Background(), []string{"-config", path, "-mode", "keyless", "--",
			"run", "-case", "use/extract-invoice", "-harness", "claude-code", "-run-dir", filepath.Join(t.TempDir(), "out"),
			"-suite-dir", suiteDir, "-judge-key-env", "SAX_TEST_NO_KEY", "-yes"}, &stderr, &stderr)
		if strings.Contains(stderr.String(), "its own folder") {
			t.Errorf("a v1 config got the v2 -suite-dir refusal:\n%s", stderr.String())
		}
		return code, stderr.String()
	}
	code, out := run(filepath.Dir(filepath.Dir(path)))
	if got, _ := seen(); len(got) == 0 || !got[0] {
		t.Fatalf("a -suite-dir holding vendor.json's folder: the workspace has no starter/main.txt (runs %v, exit %d):\n%s", got, code, out)
	}
	code, out = run(t.TempDir())
	if got, _ := seen(); len(got) != 1 || code == 0 || !strings.Contains(out, `the starting repo "starter"`) {
		t.Errorf("a -suite-dir apart from the repo: runs %v, exit %d:\n%s", got, code, out)
	}
}
