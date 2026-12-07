// Package gcs is run storage in a Cloud Storage bucket (gs://bucket/prefix), through the JSON
// API with Application Default Credentials. A suite links it with the integrations/gcp package,
// whose init calls Register.
package gcs

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/gcp"
	"github.com/standardax/sax/internal/store"
)

// Register registers gs:// with run storage, once: a second call, concurrent or not, does nothing.
func Register() {
	registerMu.Lock()
	defer registerMu.Unlock()
	if !store.Registered("gs") {
		store.Register(store.Def{Scheme: "gs", Usage: "gs://bucket/prefix (Cloud Storage, with Application Default Credentials)", Open: open})
	}
}

// registerMu makes Register's check and registration one step.
var registerMu sync.Mutex

// open opens gs://bucket/prefix.
func open(spec string) (store.Store, error) {
	bucket, prefix, err := gcp.ParseURL(spec)
	if err != nil {
		return nil, err
	}
	return &GCS{Bucket: &gcp.Bucket{Name: bucket}, Prefix: prefix}, nil
}

// GCS keeps runs in a Cloud Storage bucket under Prefix, through the JSON API with Application
// Default Credentials. Bucket permissions are the bucket owner's: sax doesn't set ACLs.
type GCS struct {
	Bucket *gcp.Bucket
	Prefix string
}

// Name is gs://bucket, with /prefix when there is one.
func (g *GCS) Name() string {
	if g.Prefix == "" {
		return "gs://" + g.Bucket.Name
	}
	return "gs://" + g.Bucket.Name + "/" + g.Prefix
}

func (g *GCS) object(runID, name string) string {
	parts := []string{}
	if g.Prefix != "" {
		parts = append(parts, g.Prefix)
	}
	parts = append(parts, strings.Trim(filepath.ToSlash(runID), "/"))
	if name != "" {
		parts = append(parts, name)
	}
	return strings.Join(parts, "/")
}

// parallel is how many objects move at once.
const parallel = 8

// PutRun uploads the run's files, a few at a time, to objects under Prefix/runID.
func (g *GCS) PutRun(ctx context.Context, runID, localDir string, unsafe []string) error {
	if err := store.CheckRunID(runID); err != nil {
		return err
	}
	skip := map[string]bool{}
	for _, u := range unsafe {
		skip[u] = true
	}
	var files []string
	err := filepath.WalkDir(localDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(localDir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && store.Skipped(rel+"/") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && !store.Skipped(rel) && !skip[rel] {
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// A stored run is never added to, and two uploads never merge: a folder holding anything
	// refuses at once; otherwise this upload claims the folder with one conditional write (the
	// claim object, a nonce of its own), which only one upload can win, and checks the folder holds
	// nothing else before writing a file. A claim left by an upload that died blocks the folder
	// until it's deleted.
	claim := g.object(runID, store.ClaimFile)
	gone := func() error {
		return fmt.Errorf("%s already holds a run %s (or part of one, or another upload's claim, %s): store this one under another -run-dir, or delete %s/%s/ first", g.Name(), runID, store.ClaimFile, g.Name(), runID)
	}
	have, err := g.Bucket.List(ctx, g.object(runID, "")+"/")
	if err != nil {
		return err
	}
	if len(have) > 0 {
		return gone()
	}
	body := []byte(rand.Text() + "\n") // a nonce: crypto/rand never fails (it can't return zeros)
	zero := int64(0)
	gen, err := g.Bucket.Put(ctx, claim, body, &zero)
	if errors.Is(err, gcp.ErrPrecondition) {
		// This upload's own, when a retry found its first try landed; else another upload's.
		got, cur, gerr := g.Bucket.Get(ctx, claim)
		if gerr != nil {
			return gerr
		}
		if !bytes.Equal(got, body) {
			return gone()
		}
		gen, err = cur, nil
	}
	if err != nil {
		return err
	}
	release := func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = g.Bucket.Delete(dctx, claim, &gen)
	}
	// Claimed: nothing else may be there (an upload that finished and released its claim between
	// the first look and the claim).
	have, err = g.Bucket.List(ctx, g.object(runID, "")+"/")
	if err != nil {
		release()
		return err
	}
	if len(have) != 1 || have[0].Name != claim {
		release()
		return gone()
	}
	if err := g.putFiles(ctx, runID, localDir, files); err != nil {
		// The claim stays: the folder holds part of a run, which no upload may add to.
		return err
	}
	release()
	return nil
}

// putFiles uploads a claimed run folder's files: every other file first, the run's markers
// (record.json, then classification.json) last, so an upload that died leaves no run for readers,
// which find runs by their markers. Each is written only if absent: a 412 is this upload's own
// write landed (a retry found it done) when it holds the same bytes. Files are read as the local
// store reads, never through a symlink nor blocking on a FIFO.
func (g *GCS) putFiles(ctx context.Context, runID, localDir string, files []string) error {
	var rest, markers []string
	for _, rel := range files {
		if slices.Contains(runMarkers, rel) {
			markers = append(markers, rel)
		} else {
			rest = append(rest, rel)
		}
	}
	slices.SortFunc(markers, func(a, b string) int { return slices.Index(runMarkers, a) - slices.Index(runMarkers, b) })
	put := func(rel string) error {
		b, err := store.ReadRegular(localDir, filepath.FromSlash(rel))
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		zero := int64(0)
		_, err = g.Bucket.Put(ctx, g.object(runID, rel), b, &zero)
		if errors.Is(err, gcp.ErrPrecondition) {
			got, _, gerr := g.Bucket.Get(ctx, g.object(runID, rel))
			switch {
			case gerr != nil:
				return gerr
			case !bytes.Equal(got, b):
				return fmt.Errorf("%s: another upload wrote %s meanwhile", g.Name(), g.object(runID, rel))
			}
			return nil
		}
		return err
	}
	if err := each(ctx, rest, put); err != nil {
		return err
	}
	for _, m := range markers {
		if err := put(m); err != nil {
			return err
		}
	}
	return nil
}

// runMarkers are the files that make a folder a run (RunFiles), in the order PutRun stores them,
// last of all.
var runMarkers = []string{"record.json", "classification.json"}

// List lists the objects under Prefix/prefix, sorted, as paths from Prefix.
func (g *GCS) List(ctx context.Context, prefix string) ([]string, error) {
	if err := store.CheckRunID(prefix); err != nil {
		return nil, err
	}
	root := g.object(prefix, "") + "/"
	objs, err := g.Bucket.List(ctx, root)
	if err != nil {
		return nil, err
	}
	var out []string
	strip := ""
	if g.Prefix != "" {
		strip = g.Prefix + "/"
	}
	for _, o := range objs {
		out = append(out, strings.TrimPrefix(o.Name, strip))
	}
	sort.Strings(out)
	return out, nil
}

// RunFiles lists, under prefix, only the files that mark a run folder (record.json,
// classification.json), filtered by Cloud Storage (matchGlob), not by listing every snapshot file.
func (g *GCS) RunFiles(ctx context.Context, prefix string) ([]string, error) {
	if err := store.CheckRunID(prefix); err != nil {
		return nil, err
	}
	objs, err := g.Bucket.ListGlob(ctx, g.object(prefix, "")+"/", "**/{record,classification}.json")
	if err != nil {
		return nil, err
	}
	strip := ""
	if g.Prefix != "" {
		strip = g.Prefix + "/"
	}
	var all []string
	for _, o := range objs {
		all = append(all, strings.TrimPrefix(o.Name, strip))
	}
	return outermost(all), nil
}

// outermost is files (run markers) without those inside a folder that holds one too, sorted: a
// snapshot's record.json is a file of the run around it, not a run (store.Local.RunFiles doesn't walk
// below a run either).
func outermost(files []string) []string {
	dirs := map[string]bool{}
	for _, f := range files {
		dirs[path.Dir(f)] = true
	}
	var out []string
	for _, f := range files {
		inner := false
		for d := path.Dir(path.Dir(f)); ; d = path.Dir(d) {
			if dirs[d] {
				inner = true
				break
			}
			if d == "." || d == "/" {
				break
			}
		}
		if !inner {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

// ReadFile reads the object Prefix/runID/name.
func (g *GCS) ReadFile(ctx context.Context, runID, name string) ([]byte, error) {
	if err := checkFile(runID, name); err != nil {
		return nil, err
	}
	b, _, err := g.Bucket.Get(ctx, g.object(runID, name))
	if errors.Is(err, gcp.ErrNotFound) {
		return nil, fmt.Errorf("gs://%s/%s: %w", g.Bucket.Name, g.object(runID, name), store.ErrNotFound)
	}
	return b, err
}

// FetchRun downloads every object of the run into localDir.
func (g *GCS) FetchRun(ctx context.Context, runID, localDir string) error {
	files, err := g.List(ctx, runID)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("%s has no run %s: %w", g.Name(), runID, store.ErrNotFound)
	}
	base := strings.Trim(filepath.ToSlash(runID), "/") + "/"
	if err := os.MkdirAll(localDir, 0o700); err != nil {
		return err
	}
	// Written through a root at localDir, so no symlink already in it can carry a file outside.
	root, err := os.OpenRoot(localDir)
	if err != nil {
		return err
	}
	defer root.Close()
	return each(ctx, files, func(f string) error {
		rel := strings.TrimPrefix(f, base)
		if strings.HasSuffix(f, "/") || rel == store.ClaimFile {
			// A folder placeholder (the Cloud Console makes them), or the claim an upload that died
			// right after its markers left: not the run's.
			return nil
		}
		if !strings.HasPrefix(f, base) || !store.SafeRel(rel) {
			return fmt.Errorf("an object outside the run: %s", f)
		}
		b, err := g.ReadFile(ctx, runID, rel)
		if err != nil {
			return err
		}
		t := filepath.FromSlash(rel)
		if err := root.MkdirAll(filepath.Dir(t), 0o700); err != nil {
			return err
		}
		return root.WriteFile(t, b, 0o600)
	})
}

// PutFile writes the object Prefix/runID/name.
func (g *GCS) PutFile(ctx context.Context, runID, name string, data []byte) error {
	if err := checkFile(runID, name); err != nil {
		return err
	}
	_, err := g.Bucket.Put(ctx, g.object(runID, name), data, nil)
	return err
}

// checkFile refuses a run ID or a file name that would leave the store's folder or the run's.
func checkFile(runID, name string) error {
	if err := store.CheckRunID(runID); err != nil {
		return err
	}
	if !store.SafeRel(name) {
		return fmt.Errorf("%q: a run's file is a clean relative path, inside the run", name)
	}
	return nil
}

// each runs f over items, parallel at a time, and returns the errors joined.
func each(ctx context.Context, items []string, f func(string) error) error {
	sem := make(chan struct{}, parallel)
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	for _, it := range items {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := f(it); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
