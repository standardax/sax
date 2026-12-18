//go:build unix

package saxcmd

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// picksOfFile on a FIFO answers at once (no pick study), never waiting for a writer.
func TestPicksOfFileFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "vendor.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan bool, 1)
	go func() { done <- picksOfFile(fifo) }()
	select {
	case got := <-done:
		if got {
			t.Error("a FIFO has pick studies")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("picksOfFile waited on a FIFO")
	}
}
