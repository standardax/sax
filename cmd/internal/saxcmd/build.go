package saxcmd

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/standardax/sax/internal/prebuilt"
	"github.com/standardax/sax/internal/saxmod"
)

const saxModule = saxmod.Module

// buildModule writes a Go module for sax's runner to build its proxy (cmd/sax-proxy) from: sax
// builds the proxy for Linux in the suite's directory, and vendor.json's folder is no Go module.
// The module requires this binary's own version of sax; a build from a checkout (devel) replaces
// it with the checkout, found from saxDir, or else upward from the binary's own folder, then from the
// working directory (checkoutDir). A sax.lock
// in lockDir (vendor.json's folder) is copied in, so the runs, which take the module as their
// suite's directory, use the models, images and judge it pins, as env-precheck checked them.
//
// Everything is written through an os.Root on <runDir>/.build (openBuildDir): a run folder that is
// a symbolic link, a .build that is one, or a go.work planted there (which the proxy's build would
// read) is refused, and a link planted at a file the module writes is replaced, never followed.
func buildModule(ctx context.Context, runDir, saxDir, lockDir string) (string, error) {
	sub, dir, err := openBuildDir(runDir)
	if err != nil {
		return "", err
	}
	defer sub.Close()
	if err := copyLockInto(lockDir, sub); err != nil {
		return "", err
	}
	if prebuilt.Available() {
		// A release binary carries its proxy (internal/prebuilt): nothing is built, so no module
		// and no Go toolchain. An earlier invocation's module files are removed.
		for _, f := range []string{"go.mod", "go.sum", "build.go"} {
			if err := sub.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
		return dir, nil
	}
	var mod, sum []byte
	version, wantSum := releasedSax()
	switch {
	case version != "" && saxDir == "":
		// A released sax: go.mod requires it and go.sum holds its lines, as the build (GOFLAGS
		// cleared, so -mod=readonly) needs.
		if mod, sum, err = saxmod.ReleasedFiles(ctx, version, wantSum, nil); err != nil {
			return "", fmt.Errorf("building sax-check's proxy from sax %s: %w (or pass -sax-dir <a checkout of sax %s>)", version, err, version)
		}
	default:
		abs, err := checkoutDir(saxDir)
		if err != nil {
			return "", err
		}
		if mod, sum, err = saxmod.Checkout("sax-check-build", abs); err != nil {
			return "", err
		}
	}
	if err := writeIn(sub, "go.mod", mod); err != nil {
		return "", err
	}
	if sum == nil {
		if err := sub.Remove("go.sum"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	} else if err := writeIn(sub, "go.sum", sum); err != nil {
		return "", err
	}
	// The build imports sax's command, which go build needs a package of the module to find.
	src := "package build\n\nimport _ \"" + saxModule + "\"\n"
	return dir, writeIn(sub, "build.go", []byte(src))
}

// lockedDir is the suite folder a step reads sax.lock from: <runDir>/.build, with lockDir's
// sax.lock copied in (or an earlier copy removed when lockDir has none), through an os.Root on it
// (openBuildDir). Judging a saved run needs only that; buildModule adds the module the proxy is
// built from.
func lockedDir(runDir, lockDir string) (string, error) {
	sub, dir, err := openBuildDir(runDir)
	if err != nil {
		return "", err
	}
	defer sub.Close()
	return dir, copyLockInto(lockDir, sub)
}

// openBuildDir opens <runDir>/.build, made owner-only if it isn't there, as an os.Root, and its
// path. It refuses a run folder that is a symbolic link (a relative one's every part under the
// working directory too; links above an absolute one, a system's /tmp, are the system's), a
// .build that is a link or no folder, and a go.work or go.work.sum in .build: the proxy's build
// there would read it (sandbox.BuildGo uses a module's own go.work), and sax never writes one.
func openBuildDir(runDir string) (*os.Root, string, error) {
	clean := filepath.Clean(runDir)
	if err := noLinkedParts(clean); err != nil { // before anything is made through a link
		return nil, "", err
	}
	if err := os.MkdirAll(clean, 0o700); err != nil {
		return nil, "", err
	}
	if err := noLinkedParts(clean); err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(clean)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	switch fi, err := root.Lstat(".build"); {
	case errors.Is(err, os.ErrNotExist):
		if err := root.Mkdir(".build", 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	case err != nil:
		return nil, "", err
	case fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir():
		return nil, "", fmt.Errorf("%s isn't a folder sax made (a symbolic link or a file): remove it, and sax makes it again", filepath.Join(clean, ".build"))
	}
	sub, err := root.OpenRoot(".build")
	if err != nil {
		return nil, "", err
	}
	for _, f := range []string{"go.work", "go.work.sum"} {
		if _, err := sub.Lstat(f); err == nil {
			sub.Close()
			return nil, "", fmt.Errorf("%s holds a %s, which sax never writes and the proxy's build would read: remove it", filepath.Join(clean, ".build"), f)
		}
	}
	return sub, filepath.Join(clean, ".build"), nil
}

// noLinkedParts refuses dir when it is a symbolic link, or, relative, when any part of it is (a
// part not there yet is none).
func noLinkedParts(dir string) error {
	parts := []string{dir}
	if !filepath.IsAbs(dir) {
		parts = parts[:0]
		for p := dir; p != "." && p != string(filepath.Separator) && p != ""; p = filepath.Dir(p) {
			parts = append(parts, p)
		}
	}
	for _, p := range parts {
		fi, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("the run folder %s is, or lies under, a symbolic link (%s): give the folder itself", dir, p)
		}
	}
	return nil
}

// writeIn writes b to name in root, owner-only: into a file created new (exclusively) beside it,
// renamed over name, so whatever was at name (a link planted there, a hard link to a file
// elsewhere, a file with a wider mode) is replaced, never written through.
func writeIn(root *os.Root, name string, b []byte) error {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(name), "."+filepath.Base(name)+".tmp-"+hex.EncodeToString(rnd[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = root.Rename(tmp, name)
	}
	if werr != nil {
		_ = root.Remove(tmp)
	}
	return werr
}

// checkoutDir is the sax checkout a build from a checkout (or with -sax-dir) builds its proxy
// from: saxDir; else, for a binary installed at <sax>/.bin/ (the skills' build from source), <sax>;
// else the nearest sax module at or above the working directory (go run inside a checkout).
// An error is a flag error, said before the probe (checkSaxDir).
func checkoutDir(saxDir string) (string, error) {
	if saxDir == "" {
		saxDir = executableModule()
	}
	if saxDir == "" {
		wd, _ := os.Getwd()
		saxDir = findModule(wd)
	}
	if saxDir == "" {
		return "", fmt.Errorf("this %s was built from a checkout: pass -sax-dir <the checkout's module folder> so its proxy can be built", invokedAs)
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

// executableModule is the sax checkout this binary was installed into, <sax> for <sax>/.bin/sax
// (symbolic links resolved), or "". Only that exact layout counts: no walk up from the binary's
// folder, where a go.mod planted in a shared parent (/tmp, where go run builds) could choose what
// the proxy is built from. Tests replace it.
var executableModule = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return binCheckout(filepath.Dir(exe))
}

// binCheckout is dir's parent when dir is a sax checkout's .bin folder, else "".
func binCheckout(dir string) string {
	if filepath.Base(dir) != ".bin" {
		return ""
	}
	if parent := filepath.Dir(dir); isSaxModule(filepath.Join(parent, "go.mod")) {
		return parent
	}
	return ""
}

// checkSaxDir refuses, before the probe, a -sax-dir that isn't a sax checkout, or a build from a
// checkout with none to find: the proxy couldn't be built.
func checkSaxDir(saxDir string) error {
	if prebuilt.Available() {
		// Nothing to build: the binary carries its proxy, which a checkout can't replace.
		if saxDir != "" {
			return errSaxDirPrebuilt()
		}
		return nil
	}
	if version, _ := releasedSax(); version != "" && saxDir == "" {
		return nil
	}
	_, err := checkoutDir(saxDir)
	return err
}

// errSaxDirPrebuilt is a release binary's refusal of -sax-dir, naming the binary as it was run.
func errSaxDirPrebuilt() error {
	return fmt.Errorf("-sax-dir: this %[1]s carries its own proxy and builds none, so a checkout isn't used; leave -sax-dir out, or run a %[1]s built from that checkout", invokedAs)
}

// checkSaxDirGiven is checkSaxDir for a line that builds nothing (an estimate, --dry-run): a
// -sax-dir given is refused as the run would refuse it, so the estimate can't pass a line the run
// refuses; with none, nothing is required, since nothing is built.
func checkSaxDirGiven(saxDir string) error {
	if saxDir == "" {
		return nil
	}
	return checkSaxDir(saxDir)
}

// checkSaxDirFor is the one -sax-dir check of a command that builds the proxy when it runs: its
// estimate's (checkSaxDirGiven) or its run's (checkSaxDir).
func checkSaxDirFor(saxDir string, estimate bool) error {
	if estimate {
		return checkSaxDirGiven(saxDir)
	}
	return checkSaxDir(saxDir)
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

// copyLockInto copies from's sax.lock into to, or removes one an earlier invocation copied there
// when from has none.
func copyLockInto(from string, to *os.Root) error {
	b, err := os.ReadFile(filepath.Join(from, "sax.lock"))
	if errors.Is(err, os.ErrNotExist) {
		if err := to.Remove("sax.lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading sax.lock: %w", err)
	}
	return writeIn(to, "sax.lock", b)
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
