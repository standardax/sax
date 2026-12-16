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
//   - the file changed during the session (a file left from the start isn't the run's);
//   - d's program, or a source file beside it, or the last run's line names p's base name, when
//     d's program is in the workspace (a config test's record may leave it out);
//   - the agent's edit tool never wrote the file (a reference script's `sax-ref wrote` aside: it
//     records the program's own writes);
//   - no command names the file other than to read it (bundle.WritesFile), before the run or
//     after it, in the run's own command line too (bundle.Deliverable.AroundRun).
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
	if w := r.Workspace(); w.start != nil {
		if was, ok := w.start.read(at); ok && string(was) == string(out.Bytes()) {
			return false
		}
	}
	base := path.Base(at)
	if d.File != "" {
		if src := r.outcomeFile(d.File, d); src.Exists() && !r.namesOutput(src, base, at) && !strings.Contains(last.Line, base) {
			return false
		}
	}
	if r.r == nil || r.r.Harness.Name != "reference" {
		for _, e := range r.Edits().items {
			if sameFile(e.Path, at) {
				return false
			}
		}
	}
	cmds := r.Commands().TopLevel().items
	own := -1
	for i, c := range cmds {
		if last.ID != 0 && c.ID == last.ID {
			own = i
		}
	}
	if own < 0 {
		// A traced run matched to no harness command: the latest command started at or before it
		// is the one that ran it.
		for i, c := range cmds {
			if c.At <= last.At {
				own = i
			}
		}
	}
	for i, c := range cmds {
		line := c.Line
		if i == own {
			line = d.AroundRun(c.Line)
		}
		if bundle.WritesFile(line, base) {
			return false
		}
	}
	return true
}

// namesOutput reports whether the program src, or a source file in its folder (its own modules),
// holds base: the program writes the output file there, by name.
func (r *Record) namesOutput(src File, base, at string) bool {
	if strings.Contains(src.Text(), base) {
		return true
	}
	w := r.Workspace()
	dir := path.Dir(src.readPath())
	seen := 0
	for _, f := range w.fs.list() {
		if path.Dir(f) != dir || f == src.readPath() || f == at || !sourceExts[path.Ext(f)] {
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

// sourceExts are the files beside a program that can hold its code (its modules): a README or the
// agent's notes naming the output file say nothing of the program.
var sourceExts = map[string]bool{".py": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".mts": true, ".go": true,
	".rb": true, ".php": true, ".java": true, ".kt": true, ".cs": true, ".rs": true, ".sh": true}

// sameFile reports whether an edit's path (relative, or absolute as some harnesses record it) is
// the workspace file at.
func sameFile(edit, at string) bool {
	edit = path.Clean(edit)
	return edit == at || strings.HasSuffix(edit, "/"+at)
}
