// Package refpatch reads a reference's app.patch: a unified diff, as git diff writes it, against a case's starter
// repo. Check says whether its paths stay inside the repo; Files lists what it changes, as the run records its edits.
package refpatch

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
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
	inGit, changes := false, true
	why := headerLines(b, func(line string) string {
		switch {
		case strings.HasPrefix(line, "@@ "), strings.HasPrefix(line, "GIT binary patch"), strings.HasPrefix(line, "rename from "),
			strings.HasPrefix(line, "copy from "), strings.HasPrefix(line, "new file mode "), strings.HasPrefix(line, "deleted file mode "),
			strings.HasPrefix(line, "new mode "):
			changes = true
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			if !changes {
				return "has a file section that changes nothing"
			}
			files++
			inGit, changes = true, false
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
			return check(rest[i+1:], true)
		case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "):
			if !inGit {
				return "has a file header outside a diff --git section: write it with git diff"
			}
			return check(line[4:], true)
		case strings.HasPrefix(line, "rename from "), strings.HasPrefix(line, "rename to "),
			strings.HasPrefix(line, "copy from "), strings.HasPrefix(line, "copy to "):
			_, p, _ := strings.Cut(line, " ")
			_, p, _ = strings.Cut(p, " ")
			return check(p, false)
		case strings.HasPrefix(line, "new file mode "), strings.HasPrefix(line, "new mode "),
			strings.HasPrefix(line, "old mode "), strings.HasPrefix(line, "deleted file mode "):
			if f := strings.Fields(line); len(f) < 3 || f[len(f)-1] != "100644" && f[len(f)-1] != "100755" {
				return "makes or changes something other than a plain file (" + strings.TrimSpace(line) + "): a reference's patch changes plain files only"
			}
		case strings.HasPrefix(line, "index "):
			if f := strings.Fields(line); len(f) == 3 && f[2] != "100644" && f[2] != "100755" {
				return "changes something other than a plain file (mode " + f[2] + "): a reference's patch changes plain files only"
			}
		case strings.HasPrefix(line, "@@ "):
		case !inGit:
			// Text before the first diff --git (a commit message from git format-patch) is git apply's to skip.
		case line == "":
		default:
			for _, h := range extendedHeaders {
				if strings.HasPrefix(line, h) {
					return ""
				}
			}
			if isBase85Line(line) {
				return "" // a binary hunk's data
			}
			return fmt.Sprintf("has a line git diff doesn't write between files: %q", trimForMessage(line))
		}
		return ""
	})
	if why != "" {
		return why
	}
	if !changes {
		return "has a file section that changes nothing"
	}
	if files == 0 {
		return "has no diff --git header: write it with git diff against the starter repo"
	}
	return ""
}

// headerLines calls f with each line of the patch that isn't inside a hunk, as git apply reads them: after an
// "@@ -a,b +c,d @@" line, the hunk's lines (b old and d new, context counting as both) are skipped, so a removed line
// starting "-- " or an added one starting "++ " is never read as a file header. It says why it couldn't read the
// patch: a hunk header that doesn't parse, or a hunk cut short. A hunk's "@@" line is passed to f too.
func headerLines(b []byte, f func(line string) string) string {
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), MaxBytes)
	oldLeft, newLeft := 0, 0
	// afterLine: the line before was a hunk's content line, the only place git writes "\ No newline at end of file"
	// (also after a hunk's last line); once per line, never right after the "@@" header.
	afterLine := false
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "\\") {
			if !afterLine {
				return "has a \"\\ No newline\" line that follows no hunk line"
			}
			afterLine = false
			continue
		}
		afterLine = false
		if oldLeft > 0 || newLeft > 0 {
			switch {
			case strings.HasPrefix(line, " ") || line == "":
				oldLeft--
				newLeft--
			case strings.HasPrefix(line, "-"):
				oldLeft--
			case strings.HasPrefix(line, "+"):
				newLeft--
			default:
				return "has a hunk cut short (a line that isn't context, an addition or a removal)"
			}
			afterLine = true
			if oldLeft < 0 || newLeft < 0 {
				return "has a hunk longer than its header says"
			}
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			var ok bool
			if oldLeft, newLeft, ok = hunkCounts(line); !ok {
				return fmt.Sprintf("has a hunk header it can't read: %q", line)
			}
			if why := f(line); why != "" {
				return why
			}
			continue
		}
		if why := f(line); why != "" {
			return why
		}
	}
	if err := sc.Err(); err != nil {
		return "can't be read: " + err.Error()
	}
	if oldLeft > 0 || newLeft > 0 {
		return "ends inside a hunk"
	}
	return ""
}

// hunkCounts reads "@@ -a[,b] +c[,d] @@...": the old and new line counts (1 when not given).
func hunkCounts(line string) (int, int, bool) {
	rest, ok := strings.CutPrefix(line, "@@ -")
	if !ok {
		return 0, 0, false
	}
	old, rest, ok := strings.Cut(rest, " +")
	if !ok {
		return 0, 0, false
	}
	nw, _, ok := strings.Cut(rest, " @@")
	if !ok {
		return 0, 0, false
	}
	count := func(r string) (int, bool) {
		_, n, has := strings.Cut(r, ",")
		if !has {
			return 1, true
		}
		v, err := strconv.Atoi(n)
		return v, err == nil && v >= 0
	}
	a, ok1 := count(old)
	b, ok2 := count(nw)
	return a, b, ok1 && ok2
}

// extendedHeaders are the lines git diff writes between a "diff --git" line and its first hunk; any other is refused.
var extendedHeaders = []string{"old mode ", "new mode ", "deleted file mode ", "new file mode ", "copy from ", "copy to ",
	"rename from ", "rename to ", "similarity index ", "dissimilarity index ", "index ", "--- ", "+++ ", "Binary files ",
	"GIT binary patch", "literal ", "delta "}

// File is a path the patch changes and how: "create", "modify" or "delete".
type File struct{ Path, Op string }

// Files are the paths a patch Check accepts changes, in its order: a new file "create", a deleted one "delete", a
// renamed one "delete" of its old path and "create" of its new, a copy "create" of its new, anything else "modify".
func Files(b []byte) []File {
	var out []File
	var cur *File
	headerLines(b, func(line string) string {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			rest := strings.TrimPrefix(line, "diff --git ")
			i := strings.Index(rest, " b/")
			if i < 0 {
				cur = nil
				return ""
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
		return ""
	})
	return out
}

// isBase85Line reports a binary hunk's data line: a length character (A-Z, a-z) and git's base85 alphabet.
func isBase85Line(line string) bool {
	if len(line) < 2 || !(line[0] >= 'A' && line[0] <= 'Z' || line[0] >= 'a' && line[0] <= 'z') {
		return false
	}
	for i := 1; i < len(line); i++ {
		if !strings.ContainsRune(base85, rune(line[i])) {
			return false
		}
	}
	return true
}

const base85 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz!#$%&()*+-;<=>?@^_`{|}~"

// trimForMessage cuts a line quoted in a message to 80 bytes.
func trimForMessage(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}
