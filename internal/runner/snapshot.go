package runner

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/sandbox"
)

// The run's snapshots (the start snapshot, the session's workspace and home, and Drive's live
// copies) leave out dependency and cache folders, which a package manager rebuilds and no check
// should need: a Next.js workspace's node_modules and the home's npm cache were most of a 1.3 GB
// run folder, copied twice. Spec.KeepDependencies (World.KeepDependencies) keeps them.

// DependencyDirs are the folder names left out of snapshots wherever they are.
var DependencyDirs = []string{"node_modules", ".npm", ".pnpm-store", ".cache", ".venv", "__pycache__", ".gradle"}

// DependencyPaths are folders left out of snapshots by their path below the snapshot's root
// (the home's Go module cache, Cargo's registry, Maven's repository).
var DependencyPaths = []string{"go/pkg/mod", ".cargo/registry", ".m2/repository"}

// RustTarget is left out where a Cargo.toml sits beside it (Cargo's build folder).
const RustTarget = "target"

// maxOmitted is the most folders the record lists as left out.
const maxOmitted = 50

// dependencyDir says whether rel, a slash-separated path below a snapshot's root, is a folder
// the snapshot leaves out (target beside Cargo.toml aside: pruneDependencies removes it).
func dependencyDir(rel string) bool {
	base := path.Base(rel)
	for _, n := range DependencyDirs {
		if base == n {
			return true
		}
	}
	for _, p := range DependencyPaths {
		if rel == p {
			return true
		}
	}
	return false
}

// omissions collects the folders a run's snapshots left out, for the record.
type omissions struct {
	mu   sync.Mutex
	list []string
	more int
}

func (o *omissions) add(p string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, q := range o.list {
		if q == p || strings.HasPrefix(p, q+"/") {
			return
		}
	}
	if len(o.list) >= maxOmitted {
		o.more++
		return
	}
	o.list = append(o.list, p)
}

// snapshot copies the agent's path to host (a folder of the run folder, named name in the
// record's list), leaving out dependency and cache folders unless the spec keeps them, and notes
// the files the copy skipped (what names it).
func (r *run) snapshot(ctx context.Context, p, host, name, what string) error {
	err := r.copyOmitting(ctx, p, host, func(rel string) { r.omitted.add(name + "/" + rel) })
	if n := r.sb.CopySkipped(); n > 0 {
		r.notes = append(r.notes, skippedNote(n, what))
	}
	return err
}

// copyOmitting is CopyOut leaving out dependency and cache folders unless the spec keeps them
// (Instance.CopyOutOmitting), then removing what the copy wrote anyway (pruneDependencies).
// left, if set, is told each folder left out.
func (r *run) copyOmitting(ctx context.Context, p, host string, left func(rel string)) error {
	if left == nil {
		left = func(string) {}
	}
	if r.spec.KeepDependencies {
		return r.sb.CopyOut(ctx, p, host)
	}
	err := r.sb.CopyOutOmitting(ctx, p, host, func(rel string) bool {
		if dependencyDir(rel) {
			left(rel)
			return true
		}
		return false
	})
	if err == nil {
		for _, rel := range pruneDependencies(host) {
			left(rel)
		}
	}
	return err
}

// pruneDependencies removes from dir the dependency folders a copy wrote anyway, and a target
// beside a Cargo.toml (which CopyOutOmitting's omit can't tell, seeing one path at a time); it returns their paths, slash-
// separated below dir. Removal goes through an os.Root at dir, so nothing outside it is touched.
func pruneDependencies(dir string) []string {
	var gone []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == dir {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		drop := dependencyDir(rel)
		if !drop && d.Name() == RustTarget {
			if fi, err := os.Lstat(filepath.Join(filepath.Dir(p), "Cargo.toml")); err == nil && fi.Mode().IsRegular() {
				drop = true
			}
		}
		if drop {
			if sandbox.RemoveInRoot(dir, filepath.FromSlash(rel)) == nil {
				gone = append(gone, rel)
			}
			return filepath.SkipDir
		}
		return nil
	})
	sort.Strings(gone)
	return gone
}

// omittedList is the record's list of the folders the snapshots left out, with a last entry
// counting those past the cap.
func (o *omissions) omittedList() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := append([]string(nil), o.list...)
	if o.more > 0 {
		out = append(out, "… and more")
	}
	return out
}

// omittedNote says, for an offline Exec that failed, that the snapshots it ran on left out
// dependency folders, and how to keep them.
func omittedNote(omitted []string) string {
	return "it failed on snapshots that leave out dependency and cache folders (" + strings.Join(firstN(omitted, 3), ", ") +
		"): if it needs them, set World.KeepDependencies"
}

func firstN(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(append([]string(nil), s[:n]...), "…")
}
