package runfiles

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// The files discovery reads: a run's markers (RunMarkers), its proxy's CA and an upload's claim.
const (
	// RecordMarker is a case run's record.json (an agent pick run has one too).
	RecordMarker = "record.json"
	// ClassificationMarker is a pick run's classification.json.
	ClassificationMarker = "classification.json"
	// ProxyCAFile is the run's proxy's CA, relative to the run's folder: the proxy writes it before
	// the agent's first command and nothing removes it, so a folder holding it is a run's, finished or
	// not.
	ProxyCAFile = "proxy/out/ca.pem"
	// ClaimFile is the object an upload holds in a run's folder while it writes it (Cloud
	// Storage's PutRun): never a run's file, never uploaded or fetched. A run whose folder holds it
	// isn't stored yet, or its upload died.
	ClaimFile = ".sax-upload"
)

// RunMarkers are the files that make a folder a run, in the order an upload stores them, last of
// all.
var RunMarkers = []string{RecordMarker, ClassificationMarker}

// CommittedRuns is how every reader finds runs (the local disk's, Cloud Storage's, package
// results'): given the slash paths of the run markers, proxy CAs (ProxyCAFile) and claims
// (ClaimFile) under a folder, relative to it, it returns the committed runs' markers, sorted.
//
// A folder is a run's when it holds a marker, its proxy's CA or a claim; nothing below a run's
// folder is another run (its snapshots and the agent's files can hold any name). A run's folder is
// committed when it holds a marker and no claim. One that isn't (a run still going, or one that
// crashed before its record.json; an upload going on, or one that died) is skipped whole, so a
// record.json the agent wrote in its workspace is never read as a run. Other paths are ignored.
func CommittedRuns(files []string) []string {
	type root struct {
		markers []string
		claimed bool
	}
	roots := map[string]*root{}
	at := func(dir string) *root {
		r := roots[dir]
		if r == nil {
			r = &root{}
			roots[dir] = r
		}
		return r
	}
	for _, f := range files {
		f = path.Clean(f)
		switch base := path.Base(f); {
		case base == RecordMarker || base == ClassificationMarker:
			r := at(path.Dir(f))
			r.markers = append(r.markers, f)
		case base == ClaimFile:
			at(path.Dir(f)).claimed = true
		case f == ProxyCAFile || strings.HasSuffix(f, "/"+ProxyCAFile):
			at(path.Dir(path.Dir(path.Dir(f))))
		}
	}
	var out []string
	for dir, r := range roots {
		if r.claimed || len(r.markers) == 0 || below(dir, roots) {
			continue
		}
		out = append(out, r.markers...)
	}
	sort.Strings(out)
	return out
}

// below reports whether a folder above dir is a run's.
func below[V any](dir string, roots map[string]V) bool {
	for cur := dir; ; {
		parent := path.Dir(cur)
		if parent == cur {
			return false
		}
		if _, ok := roots[parent]; ok {
			return true
		}
		cur = parent
	}
}

// LocalRunFiles lists the committed runs' markers under the folder root on the local disk, by
// CommittedRuns' rule, as slash paths that start with root (as given). It never walks below a run's
// folder, never follows a symlink, and takes only regular files. A walk that fails returns the
// markers found before the error, with it.
func LocalRunFiles(root string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		run := false
		for _, name := range []string{RecordMarker, ClassificationMarker, ClaimFile} {
			ok, err := regular(filepath.Join(p, name))
			if err != nil {
				return err // a run that can't be checked isn't skipped silently
			}
			if ok {
				found = append(found, filepath.ToSlash(filepath.Join(p, name)))
				run = true
			}
		}
		if !run {
			ok, err := proxyCA(p)
			if err != nil {
				return err
			}
			if ok {
				found = append(found, filepath.ToSlash(filepath.Join(p, filepath.FromSlash(ProxyCAFile))))
				run = true
			}
		}
		if run {
			return filepath.SkipDir // a run's own folders (snapshots, the agent's files) hold no run
		}
		return nil
	})
	return CommittedRuns(found), err
}

// regular reports whether p is a regular file (not followed if it's a symlink). A path that
// isn't there, or under something that isn't a folder, is false; any other error is returned.
func regular(p string) (bool, error) {
	fi, err := os.Lstat(p)
	if absent(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return fi.Mode().IsRegular(), nil
}

// absent reports whether err says a path isn't there (or a part of it isn't a folder).
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// proxyCA reports whether dir holds ProxyCAFile, each folder on the way a real folder (never a
// symlink) and the file a regular one.
func proxyCA(dir string) (bool, error) {
	p := dir
	parts := strings.Split(ProxyCAFile, "/")
	for _, part := range parts[:len(parts)-1] {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		if absent(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !fi.IsDir() {
			return false, nil
		}
	}
	return regular(filepath.Join(p, parts[len(parts)-1]))
}

// ErrNotRegular is a run's file that isn't a regular file (a symlink, a FIFO, a folder).
var ErrNotRegular = errors.New("not a regular file")

// ReadRegular reads name inside dir: Lstat'ed as a regular file, opened without following a
// symlink or blocking on a FIFO (openNoFollow), and the same file as the one Lstat'ed. A file
// that isn't regular is ErrNotRegular; a missing one is fs.ErrNotExist.
func ReadRegular(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	f, err := openNoFollow(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi2, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi2.Mode().IsRegular() || !os.SameFile(fi, fi2) {
		return nil, ErrNotRegular
	}
	return io.ReadAll(f)
}
