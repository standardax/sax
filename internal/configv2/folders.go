package configv2

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/refpatch"
	"github.com/standardax/sax/saxasset"
)

// folderNameRE is what a folder sax names for a case may be called (hosted's sample and asset names take the same).
var folderNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// FolderName is the folder (or file) name sax gives what belongs to case id, such as a recorded sample: the ID with
// "/" as "-", cut to 54 characters, then "-" and the first 8 hex digits of the ID's SHA-256. Two IDs never share one.
func FolderName(id string) string {
	sum := sha256.Sum256([]byte(id))
	s := strings.ReplaceAll(id, "/", "-")
	if len(s) > 54 {
		s = strings.TrimRight(s[:54], "-")
	}
	return s + "-" + hex.EncodeToString(sum[:4])
}

// checkReferences reads each case's reference folder (reference: <name>, reference/<name>) and checks it against the
// case's shape (§8.2): a case without a starter repo plays its reference's start.sh in the agent's place; one with a
// repo (or repo_git) applies its app.patch, a unified diff against the repo, whose every path must stay inside it. A
// reference holds plain files and folders only, and no archive. Read through an os.Root on the config's folder; a
// symbolic link on the way is refused (V-PATH). It changes nothing in the expansion: a reference's digest is among the
// assets (hashAssets).
func checkReferences(src *Source, d *diags) {
	var root *os.Root
	defer func() {
		if root != nil {
			root.Close()
		}
	}()
	for _, c := range itemsOf(src.Root.Get("cases")) {
		n := c.Get("reference")
		if n == nil {
			continue
		}
		name, ok := n.Text()
		if !ok || !folderNameRE.MatchString(name) {
			continue // the expander says so
		}
		if root == nil {
			r, err := os.OpenRoot(src.Dir)
			if err != nil {
				return // resolve says so
			}
			root = r
		}
		build := c.Has("repo") || c.Has("repo_git")
		rel := "reference/" + name
		if link := symlinkOn(root, rel); link != "" {
			d.errAt(n, "V-PATH", fmt.Sprintf("%s: %s is a symbolic link; a reference is read only through plain folders", rel, link), "make "+link+" a plain folder inside the config's folder")
			continue
		}
		fi, err := root.Lstat(filepath.FromSlash(rel))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			d.errAt(n, "V-REFERENCE", rel+" isn't there", referenceFix(build))
			continue
		case err != nil:
			d.errAt(n, "V-READ", fmt.Sprintf("%s can't be read: %v", rel, err), "")
			continue
		case !fi.IsDir():
			d.errAt(n, "V-REFERENCE", rel+" isn't a folder", referenceFix(build))
			continue
		}
		if why := checkReference(root, rel, build); why != "" {
			d.errAt(n, "V-REFERENCE", fmt.Sprintf("%s %s", rel, why), referenceFix(build))
		}
	}
}

func referenceFix(build bool) string {
	if build {
		return "a case with a starter repo has reference/<case>/app.patch: git diff of the finished app against repo/<name>"
	}
	return "a case without a starter repo has reference/<case>/start.sh: the steps an agent would take, with sax-ref"
}

// The bounds of a reference's walk.
const (
	maxReferenceEntries = 500
	maxReferenceDepth   = 8
)

// checkReference says why the reference folder rel inside root doesn't fit its case's shape ("" when it does): plain
// files and folders only, no archive, at most maxReferenceEntries entries; a build case's has app.patch (a patch whose
// paths stay inside the repo: refpatch.Check) and no start.sh; another case's has start.sh.
func checkReference(root *os.Root, rel string, build bool) string {
	seen := 0
	var walk func(dir string, depth int) string
	walk = func(dir string, depth int) string {
		f, err := root.OpenFile(filepath.FromSlash(dir), os.O_RDONLY|oNonblock, 0)
		if err != nil {
			return "can't be opened (" + dir + ")"
		}
		entries, err := f.ReadDir(maxReferenceEntries - seen + 1)
		f.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return "can't be read (" + dir + ")"
		}
		for _, en := range entries {
			if seen++; seen > maxReferenceEntries {
				return fmt.Sprintf("holds more than %d files and folders", maxReferenceEntries)
			}
			p := path.Join(dir, en.Name())
			switch t := en.Type(); {
			case t&fs.ModeSymlink != 0:
				return "holds a symbolic link (" + p + "): a reference holds plain files and folders"
			case t.IsDir():
				if depth >= maxReferenceDepth {
					return fmt.Sprintf("has more than %d levels of folders", maxReferenceDepth)
				}
				if why := walk(p, depth+1); why != "" {
					return why
				}
			case t.IsRegular():
				if saxasset.NestedArchive(en.Name()) {
					return "holds an archive (" + p + "): put its files in the folder itself"
				}
			default:
				return "holds something that isn't a plain file or folder (" + p + ")"
			}
		}
		return ""
	}
	if why := walk(rel, 1); why != "" {
		return why
	}
	has := func(name string) bool {
		fi, err := root.Lstat(filepath.FromSlash(rel + "/" + name))
		return err == nil && fi.Mode().IsRegular()
	}
	if !build {
		if !has("start.sh") {
			return "has no start.sh"
		}
		if has("app.patch") {
			return "has app.patch, which is a build case's reference: this case has no starter repo"
		}
		return ""
	}
	if has("start.sh") {
		return "has start.sh: a build case's reference is app.patch, the finished app as a diff against its starter repo"
	}
	if !has("app.patch") {
		return "has no app.patch"
	}
	f, err := root.OpenFile(filepath.FromSlash(rel+"/app.patch"), os.O_RDONLY|oNonblock, 0)
	if err != nil {
		return "app.patch can't be opened"
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, refpatch.MaxBytes+1))
	if err != nil {
		return "app.patch can't be read"
	}
	if why := refpatch.Check(b); why != "" {
		return "app.patch " + why
	}
	return ""
}
