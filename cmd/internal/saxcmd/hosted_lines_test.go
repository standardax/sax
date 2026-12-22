package saxcmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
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
	{"-config tasks.json -sax-dir D -harness claude-code -model M -keyed -no-pick -allow-live -live-notice C -outcome-judge-provider anthropic -outcome-judge-model M -outcome-judge-key-env E -classifier-provider anthropic -classifier-model M -classifier-key-env E -n 2 -parallel 2 -with-peers -max-usd 3 -yes -run-dir out", "test --full -config tasks.json -sax-dir D -harness claude-code -model M -keyed -no-pick -allow-live -live-notice C -outcome-judge-provider anthropic -outcome-judge-model M -outcome-judge-key-env E -classifier-provider anthropic -classifier-model M -classifier-key-env E -n 2 -parallel 2 -with-peers -max-usd 3 -yes -run-dir out"},
	{"-config tasks.json -sax-dir D -harness claude-code -model M -n 2 -parallel 2 -max-usd 3 -yes -run-dir out", "test --full -config tasks.json -sax-dir D -harness claude-code -model M -n 2 -parallel 2 -max-usd 3 -yes -run-dir out"},
	{"suite -mode cases -config suite.json -sax-dir D -- validate -require-samples -harness claude-code", "validate -config suite.json -sax-dir D -require-samples -harness claude-code"},
	{"suite -mode cases -config suite.json -sax-dir D -- run -label axhub=run -harness claude-code -model M -n 2 -parallel 2 -keyless -judge-model M -judge-key-env E -max-usd 3 -yes -run-dir out", "test use -config suite.json -sax-dir D -label axhub=run -harness claude-code -model M -n 2 -parallel 2 -keyless -judge-model M -judge-key-env E -max-usd 3 -yes -run-dir out"},
	{"suite -mode cases -config suite.json -sax-dir D -- run -label axhub=run -harness claude-code -model M -n 2 -parallel 2 -allow-live -live-notice C -max-usd 3 -yes -run-dir out", "test use -config suite.json -sax-dir D -label axhub=run -harness claude-code -model M -n 2 -parallel 2 -allow-live -live-notice C -max-usd 3 -yes -run-dir out"},
	{"suite -mode cases -config suite.json -sax-dir D -- fix -case C -harness claude-code -model M -base main -max-usd 3 -yes", "fix C -config suite.json -sax-dir D -harness claude-code -model M -base main -max-usd 3 -yes"},
	{"live-notice -config tasks.json -mode keyed -max-usd 10 -json", "config live-notice -config tasks.json -mode keyed -max-usd 10 -json"},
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
			if !ok || strings.Join(fromPillar(now), " ") != l.now || err != nil || canonical(o).String() != canonical(n).String() {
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
			cmd, args := suiteCommand(o), suiteLineOf(o).cmd.args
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
	// The check's lines print one note, on stderr (hosted reads its stdout; its log keeps stderr),
	// and their new form none.
	var out, errb bytes.Buffer
	cfg := filepath.Join(t.TempDir(), "vendor.json")
	os.WriteFile(cfg, []byte(`{"product":"Acme"}`), 0o600)
	entry(context.Background(), []string{"-config", cfg, "-estimate-only", "-harness", "claude-code"}, &out, &errb)
	if strings.Count(errb.String(), "note:") != 1 || strings.Contains(out.String(), "note:") {
		t.Errorf("the check's note: %q", errb.String())
	}
	errb.Reset()
	entry(context.Background(), []string{"test", "--full", "-config", cfg, "-estimate-only", "-harness", "claude-code"}, &out, &errb)
	if strings.Contains(errb.String(), "note:") {
		t.Errorf("the new form noted: %s", errb.String())
	}
}

// TestV2SuiteDir: a v2 config refuses a -suite-dir outside its own folder.
func TestV2SuiteDir(t *testing.T) {
	cfg, _ := filepath.Abs(filepath.Join("..", "..", "..", "examples", "v2", "acme-mail", "sax.yaml"))
	var out, errb bytes.Buffer
	code := runCasesCmd(context.Background(), casesFlags{}, cfg, lineOf([]string{"run", "-all", "-estimate-only", "-suite-dir", t.TempDir()}), &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "its own folder") {
		t.Errorf("outside: %d %s", code, errb.String())
	}
	// A folder inside the config's is another folder: its repo and setup_files aren't the ones
	// the expansion's digest covers.
	errb.Reset()
	sub := filepath.Join(filepath.Dir(cfg), "samples")
	code = runCasesCmd(context.Background(), casesFlags{}, cfg, lineOf([]string{"run", "-all", "-estimate-only", "-suite-dir", sub}), &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "its own folder") {
		t.Errorf("inside: %d %s", code, errb.String())
	}
	// Every pillar: a preference run of a v2 config too.
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prepareSuiteCommand(c, modePick, parseCommand("pick", []string{"-suite-dir", sub}), filepath.Dir(cfg), &out); err == nil {
		t.Error("a v2 preference run read another -suite-dir")
	}
	if _, err := prepareSuiteCommand(c, modePick, parseCommand("pick", []string{"-suite-dir", filepath.Dir(cfg)}), filepath.Dir(cfg), &out); err != nil {
		t.Errorf("its own folder: %v", err)
	}
	base, out2 := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(base, "sub"), 0o700)
	os.Symlink(out2, filepath.Join(base, "link"))
	os.Symlink(base, filepath.Join(out2, "back"))
	if !sameDir(base, base) || sameDir(base, filepath.Join(base, "sub")) || sameDir(base, filepath.Dir(base)) ||
		sameDir(base, filepath.Join(base, "link")) || !sameDir(base, filepath.Join(out2, "back")) || sameDir(base, filepath.Join(base, "none")) ||
		sameDir(filepath.Join(base, "none"), filepath.Join(base, "none")) || sameDir(filepath.Join(base, "none"), base) {
		t.Error("sameDir")
	}
	// A vendor.json of tasks run keyless always gets run's -keyless first, whatever its flags hold.
	p, err := prepareSuiteCommand(&Config{}, modeKeyless, parseCommand("run", []string{"-run-dir", "-keyless"}), ".", &out)
	if fw := p.forwarded("."); err != nil || slices.Index(fw, "-keyless") > slices.Index(fw, "-run-dir") {
		t.Errorf("keyless tasks: %v %v", p.forwarded("."), err)
	}
}

// TestConfigParallel: a config suite's limits.parallel is run's -parallel when the command gives
// none; an explicit -parallel (hosted's) stands; at 1, fix gets -serial-pairs; other commands get
// none.
func TestConfigParallel(t *testing.T) {
	c := &saxconfig.Config{Vendor: &checkconfig.Config{Limits: &checkconfig.LimitsConf{Parallel: 3}}}
	if got := configParallel(c, parseCommand("run", []string{"-all"})); strings.Join(got, " ") != "-parallel 3" {
		t.Errorf("no -parallel: %v", got)
	}
	if got := configParallel(c, parseCommand("run", []string{"-all", "-parallel", "2"})); got != nil {
		t.Errorf("explicit -parallel: %v", got)
	}
	if got := configParallel(c, parseCommand("validate", nil)); got != nil {
		t.Errorf("validate: %v", got)
	}
	if got := configParallel(&saxconfig.Config{Vendor: &checkconfig.Config{}}, parseCommand("run", nil)); got != nil {
		t.Errorf("no limits: %v", got)
	}
	// fix: limits.parallel 1 runs each pair's two runs one at a time; more leaves them at once.
	one := &saxconfig.Config{Vendor: &checkconfig.Config{Limits: &checkconfig.LimitsConf{Parallel: 1}}}
	if got := configParallel(one, parseCommand("fix", []string{"-case", "x"})); strings.Join(got, " ") != "-serial-pairs" {
		t.Errorf("fix, limits.parallel 1: %v", got)
	}
	if got := configParallel(one, parseCommand("fix", []string{"-serial-pairs"})); got != nil {
		t.Errorf("fix, -serial-pairs given: %v", got)
	}
	if got := configParallel(c, parseCommand("fix", nil)); got != nil {
		t.Errorf("fix, limits.parallel 3: %v", got)
	}
}

// TestHostedLinesThroughEntry: each line hosted runs goes through entry, as hosted calls it, to
// the operation it always ran (a stand-in runs it): the command's own parse reads every flag with
// the value hosted gave it; stdout is the command's alone; stderr has only note: lines (one for an
// old form, none for a line that keeps its form or a new form); and the command's exit code (0,
// 1, 2 or 3) is entry's, never 4 or 5 without --fail-on.
func TestHostedLinesThroughEntry(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"tasks.json": examplePath, "suite.json": filepath.Join("..", "..", "..", "examples", "config", "vendor.json")}
	paths := map[string]string{}
	for name, src := range files {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		paths[name] = filepath.Join(dir, name)
		if err := os.WriteFile(paths[name], b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var ran []op
	code := 0
	old := execOp
	defer func() { execOp = old }()
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		ran = append(ran, o)
		fmt.Fprintln(stdout, "the command's own output")
		return code
	}
	lines := func(l string) []string {
		var out []string
		for _, a := range strings.Fields(l) {
			if p, ok := paths[a]; ok {
				a = p
			}
			out = append(out, a)
		}
		return out
	}
	// Each flag hosted gives, as the command's parse reads it.
	want := map[string]string{"run-dir": "out", "max-usd": "3", "harness": "claude-code", "model": "M", "n": "2",
		"parallel": "2", "label": "axhub=run", "live-notice": "C", "judge-model": "M", "judge-key-env": "E", "case": "C", "base": "main"}
	for _, l := range hostedLines {
		for _, form := range []string{l.old, l.now} {
			if form == "" {
				continue
			}
			for _, code = range []int{0, 1, 2, 3} {
				ran = nil
				var out, errb bytes.Buffer
				got := entry(context.Background(), lines(form), &out, &errb)
				if got != code || len(ran) != 1 {
					t.Fatalf("%s: exit %d (the command's %d), ran %d: %s", form, got, code, len(ran), errb.String())
				}
				// A new form that prints the output contract prints it in place of the command's own
				// output (pinned by its contract goldens). sax test, sax test use and sax fix build it from the
				// run folder, which the stand-in doesn't write: they print the command's own output as
				// before, with a warning that they couldn't build the result when the command didn't
				// fail, and their stdout up to the report (the run's progress) on stderr as it runs.
				// Every other line, old forms first among them, prints the command's own output as it
				// always did.
				key := contractLineKey(lines(form))
				runForm := form == l.now && (key == contractTestUse || key == contractTestAll || key == contractFix)
				noResult := "warning: sax couldn't build this command's result (the command wrote nothing to build its result from): its output is printed as before\n"
				switch {
				case key == "" || runForm:
					if out.String() != "the command's own output\n" {
						t.Errorf("%s: stdout %q", form, out.String())
					}
				case code != 2 && !strings.Contains(out.String(), fmt.Sprintf("\nexit %d\n", code)):
					t.Errorf("%s: stdout isn't the contract ending exit %d: %q", form, code, out.String())
				}
				notes := strings.Split(strings.TrimSpace(errb.String()), "\n")
				oldForm := form == l.old && l.now != ""
				switch {
				case oldForm && (len(notes) != 1 || !strings.HasPrefix(notes[0], "note: ")):
					t.Errorf("%s: stderr %q, want one note", form, errb.String())
				case runForm && code == 0 && errb.String() != "the command's own output\n"+noResult,
					runForm && code != 0 && errb.String() != "the command's own output\n":
					t.Errorf("%s: stderr %q", form, errb.String())
				case !oldForm && !runForm && errb.Len() != 0:
					t.Errorf("%s: stderr %q, want none", form, errb.String())
				}
			}
			o := ran[0]
			switch o.Handler {
			case opCheck:
				p, ok := parsedCheck(o.Args)
				if !ok || p.runDir != "out" || p.maxUSD != 3 || p.n != 2 || p.parallel != 2 || !p.yes || p.saxDir != "D" {
					t.Errorf("%s: the check reads %+v (ok %v)", form, p, ok)
				}
			case opSuite:
				sl := suiteLineOf(o)
				if sl.own.err != nil || sl.own.value("mode") != modeCases || sl.own.value("sax-dir") != "D" || sl.own.value("config") != paths["suite.json"] {
					t.Errorf("%s: suite's flags read %+v", form, sl.own)
				}
				c := sl.cmd
				if c.err != nil || c.help || len(c.pos) > 0 {
					t.Errorf("%s: the command's parse: err %v help %v positional %q", form, c.err, c.help, c.pos)
				}
				for _, f := range c.flags {
					if w, ok := want[f.name]; ok && f.value != w && strings.Contains(form, "-"+f.name+" ") { // a new form's own run folder aside
						t.Errorf("%s: -%s reads %q, hosted gave %q", form, f.name, f.value, w)
					}
				}
				for _, b := range []string{"require-samples", "keyless", "allow-live", "yes"} {
					if strings.Contains(form, "-"+b+" ") && !c.on(b) {
						t.Errorf("%s: -%s isn't on", form, b)
					}
				}
			case opLiveNotice:
				if !slices.Equal(o.Args, lines("-config tasks.json -mode keyed -max-usd 10 -json")) {
					t.Errorf("%s: live-notice gets %q", form, o.Args)
				}
			default:
				t.Errorf("%s: ran %s", form, o.Handler)
			}
		}
	}
}
