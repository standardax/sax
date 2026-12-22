package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// prepare makes a release's own commit on main's current commit. It builds the binaries stamped v
// in a temporary folder; writes, in a fresh worktree of the commit, release-sums with v's sums and
// the CI example with every SAX_REF pinned to the commit; builds again there, with fresh caches;
// and only when both builds give the same sums (the build is reproducible, and neither file is in
// sax-check) writes the two files in the checkout and commits them. It never tags or pushes.
func prepare(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: go run ./tools/release prepare vX.Y.Z")
	}
	v := args[0]
	if !pinVersionRE.MatchString(v) {
		return fmt.Errorf("%q isn't a release version (vMAJOR.MINOR.PATCH, no leading zeros)", v)
	}
	if err := clean(); err != nil {
		return err
	}
	if tagExists(v) {
		return fmt.Errorf("tag %s exists", v)
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	head = strings.TrimSpace(head)
	if main, err := git("rev-parse", "origin/main"); err != nil || strings.TrimSpace(main) != head {
		return errors.New("HEAD isn't origin/main: a release's own commit goes on main's head (git fetch, then check out origin/main)")
	}
	tags, err := git("tag", "--list", "v*")
	if err != nil {
		return err
	}
	if top := highest(strings.Fields(tags)); top != "" && !semverLess(top, v) {
		return fmt.Errorf("%s isn't above the latest release %s", v, top)
	}
	pinsFile, err := os.ReadFile(filepath.FromSlash(releaseSums))
	if err != nil {
		return err
	}
	if pf, err := parsePins(pinsFile); err != nil {
		return err
	} else if len(pf.tags[v]) > 0 {
		return fmt.Errorf("%s already pins %s", releaseSums, v)
	}
	example, err := os.ReadFile(ciExample)
	if err != nil {
		return err
	}
	newExample, err := setSAXRef(example, head)
	if err != nil {
		return err
	}
	if err := checkToolchain(); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "sax-release-prepare-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// Both builds are of head's source, stamped with it: the commit made below adds only the pins.
	st := stamp{v, head}
	sums, err := buildChecked(st, filepath.Join(tmp, "out"))
	if err != nil {
		return err
	}
	newPins, err := appendPins(pinsFile, v, sums)
	if err != nil {
		return err
	}
	edit := func(dir string) error {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(releaseSums)), newPins, 0o644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, filepath.FromSlash(ciExample)), newExample, 0o644)
	}
	again, err := buildFreshWith(st, edit)
	if err != nil {
		return err
	}
	if !bytes.Equal(sums, again) {
		return fmt.Errorf("not reproducible: a build of the pinned tree in a fresh worktree gave other sums:\n%s", again)
	}
	if err := edit("."); err != nil {
		return restorePins(err)
	}
	msg := fmt.Sprintf("chore(release): %s pins its CI example and binary sums", v)
	if _, err := git("commit", "-q", "-m", msg, "--", releaseSums, ciExample); err != nil {
		return restorePins(err)
	}
	fmt.Print(string(sums))
	fmt.Printf("committed %s's pins (the same sums from a fresh worktree of the pinned tree). Push it to a release branch (git push origin HEAD:release/%s), wait for its merge-gate check, then to main (git push origin HEAD:main), then: go run ./tools/release root %s\n", v, v, v)
	return nil
}

// restorePins puts the two files prepare writes back as HEAD has them, and returns err.
func restorePins(err error) error {
	if _, rerr := git("checkout", "HEAD", "--", releaseSums, ciExample); rerr != nil {
		return fmt.Errorf("%w; and %s and %s couldn't be restored: %v", err, releaseSums, ciExample, rerr)
	}
	return err
}
