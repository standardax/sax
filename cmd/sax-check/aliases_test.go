package main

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
	find: func() (string, error) { return "", errors.New("no config here") },
}

// documentedOldForms are every documented old command line (docs/check/commands.md, "Old command
// forms"), with tasks.json (a vendor.json of tasks) and suite.json (a config suite).
var documentedOldForms = []string{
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

// unchangedForms keep their form: no note.
var unchangedForms = []string{
	"-config tasks.json",
	"-config tasks.json -keyed -no-pick -harness claude-code -max-usd 5 -yes -run-dir out",
	"-config tasks.json -estimate-only",
	"-config tasks.json -keyed -allow-live -live-notice ABCD",
	"live-notice -config tasks.json -mode keyed -max-usd 10 -json",
	"config check -config suite.json",
	"config schema -v1",
}

// untranslatedForms are combinations the old forms' table doesn't list: they run as they always
// did during the deprecation window, with no note.
var untranslatedForms = []string{
	"-config tasks.json -static-only -report",
	"suite -mode keyless -config tasks.json -- pick",
	"suite -mode pick -config tasks.json -- run",
	"suite -config tasks.json run",
	"suite -mode cases -- run",
	"suite -mode keyless -config tasks.json -assert x -- run",
	"-config tasks.json -config other.json -static-only",
	"-config tasks.json -static-only -keyed",
}

// canonical is an operation with its order-free parts in one order: suite's own flags in
// suiteFlags' order with -mode's default written out, and the check's -config, -static-only and
// -report first. Flag parsing doesn't depend on that order.
func canonical(o op) op {
	switch o.Handler {
	case opSuite:
		i := slices.Index(o.Args, "--")
		if i < 0 {
			return o
		}
		p, err := takePillarFlags(o.Args[:i], suiteFlags)
		if err != nil || len(p.rest) > 0 {
			return o
		}
		if _, ok := p.flags["mode"]; !ok {
			p.flags["mode"] = modeKeyed
		}
		return suiteOp(p.flags, o.Args[i+1], o.Args[i+2:])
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
		now, ok := modernize(old, aliasLowering.kindOf)
		if !ok {
			t.Errorf("%s: no new form", line)
			continue
		}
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
		fmt.Fprintf(&g, "old: sax-check %s\nnew: sax-check %s\nop:  %s\n\n", line, strings.Join(now, " "), canonical(newOp))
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
		o, err := commandOp(now, aliasLowering)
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

// TestPillarRefusals: what the new forms refuse, before anything runs.
func TestPillarRefusals(t *testing.T) {
	for line, want := range map[string]string{
		"experience": "needs a command",
		"experience run -config tasks.json -- -all":                   `take no "--"`,
		"experience run -config tasks.json -config x":                 "given twice",
		"experience run -config tasks.json -mode pick":                "preference run",
		"experience run -config tasks.json -mode keyless":             "discover keyless",
		"experience run -config tasks.json --accountless -mode keyed": "disagree",
		"experience record -config suite.json":                        "isn't in this release",
		"discover brief":                                              "isn't in this release",
		"discover probe -config tasks.json -keyed":                    "takes no -keyed",
		"discover keyless -config tasks.json -mode keyed":             "must be keyless",
		"discover nothing":                                            "isn't a command",
		"experience run":                                              "no config here",
		"report -config nowhere.json":                                 "no such config",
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
		"preference reclassify -config tasks.json -run-dir out": "suite -config tasks.json -mode pick -- pick -reclassify -run-dir out",
		"discover keyless -config suite.json -label x":          "suite -config suite.json -mode cases -- run -keyless -label x",
		"discover keyless -config suite.json -keyless":          "suite -config suite.json -mode cases -- run -keyless",
		"experience run --accountless -config tasks.json":       "suite -config tasks.json -mode accountless -- run",
		"experience validate --live -config suite.json":         "suite -config suite.json -mode cases -- validate --live",
		"test -config suite.json":                               "suite -config suite.json -mode cases -- test",
		"judge -config suite.json -mode keyed -case a":          "suite -config suite.json -mode keyed -- judge -case a",
		"discover inventory -inventory inv.json":                "inventory -inventory inv.json",
		"help":                                                  "help ",
		"help experience":                                       "help experience",
		"report -config tasks.json -mode pick -run-dir out":     "suite -config tasks.json -mode pick -- report -run-dir out",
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
	if got := errb.String(); strings.Count(got, "note:") != 1 || !strings.Contains(got, "is now `sax-check config schema --v1`") || strings.Contains(out.String(), "note:") {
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
	k, err := kindOfFile(filepath.Join("..", "..", "docs", "check", "config-suites-example.json"))
	if err != nil || k != kindSuite {
		t.Errorf("config-suites-example.json: %q, %v", k, err)
	}
}

// TestShownLine: the note names a config by its base name in every spelling, and quotes an
// argument with a space.
func TestShownLine(t *testing.T) {
	got := shownLine([]string{"suite", "-config", "/a/b/vendor.json", "--config=/c/d/sax.yaml", "--", "run", "-label", "a b"})
	if want := `sax-check suite -config vendor.json --config=sax.yaml -- run -label "a b"`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
