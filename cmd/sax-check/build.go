package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/prebuilt"
	"github.com/standardax/sax/internal/saxmod"
)

const saxModule = saxmod.Module

// buildModule writes a Go module for sax's runner to build its proxy (cmd/sax-proxy) from: sax
// builds the proxy for Linux in the suite's directory, and vendor.json's folder is no Go module.
// The module requires this binary's own version of sax; a build from a checkout (devel) replaces
// it with the checkout, found from saxDir, or else upward from the working directory. A sax.lock
// in lockDir (vendor.json's folder) is copied in, so the runs, which take the module as their
// suite's directory, use the models, images and judge it pins, as env-precheck checked them.
func buildModule(ctx context.Context, runDir, saxDir, lockDir string) (string, error) {
	dir, err := lockedDir(runDir, lockDir)
	if err != nil {
		return "", err
	}
	if prebuilt.Available() {
		// A release binary carries its proxy (internal/prebuilt): nothing is built, so no module
		// and no Go toolchain. An earlier invocation's module files are removed.
		for _, f := range []string{"go.mod", "go.sum", "build.go"} {
			if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
		return dir, nil
	}
	version, sum := releasedSax()
	switch {
	case version != "" && saxDir == "":
		// A released sax: go.mod requires it and go.sum holds its lines, as the build (GOFLAGS
		// cleared, so -mod=readonly) needs.
		if err := saxmod.Released(ctx, dir, version, sum, nil); err != nil {
			return "", fmt.Errorf("building sax-check's proxy from sax %s: %w (or pass -sax-dir <a checkout of sax %s>)", version, err, version)
		}
	default:
		abs, err := checkoutDir(saxDir)
		if err != nil {
			return "", err
		}
		// Quoted: a folder name may hold a space. A replaced module needs no go.sum line of its
		// own; its dependencies are required (indirect) with the checkout's go.sum lines for them.
		ck, err := os.ReadFile(filepath.Join(abs, "go.mod"))
		if err != nil {
			return "", err
		}
		mod := fmt.Sprintf("module sax-check-build\n\ngo 1.27\n\nrequire %s v0.0.0\n%s\nreplace %s => %s\n", saxModule,
			saxmod.IndirectRequires(saxmod.Requires(ck)), saxModule, strconv.Quote(abs))
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o600); err != nil {
			return "", err
		}
		sum, err := os.ReadFile(filepath.Join(abs, "go.sum"))
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := os.Remove(filepath.Join(dir, "go.sum")); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		case err != nil:
			return "", err
		default:
			if err := os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o600); err != nil {
				return "", err
			}
		}
	}
	// The build imports sax's command, which go build needs a package of the module to find.
	src := "package build\n\nimport _ \"" + saxModule + "\"\n"
	return dir, os.WriteFile(filepath.Join(dir, "build.go"), []byte(src), 0o600)
}

// lockedDir is the suite folder a step reads sax.lock from: <runDir>/.build, with lockDir's
// sax.lock copied in (or an earlier copy removed when lockDir has none). Judging a saved run needs
// only that; buildModule adds the module the proxy is built from.
func lockedDir(runDir, lockDir string) (string, error) {
	dir := filepath.Join(runDir, ".build")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, copyLock(lockDir, dir)
}

// checkoutDir is the sax checkout a build from a checkout (or with -sax-dir) builds its proxy
// from: saxDir, or the nearest sax module at or above the working directory. An error is a flag
// error, said before the probe (checkSaxDir).
func checkoutDir(saxDir string) (string, error) {
	if saxDir == "" {
		wd, _ := os.Getwd()
		saxDir = findModule(wd)
	}
	if saxDir == "" {
		return "", errors.New("this sax-check was built from a checkout: pass -sax-dir <the checkout's module folder> so its proxy can be built")
	}
	abs, err := filepath.Abs(saxDir)
	if err != nil {
		return "", err
	}
	if !isSaxModule(filepath.Join(abs, "go.mod")) {
		return "", fmt.Errorf("-sax-dir %s holds no go.mod for %s", abs, saxModule)
	}
	return abs, nil
}

// checkSaxDir refuses, before the probe, a -sax-dir that isn't a sax checkout, or a build from a
// checkout with none to find: the proxy couldn't be built.
func checkSaxDir(saxDir string) error {
	if prebuilt.Available() {
		// Nothing to build: the binary carries its proxy, which a checkout can't replace.
		if saxDir != "" {
			return errors.New("-sax-dir: this sax-check carries its own proxy and builds none, so a checkout isn't used; leave -sax-dir out, or run a sax-check built from that checkout")
		}
		return nil
	}
	if version, _ := releasedSax(); version != "" && saxDir == "" {
		return nil
	}
	_, err := checkoutDir(saxDir)
	return err
}

// releasedSax is this binary's sax version and its zip's sum when it was built from a released
// module (go install …@vX.Y.Z), else "" (a checkout's build). Tests replace it.
var releasedSax = func() (version, sum string) {
	bi, _ := debug.ReadBuildInfo()
	return releasedFrom(bi)
}

// releasedFrom is releasedSax's reading of a binary's build info. A build from the module cache
// has its version and its zip's sum; a build from a checkout has no sum, though Go stamps it with
// a version from the checkout's commit (a pseudo-version, "+dirty" for local changes) that may
// exist nowhere else, so it isn't a released build.
func releasedFrom(bi *debug.BuildInfo) (version, sum string) {
	if bi == nil || bi.Main.Path != saxModule || bi.Main.Sum == "" || bi.Main.Version == "" || bi.Main.Version == "(devel)" {
		return "", ""
	}
	return bi.Main.Version, bi.Main.Sum
}

// copyLock copies from's sax.lock into to, or removes one an earlier invocation copied there
// when from has none.
func copyLock(from, to string) error {
	dst := filepath.Join(to, "sax.lock")
	b, err := os.ReadFile(filepath.Join(from, "sax.lock"))
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading sax.lock: %w", err)
	}
	return os.WriteFile(dst, b, 0o600)
}

// findModule is the nearest folder at or above dir holding sax's go.mod, or "".
func findModule(dir string) string {
	for d := dir; d != "" && d != filepath.Dir(d); d = filepath.Dir(d) {
		if isSaxModule(filepath.Join(d, "go.mod")) {
			return d
		}
	}
	return ""
}

func isSaxModule(gomod string) bool {
	f, err := os.Open(gomod)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module ")) == saxModule
		}
	}
	return false
}
