package secrets

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A folder swapped for a symlink to another of the user's folders between the checks and the
// open is refused: the open must reach the folder that was checked.
func TestFileFolderSwappedBeforeOpen(t *testing.T) {
	dir := outsideGit(t)
	a, other := filepath.Join(dir, "a"), filepath.Join(dir, "other")
	os.Mkdir(a, 0o700)
	os.Mkdir(other, 0o700)
	beforeOpen = func(real string) {
		os.Rename(real, real+".moved")
		os.Symlink(other, real)
	}
	defer func() { beforeOpen = nil }()
	err := NewResolver(File{}).Write(context.Background(), "file://"+filepath.Join(a, "t"), "value-0123456789")
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Errorf("err %v", err)
	}
	if _, err := os.Stat(filepath.Join(other, "t")); err == nil {
		t.Error("written into the swapped-in folder")
	}
}

// An error that wraps nothing is quoted as itself, never "<nil>".
func TestFileErrorsNeverNil(t *testing.T) {
	dir := outsideGit(t)
	loop := filepath.Join(dir, "loop")
	os.Symlink(loop, loop)
	_, err := NewResolver(File{}).Resolve(context.Background(), []string{"file://" + filepath.Join(loop, "t")})
	if err == nil || strings.Contains(err.Error(), "<nil>") {
		t.Errorf("err %v", err)
	}
}

// File.Preflight refuses a folder its owner can't write, and passes an existing file over a
// read's 1 MiB, which a write would replace.
func TestFilePreflightLikeAWrite(t *testing.T) {
	dir := outsideGit(t)
	r := NewResolver(File{})
	ro := filepath.Join(dir, "ro")
	os.Mkdir(ro, 0o500)
	defer os.Chmod(ro, 0o700)
	if err := r.Preflight(context.Background(), "file://"+filepath.Join(ro, "t")); err == nil {
		t.Error("a folder its owner can't write passed")
	}
	big := filepath.Join(dir, "big")
	os.WriteFile(big, make([]byte, 2<<20), 0o600)
	if err := r.Preflight(context.Background(), "file://"+big); err != nil {
		t.Errorf("an existing file over 1 MiB: %v", err)
	}
}

// A token bundle's ordinary fields aren't scrubbed from an error as if they were secrets; its
// tokens and client secret are.
func TestScrubBundleSecretFieldsOnly(t *testing.T) {
	bundle := `{"kind":"oauth","scope":"read write","token_url":"https://auth.example/token","client_id":"my-client","client_secret":"cs-0123456789","refresh_token":"rt-0123456789"}`
	got := Scrub("scope read write for my-client rejected: rt-0123456789 cs-0123456789", []string{bundle})
	if !strings.Contains(got, "read write") || !strings.Contains(got, "my-client") {
		t.Errorf("ordinary fields scrubbed: %q", got)
	}
	if strings.Contains(got, "rt-0123456789") || strings.Contains(got, "cs-0123456789") {
		t.Errorf("secrets kept: %q", got)
	}
}

// The refusal of a bad variable name lists the schemes this build resolves.
func TestCheckEnvListsSupported(t *testing.T) {
	err := Check("not a name")
	if err == nil || !strings.Contains(err.Error(), strings.Join(withSuffix(supported(), "://"), ", ")) {
		t.Errorf("err %v", err)
	}
	for _, s := range []string{"awssm://x", "azkv://x", "vault://x"} {
		if !refusedURIs.MatchString(s) {
			t.Errorf("%s not refused", s)
		}
	}
}
