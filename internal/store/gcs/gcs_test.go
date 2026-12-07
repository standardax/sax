package gcs

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/gcp"
	"github.com/standardax/sax/internal/gcp/gcptest"
	"github.com/standardax/sax/internal/store"
)

func TestMain(m *testing.M) {
	Register()
	os.Exit(m.Run())
}

// gs://bucket/prefix opens a bucket's store under the prefix.
func TestOpen(t *testing.T) {
	if s, err := store.Open("gs://example-bucket/sax-dev-tests"); err != nil || s.Name() != "gs://example-bucket/sax-dev-tests" {
		t.Errorf("gs: %v %v", s, err)
	}
}

// A file name or run ID that leaves the run is refused by every method.
func TestRefusesPathsOutsideTheRun(t *testing.T) {
	ctx := context.Background()
	st, _ := standIn(t)
	for _, c := range [][2]string{{"runs/a", "../b/x"}, {"../up", "x"}, {"runs/a", ""}, {"/abs", "x"}} {
		if _, err := st.ReadFile(ctx, c[0], c[1]); err == nil || errors.Is(err, store.ErrNotFound) {
			t.Errorf("GCS.ReadFile(%q, %q): %v, want a refusal", c[0], c[1], err)
		}
		if err := st.PutFile(ctx, c[0], c[1], []byte("x")); err == nil {
			t.Errorf("GCS.PutFile(%q, %q) wrote", c[0], c[1])
		}
	}
}

// standIn is a GCS store over the stand-in, with a token from a fake gcloud.
func standIn(t *testing.T) (*GCS, *gcptest.GCS) {
	t.Helper()
	g := gcptest.NewGCS("ya29.store-test")
	t.Cleanup(g.Close)
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.store-test\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ts := &gcp.Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}
	return &GCS{Bucket: &gcp.Bucket{Name: "bkt", Endpoint: g.URL, Tokens: ts}, Prefix: "sax-dev-tests"}, g
}

func TestGCSRoundTrip(t *testing.T) {
	st, g := standIn(t)
	ctx := context.Background()
	local := t.TempDir()
	writeTree(t, local, map[string]string{
		"record.json": `{"case":"use/quote"}`, "verdict.json": `{}`, "judgments.json": `{"usage":{}}`,
		"snap/work/a.txt": "a", "snap/work/.git/objects/x": "binary-with-secret", "start/a.txt": "a",
		"turns/1-start.jsonl": "{}", "proxy/out/requests.jsonl": "{}",
		"bin/sax-proxy": "ELF", "work/a.txt": "live", "home/.profile": "live",
		"proxy/proxy.json": "real values", "proxy/out/passed-tokens.json": "real tokens", ".exec-123/work/a": "scratch",
	})
	if err := st.PutRun(ctx, "runs/use_quote", local, []string{"snap/work/.git/objects/x"}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(g.Names("bkt"), "\n")
	want := strings.Join([]string{
		"sax-dev-tests/runs/use_quote/judgments.json", "sax-dev-tests/runs/use_quote/proxy/out/requests.jsonl",
		"sax-dev-tests/runs/use_quote/record.json", "sax-dev-tests/runs/use_quote/snap/work/a.txt",
		"sax-dev-tests/runs/use_quote/start/a.txt", "sax-dev-tests/runs/use_quote/turns/1-start.jsonl",
		"sax-dev-tests/runs/use_quote/verdict.json"}, "\n")
	if got != want {
		t.Fatalf("uploaded:\n%s\nwant:\n%s", got, want)
	}
	files, err := st.List(ctx, "runs")
	if err != nil || len(files) != 7 || files[0] != "runs/use_quote/judgments.json" {
		t.Fatalf("list %v %v", files, err)
	}
	if b, err := st.ReadFile(ctx, "runs/use_quote", "record.json"); err != nil || string(b) != `{"case":"use/quote"}` {
		t.Fatalf("read %q %v", b, err)
	}
	if _, err := st.ReadFile(ctx, "runs/use_quote", "absent.json"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("absent: %v", err)
	}
	fetched := filepath.Join(t.TempDir(), "f")
	if err := st.FetchRun(ctx, "runs/use_quote", fetched); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(fetched, "snap", "work", "a.txt")); err != nil || string(b) != "a" {
		t.Fatalf("fetched %q %v", b, err)
	}
	if fi, _ := os.Stat(filepath.Join(fetched, "record.json")); fi.Mode().Perm() != 0o600 {
		t.Errorf("fetched files are the owner's: %v", fi.Mode())
	}
	if err := st.PutFile(ctx, "runs/use_quote", "verdict.json", []byte(`{"rejudged":true}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := g.Object("bkt", "sax-dev-tests/runs/use_quote/verdict.json"); string(b) != `{"rejudged":true}` {
		t.Fatalf("put back %q", b)
	}
	if err := st.FetchRun(ctx, "runs/none", t.TempDir()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a missing run: %v", err)
	}
}

// A report's listing asks the bucket for run markers only, and, as store.Local does, never one inside a
// run (a snapshot's record.json), however the folders sort.
func TestGCSRunFiles(t *testing.T) {
	st, _ := standIn(t)
	ctx := context.Background()
	t.Chdir(t.TempDir())
	trees := map[string]map[string]string{
		"runs/r1":    {"record.json": "{}", "verdict.json": "{}", "snap/work/record.json": "{}", "snap/work/a": "a", "baseline/0/record.json": "{}"},
		"runs/r2/0":  {"record.json": "{}"},
		"runs/pick1": {"classification.json": "{}", "snap/work/classification.json": "{}"},
	}
	for id, tree := range trees {
		writeTree(t, id, tree)
		if err := st.PutRun(ctx, id, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.RunFiles(ctx, "runs")
	if err != nil {
		t.Fatal(err)
	}
	local, err := store.Local{}.RunFiles(ctx, "runs")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(local)
	want := "runs/pick1/classification.json,runs/r1/record.json,runs/r2/0/record.json"
	if strings.Join(got, ",") != want || strings.Join(local, ",") != want {
		t.Fatalf("GCS %v, Local %v, want %s", got, local, want)
	}
}

// PutRun stores the markers last, once everything else is stored: an upload that died leaves no
// run to be counted. A run already stored (a case's or a pick's) is never added to.
func TestGCSPutRunMarkersLast(t *testing.T) {
	st, g := standIn(t)
	ctx := context.Background()
	local := t.TempDir()
	writeTree(t, local, map[string]string{"record.json": "{}", "verdict.json": "{}", "snap/work/a": "a", "snap/work/b": "b", "turns/1.json": "{}"})
	var mu sync.Mutex
	var order []string
	g.SetFault(func(r *http.Request) gcptest.Fault {
		if r.Method == "POST" {
			mu.Lock()
			order = append(order, r.URL.Query().Get("name"))
			mu.Unlock()
		}
		return gcptest.Fault{}
	})
	if err := st.PutRun(ctx, "runs/r1", local, nil); err != nil {
		t.Fatal(err)
	}
	if len(order) != 6 || !strings.HasSuffix(order[0], "/"+store.ClaimFile) || !strings.HasSuffix(order[5], "/record.json") {
		t.Fatalf("upload order %v: the claim first, record.json last", order)
	}
	if _, ok := g.Object("bkt", "sax-dev-tests/runs/r1/"+store.ClaimFile); ok {
		t.Fatal("the claim stayed after a finished upload")
	}
	if err := st.PutRun(ctx, "runs/r1", local, nil); err == nil || !strings.Contains(err.Error(), "already holds a run") {
		t.Fatalf("a second upload into a stored run: %v", err)
	}

	// A file that fails leaves no marker.
	g.SetFault(func(r *http.Request) gcptest.Fault {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Query().Get("name"), "/verdict.json") {
			return gcptest.Fault{Status: 400}
		}
		return gcptest.Fault{}
	})
	if err := st.PutRun(ctx, "runs/r2", local, nil); err == nil {
		t.Fatal("a failed upload succeeded")
	}
	if _, ok := g.Object("bkt", "sax-dev-tests/runs/r2/record.json"); ok {
		t.Fatal("a failed upload stored its record.json")
	}
	// And what it left refuses another upload into that folder: two uploads never merge.
	g.SetFault(nil)
	if err := st.PutRun(ctx, "runs/r2", local, nil); err == nil || !strings.Contains(err.Error(), "part of one") {
		t.Fatalf("over a partial upload: %v", err)
	}

	// A stored pick run (classification.json, no record.json) refuses too, before anything's written.
	g.SetFault(nil)
	g.SetObject("bkt", "sax-dev-tests/runs/p1/classification.json", []byte("{}"))
	if err := st.PutRun(ctx, "runs/p1", local, nil); err == nil || !strings.Contains(err.Error(), "already holds a run") {
		t.Fatalf("over a stored pick run: %v", err)
	}
	if _, ok := g.Object("bkt", "sax-dev-tests/runs/p1/verdict.json"); ok {
		t.Fatal("wrote into a stored pick run")
	}

	// A marker whose first try landed with its answer lost is read back: the same bytes pass.
	var n atomic.Int32
	g.SetFault(func(r *http.Request) gcptest.Fault {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Query().Get("name"), "/record.json") && n.Add(1) == 1 {
			return gcptest.Fault{Status: 503, Landed: true}
		}
		return gcptest.Fault{}
	})
	if err := st.PutRun(ctx, "runs/r3", local, nil); err != nil {
		t.Fatalf("a retried marker: %v", err)
	}
}

// A Cloud Console folder placeholder in a stored run is skipped, not refused as outside the run.
func TestGCSFetchRunSkipsFolderPlaceholders(t *testing.T) {
	st, g := standIn(t)
	ctx := context.Background()
	g.SetObject("bkt", "sax-dev-tests/runs/r1/record.json", []byte("{}"))
	g.SetObject("bkt", "sax-dev-tests/runs/r1/snap/", nil)
	dir := t.TempDir()
	if err := st.FetchRun(ctx, "runs/r1", dir); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "record.json")); err != nil || string(b) != "{}" {
		t.Fatalf("%q %v", b, err)
	}
}

// FetchRun writes inside localDir only, even through a symlink planted there, and refuses an
// object whose name leaves the run.
func TestGCSFetchRunStaysInside(t *testing.T) {
	ctx := context.Background()
	st, _ := standIn(t)
	local := t.TempDir()
	writeTree(t, local, map[string]string{"record.json": "{}", "snap/a.txt": "a"})
	if err := st.PutRun(ctx, "runs/r", local, nil); err != nil {
		t.Fatal(err)
	}
	dst, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dst, "snap")); err != nil {
		t.Fatal(err)
	}
	if err := st.FetchRun(ctx, "runs/r", dst); err == nil {
		t.Error("FetchRun wrote through a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "a.txt")); err == nil {
		t.Fatal("FetchRun wrote outside localDir through a symlink")
	}
	if _, err := st.Bucket.Put(ctx, "sax-dev-tests/runs/r/x//y", []byte("z"), nil); err != nil {
		t.Fatal(err)
	}
	if err := st.FetchRun(ctx, "runs/r", t.TempDir()); err == nil || !strings.Contains(err.Error(), "outside the run") {
		t.Errorf("an object outside the run: %v", err)
	}
}

// GCS's not-found error names the object once: gs://bucket/object.
func TestGCSNotFoundNamesTheObject(t *testing.T) {
	s, _ := standIn(t)
	_, err := s.ReadFile(context.Background(), "runs/r", "missing.json")
	if !errors.Is(err, store.ErrNotFound) || !strings.Contains(err.Error(), "gs://bkt/sax-dev-tests/runs/r/missing.json:") {
		t.Errorf("err %v", err)
	}
}

// Two uploads into one run ID never merge: whichever claims the folder first stores its run whole,
// and the other fails before writing a file.
func TestGCSPutRunRacingUploadsDontMerge(t *testing.T) {
	st, g := standIn(t)
	ctx := context.Background()
	a, b := t.TempDir(), t.TempDir()
	writeTree(t, a, map[string]string{"record.json": `{"run":"A"}`, "turns/1.json": "A-turn", "turns/2.json": "A-only"})
	writeTree(t, b, map[string]string{"record.json": `{"run":"B"}`, "turns/1.json": "B-turn", "snap/work/b": "B-only"})
	var once sync.Once
	bdone := make(chan error, 1)
	g.SetFault(func(r *http.Request) gcptest.Fault {
		// B starts while A writes its first file: past A's first look and its claim.
		if r.Method == "POST" && strings.Contains(r.URL.Query().Get("name"), "/turns/") {
			once.Do(func() { go func() { bdone <- st.PutRun(ctx, "runs/x", b, nil) }(); time.Sleep(300 * time.Millisecond) })
		}
		return gcptest.Fault{}
	})
	aerr := st.PutRun(ctx, "runs/x", a, nil)
	berr := <-bdone
	if aerr != nil || berr == nil {
		t.Fatalf("A: %v; B: %v", aerr, berr)
	}
	names := strings.Join(g.Names("bkt"), ",")
	if names != "sax-dev-tests/runs/x/record.json,sax-dev-tests/runs/x/turns/1.json,sax-dev-tests/runs/x/turns/2.json" {
		t.Fatalf("stored %s", names)
	}
	if rec, _ := g.Object("bkt", "sax-dev-tests/runs/x/record.json"); string(rec) != `{"run":"A"}` {
		t.Fatalf("record %s", rec)
	}
}

// A claim whose first write landed with its answer lost is this upload's; a claim another upload
// left (it died) refuses the folder.
func TestGCSPutRunClaim(t *testing.T) {
	st, g := standIn(t)
	ctx := context.Background()
	local := t.TempDir()
	writeTree(t, local, map[string]string{"record.json": "{}", "verdict.json": "{}"})
	var n atomic.Int32
	g.SetFault(func(r *http.Request) gcptest.Fault {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Query().Get("name"), "/"+store.ClaimFile) && n.Add(1) == 1 {
			return gcptest.Fault{Status: 503, Landed: true}
		}
		return gcptest.Fault{}
	})
	if err := st.PutRun(ctx, "runs/a", local, nil); err != nil {
		t.Fatalf("a claim whose answer was lost: %v", err)
	}
	g.SetFault(nil)
	g.SetObject("bkt", "sax-dev-tests/runs/b/"+store.ClaimFile, []byte("someone else\n"))
	if err := st.PutRun(ctx, "runs/b", local, nil); err == nil || !strings.Contains(err.Error(), store.ClaimFile) {
		t.Fatalf("over another upload's claim: %v", err)
	}
	if strings.Contains(strings.Join(g.Names("bkt"), ","), "runs/b/record.json") {
		t.Fatal("wrote into a claimed folder")
	}
}
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		f := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
