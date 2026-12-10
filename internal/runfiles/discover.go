package runfiles

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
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
	// RunFolderFile is an empty file a run writes in its folder before it copies anything into it
	// (the starting repo into work/), so a run killed before its proxy's CA is still a run's folder:
	// nothing below it (a starting repo's own record.json) is read as a run. It says nothing about
	// spend (StartedRuns doesn't count it) and is never uploaded.
	RunFolderFile = ".sax-run"
)

// RunMarkers are the files that make a folder a run, in the order an upload stores them, last of
// all.
var RunMarkers = []string{RecordMarker, ClassificationMarker}

// CommittedRuns is how every reader finds runs (the local disk's, Cloud Storage's, package
// results'): given the slash paths of the run markers, proxy CAs (ProxyCAFile), claims (ClaimFile)
// and run folder files (RunFolderFile) under a folder, relative to it, it returns the committed
// runs' markers, sorted.
//
// A folder is a run's when it holds a marker, its proxy's CA, a claim or the run folder file;
// nothing below a run's folder is another run (its snapshots and the agent's files can hold any
// name). A run's folder is committed when it holds a marker and no claim. One that isn't (a run
// still going, or one that crashed before its record.json; an upload going on, or one that died)
// is skipped whole, so a record.json the agent wrote in its workspace, or one in the starting repo,
// is never read as a run. Other paths are ignored.
func CommittedRuns(files []string) []string {
	roots := runRoots(files)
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

// StartedRuns is the folders of the runs that started, by CommittedRuns' rule of what a run's
// folder is: those holding a marker, the proxy's CA or a claim, committed or not, sorted (a run
// at the folder given is "."). A folder holding only the run folder file (a run killed before its
// sandbox started, which spent nothing on models) isn't listed, though nothing below it is either.
func StartedRuns(files []string) []string {
	roots := runRoots(files)
	var out []string
	for dir, r := range roots {
		if r.started && !below(dir, roots) {
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out
}

// runRoot is what a run's folder holds of the files discovery reads.
type runRoot struct {
	markers []string
	claimed bool
	started bool // a marker, the proxy's CA or a claim
}

// runRoots is the run folders files name (CommittedRuns' rule), nested ones included.
func runRoots(files []string) map[string]*runRoot {
	roots := map[string]*runRoot{}
	at := func(dir string) *runRoot {
		r := roots[dir]
		if r == nil {
			r = &runRoot{}
			roots[dir] = r
		}
		return r
	}
	for _, f := range files {
		f = path.Clean(f)
		switch base := path.Base(f); {
		case base == RecordMarker || base == ClassificationMarker:
			r := at(path.Dir(f))
			r.markers, r.started = append(r.markers, f), true
		case base == ClaimFile:
			r := at(path.Dir(f))
			r.claimed, r.started = true, true
		case base == RunFolderFile:
			at(path.Dir(f))
		case f == ProxyCAFile || strings.HasSuffix(f, "/"+ProxyCAFile):
			at(path.Dir(path.Dir(path.Dir(f)))).started = true
		}
	}
	return roots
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
	found, err := localFound(root)
	return CommittedRuns(found), err
}

// LocalStartedRuns lists the folders of the runs that started under the folder root on the local
// disk, by StartedRuns' rule, as slash paths that start with root (as given; root itself is
// root). It walks as LocalRunFiles does; a walk that fails returns the folders found before the
// error, with it.
func LocalStartedRuns(root string) ([]string, error) {
	found, err := localFound(root)
	dirs := StartedRuns(found)
	for i, d := range dirs {
		if d == "." {
			dirs[i] = filepath.ToSlash(root)
		}
	}
	return dirs, err
}

// localFound is the run markers, claims, run folder files and proxy CAs under root on the local
// disk, as slash paths that start with root: it stops at a run's folder.
func localFound(root string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		run, started := false, false
		for _, name := range []string{RecordMarker, ClassificationMarker, ClaimFile, RunFolderFile} {
			ok, err := regular(filepath.Join(p, name))
			if err != nil {
				return err // a run that can't be checked isn't skipped silently
			}
			if ok {
				found = append(found, filepath.ToSlash(filepath.Join(p, name)))
				run, started = true, started || name != RunFolderFile
			}
		}
		if !started {
			// The run folder file alone says nothing about spend: the CA does.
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
	return found, err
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

// ErrTooLarge is a run's file longer than its reader's limit (ReadRegularMax).
var ErrTooLarge = errors.New("file too large")

// ReadRegular reads name inside dir: Lstat'ed as a regular file, opened without following a
// symlink or blocking on a FIFO (openNoFollow), and the same file as the one Lstat'ed. A file
// that isn't regular is ErrNotRegular; a missing one is fs.ErrNotExist.
func ReadRegular(dir, name string) ([]byte, error) {
	f, err := openRegular(dir, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// ReadRegularMax is ReadRegular reading at most max bytes: a longer file is ErrTooLarge, read no
// further than one byte past max, whatever it grows to while it's read.
func ReadRegularMax(dir, name string, max int64) ([]byte, error) {
	if max < 0 || max == math.MaxInt64 {
		return nil, fmt.Errorf("reading %s: a limit of %d bytes", name, max)
	}
	f, err := openRegular(dir, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, ErrTooLarge
	}
	return b, nil
}

// openRegular opens name inside dir as ReadRegular reads it.
func openRegular(dir, name string) (*os.File, error) {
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
	fi2, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi2.Mode().IsRegular() || !os.SameFile(fi, fi2) {
		f.Close()
		return nil, ErrNotRegular
	}
	return f, nil
}
