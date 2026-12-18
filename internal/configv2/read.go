package configv2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// What one load reads, at most (SPEC §2.1). v1's own cap on a config is 4 MiB; a v2 config's
// expansion is held to it too.
const (
	MaxFileBytes      = 256 << 10
	MaxTotalBytes     = 512 << 10
	MaxFiles          = 64
	MaxDepth          = 64
	MaxScalarBytes    = 64 << 10
	MaxNodes          = 100_000
	MaxExpansionBytes = 4 << 20
)

// File is one file of a config: the root or an include.
type File struct {
	// Name is the file's path relative to the config root, with '/' separators.
	Name  string
	Bytes []byte
	Root  *Node
}

// Source is a v2 config as read: its files, and the tree they merge into.
type Source struct {
	// Dir is the config root: the folder holding the root file. Includes and folders are inside it.
	Dir string
	// Files are the root file, then each include in the order listed.
	Files []*File
	// Root is the merged tree: the root file's keys, with each include's added (§2.2). It has no
	// include key.
	Root *Node
	// SetBy is, for each top-level key, the file that set it (the first, for a list field).
	SetBy map[string]string
}

// The top-level keys only the root file may hold, and the fields whose values from several
// files are concatenated, or that one file alone may set.
var (
	rootOnly   = []string{"version", "product", "api", "include"}
	listFields = []string{"cases", "guards", "secret_formats", "not_secrets", "keys", "tests", "guard_tests"}
	mapFields  = []string{"patterns", "step_sets", "standard"}
)

// Read reads the v2 config at path and its includes, and merges them. A problem stops the read
// where it is: the diagnostics say what, and the Source is nil when one is an error.
func Read(file string) (*Source, Diagnostics) {
	var d diags
	abs, err := filepath.Abs(file)
	if err != nil {
		d.errPos(Pos{File: file}, "", "V-READ", err.Error(), "")
		return nil, d.result()
	}
	src := &Source{Dir: filepath.Dir(abs), SetBy: map[string]string{}}
	lim := &limits{nodes: MaxNodes, maxScalar: MaxScalarBytes, maxDepth: MaxDepth}
	name := filepath.Base(abs)
	if fi, err := os.Stat(abs); err == nil && !fi.Mode().IsRegular() {
		d.errPos(Pos{File: name}, "", "V-READ", name+" isn't a file", "")
		return nil, d.result()
	}
	b, err := readCapped(func() (*os.File, error) { return os.Open(abs) }, name)
	if err != nil {
		d.errPos(Pos{File: name}, "", "V-READ", err.Error(), "")
		return nil, d.result()
	}
	root := parse(name, b, lim, &d)
	if root == nil {
		return nil, d.result()
	}
	if root.Kind != Map {
		d.errAt(root, "V-TYPE", "a config is a map of keys, not "+root.Kind.String(), "start it with version: 2")
		return nil, d.result()
	}
	if v := root.Get("version"); v == nil {
		d.errPos(Pos{File: name, Line: 1, Col: 1}, "version", "V-VERSION", "a v2 config starts with version: 2", "add version: 2 as its first line")
		return nil, d.result()
	} else if s, ok := versionOf(v); s != 2 || !ok {
		d.errAt(v, "V-VERSION", fmt.Sprintf("version: %s isn't a config version this file can be", v.Raw),
			"use version: 2 here; a v1 config is JSON with no version")
		return nil, d.result()
	}
	src.Files = append(src.Files, &File{Name: name, Bytes: b, Root: root})
	total := len(b)

	if inc := root.Get("include"); inc != nil {
		if inc.Kind != List {
			d.errAt(inc, "V-TYPE", "include is a list of file names, not "+inc.Kind.String(), "write include: [cases/ops.yaml]")
			return nil, d.result()
		}
		var dirRoot *os.Root
		seen := map[string]Pos{}
		var infos []os.FileInfo // each included file, to refuse one listed under two spellings
		for _, it := range inc.Items {
			rel, ok := it.Text()
			if !ok {
				d.errAt(it, "V-TYPE", "an include is a file name, not "+it.Kind.String(), "")
				continue
			}
			clean, why := includePath(rel)
			if why != "" {
				d.errAt(it, "V-INCLUDE", fmt.Sprintf("include %q: %s", rel, why), "name a file inside the config's folder, such as cases/ops.yaml")
				continue
			}
			if clean == name {
				d.errAt(it, "V-INCLUDE", fmt.Sprintf("include %q is the root file itself", rel), "remove it")
				continue
			}
			if p, dup := seen[clean]; dup {
				d.add(Diagnostic{File: it.Pos.File, Line: it.Pos.Line, Col: it.Pos.Col, Code: "V-INCLUDE", Level: Error,
					Message: fmt.Sprintf("include %q is listed twice", rel), Fix: "list each file once",
					Related: []Related{{File: p.File, Line: p.Line, Note: "first listed here"}}})
				continue
			}
			seen[clean] = it.Pos
			if len(src.Files) > MaxFiles-1 {
				d.errAt(it, "V-LIMIT", fmt.Sprintf("more than %d files in the config and its includes", MaxFiles), "merge some of them")
				return nil, d.result()
			}
			if dirRoot == nil {
				if dirRoot, err = os.OpenRoot(src.Dir); err != nil {
					d.errAt(it, "V-READ", err.Error(), "")
					return nil, d.result()
				}
				defer dirRoot.Close()
			}
			if why := noSymlinks(dirRoot, clean); why != "" {
				d.errAt(it, "V-INCLUDE", fmt.Sprintf("include %q: %s", rel, why), "")
				continue
			}
			if fi, err := dirRoot.Stat(filepath.FromSlash(clean)); err == nil {
				if slices.ContainsFunc(infos, func(o os.FileInfo) bool { return os.SameFile(o, fi) }) {
					d.errAt(it, "V-INCLUDE", fmt.Sprintf("include %q is a file already listed, under another spelling", rel), "list each file once")
					continue
				}
				infos = append(infos, fi)
			}
			ib, err := readCapped(func() (*os.File, error) { return dirRoot.Open(filepath.FromSlash(clean)) }, clean)
			if err != nil {
				d.errAt(it, "V-INCLUDE", fmt.Sprintf("include %q: %v", rel, err), "")
				continue
			}
			if total += len(ib); total > MaxTotalBytes {
				d.errAt(it, "V-LIMIT", fmt.Sprintf("the config and its includes are over %d KiB", MaxTotalBytes>>10), "")
				return nil, d.result()
			}
			n := parse(clean, ib, lim, &d)
			if n == nil {
				continue
			}
			if n.Kind != Map {
				d.errAt(n, "V-TYPE", "an included file is a map of top-level keys, not "+n.Kind.String(), "")
				continue
			}
			for _, k := range rootOnly {
				if n.Has(k) {
					d.errPos(n.KeyPos[k], k, "V-INCLUDE", fmt.Sprintf("%s is set only in the root file, %s", k, name), "move it there")
				}
			}
			src.Files = append(src.Files, &File{Name: clean, Bytes: ib, Root: n})
		}
	}
	if d.failed() {
		return nil, d.result()
	}
	src.Root = merge(src, &d)
	if d.failed() {
		return nil, d.result()
	}
	setPaths(src.Root, "")
	return src, d.result()
}

// parse reads one file by its name: YAML for .yaml and .yml, else JSON.
func parse(name string, b []byte, lim *limits, d *diags) *Node {
	switch strings.ToLower(path.Ext(name)) {
	case ".yaml", ".yml":
		return readYAML(name, b, lim, d)
	}
	n, err := readJSON(name, b, lim)
	if err != nil {
		var pe posError
		var le errLimit
		switch {
		case errors.As(err, &pe):
			d.errPos(pe.pos, "", "V-JSON", pe.msg, "")
		case errors.As(err, &le):
			if le.msg == "" {
				d.dropped++ // the node limit, reported once already: still a failure
			} else {
				d.errPos(Pos{File: name}, "", "V-LIMIT", le.msg, "")
			}
		default:
			d.errPos(Pos{File: name}, "", "V-JSON", err.Error(), "")
		}
		return nil
	}
	return n
}

// versionOf is a version node's value: 1 or 2, or 0 for anything else.
func versionOf(n *Node) (int, bool) {
	if n == nil {
		return 0, false
	}
	switch n.Raw {
	case "1":
		return 1, n.Kind == Number
	case "2":
		return 2, n.Kind == Number
	}
	return 0, true
}

// includePath checks an include's path and cleans it: relative, inside the root, no globs.
func includePath(rel string) (string, string) {
	switch {
	case rel == "":
		return "", "empty"
	case strings.ContainsAny(rel, `*?[`):
		return "", "globs aren't expanded: list each file"
	case strings.Contains(rel, `\`):
		return "", `use / between folders`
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
		return "", "not a file"
	}
	return clean, ""
}

// noSymlinks says why a path inside root isn't a plain path to a regular file: a symlink at any
// level, or not a file.
func noSymlinks(root *os.Root, clean string) string {
	segs := strings.Split(clean, "/")
	for i := range segs {
		p := strings.Join(segs[:i+1], "/")
		fi, err := root.Lstat(filepath.FromSlash(p))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "no such file in the config's folder"
			}
			return err.Error()
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Sprintf("%s is a symbolic link; includes are read only through plain folders and files", p)
		}
		if i == len(segs)-1 && !fi.Mode().IsRegular() {
			return "not a file"
		}
	}
	return ""
}

// readCapped opens and reads a file, refusing one over MaxFileBytes.
func readCapped(open func() (*os.File, error), name string) ([]byte, error) {
	f, err := open()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("no such file")
		}
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't a file", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFileBytes {
		return nil, fmt.Errorf("larger than %d KiB, the most a config file may be", MaxFileBytes>>10)
	}
	return b, nil
}

// merge joins the files' top-level keys (§2.2): list fields concatenate, root first; a map field
// and any other field may be set by one file only.
func merge(src *Source, d *diags) *Node {
	out := &Node{Kind: Map, Pos: src.Files[0].Root.Pos}
	for _, f := range src.Files {
		for _, k := range f.Root.Keys {
			if k == "include" {
				continue
			}
			v, at := f.Root.Fields[k], f.Root.KeyPos[k]
			prev := out.Get(k)
			switch {
			case prev == nil:
				if slices.Contains(listFields, k) && v.Kind == List {
					v = &Node{Kind: List, Pos: v.Pos, Items: slices.Clone(v.Items)}
				}
				out.set(k, at, v)
				src.SetBy[k] = f.Name
			case slices.Contains(listFields, k) && prev.Kind == List && v.Kind == List:
				prev.Items = append(prev.Items, v.Items...)
			default:
				first := out.KeyPos[k]
				what := "a field"
				if slices.Contains(mapFields, k) {
					what = "a map field"
				}
				d.add(Diagnostic{File: at.File, Line: at.Line, Col: at.Col, Code: "V-INCLUDE", Level: Error, Path: k,
					Message: fmt.Sprintf("%s is %s set in %s and %s; only one file may set it", k, what, first.File, at.File),
					Fix:     "keep it in one file",
					Related: []Related{{File: first.File, Line: first.Line, Note: "also set here"}}})
			}
		}
	}
	return out
}

// DetectVersion says which format a config's bytes are, by its name and its top-level version:
// 0 for a v1 document without one (it loads exactly as before), 1 or 2. A YAML file is v2 only.
// For a v1 JSON document with "version": 1, v1 is the document without that key.
func DetectVersion(name string, b []byte) (version int, v1 []byte, err error) {
	switch strings.ToLower(path.Ext(name)) {
	case ".yaml", ".yml":
		return 2, nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return 0, b, nil // not an object: the v1 loader says what's wrong
	}
	found, start, end := "", 0, 0
	for dec.More() {
		keyStart := skipSpace(b, int(dec.InputOffset()))
		t, err := dec.Token()
		if err != nil {
			return 0, b, nil
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return 0, b, nil
		}
		if k, _ := t.(string); k != "version" {
			continue
		}
		if found != "" {
			return 0, nil, errors.New(`"version" is given twice`)
		}
		found, start, end = strings.TrimSpace(string(raw)), keyStart, int(dec.InputOffset())
	}
	switch found {
	case "":
		return 0, b, nil
	case "2":
		return 2, nil, nil
	case "1":
		return 1, cutMember(b, start, end), nil
	}
	return 0, nil, fmt.Errorf("version: %s isn't a config version sax knows: use version: 2, or leave it out for v1", found)
}

func skipSpace(b []byte, off int) int {
	for off < len(b) && strings.IndexByte(" \t\r\n,", b[off]) >= 0 {
		off++
	}
	return off
}

// cutMember removes an object member's bytes [start, end) and the comma that separates it.
func cutMember(b []byte, start, end int) []byte {
	after := end
	for after < len(b) && strings.IndexByte(" \t\r\n", b[after]) >= 0 {
		after++
	}
	if after < len(b) && b[after] == ',' {
		end = after + 1
	} else {
		before := start - 1
		for before >= 0 && strings.IndexByte(" \t\r\n", b[before]) >= 0 {
			before--
		}
		if before >= 0 && b[before] == ',' {
			start = before
		}
	}
	out := make([]byte, 0, len(b)-(end-start))
	return append(append(out, b[:start]...), b[end:]...)
}
