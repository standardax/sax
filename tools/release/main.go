// Command release tags a sax release: the root module (vX.Y.Z) on a commit that pins its own
// binaries' sums, then the Modal backend's module (backends/modal/vX.Y.Z) on the next, whose go.mod
// requires that sax and whose go.sum holds its lines (docs/run/modal.md, "Releasing"). It never
// pushes. Run it from the module's root:
//
//	go run ./tools/release prepare vX.Y.Z  # the release's own commit: SAX_REF and its sums pinned
//	git push origin HEAD:main
//	go run ./tools/release root vX.Y.Z   # tag the current commit vX.Y.Z
//	git push origin vX.Y.Z
//	go run ./tools/release modal vX.Y.Z  # backends/modal requires it: commit, then tag
//	git push origin HEAD:main backends/modal/vX.Y.Z
//	go run ./tools/release check vX.Y.Z  # what CI checks on a backends/modal tag
//	go run ./tools/release binaries vX.Y.Z dist -reproduce  # at the tag: built twice, the pinned sums
//	go run ./tools/release published vX.Y.Z  # at the tag, once published: every asset has its pinned sum
//
// The root module's zip leaves out backends/modal (a nested module), so the two commits give the
// same sax vX.Y.Z; check refuses a second commit that changed anything else.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/saxmod"
)

const (
	saxModule = "github.com/standardax/sax"
	modalDir  = "backends/modal"
)

// versionRE is a release version: vMAJOR.MINOR.PATCH, or a patch release's fix vMAJOR.MINOR.PATCH.N
// (N from 1), made on a release branch (releaseBranch) from vMAJOR.MINOR.PATCH's tag. Go reads a
// four-part tag as a revision (a pseudo-version above vMAJOR.MINOR.PATCH); no Modal backend tag is
// made for one.
var versionRE = regexp.MustCompile(`^v\d+\.\d+\.\d+(\.[1-9]\d*)?$`)

// releaseBranch is the branch a release's commit is on: main, or SAX_RELEASE_BRANCH for a fix
// release made from an earlier tag (release/vX.Y.Z.x).
func releaseBranch() string {
	if b := os.Getenv("SAX_RELEASE_BRANCH"); b != "" {
		return b
	}
	return "main"
}

// ciExample is the CI example, whose SAX_REF pins the sax commit it builds sax-check from.
const ciExample = "examples/ci/sax-check.yml"

var (
	saxRefRE     = regexp.MustCompile(`(?m)^\s*SAX_REF:\s*([^\s#]*)`)
	fullCommitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func main() {
	if len(os.Args) >= 2 {
		if run, ok := map[string]func([]string) error{"binaries": binaries, "prepare": prepare, "published": published}[os.Args[1]]; ok {
			if err := run(os.Args[2:]); err != nil {
				fail(err)
			}
			return
		}
	}
	if len(os.Args) != 3 {
		fail(errors.New("usage: go run ./tools/release prepare|root|modal|check|published vX.Y.Z, or binaries vX.Y.Z <outdir> [-reproduce]"))
	}
	v := os.Args[2]
	if !versionRE.MatchString(v) {
		fail(fmt.Errorf("%q isn't a release version (vMAJOR.MINOR.PATCH)", v))
	}
	var err error
	switch os.Args[1] {
	case "root":
		err = tagRoot(v)
	case "modal":
		err = tagModal(v)
	case "check":
		err = check(v, os.Getenv("SAX_RELEASE_OFFLINE") == "")
	default:
		err = fmt.Errorf("unknown command %q (root, modal or check)", os.Args[1])
	}
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "release:", err)
	os.Exit(1)
}

// tagRoot tags the current commit vX.Y.Z, on a clean tree, on origin/main, above every release
// tag there is, with the CI example pinning a commit in its history (ciPinInHistory) and
// release-sums pinning vX.Y.Z's binaries (prepare), so a checkout of the tag installs vX.Y.Z.
func tagRoot(v string) error {
	if err := clean(); err != nil {
		return err
	}
	if tagExists(v) {
		return fmt.Errorf("tag %s exists", v)
	}
	if _, err := git("merge-base", "--is-ancestor", "HEAD", "origin/"+releaseBranch()); err != nil {
		return fmt.Errorf("HEAD isn't on origin/%s: a release is a commit of %s (git fetch, then check out its commit)", releaseBranch(), releaseBranch())
	}
	if err := ciPinInHistory(); err != nil {
		return err
	}
	if _, err := requirePins(v); err != nil {
		return err
	}
	if err := onlyPinsSince(false); err != nil {
		return err
	}
	tags, err := git("tag", "--list", "v*")
	if err != nil {
		return err
	}
	if top := highest(strings.Fields(tags)); top != "" && !semverLess(top, v) {
		return fmt.Errorf("%s isn't above the latest release %s", v, top)
	}
	if err := tag(v, "sax "+v); err != nil {
		return err
	}
	fmt.Printf("tagged %s. Push it (git push origin %s), then: go run ./tools/release modal %s\n", v, v, v)
	return nil
}

// tagModal makes the second commit: backends/modal requires sax vX.Y.Z (go mod edit, then a tidy
// without the workspace, which writes go.sum's lines for it), checked, committed and tagged
// backends/modal/vX.Y.Z.
func tagModal(v string) error {
	if err := clean(); err != nil {
		return err
	}
	if strings.Count(v, ".") > 2 {
		return fmt.Errorf("%s is a fix release: Go can't read a four-part version as the Modal backend's requirement, so it gets no backend tag", v)
	}
	if !tagExists(v) {
		return fmt.Errorf("tag %s doesn't exist: go run ./tools/release root %s first, and push it", v, v)
	}
	if tagExists(modalDir + "/" + v) {
		return fmt.Errorf("tag %s/%s exists", modalDir, v)
	}
	if err := sameRoot(v); err != nil {
		return err
	}
	restore, err := saveModFiles()
	if err != nil {
		return err
	}
	if err := goCmd(modalDir, "mod", "edit", "-require="+saxModule+"@"+v); err != nil {
		return restore(err)
	}
	if err := goCmd(modalDir, "mod", "tidy"); err != nil {
		return restore(fmt.Errorf("%w (sax %s must be fetchable: pushed, and GOPRIVATE=%s for a private fork)", err, v, saxModule))
	}
	if err := check(v, true); err != nil {
		return restore(err)
	}
	msg := fmt.Sprintf("chore(release): backends/modal requires sax %s", v)
	if _, err := git("commit", "-m", msg, "--", modalDir+"/go.mod", modalDir+"/go.sum"); err != nil {
		return err
	}
	if err := tag(modalDir+"/"+v, "sax backends/modal "+v); err != nil {
		return err
	}
	fmt.Printf("committed and tagged %s/%s. Push both: git push origin HEAD:main %s/%s\n", modalDir, v, modalDir, v)
	return nil
}

// check is the guard on a backends/modal/vX.Y.Z tag: release-sums pins vX.Y.Z's binaries, and
// nothing but the pins and backends/modal changed since the commit SAX_REF pins (prepare), the
// backend's go.mod requires sax vX.Y.Z and replaces nothing, its go.sum holds sax vX.Y.Z's lines,
// nothing outside backends/modal changed since the root's tag (when it's here), and, online, the
// module builds without the workspace from what go.mod and go.sum name, and sax-check installed
// from v can build its proxy.
func check(v string, online bool) error {
	if _, err := requirePins(v); err != nil {
		return err
	}
	if err := ciPinInHistory(); err != nil {
		return err
	}
	if err := onlyPinsSince(true); err != nil {
		return err
	}
	mod, err := os.ReadFile(filepath.Join(modalDir, "go.mod"))
	if err != nil {
		return err
	}
	sum, err := os.ReadFile(filepath.Join(modalDir, "go.sum"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := checkModule(mod, sum, v); err != nil {
		return err
	}
	if tagExists(v) {
		if err := sameRoot(v); err != nil {
			return err
		}
	}
	if online {
		if err := goCmd(modalDir, "list", "-mod=readonly", "-deps", "./..."); err != nil {
			return fmt.Errorf("backends/modal doesn't build from its go.mod and go.sum alone: %w", err)
		}
		if err := checkSaxCheckBuild(v); err != nil {
			return err
		}
	}
	return nil
}

// checkSaxCheckBuild builds sax's proxy as a sax-check installed from release v builds it: from a
// module requiring sax v, with the go.sum saxmod writes, GOFLAGS cleared.
func checkSaxCheckBuild(v string) error {
	dir, err := os.MkdirTemp("", "sax-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	ctx := context.Background()
	if err := saxmod.Released(ctx, dir, v, "", nil); err != nil {
		return fmt.Errorf("sax-check from %s can't make its build module: %w", v, err)
	}
	src := "package build\n\nimport _ \"" + saxModule + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, "build.go"), []byte(src), 0o600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", os.DevNull, saxModule+"/cmd/sax-proxy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off", "GO111MODULE=on")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("sax-check from %s can't build its proxy: %v: %s", v, err, out)
	}
	return nil
}

// saveModFiles keeps backends/modal's go.mod and go.sum as they are, and returns what puts them
// back (removing a go.sum that wasn't there) and returns err.
func saveModFiles() (func(error) error, error) {
	paths := []string{filepath.Join(modalDir, "go.mod"), filepath.Join(modalDir, "go.sum")}
	saved := map[string][]byte{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		saved[p] = b
	}
	return func(err error) error {
		for _, p := range paths {
			var rerr error
			if b, ok := saved[p]; ok {
				rerr = os.WriteFile(p, b, 0o644)
			} else if e := os.Remove(p); e != nil && !errors.Is(e, os.ErrNotExist) {
				rerr = e
			}
			if rerr != nil {
				return fmt.Errorf("%w; and %s couldn't be restored: %v", err, p, rerr)
			}
		}
		return err
	}, nil
}

// tag makes an annotated tag, signed when git has a signing key (user.signingkey).
func tag(name, msg string) error {
	flag := "-a"
	if key, err := git("config", "--get", "user.signingkey"); err == nil && strings.TrimSpace(key) != "" {
		flag = "-s"
	}
	_, err := git("tag", flag, name, "-m", msg)
	return err
}

// highest is the highest release version (vX.Y.Z) among tags, or "".
func highest(tags []string) string {
	top := ""
	for _, t := range tags {
		if versionRE.MatchString(t) && (top == "" || semverLess(top, t)) {
			top = t
		}
	}
	return top
}

// semverLess compares two vX.Y.Z or vX.Y.Z.N versions (vX.Y.Z is vX.Y.Z.0).
func semverLess(a, b string) bool {
	pa, pb := parts(a), parts(b)
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func parts(v string) [4]int {
	var p [4]int
	for i, s := range strings.SplitN(strings.TrimPrefix(v, "v"), ".", 4) {
		n, _ := strconv.Atoi(s)
		p[i] = n
	}
	return p
}

// checkModule checks go.mod and go.sum's text for a release of version v.
func checkModule(mod, sum []byte, v string) error {
	if regexp.MustCompile(`(?m)^\s*replace\b`).Match(mod) {
		return errors.New("backends/modal/go.mod has a replace: a module requiring the backend ignores it")
	}
	m := regexp.MustCompile(`(?m)^\s*(?:require\s+)?` + regexp.QuoteMeta(saxModule) + `\s+(\S+)`).FindSubmatch(mod)
	if m == nil {
		return fmt.Errorf("backends/modal/go.mod doesn't require %s", saxModule)
	}
	if got := string(m[1]); got != v {
		return fmt.Errorf("backends/modal/go.mod requires %s %s, not %s", saxModule, got, v)
	}
	for _, line := range []string{saxModule + " " + v + " h1:", saxModule + " " + v + "/go.mod h1:"} {
		if !bytes.Contains(sum, []byte("\n"+line)) && !bytes.HasPrefix(sum, []byte(line)) {
			return fmt.Errorf("backends/modal/go.sum has no %q line: run go mod tidy with GOWORK=off", strings.TrimSuffix(line, " h1:"))
		}
	}
	return nil
}

// sameRoot refuses when anything outside backends/modal changed between tag v and HEAD: then the
// two commits wouldn't hold the same sax.
func sameRoot(v string) error {
	// --relative: paths from the module's root, and only those under it, wherever the
	// repository's root is. --no-renames: a rename lists both its paths, so a file moved into
	// backends/modal names the path it left.
	out, err := git("diff", "--name-only", "--no-renames", "--relative", v, "HEAD")
	if err != nil {
		return err
	}
	if bad := outsideModal(out); len(bad) > 0 {
		return fmt.Errorf("files outside %s changed since %s: %s", modalDir, v, strings.Join(bad, ", "))
	}
	return nil
}

// outsideModal are the paths of git diff --name-only's output that aren't under backends/modal.
func outsideModal(names string) []string {
	var bad []string
	for _, n := range strings.Split(names, "\n") {
		if n != "" && !strings.HasPrefix(n, modalDir+"/") {
			bad = append(bad, n)
		}
	}
	return bad
}

func clean() error {
	out, err := git("status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return errors.New("the working tree has changes: commit or set them aside first")
	}
	return nil
}

func tagExists(name string) bool {
	_, err := git("rev-parse", "-q", "--verify", "refs/tags/"+name)
	return err == nil
}

func git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// goCmd runs the go command in dir without the workspace (go.work builds against the checkout,
// which a release must not depend on).
func goCmd(dir string, args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// ciPinInHistory refuses unless every SAX_REF in the CI example is a full commit in HEAD's history:
// a release's example must build a commit its users can fetch, so a pin of a commit outside it (one
// that never reached main) or of a tag or branch is refused, in a job's override too.
func ciPinInHistory() error {
	b, err := os.ReadFile(ciExample)
	if err != nil {
		return err
	}
	ms := saxRefRE.FindAllSubmatch(b, -1)
	if len(ms) == 0 {
		return fmt.Errorf("%s has no SAX_REF", ciExample)
	}
	for _, m := range ms {
		ref := string(m[1])
		if !fullCommitRE.MatchString(ref) {
			return fmt.Errorf("%s pins SAX_REF %s, which isn't a full commit: pin a commit of main (40 hex digits) first", ciExample, ref)
		}
		if _, err := git("merge-base", "--is-ancestor", ref, "HEAD"); err != nil {
			return fmt.Errorf("%s pins SAX_REF %s, which isn't in this release's history: pin a commit of main first", ciExample, ref)
		}
	}
	return nil
}
