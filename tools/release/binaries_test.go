package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBinaryVersion(t *testing.T) {
	for _, v := range []string{"v1.2.3", "v0.0.0-test", "v1.0.0-rc.1"} {
		if !binaryVersionRE.MatchString(v) {
			t.Errorf("%s refused", v)
		}
	}
	for _, v := range []string{"1.2.3", "v1.2", "v1.2.3 ", "v1.2.3-", "v1.2.3;x", "v1.2.3-a b"} {
		if binaryVersionRE.MatchString(v) {
			t.Errorf("%q accepted", v)
		}
	}
}

// SHA256SUMS is in sha256sum's format, sorted by name, so the same builds give the same file.
func TestSumsFile(t *testing.T) {
	got := string(sumsFile(map[string]string{"sax-check-linux-arm64": "bb", "sax-check-darwin-amd64": "aa"}))
	if want := "aa  sax-check-darwin-amd64\nbb  sax-check-linux-arm64\n"; got != want {
		t.Errorf("got %q", got)
	}
}

// A release build is reproducible: no paths, no VCS stamp, no build ID, no cgo, no GOFLAGS or
// workspace, and sax-check carries its helpers.
func TestBuildFlags(t *testing.T) {
	f := strings.Join(buildFlags("v1.2.3", true), " ")
	for _, want := range []string{"-trimpath", "-buildvcs=false", "-buildid=", "saxrev.Stamp=v1.2.3", "-tags saxprebuilt"} {
		if !strings.Contains(f, want) {
			t.Errorf("flags %q lack %q", f, want)
		}
	}
	if strings.Contains(strings.Join(buildFlags("v1.2.3", false), " "), "saxprebuilt") {
		t.Error("a helper is built with the carried helpers")
	}
	env := buildEnv("linux", "arm64")
	for _, want := range []string{"GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0", "GOENV=off", "GOFLAGS=", "GOTOOLCHAIN=local",
		"GOAMD64=v1", "GOARM64=v8.0", "GOEXPERIMENT=", "GOFIPS140=off", "GOWORK=off"} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %s", want)
		}
	}
	// The later entries win: what the caller set is overridden.
	if env[len(env)-1] != "GOWORK=off" {
		t.Errorf("env ends %v", env[len(env)-3:])
	}
}

func TestBinariesUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"v1.2.3"}, {"v1.2.3", "dist", "extra"}, {"v1.2.3", "dist", "-nope"}, {"1.2.3", "dist"}} {
		if err := binaries(args); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

// The carried helpers' folder is cleared only when it holds nothing but what a release build
// writes there: it is git-ignored, so the clean-tree check doesn't protect it.
func TestOnlyOurs(t *testing.T) {
	dir := t.TempDir()
	if err := onlyOurs(dir + "/missing"); err != nil {
		t.Errorf("no folder: %v", err)
	}
	for _, f := range []string{"SHA256SUMS", "sax-proxy-linux-arm64.gz"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := onlyOurs(dir); err != nil {
		t.Errorf("only ours: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := onlyOurs(dir); err == nil {
		t.Error("cleared a folder holding someone's file")
	}
}
