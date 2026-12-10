package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/store"
)

// putStore counts what PutRun uploaded, under the test scheme sxwh://.
type putStore struct {
	store.Local
	puts int
}

func (p *putStore) Name() string { return "sxwh://x" }

func (p *putStore) PutRun(context.Context, string, string, []string) error { p.puts++; return nil }

// A run whose vendor API sent a secret of an unknown format is never uploaded; another is.
func TestPutRunWithheld(t *testing.T) {
	ps := &putStore{}
	store.Register(store.Def{Scheme: "sxwh", Usage: "sxwh://x (a test's)", Open: func(string) (store.Store, error) { return ps, nil }})
	t.Cleanup(func() { store.Unregister("sxwh") })
	t.Chdir(t.TempDir())
	os.MkdirAll(filepath.Join("runs", "r1"), 0o755)
	if err := putRun(context.Background(), "sxwh://x", "runs/r1", "runs/r1", nil, "unrecognized secret format in …"); err != nil || ps.puts != 0 {
		t.Errorf("withheld: %v, %d uploads", err, ps.puts)
	}
	if err := putRun(context.Background(), "sxwh://x", "runs/r1", "runs/r1", nil, ""); err != nil || ps.puts != 1 {
		t.Errorf("not withheld: %v, %d uploads", err, ps.puts)
	}
}
