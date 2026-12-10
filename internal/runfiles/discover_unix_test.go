//go:build unix

package runfiles

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A folder discovery can't look into is an error, not a run skipped silently.
func TestLocalRunFilesUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permissions")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "a")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "record.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o755)
	if _, err := LocalRunFiles(root); !errors.Is(err, syscall.EACCES) {
		t.Errorf("err %v, want a permission error", err)
	}
}

// A FIFO is refused, never waited on.
func TestReadRegularFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegular(dir, "fifo.json"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("a FIFO: %v", err)
	}
}
