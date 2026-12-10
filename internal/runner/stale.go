package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// staleConfig is where sax before the proxy took its config from its environment wrote it, every
// credential's real value in it, relative to a run folder. Its teardown removed it; a run ended
// without one (SIGKILL, a crash, the parent killed) left it: SweepStale removes it, and so does a
// run that reuses the folder (sweepRunDir).
var staleConfig = filepath.Join("proxy", "proxy.json")

// sweepRunDir removes, from a run folder about to be used, what an earlier run that ended
// without its teardown left holding real values: the proxy's config and its list of the tokens
// it passed the agent. It returns the removed files' paths relative to runDir, and an error when
// one is there and couldn't be removed.
func sweepRunDir(runDir string) ([]string, error) {
	var out []string
	var errs []error
	// (The local MCP relay's config holds a Signing credential's agent value.)
	for _, rel := range []string{staleConfig, filepath.Join("proxy", "out", "passed-tokens.json"), filepath.Join("proxy", "out", "rotated-tokens.json"),
		filepath.Join("mcp", "etc", "relay.json")} {
		removed, err := removeFile(filepath.Join(runDir, rel))
		if removed {
			out = append(out, rel)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return out, errors.Join(errs...)
}

// staleDepth is how deep under -run-dir SweepStale looks for a run folder's proxy folder: pick
// nests the deepest, <run-dir>/<study>/<prompt>/<harness>/<mode>/<i>/proxy (6), with one level
// to spare.
const staleDepth = 7

// SweepStale removes, from the run folders under root that no run is using, what a run killed
// before its teardown left holding real values: the proxy's config (proxy/proxy.json, an older
// sax's) and the local MCP relay's (mcp/etc/relay.json, a Signing credential's agent value). A run
// folder is one with the proxy's out folder (proxy/out), as deep as a selection or pick nests
// them (staleDepth); a proxy.json is removed only when it's the proxy's config (a JSON object with
// out_dir: -run-dir may hold other things). A folder whose lock (LockRunDir) another sax holds is
// a live run's and is left alone. It returns the paths it removed, and an error naming each
// folder it couldn't read and each file it couldn't remove (a missing root is none).
//
// It leaves the proxy's lists of the tokens it passed and rotated: judging a killed run again
// redacts its verdict with them (SavedRedactor), its transcripts holding those tokens. A run that
// reuses the folder removes them (sweepRunDir), and the store never uploads them. It never
// follows a symlink and doesn't descend into a run's workspace, home or snapshots (start/
// included).
func SweepStale(root string) ([]string, error) {
	var out []string
	var errs []error
	werr := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if p != root || !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			return nil
		}
		if !e.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if rel != "." && depth(rel) > staleDepth {
			return filepath.SkipDir
		}
		switch e.Name() {
		case "work", "home", "snap", "start", "mcp", ".git", "node_modules", "out":
			if p != root {
				return filepath.SkipDir
			}
		case "proxy":
			if fi, err := os.Lstat(filepath.Join(p, "out")); err != nil || !fi.IsDir() {
				return filepath.SkipDir // not a run folder's proxy
			}
			gone, err := sweepKilled(filepath.Dir(p))
			out = append(out, gone...)
			if err != nil {
				errs = append(errs, err)
			}
			return filepath.SkipDir
		}
		return nil
	})
	return out, errors.Join(append(errs, werr)...)
}

// sweepKilled removes runDir's proxy config and MCP relay config, unless a run holds the folder:
// the paths removed. A folder with neither is left as it is (not even locked).
func sweepKilled(runDir string) ([]string, error) {
	var stale []string
	if f := filepath.Join(runDir, staleConfig); isProxyConfig(f) {
		stale = append(stale, f)
	}
	if f := filepath.Join(runDir, "mcp", "etc", "relay.json"); exists(f) {
		stale = append(stale, f)
	}
	if len(stale) == 0 {
		return nil, nil
	}
	release, err := LockRunDir(runDir)
	if errors.Is(err, errRunDirBusy) {
		return nil, nil // a live run's
	}
	if err != nil {
		return nil, err
	}
	defer release()
	var out []string
	var errs []error
	for _, f := range stale {
		removed, err := removeFile(f)
		if removed {
			out = append(out, f)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return out, errors.Join(errs...)
}

// exists says whether something may be at path (a symlink included, never followed): what
// can't be checked is, so removeFile reports it.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// isProxyConfig says whether path is a run folder's proxy config: a JSON object with out_dir,
// beside the proxy's out folder.
func isProxyConfig(path string) bool {
	if fi, err := os.Lstat(filepath.Join(filepath.Dir(path), "out")); err != nil || !fi.IsDir() {
		return false
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() || fi.Size() > 16<<20 {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return true // there, and a run folder's, but unreadable: removeFile reports what it can
	}
	var c struct {
		OutDir *string `json:"out_dir"`
	}
	return json.Unmarshal(b, &c) == nil && c.OutDir != nil
}

// depth is the number of path elements in rel.
func depth(rel string) int {
	n := 1
	for _, c := range rel {
		if c == filepath.Separator {
			n++
		}
	}
	return n
}

// removeFile removes path, a regular file or a symlink (the link, never its target): whether it
// did, and an error when something is there that couldn't be checked or removed.
func removeFile(path string) (bool, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0: // the link goes, never its target
	case !fi.Mode().IsRegular():
		return false, fmt.Errorf("a stale proxy file: %s isn't a regular file", path)
	}
	if err := os.Remove(path); err != nil {
		return false, fmt.Errorf("removing a stale proxy file: %w", err)
	}
	return true, nil
}
