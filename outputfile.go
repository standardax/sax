package sax

import (
	"path"
	"strings"

	"github.com/standardax/sax/internal/bundle"
)

// ---- an outcome's output file: where it is, and whether the delivered program wrote it ----

// outcomeFile is the workspace file an outcome names by path p, read where bundle.ResolveFile finds
// it (p, else beside d's program, else the one file ending in /p); still named p in descriptions.
func (r *Record) outcomeFile(p string, d bundle.Deliverable) File {
	w := r.Workspace()
	f := w.Read(p)
	if w == nil || w.fs == nil || f.path == "" {
		return f
	}
	if at := bundle.ResolveFile(bundleFS{w.fs}, f.path, d); at != f.path {
		f.at = at
	}
	return f
}

// outputWritten reports whether this run shows d, the delivered program, wrote the file p as the
// session left it (an outcome reading it then reads the program's output, not a file the agent
// wrote itself). All of:
//   - d ran (deliverableRuns: from a complete process trace, else the shell text), and its last
//     run exited 0 (one that didn't exit by itself has no exit);
//   - d's program, a file beside it, or the last run's line names p's base name, when d's program
//     is in the workspace (a config test's record may leave it out);
//   - no edit of the file by the agent's edit tool at or after the last run started (a reference
//     script's `sax-ref wrote` aside: it records the program's own writes);
//   - nothing after the run in the same command line, nor any later top-level command, names the
//     file other than to read it (bundle.WritesFile).
func (r *Record) outputWritten(p string, d bundle.Deliverable) bool {
	runs := r.deliverableRuns(d)
	if len(runs.items) == 0 {
		return false
	}
	n := len(runs.items) - 1
	last := runs.items[n]
	if or, ok := runs.meta[n].x.(*observedRun); ok && !or.exited {
		return false
	}
	if last.ExitCode != 0 {
		return false
	}
	out := r.outcomeFile(p, d)
	at := out.readPath()
	base := path.Base(at)
	if d.File != "" {
		if src := r.outcomeFile(d.File, d); src.Exists() && !r.namesOutput(src, base, at) && !strings.Contains(last.Line, base) {
			return false
		}
	}
	if last.At > 0 && (r.r == nil || r.r.Harness.Name != "reference") {
		for _, e := range r.Edits().items {
			if e.At >= last.At && sameFile(e.Path, at) {
				return false
			}
		}
	}
	own := -1
	cmds := r.Commands().TopLevel().items
	for i, c := range cmds {
		if last.ID != 0 && c.ID == last.ID {
			own = i
			if bundle.WritesFile(d.AfterRun(c.Line), base) {
				return false
			}
		}
	}
	for i, c := range cmds {
		if i == own {
			continue
		}
		if c.At > last.At || c.At == last.At && own >= 0 && i > own {
			if bundle.WritesFile(c.Line, base) {
				return false
			}
		}
	}
	return true
}

// namesOutput reports whether the program src, or a file in its folder (its own modules, a config),
// holds base: the program writes the output file there, by name.
func (r *Record) namesOutput(src File, base, at string) bool {
	if strings.Contains(src.Text(), base) {
		return true
	}
	w := r.Workspace()
	dir := path.Dir(src.readPath())
	seen := 0
	for _, f := range w.fs.list() {
		if path.Dir(f) != dir || f == src.readPath() || f == at {
			continue
		}
		if seen++; seen > 200 {
			break
		}
		if b, ok := w.fs.read(f); ok && len(b) < 1<<20 && strings.Contains(string(b), base) {
			return true
		}
	}
	return false
}

// sameFile reports whether an edit's path (relative, or absolute as some harnesses record it) is
// the workspace file at.
func sameFile(edit, at string) bool {
	edit = path.Clean(edit)
	return edit == at || strings.HasSuffix(edit, "/"+at)
}
