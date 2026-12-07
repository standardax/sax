package sandbox

import (
	"context"
	"os"
	"path/filepath"
)

// Copier copies an agent's path out of its sandbox (Instance.CopyOut).
type Copier func(ctx context.Context, path, host string) error

// ReadOut copies the agent's file p out into a new temporary folder, reads it there confined
// (ReadInRoot, at most max bytes), and removes the copy, so no copy of it outlives the call: for a
// harness's own files that may hold what the record redacts.
func ReadOut(ctx context.Context, copyOut Copier, p string, max int64) ([]byte, error) {
	tmp, err := os.MkdirTemp("", "sax-read-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := copyOut(ctx, p, filepath.Join(tmp, "f")); err != nil {
		return nil, err
	}
	return ReadInRoot(tmp, "f", max)
}

// ReadOutDir copies the agent's directory p out into a new temporary folder and calls read with
// it, then removes the copy: read must read through ReadInRoot.
func ReadOutDir(ctx context.Context, copyOut Copier, p string, read func(dir string) error) error {
	tmp, err := os.MkdirTemp("", "sax-read-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "d")
	if err := copyOut(ctx, p, dir); err != nil {
		return err
	}
	return read(dir)
}
