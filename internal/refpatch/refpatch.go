// Package refpatch reads a reference's app.patch: a unified diff, as git diff writes it, against a case's starter
// repo. Check says whether its paths stay inside the repo; Files lists what it changes, as the run records its edits.
package refpatch

import (
	"bufio"
	"bytes"
	"fmt"
	"strings"

	"github.com/standardax/sax/saxasset"
)

// MaxBytes caps a reference's app.patch.
const MaxBytes = 1 << 20

// Check says why a reference's app.patch (a unified diff against the starter repo, as git diff writes it) can't
// be applied safely, "" when it can: every path its headers name must be a plain relative path inside the repo (no
// "..", ".git", backslash or control character: saxasset.CheckPath), "/dev/null" aside; it may not make or change a
// symbolic link (mode 120000) or a submodule (160000); and it must change something. git apply refuses paths outside
// the work tree too: this is the load's own check, before anything runs.
func Check(b []byte) string {
	if len(b) > MaxBytes {
		return fmt.Sprintf("is over %d KiB", MaxBytes>>10)
	}
	if bytes.IndexByte(b, 0) >= 0 {
		return "holds a NUL byte (git writes even a binary hunk as text)"
	}
	files := 0
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), MaxBytes)
	pathOf := func(s string) (string, string) {
		s = strings.TrimSpace(s)
		if i := strings.IndexByte(s, '\t'); i >= 0 {
			s = s[:i] // a timestamp after a tab
		}
		if strings.HasPrefix(s, `"`) {
			// git quotes a path with unusual characters, and unquotes octal escapes in it: refused, never read
			// differently from git.
			return "", "names a quoted path (one with unusual characters): name plain paths"
		}
		return s, ""
	}
	check := func(raw string, prefixed bool) string {
		p, why := pathOf(raw)
		if why != "" {
			return why
		}
		if p == "/dev/null" {
			return ""
		}
		if prefixed {
			if !strings.HasPrefix(p, "a/") && !strings.HasPrefix(p, "b/") {
				return fmt.Sprintf("names %q without git's a/ or b/ prefix (write it with git diff)", p)
			}
			p = p[2:]
		}
		if why := saxasset.CheckPath(p); why != "" {
			return fmt.Sprintf("names %q: %s", p, why)
		}
		return ""
	}
	inGit := false
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			files++
			inGit = true
			rest := strings.TrimPrefix(line, "diff --git ")
			if strings.Contains(rest, `"`) {
				return "names a quoted path (one with unusual characters): name plain paths"
			}
			// "a/P b/P": split at " b/" (a path holding " b/" itself is refused as ambiguous).
			if strings.Count(rest, " b/") != 1 {
				return fmt.Sprintf("has a diff --git line it can't split: %q", rest)
			}
			i := strings.Index(rest, " b/")
			if why := check(rest[:i], true); why != "" {
				return why
			}
			if why := check(rest[i+1:], true); why != "" {
				return why
			}
		case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "):
			if !inGit {
				return "has a file header outside a diff --git section: write it with git diff"
			}
			if why := check(line[4:], true); why != "" {
				return why
			}
		case strings.HasPrefix(line, "rename from "), strings.HasPrefix(line, "rename to "),
			strings.HasPrefix(line, "copy from "), strings.HasPrefix(line, "copy to "):
			_, p, _ := strings.Cut(line, " ")
			_, p, _ = strings.Cut(p, " ")
			if why := check(p, false); why != "" {
				return why
			}
		case strings.HasPrefix(line, "new file mode "), strings.HasPrefix(line, "new mode "),
			strings.HasPrefix(line, "old mode "), strings.HasPrefix(line, "deleted file mode "):
			if f := strings.Fields(line); len(f) < 3 || f[len(f)-1] != "100644" && f[len(f)-1] != "100755" {
				return "makes or changes something other than a plain file (" + strings.TrimSpace(line) + "): a reference's patch changes plain files only"
			}
		case strings.HasPrefix(line, "index "):
			if f := strings.Fields(line); len(f) == 3 && f[2] != "100644" && f[2] != "100755" {
				return "changes something other than a plain file (mode " + f[2] + "): a reference's patch changes plain files only"
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "can't be read: " + err.Error()
	}
	if files == 0 {
		return "has no diff --git header: write it with git diff against the starter repo"
	}
	return ""
}

// File is a path the patch changes and how: "create", "modify" or "delete".
type File struct{ Path, Op string }

// Files are the paths a patch Check accepts changes, in its order: a new file "create", a deleted one "delete", a
// renamed one "delete" of its old path and "create" of its new, a copy "create" of its new, anything else "modify".
func Files(b []byte) []File {
	var out []File
	var cur *File
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), MaxBytes)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			rest := strings.TrimPrefix(line, "diff --git ")
			i := strings.Index(rest, " b/")
			if i < 0 {
				cur = nil
				continue
			}
			out = append(out, File{Path: strings.TrimPrefix(rest[i+1:], "b/"), Op: "modify"})
			cur = &out[len(out)-1]
		case cur == nil:
		case strings.HasPrefix(line, "new file mode "):
			cur.Op = "create"
		case strings.HasPrefix(line, "deleted file mode "):
			cur.Op = "delete"
		case strings.HasPrefix(line, "copy from "):
			cur.Op = "create" // the copy's destination, the diff --git line's b/ path
		case strings.HasPrefix(line, "rename from "):
			out = append(out[:len(out)-1], File{Path: strings.TrimPrefix(line, "rename from "), Op: "delete"}, File{Path: cur.Path, Op: "create"})
			cur = &out[len(out)-1]
		}
	}
	return out
}
