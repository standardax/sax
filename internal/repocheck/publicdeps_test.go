package repocheck

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// The public packages a suite's program imports beside sax link no more of sax than they say:
// checks imports no internal package itself (its questions read only the public Record), and
// results, which reads a run folder, links only the run folder's types (rec, verdict and
// runfiles, leaves that link nothing else of sax) whatever sax's implementation needs.
func TestPublicPackagesImportNoInternals(t *testing.T) {
	chdirRoot(t)
	const module = "github.com/standardax/sax"
	list := func(args ...string) []string {
		t.Helper()
		out, err := exec.Command("go", append([]string{"list"}, args...)...).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
		}
		return strings.Fields(strings.NewReplacer("[", " ", "]", " ").Replace(string(out)))
	}
	for _, p := range list("-f", "{{.Imports}}", "./checks") {
		if strings.HasPrefix(p, module+"/internal/") {
			t.Errorf("checks imports %s", p)
		}
	}
	var got []string
	for _, p := range list("-deps", "-f", "{{.ImportPath}}", "./results") {
		if p == module || strings.HasPrefix(p, module+"/") {
			got = append(got, strings.TrimPrefix(p, module+"/"))
		}
	}
	slices.Sort(got)
	if want := []string{"internal/rec", "internal/runfiles", "internal/verdict", "results"}; !slices.Equal(got, want) {
		t.Errorf("results links %v, want %v", got, want)
	}
}
