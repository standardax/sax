package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
)

// putStore counts what PutRun uploaded, under the test scheme sxwh://.
type putStore struct {
	store.Local
	puts int
}

func (p *putStore) Name() string { return "sxwh://x" }

func (p *putStore) PutRun(context.Context, string, string, []string) error { p.puts++; return nil }

// Every saved run is uploaded to -store, one whose vendor API sent an unregistered secret-looking value too.
func TestPutRunUploads(t *testing.T) {
	ps := &putStore{}
	store.Register(store.Def{Scheme: "sxwh", Usage: "sxwh://x (a test's)", Open: func(string) (store.Store, error) { return ps, nil }})
	t.Cleanup(func() { store.Unregister("sxwh") })
	t.Chdir(t.TempDir())
	os.MkdirAll(filepath.Join("runs", "r1"), 0o755)
	if err := putRun(context.Background(), "sxwh://x", "runs/r1", "runs/r1", nil); err != nil || ps.puts != 1 {
		t.Errorf("%v, %d uploads", err, ps.puts)
	}
}

// A run's unregistered secret-looking values are one warning line each, naming the run folder the person gave.
func TestWarnUnregistered(t *testing.T) {
	var b bytes.Buffer
	warnUnregistered(&b, "runs/r1", []rec.UnrecognizedSecret{
		{Where: "field", Name: "token", Host: "api.example.test", Length: 32, Classes: "letters, digits"},
		{Where: "header", Name: "x-session", Host: "api.example.test", Length: 40, Classes: "letters"},
	})
	want := "sax: runs/r1: warning: field `token` on api.example.test held an unregistered secret-looking value (32 characters: letters, digits): register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret\n" +
		"sax: runs/r1: warning: header `x-session` on api.example.test held an unregistered secret-looking value (40 characters: letters): register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret\n"
	if b.String() != want {
		t.Errorf("got\n%s", b.String())
	}
}
