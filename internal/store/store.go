// Package store keeps run folders: on the local disk (the default) or in Google Cloud Storage. A
// run is written locally while it runs, then uploaded, already redacted, after it. report finds
// runs through RunFiles and reads them with ReadFile (List only for -failures); judge fetches what it needs locally and writes its verdict back with
// PutFile.
//
// A run's ID is its folder's path relative to the store's root, slash-separated ("runs/use_quote"
// or, with repeats, "runs/use_quote/claude-code/0"). Locally the root is the current directory,
// so an ID is the folder as given.
package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/standardax/sax/internal/optin"
	"github.com/standardax/sax/internal/runfiles"
)

// Store keeps run folders. A run ID is a clean relative path (CheckRunID); a missing run or file
// is an error wrapping ErrNotFound. The local disk is this package's; other stores register
// (Register) from their integration's package, which a suite links by importing it.
type Store interface {
	// Name is the store as given: "local", or gs://bucket/prefix.
	Name() string
	// PutRun uploads a finished, redacted run folder (localDir) as runID, skipping what Skipped
	// says a run never uploads (it holds real values or can't be redacted) and the files in
	// unsafe (relative to localDir), which the runner's redaction couldn't clean.
	PutRun(ctx context.Context, runID, localDir string, unsafe []string) error
	// List lists the files under prefix (a run ID, or a folder of runs), as slash-separated
	// paths from the root.
	List(ctx context.Context, prefix string) ([]string, error)
	// RunFiles lists, under prefix, the markers (record.json, classification.json) of the
	// committed runs, by runfiles.CommittedRuns' rule, without listing every snapshot file: how
	// report finds runs. A run not finished, or not wholly stored, isn't listed, nor anything
	// inside a run's folder.
	RunFiles(ctx context.Context, prefix string) ([]string, error)
	// ReadFile reads one of a run's files (name is relative to the run, slash-separated).
	ReadFile(ctx context.Context, runID, name string) ([]byte, error)
	// FetchRun makes localDir a copy of the run, readable by its owner only. It refuses, before
	// making anything, a run not wholly stored (a claim at its root), a folder with no
	// record.json or classification.json at its root (ErrNotFound: a run that didn't finish, a
	// folder of runs; CommittedRoot), and an object whose path would land outside localDir.
	FetchRun(ctx context.Context, runID, localDir string) error
	// PutFile writes one of a run's files (a re-judge's verdict.json and judgments.json).
	PutFile(ctx context.Context, runID, name string, data []byte) error
}

// ErrNotFound is a run or file the store doesn't have.
var ErrNotFound = errors.New("not in the store")

// Open opens a store: "" or "local" for the local disk, or a registered scheme's
// (gs://bucket/prefix for Cloud Storage, with the gcp integration). A scheme an unlinked
// integration provides is an *optin.Error naming its import; s3:// and Azure Blob are known and
// refused by this build.
func Open(spec string) (Store, error) {
	scheme := ""
	if spec != "" && spec != "local" {
		scheme = "?" // no scheme: not a store
		if i := strings.Index(spec, "://"); i > 0 {
			scheme = spec[:i]
		}
	}
	if scheme == "" {
		return Local{}, nil
	}
	if strings.Contains(spec, ".blob.core.windows.net") {
		scheme = "azblob" // an Azure Blob https URL
	}
	mu.RLock()
	d, ok := defs[scheme]
	mu.RUnlock()
	switch {
	case ok:
		return d.Open(spec)
	case scheme == "s3" || scheme == "azblob":
		return nil, fmt.Errorf("run storage %q: S3 and Azure Blob aren't supported by this build yet", spec)
	case unlinked[scheme] != "":
		return nil, &optin.Error{What: "run storage " + scheme + "://", Package: unlinked[scheme]}
	}
	return nil, fmt.Errorf("run storage %q: give %s", spec, Usage())
}

// Def is a kind of run storage an integration registers, by its URI scheme.
type Def struct {
	Scheme string // "gs"
	// Usage is how a spec is given, for help and errors: "gs://bucket/prefix (Cloud Storage, with
	// Application Default Credentials)".
	Usage string
	Open  func(spec string) (Store, error)
}

var (
	mu   sync.RWMutex
	defs = map[string]Def{}
)

// unlinked are the schemes an integration package provides, by its name (integrations/<name>).
var unlinked = map[string]string{"gs": "gcp"}

// Register adds a kind of storage; a scheme registered twice panics (Unregister it first).
func Register(d Def) {
	if d.Scheme == "" || d.Open == nil {
		panic("store: a store needs a scheme and Open")
	}
	mu.Lock()
	defer mu.Unlock()
	if _, dup := defs[d.Scheme]; dup {
		panic("store: scheme " + d.Scheme + " registered twice")
	}
	defs[d.Scheme] = d
}

// Unregister removes a kind of storage (for tests).
func Unregister(scheme string) {
	mu.Lock()
	defer mu.Unlock()
	delete(defs, scheme)
}

// Registered reports whether a scheme is registered (an integration's Register is idempotent
// with it).
func Registered(scheme string) bool {
	mu.RLock()
	defer mu.RUnlock()
	_, ok := defs[scheme]
	return ok
}

// Usage is how -store is given: local, and every registered kind's Usage; the schemes unlinked
// integrations provide follow, with the integration each needs.
func Usage() string {
	mu.RLock()
	defer mu.RUnlock()
	linked := []string{"local (the default)"}
	for _, sc := range slices.Sorted(maps.Keys(defs)) {
		linked = append(linked, defs[sc].Usage)
	}
	return optin.Usage(linked, unlinked, func(sc string) bool { _, ok := defs[sc]; return ok }, "://")
}

// Skipped says whether a run folder's file (relative, slash-separated) is never uploaded: the
// proxy binary, the proxy's config and its list of passed tokens (both hold real values, and a
// finished run has removed them), a reference run's context, the MCP servers' and the person's
// folders, partial copies (.tmp, .incomplete), the run folder's lock and its run folder file
// (runfiles.RunFolderFile), offline Exec's scratch copies, the live
// workspace and home,
// whose final state is snap/, a reference run's copy of playwright-core, and git object stores,
// which redaction can't read.
func Skipped(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	switch {
	case first == "bin", first == "work", first == "home", strings.HasPrefix(first, ".exec-"):
		return true
	case rel == "proxy/proxy.json", rel == "proxy/out/passed-tokens.json", rel == "proxy/out/rotated-tokens.json", rel == ".sax-run.lock", rel == runfiles.RunFolderFile, rel == ClaimFile:
		return true
	case first != "snap" && first != "start" && (strings.HasSuffix(rel, ".tmp") || strings.HasSuffix(rel, ".incomplete")):
		// A file being written, or what a copy cut short left of the proxy's record. Not in the
		// snapshots, where such a name is the agent's own file (redacted in place, never through
		// a temporary file).
		return true
	case rel == "sax-ref/context.json", first == "mcp", first == "person":
		// A reference run's context (Reset's State, the vars), the MCP servers' configuration
		// and the person's folder: a finished run removed them; never uploaded if one didn't.
		return true
	case rel == "sax-ref/node_modules" || strings.HasPrefix(rel, "sax-ref/node_modules/"):
		return true // the browser's playwright-core, copied for a reference run's sax-ref browser
	case gitObjects(rel):
		// Compressed, so redaction can't see a real value in them: a key the agent committed
		// would survive here. The snapshots' working trees are uploaded; their object stores aren't.
		return true
	}
	return false
}

// gitObjects reports whether rel is in a git object store: an objects folder anywhere inside a
// .git folder, so a submodule's (.git/modules/<name>/objects) as well as the repository's own, or
// inside a bare repository's folder (any name ending in .git: foo.git/objects). Only folders are
// read as git folders: a file named .git (a submodule's pointer to its git folder) or foo.git is
// an ordinary file.
func gitObjects(rel string) bool {
	parts := strings.Split(rel, "/")
	dirs := parts[:len(parts)-1]
	for i, p := range dirs {
		if strings.HasSuffix(p, ".git") && slices.Contains(dirs[i+1:], "objects") {
			return true
		}
	}
	return false
}

// CheckRunID refuses a run ID that isn't a clean relative path inside the store, or that holds a
// backslash or a control character, or starts with "-".
func CheckRunID(id string) error {
	if strings.ContainsFunc(id, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f }) || strings.HasPrefix(id, "-") {
		return fmt.Errorf("run %q: a stored run's folder has no backslash or control character and doesn't start with -", id)
	}
	s := strings.TrimSuffix(filepath.ToSlash(id), "/")
	if s == "" || path.IsAbs(s) || filepath.IsAbs(id) {
		return fmt.Errorf("run %q: a stored run's folder is a relative path", id)
	}
	if c := path.Clean(s); c != s || c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return fmt.Errorf("run %q: a stored run's folder is a clean relative path, inside the store", id)
	}
	return nil
}

// SafeRel reports whether rel is a relative slash path that stays inside the folder it's joined
// to: no absolute path, no empty, "." or ".." component.
func SafeRel(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return false
	}
	for _, c := range strings.Split(rel, "/") {
		if c == "" || c == "." || c == ".." {
			return false
		}
	}
	return true
}

// RunID is a run folder's ID: its relative path, cleaned and slash-separated.
func RunID(dir string) string { return path.Clean(filepath.ToSlash(dir)) }

// Local is the local disk: a run's ID is its folder.
type Local struct{}

// Name is "local".
func (Local) Name() string { return "local" }

// PutRun does nothing: the run is already where it's kept.
func (Local) PutRun(ctx context.Context, runID, localDir string, unsafe []string) error { return nil }

// List walks the folder prefix.
func (Local) List(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(prefix, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() { // not a symlink the agent left in a snapshot
			out = append(out, filepath.ToSlash(p))
		}
		return nil
	})
	return out, err
}

// RunFiles lists, under prefix, the committed runs' markers (runfiles.CommittedRuns: a run's
// folder is never walked below, and one whose run hasn't finished is skipped whole): a run's
// snapshots can hold thousands of files, and any name.
func (Local) RunFiles(ctx context.Context, prefix string) ([]string, error) {
	return runfiles.LocalRunFiles(prefix)
}

// ReadFile reads name in the folder runID, through an os.Root on runID, as writes are: a regular
// file only, never through a symlink at its own name (an agent's, left in a snapshot), never
// blocking on a FIFO.
func (Local) ReadFile(ctx context.Context, runID, name string) ([]byte, error) {
	if !SafeRel(name) {
		return nil, fmt.Errorf("%q: a run's file is a clean relative path, inside the run", name)
	}
	shown := filepath.Join(runID, name)
	b, err := ReadRegular(runID, filepath.FromSlash(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", shown, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", shown, err)
	}
	return b, nil
}

// ReadRegular reads name inside dir (a store integration's run folder too): a regular file only,
// never through a symlink at its name nor blocking on a FIFO (runfiles.ReadRegular).
func ReadRegular(dir, name string) ([]byte, error) { return runfiles.ReadRegular(dir, name) }

// FetchRun refuses a folder that isn't a committed run (CommittedRoot), then does nothing when
// localDir is the run's folder, else copies it, through an os.Root on localDir. A localDir inside
// the run's folder, or holding it, is refused: the copy would walk what it writes.
func (Local) FetchRun(ctx context.Context, runID, localDir string) error {
	var files []string
	for _, name := range []string{runfiles.RecordMarker, runfiles.ClassificationMarker, ClaimFile} {
		ok, err := regularFile(filepath.Join(runID, name))
		if err != nil {
			return fmt.Errorf("fetching run %s: %w", runID, err)
		}
		if ok {
			files = append(files, name)
		}
	}
	if err := CommittedRoot(runID, files); err != nil {
		return err
	}
	a, err := filepath.Abs(runID)
	if err != nil {
		return err
	}
	b, err := filepath.Abs(localDir)
	if err != nil {
		return err
	}
	if a == b {
		return nil
	}
	if within(b, a) || within(a, b) {
		return fmt.Errorf("fetching run %s into %s: one folder is inside the other", runID, localDir)
	}
	return copyLocal(runID, localDir)
}

// CommittedRoot is FetchRun's check of the run runID, given the names (relative to its folder)
// of the run markers and claim its folder holds: a claim is an upload going on or one that died,
// refused as not wholly stored; no marker (record.json or classification.json) at its root is no
// committed run there (a run that crashed, a folder of runs), refused as ErrNotFound.
func CommittedRoot(runID string, files []string) error {
	switch {
	case slices.Contains(files, ClaimFile):
		return fmt.Errorf("run %s isn't wholly stored: its upload is going on or died (it holds the claim %s)", runID, ClaimFile)
	case !slices.Contains(files, runfiles.RecordMarker) && !slices.Contains(files, runfiles.ClassificationMarker):
		return fmt.Errorf("%s isn't a committed run: no %s or %s at its root (a run that didn't finish, or a folder of runs): %w", runID, runfiles.RecordMarker, runfiles.ClassificationMarker, ErrNotFound)
	}
	return nil
}

// regularFile reports whether p is a regular file, never followed if it's a symlink. A path
// that isn't there, or under something that isn't a folder, is false; another error is returned.
func regularFile(p string) (bool, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return fi.Mode().IsRegular(), nil
}

// within reports whether path p is inside folder dir (both absolute and clean).
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// PutFile writes name in the folder runID, owner-only, through an os.Root on runID: a symlink
// inside it can't send the write elsewhere.
func (Local) PutFile(ctx context.Context, runID, name string, data []byte) error {
	if !SafeRel(name) {
		return fmt.Errorf("%q: a run's file is a clean relative path, inside the run", name)
	}
	root, err := os.OpenRoot(runID)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.WriteFile(filepath.FromSlash(name), data, 0o600)
}

// copyLocal copies src's folders and regular files into dst, writing through an os.Root on dst
// so a symlink already in dst can't send a write outside it.
func copyLocal(src, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return root.MkdirAll(rel, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := ReadRegular(src, rel)
		if errors.Is(err, runfiles.ErrNotRegular) {
			return nil // swapped for something else since the walk saw it
		}
		if err != nil {
			return err
		}
		return root.WriteFile(rel, b, 0o600)
	})
}

// ClaimFile is the object an upload holds in a run's folder while it writes it (gcs.GCS.PutRun):
// never a run's file, never uploaded or fetched. Its folder isn't a stored run until it's gone
// (runfiles.CommittedRuns).
const ClaimFile = runfiles.ClaimFile
