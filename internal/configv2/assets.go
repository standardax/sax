package configv2

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Asset is a folder a v2 config names that a run copies in: a case's starting repo
// (repo/<name>), its setup files, or the pick study's starter folder (preference.repo). Its
// digest covers every entry's path, type, whether a file is executable, and contents (a link's
// text, never followed), read through an os.Root on the config's folder; .git is left out, as
// the case hash leaves it out. Other mode bits aren't covered: a checkout's umask sets them, and
// the run's copy doesn't keep them. The digest is the folder when the config loaded: a run
// copies the folder when it starts.
type Asset struct {
	Kind   string `json:"kind"` // "repo", "setup_files" or "preference_repo"
	Name   string `json:"name"` // its path in the config's folder, with '/'
	SHA256 string `json:"sha256"`
}

// absentAsset is the digest of a folder that isn't there (yet): other checks say so, and the
// identity changes when it appears. largeAsset is a folder past the caps: its contents aren't
// in the identity (W-ASSET-LARGE says so), its name is.
const (
	absentAsset = "absent"
	largeAsset  = "uncovered: over the caps"
)

// What an asset's digest reads, at most (variables for the tests).
var (
	maxAssetEntries       = 100_000
	maxAssetBytes   int64 = 1 << 30
)

// hashAssets digests every folder the config's cases name, once each, and says which each case
// uses. Paths resolve refuses (V-PATH) are left out: the config doesn't load.
func hashAssets(src *Source, d *diags) (all []Asset, byCase map[string][]Asset) {
	byCase = map[string][]Asset{}
	seen := map[string]Asset{}
	var root *os.Root
	defer func() {
		if root != nil {
			root.Close()
		}
	}()
	digest := func(at *Node, kind, name string) (Asset, bool) {
		key := kind + " " + name
		if a, ok := seen[key]; ok {
			return a, true
		}
		if root == nil {
			r, err := os.OpenRoot(src.Dir)
			if err != nil {
				return Asset{}, false // resolve says so
			}
			root = r
		}
		a := Asset{Kind: kind, Name: name}
		sum, why := hashFolder(root, name)
		switch {
		case why == absentAsset:
			a.SHA256 = absentAsset
		case why == "a symbolic link":
			// resolve refuses it (V-PATH), or says it isn't a folder; one that became a link
			// since is refused here, never left out of the identity.
			d.errAt(at, "V-PATH", fmt.Sprintf("%s is a symbolic link or not a folder: a folder a run copies in is a plain folder", name),
				"make it a plain folder inside the config's folder")
			return Asset{}, false
		case strings.HasPrefix(why, "over "):
			a.SHA256 = largeAsset
			d.warnAt(at, "W-ASSET-LARGE", fmt.Sprintf("%s is %s: its files aren't in the identity a plan binds to, only its name", name, why),
				"keep what the run doesn't need (dependencies, build output) out of the folder")
		case why != "":
			d.errAt(at, "V-READ", fmt.Sprintf("%s can't be read to hash it: %s", name, why), "")
			return Asset{}, false
		default:
			a.SHA256 = sum
		}
		seen[key] = a
		all = append(all, a)
		return a, true
	}
	for _, c := range itemsOf(src.Root.Get("cases")) {
		id, _ := c.Get("id").Text()
		if r := c.Get("repo"); r != nil {
			if name, ok := r.Text(); ok && repoNameRE.MatchString(name) {
				if a, ok := digest(r, "repo", "repo/"+name); ok {
					byCase[id] = append(byCase[id], a)
				}
			}
		}
		if sf := c.Get("setup_files"); sf != nil {
			if rel, ok := sf.Text(); ok {
				if clean, why := folderPath(rel); why == "" {
					if a, ok := digest(sf, "setup_files", clean); ok {
						byCase[id] = append(byCase[id], a)
					}
				}
			}
		}
	}
	if n := src.Root.Get("preference").Get("repo"); n != nil {
		if rel, ok := n.Text(); ok {
			if clean, why := folderPath(rel); why == "" {
				digest(n, "preference_repo", clean)
			}
		}
	}
	slices.SortFunc(all, func(a, b Asset) int { return strings.Compare(a.Kind+" "+a.Name, b.Kind+" "+b.Name) })
	return all, byCase
}

// hashFolder is the digest of the folder name inside root, or why there's none: absentAsset when
// it isn't there, "over ..." past the caps, anything else when it can't be read (a symbolic link
// on the way to it, among them: resolve refuses those).
func hashFolder(root *os.Root, name string) (string, string) {
	if link := symlinkOn(root, name); link != "" {
		return "", "a symbolic link"
	}
	sub, err := root.OpenRoot(filepath.FromSlash(name))
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", absentAsset
		case errors.Is(err, syscall.ENOTDIR):
			return "", "a symbolic link" // not a folder: resolve says so
		}
		return "", err.Error()
	}
	defer sub.Close()
	h := sha256.New()
	entries, total := 0, int64(0)
	err = fs.WalkDir(sub.FS(), ".", func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if entries++; entries > maxAssetEntries {
			return fmt.Errorf("over %d files and folders", maxAssetEntries)
		}
		rel := filepath.FromSlash(p)
		switch t := de.Type(); {
		case de.IsDir():
			if de.Name() == ".git" {
				return fs.SkipDir
			}
			fmt.Fprintf(h, "dir %s\n", strconv.Quote(p))
		case t&fs.ModeSymlink != 0:
			link, err := sub.Readlink(rel)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "link %s %s\n", strconv.Quote(p), strconv.Quote(link))
		case t.IsRegular():
			f, err := sub.OpenFile(rel, os.O_RDONLY|oNonblock, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			fi, err := f.Stat()
			if err != nil {
				return err
			}
			if !fi.Mode().IsRegular() {
				return fmt.Errorf("%s changed while it was read", p)
			}
			if total += fi.Size(); total > maxAssetBytes {
				return fmt.Errorf("over %d MiB", maxAssetBytes>>20)
			}
			fmt.Fprintf(h, "file %s %t %d\n", strconv.Quote(p), fi.Mode().Perm()&0o100 != 0, fi.Size())
			if n, err := io.CopyN(h, f, fi.Size()); err != nil || n != fi.Size() {
				return fmt.Errorf("%s changed while it was read", p)
			}
		default:
			fmt.Fprintf(h, "other %s %s\n", strconv.Quote(p), t.Type().String())
		}
		return nil
	})
	if err != nil {
		return "", err.Error()
	}
	return hex.EncodeToString(h.Sum(nil)), ""
}

// digestOf is an expansion's digest: the defaults it was expanded with, the sax that expanded
// it, the folders it copies in, and its document.
func digestOf(doc []byte, assets []Asset, rev string) string {
	h := sha256.New()
	fmt.Fprintf(h, "defaults_rev %d\n", DefaultsRev)
	fmt.Fprintf(h, "sax %s\n", strconv.Quote(rev))
	for _, a := range assets {
		fmt.Fprintf(h, "asset %s %s %s\n", a.Kind, strconv.Quote(a.Name), a.SHA256)
	}
	fmt.Fprintf(h, "document %d\n", len(doc))
	h.Write(doc)
	return hex.EncodeToString(h.Sum(nil))
}

// CaseIdentity is what a v2 case's hash (sax.lock) covers beyond the v1 case it expands to: the
// defaults it was expanded with and the digests of the folders it copies in. A v1 case has none.
func (x *Expansion) CaseIdentity(id string) string {
	if x == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "defaults_rev %d\n", DefaultsRev)
	for _, a := range x.CaseAssets[id] {
		fmt.Fprintf(&b, "asset %s %s %s\n", a.Kind, strconv.Quote(a.Name), a.SHA256)
	}
	return b.String()
}
