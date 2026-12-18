package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/saxconfig"
)

// hostedLines are the command lines hosted runs (HOSTED-CLI-CHANGES.md §1), with tasks.json a
// vendor.json of tasks and suite.json a config suite: the old form, and the new form where it has
// one ("" when the line keeps its form).
var hostedLines = []struct{ old, now string }{
	{"-config tasks.json -sax-dir D -harness claude-code -model M -keyed -no-pick -allow-live -live-notice C -outcome-judge-provider anthropic -outcome-judge-model M -outcome-judge-key-env E -classifier-provider anthropic -classifier-model M -classifier-key-env E -n 2 -parallel 2 -with-peers -max-usd 3 -yes -run-dir out", ""},
	{"-config tasks.json -sax-dir D -harness claude-code -model M -n 2 -parallel 2 -max-usd 3 -yes -run-dir out", ""},
	{"suite -mode cases -config suite.json -sax-dir D -- validate -require-samples -harness claude-code", "experience validate -config suite.json -sax-dir D -require-samples -harness claude-code"},
	{"suite -mode cases -config suite.json -sax-dir D -- run -label axhub=run -harness claude-code -model M -n 2 -parallel 2 -keyless -judge-model M -judge-key-env E -max-usd 3 -yes -run-dir out", "experience run -config suite.json -sax-dir D -label axhub=run -harness claude-code -model M -n 2 -parallel 2 -keyless -judge-model M -judge-key-env E -max-usd 3 -yes -run-dir out"},
	{"suite -mode cases -config suite.json -sax-dir D -- run -label axhub=run -harness claude-code -model M -n 2 -parallel 2 -allow-live -live-notice C -max-usd 3 -yes -run-dir out", "experience run -config suite.json -sax-dir D -label axhub=run -harness claude-code -model M -n 2 -parallel 2 -allow-live -live-notice C -max-usd 3 -yes -run-dir out"},
	{"suite -mode cases -config suite.json -sax-dir D -- fix -case C -harness claude-code -model M -base main", "experience fix -config suite.json -sax-dir D -case C -harness claude-code -model M -base main"},
	{"live-notice -config tasks.json -mode keyed -max-usd 10 -json", ""},
}

// flagNames are the flags a usage text lists ("  -name ...").
var flagNamesRE = regexp.MustCompile(`(?m)^  -([a-z0-9-]+)`)

// usageOf is a sax command's -h text.
func usageOf(t *testing.T, cmd string) string {
	t.Helper()
	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	oldOut := os.Stdout
	os.Stdout = w
	cli.Main([]string{cmd, "-h"}, nil)
	w.Close()
	os.Stderr, os.Stdout = old, oldOut
	var b bytes.Buffer
	b.ReadFrom(r)
	return b.String()
}

// TestHostedLines: every line hosted runs lowers to the same operation in its old and new forms,
// its entry point takes every flag it gives (the check's own parse; a suite command's flags are
// sax's, or ones suite takes out first), and the check's lines print no note.
func TestHostedLines(t *testing.T) {
	sax := map[string]map[string]bool{}
	for _, c := range []string{"run", "validate", "fix"} {
		sax[c] = map[string]bool{}
		for _, m := range flagNamesRE.FindAllStringSubmatch(usageOf(t, c), -1) {
			sax[c][m[1]] = true
		}
	}
	takenBySuite := map[string]bool{"require-samples": true, "live-notice": true}
	for _, l := range hostedLines {
		old := strings.Fields(l.old)
		o, err := commandOp(old, aliasLowering)
		if err != nil {
			t.Errorf("%s: %v", l.old, err)
			continue
		}
		now, ok := modernize(old, aliasLowering.kindOf)
		if l.now == "" {
			if ok {
				t.Errorf("%s: keeps its form, but modernize gives %s", l.old, strings.Join(now, " "))
			}
		} else {
			n, err := commandOp(strings.Fields(l.now), aliasLowering)
			if !ok || strings.Join(now, " ") != l.now || err != nil || canonical(o).String() != canonical(n).String() {
				t.Errorf("%s:\n  modernize %v %v\n  old op %s\n  new op %s %v", l.old, now, ok, canonical(o), canonical(n), err)
			}
		}
		switch o.Handler {
		case opCheck:
			var out, errb bytes.Buffer
			if _, code, ok := parseOptions(o.Args, &out, &errb); !ok && code != 0 {
				t.Errorf("%s: the check refuses it: %s", l.old, errb.String())
			}
		case opSuite:
			cmd, args := suiteCommand(o), suiteArgs(o)
			for _, a := range args {
				if n, _, _, ok := flagName(a); ok && !sax[cmd][n] && !takenBySuite[n] {
					t.Errorf("%s: sax %s takes no -%s", l.old, cmd, n)
				}
			}
		case opLiveNotice:
		default:
			t.Errorf("%s: lowers to %s", l.old, o.Handler)
		}
	}
	// The check's lines run with no note: hosted reads its stderr.
	var out, errb bytes.Buffer
	cfg := filepath.Join(t.TempDir(), "vendor.json")
	os.WriteFile(cfg, []byte(`{"product":"Acme"}`), 0o600)
	entry(context.Background(), []string{"-config", cfg, "-estimate-only", "-harness", "claude-code"}, &out, &errb)
	if strings.Contains(errb.String(), "note:") {
		t.Errorf("the check noted: %s", errb.String())
	}
}

// TestV2SuiteDir: a v2 config refuses a -suite-dir outside its own folder.
func TestV2SuiteDir(t *testing.T) {
	cfg, _ := filepath.Abs(filepath.Join("..", "..", "examples", "v2", "acme-mail", "sax.yaml"))
	var out, errb bytes.Buffer
	code := runCasesCmd(context.Background(), casesFlags{}, cfg, []string{"run", "-all", "-estimate-only", "-suite-dir", t.TempDir()}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "its own folder") {
		t.Errorf("outside: %d %s", code, errb.String())
	}
	base, out2 := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(base, "sub"), 0o700)
	os.Symlink(out2, filepath.Join(base, "link"))
	if !within(base, filepath.Join(base, "sub")) || within(base, filepath.Dir(base)) || within(base, filepath.Join(base, "link")) {
		t.Error("within")
	}
	// A vendor.json of tasks run keyless always gets run's -keyless first, whatever its flags hold.
	p, err := prepareSuiteCommand(&Config{}, modeKeyless, "run", []string{"-run-dir", "-keyless"}, ".", &out)
	if fw := p.forwarded("."); err != nil || slices.Index(fw, "-keyless") > slices.Index(fw, "-run-dir") {
		t.Errorf("keyless tasks: %v %v", p.forwarded("."), err)
	}
}

// TestConfigParallel: a config suite's limits.parallel is run's -parallel when the command gives
// none; an explicit -parallel (hosted's) stands; other commands get none.
func TestConfigParallel(t *testing.T) {
	c := &saxconfig.Config{Vendor: &checkconfig.Config{Limits: &checkconfig.LimitsConf{Parallel: 3}}}
	if got := configParallel(c, "run", []string{"-all"}); strings.Join(got, " ") != "-parallel 3" {
		t.Errorf("no -parallel: %v", got)
	}
	if got := configParallel(c, "run", []string{"-all", "-parallel", "2"}); got != nil {
		t.Errorf("explicit -parallel: %v", got)
	}
	if got := configParallel(c, "validate", nil); got != nil {
		t.Errorf("validate: %v", got)
	}
	if got := configParallel(&saxconfig.Config{Vendor: &checkconfig.Config{}}, "run", nil); got != nil {
		t.Errorf("no limits: %v", got)
	}
}
