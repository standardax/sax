package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// verbFiles copies the example configs to a folder: tasks.json (a vendor.json of tasks) and
// suite.json (a config suite).
func verbFiles(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	paths := map[string]string{}
	for name, src := range map[string]string{"tasks.json": examplePath, "suite.json": filepath.Join("..", "..", "..", "examples", "config", "vendor.json")} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		paths[name] = filepath.Join(dir, name)
		if err := os.WriteFile(paths[name], b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

// stubOps records the operations entry runs, each exiting with codes[i] (0 past the end).
func stubOps(t *testing.T, codes ...int) *[]op {
	t.Helper()
	var ran []op
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		ran = append(ran, o)
		if len(ran) <= len(codes) {
			return codes[len(ran)-1]
		}
		return 0
	}
	return &ran
}

// Bare sax test on a config: find's free probe, printed, then use's quick cases, with a note that
// the pick study runs on its own; under --format json find is left to sax test find. On a
// vendor.json of tasks: the check, quick (-no-pick, one run, one agent, $5), said in a note.
func TestBareTest(t *testing.T) {
	for _, v := range []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY"} {
		t.Setenv(v, "")
	}
	t.Setenv("CODEX_API_KEY", "set-for-the-test")
	f := verbFiles(t)
	ran := stubOps(t)
	var out, errb bytes.Buffer
	t.Chdir(t.TempDir())
	entry(context.Background(), []string{"test", "-config", f["suite.json"]}, &out, &errb)
	if len(*ran) != 2 || (*ran)[0].Handler != opFind || (*ran)[1].Handler != opSuite || suiteCommand((*ran)[1]) != "run" {
		t.Fatalf("config: ran %v; stderr %s", *ran, errb.String())
	}
	if !strings.Contains(errb.String(), "sax test pick") || !strings.Contains(strings.Join((*ran)[1].Args, " "), "-harness codex") {
		t.Errorf("config: stderr %q, use %v", errb.String(), (*ran)[1])
	}
	*ran = nil
	out.Reset()
	errb.Reset()
	entry(context.Background(), []string{"--format", "json", "test", "-config", f["suite.json"]}, &out, &errb)
	var res result
	if len(*ran) != 1 || json.Unmarshal(out.Bytes(), &res) != nil || !strings.Contains(strings.Join(res.Warnings, " "), "sax test find") {
		t.Errorf("config, json: ran %v; %s", *ran, out.String())
	}
	*ran = nil
	errb.Reset()
	entry(context.Background(), []string{"test", "-config", f["tasks.json"]}, &out, &errb)
	if len(*ran) != 1 || (*ran)[0].Handler != opCheck || !strings.Contains(strings.Join((*ran)[0].Args, " "), "-no-pick -n 1 -harness codex -max-usd 5") ||
		!strings.Contains(errb.String(), "quick test:") || !strings.Contains(errb.String(), "--full") {
		t.Errorf("tasks: ran %v; stderr %q", *ran, errb.String())
	}
	*ran = nil
	errb.Reset()
	entry(context.Background(), []string{"test", "--full", "-config", f["tasks.json"]}, &out, &errb)
	if len(*ran) != 1 || strings.Join((*ran)[0].Args, " ") != "-config "+f["tasks.json"] || errb.Len() != 0 {
		t.Errorf("--full: ran %v; stderr %q", *ran, errb.String())
	}
}

// A two-step line's exit is the worst of the steps': 1 over 2 over 3, then the second's.
func TestWorstExit(t *testing.T) {
	for _, c := range [][3]int{{0, 0, 0}, {1, 0, 1}, {0, 2, 2}, {3, 2, 2}, {2, 1, 1}, {3, 0, 3}, {0, 4, 4}, {0, 5, 5}, {3, 4, 3}} {
		if got := worstExit(c[0], c[1]); got != c[2] {
			t.Errorf("worstExit(%d, %d) = %d, want %d", c[0], c[1], got, c[2])
		}
	}
}

// test's argument: a stage, else a domain or URL; a config file is refused, pointing at --config.
func TestStageOf(t *testing.T) {
	for arg, want := range map[string]string{"find": "stage", "pick": "stage", "use": "stage", "example.com": "domain", "https://x.example/": "domain",
		"localhost": "domain", "localhost:3000": "domain", "127.0.0.1:8080": "domain", "sax.yaml": "error", "vendor.json": "error", "nothing": "error"} {
		stage, domain, err := stageOf(arg)
		got := map[bool]string{true: "stage", false: "domain"}[stage != ""]
		if err != nil {
			got = "error"
		} else if stage == "" && domain == "" {
			got = "none"
		}
		if got != want {
			t.Errorf("%s: %s, want %s (%v)", arg, got, want, err)
		}
	}
}

// --regrade tells a pick study's folder (pick.json) from a check's (probe.json), and refuses a
// folder holding both, neither, a link in either's place, or a quick run's.
func TestFolderKind(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, files ...string) string {
		d := filepath.Join(dir, name)
		os.MkdirAll(d, 0o700)
		for _, f := range files {
			os.WriteFile(filepath.Join(d, f), []byte("{}"), 0o600)
		}
		return d
	}
	link := mk("link")
	os.Symlink(filepath.Join(mk("target", "pick.json"), "pick.json"), filepath.Join(link, "pick.json"))
	for d, want := range map[string]string{mk("p", "pick.json"): "pick", mk("c", "probe.json"): "check", mk("both", "pick.json", "probe.json"): "", mk("none"): "", link: ""} {
		if got := folderKind(d); got != want {
			t.Errorf("%s: %q, want %q", filepath.Base(d), got, want)
		}
	}
	if err := refuseQuickFolder(mk("q", quickFile, "probe.json")); err == nil {
		t.Error("a quick folder regraded")
	}
}

// Every command's help is reachable, says sax and never a pillar, and test's lists the exit codes.
func TestVerbHelp(t *testing.T) {
	for _, v := range []string{"test", "fix", "report", "validate", "doctor", "auth", "config"} {
		u := verbUsage[v]
		if !strings.HasPrefix(u, "sax "+v) && !strings.HasPrefix(u, "usage: sax "+v) || strings.Contains(u, "sax-check") {
			t.Errorf("%s's help: %q", v, u)
		}
		for _, w := range []string{"discover", "preference", "experience", "pillar"} {
			if strings.Contains(u, w) || strings.Contains(commandTree, w) {
				t.Errorf("%s's help names %s", v, w)
			}
		}
	}
	if !strings.Contains(verbUsage["test"], "Exit codes:") {
		t.Error("test's help has no exit codes")
	}
	if n := strings.Count(commandTree, "\n") + 1; n > 26 {
		t.Errorf("sax help is %d lines", n)
	}
}

// A new form's JSON names it as typed, never its internal form.
func TestJSONCommandAsTyped(t *testing.T) {
	f := verbFiles(t)
	stubOps(t)
	var out, errb bytes.Buffer
	entry(context.Background(), []string{"test", "use", "--list", "-config", f["suite.json"], "--format", "json"}, &out, &errb)
	var res result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || !strings.HasPrefix(res.Command, "sax test use --list -config suite.json") {
		t.Errorf("%v %q", err, res.Command)
	}
}
