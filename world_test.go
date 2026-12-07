package sax

import (
	"strings"
	"testing"
)

func TestWorldFindings(t *testing.T) {
	c := Case{ID: "w", World: World{Repo: "testdata/x", RepoGit: &GitRepo{URL: "u", Ref: "main"},
		Skills: []Skill{{Name: "Bad Name", Dir: "d"}, {Name: "ok", Dir: "d", Page: "https://x"}, {Name: "p", Page: "ftp://x"}}}}
	f := strings.Join(worldFindings(c), "\n")
	for _, want := range []string{"mutually exclusive", "full 40-hex commit", "lowercase letters", "exactly one of Dir and Page", "http or https URL"} {
		if !strings.Contains(f, want) {
			t.Errorf("findings lack %q:\n%s", want, f)
		}
	}
	// validate reports them too.
	c.Check = func(t *T, r *Record) {}
	if v := validateSuite(NewSuite(Product{}, Cases(c))); len(v) < 5 {
		t.Errorf("validate: %q", v)
	}
}
