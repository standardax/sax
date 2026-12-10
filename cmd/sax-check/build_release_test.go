package main

import (
	"archive/zip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/sandbox"
)

// fakeSaxProxy is a file:// module proxy serving a stand-in github.com/standardax/sax@v0.0.1: a
// root package and cmd/sax-proxy, as a released sax's zip holds them. It returns the proxy's URL.
func fakeSaxProxy(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	at := filepath.Join(root, "github.com", "standardax", "sax", "@v")
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	gomod := "module github.com/standardax/sax\n\ngo 1.27\n"
	files := map[string]string{
		"go.mod":                gomod,
		"sax.go":                "package sax\n",
		"cmd/sax-proxy/main.go": "package main\n\nfunc main() {}\n",
	}
	os.WriteFile(filepath.Join(at, "list"), []byte("v0.0.1\n"), 0o644)
	os.WriteFile(filepath.Join(at, "v0.0.1.info"), []byte(`{"Version":"v0.0.1","Time":"2026-01-01T00:00:00Z"}`), 0o644)
	os.WriteFile(filepath.Join(at, "v0.0.1.mod"), []byte(gomod), 0o644)
	f, err := os.Create(filepath.Join(at, "v0.0.1.zip"))
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, err := zw.Create("github.com/standardax/sax@v0.0.1/" + name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return "file://" + filepath.ToSlash(root)
}

// TestReleasedBuildModule: a sax-check installed from a release (go install …@vX.Y.Z) builds its
// proxy from a module requiring that sax, whose go.sum the build needs: from a cold module
// cache through the proxy, then offline from the warm cache, whatever GOFLAGS, GO111MODULE or a
// stale go.sum say. A cache holding another zip than the binary's is refused.
func TestReleasedBuildModule(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	proxyURL := fakeSaxProxy(t)
	cache := t.TempDir()
	t.Cleanup(func() {
		c := exec.Command("go", "clean", "-modcache") // the cache's files are read-only
		c.Env = append(os.Environ(), "GOMODCACHE="+cache)
		c.Run()
	})
	t.Setenv("GOMODCACHE", cache)
	t.Setenv("GOPROXY", proxyURL)
	t.Setenv("GOSUMDB", "off") // the stand-in has no checksum database entry
	for _, k := range []string{"GOPRIVATE", "GONOPROXY", "GONOSUMDB"} {
		t.Setenv(k, "")
	}
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOFLAGS", "-mod=vendor") // a user's: cleared for the build
	t.Setenv("GO111MODULE", "off")
	sum := ""
	prev := releasedSax
	t.Cleanup(func() { releasedSax = prev })
	releasedSax = func() (string, string) { return "v0.0.1", sum }
	ctx := context.Background()

	runDir := t.TempDir()
	// A go.sum an earlier build left is replaced.
	os.MkdirAll(filepath.Join(runDir, ".build"), 0o700)
	os.WriteFile(filepath.Join(runDir, ".build", "go.sum"), []byte("github.com/standardax/sax v0.0.1 h1:stale=\n"), 0o600)
	dir, err := buildModule(ctx, runDir, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	if !strings.Contains(string(mod), "require github.com/standardax/sax v0.0.1") {
		t.Fatalf("go.mod:\n%s", mod)
	}
	gosum, _ := os.ReadFile(filepath.Join(dir, "go.sum"))
	if strings.Contains(string(gosum), "stale") || !strings.Contains(string(gosum), "github.com/standardax/sax v0.0.1/go.mod h1:") {
		t.Fatalf("go.sum:\n%s", gosum)
	}
	// BuildGo itself doesn't set GO111MODULE (internal/sandbox does): only the download is
	// checked under GO111MODULE=off.
	t.Setenv("GO111MODULE", "")
	if _, err := sandbox.BuildGo(ctx, dir, "linux", "amd64", "sax-proxy", nil); err != nil {
		t.Fatalf("the proxy didn't build from the released module: %v", err)
	}
	// Without its go.sum, the build fails as it did before the fix.
	os.Remove(filepath.Join(dir, "go.sum"))
	if _, err := sandbox.BuildGo(ctx, dir, "linux", "amd64", "sax-proxy", nil); err == nil || !strings.Contains(err.Error(), "go.sum") {
		t.Fatalf("a module without go.sum built: %v", err)
	}

	// Offline from the warm cache, with the binary's own sum known (the checksum database isn't
	// asked for it).
	f := strings.Fields(strings.SplitN(string(gosum), "\n", 2)[0])
	sum = f[2]
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "")
	dir, err = buildModule(ctx, t.TempDir(), "", t.TempDir())
	if err != nil {
		t.Fatalf("offline: %v", err)
	}
	if _, err := sandbox.BuildGo(ctx, dir, "linux", "amd64", "sax-proxy", nil); err != nil {
		t.Fatalf("offline build: %v", err)
	}

	// A cache whose zip isn't the binary's is refused.
	sum = "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	if _, err := buildModule(ctx, t.TempDir(), "", t.TempDir()); err == nil || !strings.Contains(err.Error(), "isn't the one this binary was built from") {
		t.Fatalf("a different zip was accepted: %v", err)
	}
}

// A sax-check built from a checkout isn't a released build, though Go stamps it with a
// pseudo-version from the checkout's commit: only a build from the module cache has its zip's sum.
func TestReleasedFrom(t *testing.T) {
	const sum = "h1:abc="
	for _, tc := range []struct {
		name           string
		bi             *debug.BuildInfo
		version, wantS string
	}{
		{"released", &debug.BuildInfo{Main: debug.Module{Path: saxModule, Version: "v0.1.0", Sum: sum}}, "v0.1.0", sum},
		{"a checkout's pseudo-version", &debug.BuildInfo{Main: debug.Module{Path: saxModule, Version: "v0.0.0-20261208155628-27b9d6873b7a"}}, "", ""},
		{"a dirty checkout", &debug.BuildInfo{Main: debug.Module{Path: saxModule, Version: "v0.0.0-20261208155628-27b9d6873b7a+dirty"}}, "", ""},
		{"devel", &debug.BuildInfo{Main: debug.Module{Path: saxModule, Version: "(devel)"}}, "", ""},
		{"another module", &debug.BuildInfo{Main: debug.Module{Path: "example.com/other", Version: "v1.0.0", Sum: sum}}, "", ""},
		{"no build info", nil, "", ""},
	} {
		if v, s := releasedFrom(tc.bi); v != tc.version || s != tc.wantS {
			t.Errorf("%s: %q %q, want %q %q", tc.name, v, s, tc.version, tc.wantS)
		}
	}
}
