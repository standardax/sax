package sax

// Snapshot gaps: a run folder copied without some of the workspace's files. Run storage may keep a
// snapshot's text files only, listing what it left out in a manifest beside record.json
// (workspace.json: {"left_out": [{"path": "snap/work/out.pdf", "why": "binary"}], "left_out_more":
// N}), or a copy may hold no snapshot at all though record.json names one. A check reading files
// the copy lacks can't be decided from it: it reads not run (verdict.Assertion.Unread) and the run
// isn't graded, never failed for a file that was there, nor passed because a file isn't.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxhook"
)

// SnapshotManifest is the manifest a run folder's copy may hold beside record.json, listing the
// snapshot files it left out.
const SnapshotManifest = "workspace.json"

// The reasons a gap gives, in an Unread assertion's note.
const (
	gapMissing = "the saved run has no workspace snapshot"
	gapLeftOut = "the saved run's workspace snapshot left out files it reads"
	gapStart   = "the saved run's starting snapshot is missing, so which files are new, changed or ignored isn't known"
	// gapStartLeftOut: a change check on a file the starting snapshot left out.
	gapStartLeftOut = "the saved run's starting snapshot left out files it compares"
)

// snapGap is what a workspace's snapshot lacks: everything (all, a missing snapshot, an unreadable
// manifest, or left-out names it doesn't list), or the files and folders the manifest lists under
// the snapshot's root. start: the starting snapshot it's compared with is missing (which files are
// new, changed or git-ignored isn't known); startFiles, startDirs: what the starting snapshot left
// out, which only a change (Changed, Added, Edited, Deleted) reads.
type snapGap struct {
	all                   bool
	files                 []string // paths relative to the snapshot's root
	dirs                  []string // folders, relative to the snapshot's root: everything under them
	start                 bool
	startFiles, startDirs []string
}

func (g *snapGap) empty() bool {
	return g == nil || !g.all && !g.start && len(g.files) == 0 && len(g.dirs) == 0 && len(g.startFiles) == 0 && len(g.startDirs) == 0
}

// why is the gap's reason, for a note.
func (g *snapGap) why() string {
	switch {
	case g.all:
		return gapMissing
	case g.start:
		return gapStart
	}
	return gapLeftOut
}

// covers reports whether p (a file's path in the snapshot) may be one the snapshot lacks.
func (g *snapGap) covers(p string) bool {
	if g == nil {
		return false
	}
	if g.all {
		return true
	}
	if slices.Contains(g.files, p) {
		return true
	}
	return slices.ContainsFunc(g.dirs, func(d string) bool { return strings.HasPrefix(p, d+"/") })
}

// snapManifest is SnapshotManifest's content as sax reads it.
type snapManifest struct {
	Files []struct {
		Path string `json:"path"`
	}
	LeftOut     []leftOut
	LeftOutMore int
}

// decodeManifest decodes the manifest's bytes b (read with err): false when it can't be read,
// isn't schema 1, has no list of files, or lists fewer left-out paths than it left out, so nothing
// in the copy is known.
func decodeManifest(b []byte, err error) (snapManifest, bool) {
	var m struct {
		Schema *int `json:"schema"`
		Files  *[]struct {
			Path string `json:"path"`
		} `json:"files"`
		LeftOut     []leftOut `json:"left_out"`
		LeftOutMore int       `json:"left_out_more"`
	}
	if err != nil || json.Unmarshal(b, &m) != nil || m.Schema == nil || *m.Schema != 1 || m.Files == nil || m.LeftOutMore > 0 {
		return snapManifest{}, false
	}
	out := snapManifest{LeftOut: m.LeftOut, LeftOutMore: m.LeftOutMore}
	for _, f := range *m.Files {
		out.Files = append(out.Files, struct {
			Path string `json:"path"`
		}{f.Path})
	}
	return out, true
}

// leftOut is one entry of the manifest.
type leftOut struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

// snapshotGaps reads the run folder's gaps for the snapshots at ws and start (record.json's
// workspace and start_workspace, relative to the run folder): nil for none. Without a manifest, a
// snapshot record.json names that isn't in the folder is missing whole. With one, the files it
// lists are the copy's (a folder that isn't there held none), and the copy lacks what it left out;
// every snapshot is missing whole when the manifest can't be read, a file it lists isn't there, or
// it names more left-out paths than it lists. Left out of a snapshot by name: files (binary,
// too large, not regular), and folders (dependencies; a git object store, which no check reads,
// and the dependency folders sax's own snapshots leave out too, aren't gaps).
//
// The manifest describes the workspace and starting snapshots only: for any other (the home, start
// ""), covered is false and a folder that isn't there is missing whole.
func snapshotGaps(dir, ws, start string, covered bool) (wsGap *snapGap, startGap bool) {
	if dir == "" || ws == "" {
		return nil, false
	}
	exists := func(p string) bool {
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		st, err := os.Stat(p)
		return err == nil && st.IsDir()
	}
	if filepath.IsAbs(ws) {
		// A snapshot outside the run folder: there (the run that wrote it), or missing whole.
		if !exists(ws) {
			return &snapGap{all: true}, false
		}
		return nil, false
	}
	wsThere := exists(ws)
	startGap = start != "" && !exists(start)
	b, err := os.ReadFile(filepath.Join(dir, SnapshotManifest))
	if errors.Is(err, fs.ErrNotExist) || !covered && err == nil {
		// No manifest, or one that doesn't describe this snapshot: one record.json names that
		// isn't here is missing whole.
		if !wsThere {
			return &snapGap{all: true}, false
		}
		return gapOrNil(&snapGap{start: startGap}), startGap
	}
	m, ok := decodeManifest(b, err)
	if !ok {
		return &snapGap{all: true}, true
	}
	// With a manifest that lists its files, a folder that isn't here held no file (a copy keeps
	// no empty folder), and every file it lists must be here: one that isn't makes the copy
	// incomplete.
	startGap = false
	for _, f := range m.Files {
		p := path.Clean(f.Path)
		_, inWS := relUnder(p, ws)
		_, inStart := relUnder(p, start)
		if !inWS && !inStart {
			return &snapGap{all: true}, true // a file of no snapshot sax reads: not a manifest it understands
		}
		if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); err != nil || st.IsDir() {
			return &snapGap{all: true}, true
		}
	}
	g := &snapGap{start: startGap}
	for _, e := range m.LeftOut {
		p := path.Clean(e.Path)
		rel, inWS := relUnder(p, ws)
		relStart, inStart := relUnder(p, start)
		if !inWS && !inStart {
			return &snapGap{all: true}, true // left out of no snapshot sax knows: fail closed
		}
		base := path.Base(p)
		if slices.Contains(strings.Split(p, "/"), ".git") {
			continue // a git directory: never listed (dirFS.list), never read by a check
		}
		switch e.Why {
		case "git_objects":
			continue
		case "dependency":
			if slices.Contains(runner.DependencyDirs, base) {
				continue // sax's own snapshots leave it out too: no check ever read it
			}
		case "binary", "too_large", "not_regular":
		default: // a reason sax doesn't know (past a cap, a name not written down): any file
			return &snapGap{all: true}, true
		}
		if inStart {
			if e.Why == "dependency" {
				g.startDirs = append(g.startDirs, relStart)
			} else {
				g.startFiles = append(g.startFiles, relStart)
			}
			continue
		}
		if e.Why == "dependency" {
			g.dirs = append(g.dirs, rel)
		} else {
			g.files = append(g.files, rel)
		}
	}
	return gapOrNil(g), startGap
}

func gapOrNil(g *snapGap) *snapGap {
	if g.empty() {
		return nil
	}
	return g
}

// relUnder is p relative to root, and whether it's under it.
func relUnder(p, root string) (string, bool) {
	if root == "" {
		return "", false
	}
	root = strings.TrimSuffix(path.Clean(filepath.ToSlash(root)), "/")
	rel, ok := strings.CutPrefix(p, root+"/")
	return rel, ok && rel != ""
}

// ghost is a file or folder a snapshot left out that a file set may hold: its path relative to the
// snapshot's root.
type ghost struct {
	path string
	dir  bool
}

// setGap is what a file set may hold that its snapshot lacks: any file (all), or the ghosts its
// path filters kept, git-ignored ones apart (hidden) until IncludeIgnored. noTrust: even a count
// that holds isn't trusted (the starting snapshot is incomplete, or the set holds deleted files,
// which a left-out file looks like).
type setGap struct {
	why            string
	all, noTrust   bool
	ghosts, hidden []ghost
	// starts are what the starting snapshot left out that the set may hold: a gap only once the
	// set reads changes (changes).
	starts []ghost
}

// active reports whether the set may hold a file its snapshot lacks.
func (g *setGap) active() bool { return g != nil && (g.all || len(g.ghosts) > 0) }

// filter is g with only the ghosts keep keeps (all of them when keep is nil: a filter that reads
// content, which a ghost doesn't have to read).
func (g *setGap) filter(keep func(ghost) bool) *setGap {
	if g == nil {
		return nil
	}
	out := *g
	if keep != nil {
		out.ghosts, out.hidden = nil, nil
		for _, x := range g.ghosts {
			if keep(x) {
				out.ghosts = append(out.ghosts, x)
			}
		}
		for _, x := range g.hidden {
			if keep(x) {
				out.hidden = append(out.hidden, x)
			}
		}
		out.starts = nil
		for _, x := range g.starts {
			if keep(x) {
				out.starts = append(out.starts, x)
			}
		}
	}
	return &out
}

// changes is g for a set that reads changes since the start (Changed, Added, Edited, Deleted): the
// starting snapshot's left-out files it may hold join the gap, and nothing is trusted.
func (g *setGap) changes() *setGap {
	if g == nil {
		return nil
	}
	out := *g
	out.ghosts = append(append([]ghost(nil), g.ghosts...), g.starts...)
	out.starts = nil
	if out.active() {
		out.noTrust = true
		if len(g.starts) > 0 && out.why == gapLeftOut {
			out.why = gapStartLeftOut
		}
	}
	return &out
}

// union is g and o together, for Or.
func (g *setGap) union(o *setGap) *setGap {
	switch {
	case g == nil:
		return o
	case o == nil:
		return g
	}
	out := &setGap{why: cmpOr(g.why, o.why), all: g.all || o.all, noTrust: g.noTrust || o.noTrust}
	out.ghosts = append(append([]ghost(nil), g.ghosts...), o.ghosts...)
	out.hidden = append(append([]ghost(nil), g.hidden...), o.hidden...)
	out.starts = append(append([]ghost(nil), g.starts...), o.starts...)
	return out
}

// untrusted is g with noTrust, when it's active.
func (g *setGap) untrusted() *setGap {
	if !g.active() {
		return g
	}
	out := *g
	out.noTrust = true
	return &out
}

// withHidden is g with its git-ignored ghosts shown, for IncludeIgnored.
func (g *setGap) withHidden() *setGap {
	if g == nil {
		return nil
	}
	out := *g
	out.ghosts = append(append([]ghost(nil), g.ghosts...), g.hidden...)
	out.hidden = nil
	return &out
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// fileSetGap is the gap of a file set of w that pathKeep keeps by path (nil: every path; for a
// folder, whether a file under it may be kept): nil when w's snapshot lacks nothing.
func (w *Workspace) fileSetGap(pathKeep func(p string, dir bool) bool) *setGap {
	g := w.gap
	if g.empty() {
		return nil
	}
	out := &setGap{why: g.why(), all: g.all || g.start, noTrust: g.all || g.start}
	if out.all {
		return out
	}
	gi := w.ignore()
	add := func(x ghost) {
		if pathKeep != nil && !pathKeep(x.path, x.dir) {
			return
		}
		p := x.path
		if x.dir {
			p += "/"
		}
		if gi.ignored(p) {
			out.hidden = append(out.hidden, x)
		} else {
			out.ghosts = append(out.ghosts, x)
		}
	}
	for _, f := range g.files {
		add(ghost{path: f})
	}
	for _, d := range g.dirs {
		add(ghost{path: d, dir: true})
	}
	for _, f := range g.startFiles {
		if pathKeep == nil || pathKeep(f, false) {
			out.starts = append(out.starts, ghost{path: f})
		}
	}
	for _, d := range g.startDirs {
		if pathKeep == nil || pathKeep(d, true) {
			out.starts = append(out.starts, ghost{path: d, dir: true})
		}
	}
	return out
}

// globUnder reports whether glob g may match a file under folder dir: each of dir's segments is
// matched by g's in turn, or by a "**", and g goes on past them.
func globUnder(g, dir string) bool {
	gs, ds := strings.Split(strings.TrimPrefix(g, "./"), "/"), strings.Split(dir, "/")
	for i, d := range ds {
		if i >= len(gs) {
			return false
		}
		if strings.Contains(gs[i], "**") || strings.ContainsAny(gs[i], "{") {
			return true // any depth, or alternatives: may match
		}
		if ok, err := path.Match(gs[i], d); err != nil || !ok {
			return err != nil // a pattern that doesn't parse: fail closed
		}
	}
	return len(gs) > len(ds)
}

// globCovers reports whether glob g matches every file under folder dir: dir's segments matched
// in turn, then a final "**" ("node_modules/**", "**/node_modules/**", "**").
func globCovers(g, dir string) bool {
	g = strings.TrimPrefix(g, "./")
	if g == "**" {
		return true
	}
	head, ok := strings.CutSuffix(g, "/**")
	return ok && globMatch(head, dir)
}

// The hooks config suites' outcomes read gaps through (internal/saxhook).
func init() {
	saxhook.FileGap = func(f any) string { return hookArg[File](f, "FileGap").gapWhy() }
	saxhook.WorkspaceGap = func(r any) string {
		if g := hookArg[*Record](r, "WorkspaceGap").Workspace().gap; !g.empty() {
			return g.why()
		}
		return ""
	}
	saxhook.Unread = func(a any, why string) any {
		x := hookArg[Assertion](a, "Unread")
		x.eval = func(*Record) outcome { return outcome{undecided: true, gap: why} }
		x.judged = false
		return x
	}
}
