package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Docker's agent container has no bind mounts: a host path shows up, with the host user's name in
// it, in the container's /proc/self/mountinfo. What the agent needs is copied into the container's
// own filesystem instead (docker cp, from a tar this package writes), and everything the host
// reads of it is copied out the same way.

// CopyOwner is who owns what a copy puts in the agent's environment (copyInto, WriteTree; a
// backend that copies through its own transport writes the same tar).
type CopyOwner int

const (
	// OwnedByRoot: root's, readable by everyone (directories searchable), writable by nobody else;
	// the host's execute bits kept.
	OwnedByRoot CopyOwner = iota
	// OwnedByAgent: the agent's user's (its ids in the tar, and docker cp -a, which gives the
	// container's user), with the host's modes, the owner always able to read and write.
	OwnedByAgent
	// ExecOnly: root's, a file the agent can run but not read (mode 0711).
	ExecOnly
)

// copyInto copies host (a file, or a directory's contents) into the agent's container at dst, an
// absolute path, owned as own says. Missing parent directories are made, root's; dst itself takes
// host's place (a directory merges into one already there).
func (s *Sandbox) copyInto(ctx context.Context, host, dst string, own CopyOwner) error {
	if !path.IsAbs(dst) || path.Clean(dst) != dst || dst == "/" {
		return fmt.Errorf("sandbox: copying into %q: want a clean absolute path below /", dst)
	}
	uid, gid := 0, 0
	if own == OwnedByAgent {
		uid, gid = s.agentUID, s.agentGID
	}
	// Not archive mode: the container's user is root (its init's), so the tar's uid:gid stand.
	return copyTree(ctx, s.agent, "/", host, strings.TrimPrefix(dst, "/"), own, uid, gid, false)
}

// copyTree copies host into container (created or running) below root, at rel (slash-separated,
// relative to root), as WriteTree writes it. With archive (docker cp -a) what's copied is the
// container's user's, whatever the tar says; without, the tar's uid:gid stand. root must be
// writable: the container's own filesystem, or a volume in a read-only one.
func copyTree(ctx context.Context, container, root, host, rel string, own CopyOwner, uid, gid int, archive bool) error {
	err := cpIn(ctx, container, root, archive, func(w io.Writer) error {
		return WriteTree(w, host, rel, own, uid, gid)
	})
	if err != nil {
		return fmt.Errorf("sandbox: copying %s to %s: %w", filepath.Base(host), path.Join(root, rel), err)
	}
	return nil
}

// cpIn streams the tar write writes into container at root (docker cp - container:root).
func cpIn(ctx context.Context, container, root string, archive bool, write func(io.Writer) error) error {
	pr, pw := io.Pipe()
	werr := make(chan error, 1)
	go func() {
		err := write(pw)
		pw.CloseWithError(err)
		werr <- err
	}()
	args := []string{"cp"}
	if archive {
		args = append(args, "-a")
	}
	args = append(args, "-", container+":"+root)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = pr
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	pr.CloseWithError(io.ErrClosedPipe) // a failed docker cp stops the writer
	// A tar cut short by the writer's failure may still have been taken: its error counts too.
	if wErr := <-werr; wErr != nil && !errors.Is(wErr, io.ErrClosedPipe) {
		return wErr
	}
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// WriteTree writes src (a file, or a directory and what's below it) to w as a tar whose entries
// are named from name (slash-separated, relative to /) and owned by uid:gid. Regular files,
// directories and symlinks are copied; anything else is left out. A symlink at src itself is
// followed (the tree is what it names, never a link to a host path); below it, symlinks are
// copied as links, and a file is opened without following one.
func WriteTree(w io.Writer, src, name string, own CopyOwner, uid, gid int) error {
	real, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	src = real
	tw := tar.NewWriter(w)
	err = filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		n := name
		if rel != "." {
			n = name + "/" + filepath.ToSlash(rel)
		}
		link := ""
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		case info.IsDir(), info.Mode().IsRegular():
		default:
			return nil
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name, h.Uname, h.Gname, h.Uid, h.Gid = n, "", "", uid, gid
		if info.IsDir() {
			h.Name += "/"
		}
		h.Mode = int64(copyMode(info, own))
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() != info.Size() {
			return fmt.Errorf("%s changed while it was copied", filepath.Base(p))
		}
		// Exactly the size in the header: a file that grew since is cut there, one that shrank fails.
		_, err = io.CopyN(tw, f, h.Size)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// copyMode is a copied entry's permission bits for its owner.
func copyMode(info os.FileInfo, own CopyOwner) os.FileMode {
	perm := info.Mode().Perm()
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return 0o777
	case own == OwnedByAgent && info.IsDir():
		return perm | 0o700
	case own == OwnedByAgent:
		return perm | 0o600
	case info.IsDir():
		return 0o755
	case own == ExecOnly:
		return 0o711
	case perm&0o111 != 0:
		return 0o755
	default:
		return 0o644
	}
}

// CopyIn copies a host file or directory into the agent container at path (path takes its
// place; a directory merges into one already there), root's, readable by the agent but not
// writable: for what only grading may see, after the session.
func (s *Sandbox) CopyIn(ctx context.Context, host, path string) error {
	return s.copyInto(ctx, host, path, OwnedByRoot)
}

// CopyOut copies the agent's path to host: a file, or a directory's contents (merged into host).
// Only regular files (their owner can always read and write the copy), directories and symlinks
// are written, and hard links as copies; anything else is skipped and counted (CopySkipped). The
// copy is confined to host: nothing in it can make it write elsewhere.
func (s *Sandbox) CopyOut(ctx context.Context, p, host string) error {
	n, err := copyFrom(ctx, s.agent, p, host, nil)
	s.skipped.Add(int64(n))
	return err
}

// CopyOutOmitting is CopyOut leaving out every entry omit names (by its slash-separated path
// below p) and everything below it: such entries are read from the copy's stream but never
// written, and aren't counted as skipped (Instance.CopyOutOmitting).
func (s *Sandbox) CopyOutOmitting(ctx context.Context, p, host string, omit func(rel string) bool) error {
	n, err := copyFrom(ctx, s.agent, p, host, omit)
	s.skipped.Add(int64(n))
	return err
}

// copyFrom copies container's path p (a file, or a directory's contents) to host, as CopyOut
// does, from a running or stopped container; it counts what it skipped. omit, if set, leaves
// entries out (ExtractTreeOmitting).
func copyFrom(ctx context.Context, container, p, host string, omit func(string) bool) (int, error) {
	if err := os.MkdirAll(filepath.Dir(host), 0o700); err != nil {
		return 0, err
	}
	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := exec.CommandContext(cctx, "docker", "cp", container+":"+p, "-")
	ownGroup(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("sandbox: copying %s out: %w", p, err)
	}
	// A copy that stalls is abandoned, as cpOut's are; one that can't be extracted (too big, a
	// bad entry) is stopped, never read to its end.
	t := time.AfterFunc(copyIdle, func() { cancel(errStalled) })
	defer t.Stop()
	n, xerr := ExtractTreeOmitting(&idleReader{r: stdout, t: t}, host, path.Base(path.Clean(p)), omit)
	if xerr != nil {
		if errors.Is(context.Cause(cctx), errStalled) {
			xerr = fmt.Errorf("%w (%s)", errStalled, copyIdle) // the stall ended the stream, not the tar
		}
		cancel(xerr)
		_ = cmd.Wait()
		if msg := strings.TrimSpace(stderr.String()); msg != "" { // docker's own failure (no such path)
			return n, fmt.Errorf("sandbox: copying %s out: %w: %s", p, xerr, msg)
		}
		return n, fmt.Errorf("sandbox: copying %s out: %w", p, xerr)
	}
	_, _ = io.Copy(io.Discard, stdout) // a tar's trailing padding
	if err := cmd.Wait(); err != nil {
		if errors.Is(context.Cause(cctx), errStalled) {
			return n, fmt.Errorf("sandbox: copying %s out: %w (%s)", p, errStalled, copyIdle)
		}
		return n, fmt.Errorf("sandbox: copying %s out: %v: %s", p, err, strings.TrimSpace(stderr.String()))
	}
	return n, nil
}

// ExtractTree writes a tar of one file or directory named want (docker cp's: a lone file, or every
// entry under the directory's name) to host: the file itself, or the directory's contents into
// host. Entries go through an os.Root at host (or its parent, for a file), so neither a name nor a
// symlink can lead out of it; what's at an entry's path is replaced. Other kinds of entries are
// skipped and counted; a tar of any other shape is refused.
func ExtractTree(r io.Reader, host, want string) (skipped int, err error) {
	return ExtractTreeOmitting(r, host, want, nil)
}

// ExtractMaxBytes and ExtractMaxEntries bound one extraction (ExtractTree): the bytes it writes,
// each hard link counted as the copy it becomes, and its entries. The agent writes what's
// extracted, so a copy past them (a huge sparse file, a million hard links to one file) fails
// with ErrTooBig instead of filling the host's disk.
var (
	ExtractMaxBytes   int64 = 8 << 30
	ExtractMaxEntries       = 1 << 20
)

// omitFactor bounds what an extraction reads but leaves out (ExtractTreeOmitting's omitted
// entries, a dependency folder): omitFactor times ExtractMaxBytes and ExtractMaxEntries. Nothing
// of it is written, but reading it off the copy's stream takes time.
const omitFactor = 4

// ErrTooBig is an extraction past ExtractMaxBytes or ExtractMaxEntries (or, for what it leaves
// out, omitFactor times them).
var ErrTooBig = errors.New("the copy is too big")

// extractBudget is what's left of one extraction's bounds.
type extractBudget struct {
	bytes   int64
	entries int
	// What's left for omitted entries: their declared sizes and their count.
	omitBytes   int64
	omitEntries int
}

func newBudget() *extractBudget {
	return &extractBudget{bytes: ExtractMaxBytes, entries: ExtractMaxEntries,
		omitBytes: omitFactor * ExtractMaxBytes, omitEntries: omitFactor * ExtractMaxEntries}
}

// omit takes an omitted entry of size bytes from the budget.
func (b *extractBudget) omit(size int64) error {
	b.omitBytes -= max(size, 0)
	if b.omitEntries--; b.omitEntries < 0 || b.omitBytes < 0 {
		return fmt.Errorf("%w: what it leaves out is more than %d entries or %d bytes", ErrTooBig, omitFactor*ExtractMaxEntries, omitFactor*ExtractMaxBytes)
	}
	return nil
}

// entry takes one entry from the budget.
func (b *extractBudget) entry() error {
	if b.entries--; b.entries < 0 {
		return fmt.Errorf("%w: more than %d entries", ErrTooBig, ExtractMaxEntries)
	}
	return nil
}

// reader is r, failing with ErrTooBig past what's left of the budget's bytes.
func (b *extractBudget) reader(r io.Reader) io.Reader { return &budgetReader{r: r, b: b} }

type budgetReader struct {
	r io.Reader
	b *extractBudget
}

func (br *budgetReader) Read(p []byte) (int, error) {
	n, err := br.r.Read(p)
	if br.b.bytes -= int64(n); br.b.bytes < 0 {
		return n, fmt.Errorf("%w: more than %d bytes", ErrTooBig, ExtractMaxBytes)
	}
	return n, err
}

// ExtractTreeOmitting is ExtractTree leaving out, from a directory's copy, every entry omit
// names (its slash-separated path below the directory) and what's below it, uncounted; a hard
// link to an omitted file is left out too. A nil omit leaves nothing out.
func ExtractTreeOmitting(r io.Reader, host, want string, omit func(rel string) bool) (skipped int, err error) {
	tr := tar.NewReader(r)
	h, err := tr.Next()
	if err == io.EOF {
		return 0, errors.New("nothing to copy")
	}
	if err != nil {
		return 0, err
	}
	top := strings.TrimSuffix(path.Clean(h.Name), "/")
	if top != want {
		return 0, fmt.Errorf("the copy is of %q, not %q", top, want)
	}
	budget := newBudget()
	if h.Typeflag != tar.TypeDir {
		// One file (or link): host is its path.
		root, err := os.OpenRoot(filepath.Dir(host))
		if err != nil {
			return 0, err
		}
		defer root.Close()
		ok, err := writeEntry(root, tr, h, filepath.Base(host), nil, budget)
		if !ok {
			skipped++
		}
		if err == nil {
			if _, nerr := tr.Next(); nerr != io.EOF {
				err = errors.New("the copy of one file holds more than one entry")
			}
		}
		return skipped, err
	}
	if err := os.MkdirAll(host, 0o700); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(host)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	names := &exactNames{root: root, dirs: map[string]map[string]bool{}}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return skipped, nil
		}
		if err != nil {
			return skipped, err
		}
		rel, ok := below(top, h.Name)
		if !ok {
			return skipped, fmt.Errorf("%q isn't below %q", h.Name, top)
		}
		if rel == "" {
			continue
		}
		if omitted(omit, rel) {
			if err := budget.omit(h.Size); err != nil {
				return skipped, err
			}
			continue
		}
		if err := budget.entry(); err != nil {
			return skipped, err
		}
		if h.Typeflag == tar.TypeLink {
			if t, ok := below(top, h.Linkname); ok && omitted(omit, t) {
				continue
			}
		}
		local := filepath.FromSlash(rel)
		if err := names.claim(local); err != nil {
			return skipped, err
		}
		wrote, err := writeEntry(root, tr, h, local, func(link string) (string, bool) {
			t, ok := below(top, link)
			if !ok || !names.exact(filepath.FromSlash(t)) {
				return "", false // a target the copy didn't write under that very name is skipped
			}
			return t, true
		}, budget)
		if err != nil {
			return skipped, err
		}
		if wrote {
			names.wrote(local, h.Typeflag == tar.TypeDir)
		} else {
			skipped++
		}
	}
}

// ErrFoldedNames is an extraction refused because two of the copy's names are one on the host's
// filesystem (APFS's default folds case and Unicode forms): written as they come, the later
// would replace the earlier, or a whole folder of it, and the snapshot would lack what the agent
// wrote. Or an entry lies under one the copy made a symlink, which no filesystem's copy has.
var ErrFoldedNames = errors.New("the copy holds names this host's filesystem can't tell apart")

// exactNames are the names each directory below an extraction's root holds, exactly as they were
// written (or, for a directory that was there before, as the filesystem lists them): an entry
// whose exact name isn't among its directory's, though the filesystem finds something under it,
// is one the filesystem folded onto another. No folding rule is assumed: the filesystem says.
type exactNames struct {
	root *os.Root
	dirs map[string]map[string]bool // by directory, relative to root ("." for root)
}

// names is dir's exact names, listed from the filesystem the first time for a directory the
// extraction didn't make.
func (x *exactNames) names(dir string) (map[string]bool, error) {
	if n, ok := x.dirs[dir]; ok {
		return n, nil
	}
	f, err := x.root.Open(dir)
	if err != nil {
		return nil, err
	}
	list, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return nil, err
	}
	n := make(map[string]bool, len(list))
	for _, e := range list {
		n[e] = true
	}
	x.dirs[dir] = n
	return n, nil
}

// claim readies rel to be written: each folder above it made (or found) under its exact name,
// none of them a symlink or a name the filesystem folded onto another, and rel itself either one
// of its folder's exact names (replaced, as before) or nothing the filesystem finds.
func (x *exactNames) claim(rel string) error {
	dir := "."
	for _, c := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
		if c == "." {
			break
		}
		p := filepath.Join(dir, c)
		n, err := x.names(dir)
		if err != nil {
			return err
		}
		if n[c] {
			st, err := x.root.Lstat(p)
			if err != nil {
				return err
			}
			if !st.IsDir() {
				return fmt.Errorf("%w: %q is under %q, which isn't a folder", ErrFoldedNames, filepath.ToSlash(rel), filepath.ToSlash(p))
			}
		} else {
			if err := x.unseen(p, rel); err != nil {
				return err
			}
			if err := x.root.Mkdir(p, 0o700); err != nil {
				return err
			}
			n[c] = true
			x.dirs[p] = map[string]bool{}
		}
		dir = p
	}
	n, err := x.names(dir)
	if err != nil {
		return err
	}
	if n[filepath.Base(rel)] {
		return nil
	}
	return x.unseen(rel, rel)
}

// unseen fails when the filesystem finds something at p, whose exact name its folder doesn't
// hold: the name was folded onto another entry, which the error names (entry is what was being
// written).
func (x *exactNames) unseen(p, entry string) error {
	st, err := x.root.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	other := filepath.Join(dir, "?")
	if n, nerr := x.names(dir); nerr == nil {
		for name := range n {
			if o, oerr := x.root.Lstat(filepath.Join(dir, name)); oerr == nil && os.SameFile(o, st) {
				other = filepath.Join(dir, name)
				break
			}
		}
	}
	return fmt.Errorf("%w: %q and %q are one name here (the filesystem folds case or Unicode forms)", ErrFoldedNames,
		filepath.ToSlash(other), filepath.ToSlash(entry))
}

// wrote records rel as written under its exact name. A directory's own names are listed when
// first needed (one just made lists empty); what was known below a directory a non-directory
// replaced is forgotten.
func (x *exactNames) wrote(rel string, isDir bool) {
	if n, err := x.names(filepath.Dir(rel)); err == nil {
		n[filepath.Base(rel)] = true
	}
	if isDir {
		return
	}
	prefix := rel + string(filepath.Separator)
	for d := range x.dirs {
		if d == rel || strings.HasPrefix(d, prefix) {
			delete(x.dirs, d)
		}
	}
}

// exact reports whether every component of rel is one of its folder's exact names.
func (x *exactNames) exact(rel string) bool {
	dir := "."
	for _, c := range strings.Split(rel, string(filepath.Separator)) {
		n, err := x.names(dir)
		if err != nil || !n[c] {
			return false
		}
		dir = filepath.Join(dir, c)
	}
	return true
}

// omitted says whether omit leaves out rel: rel itself or a folder above it.
func omitted(omit func(string) bool, rel string) bool {
	if omit == nil {
		return false
	}
	for p := rel; p != "." && p != "" && p != "/"; p = path.Dir(p) {
		if omit(p) {
			return true
		}
	}
	return false
}

// below is name's path under top ("" for top itself), false if it isn't under top or isn't local.
func below(top, name string) (string, bool) {
	n := strings.TrimSuffix(path.Clean(name), "/")
	if n == top {
		return "", true
	}
	rel, ok := strings.CutPrefix(n, top+"/")
	if !ok || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", false
	}
	return rel, true
}

// writeEntry writes one entry at rel in root, replacing what's there: false for a kind it skips.
// hardlink maps a hard link's target to its path in root (nil: hard links are skipped).
func writeEntry(root *os.Root, tr *tar.Reader, h *tar.Header, rel string, hardlink func(string) (string, bool), budget *extractBudget) (bool, error) {
	if !filepath.IsLocal(rel) {
		return false, fmt.Errorf("%q leaves the folder", rel)
	}
	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return false, err
		}
	}
	clear := func() error {
		st, err := root.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.IsDir() {
			return root.RemoveAll(rel)
		}
		return root.Remove(rel)
	}
	switch h.Typeflag {
	case tar.TypeDir:
		if st, err := root.Lstat(rel); err == nil && st.IsDir() {
			return true, nil
		}
		if err := clear(); err != nil {
			return false, err
		}
		return true, root.Mkdir(rel, 0o700)
	case tar.TypeReg:
		if err := clear(); err != nil {
			return false, err
		}
		return true, writeFile(root, rel, budget.reader(tr), os.FileMode(h.Mode).Perm()&0o700|0o600)
	case tar.TypeSymlink:
		if err := clear(); err != nil {
			return false, err
		}
		return true, root.Symlink(h.Linkname, rel)
	case tar.TypeLink:
		if hardlink == nil {
			return false, nil
		}
		target, ok := hardlink(h.Linkname)
		if !ok || target == "" {
			return false, nil
		}
		src, err := root.OpenFile(filepath.FromSlash(target), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return false, nil
		}
		defer src.Close()
		st, err := src.Stat()
		if err != nil || !st.Mode().IsRegular() {
			return false, nil
		}
		if err := clear(); err != nil {
			return false, err
		}
		return true, writeFile(root, rel, budget.reader(src), st.Mode().Perm()|0o600)
	default:
		return false, nil
	}
}

func writeFile(root *os.Root, rel string, r io.Reader, perm os.FileMode) error {
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
