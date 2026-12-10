package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReadOutLeavesNoCopy(t *testing.T) {
	var host string
	cp := func(_ context.Context, p, h string) error {
		host = h
		return os.WriteFile(h, []byte("from "+p), 0o600)
	}
	b, err := ReadOut(context.Background(), cp, "/home/agent/x", 100)
	if err != nil || string(b) != "from /home/agent/x" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := os.Stat(filepath.Dir(host)); !os.IsNotExist(err) {
		t.Errorf("the copy's folder is still there: %v", err)
	}
}
