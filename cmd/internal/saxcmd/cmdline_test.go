package saxcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestParseCommandReadsAsTheCommand: a forwarded line is read as the command's own parse reads
// it: a value is never a flag, a flag never a value, help only in a flag's place.
func TestParseCommandReadsAsTheCommand(t *testing.T) {
	l := parseCommand("run", []string{"-case", "C", "-run-dir", "--", "-allow-live"})
	if l.err != nil || !l.on("allow-live") || l.value("run-dir") != "--" {
		t.Errorf("run -run-dir -- -allow-live: err %v, allow-live %v, run-dir %q", l.err, l.on("allow-live"), l.value("run-dir"))
	}
	l = parseCommand("validate", []string{"-run-dir", "--", "-live", "-allow-live"})
	if !l.on("live") || !l.on("allow-live") {
		t.Errorf("validate -run-dir -- -live -allow-live: live %v allow-live %v", l.on("live"), l.on("allow-live"))
	}
	l = parseCommand("validate", []string{"-require-samples", "-run-dir", "-h"})
	if l.help || l.value("run-dir") != "-h" || !l.on("require-samples") {
		t.Errorf("validate -run-dir -h: help %v run-dir %q", l.help, l.value("run-dir"))
	}
	l = parseCommand("fix", []string{"-case", "use/a", "-history", "-h"})
	if l.help || l.value("history") != "-h" {
		t.Errorf("fix -history -h: help %v", l.help)
	}
	for _, h := range []string{"-h", "-help", "--help", "--h"} {
		if l := parseCommand("run", []string{"-case", "C", h}); !l.help {
			t.Errorf("run %s: not help", h)
		}
	}
	l = parseCommand("run", []string{"-estimate-only=false", "-run-dir", "out"})
	if l.name != "run" || l.on("estimate-only") || !l.given("estimate-only") {
		t.Errorf("-estimate-only=false: name %q on %v", l.name, l.on("estimate-only"))
	}
	if _, _, err := parseCommand("run", []string{"-allow-live", "-allow-live=false"}).boolean("allow-live"); err == nil {
		t.Error("-allow-live twice: accepted")
	}
	if _, _, err := parseCommand("run", []string{"-max-usd", "1", "--max-usd=2"}).single("max-usd"); err == nil {
		t.Error("-max-usd twice: accepted")
	}
	l = parseCommand("report", []string{"-suite-dir", ".", "Q", "-json"})
	if !slices.Equal(l.pos, []string{"Q", "-json"}) {
		t.Errorf("report positional: %q", l.pos)
	}
	l = parseCommand("mcp-auth", []string{"-out", "/x", "https://mcp.example.test", "-scope", "s"})
	if l.value("scope") != "s" || !slices.Equal(l.pos, []string{"https://mcp.example.test"}) {
		t.Errorf("mcp-auth's flags after the URL: scope %q pos %q", l.value("scope"), l.pos)
	}
	l = parseCommand("mcp-auth", []string{"-out", "/x", "--", "https://mcp.example.test", "-scope", "s"})
	if l.given("scope") {
		t.Error("mcp-auth after --: -scope read as a flag")
	}
	if l := parseCommand("run", []string{"-nope"}); l.err == nil {
		t.Error("an unknown flag parsed")
	}
	if l := parseCommand("run", []string{"-run-dir"}); l.err == nil {
		t.Error("a missing value parsed")
	}
	if l := parseCommand("run", []string{"-keyless=maybe"}); l.err == nil {
		t.Error("a bad bool parsed")
	}
	l = parseCommand("run", []string{"-live-notice", "-x", "-allow-live", "-run-dir", "d"})
	if got := l.without("live-notice"); !slices.Equal(got, []string{"-allow-live", "-run-dir", "d"}) {
		t.Errorf("without -live-notice: %q", got)
	}
}

// TestParseSuite: suite's command is found with or without "--", by its canonical name.
func TestParseSuite(t *testing.T) {
	for _, args := range [][]string{
		{"-config", "F", "-mode", "cases", "report", "Q", "FULL"},
		{"-config", "F", "-mode", "cases", "--", "report", "Q", "FULL"},
	} {
		l := parseSuite(args)
		if l.cmd.name != "report" || !slices.Equal(l.cmd.pos, []string{"Q", "FULL"}) {
			t.Errorf("%q: command %q pos %q", args, l.cmd.name, l.cmd.pos)
		}
	}
	l := parseSuite([]string{"-config", "F", "-mode", "cases", "--", "run", "-run-dir", "Q"})
	if l.cmd.name != "run" || l.cmd.value("run-dir") != "Q" || l.own.value("mode") != "cases" {
		t.Errorf("run: %q %q", l.cmd.name, l.cmd.value("run-dir"))
	}
	// The pillar aliases (experience, preference) never shipped and are gone: no command.
	if l := parseSuite([]string{"-config", "F", "--", "experience", "-run-dir", "Q"}); l.cmd.name == "run" || l.cmd.known {
		t.Errorf("experience: %+v", l.cmd)
	}
	if l := parseSuite([]string{"-config", "F", "-mode", "cases", "--", "test"}); l.cmd.name != "test" || l.cmd.known {
		t.Errorf("test: %+v", l.cmd)
	}
}

// lineOf is a command line's parse: its command, then its arguments.
func lineOf(args []string) cmdLine { return parseCommand(args[0], args[1:]) }

// TestWrapperReadsTheParse: consent, gates, quick and notes read the command line as its command
// does.
func TestWrapperReadsTheParse(t *testing.T) {
	// --min-graded without --fail-on is refused before a legacy separator too.
	if _, _, err := takeFailOn([]string{"suite", "-config", "F", "-mode", "cases", "--min-graded", "99%", "--", "run"}); err == nil {
		t.Error("--min-graded before -- without --fail-on: accepted")
	}
	// A forwarded flag's value is never a global flag.
	g, rest, err := takeGlobalFlags([]string{"experience", "run", "-config", "F", "-run-dir", "--quick"})
	if err != nil || g.quick || !slices.Contains(rest, "--quick") {
		t.Errorf("-run-dir --quick: quick %v rest %q %v", g.quick, rest, err)
	}
	f, rest, err := takeFailOn([]string{"experience", "run", "-config", "F", "-history", "--fail-on", "-run-dir", "out"})
	if err != nil || len(f.thresholds) != 0 || !slices.Contains(rest, "--fail-on") {
		t.Errorf("-history --fail-on: %v %q %v", f.thresholds, rest, err)
	}
	g, _, err = takeGlobalFlags([]string{"experience", "run", "-config", "F", "--quick", "-run-dir", "out"})
	if err != nil || !g.quick {
		t.Errorf("--quick in a flag's place: %v %v", g.quick, err)
	}
	// suite's command, with or without "--", is the command it runs.
	for _, args := range [][]string{
		{"-config", "F", "-mode", "cases", "run", "-run-dir", "out"},
		{"-config", "F", "-mode", "cases", "--", "run", "-run-dir", "out"},
	} {
		o := op{opSuite, args}
		if suiteCommand(o) != "run" {
			t.Errorf("%q: command %q", args, suiteCommand(o))
		}
		if dir, err := failOnDir(o); err != nil || dir != "out" {
			t.Errorf("%q: --fail-on's folder %q %v", args, dir, err)
		}
	}
	// A full run into a quick folder is refused in every spelling of suite's command.
	qd := t.TempDir()
	if err := os.WriteFile(filepath.Join(qd, quickFile), []byte(`{"quick": true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-config", "F", "-mode", "cases", "run", "-run-dir", qd},
		{"-config", "F", "-mode", "cases", "--", "run", "-run-dir", qd},
	} {
		if err := quickRunGuard(op{opSuite, args}, false); err == nil {
			t.Errorf("%q: a full run into a quick folder", args)
		}
	}
	// report's folders are its positional arguments, never a flag's value.
	q, full := t.TempDir(), t.TempDir()
	for _, args := range [][]string{
		{"-config", "F", "-mode", "cases", "report", "-suite-dir", ".", q, full},
		{"-config", "F", "-mode", "cases", "--", "report", "-suite-dir", ".", q, full},
	} {
		if got := reportDirs(op{opSuite, args}); !slices.Equal(got, []string{q, full}) {
			t.Errorf("%q: report reads %q", args, got)
		}
	}
	// -estimate-only=false is a run --fail-on judges.
	failOnOK := newFailOn()
	failOnOK.thresholds = []threshold{{raw: "use.pass_rate:min=80%", metric: "use.pass_rate"}}
	var errb bytes.Buffer
	o := op{opSuite, []string{"-config", "F", "-mode", "cases", "--", "run", "-estimate-only=false", "-run-dir", filepath.Join(t.TempDir(), "new")}}
	if _, _, err := failOnTarget(o, nil, failOnOK, &errb); err != nil {
		t.Errorf("-estimate-only=false: %v", err)
	}
	o = op{opSuite, []string{"-config", "F", "-mode", "cases", "--", "run", "-estimate-only", "-run-dir", "x"}}
	if _, _, err := failOnTarget(o, nil, failOnOK, &errb); err == nil {
		t.Error("-estimate-only: judged")
	}
	// A head-to-head's one order, hidden behind another flag's value, is still that order.
	h2h := newFailOn()
	h2h.thresholds = []threshold{{raw: h2hMetric + ":x:min=50%", metric: h2hMetric, id: "x"}}
	o = op{opSuite, []string{"-config", "F", "-mode", "pick", "--", "pick", "-study", "h2h/x/1", "-history", "-study=open", "-run-dir", "d"}}
	if err := h2h.fits(o); err == nil {
		t.Error("-study h2h/x/1 -history -study=open: one order judged")
	}
	// A sensitive flag's value is redacted whatever it looks like.
	if line := shownLine([]string{"suite", "-mode", "cases", "--", "run", "-harness-key-env", "-sk-pasted-key-value"}); strings.Contains(line, "pasted") {
		t.Errorf("a pasted key starting with -: %s", line)
	}
}

// TestLineEdges: -plan= is no plan (the default cap stands); a refused line names its real
// reason, never sax-check's own flags; --fail-on after a flag's "--" value is still taken.
func TestLineEdges(t *testing.T) {
	if opts, err := suiteBudgetOption(parseCommand("run", []string{"-plan="})); err != nil || len(opts) != 1 {
		t.Errorf("-plan=: %d options, %v (the default cap)", len(opts), err)
	}
	var errb bytes.Buffer
	l := parseCommand("run", []string{"-allow-live", "-live-notice", "C", "-bogus"})
	if code := refuseUnparsed(l, &errb); code != 2 || strings.Contains(errb.String(), "not defined: -live-notice") || !strings.Contains(errb.String(), "-bogus") {
		t.Errorf("refused: %d %s", code, errb.String())
	}
	f, _, err := takeFailOn([]string{"-config", "v.json", "-run-dir", "--", "--fail-on", "use.pass_rate:min=80%"})
	if err != nil || len(f.thresholds) != 1 {
		t.Errorf("-run-dir -- --fail-on: %v %v", f.thresholds, err)
	}
}
