//go:build unix

package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Local reads never follow a symlink at a run file's name, nor block on a FIFO, and List and
// RunFiles skip both.
func TestLocalReadsDoNotFollowSymlinks(t *testing.T) {
	ctx := context.Background()
	t.Chdir(t.TempDir())
	writeTree(t, ".", map[string]string{"outside.txt": "host secret", "runs/a/snap/work/x": "x"})
	if err := os.Symlink("../../../../outside.txt", "runs/a/snap/work/record.json"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo("runs/a/snap/work/verdict.json", 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := (Local{}).ReadFile(ctx, "runs/a/snap/work", "record.json"); err == nil || strings.Contains(string(b), "secret") {
		t.Fatalf("read through a symlink: %q %v", b, err)
	}
	done := make(chan error, 1)
	go func() { _, err := (Local{}).ReadFile(ctx, "runs/a/snap/work", "verdict.json"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("read a FIFO")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
	if files, _ := (Local{}).RunFiles(ctx, "runs"); len(files) != 0 {
		t.Fatalf("a symlinked record.json is a run: %v", files)
	}
	if files, _ := (Local{}).List(ctx, "runs"); strings.Join(files, ",") != "runs/a/snap/work/x" {
		t.Fatalf("list %v", files)
	}
	if _, err := (Local{}).ReadFile(ctx, "runs/none", "record.json"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing run: %v", err)
	}
}
