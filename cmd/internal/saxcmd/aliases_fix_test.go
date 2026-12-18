package saxcmd

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
)

// TestKeylessAlwaysInjected: test use --keyless always gives run -keyless first, and refuses any
// -keyless that doesn't read as true, wherever it stands (even as another flag's value).
func TestKeylessAlwaysInjected(t *testing.T) {
	for line, want := range map[string]string{
		"test use --keyless -config suite.json -run-dir -keyless": "suite -config suite.json -mode cases -- run -keyless -run-dir -keyless",
		"test use -keyless=1 -config suite.json":                  "suite -config suite.json -mode cases -- run -keyless -run-dir sax-use-" + stubDir,
	} {
		o, err := commandOp(strings.Fields(line), aliasLowering)
		if err != nil || o.String() != want {
			t.Errorf("%s: %q %v", line, o.String(), err)
		}
	}
	for _, line := range []string{
		"test use --keyless -config suite.json -keyless=false",
		"test use --keyless -config suite.json -run-dir -keyless=0",
		"test use --keyless -config suite.json --keyless=F",
		"test use --keyless -config tasks.json -keyless=no",
	} {
		if _, err := commandOp(strings.Fields(line), aliasLowering); err == nil {
			t.Errorf("%s: not refused", line)
		}
	}
}

// TestOwnFlagsRefused: report --rebuild and --regrade set -report and -reclassify themselves; a
// user's, in any spelling, is refused.
func TestOwnFlagsRefused(t *testing.T) {
	for _, line := range []string{
		"report out --rebuild -config tasks.json -report=false",
		"report out --rebuild -config tasks.json --report",
		"report pickdir --regrade -config tasks.json -reclassify=false",
		"report pickdir --regrade -config tasks.json --reclassify=0",
	} {
		if _, err := commandOp(strings.Fields(line), aliasLowering); err == nil || !strings.Contains(err.Error(), "itself") {
			t.Errorf("%s: %v", line, err)
		}
	}
}

// TestPreferenceOwnPicks: preference run on a config suite whose pick studies are its own (picks,
// no pick) runs them in the cases' mode; its old form says so.
func TestPreferenceOwnPicks(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "own.json")
	os.WriteFile(own, []byte(`{"product":"Acme","cases":[],"picks":[{"id":"p"}]}`), 0o600)
	both := filepath.Join(dir, "both.json")
	os.WriteFile(both, []byte(`{"product":"Acme","cases":[],"picks":[{"id":"p"}],"pick":{"prompts":[]}}`), 0o600)
	if !picksOfFile(own) || picksOfFile(both) || picksOfFile(filepath.Join(dir, "none.json")) {
		t.Error("picksOfFile")
	}
	// An empty list, however it's spaced, is no pick study; a null pick is none.
	for body, want := range map[string]bool{
		`{"product":"Acme","cases":[],"picks":[ ]}`:                      false,
		`{"product":"Acme","cases":[],"picks":null}`:                     false,
		`{"product":"Acme","cases":[],"picks":[{"id":"p"}],"pick":null}`: true,
	} {
		os.WriteFile(filepath.Join(dir, "v.json"), []byte(body), 0o600)
		if picksOfFile(filepath.Join(dir, "v.json")) != want {
			t.Errorf("%s: %v", body, !want)
		}
	}
	l := aliasLowering
	l.hasPicks = picksOfFile
	o, err := l.lowerPillar([]string{"preference", "run", "-config", own})
	if err != nil || !slices.Contains(o.Args, modeCases) {
		t.Errorf("own picks: %s %v", o, err)
	}
	o, err = l.lowerPillar([]string{"preference", "run", "-config", both})
	if err != nil || !slices.Contains(o.Args, modePick) {
		t.Errorf("pick: %s %v", o, err)
	}
	if now, ok := modernize([]string{"suite", "-mode", "cases", "-config", own, "--", "pick"}, func(string) (string, error) { return kindSuite, nil }); !ok || strings.Join(fromPillar(now)[:2], " ") != "test pick" {
		t.Errorf("old form: %v %v", now, ok)
	}
}

// TestHelpWithoutConfig: a command's -h needs no config, and <command> -h is its help.
func TestHelpWithoutConfig(t *testing.T) {
	for _, line := range []string{"test -h", "fix --help", "report -help", "validate -h", "auth -h", "-h", "--help"} {
		o, err := commandOp(strings.Fields(line), aliasLowering)
		if err != nil || o.Handler != "help" {
			t.Errorf("%s: %s %v", line, o, err)
		}
	}
	for _, line := range []string{"test use -h", "test find -h", "report out --rebuild -h", "test pick --help", "fix signup -h", "config pin -h"} {
		if _, err := commandOp(strings.Fields(line), aliasLowering); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(t.TempDir())
	for _, line := range []string{"test use -h", "test -h", "test find -h", "fix -h", "help", "help test"} {
		var out, errb bytes.Buffer
		if code := entry(context.Background(), strings.Fields(line), &out, &errb); code != 0 {
			t.Errorf("%s: exit %d %s", line, code, errb.String())
		}
	}
}

// TestNotesForTrueSpellings: -static-only=true and -report=true, and a suite form without "--",
// get their notes too.
func TestNotesForTrueSpellings(t *testing.T) {
	for line, want := range map[string]string{
		"-config tasks.json -static-only=true":      "test find -config tasks.json",
		"-config tasks.json -report=1 -run-dir o":   "report o --rebuild -config tasks.json",
		"suite -config tasks.json run -all":         "test use -config tasks.json -all",
		"suite -mode cases -config suite.json test": "validate --examples -config suite.json",
	} {
		now, ok := modernize(strings.Fields(line), aliasLowering.kindOf)
		if !ok || strings.Join(fromPillar(now), " ") != want {
			t.Errorf("%s: %v %v", line, now, ok)
		}
	}
	// -report=false is the default check: its note names sax test --full.
	if now, ok := modernize(strings.Fields("-config tasks.json -report=false"), aliasLowering.kindOf); !ok || strings.Join(fromPillar(now), " ") != "test --full -config tasks.json -report=false" {
		t.Errorf("-report=false: %v %v", now, ok)
	}
}

// TestShownLineRedacts: a key pasted where its variable belongs is never shown, in any spelling,
// on either side of "--"; variable names and references are.
func TestShownLineRedacts(t *testing.T) {
	const key = "sk-ant-api03-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	for _, args := range [][]string{
		{"-config", "v.json", "-harness-key-env", key},
		{"-config", "v.json", "-harness-key-env=codex=" + key},
		{"-config", "v.json", "--harness-key-env", "claude-code=" + key + ",codex=CODEX_API_KEY"},
		{"suite", "-config", "v.json", "--", "run", "-judge-key-env", key},
		{"config", "crawl", "-crawler-secret=" + key},
		{"-config", "v.json", "-classifier-key-env", key + "=="},
	} {
		got := shownLine(args)
		if strings.Contains(got, "AbCdEfGh") {
			t.Errorf("%v: %s", args, got)
		}
	}
	if got := shownLine([]string{"-harness-key-env", "codex=CODEX_API_KEY", "-judge-key-env", "op://vault/item/key", "-keyed", "-run-dir", "out"}); got != "sax -harness-key-env codex=CODEX_API_KEY -judge-key-env op://vault/item/key -keyed -run-dir out" {
		t.Errorf("references: %s", got)
	}
}

// TestNoFlagSharesAGlobalName: no command's flag has a global flag's name, so taking the global
// flags out of a line never takes one of a command's.
func TestNoFlagSharesAGlobalName(t *testing.T) {
	globals := []string{"format", "non-interactive", "quick", "fail-on", "min-graded"}
	fs, _ := checkFlagSet(&options{})
	fs.VisitAll(func(f *flag.Flag) {
		if slices.Contains(globals, f.Name) {
			t.Errorf("the check's -%s is a global flag's name", f.Name)
		}
	})
	for _, c := range cli.Commands() {
		var out bytes.Buffer
		old := os.Stderr
		r, w, _ := os.Pipe()
		os.Stderr = w
		cli.Main([]string{c, "-h"}, nil)
		w.Close()
		os.Stderr = old
		out.ReadFrom(r)
		for _, g := range globals {
			if strings.Contains(out.String(), "\n  -"+g+" ") || strings.Contains(out.String(), "\n  -"+g+"\n") {
				t.Errorf("sax %s's -%s is a global flag's name", c, g)
			}
		}
	}
}

// TestSuiteCanonical: the _suite child names a command by its canonical name before its gates
// (stepGuardsLeft, suiteLive decide by run, fix and pick): test and test use are run, test pick is
// pick, and another word after test is refused.
func TestSuiteCanonical(t *testing.T) {
	for in, want := range map[string]string{"test -harness h": "run -harness h", "test use": "run", "test pick -n 2": "pick -n 2", "run": "run", "pick": "pick", "fix -case a": "fix -case a"} {
		if got, err := canonicalCommand(strings.Fields(in)); err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s: %q (%v)", in, got, err)
		}
	}
	if _, err := canonicalCommand([]string{"test", "usee"}); err == nil {
		t.Error("test usee: no error")
	}
	c := &Config{guardsLeft: errTest}
	for _, args := range [][]string{{"test"}, {"test", "pick"}} {
		if got, _ := canonicalCommand(args); stepGuardsLeft(c, got) == nil {
			t.Errorf("%v passed the guards gate", args)
		}
	}
}

// TestSuiteStepNoNote: the _suite child runs sax.Main's commands through cli.Main, so run and pick
// (the forms sax's own steps pass) print no note, nor do test and test pick; a word test doesn't
// take is refused before anything runs.
func TestSuiteStepNoNote(t *testing.T) {
	oldArgs := os.Args // suiteStep sets them, as the child it stands for does
	t.Cleanup(func() { os.Args = oldArgs })
	for _, args := range [][]string{{"run", "-all", "-estimate-only"}, {"test", "-all", "-estimate-only"}, {"pick", "-estimate-only"}, {"test", "pick", "-estimate-only"}} {
		mode := modeKeyless
		if slices.Contains(args, "pick") {
			mode = modePick
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stderr
		os.Stderr = w
		var errb bytes.Buffer
		code := suiteStep(examplePath, mode, args, &errb)
		w.Close()
		os.Stderr = old
		var out bytes.Buffer
		out.ReadFrom(r)
		if code != 0 || strings.Contains(out.String()+errb.String(), "note:") {
			t.Errorf("%v (exit %d) printed a note: %s%s", args, code, errb.String(), out.String())
		}
	}
	var errb bytes.Buffer
	if code := suiteStep(examplePath, modeKeyless, []string{"test", "usee"}, &errb); code != 2 || !strings.Contains(errb.String(), "use or pick") {
		t.Errorf("test usee: exit %d: %s", code, errb.String())
	}
}

var errTest = os.ErrInvalid
