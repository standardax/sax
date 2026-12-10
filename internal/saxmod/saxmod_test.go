package saxmod

import (
	"os"
	"regexp"
	"testing"
)

// TestSaxHasNoDependencies: Released writes only sax's own two go.sum lines, which is the whole
// go.sum only while sax's go.mod requires nothing (the core stays dependency-free).
func TestSaxHasNoDependencies(t *testing.T) {
	b, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?m)^\s*require\b`).Match(b) {
		t.Fatal("sax's go.mod requires a module: Released's go.sum must list its lines too")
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
