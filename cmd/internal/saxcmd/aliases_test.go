package saxcmd

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// aliasKinds stand in for reading a config: tasks.json is a vendor.json of tasks, suite.json a
// config suite.
var aliasLowering = lowering{
	kindOf: func(path string) (string, error) {
		switch filepath.Base(path) {
		case "tasks.json":
			return kindTasks, nil
		case "suite.json":
			return kindSuite, nil
		}
		return "", fmt.Errorf("%s: no such config", path)
	},
	find:   func() (string, error) { return "", errors.New("no config here") },
	now:    func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
	getenv: func(string) string { return "" },
	folderKind: func(dir string) string {
		return map[string]string{"pickdir": "pick", "checkdir": "check"}[filepath.Base(dir)]
	},
}

// stubDir is a paid run's own folder under aliasLowering's clock: canonical leaves it out, as an
// old form without -run-dir names none (the new forms always save).
const stubDir = "20260102-030405"

// documentedOldForms are every documented old command line (docs/check/commands.md, "Old command
// forms"), with tasks.json (a vendor.json of tasks) and suite.json (a config suite).
var documentedOldForms = []string{
	"-config tasks.json",
	"-config tasks.json -keyed -no-pick -harness claude-code -max-usd 5 -yes -run-dir out",
	"-config tasks.json -estimate-only",
	"-config tasks.json -keyed -allow-live -live-notice ABCD",
	"live-notice -config tasks.json -mode keyed -max-usd 10 -json",
	"-config tasks.json -static-only",
	"-config tasks.json -static-only -with-peers -json -run-dir out",
	"-run-dir out -config tasks.json -report",
	"-config tasks.json -report -run-dir out -rejudge",
	"crawl -config tasks.json -run-dir out -crawler firecrawl -max-usd 2",
	"inventory -run-dir out -situations",
	"suite -mode keyless -config tasks.json -- run -harness claude-code -n 3",
	"suite -mode keyless -config suite.json -- run -harness claude-code",
	"suite -mode keyed -config tasks.json -- run -case signup -max-usd 4",
	"suite -config tasks.json -- run -all",
	"suite -mode keyed -config suite.json -- run -all",
	"suite -mode accountless -config tasks.json -- run -all",
	"suite -mode cases -config suite.json -- run -case signup",
	"suite -mode cases -config suite.json -sax-dir /sax -- run -label axhub=run -harness claude-code,codex -model claude-code=m1,codex=m2 -n 1 -parallel 2 -keyless -judge-model j -judge-key-env K -max-usd 3 -yes -run-dir out",
	"suite -mode cases -config tasks.json -- run -all",
	"suite -mode pick -config tasks.json -- pick -mode search -run-dir out",
	"suite -mode pick -config tasks.json -inventory inv.json -sax-dir /sax -- pick",
	"suite -mode keyed -config tasks.json -- fix -case signup -base main",
	"suite -mode keyed -config tasks.json -assert outcome -status-only -- fix -case signup -base main",
	"suite -mode cases -config suite.json -sax-dir /sax -- fix -case signup -harness codex -model codex=m2 -base main",
	"suite -mode cases -config suite.json -- validate",
	"suite -mode cases -config suite.json -sax-dir /sax -- validate -require-samples -harness claude-code",
	"suite -mode cases -config suite.json -sax-dir /sax -- validate -live -allow-live -live-notice ABCD",
	"suite -mode cases -config suite.json -- validate -judges",
	"suite -mode cases -config suite.json -- test",
	"suite -mode cases -config suite.json -- samples import runs/a/record.json -o samples/a.json",
	"suite -mode cases -config suite.json -- outcomes -run-dir out",
	"suite -mode cases -config suite.json -- plan",
	"suite -config tasks.json -- manifest",
	"suite -mode cases -config suite.json -- list",
	"suite -config tasks.json -- report -run-dir out",
	"suite -mode cases -config suite.json -- report -run-dir out",
	"suite -config suite.json -- report -run-dir out",
	"suite -config tasks.json -- judge -case signup -run-dir out/signup",
	"suite -mode cases -config suite.json -- judge -case signup -run-dir out/signup -reuse-judged",
	"suite -config tasks.json -- pin -harness claude-code,codex",
	"suite -mode cases -config suite.json -- pin -harness claude-code",
	"suite -config tasks.json -- accept -run-dir out",
	"suite -config tasks.json -- mcp-auth -server docs",
	"suite -mode pick -config tasks.json -- report -run-dir out",
	"suite -mode keyless -config tasks.json -- judge -case signup -run-dir out/signup",
	"suite -mode cases --config=suite.json -- run -case signup",
	"suite -mode cases -- schema",
}

// unchangedForms keep their form: no note (config is newer than the last release).
var unchangedForms = []string{
	"config check -config suite.json",
	"config schema -v1",
}

// untranslatedForms are combinations the old forms' table doesn't list: they run as they always
// did during the deprecation window, with no note. (The default check on a config: sax test
// --full runs its cases there, never the check.)
var untranslatedForms = []string{
	"-config suite.json",
	"-config tasks.json -static-only -report",
	"suite -mode keyless -config tasks.json -- pick",
	"suite -mode pick -config tasks.json -- run",
	"suite -mode cases -- run",
	"suite -mode keyless -config tasks.json -assert x -- run",
	"-config tasks.json -config other.json -static-only",
	"-config tasks.json -static-only -keyed",
}

// canonical is an operation with its order-free parts in one order: suite's own flags in
// suiteFlags' order with -mode's default written out, and the check's -config, -static-only and
// -report first. Flag parsing doesn't depend on that order.
func canonical(o op) op {
	if i := slices.Index(o.Args, "-run-dir"); i >= 0 && i+1 < len(o.Args) && strings.HasSuffix(o.Args[i+1], stubDir) {
		o.Args = slices.Delete(slices.Clone(o.Args), i, i+2)
	}
	if o.Handler == opFind {
		o.Handler = opCheck // test find prints; its old form saved a folder of its own
	}
	switch o.Handler {
	case opSuite:
		i := slices.Index(o.Args, "--")
		if i < 0 {
			return o
		}
		p, err := takePillarFlags(o.Args[:i], suiteFlags, "")
		if err != nil || len(p.rest) > 0 {
			return o
		}
		if _, ok := p.flags["mode"]; !ok {
			p.flags["mode"] = modeKeyed
		}
		cmd := slices.Clone(o.Args[i+2:])
		if k := slices.Index(cmd, "-keyless"); k > 0 && o.Args[i+1] == "run" {
			// run's -keyless where it stands: test use --keyless puts it first, the old form
			// where it was given; the flag parse reads both alike.
			cmd = append([]string{"-keyless"}, slices.Delete(cmd, k, k+1)...)
		}
		return suiteOp(p.flags, o.Args[i+1], cmd)
	case opCheck:
		var cfg string
		var static, report bool
		var rest []string
		for j := 0; j < len(o.Args); j++ {
			switch a := o.Args[j]; {
			case a == "-config" && j+1 < len(o.Args):
				j++
				cfg = o.Args[j]
			case a == "-static-only":
				static = true
			case a == "-report":
				report = true
			default:
				rest = append(rest, a)
			}
		}
		args := []string{"-config", cfg}
		if static {
			args = append(args, "-static-only")
		}
		if report {
			args = append(args, "-report")
		}
		return op{opCheck, append(args, rest...)}
	}
	return o
}

// TestAliasGoldens holds every documented old command line to its new form's operation: the old
// line runs as it always did (commandOp), its new form (modernize) lowers to the same entry point
// with the same arguments. testdata/aliases.golden lists each old line, its new form and the
// operation (go test -run TestAliasGoldens -update rewrites it).
func TestAliasGoldens(t *testing.T) {
	var g strings.Builder
	for _, line := range documentedOldForms {
		old := strings.Fields(line)
		internal, ok := modernize(old, aliasLowering.kindOf)
		if !ok {
			t.Errorf("%s: no new form", line)
			continue
		}
		now := fromPillar(internal)
		oldOp, err := commandOp(old, aliasLowering)
		if err != nil {
			t.Errorf("%s: %v", line, err)
			continue
		}
		newOp, err := commandOp(now, aliasLowering)
		if err != nil {
			t.Errorf("%s -> %s: %v", line, strings.Join(now, " "), err)
			continue
		}
		if line == "suite -mode cases -- schema" {
			// config schema --v1 prints what suite -mode cases -- schema printed.
			if a, b := opOutput(t, oldOp), opOutput(t, newOp); a != b || a == "" {
				t.Errorf("%s: %s prints something else", line, strings.Join(now, " "))
			}
		} else if a, b := canonical(oldOp), canonical(newOp); a.String() != b.String() {
			t.Errorf("%s\n  new %s\n  old op %s\n  new op %s", line, strings.Join(now, " "), a, b)
		}
		fmt.Fprintf(&g, "old: sax-check %s\nnew: sax %s\nop:  %s\n\n", line, strings.Join(now, " "), canonical(newOp))
	}
	for _, line := range unchangedForms {
		if now, ok := modernize(strings.Fields(line), aliasLowering.kindOf); ok {
			t.Errorf("%s: keeps its form, but modernize gives %s", line, strings.Join(now, " "))
		}
		fmt.Fprintf(&g, "unchanged: sax-check %s\n", line)
	}
	for _, line := range untranslatedForms {
		if now, ok := modernize(strings.Fields(line), aliasLowering.kindOf); ok {
			t.Errorf("%s: isn't a documented form, but modernize gives %s", line, strings.Join(now, " "))
		}
		fmt.Fprintf(&g, "not translated: sax-check %s\n", line)
	}
	compareGolden(t, filepath.Join("testdata", "aliases.golden"), g.String())
}

// opOutput is what an operation prints to stdout (only for ones that read no file).
func opOutput(t *testing.T, o op) string {
	t.Helper()
	var out, errb bytes.Buffer
	if code := runOp(context.Background(), o, &out, &errb); code != 0 {
		t.Fatalf("%s: exit %d: %s", o, code, errb.String())
	}
	return out.String()
}

// compareGolden compares got with the golden file at path, or rewrites it with -update.
func compareGolden(t *testing.T, path, got string) {
	t.Helper()
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (go test -run %s -update writes it)", err, t.Name())
	}
	if string(want) != got {
		t.Errorf("%s differs (go test -run %s -update rewrites it); got:\n%s", path, t.Name(), got)
	}
}

// TestLoweredOpsParse runs each lowered suite operation's own flags through suite's flag set, and
// each check operation's through the default check's: the entry point takes the arguments it's
// given.
func TestLoweredOpsParse(t *testing.T) {
	for _, line := range documentedOldForms {
		now, ok := modernize(strings.Fields(line), aliasLowering.kindOf)
		if !ok {
			continue
		}
		o, err := commandOp(fromPillar(now), aliasLowering)
		if err != nil {
			t.Fatal(err)
		}
		switch o.Handler {
		case opSuite:
			i := slices.Index(o.Args, "--")
			fs := flag.NewFlagSet("suite", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			for _, f := range suiteFlags {
				if f == "status-only" {
					fs.Bool(f, false, "")
				} else {
					fs.String(f, "", "")
				}
			}
			if i < 0 || fs.Parse(o.Args[:i]) != nil || fs.NArg() > 0 {
				t.Errorf("%s: suite doesn't take %v", line, o.Args)
			}
		case opCheck:
			var out, errb bytes.Buffer
			if _, code, ok := parseOptions(o.Args, &out, &errb); !ok && code != 0 {
				t.Errorf("%s: the check refuses %v: %s", line, o.Args, errb.String())
			}
		}
	}
}

// TestPillarRefusals: what the new forms refuse, before anything runs; the words the tree
// replaced before any release are refused, naming their new forms.
func TestPillarRefusals(t *testing.T) {
	for line, want := range map[string]string{
		"experience run -config tasks.json":                    "sax test use",
		"discover probe -config tasks.json":                    "sax test find",
		"preference run -config tasks.json":                    "sax test pick",
		"judge -config tasks.json -case a":                     "--regrade --case",
		"mcp-auth -server docs":                                "sax auth mcp",
		"test use -config tasks.json -- -all":                  `take no "--"`,
		"test use -config tasks.json -config x":                "given twice",
		"test use -config tasks.json -mode pick":               "sax test pick",
		"test use -config tasks.json -mode keyless":            "sax test use --keyless",
		"test use --no-account -config tasks.json -mode keyed": "disagree",
		"test use --keyless --no-account -config tasks.json":   "give one",
		"test find -config tasks.json -keyed":                  "takes no -keyed",
		"test find --dry-run -config tasks.json":               "takes no --dry-run",
		"test use --keyless -config tasks.json -mode keyed":    "must be keyless",
		"test nothing":                 "a stage (find, pick or use)",
		"test sax.yaml":                "--config sax.yaml",
		"test use":                     "no config here",
		"test -config tasks.json -n 3": "--full",
		"test use --out a -run-dir b -config tasks.json":               "give one",
		"fix -config tasks.json":                                       "fix takes one case",
		"fix a b -config tasks.json":                                   "fix takes one case",
		"fix a -case b -config tasks.json":                             "no -case",
		"report out --rebuild --outcomes -config tasks.json":           "give one of",
		"report out --case a -config tasks.json":                       "--case goes with --regrade",
		"report out --regrade -config tasks.json":                      "can't tell",
		"report checkdir --regrade --dry-run -config tasks.json":       "--dry-run goes with a pick study's folder",
		"report out --regrade --case a --dry-run -config suite.json":   "--dry-run goes with a pick study's folder",
		"report checkdir --regrade --max-usd 2 -config tasks.json":     "--max-usd goes with a pick study's folder",
		"report out --regrade --case a --max-usd=2 -config suite.json": "--max-usd goes with a pick study's folder",
		"report --compare a -config tasks.json":                        "two run folders",
		"validate --examples --autofix -config suite.json":             "give one of",
		"validate --dry-run -config suite.json":                        "--dry-run goes with --autofix",
		"report -config nowhere.json":                                  "no such config",
		"help nothing":                                                 "no such command or topic",
		"auth":                                                         "sax auth mcp",
		"test -config suite.json --out o -run-dir r":                   "give one",
	} {
		_, err := commandOp(strings.Fields(line), aliasLowering)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", line, err, want)
		}
	}
}

// TestNewOnlyForms: commands with no old form lower as documented.
func TestNewOnlyForms(t *testing.T) {
	for line, want := range map[string]string{
		"report pickdir --regrade -config tasks.json": "suite -config tasks.json -mode pick -- pick -reclassify -run-dir pickdir",
		// A pick folder's --regrade is a paid classifier run: the estimate and the cap the docs
		// show for it (docs/check/commands.md, the skills' Hard rules) reach it (S2-SA7-2).
		"report pickdir --regrade -estimate-only -config tasks.json":              "suite -config tasks.json -mode pick -- pick -reclassify -run-dir pickdir -estimate-only",
		"report pickdir --regrade --dry-run -config tasks.json":                   "suite -config tasks.json -mode pick -- pick -reclassify -run-dir pickdir -estimate-only",
		"report pickdir --regrade --max-usd 2 -config tasks.json":                 "suite -config tasks.json -mode pick -- pick -reclassify -run-dir pickdir --max-usd 2",
		"report checkdir --regrade -config tasks.json":                            "check -config tasks.json -report -run-dir checkdir -rejudge",
		"report out --regrade --case a -config suite.json":                        "suite -config suite.json -mode cases -- judge -case a -run-dir out",
		"report out --regrade --case a -judge-model m -config suite.json":         "suite -config suite.json -mode cases -- judge -case a -run-dir out -judge-model m",
		"config record -config suite.json -approve abc":                           "suite -config suite.json -mode cases -- record -approve abc",
		"test use --keyless -config suite.json -label x":                          "suite -config suite.json -mode cases -- run -keyless -label x -run-dir sax-use-" + stubDir,
		"test use --no-account -config tasks.json":                                "suite -config tasks.json -mode accountless -- run -run-dir sax-use-" + stubDir,
		"test use --no-account -config tasks.json --out o":                        "suite -config tasks.json -mode accountless -- run -run-dir o",
		"test use --dry-run -config tasks.json":                                   "suite -config tasks.json -mode keyed -- run -estimate-only",
		"test use --list -config suite.json":                                      "suite -config suite.json -mode cases -- list",
		"test pick -config tasks.json":                                            "suite -config tasks.json -mode pick -- pick -run-dir sax-pick-" + stubDir,
		"test find -config tasks.json":                                            "find -config tasks.json -static-only",
		"test find -config tasks.json --out o":                                    "check -config tasks.json -static-only -run-dir o",
		"test -config tasks.json --full":                                          "check -config tasks.json -run-dir sax-test-" + stubDir,
		"test -config tasks.json":                                                 "check -config tasks.json -run-dir sax-test-" + stubDir + " -no-pick -n 1 -harness claude-code -max-usd 5",
		"test -config tasks.json --dry-run --max-usd 2":                           "check -config tasks.json --max-usd 2 -estimate-only -no-pick -n 1 -harness claude-code",
		"test -config suite.json":                                                 "suite -config suite.json -mode cases -- run --quick -harness claude-code",
		"test -config suite.json --full --harness codex":                          "suite -config suite.json -mode cases -- run --harness codex -all -run-dir sax-use-" + stubDir,
		"test example.com":                                                        "brief example.com -print",
		"test localhost:3000 -local --out b":                                      "brief localhost:3000 -out-dir b -local",
		"fix signup -config suite.json --pages a=b":                               "suite -config suite.json -mode cases -- fix -case signup --pages a=b -run-dir sax-fix-" + stubDir,
		"fix signup --dry-run -config suite.json":                                 "suite -config suite.json -mode cases -- fix -case signup -estimate-only",
		"report a b --compare -config suite.json":                                 "suite -config suite.json -mode cases -- report -compare a b",
		"report out -failures -config suite.json":                                 "suite -config suite.json -mode cases -- report -failures out",
		"validate --examples -config suite.json":                                  "suite -config suite.json -mode cases -- test",
		"validate --autofix --dry-run -config suite.json":                         "config check --fix -config suite.json --dry-run",
		"validate --accept out -config tasks.json":                                "suite -config tasks.json -mode keyed -- accept -run-dir out",
		"validate --live -config suite.json":                                      "suite -config suite.json -mode cases -- validate --live",
		"auth mcp -config tasks.json -server docs":                                "suite -config tasks.json -mode keyed -- mcp-auth -server docs",
		"config pin -config suite.json":                                           "suite -config suite.json -mode cases -- pin",
		"config crawl -config tasks.json -run-dir out":                            "crawl -config tasks.json -run-dir out",
		"config inventory -inventory inv.json":                                    "inventory -inventory inv.json",
		"config live-notice -config tasks.json":                                   "live-notice -config tasks.json",
		"help":                                                                    "help ",
		"help test":                                                               "help test",
		"help guards":                                                             "instructions guards",
		"help config":                                                             "instructions config",
		"test -h":                                                                 "help test",
		"report -config tasks.json -mode pick -run-dir out":                       "suite -config tasks.json -mode pick -- report -run-dir out",
		"test --full -config suite.json -case signup -harness codex":              "suite -config suite.json -mode cases -- run -case signup -harness codex -run-dir sax-use-" + stubDir,
		"test --full -config suite.json -tag smoke -judge-model m -harness codex": "suite -config suite.json -mode cases -- run -tag smoke -judge-model m -harness codex -run-dir sax-use-" + stubDir,
		"test -config suite.json -harness-key-env codex=K":                        "suite -config suite.json -mode cases -- run -harness-key-env codex=K --quick -harness codex",
		"test -config suite.json --out o":                                         "suite -config suite.json -mode cases -- run --quick -harness claude-code -run-dir o",
		"test -config tasks.json -harness-key-env codex=K":                        "check -config tasks.json -harness-key-env codex=K -run-dir sax-test-" + stubDir + " -no-pick -n 1 -harness codex -max-usd 5",
		"test -config suite.json --harness codex":                                 "suite -config suite.json -mode cases -- run --harness codex --quick",
		"test use --full -config suite.json -harness codex":                       "suite -config suite.json -mode cases -- run -harness codex -run-dir sax-use-" + stubDir + " -all",
		"test https://x.example/openapi.json":                                     "brief https://x.example/openapi.json -print",
		"test -label pick use -config suite.json":                                 "suite -config suite.json -mode cases -- run -label pick -run-dir sax-use-" + stubDir,
		"test use --quick=false -config suite.json":                               "suite -config suite.json -mode cases -- run --quick=false -run-dir sax-use-" + stubDir,
		"config -h": "config -h",
		"config":    "config ",
	} {
		o, err := commandOp(strings.Fields(line), aliasLowering)
		if err != nil || o.String() != want {
			t.Errorf("%s: got %q (%v), want %q", line, o.String(), err, want)
		}
	}
}

// TestDeprecationNote: an old form says its new form once, on stderr, and runs as before; a new
// form and the default check say nothing.
func TestDeprecationNote(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "vendor.json")
	if err := os.WriteFile(cfg, []byte(`{"product": "Acme"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	entry(context.Background(), []string{"suite", "-mode", "cases", "--", "schema"}, &out, &errb)
	if got := errb.String(); strings.Count(got, "note:") != 1 || !strings.Contains(got, "is now `sax config schema --v1`") || strings.Contains(out.String(), "note:") {
		t.Errorf("old form: stderr %q", got)
	}
	errb.Reset()
	out.Reset()
	entry(context.Background(), []string{"config", "schema", "-v1"}, &out, &errb)
	if strings.Contains(errb.String(), "note:") {
		t.Errorf("new form noted: %q", errb.String())
	}
	if k, err := kindOfFile(cfg); err != nil || k != kindTasks {
		t.Errorf("kindOfFile(vendor.json) = %q, %v", k, err)
	}
}

// TestKindOfFile reads the docs' config suite example as a config suite.
func TestKindOfFile(t *testing.T) {
	k, err := kindOfFile(filepath.Join("..", "..", "..", "docs", "check", "config-suites-example.json"))
	if err != nil || k != kindSuite {
		t.Errorf("config-suites-example.json: %q, %v", k, err)
	}
}

// TestShownLine: a line keeps a config's path as typed in every spelling, shell-quoted (#439: it's run as
// printed); a deprecation note's form names it by its base name; an argument with a space is quoted.
func TestShownLine(t *testing.T) {
	line := []string{"suite", "-config", "/a/b/vendor.json", "--config=/c/my d/sax.yaml", "--", "run", "-label", "a b"}
	if got, want := shownLine(line), `sax suite -config /a/b/vendor.json --config='/c/my d/sax.yaml' -- run -label "a b"`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if got, want := shownLineWith("sax", line, true), `sax suite -config vendor.json --config=sax.yaml -- run -label "a b"`; got != want {
		t.Errorf("short: got %s, want %s", got, want)
	}
}
