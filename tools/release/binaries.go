package main

// binaries builds sax-check for darwin and linux, amd64 and arm64, carrying its Linux helpers
// (internal/prebuilt), so a machine with no Go toolchain runs agents: the helpers sax-proxy and
// sax-mcp-tap for linux/amd64 and linux/arm64, gzipped deterministically into
// internal/prebuilt/bin with their sums, then each sax-check with -tags saxprebuilt. Every build is
// reproducible: no cgo, no paths (-trimpath), no VCS stamp or build ID, GOFLAGS and the workspace
// cleared, and the version stamped through saxrev.Stamp. With -reproduce, a second build from a
// fresh worktree of HEAD must give the same sums. It never tags, uploads or publishes anything.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/prebuilt"
)

// binaryVersionRE is what a release binary is stamped with: a release version, or one with a
// pre-release suffix for a build that isn't one (v0.0.0-test).
var binaryVersionRE = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// helpers are the Linux commands a sax-check carries, for each of helperArches.
var (
	helpers      = []string{"sax-mcp-tap", "sax-proxy"}
	helperArches = []string{"amd64", "arm64"}
	targets      = [][2]string{{"darwin", "amd64"}, {"darwin", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}}
)

// prebuiltBin is where the carried helpers go, relative to the module's root.
const prebuiltBin = "internal/prebuilt/bin"

func binaries(args []string) error {
	reproduce := false
	var pos []string
	for _, a := range args {
		switch a {
		case "-reproduce", "--reproduce":
			reproduce = true
		default:
			if strings.HasPrefix(a, "-") {
				return fmt.Errorf("binaries: unknown flag %s", a)
			}
			pos = append(pos, a)
		}
	}
	if len(pos) != 2 {
		return errors.New("usage: go run ./tools/release binaries vX.Y.Z <outdir> [-reproduce]")
	}
	version, out := pos[0], pos[1]
	if !binaryVersionRE.MatchString(version) {
		return fmt.Errorf("%q isn't a version (vMAJOR.MINOR.PATCH, or with a -suffix)", version)
	}
	if err := clean(); err != nil {
		return err
	}
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	root = strings.TrimSpace(root)
	if wd, _ := os.Getwd(); !sameDir(wd, root) {
		return fmt.Errorf("run it from the module's root, %s", root)
	}
	abs, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	sums, err := buildAll(root, abs, version)
	if err != nil {
		return err
	}
	fmt.Print(string(sums))
	if !reproduce {
		return nil
	}
	again, err := buildFresh(version)
	if err != nil {
		return err
	}
	if !bytes.Equal(sums, again) {
		return fmt.Errorf("not reproducible: a second build from a fresh worktree gave other sums:\n%s", again)
	}
	fmt.Println("reproduced: a second build from a fresh worktree of HEAD gave the same sums")
	return nil
}

func sameDir(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// buildFresh builds again in a new worktree of HEAD, in a temporary folder, and returns its
// SHA256SUMS.
func buildFresh(version string) ([]byte, error) {
	tmp, err := os.MkdirTemp("", "sax-release-binaries-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, "src")
	if _, err := git("worktree", "add", "--detach", src, "HEAD"); err != nil {
		return nil, err
	}
	defer git("worktree", "remove", "--force", src) //nolint:errcheck // the temporary folder goes anyway
	return buildAll(src, filepath.Join(tmp, "out"), version)
}

// buildAll builds the helpers and the four sax-checks from the module at root into out, and
// returns out's SHA256SUMS. The carried helpers are removed from root before and after.
func buildAll(root, out, version string) ([]byte, error) {
	bin := filepath.Join(root, filepath.FromSlash(prebuiltBin))
	if err := os.RemoveAll(bin); err != nil {
		return nil, err
	}
	defer os.RemoveAll(bin)
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "sax-release-helpers-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	helperSums := map[string]string{}
	for _, name := range helpers {
		for _, arch := range helperArches {
			file := name + "-linux-" + arch
			p := filepath.Join(tmp, file)
			if err := goBuild(root, "linux", arch, p, "./cmd/"+name, version, false); err != nil {
				return nil, err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			gz, err := prebuilt.Gzip(b)
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(bin, file+".gz"), gz, 0o644); err != nil {
				return nil, err
			}
			helperSums[file] = sha(b)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "SHA256SUMS"), sumsFile(helperSums), 0o644); err != nil {
		return nil, err
	}
	outSums := map[string]string{}
	for _, t := range targets {
		file := "sax-check-" + t[0] + "-" + t[1]
		p := filepath.Join(out, file)
		if err := goBuild(root, t[0], t[1], p, "./cmd/sax-check", version, true); err != nil {
			return nil, err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		outSums[file] = sha(b)
	}
	sums := sumsFile(outSums)
	return sums, os.WriteFile(filepath.Join(out, "SHA256SUMS"), sums, 0o644)
}

// buildFlags are a release build's flags: no paths, no VCS stamp, no build ID, the version
// stamped (saxrev.Stamp), and the carried helpers for sax-check.
func buildFlags(version string, carry bool) []string {
	f := []string{"-trimpath", "-buildvcs=false", "-ldflags", "-s -w -buildid= -X github.com/standardax/sax/internal/saxrev.Stamp=" + version}
	if carry {
		f = append(f, "-tags", "saxprebuilt")
	}
	return f
}

// buildEnv is the environment a release build runs in: the caller's, with cgo off and GOFLAGS
// and the workspace cleared, so nothing on the machine changes the bytes.
func buildEnv(goos, goarch string) []string {
	return append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off")
}

func goBuild(root, goos, goarch, out, pkg, version string, carry bool) error {
	args := append(append([]string{"build"}, buildFlags(version, carry)...), "-o", out, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	cmd.Env = buildEnv(goos, goarch)
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %s for %s/%s: %v: %s", pkg, goos, goarch, err, b)
	}
	return nil
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// sumsFile is a SHA256SUMS file ("<sha256>  <file>" lines, as sha256sum -c reads), by file name.
func sumsFile(sums map[string]string) []byte {
	var b bytes.Buffer
	names := make([]string, 0, len(sums))
	for n := range sums {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		fmt.Fprintf(&b, "%s  %s\n", sums[n], n)
	}
	return b.Bytes()
}
