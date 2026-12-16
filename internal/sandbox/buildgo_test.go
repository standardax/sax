package sandbox

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The user's GOFLAGS and go.work don't reach BuildGo's build.
func TestBuildGoIgnoresGOFLAGS(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	cache := t.TempDir()
	old := buildCacheRoot
	buildCacheRoot = func() string { return cache }
	t.Cleanup(func() { buildCacheRoot = old })
	t.Setenv("GOFLAGS", "-not-a-flag")
	t.Setenv("GOWORK", "/nonexistent/go.work")
	if _, err := BuildGo(context.Background(), "../..", runtime.GOOS, runtime.GOARCH, "sax-mcp-tap", nil); err != nil {
		t.Fatal(err)
	}
}

// The Modal backend builds sax-proxy from its own folder: in a development checkout its go.mod
// requires the unreleased sax v0.0.0, and the go.work beside it builds against the checkout. That
// go.work is used, whatever the user's GOWORK says (as the backend's own build does).
func TestBuildGoFromAModuleWithItsOwnWorkspace(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	cache := t.TempDir()
	old := buildCacheRoot
	buildCacheRoot = func() string { return cache }
	t.Cleanup(func() { buildCacheRoot = old })
	t.Setenv("GOWORK", "off")
	// Go adds a sum the workspace lacks to go.work.sum without failing: the committed one must
	// already hold every line the build needs.
	before, err := os.ReadFile("../../backends/modal/go.work.sum")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BuildGo(context.Background(), "../../backends/modal", "linux", "amd64", "sax-proxy", []string{"-trimpath"}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile("../../backends/modal/go.work.sum"); !bytes.Equal(before, after) {
		t.Errorf("building sax-proxy through backends/modal's go.work added to its go.work.sum (commit the lines):\n%s", after)
	}
}

// The binaries the sandbox builds for the containers carry no host path.
func TestBuildLinuxTrimsPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	cache := t.TempDir()
	old := buildCacheRoot
	buildCacheRoot = func() string { return cache }
	t.Cleanup(func() { buildCacheRoot = old })
	scriptDocker(t, "echo arm64")
	bin, err := buildLinux(context.Background(), "../..", "sax-mcp-tap")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs("../..")
	if bytes.Contains(b, []byte(abs)) {
		t.Errorf("the binary names %s", abs)
	}
}
