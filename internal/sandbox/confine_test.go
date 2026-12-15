package sandbox

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What the agent can plant in a folder the host reads (a snapshot, a mounted out folder): a
// symlink to a host file, a symlinked directory on the way, a FIFO, a huge file, a link to either.
// None of them is read as anything but a refusal, and none blocks. A symlink that stays inside the
// folder (a repository's own link, to a file or a directory) is read as its target.
func TestReadInRootRefusesWhatTheAgentPlants(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "credentials")
	if err := os.WriteFile(secret, []byte("aws_secret_access_key=REAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("fine"), 0o644))
	must(os.Symlink(secret, filepath.Join(dir, "abs-link")))
	must(os.Symlink("../"+filepath.Base(outside)+"/credentials", filepath.Join(dir, "rel-link")))
	must(os.Symlink("ok.txt", filepath.Join(dir, "inner-link")))
	must(os.Symlink(outside, filepath.Join(dir, "linked-dir")))
	must(syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o666))
	must(os.WriteFile(filepath.Join(dir, "big"), bytes.Repeat([]byte("x"), 2048), 0o644))
	must(os.Mkdir(filepath.Join(dir, "sub"), 0o755))
	must(os.Symlink("../ok.txt", filepath.Join(dir, "sub", "up-link")))
	must(os.Symlink("sub", filepath.Join(dir, "sub-link")))
	must(os.Symlink("inner-link", filepath.Join(dir, "chain-link")))
	must(os.Symlink("fifo", filepath.Join(dir, "fifo-link")))
	must(os.Symlink("big", filepath.Join(dir, "big-link")))
	must(os.Symlink("sub/../../"+filepath.Base(outside)+"/credentials", filepath.Join(dir, "climb-link")))
	must(os.Symlink(filepath.Join(dir, "ok.txt"), filepath.Join(dir, "abs-inner-link")))

	for _, rel := range []string{"ok.txt", "inner-link", "sub/up-link", "sub-link/up-link", "chain-link"} {
		if b, err := ReadInRoot(dir, rel, 1024); err != nil || string(b) != "fine" {
			t.Errorf("%s: %q %v", rel, b, err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, rel := range []string{"abs-link", "rel-link", "linked-dir/credentials", "fifo", "fifo-link", "big", "big-link", "sub", "sub-link",
			"climb-link", "abs-inner-link", "../" + filepath.Base(outside) + "/credentials", "missing"} {
			b, err := ReadInRoot(dir, rel, 1024)
			if err == nil {
				t.Errorf("%s was read: %q", rel, b)
			}
			if bytes.Contains(b, []byte("REAL")) {
				t.Errorf("%s read the host file", rel)
			}
		}
		for _, rel := range []string{"fifo", "fifo-link"} {
			if _, err := ReadInRoot(dir, rel, 1024); !errors.Is(err, ErrNotRegular) {
				t.Errorf("%s: %v", rel, err)
			}
		}
		for _, rel := range []string{"big", "big-link"} {
			if _, err := ReadInRoot(dir, rel, 1024); !errors.Is(err, ErrTooLarge) {
				t.Errorf("%s: %v", rel, err)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a read blocked")
	}
}

// OpenInRoot, for a reader that streams, is confined as ReadInRoot is, with no size limit: a file
// over any limit opens, a link out of the folder, a FIFO or a directory never does, and none blocks.
func TestOpenInRootRefusesWhatTheAgentPlants(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "credentials"), []byte("REAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "big"), bytes.Repeat([]byte("x"), 2048), 0o644))
	must(os.Symlink("big", filepath.Join(dir, "big-link")))
	must(os.Symlink(filepath.Join(outside, "credentials"), filepath.Join(dir, "abs-link")))
	must(os.Symlink(outside, filepath.Join(dir, "linked-dir")))
	must(syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o666))
	must(os.Symlink("fifo", filepath.Join(dir, "fifo-link")))
	must(os.Mkdir(filepath.Join(dir, "sub"), 0o755))
	for _, rel := range []string{"big", "big-link"} {
		f, err := OpenInRoot(dir, rel)
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		st, err := f.Stat()
		f.Close()
		if err != nil || st.Size() != 2048 {
			t.Errorf("%s: %v %v", rel, st, err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, rel := range []string{"abs-link", "linked-dir/credentials", "fifo", "fifo-link", "sub", "../" + filepath.Base(outside) + "/credentials", "missing"} {
			if f, err := OpenInRoot(dir, rel); err == nil {
				f.Close()
				t.Errorf("%s was opened", rel)
			}
		}
		for _, rel := range []string{"fifo", "fifo-link"} {
			if _, err := OpenInRoot(dir, rel); !errors.Is(err, ErrNotRegular) {
				t.Errorf("%s: %v", rel, err)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("an open blocked")
	}
}

// RemoveInRoot never passes through a symlink: a directory on the way that the agent replaced with
// a link to a host folder leaves that folder alone.
func TestRemoveInRootDoesntFollowSymlinks(t *testing.T) {
	outside := t.TempDir()
	victim := filepath.Join(outside, "antigravity", "conversations")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".gemini")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveInRoot(home, ".gemini/antigravity"); err == nil {
		t.Error("removed through a symlinked directory")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("the host folder was removed: %v", err)
	}
	// A symlink at the path itself is removed, not followed.
	if err := os.Symlink(outside, filepath.Join(home, "state")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveInRoot(home, "state"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, "state")); !os.IsNotExist(err) || func() bool { _, err := os.Stat(victim); return err != nil }() {
		t.Error("the link wasn't removed, or its target was")
	}
	// A real directory goes, whole; a missing one is no error.
	if err := os.MkdirAll(filepath.Join(home, ".real", "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RemoveInRoot(home, ".real/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".real", "a")); !os.IsNotExist(err) {
		t.Error("not removed")
	}
	if err := RemoveInRoot(home, ".none/x"); err != nil {
		t.Errorf("missing: %v", err)
	}
}

// The proxy's config holds real values: Start never writes it to the host. A fake docker on PATH
// looks at the run folder and its own command line when the proxy's container is created, and
// takes the config from its environment, as the real CLI hands it to the container.
func TestStartWritesNoRealValue(t *testing.T) {
	const secret = "REAL-made-up-sandbox-0123456789"
	run, seen := t.TempDir(), t.TempDir()
	bin := filepath.Join(t.TempDir(), "sax-proxy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := t.TempDir()
	script := `#!/bin/sh
if [ "$1 $2" = "network inspect" ]; then echo '{"internal":true,"ipam":[{"Subnet":"172.20.0.0/16"}]}'; exit 0; fi
if [ "$1" = create ]; then
  if grep -rqF "$FAKE_SECRET" "$FAKE_RUNDIR"; then echo leak > "$FAKE_SEEN/disk"; fi
  case "$*" in *"$FAKE_SECRET"*) echo leak > "$FAKE_SEEN/args";; esac
  for v in $(env | sed -n 's/^\(SAX_PROXY_CONFIG_[0-9N]*\)=.*/\1/p'); do echo "$v" >> "$FAKE_SEEN/names"; done
  printf '%s' "$SAX_PROXY_CONFIG_0" > "$FAKE_SEEN/env"
  echo "fake docker: no create" >&2
  exit 1
fi
exit 0
`
	if err := os.WriteFile(filepath.Join(fake, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeDockerPath(t, fake)
	t.Setenv("FAKE_SECRET", secret)
	t.Setenv("FAKE_RUNDIR", run)
	t.Setenv("FAKE_SEEN", seen)
	_, err := Start(context.Background(), Spec{RunDir: run, Image: "x", Workspace: t.TempDir(), Home: t.TempDir(), ProxyBinary: bin,
		ProxyConfig: []byte(`{"out_dir":"/sax/out","credentials":[{"parts":{"k":{"real":"` + secret + `"}}}]}`)})
	if err == nil || !strings.Contains(err.Error(), "fake docker: no create") {
		t.Fatalf("Start: %v", err)
	}
	for _, f := range []string{"disk", "args"} {
		if _, err := os.Stat(filepath.Join(seen, f)); err == nil {
			t.Errorf("the real value was in the %s when the proxy was created", map[string]string{"disk": "run folder", "args": "docker command line"}[f])
		}
	}
	// The other direction: the proxy's container did get the config, by its variables' names.
	if b, _ := os.ReadFile(filepath.Join(seen, "env")); !bytes.Contains(b, []byte(secret)) {
		t.Error("the proxy's container wasn't given the config")
	}
	if b, _ := os.ReadFile(filepath.Join(seen, "names")); !bytes.Contains(b, []byte("SAX_PROXY_CONFIG_N")) {
		t.Errorf("variables: %q", b)
	}
	scanForValue(t, run, secret)
}

// scanForValue fails if any file under dir holds value.
func scanForValue(t *testing.T, dir, value string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(value)) {
			t.Errorf("%s holds the real value", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// specialTree is a folder holding a file, a symlink, a subfolder, a FIFO and a listening Unix
// socket (in a short path: a socket's path is limited to about 100 bytes).
func specialTree(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "sub", "a.txt"), []byte("a"), 0o644))
	must(os.Symlink("sub/a.txt", filepath.Join(dir, "link")))
	must(syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o666))
	ln, err := net.Listen("unix", filepath.Join(dir, "sock"))
	must(err)
	t.Cleanup(func() { ln.Close() })
	return dir
}

// Copying a folder in leaves out a FIFO, which would block the copy, and a Unix socket, which
// would abort it; what's copied back out keeps the files, folders and symlinks.
func TestCopySkipsSpecialFiles(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	done := make(chan struct{})
	go func() {
		defer close(done)
		var buf bytes.Buffer
		if err := WriteTree(&buf, specialTree(t), "work", OwnedByAgent, 1000, 1000); err != nil {
			t.Error(err)
			return
		}
		if n, err := ExtractTree(&buf, out, "work"); err != nil || n != 0 {
			t.Errorf("extract: skipped %d, %v", n, err)
			return
		}
		if b, err := os.ReadFile(filepath.Join(out, "link")); err != nil || string(b) != "a" {
			t.Errorf("the link %q %v", b, err)
		}
		for _, name := range []string{"fifo", "sock"} {
			if _, err := os.Lstat(filepath.Join(out, name)); err == nil {
				t.Errorf("%s was copied", name)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the copy blocked")
	}
}
