package sax

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Regex or Semver whose argument doesn't parse matches nothing: validate reports it, in a
// requirement (which would fail every run) as in a constraint.
func TestValidateReportsInvalidPatterns(t *testing.T) {
	for name, check := range map[string]func(t *T, r *Record){
		"regex require":    func(t *T, r *Record) { t.Require(r.Replies().Text(Regex("(")).Exists()) },
		"regex never":      func(t *T, r *Record) { t.Never(r.Replies().Text(Regex("(")).Exists()) },
		"semver":           func(t *T, r *Record) { t.Require(r.Replies().Text(Semver(">= banana")).Exists()) },
		"reversed Between": func(t *T, r *Record) { t.Require(r.Replies().Text(Chars(Between(10, 5))).Exists()) },
		"Gte of text":      func(t *T, r *Record) { t.Require(r.Replies().Text(Chars(Gte("x"))).Exists()) },
		"empty Word":       func(t *T, r *Record) { t.Require(r.Replies().Text(Word("")).Exists()) },
		"empty OneOf":      func(t *T, r *Record) { t.Require(r.Replies().Text(OneOf()).Exists()) },
		"empty AnyOf":      func(t *T, r *Record) { t.Require(r.Replies().Text(AnyOf()).Exists()) },
		"Not(nil)":         func(t *T, r *Record) { t.Never(r.Replies().Text(Not(nil)).Exists()) },
		"in Has":           func(t *T, r *Record) { t.Never(r.Requests().BodyAll("a").Has(Regex("("))) },
		"under Either": func(t *T, r *Record) {
			t.Require(Either(r.Replies().Exists(), r.Replies().Text(Between(3, 1)).Exists()))
		},
		"negative Amount": func(t *T, r *Record) { t.Require(r.Replies().Text(Amount(5, -1)).Exists()) },
	} {
		c := Case{ID: "v/" + strings.ReplaceAll(name, " ", "-"), Drive: startDrive, Check: check}
		f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c))), "\n")
		if !strings.Contains(f, "a matcher that can't work as written") {
			t.Errorf("%s: findings %q", name, f)
		}
	}
	// A condition's matcher too, not only "no record takes the arm".
	c := Case{ID: "v/cond", Drive: startDrive, Check: func(t *T, r *Record) {
		t.Branch(r.Replies().Text(Regex("(")).Exists(), func(t *T) { t.Require(r.Commands().Exists()) })
		t.Require(r.Replies().Exists())
	}}
	if f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c))), "\n"); !strings.Contains(f, "a condition with a matcher that can't work as written") {
		t.Errorf("a condition: findings %q", f)
	}
	// The marker's words in a user's own text aren't a finding.
	for _, ok := range []Case{
		{ID: "v/ok", Drive: startDrive, Check: func(t *T, r *Record) { t.Require(r.Replies().Text(Regex("^done")).Exists()) }},
		{ID: "v/words", Drive: startDrive, Check: func(t *T, r *Record) { t.Require(r.Replies().Text(Contains("the invalid pattern x")).Exists()) }},
		{ID: "v/lte", Drive: startDrive, Check: func(t *T, r *Record) { t.Require(r.Replies().Text(Chars(Lte(5))).Exists()) }},
	} {
		if f := validateSuite(NewSuite(Product{}, Cases(ok))); len(f) != 0 {
			t.Errorf("%s: %q", ok.ID, f)
		}
	}
}

// A Check or condition that panics on the empty record is reported as a panic, not as "an empty
// assertion".
func TestValidateReportsPanics(t *testing.T) {
	for name, check := range map[string]func(t *T, r *Record){
		"assertion": func(t *T, r *Record) {
			t.Require(Custom("x", func(r *Record) bool { var m map[string]any; return m["a"].(bool) }))
		},
		"condition": func(t *T, r *Record) {
			t.Branch(Custom("c", func(*Record) bool { panic("boom") }), func(t *T) { t.Require(r.Replies().Exists()) })
		},
		"Check": func(t *T, r *Record) { panic("boom") },
	} {
		c := Case{ID: "v/panic", Drive: startDrive, Check: check}
		f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c))), "\n")
		if !strings.Contains(f, "panics on the empty record") || strings.Contains(f, "empty assertion") {
			t.Errorf("%s: findings %q", name, f)
		}
	}
}

// validate -judges applies the empty-record rule to a judged requirement only outside an arm, as
// for code requirements: the empty record may not take the arm.
func TestValidateJudgedInAnArm(t *testing.T) {
	arm := Case{ID: "v/judged-arm", Drive: startDrive, Check: func(t *T, r *Record) {
		t.Branch(r.Commands().Exists(), func(t *T) { t.Require(Judge("The build passed.")) })
	}}
	top := Case{ID: "v/judged-top", Drive: startDrive, Check: func(t *T, r *Record) { t.Require(Judge("The build passed.")) }}
	judges := stubbed(true, "looks fine")
	if f := validateWith(NewSuite(Product{}, Cases(arm), Verdicts(Decide, Decide)), judges).findings; strings.Contains(strings.Join(f, "\n"), "passes the empty record") {
		t.Errorf("a judged requirement in an arm: %q", f)
	}
	if f := validateWith(NewSuite(Product{}, Cases(top), Verdicts(Decide, Decide)), judges).findings; !strings.Contains(strings.Join(f, "\n"), "passes the empty record") {
		t.Errorf("a judged requirement outside any arm: %q", f)
	}
}

// "No command failed" can be shown to break: a synthesized command exits with a code
// Not(Eq(0)) matches, not with the string Not's own example picks.
func TestValidateSynthesizesAnExitCode(t *testing.T) {
	for _, m := range []Matcher{Not(Eq(0)), Gte(1), OneOf(2, 3), Not(OneOf(0, 1))} {
		c := Case{ID: "v/exit", Drive: startDrive, Check: func(t *T, r *Record) { t.Never(r.Commands().Exit(m).Exists()) }}
		if f := validateSuite(NewSuite(Product{}, Cases(c))); len(f) != 0 {
			t.Errorf("%s: %q", describeM(m), f)
		}
	}
}

// Synthesis never allocates an array to reach a huge index, in an existing array as in a new one.
func TestSetPathBoundsIndexes(t *testing.T) {
	for _, root := range []any{nil, []any{"a"}} {
		out := setPath(root, "2000000000", "x")
		if arr, ok := out.([]any); ok && len(arr) > maxSynthIndex {
			t.Errorf("root %v: an array of %d", root, len(arr))
		}
	}
	if out, _ := setPath([]any{"a"}, "2", "x").([]any); len(out) != 3 || out[2] != "x" {
		t.Errorf("a small index: %v", out)
	}
}

// A matcher's example that the matcher itself doesn't accept isn't used: Address(Contains("@"))
// synthesizes an address, and a MatchFunc whose example its function refuses gives none.
func TestExamplesMatchTheirMatcher(t *testing.T) {
	for _, m := range []Matcher{Address(Contains("@")), Address(Suffix("@mail.example")), Address(Eq("a@b.dev"))} {
		ex, ok := m.Example()
		if !ok || !m.Match(ex) {
			t.Errorf("%s: example %v, %v", describeM(m), ex, ok)
		}
	}
	if ex, ok := MatchFunc("even", func(v any) bool { f, _ := v.(float64); return int(f)%2 == 0 }, 3).Example(); ok {
		t.Errorf("a refused example kept: %v", ex)
	}
}

// A relative World.Repo is read from the suite's directory (-suite-dir), not the working
// directory, as a run reads it.
func TestRepoReadFromTheSuiteDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "repo", "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "v/repo", Drive: startDrive, World: World{Repo: "repo"}, Check: func(t *T, r *Record) { t.Require(r.Workspace().Files("README.md").Exists()) }}
	t.Chdir(t.TempDir())
	if f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c)).at(dir)), "\n"); !strings.Contains(f, "holds on an empty record") {
		t.Errorf("the repo wasn't read from the suite's directory: %q", f)
	}
}

// A requirement inside an Otherwise arm must not hold on every record that takes the arm: the
// empty record takes it here, and Commands().None() holds there.
func TestOtherwiseRequirementsAreCheckedForVacuity(t *testing.T) {
	api := Host("api.example.com")
	vacuous := Case{ID: "v/otherwise", Drive: startDrive, Wordings: []Wording{{ID: "w", Text: "x"}},
		Check: func(t *T, r *Record) {
			t.Switch(
				When(r.Requests().To(api.Path("/a")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Commands().Exactly(0)) }),
			)
		}}
	f := strings.Join(validateWith(NewSuite(Product{}, Cases(vacuous)), nil).findings, "\n")
	if !strings.Contains(f, "proves nothing") || !strings.Contains(f, "Otherwise") {
		t.Fatalf("no finding for the vacuous requirement under Otherwise:\n%s", f)
	}

	// A requirement under Otherwise that fails on the record taking it is fine.
	fine := vacuous
	fine.ID = "v/otherwise-fine"
	fine.Check = func(t *T, r *Record) {
		t.Switch(
			When(r.Requests().To(api.Path("/a")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
			Otherwise(func(t *T) { t.Require(r.Requests().To(api.Path("/c")).Exists()) }),
		)
	}
	if f := validateWith(NewSuite(Product{}, Cases(fine)), nil).findings; len(f) > 0 {
		t.Fatalf("findings for a sound Otherwise: %q", f)
	}

	// Under a Branch the empty record doesn't take, the record is built from the Branch's condition.
	nested := vacuous
	nested.ID = "v/otherwise-nested"
	nested.Check = func(t *T, r *Record) {
		t.Branch(r.Requests().To(api.Path("/a")).Exists(), func(t *T) {
			t.Switch(
				When(r.Requests().To(api.Path("/x")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Commands().Exactly(0)) }),
			)
		})
	}
	f = strings.Join(validateWith(NewSuite(Product{}, Cases(nested)), nil).findings, "\n")
	if !strings.Contains(f, "takes Otherwise") {
		t.Fatalf("no finding for the vacuous requirement under a nested Otherwise:\n%s", f)
	}
}

// Validate reports a negative or non-finite spend limit as a finding.
func TestValidateRefusesInvalidLimits(t *testing.T) {
	nan := math.NaN()
	c := Case{ID: "l/c", Wordings: []Wording{{ID: "w", Text: "x"}}, Limits: Limits{USD: nan}, Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	for _, opt := range []Option{Budget(-1), Budget(nan), VendorBudget(math.Inf(1))} {
		f := strings.Join(validateWith(NewSuite(Product{}, Cases(c), opt), nil).findings, "\n")
		if !strings.Contains(f, "a spend limit is zero (none) or more dollars") || !strings.Contains(f, "l/c: Limits.USD") {
			t.Errorf("findings:\n%s", f)
		}
	}
}
