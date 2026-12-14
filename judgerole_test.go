package sax

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// A case's JudgedRole makes its judged assertions decide or advise over the suite's Verdicts, and
// verdict.json says whose setting gave each assertion its role; an assertion's own role still
// wins, and the suite's baselines keep the suite's.
func TestCaseJudgedRole(t *testing.T) {
	baseline := Baseline("tone", func(t *T, r *Record) { t.Require(Judge("The reply is polite.")) })
	check := func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("The reply explains the substitution."))
		t.Require(Judge("The reply names the total.").Advises())
	}
	r := replyRecord()
	r.judge = stubbed(false, "not met")
	byDesc := func(v verdict.Run) map[string]verdict.Assertion {
		m := map[string]verdict.Assertion{}
		for _, a := range v.Assertions {
			m[a.Description] = a
		}
		return m
	}

	// The suite's judges advise; this case's decide.
	c := Case{ID: "roles/case-decides", JudgedRole: Decide, Check: check}
	s := NewSuite(Product{}, Cases(c), Verdicts(Decide, Advise), baseline)
	v := judgeCase(r, c, s)
	as := byDesc(v)
	if a := as["The reply explains the substitution."]; a.Role != verdict.RoleDecides || a.RoleBy != verdict.RoleByCase {
		t.Errorf("the case's judged assertion: %+v", a)
	}
	if a := as["The reply names the total."]; a.Role != verdict.RoleAdvises || a.RoleBy != verdict.RoleByAssertion {
		t.Errorf("an assertion's own role: %+v", a)
	}
	if a := as["The reply is polite."]; a.Role != verdict.RoleAdvises || a.RoleBy != verdict.RoleBySuite {
		t.Errorf("the baseline's judged assertion: %+v", a)
	}
	if a := v.Assertions[0]; a.Source != verdict.SourceCode || a.Role != verdict.RoleDecides || a.RoleBy != verdict.RoleBySuite {
		t.Errorf("a code assertion: %+v", a)
	}
	if v.Passed() {
		t.Error("the case's deciding judge failed and the run passed")
	}
	if !hasDecidingJudges(c, s) {
		t.Error("hasDecidingJudges: false for the case's deciding judge")
	}

	// The suite's judges decide; this case's advise.
	c = Case{ID: "roles/case-advises", JudgedRole: Advise, Check: check}
	s = NewSuite(Product{}, Cases(c), Verdicts(Decide, Decide), baseline)
	v = judgeCase(r, c, s)
	as = byDesc(v)
	if a := as["The reply explains the substitution."]; a.Role != verdict.RoleAdvises || a.RoleBy != verdict.RoleByCase {
		t.Errorf("the case's advising judge: %+v", a)
	}
	if a := as["The reply is polite."]; a.Role != verdict.RoleDecides || a.RoleBy != verdict.RoleBySuite {
		t.Errorf("the baseline keeps deciding: %+v", a)
	}
	if !hasDecidingJudges(c, s) {
		t.Error("hasDecidingJudges: the baseline's deciding judge is still there")
	}
	s = NewSuite(Product{}, Cases(c), Verdicts(Decide, Decide))
	if hasDecidingJudges(c, s) {
		t.Error("hasDecidingJudges: true for a case whose judges all advise")
	}

	// No setting anywhere: sax's default, decides.
	c = Case{ID: "roles/default", Check: check}
	v = judgeCase(r, c, NewSuite(Product{}, Cases(c)))
	if a := byDesc(v)["The reply explains the substitution."]; a.Role != verdict.RoleDecides || a.RoleBy != verdict.RoleByDefault {
		t.Errorf("the default: %+v", a)
	}

	// A panic decides whatever the settings, and no setting gave it that role.
	c = Case{ID: "roles/panic", JudgedRole: Advise, Check: func(t *T, r *Record) {
		t.Require(Custom("explodes", func(*Record) bool { panic("boom") }))
		t.Require(r.Replies().Exists())
	}}
	v = judgeCase(r, c, NewSuite(Product{}, Cases(c), Verdicts(Advise, Advise)))
	if a := v.Assertions[0]; a.Role != verdict.RoleDecides || a.RoleBy != "" {
		t.Errorf("a panic: %+v", a)
	}
}

// A case whose judged checks advise by its own setting, with metrics and no deciding check,
// measures: its runs aren't incomplete, and validate doesn't call its Check one that decides
// nothing.
func TestCaseJudgedAdviseMeasures(t *testing.T) {
	c := Case{ID: "roles/measure", JudgedRole: Advise, Drive: func(d *Driver) { d.Start() }, Wordings: []Wording{{ID: "w", Text: "x"}},
		Check: func(t *T, r *Record) {
			t.Metric("replies", float64(len(r.Replies().All())))
			t.Require(Judge("The reply is polite."))
		}}
	s := NewSuite(Product{Name: "P"}, Cases(c), Verdicts(Advise, Decide))
	r := replyRecord()
	r.judge = stubbed(true, "polite")
	if v := judgeCase(r, c, s); v.Incomplete != "" {
		t.Fatalf("incomplete: %s", v.Incomplete)
	}
}

// validate: a suite with judged assertions needs Verdicts unless every case with them sets its
// JudgedRole; a baseline's judged assertions always need the suite's; an out-of-range JudgedRole
// is a finding.
func TestValidateCaseJudgedRole(t *testing.T) {
	mk := func(id string, role Role) Case {
		return Case{ID: id, JudgedRole: role, Drive: func(d *Driver) { d.Start() }, Wordings: []Wording{{ID: "w", Text: "x"}},
			Check: func(t *T, r *Record) {
				t.Require(r.Replies().Exists())
				t.Require(Judge("The reply is polite."))
			}}
	}
	findings := func(s *Suite) string { return strings.Join(validateSuite(s), "\n") }
	const want = "doesn't say whether they decide"
	if f := findings(NewSuite(Product{Name: "P"}, Cases(mk("a", Decide), mk("b", Advise)))); strings.Contains(f, want) {
		t.Errorf("every case sets its JudgedRole:\n%s", f)
	}
	if f := findings(NewSuite(Product{Name: "P"}, Cases(mk("a", Decide), mk("b", 0)))); !strings.Contains(f, want) || !strings.Contains(f, "(b;") {
		t.Errorf("case b sets none:\n%s", f)
	}
	base := Baseline("tone", func(t *T, r *Record) { t.Require(Judge("The reply is polite.")) })
	if f := findings(NewSuite(Product{Name: "P"}, Cases(mk("a", Decide)), base)); !strings.Contains(f, want) {
		t.Errorf("a judged baseline without Verdicts:\n%s", f)
	}
	if f := findings(NewSuite(Product{Name: "P"}, Cases(mk("a", Role(9))), Verdicts(Decide, Advise))); !strings.Contains(f, "a: JudgedRole is 9") {
		t.Errorf("an out-of-range JudgedRole:\n%s", f)
	}
}

// sax judge refuses a case whose judge decides by the case's own setting when the judge's key isn't
// set, as it does for the suite's; a case whose judges advise by its setting is judged without it.
func TestCaseJudgedRoleNeedsTheJudge(t *testing.T) {
	dir := t.TempDir()
	b, _ := json.Marshal(quoteRecord("s3cr3t-value-xyz").r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("The reply states a total."))
	}
	t.Setenv("OPENAI_API_KEY", "")
	o := judgeOptions{SuiteDir: t.TempDir()}
	c := Case{ID: "use/judged", JudgedRole: Decide, Check: check}
	s := NewSuite(Product{Name: "X"}, Cases(c), Verdicts(Decide, Advise), JudgeWith("openai-decisions", ""))
	if _, _, err := judgeRun(s.lower(), c.ID, dir, o); err == nil || !strings.Contains(err.Error(), "the judge's key variable OPENAI_API_KEY is not set") {
		t.Fatalf("a case-level deciding judge without its key: %v", err)
	}
	c = Case{ID: "use/judged", JudgedRole: Advise, Check: check}
	s = NewSuite(Product{Name: "X"}, Cases(c), Verdicts(Decide, Decide), JudgeWith("openai-decisions", ""))
	v, _, err := judgeRun(s.lower(), c.ID, dir, o)
	if err != nil {
		t.Fatal(err)
	}
	if a := v.Assertions[1]; !a.NotJudged || a.Role != verdict.RoleAdvises || a.RoleBy != verdict.RoleByCase {
		t.Fatalf("an advising judge without its key: %+v", a)
	}
}
