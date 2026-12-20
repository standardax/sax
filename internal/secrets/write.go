package secrets

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/redact"
)

// Writing a secret back: sax mcp-auth stores a token bundle, and a run stores a rotated refresh
// token where it read it. A source that can be written implements Writer; the environment can't
// (a ReadOnlyError), nor can a reference pinned to one version of a secret.

// Writer is a Source that can store a new value for a reference.
type Writer interface {
	Source
	// Write stores value for ref, replacing what it held. Its errors never carry the value.
	Write(ctx context.Context, ref, value string) error
}

// ErrReadOnly is wrapped by a ReadOnlyError.
var ErrReadOnly = errors.New("the secret's source can't be written")

// ReadOnlyError is a reference sax can read but not write: a variable, or a Secret Manager
// reference pinned to a version.
type ReadOnlyError struct{ Ref, Why string }

// Error names the reference and why it can't be written.
func (e *ReadOnlyError) Error() string {
	return fmt.Sprintf("%s can't be written: %s", Describe(e.Ref), e.Why)
}

// Unwrap is ErrReadOnly.
func (e *ReadOnlyError) Unwrap() error { return ErrReadOnly }

// Writable reports why ref can't be written (a *ReadOnlyError), or nil when its scheme has a
// writer: offline, without asking the source.
func (r *Resolver) Writable(ref string) error {
	if err := Check(ref); err != nil {
		return err
	}
	s := Scheme(ref)
	if s == "" {
		return &ReadOnlyError{Ref: ref, Why: "a variable is read from the environment, and sax can't change it"}
	}
	if sc, _ := schemeDef(s); sc.Writable != nil {
		if err := sc.Writable(ref); err != nil {
			return err
		}
	}
	src, ok := r.source(s)
	if !ok {
		return fmt.Errorf("no source for %s:// references", s)
	}
	if _, ok := src.(Writer); !ok {
		return &ReadOnlyError{Ref: ref, Why: "its source can't be written"}
	}
	return nil
}

// Write stores value for ref through its source, and caches it as ref's value for the
// invocation. A reference that can't be written is a *ReadOnlyError.
func (r *Resolver) Write(ctx context.Context, ref, value string) error {
	if err := r.Writable(ref); err != nil {
		return err
	}
	src, _ := r.source(Scheme(ref))
	w := src.(Writer)
	if err := w.Write(ctx, ref, value); err != nil {
		return err
	}
	value = strings.TrimSpace(value) // as a read gives it (fetch)
	r.mu.Lock()
	if value == "" {
		delete(r.cache, cacheKey(ref)) // "" is no value: the next read asks the source
	} else {
		r.cache[cacheKey(ref)] = value
	}
	r.mu.Unlock()
	return nil
}

// preflighter is a Writer that can check, without writing, that a write to ref would be taken:
// the reference names something that exists and the sign-in reaches it.
type preflighter interface {
	Preflight(ctx context.Context, ref string) error
}

// Preflight is Writable, then the source's own check, online, that a write to ref would be taken
// (a file's folder and any file already there pass a read's checks; a 1Password item has the
// field; a Secret Manager secret exists and the credentials reach it). It never writes: mcp-auth
// runs it before the browser opens, so a token issued isn't lost to a store that would refuse it.
func (r *Resolver) Preflight(ctx context.Context, ref string) error {
	if err := r.Writable(ref); err != nil {
		return err
	}
	src, _ := r.source(Scheme(ref))
	if p, ok := src.(preflighter); ok {
		return p.Preflight(ctx, ref)
	}
	return nil
}

// fileWritable checks the file's folder: it must exist, be the user's alone, outside git.
func fileWritable(ref string) error {
	root, _, err := fileDir(ref)
	if err != nil {
		return err
	}
	return root.Close()
}

// fileRE is a file reference: file:// and an absolute, clean path.
var fileRE = regexp.MustCompile(`^file://(/[^\x00\n]*)$`)

// File resolves file:///absolute/path references: a file holding one secret, readable and
// writable by its owner only (0600), owned by this user, not a symlink, and outside every git
// working tree, so it can't be committed by accident. It's written atomically, 0600.
type File struct{}

// Scheme is "file".
func (File) Scheme() string { return "file" }

// filePath is ref's path, checked: absolute and clean.
func filePath(ref string) (string, error) {
	m := fileRE.FindStringSubmatch(ref)
	if m == nil || filepath.Clean(m[1]) != m[1] {
		return "", fmt.Errorf("%q: a file reference is file:// and an absolute, clean path", ref)
	}
	return m[1], nil
}

// fileDir opens ref's folder, its symlinks resolved once, as a root every read and write then
// goes through (so swapping the folder afterwards changes nothing): it must exist, be a folder
// of this user's that no one else can write, and lie outside every git working tree, as given
// and as resolved. It returns the root and the file's name in it.
func fileDir(ref string) (*os.Root, string, error) {
	p, err := filePath(ref)
	if err != nil {
		return nil, "", err
	}
	if fileSupported != "" {
		return nil, "", fmt.Errorf("%s: %s", ref, fileSupported)
	}
	dir := filepath.Dir(p)
	if tree := gitTree(dir); tree != "" {
		return nil, "", fmt.Errorf("%s is inside the git working tree %s: keep secrets outside every repository", ref, tree)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, "", fmt.Errorf("%s: its folder: %v", ref, Plain(err))
	}
	if tree := gitTree(real); tree != "" {
		return nil, "", fmt.Errorf("%s is inside the git working tree %s: keep secrets outside every repository", ref, tree)
	}
	// Every ancestor must be one no other user can change, or the path checked above could be
	// swapped (a .git planted, a folder renamed) before the open below.
	if err := ancestorsFixed(ref, filepath.Dir(real)); err != nil {
		return nil, "", err
	}
	// The folder itself, before the open: a folder, ours, closed to others. The open below must
	// then reach this same folder, not one swapped in for it since gitTree read the path.
	before, err := os.Lstat(real)
	if err == nil {
		err = checkDir(ref, before)
	} else {
		err = fmt.Errorf("%s: its folder: %v", ref, Plain(err))
	}
	if err != nil {
		return nil, "", err
	}
	if beforeOpen != nil {
		beforeOpen(real)
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return nil, "", fmt.Errorf("%s: its folder: %v", ref, Plain(err))
	}
	fi, err := root.Stat(".")
	if err == nil {
		err = checkDir(ref, fi)
		if err == nil && !os.SameFile(before, fi) {
			err = fmt.Errorf("%s: its folder changed while it was checked", ref)
		}
	} else {
		err = fmt.Errorf("%s: its folder: %v", ref, Plain(err))
	}
	if err != nil {
		root.Close()
		return nil, "", err
	}
	return root, filepath.Base(p), nil
}

// beforeOpen, when set (by tests), runs between fileDir's checks and its open of the folder.
var beforeOpen func(real string)

// checkDir refuses a secret file's folder that isn't one of this user's folders, or that others
// can write.
func checkDir(ref string, fi os.FileInfo) error {
	var err error
	switch {
	case !fi.IsDir():
		err = fmt.Errorf("%s: its folder isn't one", ref)
	case fi.Mode().Perm()&0o022 != 0:
		err = fmt.Errorf("%s: others can write its folder (mode %04o): keep secrets in a folder only you can write", ref, fi.Mode().Perm())
	case !ownedByMe(fi):
		err = fmt.Errorf("%s: its folder belongs to another user", ref)
	}
	return err
}

// ancestorsFixed refuses a folder with an ancestor (dir and every folder above it) that another
// user could change: one others can write that isn't sticky, or one owned by anyone but this
// user or root. dir has its symlinks resolved.
func ancestorsFixed(ref, dir string) error {
	for d := dir; ; {
		fi, err := os.Lstat(d)
		if err != nil {
			return fmt.Errorf("%s: its folder: %v", ref, Plain(err))
		}
		switch {
		case fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky == 0:
			return fmt.Errorf("%s: others can write %s, above its folder (mode %04o): keep secrets where only you and root can change the path", ref, d, fi.Mode().Perm())
		case !ownedByMeOrRoot(fi):
			return fmt.Errorf("%s: %s, above its folder, belongs to another user: keep secrets where only you and root can change the path", ref, d)
		}
		up := filepath.Dir(d)
		if up == d {
			return nil
		}
		d = up
	}
}

// gitTree is the git working tree holding dir ("" for none): the nearest ancestor with a .git.
func gitTree(dir string) string {
	for d := dir; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		up := filepath.Dir(d)
		if up == d {
			return ""
		}
		d = up
	}
}

// checkFile refuses what a secret file mustn't be: anything but a regular file, readable or
// writable by anyone but its owner, or someone else's.
func checkFile(ref string, fi os.FileInfo) error {
	switch {
	case fi.Mode()&os.ModeType != 0:
		return fmt.Errorf("%s isn't a regular file (a symlink, a directory or a device)", ref)
	case fi.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("%s is readable or writable by others (mode %04o): chmod 600 it", ref, fi.Mode().Perm())
	case !ownedByMe(fi):
		return fmt.Errorf("%s belongs to another user", ref)
	}
	return nil
}

// ResolveBatch reads each file whole (at most 1 MiB), a missing one absent.
func (File) ResolveBatch(_ context.Context, refs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, ref := range refs {
		v, ok, err := readFile(ref)
		if err != nil {
			return nil, err
		}
		if ok {
			out[ref] = v
		}
	}
	return out, nil
}

// readFile reads a file reference through its folder's root; ok is false for a missing file. A
// missing folder is an error, as a file reference's folder must exist.
func readFile(ref string) (string, bool, error) {
	root, name, err := fileDir(ref)
	if err != nil {
		return "", false, err
	}
	defer root.Close()
	fi, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err == nil {
		err = checkFile(ref, fi)
	}
	if err != nil {
		return "", false, err
	}
	f, err := root.OpenFile(name, os.O_RDONLY|noFollow, 0)
	if err != nil {
		return "", false, fmt.Errorf("%s: %v", ref, Plain(err))
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || checkFile(ref, fi) != nil {
		return "", false, fmt.Errorf("%s changed while it was read", ref)
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return "", false, fmt.Errorf("%s: reading: %v", ref, Plain(err))
	}
	if len(b) > 1<<20 {
		return "", false, fmt.Errorf("%s is over 1 MiB", ref)
	}
	return strings.TrimSuffix(string(b), "\n"), true, nil // the one newline Write adds
}

// Preflight checks the file's folder as a write does, and that its owner can write it, and any
// file already there as a write does (without reading it: a file over a read's 1 MiB is still
// one a write replaces).
func (File) Preflight(_ context.Context, ref string) error {
	root, name, err := fileDir(ref)
	if err != nil {
		return err
	}
	defer root.Close()
	if fi, err := root.Stat("."); err != nil {
		return fmt.Errorf("%s: its folder: %v", ref, Plain(err))
	} else if fi.Mode().Perm()&0o200 == 0 {
		return fmt.Errorf("%s: you can't write its folder (mode %04o)", ref, fi.Mode().Perm())
	}
	if fi, err := root.Lstat(name); err == nil {
		return checkFile(ref, fi)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: %v", ref, Plain(err))
	}
	return nil
}

// Write replaces the file atomically (a new 0600 file renamed over it). An existing file must
// pass the same checks as a read; the directory must exist.
func (File) Write(_ context.Context, ref, value string) error {
	root, name, err := fileDir(ref)
	if err != nil {
		return err
	}
	defer root.Close()
	if fi, err := root.Lstat(name); err == nil {
		if err := checkFile(ref, fi); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: %v", ref, Plain(err))
	}
	tmpName := "." + name + "." + randomSuffix()
	tmp, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollow, 0o600)
	if err != nil {
		return fmt.Errorf("%s: %v", ref, Plain(err))
	}
	defer root.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("%s: %v", ref, Plain(err))
	}
	if _, err := tmp.WriteString(value + "\n"); err != nil {
		tmp.Close()
		return fmt.Errorf("%s: writing: %v", ref, Plain(err))
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("%s: %v", ref, Plain(err))
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%s: %v", ref, Plain(err))
	}
	if err := root.Rename(tmpName, name); err != nil {
		return fmt.Errorf("%s: %v", ref, Plain(err))
	}
	return nil
}

// randomSuffix is a temporary file's random suffix.
func randomSuffix() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Plain is err's inner error when it's an *os.PathError, *os.LinkError, *os.SyscallError or
// *url.Error (which repeat a path or URL the message already names), else err itself: never nil
// for a non-nil err, as errors.Unwrap is for an error that wraps nothing.
func Plain(err error) error {
	var pe *os.PathError
	var le *os.LinkError
	var se *os.SyscallError
	var ue *url.Error
	switch {
	case errors.As(err, &pe):
		return pe.Err
	case errors.As(err, &le):
		return le.Err
	case errors.As(err, &se):
		return se.Err
	case errors.As(err, &ue):
		return ue.Err
	}
	return err
}

// Scrub replaces each secret (at least 4 characters) in msg, in every form redaction knows (raw,
// URL- and JSON-escaped, base64 whole or inside a longer text), with "[redacted]", longest first
// so a short secret inside a longer one leaves no part of it behind. A secret that is a JSON
// object (a token bundle) has its secret fields (tokens, client secrets, passwords, keys)
// scrubbed as secrets of their own, not its ordinary ones (kind, scope, token_url, client_id),
// and anything shaped like a key (redact.KeyShapedRE) is scrubbed too.
func Scrub(msg string, secrets []string) string {
	var all []string
	for _, v := range secrets {
		all = append(all, v)
		all = append(all, secretFields(v)...)
	}
	return redact.Strings(all, "", redact.Options{KeyShaped: true, URIPasswords: true, MinLen: 4}).String(msg)
}

// secretField reports whether a JSON key names a secret value: a token (access_token,
// refresh_token, id_token, token), a secret, a password or a key.
func secretField(k string) bool {
	k = strings.ToLower(k)
	return k == "token" || strings.HasSuffix(k, "_token") || strings.Contains(k, "secret") ||
		strings.Contains(k, "password") || k == "key" || strings.HasSuffix(k, "_key") || k == "assertion"
}

// secretFields is every string value, at any depth, under a secretField key of v read as a JSON
// object or array (none when it isn't one).
func secretFields(v string) []string {
	var doc any
	if json.Unmarshal([]byte(v), &doc) != nil {
		return nil
	}
	var out []string
	var walk func(x any, secret bool)
	walk = func(x any, secret bool) {
		switch x := x.(type) {
		case string:
			if secret {
				out = append(out, x)
			}
		case map[string]any:
			for k, e := range x {
				walk(e, secret || secretField(k))
			}
		case []any:
			for _, e := range x {
				walk(e, secret)
			}
		}
	}
	walk(doc, false)
	return out
}
