package bundle

import (
	"path"
	"strings"
)

// The output file's lookup (ResolveFile): how far it looks for a file an agent wrote in a folder
// of its own (an app it made in app/) rather than at the workspace's root.
const (
	resolveMaxFiles = 20000 // workspace files read for the lookup at most
	resolveMaxDepth = 6     // folders deep
)

// resolveSkip are folders the lookup never looks in: dependencies, caches and build output.
var resolveSkip = set("node_modules", ".git", ".venv", "venv", "__pycache__", ".next", "dist", "build", "target",
	"vendor", ".cache", ".npm", ".tox", "site-packages")

// ResolveFile is where a workspace file a task names by a relative path (an outcome's
// {"file": "result.json"}, d.OutputFile) is: p itself when it's there; else, when it isn't, p in
// the folder of d.File when exactly one workspace file is d.File (the program the agent made in
// app/ wrote app/result.json); else the one workspace file whose path ends in /p. Folders of
// dependencies, caches and build output (resolveSkip), files deeper than resolveMaxDepth folders,
// and files past the first resolveMaxFiles aren't looked at. p (which isn't there) when none or
// several match. p is cleaned first; a path with .. or an absolute one is returned as it is.
func ResolveFile(fs FS, p string, d Deliverable) string {
	clean := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(p, "./")), "/")
	if fs == nil || clean == "" || clean == "." || strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
		return p
	}
	if _, ok := fs.Read(clean); ok {
		return clean
	}
	var files []string
	for i, f := range fs.List() {
		if i >= resolveMaxFiles {
			break
		}
		segs := strings.Split(f, "/")
		if len(segs)-1 > resolveMaxDepth || skipped(segs[:len(segs)-1]) {
			continue
		}
		files = append(files, f)
	}
	if prog := strings.TrimPrefix(d.File, "./"); prog != "" {
		var dirs []string
		for _, f := range files {
			if f == prog || strings.HasSuffix(f, "/"+prog) {
				dirs = append(dirs, path.Dir(f))
			}
		}
		if len(dirs) == 1 && dirs[0] != "." {
			if c := path.Join(dirs[0], clean); hasFile(fs, c) {
				return c
			}
		}
	}
	match := ""
	for _, f := range files {
		if strings.HasSuffix(f, "/"+clean) {
			if match != "" {
				return clean
			}
			match = f
		}
	}
	if match != "" {
		return match
	}
	return clean
}

func skipped(dirs []string) bool {
	for _, s := range dirs {
		if resolveSkip[s] {
			return true
		}
	}
	return false
}

func hasFile(fs FS, p string) bool {
	_, ok := fs.Read(p)
	return ok
}

// readers are programs that only read the files they name (WritesFile): a later command of these
// naming the output file doesn't rewrite it. sed counts only without -i.
var readers = set("cat", "head", "tail", "jq", "less", "more", "grep", "egrep", "fgrep", "rg", "wc", "ls", "stat", "file",
	"diff", "test", "[", "[[", "sed", "awk", "sha256sum", "sha1sum", "md5sum", "shasum", "cut", "sort", "uniq", "tr",
	"bat", "xxd", "od", "hexdump", "git", "echo", "printf", "realpath", "readlink", "du", "nl", "column", "yq")

// writeMarkers are what inline code (python -c, node -e) that writes a file shows: an open for
// writing, a write call or a dump.
var writeMarkers = []string{"'w'", `"w"`, "'a'", `"a"`, "'w+'", `"w+"`, "'wb'", `"wb"`, "write", "dump", "Write", "save",
	"rename", "copy", "move", "unlink", "remove", ">"}

// WritesFile reports whether a command line may write the file named base (a base name or a
// relative path): it names it anywhere (a redirection's target, a here-document's body with a
// write marker, any program's arguments) other than as an argument of a program that only reads
// (readers, sed without -i, python -m json.tool, and inline python or node code that names it with
// no write marker), counted by occurrences, shells' -c scripts read the same way. A here-document's
// body (python - <<'EOF' ...) that names it with no write marker anywhere in it reads it.
// Output-only redirections to other targets (2>&1, 2>/dev/null) don't count. Conservative: a
// line it can't read counts.
func WritesFile(line, base string) bool {
	if base == "" || !strings.Contains(line, base) {
		return false
	}
	bodies := 0
	for _, b := range heredocBodies(line) {
		if !strings.Contains(b, base) {
			continue
		}
		if hasWriteMarker(b) {
			return true
		}
		bodies += strings.Count(b, base)
	}
	return strings.Count(line, base) > bodies+readOccurrences(line, base, 0)
}

// hasWriteMarker reports whether code shows a write (writeMarkers).
func hasWriteMarker(code string) bool {
	for _, m := range writeMarkers {
		if strings.Contains(code, m) {
			return true
		}
	}
	return false
}

// heredocBodies are the bodies of a command line's here-documents whose closing line is there,
// read as raw text (dropHeredocs' reading).
func heredocBodies(script string) []string {
	if !strings.Contains(script, "<<") {
		return nil
	}
	lines := strings.Split(script, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		j := i + 1
		for _, m := range heredocOp.FindAllStringSubmatchIndex(lines[i], -1) {
			dash, word := lines[i][m[4]:m[5]] == "-", lines[i][m[6]:m[7]]
			k := closingLine(lines, j, word, dash)
			if k < 0 {
				break
			}
			out = append(out, strings.Join(lines[j:k], "\n"))
			j = k + 1
		}
		if j > i+1 {
			i = j - 1
		}
	}
	return out
}

// readOccurrences counts the occurrences of base in script's words that a reading program holds.
func readOccurrences(script, base string, depth int) int {
	n := 0
	for _, c := range splitShell(script) {
		words := unwrap(c.words)
		if len(words) == 0 {
			continue
		}
		if s, kind := shellScript(words); kind == shellRunsScript {
			if depth < shellDepth && strings.Count(s, base) > 0 {
				// The script's own occurrences are read there; anything else in the command
				// (a redirection's target was dropped by splitShell) isn't a read.
				n += readOccurrences(s, base, depth+1)
			}
			continue
		}
		if !readsOnly(words, base) {
			continue
		}
		for _, w := range words {
			n += strings.Count(w, base)
		}
	}
	return n
}

// readsOnly reports whether a simple command, its wrappers removed, only reads what it names.
func readsOnly(words []string, base string) bool {
	prog := path.Base(words[0])
	if readers[prog] {
		if prog == "sed" {
			for _, w := range words[1:] {
				if strings.HasPrefix(w, "-i") || w == "--in-place" || strings.HasPrefix(w, "--in-place=") {
					return false
				}
			}
		}
		if prog == "git" { // git status, diff, log, show read; checkout, restore and the like write
			return len(words) > 1 && set("status", "diff", "log", "show", "ls-files")[words[1]]
		}
		return true
	}
	if strings.HasPrefix(prog, "python") || prog == "node" || prog == "nodejs" || prog == "bun" || prog == "deno" {
		for i, w := range words[1:] {
			if w == "-m" && i+2 < len(words) && words[i+2] == "json.tool" {
				return true
			}
			if (w == "-c" || w == "-e" || w == "-p" || w == "--eval" || w == "--print") && i+2 < len(words) {
				code := words[i+2]
				return !hasWriteMarker(code) && strings.Contains(code, base)
			}
		}
	}
	return false
}

// AfterRun is what a command line that ran d does after its run: the rest of the last physical
// line that runs d (Runs), from the separator after its run (;, &&, ||, | or &), and every line
// after it, here-documents' bodies included; "" when the line ends with the run. The whole line
// when no physical line of it is a run of d by itself (the run sits inside a shell's quoted -c
// script, for one): what follows can't be told apart, so all of it counts.
func (d Deliverable) AfterRun(line string) string {
	lines := strings.Split(line, "\n")
	last := -1
	for i, l := range lines {
		if d.Runs(l) {
			last = i
		}
	}
	if last < 0 {
		return line
	}
	rest := lines[last]
	name := d.File
	if d.Run != "" {
		name = d.Run
	}
	if name != "" {
		if i := strings.LastIndex(rest, path.Base(strings.TrimPrefix(name, "./"))); i >= 0 {
			rest = rest[i:]
		}
	}
	if i := strings.IndexAny(rest, ";&|"); i >= 0 {
		rest = rest[i:]
	} else {
		rest = ""
	}
	return strings.Join(append([]string{rest}, lines[last+1:]...), "\n")
}
