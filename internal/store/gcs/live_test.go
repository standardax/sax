package gcs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/gcp"
	"github.com/standardax/sax/internal/store"
)

// TestLiveGCS uploads, lists, reads and fetches a saved, redacted run folder in a real bucket,
// then deletes every object it wrote by its exact name. It runs only when SAX_LIVE_GCS names a
// gs://bucket/prefix and SAX_LIVE_RUN a run folder; Application Default Credentials must work.
// SAX_LIVE_KEEP=<run ID> uploads under that ID and leaves the objects, for a check through the
// CLI (report -store, judge -store); delete them by name afterwards.
func TestLiveGCS(t *testing.T) {
	spec, run := os.Getenv("SAX_LIVE_GCS"), os.Getenv("SAX_LIVE_RUN")
	if spec == "" || run == "" {
		t.Skip("set SAX_LIVE_GCS=gs://bucket/prefix and SAX_LIVE_RUN=<a run folder> to run against a real bucket")
	}
	s, err := store.Open(spec)
	if err != nil {
		t.Fatal(err)
	}
	st := s.(*GCS)
	ctx := context.Background()
	var b [4]byte
	_, _ = rand.Read(b[:])
	id := "live-" + hex.EncodeToString(b[:]) + "/use_quote"
	if keep := os.Getenv("SAX_LIVE_KEEP"); keep != "" {
		id = keep // a fixed name, left in place for a check through the CLI; delete it after
	}
	t.Cleanup(func() {
		if os.Getenv("SAX_LIVE_KEEP") != "" {
			return
		}
		objs, err := st.Bucket.List(ctx, st.object(id, "")+"/")
		if err != nil {
			t.Errorf("listing for cleanup: %v", err)
			return
		}
		for _, o := range objs {
			if err := st.Bucket.Delete(ctx, o.Name, nil); err != nil {
				t.Errorf("cleanup %s: %v", o.Name, err)
			}
		}
		t.Logf("deleted %d objects under %s/%s", len(objs), st.Name(), id)
	})
	if err := st.PutRun(ctx, id, run, nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("uploaded as %s/%s (credentials via %s)", st.Name(), id, gcp.DefaultTokens().Via())
	files, err := st.List(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var want int
	_ = filepath.WalkDir(run, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(run, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && store.Skipped(rel+"/") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && !store.Skipped(rel) {
			want++
		}
		return nil
	})
	if len(files) != want || want == 0 {
		t.Fatalf("listed %d files, want %d", len(files), want)
	}
	for _, f := range files {
		if strings.Contains(f, "/work/") && !strings.Contains(f, "/snap/") && !strings.Contains(f, "/start/") {
			t.Errorf("uploaded a live workspace file: %s", f)
		}
	}
	rec, err := st.ReadFile(ctx, id, "record.json")
	local, _ := os.ReadFile(filepath.Join(run, "record.json"))
	if err != nil || string(rec) != string(local) {
		t.Fatalf("record.json read back differs: %v", err)
	}
	dst := t.TempDir()
	if err := st.FetchRun(ctx, id, dst); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"record.json", "verdict.json", "judgments.json"} {
		a, _ := os.ReadFile(filepath.Join(run, f))
		b, err := os.ReadFile(filepath.Join(dst, f))
		if err != nil || string(a) != string(b) {
			t.Errorf("fetched %s differs: %v", f, err)
		}
	}
	if err := st.PutFile(ctx, id, "verdict.json", local); err != nil {
		t.Fatal(err)
	}
	t.Logf("listed, read, fetched and wrote back %d files", len(files))
}
