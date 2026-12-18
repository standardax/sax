//go:build unix

package configv2

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Before its version is known, a config file is read only if it's a regular file: a FIFO isn't
// waited on, by ReadFile or by Read.
func TestReadFileRefusesAFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "sax.yaml")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := ReadFile(fifo); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO was read")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO blocked")
	}
	if _, ds := Read(fifo); !strings.Contains(ds.Error(), "isn't a file") {
		t.Errorf("Read of a FIFO: %v", ds)
	}
}
