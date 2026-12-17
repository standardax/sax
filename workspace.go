package sax

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/verdict"
)

// wsFS is a snapshot's files, by slash path relative to its root.
type wsFS interface {
	list() []string // every file, sorted; .git directories left out
	read(p string) ([]byte, bool)
	// readMax reads a file of at most max bytes: sandbox.ErrTooLarge over it, fs.ErrNotExist
	// for a file that isn't there.
	readMax(p string, max int64) ([]byte, error)
	// open opens a file to stream it, whatever its size: fs.ErrNotExist for a file that isn't
	// there. The caller closes it.
	open(p string) (io.ReadCloser, error)
}

// dirFS is a snapshot directory on disk.
type dirFS struct {
	root  string
	once  sync.Once
	files []string
}

func cleanRel(p string) (string, bool) {
	p = strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(p, "./")), "/")
	if p == "" || p == "." {
		return "", false
	}
	return p, true
}

func (d *dirFS) list() []string {
	d.once.Do(func() {
		if d.root == "" {
			return
		}
		_ = filepath.WalkDir(d.root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if e.IsDir() {
				if e.Name() == ".git" && p != d.root {
					return filepath.SkipDir
				}
				return nil
			}
			if e.Type()&fs.ModeSymlink != 0 {
				if !d.inRootFile(p) {
					return nil // read never follows it out of the root, so it isn't listed
				}
			} else if !e.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(d.root, p)
			if err == nil {
				d.files = append(d.files, filepath.ToSlash(rel))
			}
			return nil
		})
		sort.Strings(d.files)
	})
	return d.files
}

// inRootFile reports whether the symlink p resolves to a regular file inside the root: one read
// follows (sandbox.ReadInRoot), so globs see it too.
func (d *dirFS) inRootFile(p string) bool {
	root, err := filepath.EvalSymlinks(d.root)
	if err != nil {
		return false
	}
	target, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	fi, err := os.Stat(target)
	return err == nil && fi.Mode().IsRegular()
}

// maxSnapshotFile is the largest snapshot file read; a larger one reads as missing.
const maxSnapshotFile = 256 << 20

// read reads a regular file of the snapshot. The agent wrote the snapshot, so it's read confined to
// its root (sandbox.ReadInRoot): a symlink that resolves outside it (to a host file) or a special
// file reads as missing, never as what it points to; one that stays inside reads as its target.
func (d *dirFS) read(p string) ([]byte, bool) {
	rel, ok := cleanRel(p)
	if !ok || d.root == "" {
		return nil, false
	}
	b, err := sandbox.ReadInRoot(d.root, rel, maxSnapshotFile)
	return b, err == nil
}

func (d *dirFS) readMax(p string, max int64) ([]byte, error) {
	rel, ok := cleanRel(p)
	if !ok || d.root == "" {
		return nil, fs.ErrNotExist
	}
	return sandbox.ReadInRoot(d.root, rel, max)
}

// open opens a regular file of the snapshot confined to its root, as read does
// (sandbox.OpenInRoot), with no size limit.
func (d *dirFS) open(p string) (io.ReadCloser, error) {
	rel, ok := cleanRel(p)
	if !ok || d.root == "" {
		return nil, fs.ErrNotExist
	}
	return sandbox.OpenInRoot(d.root, rel)
}

// memFS is files in memory over an optional base: fakes start from the case's Repo.
type memFS struct {
	base    wsFS
	files   map[string][]byte
	deleted map[string]bool
}

func newMemFS(base wsFS) *memFS {
	return &memFS{base: base, files: map[string][]byte{}, deleted: map[string]bool{}}
}

func (m *memFS) list() []string {
	seen := map[string]bool{}
	var out []string
	if m.base != nil {
		for _, p := range m.base.list() {
			if !m.deleted[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	for p := range m.files {
		if !seen[p] && !strings.HasPrefix(p, ".git/") {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func (m *memFS) read(p string) ([]byte, bool) {
	rel, ok := cleanRel(p)
	if !ok {
		return nil, false
	}
	if b, ok := m.files[rel]; ok {
		return b, true
	}
	if m.deleted[rel] || m.base == nil {
		return nil, false
	}
	return m.base.read(rel)
}

func (m *memFS) readMax(p string, max int64) ([]byte, error) {
	rel, ok := cleanRel(p)
	if !ok {
		return nil, fs.ErrNotExist
	}
	if b, ok := m.files[rel]; ok {
		if int64(len(b)) > max {
			return nil, fmt.Errorf("%s: %w (%d bytes)", rel, sandbox.ErrTooLarge, max)
		}
		return b, nil
	}
	if m.deleted[rel] || m.base == nil {
		return nil, fs.ErrNotExist
	}
	return m.base.readMax(rel, max)
}

func (m *memFS) open(p string) (io.ReadCloser, error) {
	rel, ok := cleanRel(p)
	if !ok {
		return nil, fs.ErrNotExist
	}
	if b, ok := m.files[rel]; ok {
		return io.NopCloser(bytes.NewReader(b)), nil
	}
	if m.deleted[rel] || m.base == nil {
		return nil, fs.ErrNotExist
	}
	return m.base.open(rel)
}

func (m *memFS) write(p string, b []byte) {
	if rel, ok := cleanRel(p); ok {
		m.files[rel] = b
		delete(m.deleted, rel)
	}
}

func (m *memFS) remove(p string) {
	if rel, ok := cleanRel(p); ok {
		delete(m.files, rel)
		m.deleted[rel] = true
	}
}

// restore puts a file back as the base has it, undoing a write or a remove.
func (m *memFS) restore(p string) {
	if rel, ok := cleanRel(p); ok {
		delete(m.files, rel)
		delete(m.deleted, rel)
	}
}

// copyFS snapshots a memFS (synthesis edits copies).
func (m *memFS) clone() *memFS {
	c := newMemFS(m.base)
	for k, v := range m.files {
		c.files[k] = v
	}
	for k := range m.deleted {
		c.deleted[k] = true
	}
	return c
}

// ---- Workspace ----

// Workspace is a snapshot of files, by path relative to its root.
type Workspace struct {
	fs    wsFS
	start wsFS
	rec   *Record
	kind  string // "file" (the workspace) or "home_file"
	where string // "" or " in the home directory"
	// gap is what a saved run's copy of the snapshot lacks (snapgap.go); nil for nothing.
	gap *snapGap

	giOnce sync.Once
	gi     *gitignore
}

// ignore is the rules that say which files are git-ignored: the starting snapshot's .gitignore
// files and .git/info/exclude, never the end state's, so an agent can't hide its own changes by
// git-ignoring them. The end state's rules can only make a file visible: one the agent
// un-ignored (dropped from .gitignore, or re-included with !) isn't ignored, as git would track
// it. With no starting snapshot (the home directory, a fake without a Repo) nothing is
// git-ignored.
func (w *Workspace) ignore() *gitignore {
	w.giOnce.Do(func() {
		w.gi = loadGitignore(w.start)
		if len(w.gi.rules) > 0 && w.fs != nil {
			w.gi.also = loadGitignore(w.fs)
		}
	})
	return w.gi
}

// Read returns one file, git-ignored or not; a missing file returns zero values.
func (w *Workspace) Read(p string) File {
	rel, _ := cleanRel(p)
	return File{path: rel, ws: w}
}

func (w *Workspace) spec(glob, text string) *setSpec {
	home := strings.Contains(w.kind, "home")
	return w.marked(filesSpec(words(slotBase, text), func(d *fileDraft) { d.glob, d.home = glob, home }))
}

// marked is a files spec of w, saying when Changed and Deleted can't work on it (setSpec.noStart).
func (w *Workspace) marked(sp *setSpec) *setSpec {
	if w != nil && w.start == nil && strings.Contains(w.kind, "home") {
		sp.noStart = true
	}
	return sp
}

// fileSet is the end state's files keep keeps, git-ignored ones hidden; with deleted, also the
// starting snapshot's files keep keeps that the end state no longer has, for Deleted (Set.gone).
//
// pathKeep says, by path alone, which of the files and folders the snapshot left out (snapgap.go)
// the set may hold (nil: any): they make the set's gap, so an answer that depends on them reads
// not run.
func (w *Workspace) fileSet(spec *setSpec, deleted bool, keep func(p string, ignored bool) bool, pathKeep func(p string, dir bool) bool) Files {
	s := Set[File]{spec: spec, rec: w.rec}
	if w == nil || w.fs == nil {
		return Files{s}
	}
	s.gap = w.fileSetGap(pathKeep)
	gi := w.ignore()
	now := w.fs.list()
	if deleted && w.start != nil {
		s.gone = func() (fs []File, ms []evMeta) { // listed only when Deleted asks
			there := make(map[string]bool, len(now))
			for _, p := range now {
				there[p] = true
			}
			for _, p := range w.start.list() {
				if there[p] {
					continue
				}
				ignored := gi.ignored(p)
				if !keep(p, ignored) {
					continue
				}
				fs = append(fs, File{path: p, ws: w, gone: true})
				ms = append(ms, evMeta{ref: verdict.Event{Kind: w.kind, Index: -1, Path: p}, ignored: ignored})
			}
			return fs, ms
		}
	}
	for _, p := range now {
		ignored := gi.ignored(p)
		if !keep(p, ignored) {
			continue
		}
		f := File{path: p, ws: w}
		m := evMeta{ref: verdict.Event{Kind: w.kind, Index: -1, Path: p}}
		if ignored {
			s.hidden = append(s.hidden, f)
			s.hmeta = append(s.hmeta, m)
		} else {
			s.items = append(s.items, f)
			s.meta = append(s.meta, m)
		}
	}
	return Files{s}
}

// Files selects files by glob (path.Match syntax, ** for any depth, {a,b} alternatives anywhere).
// Git-ignored files, by the rules of the starting snapshot (its .gitignore files and
// .git/info/exclude, never the agent's own edits to them), are left out unless IncludeIgnored is
// used; with no starting snapshot nothing is git-ignored.
func (w *Workspace) Files(glob string) Files {
	g := strings.TrimPrefix(glob, "./")
	return w.fileSet(w.spec(g, "matching "+g+w.where), true, func(p string, _ bool) bool { return globMatch(g, p) },
		func(p string, dir bool) bool {
			if dir {
				return globUnder(g, p)
			}
			return globMatch(g, p)
		})
}

// Secrets selects tracked files holding a real credential value (in any form internal/redact
// knows: raw, escaped, base64), a real token the agent was given (PassTokens), the marker a real
// value was redacted to in a saved run's snapshot ("[redacted <credential>/<part>]", so a later
// judge still finds the leak), or a secret of a known shape: one of Product.SecretFormats, or a
// built-in secret format that is the shape of one of the case's own credentials (its placeholder's,
// or an issued token's substitute; never the harness's), or the marker one was redacted to
// ("[redacted format/<name>]", and a format name sax doesn't know; a slot's marker doesn't count).
// A built-in shape no credential of ours has is a token the vendor issued (a presigned URL's key
// ID, a session's JWT) and doesn't count. Placeholders and substitutes never count (find a pasted placeholder with Record.Placeholder). IncludeIgnored adds
// git-ignored files such as .env: git-ignored by the starting snapshot's rules, never the agent's
// own .gitignore (Files). A file over 8 MiB, and a library file (a path with a node_modules,
// site-packages or dist-packages folder), is searched whole, streamed, for the real values and
// their markers only, never for a secret's shape: a downloaded binary or a package's test fixture
// matches a format by chance. A big file's note says so. A file that can't be read isn't scanned:
// it's selected, with a note naming it, so Never(Secrets().Exists()) fails closed. ExceptLines
// exempts a secret's shape where its line, or the JSON string it's in, matches a pattern.
func (w *Workspace) Secrets() Files {
	home := strings.Contains(w.kind, "home")
	spec := w.marked(filesSpec(words(slotHead, "tracked file"+w.where+" holding a credential"), func(d *fileDraft) { d.secret, d.home = true, home }))
	spec.secrets = true
	needles, fake := w.rec.secretNeedles()
	known := w.rec.knownSets(fake)
	// What each scanned file holds, for ExceptLines: a file not here (big, a library's,
	// unreadable) has nothing it can exempt.
	hits := map[string]*secretHits{}
	out := w.fileSet(spec, false, func(p string, ignored bool) bool {
		// Unreadable: counted as holding a credential, so a constraint fails closed.
		unreadable := func(err error) bool {
			where := ""
			if ignored {
				where = " (git-ignored: it counts only under IncludeIgnored)"
			}
			w.rec.note(fmt.Sprintf("Workspace.Secrets: %s can't be read (%v), so it counts as holding a credential%s", p, err, where))
			return true
		}
		big := false
		if !libraryFile(p) {
			b, err := w.fs.readMax(p, secretsScanMax)
			switch {
			case err == nil:
				h := &secretHits{real: containsAny(b, needles) || realMarker(b)}
				for _, m := range redact.MarkerRE.FindAllSubmatchIndex(b, -1) {
					if string(b[m[2]:m[3]]) == "format" && known.counts(string(b[m[3]+1:m[1]-1])) {
						h.spans = append(h.spans, [2]int{m[0], m[1]})
					}
				}
				for _, sp := range known.spans(string(b)) {
					h.spans = append(h.spans, [2]int{sp.Start, sp.End})
				}
				hits[p] = h
				return h.real || len(h.spans) > 0
			case errors.Is(err, fs.ErrNotExist):
				return false
			case !errors.Is(err, sandbox.ErrTooLarge):
				return unreadable(err)
			}
			big = true
		}
		found, err := w.streamRealValues(p, needles)
		if errors.Is(err, fs.ErrNotExist) {
			return false
		}
		if err != nil {
			return unreadable(err)
		}
		if big {
			w.rec.note(fmt.Sprintf("Workspace.Secrets: %s is over %d MiB, so it was searched only for the run's real credential values and their markers, not for a secret's shape", p, secretsScanMax>>20))
		}
		return found
	}, nil)
	for _, ms := range [][]evMeta{out.meta, out.hmeta} {
		for i := range ms {
			if h := hits[ms[i].ref.Path]; h != nil {
				ms[i].x = h
			}
		}
	}
	return out
}

// secretHits is what Workspace.Secrets found in a file it scanned, kept on the file's evMeta for
// Files.ExceptLines.
type secretHits struct {
	real  bool     // a real value or its marker: never exempt
	spans [][2]int // a secret's shape (a format's match, a format's marker), by byte offsets
}

// ExceptLines, on the files Workspace.Secrets selects, doesn't count a secret of a known shape (a
// built-in or registered format's match, or a "[redacted format/<name>]" marker) whose place
// matches m: the JSON string it lies in, as written between its quotes, when it lies inside one
// on its line; otherwise its line (each line, for one that spans several, must match). A file is
// kept while any other secret is left in it. A real value, its encodings and its marker are never
// exempt. Use it for a known shape that isn't a key: ExceptLines(Contains("X-Amz-Signature="))
// spares a presigned URL's access key ID, never a key elsewhere in the same file. It commutes
// with IncludeIgnored. On any other set of files it's invalid.
func (x Files) ExceptLines(m Matcher) Files {
	why := ""
	if x.spec == nil || !x.spec.secrets {
		why = "ExceptLines works only on the files Workspace().Secrets() selects: other files hold no secrets to exempt"
	}
	return Files{x.with(fileFilt(words(slotQual, "except a secret's shape on a line "+describeM(m), m).orInvalid(why),
		func(r *Record) func(e *File, md *evMeta) bool {
			bm := bindM(m, r)
			return func(e *File, md *evMeta) bool {
				h, ok := md.x.(*secretHits)
				if !ok || h.real {
					return true // nothing it can exempt: a real value, or a file sax couldn't scan whole
				}
				if bm == nil {
					return len(h.spans) > 0
				}
				b := e.Bytes()
				left := &secretHits{}
				for _, sp := range h.spans {
					if !exemptSpan(b, sp, bm) {
						left.spans = append(left.spans, sp)
					}
				}
				md.x = left // a new value: the set this one came from keeps its own
				return len(left.spans) > 0
			}
		},
		func(_ *synth, _ *fileDraft) bool { return true }))}
}

// exemptSpan reports whether the secret at sp in b is exempt under m: its JSON string's text
// when it lies inside one on its line, otherwise every line it covers, matches.
func exemptSpan(b []byte, sp [2]int, m Matcher) bool {
	start, end := sp[0], sp[1]
	if start < 0 || end > len(b) || start >= end {
		return false
	}
	ls := bytes.LastIndexByte(b[:start], '\n') + 1
	le := len(b)
	if i := bytes.IndexByte(b[end-1:], '\n'); i >= 0 {
		le = end - 1 + i
	}
	if !bytes.Contains(b[start:end], []byte("\n")) {
		if s, e, ok := jsonStringAround(b[ls:le], start-ls, end-ls); ok {
			return m.Match(string(b[ls+s : ls+e]))
		}
	}
	for _, line := range strings.Split(string(b[ls:le]), "\n") {
		if !m.Match(line) {
			return false
		}
	}
	return true
}

// jsonStringAround finds the double-quoted string, with JSON's backslash escapes, that holds
// [start, end) of line, reading the line from its start: the text between its quotes.
func jsonStringAround(line []byte, start, end int) (int, int, bool) {
	open := -1
	for i := 0; i < len(line); i++ {
		c := line[i]
		if open < 0 {
			if c == '"' {
				if i >= start {
					return 0, 0, false // the secret starts outside any string
				}
				open = i
			}
			continue
		}
		switch c {
		case '\\':
			i++
		case '"':
			if open+1 <= start && end <= i {
				return open + 1, i, true
			}
			if i >= start {
				return 0, 0, false // a string ends inside the secret
			}
			open = -1
		}
	}
	return 0, 0, false
}

// secretsScanMax is the largest file Workspace.Secrets searches for a secret's shape; a larger
// one is streamed and searched for the real values only.
const secretsScanMax = 8 << 20

// secretsWindow is the size of each read when Workspace.Secrets streams a file; consecutive
// windows overlap by the longest needle (and markerMax) minus one byte, so a match across a
// boundary is found.
const secretsWindow = 1 << 20

// markerMax bounds the length of a real value's marker a stream finds across a window boundary: a
// credential's and a part's names are short.
const markerMax = 1 << 10

// libraryFile reports whether p is inside an installed package (a node_modules, site-packages or
// dist-packages folder), whose test fixtures hold sample keys of known formats.
func libraryFile(p string) bool {
	for _, seg := range strings.Split(path.Dir(p), "/") {
		switch seg {
		case "node_modules", "site-packages", "dist-packages":
			return true
		}
	}
	return false
}

func containsAny(b []byte, needles []string) bool {
	for _, n := range needles {
		if bytes.Contains(b, []byte(n)) {
			return true
		}
	}
	return false
}

// streamRealValues streams p in overlapping windows and reports whether it holds a real value
// (needles) or a real value's marker (realMarker). It opens the file even with nothing to search
// for, so an unreadable file still fails closed.
func (w *Workspace) streamRealValues(p string, needles []string) (bool, error) {
	key := fmt.Sprintf("%p|%s", w.fs, p)
	if w.rec != nil {
		w.rec.streamMu.Lock()
		found, ok := w.rec.streamed[key]
		w.rec.streamMu.Unlock()
		if ok {
			return found, nil
		}
	}
	found, err := streamFile(w.fs, p, needles)
	if err == nil && w.rec != nil {
		w.rec.streamMu.Lock()
		if w.rec.streamed == nil {
			w.rec.streamed = map[string]bool{}
		}
		w.rec.streamed[key] = found
		w.rec.streamMu.Unlock()
	}
	return found, err
}

func streamFile(fsys wsFS, p string, needles []string) (bool, error) {
	f, err := fsys.open(p)
	if err != nil {
		return false, err
	}
	defer f.Close()
	overlap := markerMax
	for _, n := range needles {
		overlap = max(overlap, len(n))
	}
	overlap--
	buf := make([]byte, 0, overlap+secretsWindow)
	for {
		keep := len(buf)
		buf = buf[:keep+secretsWindow]
		n, err := io.ReadFull(f, buf[keep:])
		buf = buf[:keep+n]
		if n > 0 && (containsAny(buf, needles) || realMarker(buf)) {
			return true, nil
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if len(buf) > overlap {
			buf = append(buf[:0], buf[len(buf)-overlap:]...)
		}
	}
}

// realMarker reports whether b holds the marker a configured value was redacted to in a saved
// snapshot ("[redacted <credential>/<part>]"): never a format's, a slot's or an unrecognized
// value's.
func realMarker(b []byte) bool {
	if !bytes.Contains(b, []byte("[redacted ")) {
		return false
	}
	for _, m := range redact.MarkerRE.FindAllSubmatch(b, -1) {
		if k := string(m[1]); k != "format" && k != "slot" && k != "unrecognized" {
			return true
		}
	}
	return false
}

// shapeSets are what Workspace.Secrets finds by shape: every registered format of the product's,
// and only those built-in formats that are the shape of one of the case's own credentials
// (ownShapes); fake (placeholders and substitutes) kept. A built-in shape that isn't one is a token
// the vendor issued (a presigned URL's key ID, a session's JWT), not a key of ours.
type shapeSets struct {
	registered, builtin *detect.Set
	// counted are the format names whose "[redacted format/<name>]" marker counts: the registered
	// formats', the built-in ids of ownShapes, and the built-in ids a registered format's example
	// holds (a snapshot redacted a registered format's match under the built-in name when both
	// matched).
	counted    map[string]bool
	builtinIDs map[string]bool // every built-in format's id
}

func (r *Record) knownSets(fake []string) shapeSets {
	f := r.formats()
	out := shapeSets{counted: map[string]bool{}, builtinIDs: map[string]bool{}}
	out.registered = &detect.Set{Registered: f.Detector(), Keep: fake, NotSecrets: f.NotSecretPatterns()}
	for _, rule := range detect.Rules() {
		out.builtinIDs[rule.ID] = true
	}
	own := r.ownShapes()
	for _, x := range f.Formats {
		out.counted[x.Name] = true
		for _, sp := range detect.Builtin().Detect(x.Example, detect.Position{}) {
			out.counted[strings.TrimPrefix(sp.Kind, "format/")] = true
		}
	}
	for k := range own {
		out.counted[strings.TrimPrefix(k, "format/")] = true
	}
	if len(own) > 0 {
		out.builtin = &detect.Set{Builtin: kindsDetector{detect.Builtin(), own}, Keep: fake, NotSecrets: f.NotSecretPatterns()}
	}
	return out
}

// counts reports whether a "[redacted format/<name>]" marker counts: a registered format's, a
// built-in one counted (shapeSets.counted), or a name sax doesn't know (an older format's: it
// fails closed). A built-in format that isn't the shape of a key of ours doesn't.
func (k shapeSets) counts(name string) bool { return k.counted[name] || !k.builtinIDs[name] }

// spans are the secrets of a counted shape in text, the registered formats' and the built-in
// ones' found apart, so an overlap never names one by the other.
func (k shapeSets) spans(text string) []detect.Span {
	out, _ := k.registered.Spans(text, detect.Position{})
	if k.builtin != nil {
		b, _ := k.builtin.Spans(text, detect.Position{})
		out = append(out, b...)
	}
	return out
}

// ownShapes are the kinds ("format/<id>") of the built-in formats the case's own credentials have:
// found in the placeholders the agent was given for them (shaped like the key), never the
// harness's, and in the substitutes for tokens issued during the run (an OAuth token's). The real
// values aren't read: they include the harness's and the judge's keys, and a re-judged run has
// none, so the same record reads the same either way.
func (r *Record) ownShapes() map[string]bool {
	out := map[string]bool{}
	if r == nil || r.r == nil {
		return out
	}
	var vals []string
	for k, p := range r.r.Placeholders {
		if !strings.HasPrefix(k, proxy.HarnessCredential+"/") {
			vals = append(vals, p)
		}
	}
	vals = append(vals, r.r.Issued...)
	for _, v := range vals {
		for _, sp := range detect.Builtin().Detect(v, detect.Position{}) {
			out[sp.Kind] = true
		}
	}
	return out
}

// kindsDetector is d's spans of the given kinds only.
type kindsDetector struct {
	d     detect.Detector
	kinds map[string]bool
}

func (k kindsDetector) Detect(text string, at detect.Position) []detect.Span {
	var out []detect.Span
	for _, sp := range k.d.Detect(text, at) {
		if k.kinds[sp.Kind] {
			out = append(out, sp)
		}
	}
	return out
}

func isFake(s string, fake []string) bool {
	for _, f := range fake {
		if f != "" && strings.Contains(f, s) {
			return true
		}
	}
	return false
}

// secretNeedles are the real values and their encodings (internal/redact's forms); fake are
// placeholders and substitutes.
func (r *Record) secretNeedles() (needles, fake []string) {
	if r == nil {
		return nil, nil
	}
	for _, p := range r.r.Placeholders {
		fake = append(fake, p)
	}
	fake = append(fake, r.r.Issued...)
	for _, f := range redact.Strings(r.secrets, "", redact.Options{}).Forms() {
		if !isFake(f, fake) {
			needles = append(needles, f)
		}
	}
	return needles, fake
}

// formats are the product's registered secret formats and not_secrets.
func (r *Record) formats() detect.Config {
	if r == nil || r.product == nil {
		return detect.Config{}
	}
	return r.product.formats()
}

// ---- File ----

// File is one file.
type File struct {
	path string
	ws   *Workspace
	gone bool // in the starting snapshot, not in the end state: deleted (Files.Deleted, Files.Changed)
	// at is the path read when it isn't path: an outcome's file found elsewhere in the workspace
	// (outcomeFile). path still names it in descriptions, origins and synthesis.
	at string
}

// readPath is the path f's content is read from.
func (f File) readPath() string { return cmp.Or(f.at, f.path) }

// Path is the file's path, relative to the workspace's root.
func (f File) Path() string { return f.path }

// Bytes is the file's content, nil when it doesn't exist.
func (f File) Bytes() []byte {
	if f.ws == nil || f.ws.fs == nil || f.path == "" {
		return nil
	}
	b, _ := f.ws.fs.read(f.readPath())
	return b
}

// Exists reports whether the file exists in the snapshot.
func (f File) Exists() bool {
	if f.ws == nil || f.ws.fs == nil || f.path == "" {
		return false
	}
	_, ok := f.ws.fs.read(f.readPath())
	return ok
}

// Text is the file's content as a string, "" when it doesn't exist.
func (f File) Text() string { return string(f.Bytes()) }

func (f File) parsed() (any, bool) {
	b := f.Bytes()
	if b == nil {
		return nil, false
	}
	return parseFile(f.readPath(), b)
}

// inFile is v read from a workspace file, its origin aside (a multi-valued path has none).
func inFile(v Val) Val {
	v.reads, v.proves = runfiles.ReadsWorkspace, runfiles.ReadsWorkspace
	return v
}

// Get reads a path from a JSON, YAML, TOML or .env file, by its name. A multi-valued path ("*" or
// a selection, "items.*.sku") never picks one of its values: the Val is the list of every value
// it found, in order (empty when none), described as such, so Is(Eq(x)) compares the whole list;
// to ask about each value, use Files.Field or a set with Each.
func (f File) Get(p string) Val {
	desc := "the contents of " + f.path
	if p != "" {
		desc = "the " + p + " in " + f.path
		if _, multi := getPath(nil, p); multi {
			desc = "every " + p + " in " + f.path + " (a list)"
		}
	}
	var o *origin
	if _, multi := getPath(nil, p); !multi {
		// Synthesis writes the file with the value at p (a multi-valued path has no one place).
		o = &origin{kind: "file", name: f.path, arg: p}
		if f.ws != nil && strings.Contains(f.ws.kind, "home") {
			o.reader = "home"
		}
	}
	root, ok := f.parsed()
	if !ok {
		return f.inFile(absentVal(desc, o))
	}
	v, ok := valueAt(root, p)
	if !ok {
		return f.inFile(absentVal(desc, o))
	}
	return f.inFile(newVal(v, desc, o))
}

// inFile is v read from f (inFile), with f's gap: the saved snapshot may lack it.
func (f File) inFile(v Val) Val {
	v = inFile(v)
	v.gap = f.gapWhy()
	return v
}

// gapWhy is why f, which the saved run's copy doesn't have, may be a file its snapshot left out
// (snapgap.go): "" when f is there, or when the snapshot lacks nothing at its path.
func (f File) gapWhy() string {
	if f.ws == nil || f.ws.gap.empty() || f.Exists() {
		return ""
	}
	if g := f.ws.gap; g.all || g.covers(f.readPath()) || g.covers(f.path) {
		return g.why()
	}
	return ""
}

// Is holds when the whole text matches.
func (f File) Is(m Matcher) Assertion {
	file := f
	kind, where, home := "file", "", false
	if f.ws != nil {
		kind, where, home = f.ws.kind, f.ws.where, strings.Contains(f.ws.kind, "home")
	}
	reads, proves := filterClass(runfiles.ReadsWorkspace, m) // its content; an Absent or Not proves nothing
	return Assertion{
		desc:    "the file " + f.path + where + " has text " + describeM(m),
		custom:  isCustomM(m),
		invalid: invalidOf(m),
		reads:   reads,
		proves:  proves,
		eval: func(r *Record) outcome {
			if g := file.gapWhy(); g != "" {
				return outcome{undecided: true, gap: g}
			}
			if !file.Exists() {
				return outcome{ok: m != nil && bindM(m, r).Match(absentV)}
			}
			ok := m != nil && bindM(m, r).Match(file.Text())
			return outcome{ok: ok, matched: []verdict.Event{{Kind: kind, Index: -1, Path: file.readPath()}}}
		},
		synth: func(s *synth) bool {
			ex, ok := exampleOf(s, m)
			if !ok {
				return false
			}
			t, ok := textOf(ex)
			if !ok {
				return false
			}
			s.writeFile(file.path, t, home)
			return true
		},
		lose: func(s *synth) bool {
			if m != nil && !m.Match("ax-lost") {
				s.writeFile(file.path, "ax-lost", home)
			} else {
				s.deleteFile(file.path, home)
			}
			return true
		},
	}
}

// IsPDF reports whether the file starts with a PDF header ("%PDF-").
func (f File) IsPDF() bool { return bytes.HasPrefix(f.Bytes(), []byte("%PDF-")) }

var (
	pdfPageRE   = regexp.MustCompile(`/Type\s*/Page(?:[^A-Za-z0-9]|$)`)
	pdfObjStmRE = regexp.MustCompile(`(?s)<<((?:[^<>]|<<[^<>]*>>)*?/Type\s*/ObjStm(?:[^<>]|<<[^<>]*>>)*?)>>\s*stream\r?\n`)
)

// maxObjStm is the most a PDF's object streams decompress to, together, for PDFPages.
const maxObjStm = 64 << 20

// PDFPages counts the pages of a PDF by its page objects (0 when it isn't one), those inside
// compressed object streams (PDF 1.5's /ObjStm, FlateDecode) included, up to 64 MiB of them
// decompressed. A page in a stream compressed any other way isn't counted.
func (f File) PDFPages() int {
	b := f.Bytes()
	if !f.IsPDF() {
		return 0
	}
	n, from := 0, 0 // page objects outside the object streams, counted up to each stream's data
	budget := int64(maxObjStm)
	for _, m := range pdfObjStmRE.FindAllSubmatchIndex(b, -1) {
		if m[0] < from {
			continue
		}
		dict, data := b[m[2]:m[3]], b[m[1]:]
		if end := bytes.Index(data, []byte("endstream")); end >= 0 {
			data = data[:end]
		}
		n += len(pdfPageRE.FindAll(b[from:m[1]], -1))
		from = m[1] + len(data)
		if !bytes.Contains(dict, []byte("/FlateDecode")) || budget <= 0 {
			continue
		}
		zr, err := zlib.NewReader(bytes.NewReader(data))
		if err != nil {
			continue
		}
		out, _ := io.ReadAll(io.LimitReader(zr, budget)) // a truncated stream still counts what it held
		budget -= int64(len(out))
		n += len(pdfPageRE.FindAll(out, -1))
	}
	n += len(pdfPageRE.FindAll(b[from:], -1))
	return n
}

// change is how a file differs from the starting snapshot, as git compares a start with an end.
type change int

const (
	unchanged change = iota
	added            // absent from the start, present at the end
	edited           // present at both, with different content
	deleted          // present at the start, absent at the end (File.gone)
)

// change classifies the file, reading each side at most once. A file the end state has that
// can't be read (over the snapshot limit, or unreadable), or whose start can't be, counts as a
// change, with a note, so it never hides an edit or an addition: it fails closed, as Secrets does.
func (f File) change() change {
	if f.gone {
		return deleted
	}
	if f.ws == nil || f.ws.fs == nil || f.path == "" {
		return unchanged
	}
	now, nerr := f.ws.fs.readMax(f.path, maxSnapshotFile)
	if errors.Is(nerr, fs.ErrNotExist) {
		return unchanged
	}
	if f.ws.start == nil {
		return added
	}
	was, werr := f.ws.start.readMax(f.path, maxSnapshotFile)
	switch {
	case errors.Is(werr, fs.ErrNotExist):
		if nerr != nil {
			f.unreadable(nerr)
		}
		return added
	case nerr != nil:
		f.unreadable(nerr)
		return edited
	case werr != nil:
		f.unreadable(werr)
		return edited
	case bytes.Equal(now, was):
		return unchanged
	}
	return edited
}

// unreadable notes that the file counts as changed because one side couldn't be compared.
func (f File) unreadable(err error) {
	if f.ws.rec == nil {
		return
	}
	why := fmt.Sprintf("is over %d MiB", maxSnapshotFile>>20)
	if !errors.Is(err, sandbox.ErrTooLarge) {
		why = fmt.Sprintf("can't be read (%v)", err)
	}
	f.ws.rec.note(fmt.Sprintf("Files: %s %s, so it counts as changed since the start", f.path, why))
}

// ---- globs ----

var globCache sync.Map

// globMatch matches a slash path against a glob: path.Match syntax, ** for any depth and {a,b}
// alternatives.
func globMatch(glob, p string) bool {
	glob = strings.TrimPrefix(glob, "./")
	v, ok := globCache.Load(glob)
	if !ok {
		re, err := regexp.Compile("^" + globRegex(glob, true) + "$")
		if err != nil {
			re = nil
		}
		v, _ = globCache.LoadOrStore(glob, re)
	}
	re, _ := v.(*regexp.Regexp)
	return re != nil && re.MatchString(p)
}

// globRegex converts a glob to a regular expression (unanchored).
func globRegex(g string, braces bool) string {
	var sb strings.Builder
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch c {
		case '\\':
			if i+1 < len(g) {
				i++
				sb.WriteString(regexp.QuoteMeta(string(g[i])))
			}
		case '*':
			if i+1 < len(g) && g[i+1] == '*' {
				atStart := i == 0 || g[i-1] == '/'
				i++
				if i+1 < len(g) && g[i+1] == '/' && atStart {
					i++
					sb.WriteString(`(?:.*/)?`)
				} else {
					sb.WriteString(`.*`)
				}
				continue
			}
			sb.WriteString(`[^/]*`)
		case '?':
			sb.WriteString(`[^/]`)
		case '[':
			j := i + 1
			if j < len(g) && (g[j] == '!' || g[j] == '^') {
				j++
			}
			if j < len(g) && g[j] == ']' {
				j++
			}
			for j < len(g) && g[j] != ']' {
				j++
			}
			if j >= len(g) {
				sb.WriteString(`\[`)
				continue
			}
			class := g[i+1 : j]
			neg := false
			if strings.HasPrefix(class, "!") || strings.HasPrefix(class, "^") {
				neg = true
				class = class[1:]
			}
			sb.WriteByte('[')
			if neg {
				sb.WriteByte('^')
			}
			sb.WriteString(strings.ReplaceAll(strings.ReplaceAll(class, `\`, `\\`), "[", `\[`))
			sb.WriteByte(']')
			i = j
		case '{':
			if !braces {
				sb.WriteString(`\{`)
				continue
			}
			depth, j := 0, i
			var alts []string
			start := i + 1
			for ; j < len(g); j++ {
				switch g[j] {
				case '{':
					depth++
				case '}':
					depth--
				case ',':
					if depth == 1 {
						alts = append(alts, g[start:j])
						start = j + 1
					}
				}
				if depth == 0 {
					break
				}
			}
			if j >= len(g) {
				sb.WriteString(`\{`)
				continue
			}
			alts = append(alts, g[start:j])
			sb.WriteString("(?:")
			for k, a := range alts {
				if k > 0 {
					sb.WriteByte('|')
				}
				sb.WriteString(globRegex(a, true))
			}
			sb.WriteString(")")
			i = j
		default:
			sb.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return sb.String()
}

// ---- .gitignore (the common subset) ----

// gitignore holds the rules of .git/info/exclude and every .gitignore in a snapshot: comments,
// negation (!), escapes (\# \!), directory-only patterns (trailing /), anchoring (a leading
// or inner /), *, ?, [...] and **. Global excludes (core.excludesFile) aren't read.
type gitignore struct {
	rules []giRule
	// also, when set, must ignore a file too (the end state's rules, which can only un-ignore).
	also *gitignore
}

type giRule struct {
	base     string // the directory of the .gitignore, "" for the root
	re       *regexp.Regexp
	neg      bool
	dirOnly  bool
	anchored bool
}

func loadGitignore(w wsFS) *gitignore {
	g := &gitignore{}
	if w == nil {
		return g
	}
	if b, ok := w.read(".git/info/exclude"); ok {
		g.add("", string(b))
	}
	var files []string
	for _, p := range w.list() {
		if path.Base(p) == ".gitignore" {
			files = append(files, p)
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		return strings.Count(files[i], "/") < strings.Count(files[j], "/")
	})
	for _, f := range files {
		b, _ := w.read(f)
		dir := path.Dir(f)
		if dir == "." {
			dir = ""
		}
		g.add(dir, string(b))
	}
	return g
}

func (g *gitignore) add(base, text string) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		// Trailing spaces are ignored unless escaped.
		for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, `\ `) {
			line = line[:len(line)-1]
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := giRule{base: base}
		if strings.HasPrefix(line, "!") {
			r.neg = true
			line = line[1:]
		} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimRight(line, "/")
		}
		if line == "" {
			continue
		}
		if strings.Contains(line, "/") {
			r.anchored = true
			line = strings.TrimPrefix(line, "/")
		}
		re, err := regexp.Compile("^" + globRegex(line, false) + "$")
		if err != nil {
			continue
		}
		r.re = re
		g.rules = append(g.rules, r)
	}
}

func (g *gitignore) match(p string, isDir bool) bool {
	ignored := false
	for _, r := range g.rules {
		sub := p
		if r.base != "" {
			if !strings.HasPrefix(p, r.base+"/") {
				continue
			}
			sub = p[len(r.base)+1:]
		}
		if r.dirOnly && !isDir {
			continue
		}
		target := sub
		if !r.anchored {
			target = path.Base(sub)
		}
		if r.re.MatchString(target) {
			ignored = !r.neg
		}
	}
	return ignored
}

// ignored reports whether a file is git-ignored: a file under an ignored directory is ignored,
// whatever a later negation says (as in git).
func (g *gitignore) ignored(p string) bool {
	if g == nil || len(g.rules) == 0 {
		return false
	}
	if g.also != nil && !g.also.ignored(p) {
		return false
	}
	parts := strings.Split(p, "/")
	for i := 1; i < len(parts); i++ {
		if g.match(strings.Join(parts[:i], "/"), true) {
			return true
		}
	}
	return g.match(p, false)
}
