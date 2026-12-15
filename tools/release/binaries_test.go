package main

import (
	"os"
	"os/exec"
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
// workspace, and sax-check carries its helpers. It's stamped with its version and source commit.
func TestBuildFlags(t *testing.T) {
	st := stamp{"v1.2.3", strings.Repeat("ab", 20)}
	fl, err := buildFlags(st, true)
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Join(fl, " ")
	for _, want := range []string{"-trimpath", "-buildvcs=false", "-buildid=", "saxrev.Stamp=v1.2.3 ",
		"-X github.com/standardax/sax/internal/saxrev.Commit=" + st.commit, "-tags saxprebuilt"} {
		if !strings.Contains(f, want) {
			t.Errorf("flags %q lack %q", f, want)
		}
	}
	if fl, _ := buildFlags(st, false); strings.Contains(strings.Join(fl, " "), "saxprebuilt") {
		t.Error("a helper is built with the carried helpers")
	}
	for _, c := range []string{"", "main", strings.Repeat("a", 12), strings.Repeat("a", 39) + " ", strings.Repeat("A", 40)} {
		if _, err := buildFlags(stamp{"v1.2.3", c}, true); err == nil {
			t.Errorf("commit %q stamped", c)
		}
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

// A release's binaries are stamped with its source commit, the one prepare built them from and
// SAX_REF pins, whether they're built there (prepare), at the release's own commit or at its tag
// (binaries), and must have its pinned sums: the same stamp, so the builds reproduce. A version
// pinned below the highest is refused (SAX_REF is the highest's). A build of a version
// release-sums doesn't pin, untagged, is HEAD's.
func TestStampFor(t *testing.T) {
	git := releaseRepo(t, fourPins("v1.2.2", sumB))
	src := git("rev-parse", "HEAD")
	if st, pins, err := stampFor("v1.2.3", false); err != nil || st != (stamp{"v1.2.3", src}) || pins != nil {
		t.Errorf("unpinned version: %+v, %v, %v", st, pins, err)
	}
	if _, _, err := stampFor("v1.2.3", true); err == nil {
		t.Error("a tagged version release-sums doesn't pin")
	}
	writeFile(t, ciExample, "env:\n  SAX_REF: "+src+"\n")
	writeFile(t, releaseSums, fourPins("v1.2.2", sumB)+fourPins("v1.2.3", sumA))
	git("commit", "-q", "-am", "pins")
	if git("rev-parse", "HEAD") == src {
		t.Fatal("no new commit")
	}
	for _, tagged := range []bool{false, true} {
		if st, pins, err := stampFor("v1.2.3", tagged); err != nil || st != (stamp{"v1.2.3", src}) || pins[releaseBinaries()[0]] != sumA {
			t.Errorf("the release's own commit (tagged %t): %+v, %v, %v, want the source commit %s", tagged, st, pins, err, src)
		}
	}
	if _, _, err := stampFor("v1.2.2", false); err == nil {
		t.Error("an older pinned release stamped with the newer one's SAX_REF")
	}
	if st, _, err := stampFor("v0.0.0-test", false); err != nil || st.commit != git("rev-parse", "HEAD") {
		t.Errorf("a test build: %+v, %v", st, err)
	}
	for _, ref := range []string{"main", strings.Repeat("a", 12)} {
		writeFile(t, ciExample, "env:\n  SAX_REF: "+ref+"\n")
		if _, _, err := stampFor("v1.2.3", false); err == nil || !strings.Contains(err.Error(), "not a full commit") {
			t.Errorf("SAX_REF %s: %v", ref, err)
		}
	}
}

// The linker ignores -X for a name it doesn't know, so a build with buildFlags' -ldflags must
// print the stamped version and commit: the names are right.
func TestBuildFlagsStampTheBinary(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	st := stamp{"v1.2.3", strings.Repeat("ab", 20)}
	fl, err := buildFlags(st, false)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "stamped")
	cmd := exec.Command("go", append(append([]string{"build"}, fl...), "-o", bin, "./testdata/stamped")...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin).Output()
	if want := "sax-check v1.2.3 (commit " + st.commit + ")\n"; err != nil || string(out) != want {
		t.Errorf("got %q, %v; want %q", out, err, want)
	}
}
