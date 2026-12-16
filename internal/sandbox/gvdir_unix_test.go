//go:build unix

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The trace's socket directory must be a real directory, sax's user's, mode 0700 exactly.
func TestGVisorSocketDir(t *testing.T) {
	d := t.TempDir()
	good := filepath.Join(d, "good")
	open := filepath.Join(d, "open")
	link := filepath.Join(d, "link")
	for _, p := range []string{good, open} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(open, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if err := gvCheckDir(good); err != nil {
		t.Errorf("a 0700 directory of sax's user: %v", err)
	}
	for p, want := range map[string]string{open: "not 0700", link: "isn't a directory", filepath.Join(d, "none"): "create it"} {
		if err := gvCheckDir(p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", p, err, want)
		}
	}
}

// Docker claims the process trace only under gVisor, with a note saying why not there; under
// runc it makes no claim and gives no note.
func TestDockerHostCapabilities(t *testing.T) {
	ctx := context.Background()
	fakeDocker(t)
	c, notes, err := Docker{}.HostCapabilities(ctx)
	if err != nil || c.ProcessTrace || len(notes) != 0 || c != (Docker{}).Capabilities() {
		t.Errorf("runc: %+v %v %v", c, notes, err)
	}
	t.Setenv(RuntimeEnv, "runsc")
	t.Setenv(DNSEnv, "1.1.1.1")
	c, notes, err = Docker{}.HostCapabilities(ctx)
	if err != nil || c.ProcessTrace || len(notes) != 1 || !strings.HasPrefix(notes[0], "process trace off: ") {
		t.Errorf("runsc without a pod-init config: %+v %v %v", c, notes, err)
	}
}
