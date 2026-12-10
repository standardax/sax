package srcscan

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// markerLine is the line of the fixture holding "// <marker>".
func markerLine(t *testing.T, file, marker string) int {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		if strings.HasSuffix(strings.TrimSpace(sc.Text()), "// "+marker) {
			return n
		}
	}
	t.Fatalf("no marker %s in %s", marker, file)
	return 0
}

func TestAnalyzerReportsForbiddenUses(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "analyze", "bad")
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := p.Analyze()
	file := filepath.Join(dir, "suite.go")
	want := []struct{ marker, role, what string }{
		{"CLOCK", "Check of use/bad", "reads the clock (time.Now), reached from"},
		{"CLOCK-METHOD", "Check of use/bad", "reads the clock (time.Since), reached from Check of use/bad via elapsed;"},
		{"RAND-HELPER", "Check of use/bad", "uses randomness (rand.Intn), reached from Check of use/bad and Drive of use/factory via pick;"},
		{"FS", "Check of use/bad", "touches the host filesystem (os.ReadFile), reached from Check of use/bad via readConfig;"},
		{"CRYPTO", "Check of use/bad", "uses randomness (crand.Read)"},
		{"GOROUTINE", "Check of use/bad", "starts a goroutine"},
		{"NET", "Check of use/bad", "uses the network (net.Dial)"},
		{"ENV-DRIVE", "Drive of use/bad", "reads the environment (os.Getenv)"},
		{"CLOCK-VAR", "Drive of use/bad", "reads the clock (time.Now), reached from Drive of use/bad via tick;"},
		{"HTTP-FACTORY", "Check of use/factory", "uses the network (http.Get), reached from Check of use/factory via checkWith;"},
		{"CLOCK-BASELINE", `baseline "clock"`, "reads the clock (time.Now)"},
		{"CLOCK-INIT", "Check of use/bad", "reads the clock (time.Now), reached from Check of use/bad via started;"},
		{"CLOCK-COMPOSITE", "Check of use/bad", "reads the clock (time.Now), reached from Check of use/bad via stamps;"},
		{"EXIT", "Check of use/bad", "ends the process (os.Exit)"},
		{"LOG-FATAL", "Check of use/bad", "ends the process (log.Fatalf)"},
		{"GOEXIT", "Check of use/bad", "ends the process (runtime.Goexit)"},
	}
	for _, w := range want {
		at := fmt.Sprintf("suite.go:%d: ", markerLine(t, file, w.marker))
		found := false
		for _, f := range a.Findings {
			if strings.HasPrefix(f, at) && strings.Contains(f, w.role) && strings.Contains(f, w.what) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no finding at %s for %s %s in:\n%s", w.marker, at, w.role, w.what, strings.Join(a.Findings, "\n"))
		}
	}
	// rand.Intn in pick is reached from both cases' code (Drive of use/factory loops on pick()).
	for _, f := range a.Findings {
		if strings.Contains(f, "rand.Intn") && !(strings.Contains(f, "Check of use/bad") && strings.Contains(f, "Drive of use/factory")) {
			t.Errorf("pick's finding should name both roots: %s", f)
		}
	}
	// Exempt: Reset, Grade and Cleanup; constants and parsing helpers of net and net/http.
	for _, f := range a.Findings {
		for _, bad := range []string{"GRADE_ONLY", "RESET_ONLY", "cleanup.json", "http.StatusOK", "SplitHostPort"} {
			if strings.Contains(f, bad) {
				t.Errorf("reported an exempt use: %s", f)
			}
		}
	}
	if len(a.Findings) != len(want) {
		t.Errorf("want %d findings, got %d:\n%s", len(want), len(a.Findings), strings.Join(a.Findings, "\n"))
	}

	// Warnings: an assertion under an if on the record, and a helper that asserts under a switch;
	// not the loop over a package-level list, and not Branch.
	if len(a.Warnings) != 4 {
		t.Fatalf("want 4 warnings, got %d:\n%s", len(a.Warnings), strings.Join(a.Warnings, "\n"))
	}
	ifAt := fmt.Sprintf("suite.go:%d: t.Require inside the if", markerLine(t, file, "WARN-IF"))
	helperAt := fmt.Sprintf("suite.go:%d: asserts, which asserts, inside the switch", markerLine(t, file, "WARN-HELPER"))
	mvAt := fmt.Sprintf("suite.go:%d: ", markerLine(t, file, "WARN-METHOD-VALUE"))
	copyAt := fmt.Sprintf("suite.go:%d: ", markerLine(t, file, "WARN-COPY"))
	for _, want := range []string{ifAt, helperAt, mvAt, copyAt} {
		ok := false
		for _, w := range a.Warnings {
			if strings.HasPrefix(w, want) && strings.Contains(w, "use t.Branch") {
				ok = true
			}
		}
		if !ok {
			t.Errorf("no warning %q in:\n%s", want, strings.Join(a.Warnings, "\n"))
		}
	}
}

func TestAnalyzerExemptsResetGradeCleanup(t *testing.T) {
	p, err := Load(filepath.Join("..", "..", "testdata", "analyze", "clean"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.cases) != 1 || p.cases[0].id != "use/clean" {
		t.Fatalf("cases: %+v", p.cases)
	}
	if a := p.Analyze(); !a.Empty() {
		t.Errorf("findings %q, warnings %q", a.Findings, a.Warnings)
	}
}

func TestAnalyzerDriveBranchesAndHash(t *testing.T) {
	p, err := Load(filepath.Join("..", "..", "testdata", "analyze", "bad"))
	if err != nil {
		t.Fatal(err)
	}
	f := p.CaseByID("use/factory")
	if f == nil {
		t.Fatal("no use/factory")
	}
	if b := p.DriveBranches(f); len(b) != 1 || !strings.HasPrefix(b[0], "suite.go:") {
		t.Errorf("drive branches: %v", b)
	}
	if b := p.DriveBranches(p.CaseByID("use/bad")); len(b) != 0 {
		t.Errorf("use/bad's Drive doesn't branch: %v", b)
	}
	h1 := p.SourceHash(f)
	if h1 != p.SourceHash(f) || h1 == p.SourceHash(p.CaseByID("use/bad")) {
		t.Error("source hashes should be stable and differ by case")
	}
}

// The analyzer finds nothing in the example suites.
func TestAnalyzerOnExamples(t *testing.T) {
	for _, s := range []string{"notes", "quote", "fix", "integration", "persona"} {
		dir := filepath.Join("..", "..", "examples", s)
		p, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.cases) == 0 {
			t.Errorf("%s: no cases found", s)
		}
		if a := p.Analyze(); !a.Empty() {
			t.Errorf("%s: findings %q, warnings %q", s, a.Findings, a.Warnings)
		}
	}
}

// A suite built from config in a loop, with Drive and Check closures over each check, is
// analyzed and passes: no findings, no warnings. Loops and ifs over what a closure captured from
// the code that built the case are fixed for the case; an assignment to a Drive field of a type
// that isn't sax.Case isn't a case.
func TestAnalyzerConfigSuite(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "analyze", "config")
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var lits, drives, grades int
	for _, c := range p.cases {
		switch {
		case c.lit != nil:
			lits++
		case c.drive != nil:
			drives++
		case c.grade != nil:
			grades++
		}
		if c.id != "" {
			t.Errorf("a config-built case has a constant ID: %q", c.id)
		}
	}
	if lits != 1 || drives != 1 || grades != 1 {
		t.Fatalf("cases: %d literals, %d Drive and %d Grade assignments, want 1 each (ticker.Drive isn't a case's)", lits, drives, grades)
	}
	if a := p.Analyze(); !a.Empty() {
		t.Errorf("findings %q, warnings %q", a.Findings, a.Warnings)
	}
	if f, w, _ := Determinism(dir); len(f)+len(w) != 0 {
		t.Errorf("validate's checks: findings %q, warnings %q", f, w)
	}
}

// What the config exemption doesn't cover: a captured variable a closure assigns, and a
// condition on the record, still warn.
func TestAnalyzerCapturedButAssignedWarns(t *testing.T) {
	dir := t.TempDir()
	src := `package x

import "github.com/standardax/sax"

func Cases(names []string) []sax.Case {
	var out []sax.Case
	for _, n := range names {
		chosen := ""
		out = append(out, sax.Case{
			ID:    "x/" + n,
			Drive: func(d *sax.Driver) { chosen = d.Start().Text() },
			Check: func(t *sax.T, r *sax.Record) {
				if chosen != "" { // WARN-ASSIGNED
					t.Require(sax.Judge("a"))
				}
				if n != "" {
					t.Require(sax.Judge("b"))
				}
				if r.Requests().Len() > 0 { // WARN-RECORD
					t.Require(sax.Judge("c"))
				}
			},
		})
	}
	return out
}
`
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := p.Analyze()
	if len(a.Findings) != 0 || len(a.Warnings) != 2 {
		t.Fatalf("findings %q, warnings %q", a.Findings, a.Warnings)
	}
	for i, m := range []string{"WARN-ASSIGNED", "WARN-RECORD"} {
		at := fmt.Sprintf("x.go:%d: t.Require inside the if at x.go:%d", markerLine(t, filepath.Join(dir, "x.go"), m)+1, markerLine(t, filepath.Join(dir, "x.go"), m))
		if !strings.HasPrefix(a.Warnings[i], at) {
			t.Errorf("warning %d: %q, want %s…", i, a.Warnings[i], at)
		}
	}
}

// Inside a Check literal, variables defined only from what it captured from the loader are fixed
// for the case too: range variables over a captured list, := and var from them, a type switch's
// variable. An if, a switch (with or without a tag) and a type switch on them pass, as an if on the
// captured value itself does (a switch on a rubric's name). The same forms on
// the record, on a variable assigned again, or on one redeclared from the record still warn.
func TestAnalyzerSwitchOverCapturedValues(t *testing.T) {
	dir := t.TempDir()
	src := `package x

import "github.com/standardax/sax"

type crit struct{ name, text string }

func Cases(crits []crit, code bool) []sax.Case {
	return []sax.Case{{
		ID: "x",
		Check: func(t *sax.T, r *sax.Record) {
			for i, cr := range crits {
				name, text := cr.name, cr.text
				var kind any = cr
				switch {
				case name == "docs-read" && code:
					t.Run(name, func(t *sax.T) { t.Require(sax.Judge(text).Advises()) })
				default:
					t.Run(name, func(t *sax.T) { t.Require(sax.Judge(text)) })
				}
				switch cr.name {
				case "builds":
					t.Require(r.Graded("build").Passed())
				}
				switch k := kind.(type) {
				case crit:
					t.Require(sax.Judge(k.text))
					if k.name == "builds" { // the type switch's variable, read in a condition
						t.Require(r.Graded("build").Passed())
					}
				}
				if i == 0 {
					t.Require(sax.Judge("first"))
				}
			}
			if code {
				t.Require(sax.Judge("code"))
			}
		},
	}}
}

func Warns(crits []crit) []sax.Case {
	return []sax.Case{{
		ID: "y",
		Check: func(t *sax.T, r *sax.Record) {
			n := r.Requests().Len()
			switch { // WARN-RECORD
			case n > 0:
				t.Require(sax.Judge("a"))
			}
			for _, cr := range crits {
				name := cr.name
				name = r.RunID()
				switch name { // WARN-ASSIGNED
				case "x":
					t.Require(sax.Judge("b"))
				}
				text := cr.text
				text, ok := r.Turn(text).Reply(), true
				if ok && text != "" { // WARN-REDECLARED
					t.Require(sax.Judge("c"))
				}
			}
			var v any = r.Replies()
			switch v.(type) { // WARN-TYPE
			case nil:
				t.Require(sax.Judge("d"))
			}
		},
	}}
}
`
	file := filepath.Join(dir, "x.go")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := p.Analyze()
	if len(a.Findings) != 0 || len(a.Warnings) != 4 {
		t.Fatalf("findings %q, warnings %q", a.Findings, a.Warnings)
	}
	got := strings.Join(a.Warnings, "\n")
	for _, m := range []string{"WARN-RECORD", "WARN-ASSIGNED", "WARN-REDECLARED", "WARN-TYPE"} {
		line := markerLine(t, file, m)
		kind := "switch"
		if m == "WARN-REDECLARED" {
			kind = "if"
		}
		if want := fmt.Sprintf("inside the %s at x.go:%d,", kind, line); !strings.Contains(got, want) {
			t.Errorf("no warning %q in\n%s", want, got)
		}
	}
}

// The analyzer reads through dot imports and package variables that alias a function, flags
// goroutines started by a method (WaitGroup.Go), and covers the clock in context deadlines, the
// host (time.Local, runtime, fmt.Scan, flag), os.OpenRoot and httptest servers. Constants and
// pure helpers of the same packages stay allowed.
func TestAnalyzerHarderCases(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "analyze", "more")
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := p.Analyze()
	file := filepath.Join(dir, "suite.go")
	want := []struct{ marker, what string }{
		{"DOT", "reads the clock (Now, dot-imported from time)"},
		{"ALIAS", "reads the clock (time.Now), reached from Check of use/more via later → clock;"},
		{"WG-GO", "starts a goroutine (wg.Go)"},
		{"CTX", "reads the clock (context.WithTimeout)"},
		{"ROOT", "touches the host filesystem (os.OpenRoot)"},
		{"LOCAL", "reads the host (time.Local)"},
		{"RUNTIME", "reads the host (runtime.NumCPU)"},
		{"SCAN", "reads the host (fmt.Scanln)"},
		{"FLAG", "reads the host (flag.Args)"},
		{"HTTPTEST", "uses the network (httptest.NewServer)"},
	}
	for _, w := range want {
		line := markerLine(t, file, w.marker)
		if w.marker == "ALIAS" {
			line = markerLine(t, file, "ALIAS-AT")
		}
		at := fmt.Sprintf("suite.go:%d: ", line)
		found := false
		for _, f := range a.Findings {
			if strings.HasPrefix(f, at) && strings.Contains(f, w.what) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no finding at %s %q in:\n%s", w.marker, at, w.what, strings.Join(a.Findings, "\n"))
		}
	}
	if len(a.Findings) != len(want) {
		t.Errorf("want %d findings, got %d:\n%s", len(want), len(a.Findings), strings.Join(a.Findings, "\n"))
	}
}
