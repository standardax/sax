//go:build unix

package saxcmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/standardax/sax/internal/cli"
)

// TestChildHelper is the child of TestInterruptedChildTearsDown: it stands in for a child sax
// whose teardown takes a moment after SIGTERM.
func TestChildHelper(t *testing.T) {
	dir := os.Getenv("SAX_CHECK_CHILD_DIR")
	if dir == "" {
		t.Skip("run by TestInterruptedChildTearsDown")
	}
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, os.Interrupt)
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	<-sig
	time.Sleep(300 * time.Millisecond) // the teardown
	if err := os.WriteFile(filepath.Join(dir, "torn-down"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Canceling sax-check's context (Ctrl-C) asks a child sax to stop with SIGTERM and waits for its
// teardown, rather than killing it, and the child is out of the terminal's process group.
func TestInterruptedChildTearsDown(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := childCommand(ctx, os.Args[0], "-test.run=^TestChildHelper$")
	cmd.Env = append(os.Environ(), "SAX_CHECK_CHILD_DIR="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if pg, err := syscall.Getpgid(cmd.Process.Pid); err != nil || pg == syscall.Getpgrp() {
		t.Errorf("the child shares sax-check's process group (%d, %v)", pg, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the child never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	_ = cmd.Wait()
	if _, err := os.Stat(filepath.Join(dir, "torn-down")); err != nil {
		t.Error("the child was killed before its teardown finished")
	}
}

// fakeChild makes each step run a shell script that logs its arguments to dir/args and exits
// with code.
func fakeChild(t *testing.T, dir string, code int) {
	t.Helper()
	fakeChildDoing(t, dir, "", code)
}

// fakeChildDoing is fakeChild whose script also runs the shell lines do before it exits.
func fakeChildDoing(t *testing.T, dir, do string, code int) {
	t.Helper()
	script := filepath.Join(dir, "child.sh")
	body := "#!/bin/sh\necho \"$@\" >> " + filepath.Join(dir, "args") + "\n" + do + "\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	old := childExe
	childExe = func() (string, error) { return script, nil }
	t.Cleanup(func() { childExe = old })
	oldGate := gateDocker
	gateDocker = func(context.Context, string, string) (string, error) { return "", nil }
	t.Cleanup(func() { gateDocker = oldGate })
	t.Setenv("ANTHROPIC_API_KEY", "x")
	t.Setenv("CODEX_API_KEY", "y")
}

func stepArgs(t *testing.T, dir string) []string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, "args"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// A step that fails is a warning and makes sax-check exit 1 once the report is written; -yes
// reaches each step.
func TestFailedStepIsReported(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: runs sax-check's child processes end to end; the full job runs it")
	}
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChild(t, scratch, 1)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000, yes: true}
	b := newBuilder(c, modeKeyless)
	if code := agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !b.failed || len(b.rep.Warnings) == 0 || !strings.Contains(b.rep.Warnings[0], "failed") {
		t.Errorf("failed %v, warnings %v", b.failed, b.rep.Warnings)
	}
	for _, a := range stepArgs(t, scratch) {
		if !strings.HasSuffix(a, " -yes") {
			t.Errorf("a step without -yes: %s", a)
		}
	}
}

// When what the runs spent can't be read, no later step starts: -max-usd's remainder is unknown.
func TestUnreadableSpendStops(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	// The first step leaves a record.json that doesn't read.
	bad := filepath.Join(runDir, modeKeyless, "broken")
	fakeChildDoing(t, scratch, "mkdir -p '"+bad+"' && printf '{not json' > '"+bad+"/record.json'", 0)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 1 {
		t.Errorf("%d steps ran, want 1: %v", len(got), got)
	}
	if !b.failed {
		t.Error("not marked failed")
	}
}

// An interrupted sax-check starts no step and exits 1.
func TestInterruptedStartsNoStep(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChild(t, scratch, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000}
	b := newBuilder(c, modeKeyless)
	agentRuns(ctx, c, o, modeKeyless, nil, b, io.Discard)
	if _, err := os.Stat(filepath.Join(scratch, "args")); err == nil {
		t.Error("a step ran after the interrupt")
	}
	if !b.failed {
		t.Error("not marked failed")
	}
}

// -max-usd 0 runs nothing paid, even with -yes: exit 3 once the report is written. A negative
// -max-usd is a bad flag.
func TestMaxUSDZeroRunsNothing(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChild(t, scratch, 0)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 0, yes: true}
	b := newBuilder(c, modeKeyless)
	if code := agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(scratch, "args")); err == nil {
		t.Error("a step ran under -max-usd 0")
	}
	if !b.refused {
		t.Error("not marked refused (exit 3)")
	}
	for _, v := range []string{"-1", "NaN", "+Inf"} {
		if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", t.TempDir(), "-max-usd", v}, io.Discard, io.Discard); code != 2 {
			t.Errorf("-max-usd %s: exit %d", v, code)
		}
	}
}

// writeRun is a shell line that saves a run's record.json under runDir/keyless/name.
func writeRun(runDir, name, record string) string {
	d := filepath.Join(runDir, modeKeyless, name)
	return "mkdir -p '" + d + "' && printf '%s' '" + record + "' > '" + d + "/record.json'"
}

// startRun is a child's shell command leaving the run folder name started and not finished: its
// proxy's CA, no record.json.
func startRun(runDir, name string) string {
	d := filepath.Join(runDir, modeKeyless, name)
	return "mkdir -p '" + d + "/proxy/out' && printf ca > '" + d + "/proxy/out/ca.pem'"
}

// A run started and left unfinished by an earlier invocation isn't this one's: a step's exit 2
// with nothing new started is still a refusal, and the steps after it run.
func TestEarlierStartedRunIsntACrash(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	if out, err := exec.Command("sh", "-c", startRun(runDir, "old")).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	fakeChildDoing(t, scratch, "", 2)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 3 || b.failed || !b.badConfig {
		t.Errorf("%d steps ran (failed %v, bad config %v)", len(got), b.failed, b.badConfig)
	}
}

// An unpriced run's spend is unknown, not $0: no later step starts.
func TestUnpricedSpendStops(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []string{
		`{"schema_version":4,"case":"use/x","agent_usd":0,"agent_unpriced":"gpt-x"}`,
		`{"schema_version":4,"case":"use/x","agent_usd":0.5,"judge_unpriced":"judge-x"}`,
	} {
		scratch, runDir := t.TempDir(), t.TempDir()
		fakeChildDoing(t, scratch, writeRun(runDir, "r1", record), 0)
		o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000}
		b := newBuilder(c, modeKeyless)
		agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
		if got := stepArgs(t, scratch); len(got) != 1 || !b.failed {
			t.Errorf("%s: %d steps ran, want 1 (failed %v): %v", record, len(got), b.failed, got)
		}
	}
}

// A step that ends abnormally (killed, crashed: not 0, 1, 2 or 3) may have left runs in flight
// unsaved, and one whose runs failed (exit 1) may not have saved every run: no later step starts
// after either. One refused before it ran (exit 2: a bad flag, key or configuration, nothing
// spent) goes on to the other harness and the pick study, and is said as a configuration's
// refusal (exit 2), not a cost stop (exit 3); so does one stopped for cost (exit 3), its spend
// known.
func TestAbnormalStepStops(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		do                         string
		code                       int
		steps                      int
		failed, badConfig, refused bool
	}{
		{"", 2, 3, false, true, false},
		{"", 3, 3, false, false, true},
		{"kill -9 $$", 0, 1, true, false, false},
		{"", 1, 1, true, false, false},
		{writeRun("RUNDIR", "r1", `{"schema_version":4,"case":"use/x","agent_usd":0.1}`), 2, 1, true, false, false},
		// A crash (exit 2) before the first run's record.json: its proxy's CA says it started.
		{startRun("RUNDIR", "r1"), 2, 1, true, false, false},
		// A run killed while seeding (the run folder file alone) started no agent: a refusal.
		{"mkdir -p 'RUNDIR/" + modeKeyless + "/r1/work' && : > 'RUNDIR/" + modeKeyless + "/r1/.sax-run'", 2, 3, false, true, false},
	} {
		scratch, runDir := t.TempDir(), t.TempDir()
		// An exit 2 after a run folder appeared is a crash, not a refusal.
		fakeChildDoing(t, scratch, strings.ReplaceAll(tc.do, "RUNDIR", runDir), tc.code)
		o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000}
		b := newBuilder(c, modeKeyless)
		agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
		if got := stepArgs(t, scratch); len(got) != tc.steps || b.failed != tc.failed || b.badConfig != tc.badConfig || b.refused != tc.refused {
			t.Errorf("%+v: %d steps ran (failed %v, bad config %v, refused %v)", tc, len(got), b.failed, b.badConfig, b.refused)
		}
	}
}

// sax-check's own exit after its steps: a step's exit 2 is sax-check's exit 2 (a configuration
// to fix), never 3, which says -max-usd stopped it; a failure (1) wins over both, and 2 over 3.
func TestStepExitCodes(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ child, want int }{{2, 2}, {3, 3}, {1, 1}, {0, 0}, {cli.ExitUndecided, 1}} {
		scratch, runDir := t.TempDir(), t.TempDir()
		fakeChild(t, scratch, tc.child)
		o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000, yes: true}
		b := newBuilder(c, modeKeyless)
		agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
		if got := b.exitCode(); got != tc.want {
			t.Errorf("a step's exit %d: sax-check's %d, want %d", tc.child, got, tc.want)
		}
	}
	for _, tc := range []struct {
		b    builder
		want int
	}{{builder{failed: true, badConfig: true, refused: true}, 1}, {builder{badConfig: true, refused: true}, 2}, {builder{refused: true}, 3}} {
		if got := tc.b.exitCode(); got != tc.want {
			t.Errorf("%+v: exit %d, want %d", tc, got, tc.want)
		}
	}
}

// A step skipped because -max-usd is spent is a warning and exit 3, not a silent skip.
func TestMaxUSDReachedWarns(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChildDoing(t, scratch, writeRun(runDir, "r1", `{"schema_version":4,"case":"use/x","agent_usd":999.999}`), 0)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 1 {
		t.Errorf("%d steps ran, want 1", len(got))
	}
	if !b.refused || !strings.Contains(strings.Join(b.rep.Warnings, " "), "-max-usd reached") {
		t.Errorf("refused %v, warnings %v", b.refused, b.rep.Warnings)
	}
	// report.json says which step didn't run, and why, as its "not run" line did.
	if len(b.rep.StepsNotRun) == 0 || !strings.HasPrefix(b.rep.StepsNotRun[0].Step, "keyless ") {
		t.Errorf("steps_not_run %+v", b.rep.StepsNotRun)
	}
	for _, s := range b.rep.StepsNotRun {
		if !strings.HasPrefix(s.Reason, "-max-usd reached ($") {
			t.Errorf("steps_not_run %+v", s)
		}
	}
}

// Runs already in a reused -run-dir don't count against this invocation's -max-usd.
func TestReusedRunDirSpendNotCounted(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	old := filepath.Join(runDir, modeKeyless, "earlier")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "record.json"), []byte(`{"schema_version":4,"case":"use/x","agent_usd":900}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeChild(t, scratch, 0)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	got := stepArgs(t, scratch)
	if len(got) != 3 {
		t.Fatalf("%d steps ran, want 3", len(got))
	}
	for _, a := range got {
		if !strings.Contains(a, "-max-usd 1000.00") {
			t.Errorf("a step's cap counts the earlier runs: %s", a)
		}
	}
}

// Once sax-check's own estimate fits -max-usd, each step is passed -yes, -yes given or not: a
// step's estimate prices its task runs at their cap (limits.usd), above sax-check's typical
// figure, and would refuse a step that fits; the step is still capped at what's left.
func TestStepsPassedYes(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	fakeChild(t, scratch, 0)
	// The example's 1 task at $1.00 a run, 3 runs a harness: $3.00 a step at the cap.
	o := options{config: examplePath, runDir: t.TempDir(), harness: "claude-code,codex", n: 3, maxUSD: 5}
	b := newBuilder(c, modeKeyless)
	var errb strings.Builder
	if code := agentRuns(context.Background(), c, o, modeKeyless, nil, b, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	got := stepArgs(t, scratch)
	if len(got) == 0 {
		t.Fatalf("no step ran: %s", errb.String())
	}
	for _, a := range got {
		if !strings.Contains(a, "-yes") || !strings.Contains(a, "-max-usd 5.00") {
			t.Errorf("a step without -yes or its cap: %s", a)
		}
	}
}

// Ctrl-C during the gate (a canceled docker call fails it) is an interruption: exit 1 with a
// warning, not exit 0 with the gate blamed.
func TestInterruptedGate(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChild(t, scratch, 0)
	ctx, cancel := context.WithCancel(context.Background())
	gateDocker = func(context.Context, string, string) (string, error) { cancel(); return "", context.Canceled }
	o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000}
	b := newBuilder(c, modeKeyless)
	agentRuns(ctx, c, o, modeKeyless, nil, b, io.Discard)
	if !b.failed || !strings.Contains(strings.Join(b.rep.Warnings, " "), "interrupted") {
		t.Errorf("failed %v, warnings %v", b.failed, b.rep.Warnings)
	}
	// And during the static probe of a -static-only check.
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if code := run(ctx2, []string{"-config", examplePath, "-run-dir", t.TempDir(), "-static-only"}, io.Discard, io.Discard); code != 1 {
		t.Errorf("-static-only interrupted: exit %d", code)
	}
}

// -model reaches each run step for its own harness and the pick step as harness=model, and
// -classifier-provider and -classifier-model the pick step only, under their own names.
func TestModelFlagsReachTheSteps(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChild(t, scratch, 0)
	t.Setenv("OPENAI_API_KEY", "z")
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true,
		models: map[string]string{"claude-code": "claude-opus-5-5"}, classifierProvider: "openai", classifierModel: "gpt-6.2-sol"}
	agentRuns(context.Background(), c, o, modeKeyless, nil, newBuilder(c, modeKeyless), io.Discard)
	got := stepArgs(t, scratch)
	if len(got) != 3 {
		t.Fatalf("%d steps: %v", len(got), got)
	}
	if strings.Contains(got[0], "-harness codex") { // cheapest first: Codex's runs before Opus's
		got[0], got[1] = got[1], got[0]
	}
	if !strings.Contains(got[0], "-harness claude-code") || !strings.Contains(got[0], "-model claude-opus-5-5") || strings.Contains(got[0], "-classifier-model") || strings.Contains(got[0], "-classifier-provider") || strings.Contains(got[0], "-judge-") {
		t.Errorf("claude-code's run step: %s", got[0])
	}
	if strings.Contains(got[1], "-model") {
		t.Errorf("codex's run step has a -model: %s", got[1])
	}
	if !strings.Contains(got[2], " pick ") || !strings.Contains(got[2], "-model claude-code=claude-opus-5-5") || !strings.Contains(got[2], "-classifier-provider openai") || !strings.Contains(got[2], "-classifier-model gpt-6.2-sol") || strings.Contains(got[2], "-judge-") {
		t.Errorf("the pick step: %s", got[2])
	}
}

// A failed env-precheck (here the proxy doesn't build) runs no step and is exit 1.
func TestFailedGateExits1(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChild(t, scratch, 0)
	old := gateProxy
	gateProxy = func(context.Context, string) error {
		return errors.New("exit status 1: No version is set for shim: go")
	}
	t.Cleanup(func() { gateProxy = old })
	o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if _, err := os.Stat(filepath.Join(scratch, "args")); err == nil {
		t.Error("a step ran after the gate failed")
	}
	if !b.failed {
		t.Error("not marked failed (exit 1)")
	}
	found := false
	for _, g := range b.rep.Gate {
		found = found || g.Name == "proxy build" && g.Status == "fail" && strings.Contains(g.Detail, "No version is set")
	}
	if !found {
		t.Errorf("gate %+v", b.rep.Gate)
	}
}

// A step whose every run ended incomplete is exit 1, with a warning saying why; per harness in
// the pick step. One complete run among them is a result.
func TestEveryRunIncompleteFails(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	const why = "building sax-proxy for linux/arm64: exit status 1: No version is set for shim: go"
	incomplete := `{"schema_version":4,"case":"use/x","harness":{"name":"claude-code"},"incomplete":"` + why + `"}`
	complete := `{"schema_version":4,"case":"use/x","harness":{"name":"claude-code"},"agent_usd":0.1}`
	pickRun := func(runDir, name, body string) string {
		d := filepath.Join(runDir, modePick, "s", "p", "claude-code", "plain", name)
		return `case "$*" in *" pick "*) mkdir -p '` + d + `' && printf '%s' '` + body + `' > '` + d + `/classification.json';; esac`
	}
	pickIncomplete := `{"schema_version":4,"study":"s","prompt":"p","harness":"claude-code","mode":"plain","incomplete":"` + why + `"}`
	for _, tc := range []struct {
		name, do, want string
	}{
		{"task runs", writeRun("RUN", "r1", incomplete) + "\n" + writeRun("RUN", "r2", incomplete), "every keyless claude-code run (2 of 2) ended incomplete"},
		{"one complete", writeRun("RUN", "r1", incomplete) + "\n" + writeRun("RUN", "r2", complete), ""},
		{"pick runs", pickRun("RUN", "0", pickIncomplete), "every pick claude-code run (1 of 1) ended incomplete"},
		{"pick runs unclassified", pickRun("RUN", "0", `{"schema_version":4,"study":"s","prompt":"p","harness":"claude-code","mode":"plain","answer":"x","disagreements":["not classified: `+why+`"]}`),
			"every pick claude-code run (1 of 1) ended incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch, runDir := t.TempDir(), t.TempDir()
			fakeChildDoing(t, scratch, strings.ReplaceAll(tc.do, "RUN", runDir), 0)
			o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000, yes: true}
			b := newBuilder(c, modeKeyless)
			agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
			w := strings.Join(b.rep.Warnings, "\n")
			if tc.want == "" {
				if b.failed || strings.Contains(w, "incomplete") {
					t.Errorf("failed %v, warnings %q", b.failed, w)
				}
				return
			}
			if !b.failed || !strings.Contains(w, tc.want) || !strings.Contains(w, "No version is set") {
				t.Errorf("failed %v, warnings %q", b.failed, w)
			}
		})
	}
}

// A step a spend cap stopped short (the child exits 3, its run stopped by the suite's budget, which
// is -max-usd's remainder) is a refusal for cost, exit 3, even when its only run ended incomplete
// for it; a run incomplete for another reason is still a failure.
func TestCapStoppedStepExits3(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		record          string
		code            int
		refused, failed bool
	}{
		{`{"schema_version":4,"case":"use/x","harness":{"name":"claude-code"},"agent_usd":0.2,"stopped":"suite budget","incomplete":"suite budget: the run spent $0.20, past the $0.15 left"}`, 3, true, false},
		{`{"schema_version":4,"case":"use/x","harness":{"name":"claude-code"},"agent_usd":0.2,"stopped":"suite budget","incomplete":"suite budget: unknown","agent_unpriced":"m"}`, 1, false, true},
		{`{"schema_version":4,"case":"use/x","harness":{"name":"claude-code"},"agent_usd":0.01,"incomplete":"the proxy did not start"}`, 0, false, true},
	} {
		scratch, runDir := t.TempDir(), t.TempDir()
		fakeChildDoing(t, scratch, writeRun(runDir, "r1", tc.record), tc.code)
		o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000, yes: true}
		b := newBuilder(c, modeKeyless)
		var errb bytes.Buffer
		agentRuns(context.Background(), c, o, modeKeyless, nil, b, &errb)
		if b.refused != tc.refused || b.failed != tc.failed {
			t.Errorf("%s exit %d: refused %v failed %v, want %v %v\n%s", tc.record, tc.code, b.refused, b.failed, tc.refused, tc.failed, errb.String())
		}
	}
}

// A step whose only unmade runs were undecided (exit cli.ExitUndecided: each saved, its spend
// known, its verdict incomplete) is reported, makes sax-check exit 1, and doesn't stop the other
// harness's step or the pick study. Each step is told to exit so (cli.UndecidedExitEnv).
func TestUndecidedStepContinues(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	env := filepath.Join(scratch, "env")
	fakeChildDoing(t, scratch, "echo \"$"+cli.UndecidedExitEnv+"\" >> '"+env+"'", cli.ExitUndecided)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 3 {
		t.Errorf("%d steps ran, want both harnesses and the pick study: %v", len(got), got)
	}
	if !b.failed || b.exitCode() != 1 {
		t.Errorf("failed %v, exit %d: undecided runs must still fail sax-check", b.failed, b.exitCode())
	}
	if len(b.rep.Warnings) == 0 || !strings.Contains(b.rep.Warnings[0], "some runs ended incomplete, each saved with its spend known") {
		t.Errorf("warnings %v", b.rep.Warnings)
	}
	e, _ := os.ReadFile(env)
	for _, v := range strings.Split(strings.TrimSpace(string(e)), "\n") {
		if v != strconv.Itoa(cli.ExitUndecided) {
			t.Errorf("a step's %s is %q, want %d", cli.UndecidedExitEnv, v, cli.ExitUndecided)
		}
	}
}

// An undecided step whose spend can't be read still stops the steps after it, said once.
func TestUndecidedStepWithUnreadableSpendStops(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	bad := filepath.Join(runDir, modeKeyless, "broken")
	fakeChildDoing(t, scratch, "mkdir -p '"+bad+"' && printf '{not json' > '"+bad+"/record.json'", cli.ExitUndecided)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 1 || !b.failed {
		t.Errorf("%d steps ran (failed %v), want 1", len(got), b.failed)
	}
	for _, w := range b.rep.Warnings {
		if strings.Contains(w, "still run") {
			t.Errorf("contradictory warning: %s", w)
		}
	}
}

// faultRuns is a child's shell lines leaving n new run folders per step (named by the step's
// process ID) whose records ended incomplete for a registry alone (rec.IncompleteRegistry), and
// complete runs more.
func faultRuns(runDir string, n, complete int) string {
	const fault = `{"schema_version":4,"case":"use/x","harness":{"name":"claude-code"},"incomplete":"environment: the npm registry (https://registry.npmjs.org/-/ping) didn't answer through the proxy before the first turn: status 503; the agent wasn't started","incomplete_kind":"registry"}`
	const done = `{"schema_version":4,"case":"use/x","harness":{"name":"claude-code"},"agent_usd":0.1,"preflight":[{"registry":"npm","url":"https://registry.npmjs.org/-/ping","ok":true,"status":200}]}`
	var lines []string
	for i := range n + complete {
		body := fault
		if i >= n {
			body = done
		}
		d := filepath.Join(runDir, modeKeyless, "r") + "$$-" + strconv.Itoa(i)
		lines = append(lines, `mkdir -p "`+d+`" && printf '%s' '`+strings.ReplaceAll(body, "'", `'\''`)+`' > "`+d+`/record.json"`)
	}
	return strings.Join(lines, "\n")
}

// A step whose unmade runs were registry faults (a package registry that didn't answer one run's
// pre-flight: the agent never started, its spend known) is reported and makes sax-check exit 1,
// but the next harness's step and the pick study still run.
func TestRegistryFaultStepContinues(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		faults, done int
	}{
		{"two faults among complete runs", 2, 3},
		{"every run, the two steps' together below the threshold", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch, runDir := t.TempDir(), t.TempDir()
			fakeChildDoing(t, scratch, faultRuns(runDir, tc.faults, tc.done), cli.ExitUndecided)
			o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true}
			b := newBuilder(c, modeKeyless)
			agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
			if got := stepArgs(t, scratch); len(got) != 3 {
				t.Errorf("%d steps ran, want both harnesses and the pick study: %v", len(got), got)
			}
			if !b.failed || b.exitCode() != 1 {
				t.Errorf("failed %v, exit %d: registry faults must still fail sax-check", b.failed, b.exitCode())
			}
			w := strings.Join(b.rep.Warnings, "\n")
			if strings.Contains(w, "no later step ran") || !strings.Contains(w, "keyless claude-code") {
				t.Errorf("warnings %q", w)
			}
		})
	}
}

// A step none of whose runs got past the registry pre-flight, at least registryDownMin of them,
// stops the steps after it: the registries look unreachable for every run, and each run after
// would only take its time to find so.
func TestRegistryDownStops(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChildDoing(t, scratch, faultRuns(runDir, registryDownMin, 0), cli.ExitUndecided)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 1 {
		t.Errorf("%d steps ran, want 1: %v", len(got), got)
	}
	w := strings.Join(b.rep.Warnings, "\n")
	if !b.failed || b.exitCode() != 1 || len(b.rep.Warnings) != 1 || !strings.Contains(w, "failed the package registry pre-flight") || !strings.Contains(w, "no later step ran") {
		t.Errorf("failed %v, exit %d, warnings %q", b.failed, b.exitCode(), w)
	}
}

// The count runs across steps: steps of fewer runs than registryDownMin stop once that many in a
// row failed the pre-flight; a step with a run past it starts the count again.
func TestRegistryDownAcrossSteps(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	// Each step leaves 2 registry faults: the second step brings the count to 4, so the pick study
	// doesn't run.
	fakeChildDoing(t, scratch, faultRuns(runDir, 2, 0), cli.ExitUndecided)
	o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true}
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 2 {
		t.Errorf("%d steps ran, want 2: %v", len(got), got)
	}
	if w := strings.Join(b.rep.Warnings, "\n"); !strings.Contains(w, "the last 4 runs, through keyless codex") {
		t.Errorf("warnings %q", w)
	}

	// A run past the pre-flight in each step: the count starts again, and every step runs.
	scratch, runDir = t.TempDir(), t.TempDir()
	fakeChildDoing(t, scratch, faultRuns(runDir, 2, 1), cli.ExitUndecided)
	b = newBuilder(c, modeKeyless)
	o.runDir = runDir
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 3 {
		t.Errorf("%d steps ran, want both harnesses and the pick study: %v", len(got), got)
	}

	// A run that checked no registry doesn't start the count again.
	scratch, runDir = t.TempDir(), t.TempDir()
	noPreflight := filepath.Join(runDir, modeKeyless, "n") + "$$"
	fakeChildDoing(t, scratch, faultRuns(runDir, 2, 0)+"\n"+`mkdir -p "`+noPreflight+`" && printf '%s' '{"schema_version":4,"case":"use/y","harness":{"name":"claude-code"},"agent_usd":0.1}' > "`+noPreflight+`/record.json"`, cli.ExitUndecided)
	b = newBuilder(c, modeKeyless)
	o.runDir = runDir
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
	if got := stepArgs(t, scratch); len(got) != 2 {
		t.Errorf("with runs that checked no registry: %d steps ran, want 2: %v", len(got), got)
	}
}

// Registry faults don't soften any other stop: a step that exits 1 (a run that couldn't be made or
// saved, a guard's or a sandbox's failure, an unknown spend) or ends abnormally still ends the
// steps after it, whatever registry faults it also left.
func TestRegistryFaultWithOtherFailureStops(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{1, 137} {
		scratch, runDir := t.TempDir(), t.TempDir()
		fakeChildDoing(t, scratch, faultRuns(runDir, 1, 1), code)
		o := options{config: examplePath, runDir: runDir, harness: "claude-code,codex", n: 1, maxUSD: 1000, yes: true}
		b := newBuilder(c, modeKeyless)
		agentRuns(context.Background(), c, o, modeKeyless, nil, b, io.Discard)
		if got := stepArgs(t, scratch); len(got) != 1 || !b.failed || b.exitCode() != 1 {
			t.Errorf("exit %d: %d steps ran, failed %v, sax-check exit %d", code, len(got), b.failed, b.exitCode())
		}
	}
}
