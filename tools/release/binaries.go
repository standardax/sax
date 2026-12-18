package main

// binaries builds sax (and sax-check, its old name, for one release) for darwin and linux, amd64 and arm64, carrying its Linux helpers
// (internal/prebuilt), so a machine with no Go toolchain runs agents: the helpers sax-proxy and
// sax-mcp-tap for linux/amd64 and linux/arm64, gzipped deterministically into
// internal/prebuilt/bin with their sums, then each sax-check with -tags saxprebuilt. Every build is
// reproducible: no cgo, no paths (-trimpath), no VCS stamp or build ID, GOFLAGS and the workspace
// cleared, and the version and source commit stamped through saxrev.Stamp and saxrev.Commit (stampFor). With -reproduce, a second build from a
// fresh worktree of HEAD must give the same sums. At a release's tag, the sums must be the ones its
// release-sums pins (prepare). It never tags, uploads or publishes anything.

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
	"runtime"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/prebuilt"
)

// binaryVersionRE is what a release binary is stamped with: a release version, or one with a
// pre-release suffix for a build that isn't one (v0.0.0-test).
var binaryVersionRE = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// stamp is what a release build stamps into every binary: the version, and the full commit its
// source is (sax-check -version prints both).
type stamp struct{ version, commit string }

// stampFor is binaries' stamp for version, and the sums the build must give (nil: any). When the
// version is tagged, or release-sums pins it, the build is that release's: release-sums must pin
// it as the highest release (releasePins), the binaries must have the pinned sums, and they're
// stamped with the commit prepare built them from, the one every SAX_REF of the CI example pins,
// read from the file, so a checkout with no history (CI's, at the tag) stamps what prepare stamped.
// Otherwise (a test build, or a release before prepare) they're HEAD's.
func stampFor(version string, tagged bool) (stamp, map[string]string, error) {
	b, err := os.ReadFile(filepath.FromSlash(releaseSums))
	if err != nil {
		return stamp{}, nil, err
	}
	pf, err := parsePins(b)
	if err != nil {
		return stamp{}, nil, err
	}
	if tagged || len(pf.tags[version]) > 0 {
		pins, err := releasePins(b, version)
		if err != nil {
			return stamp{}, nil, err
		}
		ref, err := pinnedRef()
		if err != nil {
			return stamp{}, nil, err
		}
		return stamp{version, ref}, pins, nil
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return stamp{}, nil, err
	}
	return stamp{version, strings.TrimSpace(head)}, nil, nil
}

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
	if versionRE.MatchString(version) {
		// A release's sums are go.mod's toolchain's (prepare pinned them with it).
		if err := checkToolchain(); err != nil {
			return err
		}
	}
	st, pins, err := stampFor(version, tagExists(version))
	if err != nil {
		return err
	}
	if pins != nil && tagExists(version) {
		// A release's binaries are its tag's commit: a version can't be stamped on another.
		head, err1 := git("rev-parse", "HEAD")
		at, err2 := git("rev-parse", version+"^{commit}")
		if err1 != nil || err2 != nil || strings.TrimSpace(head) != strings.TrimSpace(at) {
			return fmt.Errorf("tag %s isn't HEAD: check out the tag's commit to build its binaries", version)
		}
	}
	sums, err := buildChecked(st, out)
	if err != nil {
		return err
	}
	if pins != nil {
		if err := samePins(version, pins, sums); err != nil {
			return err
		}
	}
	fmt.Print(string(sums))
	if !reproduce {
		return nil
	}
	again, err := buildFresh(st)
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

// buildChecked builds the release binaries stamped st from the module at the working
// directory, which must be the repository's root, into out, after go mod verify, with BUILDINFO
// beside them, and returns their SHA256SUMS.
func buildChecked(st stamp, out string) ([]byte, error) {
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root = strings.TrimSpace(root)
	if wd, _ := os.Getwd(); !sameDir(wd, root) {
		return nil, fmt.Errorf("run it from the module's root, %s", root)
	}
	abs, err := filepath.Abs(out)
	if err != nil {
		return nil, err
	}
	// The modules the build reads are the ones go.sum names (the module cache can be edited after
	// download, and go build doesn't check it again).
	verify := exec.Command("go", "mod", "verify")
	verify.Env = buildEnv(runtime.GOOS, runtime.GOARCH)
	if b, err := verify.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("go mod verify: %v: %s", err, b)
	}
	sums, err := buildAll(root, abs, st, nil)
	if err != nil {
		return nil, err
	}
	return sums, writeBuildInfo(abs, st)
}

// buildFresh builds again in a new worktree of HEAD, in a temporary folder, and returns its
// SHA256SUMS.
func buildFresh(st stamp) ([]byte, error) { return buildFreshWith(st, nil) }

// buildFreshWith is buildFresh with edit run on the worktree's folder before the build.
func buildFreshWith(st stamp, edit func(dir string) error) ([]byte, error) {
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
	if edit != nil {
		if err := edit(src); err != nil {
			return nil, err
		}
	}
	// Its own build and module caches: the second build compiles and downloads everything again,
	// so a poisoned cache can't make both builds agree.
	caches := []string{"GOCACHE=" + filepath.Join(tmp, "gocache"), "GOMODCACHE=" + filepath.Join(tmp, "gomodcache")}
	defer func() {
		// The module cache's files are read-only: go clean removes them before the folder goes.
		c := exec.Command("go", "clean", "-modcache")
		c.Env = append(buildEnv(runtime.GOOS, runtime.GOARCH), caches...)
		c.Run() //nolint:errcheck // best effort; RemoveAll follows
	}()
	return buildAll(src, filepath.Join(tmp, "out"), st, caches)
}

// writeBuildInfo writes BUILDINFO beside the binaries: the commit and the Go toolchain they were
// built from, which a rebuild needs to match the sums, and the source commit they're stamped with
// (the commit before a release's own, which adds only the pins).
func writeBuildInfo(out string, st stamp) error {
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	v, err := exec.Command("go", "version").Output()
	if err != nil {
		return err
	}
	info := "commit " + strings.TrimSpace(head) + "\nsource " + st.commit + "\n" + strings.TrimSpace(string(v)) + "\n"
	return os.WriteFile(filepath.Join(out, "BUILDINFO"), []byte(info), 0o644)
}

// buildAll builds the helpers and the eight binaries (sax and sax-check for each target) from the module at root into out, and
// returns out's SHA256SUMS. The carried helpers are removed from root before and after.
func buildAll(root, out string, st stamp, env []string) ([]byte, error) {
	bin := filepath.Join(root, filepath.FromSlash(prebuiltBin))
	if err := onlyOurs(bin); err != nil {
		return nil, err
	}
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
			if err := goBuild(root, "linux", arch, p, "./cmd/"+name, st, false, env); err != nil {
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
	for _, n := range binaryNames {
		for _, t := range targets {
			file := n + "-" + t[0] + "-" + t[1]
			p := filepath.Join(out, file)
			if err := goBuild(root, t[0], t[1], p, "./cmd/"+n, st, true, env); err != nil {
				return nil, err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			outSums[file] = sha(b)
		}
	}
	sums := sumsFile(outSums)
	return sums, os.WriteFile(filepath.Join(out, "SHA256SUMS"), sums, 0o644)
}

// onlyOurs refuses to clear bin when it holds anything an earlier release build didn't write
// there (bin is git-ignored, so clean() doesn't protect it): only the helpers' archives and
// SHA256SUMS may be removed.
func onlyOurs(bin string) error {
	ents, err := os.ReadDir(bin)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	ours := map[string]bool{"SHA256SUMS": true}
	for _, n := range helpers {
		for _, a := range helperArches {
			ours[n+"-linux-"+a+".gz"] = true
		}
	}
	for _, e := range ents {
		if !ours[e.Name()] || !e.Type().IsRegular() {
			return fmt.Errorf("%s holds %s, which a release build didn't write: move it away first", prebuiltBin, e.Name())
		}
	}
	return nil
}

// buildFlags are a release build's flags: no paths, no VCS stamp, no build ID, the version and
// source commit stamped (saxrev.Stamp, saxrev.Commit), and the carried helpers for sax-check.
func buildFlags(st stamp, carry bool) ([]string, error) {
	if !fullCommitRE.MatchString(st.commit) {
		return nil, fmt.Errorf("%q isn't a full commit to stamp", st.commit)
	}
	f := []string{"-trimpath", "-buildvcs=false", "-ldflags", "-s -w -buildid= -X github.com/standardax/sax/internal/saxrev.Stamp=" + st.version +
		" -X github.com/standardax/sax/internal/saxrev.Commit=" + st.commit}
	if carry {
		f = append(f, "-tags", "saxprebuilt")
	}
	return f, nil
}

// buildEnv is the environment a release build runs in: the caller's, with everything that
// changes the bytes pinned. cgo off; no go env file (GOENV=off: a persisted GOFLAGS or -tags
// can't apply); GOFLAGS, the workspace and experiments cleared; the toolchain the one installed
// (no download); the baseline instruction sets; FIPS off.
func buildEnv(goos, goarch string) []string {
	return append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOENV=off", "GOFLAGS=",
		"GOTOOLCHAIN=local", "GOAMD64=v1", "GOARM64=v8.0", "GOEXPERIMENT=", "GOFIPS140=off", "GOWORK=off")
}

func goBuild(root, goos, goarch, out, pkg string, st stamp, carry bool, env []string) error {
	flags, err := buildFlags(st, carry)
	if err != nil {
		return err
	}
	args := append(append([]string{"build"}, flags...), "-o", out, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	cmd.Env = append(buildEnv(goos, goarch), env...)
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
