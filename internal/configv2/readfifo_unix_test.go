//go:build unix

package configv2

import (
	"os"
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

// A FIFO named as setup_files is refused without waiting for a writer.
func TestSetupFilesFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(setupCase("seed")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan Diagnostics, 1)
	go func() { _, ds := Load(filepath.Join(dir, "sax.yaml")); done <- ds }()
	select {
	case ds := <-done:
		if !hasCode(ds, "V-PATH") {
			t.Errorf("a FIFO as setup files: %v", ds)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loading a config whose setup files are a FIFO blocked")
	}
}
