package sax

// The evidence bundle's workspace parts: the workspace changes shared by every rubric, and each
// rubric's files (bundle.go has the rest).

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/sandbox"
)

// workspaceDiff is the workspace's changes against its start, within limit bytes: first every
// changed file (its state and line counts), then a unified diff of the text files, each up to
// diffFileMax, in path order, as many as fit in limit, naming the ones left out. Git-ignored files are
// listed, and diffed only when small. Contents are redacted before they're compared or measured.
func workspaceDiff(r *Record, limit int) string {
	ws := r.Workspace()
	var start wsFS = newMemFS(nil)
	if ws.start != nil {
		start = ws.start
	}
	paths := map[string]bool{}
	for _, p := range start.list() {
		paths[p] = true
	}
	for _, p := range ws.fs.list() {
		paths[p] = true
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	ign := ws.ignore()
	var list strings.Builder
	type hunk struct{ path, text string }
	var hunks []hunk
	shownIgnored := 0
	changed := 0
	for _, p := range sorted {
		before, inStart := start.read(p)
		after, inEnd := ws.fs.read(p)
		if inStart && inEnd && bytes.Equal(before, after) {
			continue
		}
		before, after = r.redactBytes(before), r.redactBytes(after)
		if inStart && inEnd && bytes.Equal(before, after) {
			continue // only a real value changed: the saved run's redacted files are the same
		}
		changed++
		state := "changed"
		switch {
		case !inStart:
			state = "added"
		case !inEnd:
			state = "deleted"
		}
		name := r.lblName(p)
		ignored := ign != nil && ign.ignored(p)
		switch {
		case ignored && (len(before) > diffIgnoredMax || len(after) > diffIgnoredMax || shownIgnored >= diffIgnoredShow):
			fmt.Fprintf(&list, "%s (%s, git-ignored, not shown)\n", name, state)
		case !isText(before) || !isText(after):
			fmt.Fprintf(&list, "%s (%s, binary, %d bytes)\n", name, state, max(len(before), len(after)))
		case len(before) > diffFileMax || len(after) > diffFileMax:
			fmt.Fprintf(&list, "%s (%s, large: %d bytes before, %d after; not shown)\n", name, state, len(before), len(after))
		default:
			if ignored {
				shownIgnored++
			}
			ops := diffLines(splitLines(string(before)), splitLines(string(after)))
			plus, minus := 0, 0
			for _, o := range ops {
				switch o.kind {
				case '+':
					plus++
				case '-':
					minus++
				}
			}
			extra := ""
			if ignored {
				extra = ", git-ignored"
			}
			fmt.Fprintf(&list, "%s (%s%s, +%d -%d)\n", name, state, extra, plus, minus)
			hunks = append(hunks, hunk{p, unifiedDiffOps(name, ops, inStart, inEnd)})
		}
	}
	if changed == 0 {
		return "(no changes)\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d files changed:\n", changed)
	b.WriteString(indent(clip(list.String(), limit/2)))
	b.WriteString("\n\nThe diff of the text files, in path order:\n")
	var left []string
	for _, h := range hunks {
		text := indent(h.text) + "\n"
		if b.Len()+len(text) > limit-500 {
			left = append(left, r.lbl(h.path))
			continue
		}
		b.WriteString(text)
	}
	if len(hunks) == 0 {
		b.WriteString("(none)\n")
	}
	// A file's diff, or files of the list, left out to fit: the section is cut. (Large, binary and
	// big git-ignored files named only are per-item caps, which don't count.)
	var cut []string
	if len(left) == 1 {
		cut = append(cut, "1 file's diff left out")
	} else if len(left) > 1 {
		cut = append(cut, fmt.Sprintf("%d files' diffs left out", len(left)))
	}
	if len(list.String()) > limit/2 {
		cut = append(cut, "the file list cut")
	}
	if len(cut) > 0 {
		r.cutSection("workspace", strings.Join(cut, ", "))
	}
	if len(left) > 0 {
		fmt.Fprintf(&b, "(the diff of %d files isn't shown, over the section's limit: %s)\n", len(left), clip(strings.Join(left, ", "), 400))
	}
	return b.String()
}
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	text string
}

// diffLines is a line diff by longest common subsequence, after trimming the common prefix and
// suffix. Too large a table falls back to replacing the middle whole.
func diffLines(a, b []string) []diffOp {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	var ops []diffOp
	for _, l := range a[:pre] {
		ops = append(ops, diffOp{' ', l})
	}
	am, bm := a[pre:len(a)-suf], b[pre:len(b)-suf]
	n, m := len(am), len(bm)
	if n*m > diffLinesMax {
		for _, l := range am {
			ops = append(ops, diffOp{'-', l})
		}
		for _, l := range bm {
			ops = append(ops, diffOp{'+', l})
		}
	} else {
		w := m + 1
		t := make([]int32, (n+1)*w)
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if am[i] == bm[j] {
					t[i*w+j] = t[(i+1)*w+j+1] + 1
				} else if t[(i+1)*w+j] >= t[i*w+j+1] {
					t[i*w+j] = t[(i+1)*w+j]
				} else {
					t[i*w+j] = t[i*w+j+1]
				}
			}
		}
		i, j := 0, 0
		for i < n && j < m {
			switch {
			case am[i] == bm[j]:
				ops = append(ops, diffOp{' ', am[i]})
				i++
				j++
			case t[(i+1)*w+j] >= t[i*w+j+1]:
				ops = append(ops, diffOp{'-', am[i]})
				i++
			default:
				ops = append(ops, diffOp{'+', bm[j]})
				j++
			}
		}
		for ; i < n; i++ {
			ops = append(ops, diffOp{'-', am[i]})
		}
		for ; j < m; j++ {
			ops = append(ops, diffOp{'+', bm[j]})
		}
	}
	for _, l := range a[len(a)-suf:] {
		ops = append(ops, diffOp{' ', l})
	}
	return ops
}

// unifiedDiff renders one file's diff with three lines of context.
func unifiedDiff(path, before, after string, inStart, inEnd bool) string {
	return unifiedDiffOps(path, diffLines(splitLines(before), splitLines(after)), inStart, inEnd)
}

// unifiedDiffOps renders a file's diff ops with three lines of context; path is shown as given.
func unifiedDiffOps(path string, ops []diffOp, inStart, inEnd bool) string {
	const ctx = 3
	var b strings.Builder
	from, to := "a/"+path, "b/"+path
	if !inStart {
		from = "/dev/null"
	}
	if !inEnd {
		to = "/dev/null"
	}
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", from, to)
	// Line numbers before each op.
	aAt := make([]int, len(ops)+1)
	bAt := make([]int, len(ops)+1)
	for i, o := range ops {
		aAt[i+1], bAt[i+1] = aAt[i], bAt[i]
		if o.kind != '+' {
			aAt[i+1]++
		}
		if o.kind != '-' {
			bAt[i+1]++
		}
	}
	i := 0
	for i < len(ops) {
		for i < len(ops) && ops[i].kind == ' ' {
			i++
		}
		if i == len(ops) {
			break
		}
		start := max(0, i-ctx)
		end := i
		for {
			for end < len(ops) && ops[end].kind != ' ' {
				end++
			}
			next := end
			for next < len(ops) && ops[next].kind == ' ' {
				next++
			}
			if next < len(ops) && next-end <= 2*ctx {
				end = next
				continue
			}
			end = min(len(ops), end+ctx)
			break
		}
		aLen, bLen := aAt[end]-aAt[start], bAt[end]-bAt[start]
		aStart, bStart := aAt[start]+1, bAt[start]+1
		if aLen == 0 {
			aStart--
		}
		if bLen == 0 {
			bStart--
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", aStart, aLen, bStart, bLen)
		for _, o := range ops[start:end] {
			b.WriteByte(o.kind)
			b.WriteString(o.text)
			if !strings.HasSuffix(o.text, "\n") {
				b.WriteString("\n\\ No newline at end of file\n")
			}
		}
		i = end
	}
	return b.String()
}

// urlRE finds URLs in a rubric, which name no workspace file.
var urlRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://\S+`)

// pathTokenRE finds what may be a path in a rubric: a word of path characters.
var pathTokenRE = regexp.MustCompile(`[A-Za-z0-9_@.+~\-/\[\]]+`)

// rubricPaths are the words of a rubric that may name a file: ones with a slash or an extension,
// trimmed of punctuation and a leading ./ or /, in order, once each. URLs are left out.
func rubricPaths(rubric string) []string {
	var out []string
	seen := map[string]bool{}
	for _, tok := range pathTokenRE.FindAllString(urlRE.ReplaceAllString(rubric, " "), -1) {
		tok = strings.TrimRight(strings.TrimPrefix(tok, "["), ".,:;!?]/")
		tok = strings.TrimLeft(strings.TrimPrefix(tok, "./"), "/")
		ext := strings.LastIndexByte(tok, '.')
		if tok == "" || (!strings.Contains(tok, "/") && (ext < 0 || ext == len(tok)-1)) || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

// rubricFiles is the section a rubric adds to the shared bundle: the final content, with line
// numbers, of the workspace files it names (a path or the end of one: src/main.tsx names
// apps/web/src/main.tsx; a word that matches no file, such as a URL's path, names nothing), then
// of small changed files, shown with every rubric (named files come first, so they're never
// crowded out; the changed ones serve rubrics that name none). A name matching many files shows the
// shallowest few, git-ignored ones only when named exactly. Within filesMax, each file within
// fileMax; binary files are named only, and a file that can't be read says so. Contents are
// redacted before they're numbered or cut. "" when there's nothing to show.
func rubricFiles(r *Record, rubric string) string {
	s, _ := rubricFilesCut(r, rubric)
	return s
}

// rubricFilesCut is rubricFiles and what it cut to fit ("" for nothing): files left out over the
// section's limit, a file too large to show, cut by lines, unreadable or binary (named only), a
// name's further matches. It's the
// rubric's own, never the record's: rubrics sharing a record don't share it.
func rubricFilesCut(r *Record, rubric string) (string, string) {
	ws := r.Workspace()
	if ws == nil || ws.fs == nil {
		return "", ""
	}
	var cuts []string
	files := ws.fs.list()
	ign := ws.ignore()
	type shown struct{ path, why string }
	var show []shown
	have := map[string]bool{}
	pick := func(p, why string) {
		if !have[p] {
			have[p] = true
			show = append(show, shown{p, why})
		}
	}
	for _, tok := range rubricPaths(rubric) {
		var exact string
		var matches []string
		for _, p := range files {
			switch {
			case p == tok:
				exact = p
			case strings.HasSuffix(p, "/"+tok) && (ign == nil || !ign.ignored(p)):
				matches = append(matches, p)
			}
		}
		if exact != "" {
			pick(exact, "the rubric names it")
			continue
		}
		sort.SliceStable(matches, func(i, j int) bool {
			return strings.Count(matches[i], "/") < strings.Count(matches[j], "/")
		})
		why := "the rubric names " + tok
		if len(matches) > nameMatchesMax {
			cuts = append(cuts, fmt.Sprintf("%d files ending with %s not shown", len(matches)-nameMatchesMax, r.lbl(tok)))
			why += fmt.Sprintf("; %d other files end with it", len(matches)-nameMatchesMax)
			matches = matches[:nameMatchesMax]
		}
		for _, p := range matches {
			pick(p, why)
		}
	}
	for _, c := range r.smallChanges() {
		pick(c.path, c.state)
	}
	if len(show) == 0 {
		return "", strings.Join(cuts, "; ")
	}
	var b strings.Builder
	b.WriteString("\n# Files for this rubric [files]: final content, with line numbers\n<files>\n")
	var left []string
	for _, f := range show {
		attrs := fmt.Sprintf("path=%s why=%s", attrQuote(clipLine(r.nameText(f.path), bundleFieldMax)), attrQuote(clipLine(r.redactText(f.why), bundleFieldMax)))
		var entry string
		content, err := ws.fs.readMax(f.path, fileReadMax)
		switch {
		case err != nil && errors.Is(err, sandbox.ErrTooLarge):
			entry = fmt.Sprintf("<file %s>(over %d bytes, too large to show)</file>\n", attrs, fileReadMax)
			cuts = append(cuts, r.lbl(f.path)+" too large to show")
		case err != nil:
			entry = fmt.Sprintf("<file %s>(unreadable)</file>\n", attrs)
			cuts = append(cuts, r.lbl(f.path)+" unreadable")
		default:
			content = r.redactBytes(content)
			if !isText(content) {
				entry = fmt.Sprintf("<file %s>(%d bytes, binary)</file>\n", attrs, len(content))
				cuts = append(cuts, r.lbl(f.path)+" binary, named only")
			} else {
				// The content can't close its block: "</file" in it is escaped, as llm.Enclose does.
				entry = fmt.Sprintf("<file %s>\n%s</file>\n", attrs, llm.EscapeClose(numberLines(string(content), fileMax), "file"))
				if len(content) > fileMax {
					cuts = append(cuts, r.lbl(f.path)+" cut by lines")
				}
			}
		}
		if b.Len()+len(entry) > filesMax {
			left = append(left, r.lbl(f.path))
			continue
		}
		b.WriteString(entry)
	}
	if len(left) > 0 {
		cuts = append(cuts, fmt.Sprintf("%d files left out over the section's limit", len(left)))
		names := left
		if len(names) > 10 {
			names = append(names[:10:10], fmt.Sprintf("and %d more", len(left)-10))
		}
		fmt.Fprintf(&b, "(not shown, over the section's limit: %s)\n", clipLine(strings.Join(names, ", "), 400))
	}
	b.WriteString("</files>\n")
	return r.backstop(b.String()), strings.Join(cuts, "; ")
}

// fileReadMax is the most of a file rubricFiles reads: it shows fileMax of it.
const fileReadMax = fileMax * 4

// attrQuote is s quoted for an attribute of the files section: Go-quoted, with <, > and &
// escaped as in HTML, so a file name can't look like markup.
func attrQuote(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(strconv.Quote(s))
}

// smallChange is a text file the run added or changed, no larger than smallChangedMax.
type smallChange struct{ path, state string }

// smallChanges are the record's small changed files, not git-ignored, in path order, found once.
// They're measured and compared redacted, as the saved run's snapshots are.
func (r *Record) smallChanges() []smallChange {
	r.changesOnce.Do(func() {
		ws := r.Workspace()
		var start wsFS = newMemFS(nil)
		if ws.start != nil {
			start = ws.start
		}
		ign := ws.ignore()
		for _, p := range ws.fs.list() {
			if ign != nil && ign.ignored(p) {
				continue
			}
			after, _ := ws.fs.read(p)
			if len(after) > 4*smallChangedMax {
				continue // no redaction shrinks a file this much
			}
			before, inStart := start.read(p)
			if inStart && bytes.Equal(before, after) {
				continue
			}
			after = r.redactBytes(after)
			if len(after) > smallChangedMax || !isText(after) {
				continue
			}
			switch {
			case !inStart:
				r.changes = append(r.changes, smallChange{p, "added"})
			case !bytes.Equal(r.redactBytes(before), after):
				r.changes = append(r.changes, smallChange{p, "changed"})
			}
		}
	})
	return r.changes
}

// numberLines numbers a file's lines, up to max bytes, saying how many lines were left out.
func numberLines(s string, max int) string {
	lines := splitLines(s)
	var b strings.Builder
	for i, l := range lines {
		line := fmt.Sprintf("%6d\t%s", i+1, l)
		if !strings.HasSuffix(line, "\n") {
			line += "\n"
		}
		if b.Len()+len(line) > max {
			fmt.Fprintf(&b, "[… lines %d to %d not shown]\n", i+1, len(lines))
			break
		}
		b.WriteString(line)
	}
	return b.String()
}
