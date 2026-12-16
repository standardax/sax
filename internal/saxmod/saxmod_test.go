package saxmod

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestSaxDependencies: sax's go.mod requires only the dependencies the owner approved (the
// proxy's brotli and zstd decoders); Released and sax-check's checkout builds carry them.
func TestSaxDependencies(t *testing.T) {
	b, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	approved := map[string]bool{"github.com/andybalholm/brotli": true, "github.com/klauspost/compress": true}
	// Requires must read every requirement sax's go.mod has: what it misses, a build module lacks.
	if n := strings.Count(string(b), "github.com/"); len(Requires(b)) != len(approved) || n != len(approved)+1 {
		t.Errorf("Requires read %q from a go.mod naming %d modules", Requires(b), n)
	}
	for _, r := range Requires(b) {
		if path, _, _ := strings.Cut(r, " "); !approved[path] {
			t.Errorf("sax's go.mod requires %s, which isn't an approved dependency (CONTRIBUTING.md)", r)
		}
	}
}

func TestRequires(t *testing.T) {
	mod := "module m\n\ngo 1.27\n\nrequire a.test/one v1.0.0\nrequire (\n\tb.test/two v0.2.0 // indirect\n\tc.test/three v3.0.0\n)\n"
	got := Requires([]byte(mod))
	if want := []string{"a.test/one v1.0.0", "b.test/two v0.2.0", "c.test/three v3.0.0"}; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if r := IndirectRequires(got[:1]); r != "\nrequire (\n\ta.test/one v1.0.0 // indirect\n)\n" || IndirectRequires(nil) != "" {
		t.Errorf("IndirectRequires %q", r)
	}
}

func TestGoDirective(t *testing.T) {
	if got := goDirective([]byte("module m\n\ngo 1.28\n")); got != "1.28" {
		t.Errorf("got %q", got)
	}
	if got := lookup([]string{"A=1", "GONOSUMDB=x", "GONOSUMDB=y"}, "GONOSUMDB"); got != "y" {
		t.Errorf("lookup %q", got)
	}
}
