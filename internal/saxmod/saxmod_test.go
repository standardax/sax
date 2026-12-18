package saxmod

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestSaxDependencies: sax's go.mod requires only the dependencies the owner approved (the
// proxy's brotli and zstd decoders, and the YAML parser under config v2's validation layer);
// Released and sax-check's checkout builds carry them.
func TestSaxDependencies(t *testing.T) {
	b, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	approved := map[string]bool{"github.com/andybalholm/brotli": true, "github.com/klauspost/compress": true, "gopkg.in/yaml.v3": true}
	// Requires must read every requirement sax's go.mod has: what it misses, a build module lacks.
	if n := strings.Count(string(b), "github.com/") + strings.Count(string(b), "gopkg.in/"); len(Requires(b)) != len(approved) || n != len(approved)+1 {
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

// TestCheckout: a module from Checkout, as the blind probe's vendor suite writes it (go.mod and
// go.sum only), builds the commands the sandbox builds there (sax-proxy, sax-mcp-tap), as the
// sandbox builds them: for Linux, GOFLAGS cleared (so -mod=readonly) and no workspace. A build that
// lacks a go.sum line for one of sax's dependencies fails here, not only in the Docker tests.
func TestCheckout(t *testing.T) {
	dir := t.TempDir()
	mod, sum, err := Checkout("example.com/vendorsuite", "../..")
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs("../..")
	if !strings.Contains(string(mod), "replace "+Module+" => "+strconv.Quote(abs)+"\n") || !strings.HasPrefix(string(mod), "module example.com/vendorsuite\n\ngo 1.27\n") {
		t.Errorf("go.mod:\n%s", mod)
	}
	if sum == nil {
		t.Fatal("no go.sum from a checkout that has one")
	}
	os.WriteFile(filepath.Join(dir, "go.mod"), mod, 0o600)
	os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o600)
	for _, name := range []string{"sax-proxy", "sax-mcp-tap"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(t.TempDir(), name), Module+"/cmd/"+name)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off", "GO111MODULE=on")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("building %s in a module from Checkout: %v\n%s", name, err, out)
		}
	}
	// A checkout without a go.sum (no dependencies) gives none, and a missing go line is 1.27.
	bare := t.TempDir()
	os.WriteFile(filepath.Join(bare, "go.mod"), []byte("module "+Module+"\n"), 0o600)
	if mod, sum, err := Checkout("m", bare); err != nil || sum != nil || !strings.Contains(string(mod), "go 1.27\n") {
		t.Errorf("a bare checkout: %v, sum %q, go.mod:\n%s", err, sum, mod)
	}
	if _, _, err := Checkout("m", t.TempDir()); err == nil {
		t.Error("a folder without a go.mod was taken for a checkout")
	}
}
