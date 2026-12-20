// Package saxasset packs a folder a config names (a starter repo, a reference, setup files, grading commands) into
// an archive bound by its SHA-256, and extracts one under the same rules. sax-check config pack writes the archives a
// hosted service takes; the service extracts and re-packs each upload with this package, so one set of rules decides
// what an asset may hold on both sides.
//
// An archive is a tar inside one gzip member, made the same way from the same files every time (by one Go release:
// another may compress the same tar to other bytes): each folder's entries sorted by name, a folder's before what's
// in it, directories and regular files only, a file's mode 0755 when any execute bit is set and 0644 otherwise, a
// directory's 0755, no owner, names or times. Pack(Extract(Pack(f))) is the same bytes. A path is relative, UTF-8, at
// most MaxPathBytes, with no "..", backslash, control character or ".git" part (in any case), and no two paths may
// differ only in case. Every file's path and content is scanned for secrets of a known shape (package scan), sparing
// only the values the caller gives (a config's declared examples). Each kind has its caps (Caps), checked while an
// archive is read: compressed bytes, expanded bytes, entries, and expanded at most MaxRatio times compressed. A
// reference or setup folder holds no archive of its own (by name: NestedArchive).
package saxasset

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/standardax/sax/scan"
)

// Kind is what an asset is for.
type Kind string

// The kinds of asset.
const (
	Repo      Kind = "repo"      // a starter repo: repo/<name>
	Reference Kind = "reference" // how to do a case's task: reference/<name>
	Setup     Kind = "setup"     // files copied in before the run (setup_files)
	Grading   Kind = "grading"   // grading commands, for an expr's escape hatch: grading/<name>
)

// Limits are an archive's caps.
type Limits struct {
	Compressed int64 // the .tar.gz's bytes
	Expanded   int64 // the files' bytes together
	Entries    int   // files and folders
}

// Caps are each kind's limits: a starter repo 10 MiB compressed, 50 MiB expanded and 2,000 entries; the others 5 MiB,
// 20 MiB and 500.
func Caps(k Kind) (Limits, bool) {
	switch k {
	case Repo:
		return Limits{Compressed: 10 << 20, Expanded: 50 << 20, Entries: 2000}, true
	case Reference, Setup, Grading:
		return Limits{Compressed: 5 << 20, Expanded: 20 << 20, Entries: 500}, true
	}
	return Limits{}, false
}

// MaxRatio is how many times its compressed size an archive may expand to.
const MaxRatio = 20

// maxTail is how much a gzip stream may hold after the tar's end: zeros, up to a tar record.
const maxTail = 10 << 10

// MaxPathBytes is the longest path an entry may have.
const MaxPathBytes = 255

// Archive is a packed or extracted asset.
type Archive struct {
	Kind          Kind
	SHA256        string // hex SHA-256 of the .tar.gz bytes
	Bytes         int64  // the .tar.gz's size
	ExpandedBytes int64  // the files' sizes together
	Files         int    // regular files
	Entries       int    // files and folders
	// Data is the .tar.gz itself (Pack's; nil from Extract).
	Data []byte
}

// Error is an asset that breaks a rule: Path names the entry ("" for the archive as a whole).
type Error struct {
	Path string
	Why  string
}

// Error says which rule the asset breaks, and where.
func (e *Error) Error() string {
	if e.Path == "" {
		return e.Why
	}
	return e.Path + ": " + e.Why
}

func bad(p, format string, args ...any) error {
	return &Error{Path: p, Why: fmt.Sprintf(format, args...)}
}

// nestedExts are the names of archives, which a reference or setup folder may not hold.
var nestedExts = []string{".tar", ".tgz", ".gz", ".zip", ".bz2", ".xz", ".zst", ".7z", ".rar", ".jar", ".war", ".ear", ".whl", ".tbz", ".txz"}

// NestedArchive reports whether name (a file's base name) is an archive's, which a reference or setup folder may not
// hold: an archive inside one would carry files past these rules.
func NestedArchive(name string) bool {
	l := strings.ToLower(name)
	for _, x := range nestedExts {
		if strings.HasSuffix(l, x) {
			return true
		}
	}
	return false
}

// CheckPath says why p (slash-separated, relative) can't be an asset's entry, "" when it can.
func CheckPath(p string) string {
	switch {
	case p == "" || p == ".":
		return "an empty path"
	case len(p) > MaxPathBytes:
		return fmt.Sprintf("longer than %d bytes", MaxPathBytes)
	case !utf8.ValidString(p):
		return "not UTF-8"
	case strings.HasPrefix(p, "/"):
		return "an absolute path"
	case strings.Contains(p, `\`):
		return "a backslash"
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return "a control character"
		}
	}
	for _, seg := range strings.Split(p, "/") {
		switch {
		case seg == "" || seg == ".":
			return "an empty or . part"
		case seg == "..":
			return "a .. part"
		case strings.EqualFold(seg, ".git"):
			return "a .git folder (a starter repo is copied in without its history; sax makes a fresh one)"
		}
	}
	return ""
}

// entry is one file or folder of an asset.
type entry struct {
	path string // slash-separated, relative
	dir  bool
	exec bool
	data []byte
}

// checker applies the rules to an asset's entries as they come.
type checker struct {
	kind     Kind
	lim      Limits
	scanner  *scan.Scanner
	folded   map[string]string
	seen     map[string]bool
	entries  int
	files    int
	expanded int64
}

func newChecker(k Kind, spared []string) (*checker, error) {
	lim, ok := Caps(k)
	if !ok {
		return nil, fmt.Errorf("saxasset: no kind %q", k)
	}
	s, err := scan.New(scan.Options{Spared: spared})
	if err != nil {
		return nil, err
	}
	return &checker{kind: k, lim: lim, scanner: s, folded: map[string]string{}, seen: map[string]bool{}}, nil
}

// scanPath is a path's secret scan, with no path in its error: a key in a name is never echoed. It
// runs before anything else is said about a path (Pack, Extract, add).
func (c *checker) scanPath(p string) error {
	if fs := c.scanner.Scan("path", []byte(p)); len(fs) > 0 {
		return bad("", "a path holds a value shaped like a secret (%s)", fs[0].Kind)
	}
	return nil
}

// add checks one entry: its path, that it's new (and not another's in another case), the caps, nested archives and
// secrets.
func (c *checker) add(e entry) error {
	if err := c.scanPath(e.path); err != nil {
		return err
	}
	if why := CheckPath(e.path); why != "" {
		return bad(e.path, "%s", why)
	}
	if c.seen[e.path] {
		return bad(e.path, "twice in the archive")
	}
	c.seen[e.path] = true
	// Every folder on the way counts too: Src/a.js and src/b.js name two folders one disk may merge.
	for p := e.path; p != "."; p = path.Dir(p) {
		f := strings.ToLower(p)
		if other, dup := c.folded[f]; dup && other != p {
			return bad(e.path, "differs from %s only in case (they'd be one on a case-insensitive disk)", other)
		}
		c.folded[f] = p
	}
	if c.entries++; c.entries > c.lim.Entries {
		return bad("", "more than %d files and folders (a %s asset's cap)", c.lim.Entries, c.kind)
	}
	if e.dir {
		return nil
	}
	c.files++
	if c.expanded += int64(len(e.data)); c.expanded > c.lim.Expanded {
		return bad("", "more than %d MiB of files (a %s asset's cap)", c.lim.Expanded>>20, c.kind)
	}
	if (c.kind == Reference || c.kind == Setup) && NestedArchive(path.Base(e.path)) {
		return bad(e.path, "an archive inside a %s folder: put its files in the folder itself", c.kind)
	}
	if fs := c.scanner.Scan(path.Base(e.path), e.data); len(fs) > 0 {
		return bad(e.path, "holds a value shaped like a secret (%s): an asset never carries a key", fs[0].Kind)
	}
	return nil
}

// Pack packs the folder root (opened with os.OpenRoot) as an asset of kind k: every file and folder under it, read
// through root (a symbolic link, device, FIFO or socket is refused, never followed). spared are values the secret
// scan leaves alone (a config's declared examples).
func Pack(root *os.Root, k Kind, spared []string) (*Archive, error) {
	c, err := newChecker(k, spared)
	if err != nil {
		return nil, err
	}
	var es []entry
	var walk func(dir string) error
	walk = func(dir string) error {
		name := dir
		if name == "" {
			name = "."
		}
		f, err := root.Open(name)
		if err != nil {
			return bad(dir, "can't be opened: %v", err)
		}
		list, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return bad(dir, "can't be read: %v", err)
		}
		slices.SortFunc(list, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
		for _, d := range list {
			p := path.Join(dir, d.Name())
			if err := c.scanPath(p); err != nil {
				return err
			}
			switch t := d.Type(); {
			case t.IsDir():
				if why := CheckPath(p); why != "" {
					return bad(p, "%s", why)
				}
				e := entry{path: p, dir: true}
				if err := c.add(e); err != nil {
					return err
				}
				es = append(es, e)
				if err := walk(p); err != nil {
					return err
				}
			case t.IsRegular():
				if why := CheckPath(p); why != "" {
					return bad(p, "%s", why)
				}
				data, exec, err := readFile(root, p, c.lim.Expanded-c.expanded)
				if err != nil {
					return err
				}
				e := entry{path: p, exec: exec, data: data}
				if err := c.add(e); err != nil {
					return err
				}
				es = append(es, e)
			case t&fs.ModeSymlink != 0:
				return bad(p, "a symbolic link: an asset holds plain files and folders")
			default:
				return bad(p, "not a plain file or folder (%v)", t)
			}
		}
		return nil
	}
	if err := walk(""); err != nil {
		return nil, err
	}
	data, err := write(es)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > c.lim.Compressed {
		return nil, bad("", "%d KiB compressed, over a %s asset's %d MiB", len(data)>>10, k, c.lim.Compressed>>20)
	}
	if c.expanded > MaxRatio*int64(len(data)) && c.expanded > 1<<20 {
		return nil, bad("", "expands to more than %d times its compressed size", MaxRatio)
	}
	sum := sha256.Sum256(data)
	return &Archive{Kind: k, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data)), ExpandedBytes: c.expanded,
		Files: c.files, Entries: c.entries, Data: data}, nil
}

// readFile reads the regular file p inside root, at most max bytes, and whether any execute bit is set. It opens
// without following a link at its end and checks the open file is regular.
func readFile(root *os.Root, p string, max int64) ([]byte, bool, error) {
	f, err := root.OpenFile(p, os.O_RDONLY|oNoFollow|oNonblock, 0)
	if err != nil {
		return nil, false, bad(p, "can't be opened: %v", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false, bad(p, "not a plain file")
	}
	if fi.Size() > max {
		return nil, false, bad("", "more files than an asset's cap of expanded bytes")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, false, bad(p, "can't be read: %v", err)
	}
	if int64(len(b)) > max {
		return nil, false, bad("", "more files than an asset's cap of expanded bytes")
	}
	return b, fi.Mode().Perm()&0o111 != 0, nil
}

// write is the archive of es, in their order: a tar (PAX where a path needs it) in one gzip member with no name,
// time or OS.
func write(es []entry) ([]byte, error) {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	gz.Header = gzip.Header{OS: 255} // unknown OS: the same bytes on every system
	tw := tar.NewWriter(gz)
	for _, e := range es {
		h := &tar.Header{Name: e.path, Format: tar.FormatPAX, ModTime: zeroTime}
		switch {
		case e.dir:
			h.Typeflag, h.Name, h.Mode = tar.TypeDir, e.path+"/", 0o755
		case e.exec:
			h.Typeflag, h.Mode, h.Size = tar.TypeReg, 0o755, int64(len(e.data))
		default:
			h.Typeflag, h.Mode, h.Size = tar.TypeReg, 0o644, int64(len(e.data))
		}
		if len(h.Name) <= 100 && isASCII(h.Name) {
			h.Format = tar.FormatUSTAR
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if !e.dir {
			if _, err := tw.Write(e.data); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// zeroTime is every entry's time: none.
var zeroTime = time.Unix(0, 0)

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// Extract reads an archive of kind k from r, checking every rule as it reads, and writes its files and folders
// through dst (an empty folder opened with os.OpenRoot): never through a link, never over a file already there. Its
// SHA-256 must be wantSHA256 (hex), checked once the archive has been read to its end. On any error, what was written
// under dst is the caller's to discard: extract into a fresh folder, and use it only when Extract returns no error.
// spared are values the secret scan leaves alone.
func Extract(r io.Reader, k Kind, wantSHA256 string, dst *os.Root, spared []string) (*Archive, error) {
	if len(wantSHA256) != 64 {
		return nil, bad("", "an asset is extracted only against the SHA-256 it's bound to")
	}
	c, err := newChecker(k, spared)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	counted := &countReader{r: io.LimitReader(r, c.lim.Compressed+1), h: h}
	// gzip reads through br and no buffer of its own, so what's left in br after its member is what came after it.
	br := bufio.NewReader(counted)
	gz, err := gzip.NewReader(br)
	if err != nil {
		return nil, bad("", "not a gzip archive: %v", err)
	}
	gz.Multistream(false)
	tr := tar.NewReader(gz)
	for {
		hd, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, bad("", "not a tar archive: %v", err)
		}
		if counted.n > c.lim.Compressed {
			return nil, bad("", "over a %s asset's %d MiB compressed", k, c.lim.Compressed>>20)
		}
		p := strings.TrimSuffix(hd.Name, "/")
		if err := c.scanPath(p); err != nil {
			return nil, err
		}
		e := entry{path: p}
		switch hd.Typeflag {
		case tar.TypeDir:
			e.dir = true
		case tar.TypeReg:
			if hd.Size < 0 || hd.Size > c.lim.Expanded-c.expanded {
				return nil, bad("", "more than %d MiB of files (a %s asset's cap)", c.lim.Expanded>>20, k)
			}
			if e.data, err = io.ReadAll(io.LimitReader(tr, hd.Size+1)); err != nil || int64(len(e.data)) != hd.Size {
				return nil, bad(p, "truncated")
			}
			e.exec = hd.Mode&0o111 != 0
		default:
			return nil, bad(p, "not a plain file or folder (tar type %q)", string(hd.Typeflag))
		}
		if err := c.add(e); err != nil {
			return nil, err
		}
		if c.expanded > MaxRatio*counted.n && c.expanded > 1<<20 {
			return nil, bad("", "expands to more than %d times its compressed size", MaxRatio)
		}
		if err := place(dst, e); err != nil {
			return nil, err
		}
	}
	// One gzip member and nothing after it: after the tar's end, at most a tar record of zeros (tar pads to one).
	tail, err := io.ReadAll(io.LimitReader(gz, maxTail+1))
	if err != nil {
		return nil, bad("", "not a gzip archive: %v", err)
	}
	if len(tail) > maxTail || bytes.ContainsFunc(tail, func(r rune) bool { return r != 0 }) {
		return nil, bad("", "data after the archive's end")
	}
	if _, err := br.Peek(1); err == nil {
		return nil, bad("", "more after the archive's gzip stream")
	}
	if counted.n > c.lim.Compressed {
		return nil, bad("", "over a %s asset's %d MiB compressed", k, c.lim.Compressed>>20)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if sum != strings.ToLower(wantSHA256) {
		return nil, bad("", "its SHA-256 is %s, not the %s it's bound to", sum, wantSHA256)
	}
	return &Archive{Kind: k, SHA256: sum, Bytes: counted.n, ExpandedBytes: c.expanded, Files: c.files, Entries: c.entries}, nil
}

// place writes e under dst: a folder (its parents too), or a new file with its normalized mode.
func place(dst *os.Root, e entry) error {
	if e.dir {
		if err := dst.MkdirAll(e.path, 0o755); err != nil {
			return bad(e.path, "can't be made: %v", err)
		}
		return nil
	}
	if dir := path.Dir(e.path); dir != "." {
		if err := dst.MkdirAll(dir, 0o755); err != nil {
			return bad(e.path, "can't be made: %v", err)
		}
	}
	mode := os.FileMode(0o644)
	if e.exec {
		mode = 0o755
	}
	f, err := dst.OpenFile(e.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, mode)
	if err != nil {
		return bad(e.path, "can't be written: %v", err)
	}
	_, werr := f.Write(e.data)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		return bad(e.path, "can't be written: %v", err)
	}
	// The umask may have taken bits off: the mode is the archive's.
	if err := dst.Chmod(e.path, mode); err != nil {
		return bad(e.path, "can't be written: %v", err)
	}
	return nil
}

// countReader counts and hashes what's read through it.
type countReader struct {
	r io.Reader
	h io.Writer
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	c.h.Write(p[:n])
	return n, err
}
