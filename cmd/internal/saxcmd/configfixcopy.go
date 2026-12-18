package saxcmd

// config check --fix's working copy: what config check reads, copied by content into a folder
// of its own, so the edits and their checks never reach the config's folder until they're
// written (configfix.go).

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

	"gopkg.in/yaml.v3"
)

// The most --fix copies of a config's folder to check its edits on: past it, it refuses.
const (
	maxFixCopyEntries = 100_000
	maxFixCopyBytes   = 1 << 30
)

// inputCopy copies, from the config's folder into the working copy, what config check reads: the
// root file, its includes, each case's repo/<name> and setup_files folder, preference.repo, and
// each test's record_file, as the working copy names them (sync, again after each fix), each
// folder whole (.git and node_modules too: the folders' checks and digests read them). It
// reads only through a root on the folder and writes only through a root on the copy, and
// copies by content: the copy holds plain files and folders only, so no edit or check made in
// it reaches outside it (hard links between its files are kept, as config check reads them). A
// record file is read as the tests read it, through a link that stays in the folder; anywhere
// else a link (or anything but a plain file or folder, or anything it can't read) refuses --fix,
// since the copy couldn't read as config check reads the folder.
type inputCopy struct {
	from, to, root string
	done           map[string]bool
	entries        int
	bytes          int64
	dst            *os.Root
	ids            map[[2]uint64]string // each regular file copied, by its identity, the first name it was copied as
}

// fixInput is a file or folder config check reads, by its name in the config's folder (with /);
// follow is whether its readers follow links inside the folder (a test's record file).
type fixInput struct {
	name   string
	follow bool
}

// sync copies what the working copy names that isn't copied yet, until nothing new is named.
func (c *inputCopy) sync() error {
	src, err := os.OpenRoot(c.from)
	if err != nil {
		return err
	}
	defer src.Close()
	if c.dst, err = os.OpenRoot(c.to); err != nil {
		return err
	}
	defer func() { c.dst.Close(); c.dst = nil }()
	for {
		// The root first; what it and its includes name once they're in the copy.
		ins := append([]fixInput{{name: c.root}}, fixInputs(c.dst, c.root)...)
		progressed := false
		for _, in := range ins {
			if c.done[path.Clean(in.name)] {
				continue
			}
			progressed = true
			if err := c.copy(src, in); err != nil {
				return err
			}
		}
		if !progressed {
			return nil
		}
	}
}

// fixRel reports whether name is a path inside the config's folder as config check reads one:
// relative, with /, no NUL, never climbing out with "..", and not the folder itself.
func fixRel(name string) bool {
	switch {
	case name == "", strings.ContainsRune(name, 0), strings.Contains(name, `\`),
		path.IsAbs(name), filepath.IsAbs(name), filepath.VolumeName(name) != "":
		return false
	}
	if slices.Contains(strings.Split(name, "/"), "..") {
		return false
	}
	return path.Clean(name) != "."
}

// unreadable is --fix's refusal of a file or folder among what config check reads that it can't
// read: the copy can't leave it out, since config check on the folder says it can't be read.
func unreadable(name string, err error) error {
	return fmt.Errorf("refused: %s can't be read (%v): --fix checks its edits on a copy of what config check reads; make it readable, or make the fixes by hand", name, errors.Unwrap(err))
}

// linkRefused is --fix's refusal of a link (or anything but a plain file or folder) among what
// config check reads.
func linkRefused(name, what string) error {
	return fmt.Errorf("refused: %s is %s: --fix checks its edits on a copy of the config's files and copies only plain files and folders; make it one (config check reads no link there either), or make the fixes by hand", name, what)
}

// copy copies one named file or folder from src into the working copy. One that isn't there, or
// whose name config check refuses, is left out (config check says so in the copy too).
func (c *inputCopy) copy(src *os.Root, in fixInput) error {
	clean := path.Clean(in.name)
	if c.done[clean] {
		return nil
	}
	c.done[clean] = true
	if !fixRel(in.name) {
		return nil
	}
	if in.follow {
		return c.file(src, clean, true)
	}
	segs := strings.Split(clean, "/")
	for i := range segs {
		at := strings.Join(segs[:i+1], "/")
		fi, err := src.Lstat(filepath.FromSlash(at))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return unreadable(at, err)
		case fi.Mode()&fs.ModeSymlink != 0:
			return linkRefused(at, "a symbolic link")
		case fi.Mode().IsRegular():
			// The file itself, or a file in the way of a folder: config check finds it there.
			return c.file(src, at, false)
		case !fi.IsDir():
			return linkRefused(at, "not a plain file or folder")
		}
	}
	sub, err := src.OpenRoot(filepath.FromSlash(clean))
	if err != nil {
		return unreadable(clean, err)
	}
	defer sub.Close()
	return fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return unreadable(path.Join(clean, p), err)
		}
		at := clean
		if p != "." {
			at = clean + "/" + p
		}
		switch t := d.Type(); {
		case t&fs.ModeSymlink != 0:
			return linkRefused(at, "a symbolic link")
		case d.IsDir():
			if err := c.count(0); err != nil {
				return err
			}
			return c.dst.MkdirAll(filepath.FromSlash(at), 0o700)
		case t.IsRegular():
			return c.file(src, at, false)
		}
		return linkRefused(at, "not a plain file or folder")
	})
}

func (c *inputCopy) count(n int64) error {
	c.entries++
	c.bytes += n
	if c.entries > maxFixCopyEntries || c.bytes > maxFixCopyBytes {
		return fmt.Errorf("the config's files and folders are over %d files or %d MiB: --fix checks its edits on a copy of them", maxFixCopyEntries, maxFixCopyBytes>>20)
	}
	return nil
}

// file copies the regular file name by its content (a link at its end followed only with
// follow, and then only inside src); anything else is left out.
func (c *inputCopy) file(src *os.Root, name string, follow bool) error {
	flags := os.O_RDONLY | oNonblock
	if !follow {
		flags |= oNoFollow
	}
	f, err := src.OpenFile(filepath.FromSlash(name), flags, 0)
	switch {
	case err != nil && (follow || errors.Is(err, fs.ErrNotExist)):
		return nil // a record config check can't read either: left out, and it says so
	case err != nil:
		return unreadable(name, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	if dir := path.Dir(name); dir != "." {
		if err := c.dst.MkdirAll(filepath.FromSlash(dir), 0o700); err != nil {
			return err
		}
	}
	// A file already copied under another name (a hard link) is linked to it in the copy too:
	// config check reads two names of one file as one (an include listed twice).
	id, known := fileID(fi)
	if first, ok := c.ids[id]; known && ok {
		if err := c.count(0); err != nil {
			return err
		}
		if _, err := c.dst.Lstat(filepath.FromSlash(name)); err == nil {
			return nil
		}
		return c.dst.Link(filepath.FromSlash(first), filepath.FromSlash(name))
	}
	if err := c.count(fi.Size()); err != nil {
		return err
	}
	if known {
		if c.ids == nil {
			c.ids = map[[2]uint64]string{}
		}
		c.ids[id] = name
	}
	out, err := c.dst.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|oNoFollow, fi.Mode().Perm()&0o700|0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(f, fi.Size()))
	return errors.Join(err, out.Close())
}

// fixInputs are what config check reads beside the root file, as the working copy's files name
// them: the includes, each case's repo/<name> and setup_files, preference.repo (or pick.repo),
// and each test's and guard test's record_file. Each file is read through the copy's root (a
// plain file, at most a whole config's size); a name config check would refuse is left out, as
// is anything a file YAML can't read yet names.
func fixInputs(dst *os.Root, rootName string) []fixInput {
	var out []fixInput
	add := func(name string, follow bool) {
		if fixRel(name) {
			out = append(out, fixInput{name: name, follow: follow})
		}
	}
	parse := func(name string) *yaml.Node {
		if !fixRel(name) {
			return nil
		}
		b, err := readConfigFile(dst, name)
		if err != nil {
			return nil
		}
		var doc yaml.Node
		if yaml.Unmarshal(b, &doc) != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
			return nil
		}
		return doc.Content[0]
	}
	get := func(m *yaml.Node, key string) *yaml.Node {
		if m == nil || m.Kind != yaml.MappingNode {
			return nil
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return m.Content[i+1]
			}
		}
		return nil
	}
	items := func(n *yaml.Node) []*yaml.Node {
		if n == nil || n.Kind != yaml.SequenceNode {
			return nil
		}
		return n.Content
	}
	text := func(n *yaml.Node) string {
		if n == nil || n.Kind != yaml.ScalarNode {
			return ""
		}
		return n.Value
	}
	files := []*yaml.Node{parse(rootName)}
	for _, inc := range items(get(files[0], "include")) {
		if t := text(inc); fixRel(t) {
			add(t, false)
			files = append(files, parse(t))
		}
	}
	for _, f := range files {
		for _, c := range items(get(f, "cases")) {
			if r := text(get(c, "repo")); r != "" && !strings.Contains(r, "/") {
				add("repo/"+r, false)
			}
			add(text(get(c, "setup_files")), false)
		}
		for _, k := range []string{"preference", "pick"} {
			add(text(get(get(f, k), "repo")), false)
		}
		for _, k := range []string{"tests", "guard_tests"} {
			for _, t := range items(get(f, k)) {
				add(text(get(t, "record_file")), true)
			}
		}
	}
	return out
}
