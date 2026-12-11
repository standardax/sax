package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/standardax/sax/internal/prebuilt"
)

// A release build carries its Linux helpers: the sandbox uses them, for both helpers and both
// architectures, and never runs go, so a machine without Go runs agents.
func TestBuildLinuxForUsesTheCarriedHelper(t *testing.T) {
	fsys := fstest.MapFS{}
	var sums strings.Builder
	bodies := map[string][]byte{}
	for _, name := range []string{"sax-proxy", "sax-mcp-tap"} {
		for _, arch := range []string{"amd64", "arm64"} {
			file := name + "-linux-" + arch
			body := []byte("\x7fELF carried " + file)
			gz, err := prebuilt.Gzip(body)
			if err != nil {
				t.Fatal(err)
			}
			h := sha256.Sum256(body)
			fsys[file+".gz"] = &fstest.MapFile{Data: gz}
			sums.WriteString(hex.EncodeToString(h[:]) + "  " + file + "\n")
			bodies[file] = body
		}
	}
	fsys["SHA256SUMS"] = &fstest.MapFile{Data: []byte(sums.String())}
	defer prebuilt.Use(fsys)()
	cache := t.TempDir()
	old := buildCacheRoot
	buildCacheRoot = func() string { return cache }
	t.Cleanup(func() { buildCacheRoot = old })
	t.Setenv("PATH", "") // no go to run
	for file, body := range bodies {
		name, arch, _ := strings.Cut(file, "-linux-")
		bin, err := BuildLinuxFor(context.Background(), t.TempDir(), arch, name)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if got, _ := os.ReadFile(bin); !bytes.Equal(got, body) {
			t.Errorf("%s: not the carried helper: %q", file, got)
		}
		if !strings.HasPrefix(bin, cache) {
			t.Errorf("%s: outside the build cache: %s", file, bin)
		}
	}
}

// A carried helper that doesn't match its sum fails the build: sax never falls back to building
// another (or running a tampered one).
func TestBuildLinuxForRefusesABrokenCarriedHelper(t *testing.T) {
	gz, err := prebuilt.Gzip([]byte("tampered"))
	if err != nil {
		t.Fatal(err)
	}
	defer prebuilt.Use(fstest.MapFS{
		"sax-proxy-linux-arm64.gz": {Data: gz},
		"SHA256SUMS":               {Data: []byte(strings.Repeat("1", 64) + "  sax-proxy-linux-arm64\n")},
	})()
	cache := t.TempDir()
	old := buildCacheRoot
	buildCacheRoot = func() string { return cache }
	t.Cleanup(func() { buildCacheRoot = old })
	if _, err := BuildLinuxFor(context.Background(), t.TempDir(), "arm64", "sax-proxy"); err == nil {
		t.Fatal("a tampered carried helper was used")
	}
}

// Without a user cache directory, builds go to a folder of this process's own, never a shared,
// predictable one under the system's temporary directory.
func TestBuildCacheFallbackIsPrivate(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	d := buildCacheRoot()
	if d == "" || strings.HasSuffix(d, string(os.PathSeparator)+"sax-build") {
		t.Fatalf("fallback %q", d)
	}
	fi, err := os.Stat(d)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("fallback %s: %v %v", d, fi, err)
	}
	if again := buildCacheRoot(); again != d {
		t.Errorf("a second call gave %s", again)
	}
}

// A sax-check that carries helpers but not the one asked for builds nothing: it fails.
func TestBuildLinuxForNeverBuildsBesideCarriedHelpers(t *testing.T) {
	defer prebuilt.Use(fstest.MapFS{"SHA256SUMS": {Data: []byte{}}})()
	cache := t.TempDir()
	old := buildCacheRoot
	buildCacheRoot = func() string { return cache }
	t.Cleanup(func() { buildCacheRoot = old })
	if _, err := BuildLinuxFor(context.Background(), "../..", "amd64", "sax-proxy"); err == nil || !strings.Contains(err.Error(), "builds nothing else") {
		t.Fatalf("err %v", err)
	}
}
