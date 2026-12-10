package sax

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/suite"
)

func TestWorldFindings(t *testing.T) {
	c := Case{ID: "w", World: World{Repo: "testdata/x", RepoGit: &GitRepo{URL: "u", Ref: "main"},
		Skills: []Skill{{Name: "Bad Name", Dir: "d"}, {Name: "both", Dir: "d", Page: "https://x"}, {Name: "p", Page: "https://x"}, {Name: "none"}}}}
	f := strings.Join(worldFindings(c), "\n")
	for _, want := range []string{"mutually exclusive", "full 40-hex commit", "lowercase letters", `skill "none": Dir is required`,
		`skill "both": page skills were removed: save the page as SKILL.md in a folder of the suite and set Dir`, `skill "p": page skills were removed`} {
		if !strings.Contains(f, want) {
			t.Errorf("findings lack %q:\n%s", want, f)
		}
	}
	if strings.Contains(f, `skill "p": Dir is required`) {
		t.Errorf("a page skill is reported twice:\n%s", f)
	}
	// validate reports them too.
	c.Check = func(t *T, r *Record) {}
	if v := validateSuite(NewSuite(Product{}, Cases(c))); len(v) < 6 {
		t.Errorf("validate: %q", v)
	}
}

// Lowering a case with a page skill to the runner's spec fails with the plain error validate and
// the refusals before a run (worldFindings) give.
func TestPageSkillRefused(t *testing.T) {
	c := Case{ID: "w", Wordings: []Wording{{ID: "plain", Text: "Do it."}}, Check: func(t *T, r *Record) {}, World: World{Skills: []Skill{{Name: "docs", Page: "https://docs.example.com/q"}}}}
	e := NewSuite(Product{}, Cases(c)).lower().Engine
	want := `skill "docs": page skills were removed: save the page as SKILL.md in a folder of the suite and set Dir`
	if _, _, err := e.RunSpec(suite.CaseRef{ID: "w"}, runner.Spec{RunDir: t.TempDir(), SuiteDir: "."}, suite.RunInput{Ctx: context.Background()}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("RunSpec: %v", err)
	}
}

// validate refuses a World.Registries entry the pre-flight can't check, before any run.
func TestRegistriesValidated(t *testing.T) {
	for regs, want := range map[string]string{
		"maven":                 "unknown registry",
		"none,npm":              "stands alone",
		"https://x.example/ $x": "holds a space",
	} {
		c := Case{ID: "x/regs", World: World{Registries: strings.Split(regs, ",")}}
		if f := strings.Join(worldFindings(c), "; "); !strings.Contains(f, "World.Registries") || !strings.Contains(f, want) {
			t.Errorf("%s: %q", regs, f)
		}
	}
	for _, regs := range [][]string{nil, {"none"}, {"npm", "pypi", "https://npm.internal.example/"}} {
		if f := worldFindings(Case{ID: "x/regs", World: World{Registries: regs}}); len(f) > 0 {
			t.Errorf("%q refused: %v", regs, f)
		}
	}
}

// validate refuses a World.Ports entry the proxy can't take, before any run.
func TestWorldPortsChecked(t *testing.T) {
	for _, ports := range [][]int{{53}, {443}, {3128}, {0}, {8443, 8443}} {
		if f := strings.Join(worldFindings(Case{ID: "x/ports", World: World{Ports: ports}}), "; "); !strings.Contains(f, "World.Ports") {
			t.Errorf("%v: %q", ports, f)
		}
	}
	if f := worldFindings(Case{ID: "x/ports", World: World{Ports: []int{8443}}}); len(f) > 0 {
		t.Errorf("8443 refused: %v", f)
	}
}

// A credential's name is the kind of its markers ("[redacted <name>/<part>]"), so it can't be a kind the detectors
// use (format, slot, unrecognized): Workspace.Secrets, judged again from the saved snapshot, would take
// its marker for a slot's and miss a leaked value.
func TestCredentialNamedLikeAMarkerKind(t *testing.T) {
	for _, name := range []string{"format", "slot", "unrecognized"} {
		c := refCase(map[string]string{"key": "ACME_KEY"})
		c.World.Credentials[0].Name = name
		if f := strings.Join(worldFindings(c), "\n"); !strings.Contains(f, "credential "+name+": ") || !strings.Contains(f, "marker") {
			t.Errorf("%s: %q", name, f)
		}
	}
	for _, name := range []string{"slot/x", "a b", "k]"} {
		c := refCase(map[string]string{"key": "ACME_KEY"})
		c.World.Credentials[0].Name = name
		if f := strings.Join(worldFindings(c), "\n"); !strings.Contains(f, fmt.Sprintf("credential %q: letters", name)) {
			t.Errorf("%q: %q", name, f)
		}
	}
	if f := strings.Join(worldFindings(refCase(map[string]string{"a b": "ACME_KEY"})), "\n"); !strings.Contains(f, `part "a b": letters`) {
		t.Errorf("a part with a space: %q", f)
	}
	if f := worldFindings(refCase(map[string]string{"key": "ACME_KEY"})); len(f) > 0 {
		t.Errorf("an ordinary name: %v", f)
	}
}
