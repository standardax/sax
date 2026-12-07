package sandbox

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A command that reads a line of its streamed stdin and exits returns at once, though the
// stream's writer is still open: Exec doesn't wait for the stream to end (a chat session's MCP
// server that exited would otherwise hold its call until the call's timeout).
func TestExecReturnsWhenTheCommandEndsWithTheStreamOpen(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nread line\necho \"got $line\"\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeDockerPath(t, bin)
	pr, pw := io.Pipe()
	defer pw.Close()
	go pw.Write([]byte("initialize\n"))
	done := make(chan struct{})
	var res ExecResult
	var err error
	go func() {
		res, err = runExec(context.Background(), []string{"exec", "-i", "c", "server"}, ExecOptions{StdinStream: pr})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Exec waited for the stream to end after the command exited")
	}
	if err != nil || res.ExitCode != 3 || string(res.Stdout) != "got initialize\n" {
		t.Fatalf("%q %d %v", res.Stdout, res.ExitCode, err)
	}
	// The caller closes the stream; a later write learns the command is gone.
	pr.CloseWithError(io.ErrClosedPipe)
	if _, werr := pw.Write([]byte("more\n")); werr == nil {
		t.Error("a write after the close succeeded")
	}
	// A whole stream that ends is the command's whole stdin.
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexec cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pr2, pw2 := io.Pipe()
	go func() { pw2.Write([]byte("a\nb\n")); pw2.Close() }()
	res, err = runExec(context.Background(), []string{"exec", "-i", "c", "cat"}, ExecOptions{StdinStream: pr2})
	if err != nil || string(res.Stdout) != "a\nb\n" {
		t.Fatalf("%q %v", res.Stdout, err)
	}
}
