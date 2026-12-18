package configv2

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// The files that make a folder an app (§3): a case that copies one in is a build. isManifest
// also takes requirements*.txt and *.csproj.
var appManifests = []string{"package.json", "pyproject.toml", "go.mod", "Gemfile", "composer.json", "Cargo.toml", "pom.xml", "Pipfile"}

func isManifest(name string) bool {
	matched, _ := filepath.Match("requirements*.txt", name)
	return matched || slices.Contains(appManifests, name) || strings.HasSuffix(name, ".csproj")
}

// The lockfiles V-PREPARE knows, with the command that installs from each.
var lockfiles = []struct{ file, cmd string }{
	{"package-lock.json", "[[npm, ci, --ignore-scripts, --no-audit, --no-fund]] (drop --ignore-scripts if a dependency builds native code)"},
	{"pnpm-lock.yaml", "[[pnpm, install, --frozen-lockfile, --ignore-scripts]]"},
	{"yarn.lock", "[[yarn, install, --frozen-lockfile, --ignore-scripts]]"},
	{"uv.lock", "[[uv, sync, --frozen]]"},
	{"poetry.lock", "[[poetry, install, --no-root]]"},
	{"go.sum", "[[go, mod, download]]"},
}

// resolve reads what the config names in its folder, never into the expansion: a starter
// repo's lockfile (V-PREPARE) and the app manifests setup files carry (V-REPO-EXERCISE). It reads
// only through an os.Root on the config's folder: a path that is absolute, climbs out with "..", or
// has a symbolic link on it is refused (V-PATH), never read.
func resolve(src *Source) Diagnostics {
	var d diags
	var root *os.Root
	// open is the config folder's root, opened once; nil (with a V-READ) when it can't be.
	open := func(at *Node) *os.Root {
		if root == nil {
			r, err := os.OpenRoot(src.Dir)
			if err != nil {
				d.errAt(at, "V-READ", "the config's folder: "+err.Error(), "")
				return nil
			}
			root = r
		}
		return root
	}
	defer func() {
		if root != nil {
			root.Close()
		}
	}()
	for _, c := range itemsOf(src.Root.Get("cases")) {
		if r := c.Get("repo"); r != nil {
			if name, ok := r.Text(); ok && repoNameRE.MatchString(name) {
				if rt := open(r); rt == nil {
					return d.result()
				} else if link := symlinkOn(rt, "repo/"+name); link != "" {
					d.errAt(r, "V-PATH", fmt.Sprintf("repo/%s: %s is a symbolic link; a repo is read only through plain folders", name, link), "make "+link+" a plain folder inside the config's folder")
				} else if sub, why := openRepo(rt, name); why != "" {
					d.errAt(r, "V-PATH", fmt.Sprintf("repo/%s %s", name, why), "make repo/"+name+" a plain folder inside the config's folder")
				} else if sub != nil {
					if !c.Has("prepare") {
						for _, lf := range lockfiles {
							if fi, err := sub.Lstat(lf.file); err == nil && fi.Mode().IsRegular() {
								d.errAt(c, "V-PREPARE", fmt.Sprintf("repo/%s has %s and the case has no prepare", name, lf.file), "add prepare: "+lf.cmd)
								break
							}
						}
					}
					sub.Close()
				}
			}
		}
		if g := c.Get("grading"); g != nil {
			if name, ok := g.Text(); ok && repoNameRE.MatchString(name) {
				rel := "grading/" + name
				if rt := open(g); rt == nil {
					return d.result()
				} else if link := symlinkOn(rt, rel); link != "" {
					d.errAt(g, "V-PATH", fmt.Sprintf("%s: %s is a symbolic link; grading commands are read only through plain folders", rel, link), "make "+link+" a plain folder inside the config's folder")
				} else if why := checkFolder(rt, rel); why != "" {
					d.errAt(g, "V-PATH", fmt.Sprintf("%s %s", rel, why), "make "+rel+" a plain folder inside the config's folder")
				} else if _, err := rt.Lstat(filepath.FromSlash(rel)); errors.Is(err, fs.ErrNotExist) {
					d.errAt(g, "V-PATH", rel+" isn't there", "make "+rel+", holding the grading commands")
				}
			}
		}
		sf := c.Get("setup_files")
		if sf == nil {
			continue
		}
		rel, ok := sf.Text()
		if !ok {
			continue // V-TYPE says so
		}
		clean, why := folderPath(rel)
		if why != "" {
			d.errAt(sf, "V-PATH", fmt.Sprintf("setup_files %q: %s", rel, why), "name a folder inside the config's folder, such as setup/")
			continue
		}
		rt := open(sf)
		if rt == nil {
			return d.result()
		}
		if link := symlinkOn(rt, clean); link != "" {
			d.errAt(sf, "V-PATH", fmt.Sprintf("setup_files %q: %s is a symbolic link; setup files are read only through plain folders", rel, link), "make "+link+" a plain folder inside the config's folder")
			continue
		}
		if why := checkFolder(rt, clean); why != "" {
			d.errAt(sf, "V-PATH", fmt.Sprintf("setup_files %q %s", rel, why), "name a plain folder inside the config's folder")
			continue
		}
		if c.Has("exercise") {
			continue
		}
		name, incomplete := findManifest(rt, clean)
		switch {
		case name != "":
			d.errAt(sf, "V-REPO-EXERCISE", fmt.Sprintf("the setup files hold %s: an app, which only an exercise can prove", name),
				"add exercise: run: (sax starts the app and tries it as a user would)")
		case incomplete != "":
			// Without an exercise, an app among the setup files would be proved by its build-time
			// calls: the look for one must finish.
			d.errAt(sf, "V-SETUP-FILES", fmt.Sprintf("setup_files %q %s: sax can't tell whether it holds an app, which only an exercise can prove", rel, incomplete),
				"keep the setup files small and readable, or add an exercise")
		}
	}
	return d.result()
}

// The bounds of findManifest's walk.
const (
	maxSetupEntries = 2000
	maxSetupDepth   = 8
)

// findManifest is the first app manifest in the folder clean inside root, at any depth: its path
// under the folder ("" for none), and why the walk didn't finish ("" when it did): past
// maxSetupEntries entries or below maxSetupDepth folders, or a folder it couldn't open or read.
// It reads through root and never follows a symbolic link.
func findManifest(root *os.Root, clean string) (string, string) {
	seen, incomplete := 0, ""
	stop := func(why string) {
		if incomplete == "" {
			incomplete = why
		}
	}
	var walk func(dir string, depth int) string
	walk = func(dir string, depth int) string {
		f, err := root.OpenFile(filepath.FromSlash(dir), os.O_RDONLY|oNonblock, 0)
		if err != nil && dir == clean && errors.Is(err, fs.ErrNotExist) {
			return "" // not there (yet): nothing to copy in, and other checks say so
		}
		if err != nil {
			stop(fmt.Sprintf("has a folder sax can't open (%s)", dir))
			return ""
		}
		entries, err := f.ReadDir(maxSetupEntries - seen + 1)
		f.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			stop(fmt.Sprintf("has a folder sax can't read (%s)", dir))
			if len(entries) == 0 {
				return ""
			}
		}
		var dirs []string
		for _, en := range entries {
			if seen++; seen > maxSetupEntries {
				stop(fmt.Sprintf("holds more than %d entries", maxSetupEntries))
				return ""
			}
			name := en.Name()
			if en.Type()&fs.ModeSymlink != 0 {
				continue
			}
			if en.Type().IsRegular() && isManifest(name) {
				return strings.TrimPrefix(path.Join(dir, name), clean+"/")
			}
			if en.IsDir() {
				if depth >= maxSetupDepth {
					stop(fmt.Sprintf("has more than %d levels of folders", maxSetupDepth))
					continue
				}
				dirs = append(dirs, path.Join(dir, name))
			}
		}
		for _, sub := range dirs {
			if m := walk(sub, depth+1); m != "" {
				return m
			}
		}
		return ""
	}
	return walk(clean, 1), incomplete
}

// folderPath is rel cleaned, or why it can't name a folder inside the config's: it must be
// relative, with / between folders, never climb out with "..", and not be the config's folder
// itself (whose files, the config's own among them, would be copied in).
func folderPath(rel string) (string, string) {
	switch {
	case rel == "":
		return "", "empty"
	case strings.ContainsRune(rel, 0):
		return "", "holds a NUL byte"
	case strings.Contains(rel, `\`):
		return "", "use / between folders"
	case path.IsAbs(rel) || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "":
		return "", "an absolute path: name it relative to the config's folder"
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", "leaves the config's folder (..)"
		}
	}
	clean := path.Clean(rel)
	if clean == "." {
		return "", "is the config's folder itself, whose files (the config among them) would be copied in"
	}
	return clean, ""
}

// symlinkOn is the first part of the path clean, inside root, that is a symbolic link ("" for
// none, or for a path not there). A link that stays inside isn't followed either: the run copies
// setup files and repos from plain folders.
func symlinkOn(root *os.Root, clean string) string {
	segs := strings.Split(clean, "/")
	for i := range segs {
		p := strings.Join(segs[:i+1], "/")
		fi, err := root.Lstat(filepath.FromSlash(p))
		if err != nil {
			return ""
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return p
		}
	}
	return ""
}

// checkFolder says why the folder clean names inside root can't be one a run copies in ("" when
// it can, or when it isn't there: later checks say so). It opens it without waiting (a FIFO
// named there never blocks), checks it is a folder, and reads one entry.
func checkFolder(root *os.Root, clean string) string {
	f, err := root.OpenFile(filepath.FromSlash(clean), os.O_RDONLY|oNonblock, 0)
	if err != nil {
		return notInside(err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.IsDir() {
		return "isn't a folder"
	}
	if _, err := f.ReadDir(1); err != nil && !errors.Is(err, io.EOF) {
		return "can't be read: " + err.Error()
	}
	return ""
}

// openRepo opens repo/<name> inside root as a root of its own: nil and no why when it isn't
// there; a why when it leads outside the root or can't be opened.
func openRepo(root *os.Root, name string) (*os.Root, string) {
	sub, err := root.OpenRoot(filepath.Join("repo", name))
	if err != nil {
		return nil, notInside(err)
	}
	return sub, ""
}

// notInside is why a path inside an os.Root couldn't be opened: "" when it isn't there. os.Root
// doesn't export its escape error, so every other failure (a symbolic link leading outside the
// folder among them) is refused alike.
func notInside(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ""
	case errors.Is(err, syscall.ENOTDIR):
		return "isn't a folder"
	}
	return "leads outside the config's folder (a symbolic link) or can't be read"
}
