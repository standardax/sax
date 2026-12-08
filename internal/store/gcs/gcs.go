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
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/gcp"
	"github.com/standardax/sax/internal/runfiles"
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
		// The claim stays: the folder holds part of a run, which no upload may add to, and readers
		// skip it.
		return err
	}
	// Deleting the claim commits the run: until then readers skip the folder (RunFiles,
	// FetchRun). A delete whose answer was lost and whose retry found it gone landed.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := g.Bucket.Delete(dctx, claim, &gen); err != nil && !errors.Is(err, gcp.ErrNotFound) {
		return fmt.Errorf("%s: every file of run %s is stored, but its upload's claim couldn't be removed, so readers skip the run until gs://%s/%s is deleted: %w", g.Name(), runID, g.Bucket.Name, claim, err)
	}
	return nil
}

// putFiles uploads a claimed run folder's files: every other file first, the run's markers
// (record.json, then classification.json) last. Readers skip the folder while it holds the claim
// (runfiles.CommittedRuns), whatever is up. Each is written only if absent: a 412 is this upload's own
// write landed (a retry found it done) when it holds the same bytes. Files are read as the local
// store reads, never through a symlink nor blocking on a FIFO.
func (g *GCS) putFiles(ctx context.Context, runID, localDir string, files []string) error {
	var rest, markers []string
	for _, rel := range files {
		if slices.Contains(runfiles.RunMarkers, rel) {
			markers = append(markers, rel)
		} else {
			rest = append(rest, rel)
		}
	}
	slices.SortFunc(markers, func(a, b string) int {
		return slices.Index(runfiles.RunMarkers, a) - slices.Index(runfiles.RunMarkers, b)
	})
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

// RunFiles lists, under prefix, the committed runs' markers, by runfiles.CommittedRuns' rule: the
// bucket is asked (matchGlob) only for markers, proxy CAs and upload claims, never for every
// snapshot file. A run whose upload hasn't finished, or died, isn't listed, nor anything inside a
// run's folder.
func (g *GCS) RunFiles(ctx context.Context, prefix string) ([]string, error) {
	if err := store.CheckRunID(prefix); err != nil {
		return nil, err
	}
	base := g.object(prefix, "") + "/"
	objs, err := g.Bucket.ListGlob(ctx, base, "**/{record.json,classification.json,"+runfiles.ClaimFile+",ca.pem}")
	if err != nil {
		return nil, err
	}
	// Relative to prefix, so nothing found can name a folder above it a run's.
	var rel []string
	for _, o := range objs {
		if r, ok := strings.CutPrefix(o.Name, base); ok {
			rel = append(rel, r)
		}
	}
	id := strings.Trim(filepath.ToSlash(prefix), "/")
	var out []string
	for _, f := range runfiles.CommittedRuns(rel) {
		out = append(out, id+"/"+f)
	}
	return out, nil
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

// FetchRun downloads every object of the run into localDir, once its root is a committed run's
// (no claim, a marker: store.CommittedRoot).
func (g *GCS) FetchRun(ctx context.Context, runID, localDir string) error {
	files, err := g.List(ctx, runID)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("%s has no run %s: %w", g.Name(), runID, store.ErrNotFound)
	}
	base := strings.Trim(filepath.ToSlash(runID), "/") + "/"
	if slices.Contains(files, base+store.ClaimFile) {
		// An upload holds the folder, or died: part of a run, which nothing reads.
		return fmt.Errorf("%s: run %s isn't wholly stored: its upload is going on or died (its claim gs://%s/%s is there; delete %s/%s/ and store the run again)", g.Name(), runID, g.Bucket.Name, g.object(runID, store.ClaimFile), g.Name(), runID)
	}
	var atRoot []string // the files at the run's root
	for _, f := range files {
		if name, ok := strings.CutPrefix(f, base); ok && !strings.Contains(name, "/") {
			atRoot = append(atRoot, name)
		}
	}
	if err := store.CommittedRoot(runID, atRoot); err != nil {
		return fmt.Errorf("%s: %w", g.Name(), err)
	}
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
		if strings.HasSuffix(f, "/") {
			return nil // a folder placeholder (the Cloud Console makes them)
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
