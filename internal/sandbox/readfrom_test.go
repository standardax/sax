package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A saved proxy file now shorter than what was read of it is an error, never an empty read: the
// runner reads it whole again, and its own check says the record is damaged.
func TestReadFileFromShorterThanRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "requests.jsonl")
	if err := os.WriteFile(path, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := readFileFrom(path, 4, nil); err != nil || len(b) != 0 {
		t.Errorf("at its end: %q, %v", b, err)
	}
	if b, err := readFileFrom(path, 2, nil); err != nil || string(b) != "e\n" {
		t.Errorf("within it: %q, %v", b, err)
	}
	b, err := readFileFrom(path, 9, nil)
	if err == nil || !strings.Contains(err.Error(), "fewer than the 9 already read") || errors.Is(err, fs.ErrNotExist) || !errors.Is(err, errShorterThanRead) {
		t.Errorf("past its end: %q, %v", b, err)
	}
}

// A started proxy's container gone at Stop is its files lost: a missing file then reads as that
// failure, never as fs.ErrNotExist (a file the proxy never wrote).
func TestProxyOutGoneIsNotNotExist(t *testing.T) {
	if errors.Is(errProxyOutGone, fs.ErrNotExist) {
		t.Fatal("errProxyOutGone wraps fs.ErrNotExist")
	}
	s := &Sandbox{runDir: t.TempDir(), saveErr: errProxyOutGone}
	s.saved.Store(true)
	_, err := s.ReadProxyFile(t.Context(), "requests.jsonl")
	if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "may not have been saved") {
		t.Errorf("read: %v", err)
	}
}
