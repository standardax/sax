package secrets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// outsideGit is a temporary folder, checked to be outside any git working tree (a TMPDIR inside a
// repository would make every file reference refused).
func outsideGit(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if gitTree(dir) != "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("the temporary folder %s is inside a git working tree: set TMPDIR outside it", dir)
		}
		t.Skipf("the temporary folder %s is inside a git working tree", dir)
	}
	return dir
}

// A file reference round-trips: written atomically 0600, read back; a group- or world-readable
// file, a symlink, a relative or unclean path, and a file inside a git working tree are refused,
// for reads and writes alike.
func TestFileReferences(t *testing.T) {
	ctx := context.Background()
	dir := outsideGit(t)
	ref := "file://" + filepath.Join(dir, "token.json")
	r := NewResolver(File{})
	if err := r.Write(ctx, ref, `{"a":"value-one-0123"}`); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "token.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", fi.Mode(), err)
	}
	if v, err := NewResolver(File{}).Get(ctx, ref); err != nil || v != `{"a":"value-one-0123"}` {
		t.Fatalf("read back %q, %v", v, err)
	}
	if err := r.Write(ctx, ref, "value-two-0123456"); err != nil {
		t.Fatal(err)
	}
	if v, _ := NewResolver(File{}).Get(ctx, ref); v != "value-two-0123456" {
		t.Fatalf("rewritten: %q", v)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("a temporary file stayed: %v", ents)
	}
	if v, err := NewResolver(File{}).Get(ctx, "file://"+filepath.Join(dir, "absent")); err != nil || v != "" {
		t.Errorf("a missing file: %q, %v", v, err)
	}

	loose := filepath.Join(dir, "loose")
	os.WriteFile(loose, []byte("value-loose-0123"), 0o644)
	os.Chmod(loose, 0o644)
	if _, err := NewResolver(File{}).Get(ctx, "file://"+loose); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("a 0644 file: %v", err)
	}
	if err := r.Write(ctx, "file://"+loose, "x-value-01234567"); err == nil {
		t.Error("a 0644 file was written over")
	}
	link := filepath.Join(dir, "link")
	os.Symlink(filepath.Join(dir, "token.json"), link)
	if _, err := NewResolver(File{}).Get(ctx, "file://"+link); err == nil {
		t.Error("a symlink was read")
	}
	if err := r.Write(ctx, "file://"+link, "x-value-01234567"); err == nil {
		t.Error("a symlink was written through")
	}
	for _, bad := range []string{"file://relative/x", "file://" + dir + "/../x", "file://"} {
		if err := Check(bad); err == nil {
			t.Errorf("%s: want a syntax error", bad)
		}
	}

	repo := filepath.Join(dir, "repo")
	os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	os.MkdirAll(filepath.Join(repo, "sub"), 0o700)
	inside := filepath.Join(repo, "sub", "token.json")
	os.WriteFile(inside, []byte("value-inside-0123"), 0o600)
	if _, err := NewResolver(File{}).Get(ctx, "file://"+inside); err == nil || !strings.Contains(err.Error(), "git working tree") {
		t.Errorf("a file in a repository was read: %v", err)
	}
	if err := r.Write(ctx, "file://"+filepath.Join(repo, "new.json"), "value-new-012345"); err == nil || !strings.Contains(err.Error(), "git working tree") {
		t.Errorf("a file in a repository was written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "new.json")); err == nil {
		t.Error("the refused write left a file")
	}
	// A folder outside that's a symlink into the repository is inside it.
	via := filepath.Join(dir, "via")
	os.Symlink(filepath.Join(repo, "sub"), via)
	if err := r.Write(ctx, "file://"+filepath.Join(via, "new.json"), "value-new-012345"); err == nil || !strings.Contains(err.Error(), "git working tree") {
		t.Errorf("a write through a symlinked folder into a repository: %v", err)
	}
	if _, err := NewResolver(File{}).Get(ctx, "file://"+filepath.Join(via, "token.json")); err == nil {
		t.Error("a read through a symlinked folder into a repository")
	}
	if _, err := os.Stat(filepath.Join(repo, "sub", "new.json")); err == nil {
		t.Error("the refused write left a file in the repository")
	}
}

// A variable can't be written: Write says so and changes nothing; a file can.
func TestWritable(t *testing.T) {
	r := NewResolver(Env{}, File{})
	for _, ref := range []string{"SOME_VAR"} {
		if err := r.Writable(ref); !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s: want read-only, got %v", ref, err)
		}
		if err := r.Write(context.Background(), ref, "value-012345678"); !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s: Write: %v", ref, err)
		}
	}
	for _, ref := range []string{"file://" + filepath.Join(outsideGit(t), "x")} {
		if err := r.Writable(ref); err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
	if err := NewResolver(Env{}).Writable("file://" + filepath.Join(outsideGit(t), "x")); err == nil {
		t.Error("a resolver without files says file:// can be written")
	}
}

// Forget drops cached values, so the next read asks the source again (a token another run
// rotated while this one waited for its lock).
func TestForget(t *testing.T) {
	dir := outsideGit(t)
	ref := "file://" + filepath.Join(dir, "t")
	os.WriteFile(filepath.Join(dir, "t"), []byte("value-one-0123456"), 0o600)
	r := NewResolver(File{})
	if v, _ := r.Get(context.Background(), ref); v != "value-one-0123456" {
		t.Fatal(v)
	}
	os.WriteFile(filepath.Join(dir, "t"), []byte("value-two-0123456"), 0o600)
	if v, _ := r.Get(context.Background(), ref); v != "value-one-0123456" {
		t.Fatalf("not cached: %s", v)
	}
	r.Forget(ref)
	if v, _ := r.Get(context.Background(), ref); v != "value-two-0123456" {
		t.Errorf("after Forget: %s", v)
	}
}

// A file's folder must exist and be writable by its owner alone (not a shared, world-writable
// one, where another user could swap it for a symlink): Writable says so before anything is
// written, and Write refuses it too.
func TestFileFolderChecks(t *testing.T) {
	dir := outsideGit(t)
	r := NewResolver(File{})
	if err := r.Writable("file://" + filepath.Join(dir, "missing", "t.json")); err == nil {
		t.Error("a missing folder is writable")
	}
	shared := filepath.Join(dir, "shared")
	os.Mkdir(shared, 0o777)
	os.Chmod(shared, 0o777)
	ref := "file://" + filepath.Join(shared, "t.json")
	if err := r.Writable(ref); err == nil || !strings.Contains(err.Error(), "others can write") {
		t.Errorf("a world-writable folder: %v", err)
	}
	if err := r.Write(context.Background(), ref, "value-shared-0123"); err == nil {
		t.Error("written into a world-writable folder")
	}
}

// scrub replaces the longest secret first, so a short secret inside a longer one leaves nothing
// of the longer behind; a JSON bundle's own token fields are secrets too, and so is anything
// shaped like a key.
func TestScrubCoversPartsAndOrder(t *testing.T) {
	if got := Scrub("long=abcprodxyz short=prod", []string{"prod", "abcprodxyz"}); strings.Contains(got, "abc") || strings.Contains(got, "xyz") {
		t.Errorf("longest first: %q", got)
	}
	bundle := `{"access_token":"at-0123456789abcdef","refresh_token":"rt-0123456789abcdef","expires_at":"2026-12-05T00:00:00Z"}`
	got := Scrub("rejected refresh token rt-0123456789abcdef and at-0123456789abcdef", []string{bundle})
	if strings.Contains(got, "rt-0123456789abcdef") || strings.Contains(got, "at-0123456789abcdef") {
		t.Errorf("a bundle's tokens: %q", got)
	}
	if got := Scrub("leaked sk-live0123456789abcdef here", nil); strings.Contains(got, "sk-live0123456789abcdef") {
		t.Errorf("key-shaped: %q", got)
	}
}

// A value ending in a newline reads back trimmed, as every source's value does (edge whitespace is
// never part of a key). An empty value written isn't cached as a value: the next read asks the file.
func TestFileRoundTripDetails(t *testing.T) {
	dir := outsideGit(t)
	r := NewResolver(File{})
	ref := "file://" + filepath.Join(dir, "t")
	ctx := context.Background()
	if err := r.Write(ctx, ref, "value-0123456\n"); err != nil {
		t.Fatal(err)
	}
	r.Forget(ref)
	if v, err := r.Get(ctx, ref); err != nil || v != "value-0123456" {
		t.Errorf("read back %q %v", v, err)
	}
	if err := r.Write(ctx, ref, ""); err != nil {
		t.Fatal(err)
	}
	m, err := r.Resolve(ctx, []string{ref})
	if _, ok := m[ref]; ok || err != nil {
		t.Errorf("an empty value written reads as present: %q %v", m, err)
	}
	if _, err := r.Resolve(ctx, []string{"file://" + filepath.Join(dir, "missing", "t")}); err == nil {
		t.Error("a missing folder reads as no value: it's an error (the folder must exist)")
	}
}

// A file's folder is refused when an ancestor of it can be changed by another user (written by
// others and not sticky, or owned by someone else but root): that user could swap the path
// between sax's checks and its open. A sticky shared ancestor (as /tmp) is fine.
func TestFileAncestorsOthersCanWrite(t *testing.T) {
	dir := outsideGit(t)
	r := NewResolver(File{})
	open := filepath.Join(dir, "open")
	os.Mkdir(open, 0o700)
	os.Chmod(open, 0o777)
	inner := filepath.Join(open, "mine")
	os.Mkdir(inner, 0o700)
	ref := "file://" + filepath.Join(inner, "t")
	if err := r.Writable(ref); err == nil || !strings.Contains(err.Error(), "others can write") {
		t.Errorf("a folder under a world-writable ancestor: %v", err)
	}
	if _, err := r.Resolve(context.Background(), []string{ref}); err == nil {
		t.Error("read under a world-writable ancestor")
	}
	os.Chmod(open, os.ModeSticky|0o777)
	if err := r.Writable(ref); err != nil {
		t.Errorf("a folder under a sticky ancestor: %v", err)
	}
}

// Preflight checks a write would be taken, without writing: a file's folder.
func TestPreflight(t *testing.T) {
	ctx := context.Background()
	fr := NewResolver(File{})
	if err := fr.Preflight(ctx, "file://"+filepath.Join(outsideGit(t), "missing", "t")); err == nil {
		t.Error("a missing folder passed")
	}
}
