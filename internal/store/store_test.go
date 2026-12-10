package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		f := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunIDsAndOpen(t *testing.T) {
	for _, ok := range []string{"runs", "runs/use_quote/claude-code/0", "runs/"} {
		if err := CheckRunID(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/abs/run", "../up", "runs/../../x", "./runs", "a//b", ".", "-rf", "a\\b", "a\nb", "a\x00b"} {
		if err := CheckRunID(bad); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
	if s, err := Open(""); err != nil || s.Name() != "local" {
		t.Errorf("local: %v %v", s, err)
	}
	for _, bad := range []string{"s3://b/p", "azblob://c/p", "/tmp/x"} {
		if _, err := Open(bad); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
	if _, err := Open("https://acct.blob.core.windows.net/c"); err == nil || !strings.Contains(err.Error(), "Azure") {
		t.Errorf("an Azure Blob URL: %v", err)
	}
}

func TestLocalStore(t *testing.T) {
	t.Chdir(t.TempDir())
	writeTree(t, ".", map[string]string{"runs/a/record.json": "{}", "runs/a/verdict.json": "{}"})
	ctx := context.Background()
	files, err := Local{}.List(ctx, "runs")
	if err != nil || strings.Join(files, ",") != "runs/a/record.json,runs/a/verdict.json" {
		t.Fatalf("list %v %v", files, err)
	}
	if err := (Local{}).FetchRun(ctx, "runs/a", "runs/a"); err != nil {
		t.Fatal(err)
	}
	if err := (Local{}).PutFile(ctx, "runs/a", "verdict.json", []byte(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := (Local{}).ReadFile(ctx, "runs/a", "verdict.json"); string(b) != `{"x":1}` {
		t.Fatalf("read %q", b)
	}
}

func TestSafeRel(t *testing.T) {
	for _, ok := range []string{"record.json", "snap/work/a.txt"} {
		if !SafeRel(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"", "/etc/x", "../x", "a/../../x", "a//b", "./a", "a/."} {
		if SafeRel(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
}

// A file name or run ID that leaves the run is refused by every method.
func TestStoreRefusesPathsOutsideTheRun(t *testing.T) {
	ctx := context.Background()
	t.Chdir(t.TempDir())
	writeTree(t, ".", map[string]string{"runs/a/record.json": "{}", "secret.txt": "outside"})
	for _, name := range []string{"../../secret.txt", "/etc/passwd", "a//b", ""} {
		if _, err := (Local{}).ReadFile(ctx, "runs/a", name); err == nil {
			t.Errorf("Local.ReadFile(%q) read outside the run", name)
		}
		if err := (Local{}).PutFile(ctx, "runs/a", name, []byte("x")); err == nil {
			t.Errorf("Local.PutFile(%q) wrote outside the run", name)
		}
	}
	if b, _ := os.ReadFile("secret.txt"); string(b) != "outside" {
		t.Fatalf("a file outside the run was overwritten: %q", b)
	}
}

// Local.FetchRun refuses a folder that isn't a committed run (no record.json or classification.json
// at its root, as regular files, or an upload's claim), even into itself, and makes nothing; a
// memory pick run (classification.json alone) fetches.
func TestLocalFetchRunNeedsACommittedRun(t *testing.T) {
	t.Chdir(t.TempDir())
	writeTree(t, ".", map[string]string{
		"runs/crashed/proxy/out/ca.pem": "ca", "runs/crashed/work/record.json": "{}",
		"runs/claimed/record.json": "{}", "runs/claimed/.sax-upload": "",
		"runs/linked/target.json": "{}", "runs/memory/classification.json": "{}",
		"runs/ok/record.json": "{}",
	})
	if err := os.Symlink("target.json", filepath.Join("runs", "linked", "record.json")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, id := range []string{"runs/crashed", "runs/linked", "runs/absent", "runs"} {
		for _, dst := range []string{id, "copy-" + filepath.Base(id)} {
			err := (Local{}).FetchRun(ctx, id, dst)
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("FetchRun(%s, %s): %v, want a not-found", id, dst, err)
			}
		}
		if _, err := os.Stat("copy-" + filepath.Base(id)); err == nil {
			t.Errorf("FetchRun(%s) made its folder", id)
		}
	}
	if err := (Local{}).FetchRun(ctx, "runs/claimed", "copy-claimed"); err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "isn't wholly stored") {
		t.Errorf("a claimed run: %v", err)
	}
	for _, id := range []string{"runs/memory", "runs/ok"} {
		if err := (Local{}).FetchRun(ctx, id, id); err != nil {
			t.Errorf("FetchRun(%s) into itself: %v", id, err)
		}
		if err := (Local{}).FetchRun(ctx, id, "copy-"+filepath.Base(id)); err != nil {
			t.Errorf("FetchRun(%s): %v", id, err)
		}
	}
}

// Local.FetchRun copies a run to another folder, owner-only.
func TestLocalFetchRunCopies(t *testing.T) {
	t.Chdir(t.TempDir())
	writeTree(t, ".", map[string]string{"runs/a/record.json": "{}", "runs/a/snap/b.txt": "b"})
	if err := (Local{}).FetchRun(context.Background(), "runs/a", "copy"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join("copy", "snap", "b.txt"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("copied: %v %v", fi, err)
	}
}

// Local writes go through an os.Root: a symlink already in the destination can't send a fetched
// file or a PutFile outside it, and a destination inside the run (or the reverse) is refused.
func TestLocalWritesStayInside(t *testing.T) {
	t.Chdir(t.TempDir())
	writeTree(t, ".", map[string]string{"runs/a/record.json": "{}", "runs/a/snap/b.txt": "b"})
	os.MkdirAll("outside", 0o700)
	os.MkdirAll("copy", 0o700)
	if err := os.Symlink("../outside", filepath.Join("copy", "snap")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_ = (Local{}).FetchRun(ctx, "runs/a", "copy")
	if _, err := os.Stat(filepath.Join("outside", "b.txt")); err == nil {
		t.Error("FetchRun wrote through a symlink in the destination")
	}
	if err := os.Symlink("../../outside", filepath.Join("runs", "a", "link")); err != nil {
		t.Fatal(err)
	}
	if err := (Local{}).PutFile(ctx, "runs/a", "link/verdict.json", []byte("{}")); err == nil {
		t.Error("PutFile wrote through a symlink")
	}
	if _, err := os.Stat(filepath.Join("outside", "verdict.json")); err == nil {
		t.Error("PutFile's file landed outside the run")
	}
	for _, dst := range []string{"runs/a/inner", "runs"} {
		if err := (Local{}).FetchRun(ctx, "runs/a", dst); err == nil {
			t.Errorf("FetchRun into %s: no error", dst)
		}
	}
}
