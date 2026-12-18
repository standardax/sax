package main

// config check --fix: the mechanical fixes config check can make by itself, each an edit of the
// source bytes at a finding's place, never a rewrite of the file. A fix is made only in the
// places an allowlist names: text a case's task holds, a setup or teardown step's body,
// and renames to a handful of text keys (fixContexts, renameTargets). Its place is the parsed
// file's own key path of the edited node, never a guess, and every key under a renamed one is
// checked too. Anything that could add authority or change a proof (a key's class, live, a secret,
// guards, allow, expect_errors, the exercise, criteria, a fact) is outside the allowlist and is
// listed for the author (docs/check/config-v2.md, "Fixes").

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/standardax/sax/internal/configv2"
)

// fixContexts are the key paths a quoting fix may edit: "*" is any list item or key, "**" any
// depth. A setup or teardown step's body is text the vendor gets; a case's task, its versions
// and follow-up are text the agent gets.
var fixContexts = [][]string{
	{"cases", "*", "task"}, {"cases", "*", "task", "*"}, {"cases", "*", "task", "*", "*"},
	{"cases", "*", "follow_up"}, {"cases", "*", "setup", "*", "body", "**"}, {"cases", "*", "teardown", "*", "body", "**"},
}

// renameTargets are the keys a rename may make, by where the key sits: text the agent or a
// report reads, never a key that adds authority or decides anything.
var renameTargets = map[string][]string{
	"":        {"product"},
	"cases.*": {"task", "docs"},
}

// fixForbidden are keys that may never sit under a renamed key.
var fixForbidden = []string{"class", "local", "secret", "guards", "guard_tests", "allow", "expect_errors", "keys", "key", "live",
	"verify", "advise", "criteria", "exercise", "reads", "calls", "app_calls", "state", "app_state", "response",
	"reply_mentions", "any", "not", "standard", "go_ahead", "include", "api", "patterns", "not_secrets", "secret_formats"}

// fixableCodes are the findings --fix knows how to make.
var fixableCodes = []string{"V-YAML-TEMPLATE", "W-QUOTE", "V-UNKNOWN"}

// maxFixRounds bounds --fix's rounds: one fix a round, the findings read again after each.
const maxFixRounds = 50

// fixEdit is one edit: a span of a line of a file replaced.
type fixEdit struct {
	file       string // as the finding names it, relative to the config's folder
	line       int    // 1-based
	col        int    // 1-based, in characters, as the finding and the parser count
	start, end int    // byte offsets in the line
	old, new   string
	code, why  string
	// before and after are the whole line, for the edit and its checks (never shown: the
	// previews show old and new alone).
	before, after string
	// flow is whether a flow collection is open at the edit's place (flowAt).
	flow bool
}

// byteOffset is the byte offset of 1-based character column col on line, -1 past its end.
func byteOffset(line string, col int) int {
	off := 0
	for c := 1; c < col; c++ {
		if off >= len(line) {
			return -1
		}
		_, n := utf8.DecodeRuneInString(line[off:])
		off += n
	}
	return off
}

// scalarEnd is where a plain scalar starting at start ends on line: at a comment, or, inside a
// flow collection, at a , ] or } outside braces.
func scalarEnd(line string, start int, flow bool) int {
	depth := 0
	for i := start; i < len(line); i++ {
		switch c := line[i]; {
		case c == '#' && i > 0 && (line[i-1] == ' ' || line[i-1] == '\t'):
			return trimEnd(line, i)
		case c == '{':
			depth++
		case c == '}' && depth > 0:
			depth--
		case flow && depth == 0 && (c == ',' || c == ']' || c == '}'):
			return trimEnd(line, i)
		}
	}
	return trimEnd(line, len(line))
}

func trimEnd(line string, i int) int {
	for i > 0 && (line[i-1] == ' ' || line[i-1] == '\t') {
		i--
	}
	return i
}

// singleQuoted is s as a YAML single-quoted scalar.
func singleQuoted(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

var didYouMeanRE = regexp.MustCompile(`^did you mean ([A-Za-z0-9_]+)\?$`)

// wQuoteSafe reports whether a W-QUOTE finding is about a value sax already reads as text (a YAML
// 1.1 boolean or .inf): quoting it changes nothing sax reads. A number another reader would
// retype stays the author's: quoting it would change what sax sends.
func wQuoteSafe(msg string) bool {
	return strings.Contains(msg, "is a boolean to YAML 1.1 readers") || strings.Contains(msg, "is a number to other YAML readers")
}

// editFor is the edit that would make a finding's fix (its place still to be checked against the
// allowlist once parsed), or why none can be made.
func editFor(d configv2.Diagnostic, lines []string) (fixEdit, string) {
	if d.Line < 1 || d.Line > len(lines) || d.Col < 1 {
		return fixEdit{}, "no place to edit"
	}
	line := lines[d.Line-1]
	start := byteOffset(line, d.Col)
	if start < 0 || start >= len(line) {
		return fixEdit{}, "no place to edit"
	}
	e := fixEdit{file: d.File, line: d.Line, col: d.Col, start: start, code: d.Code}
	switch d.Code {
	case "V-YAML-TEMPLATE", "W-QUOTE":
		if d.Code == "W-QUOTE" && !wQuoteSafe(d.Message) {
			return fixEdit{}, "quoting a number changes what sax reads: quote it yourself if you mean text"
		}
		if c := line[start]; c == '\'' || c == '"' {
			return fixEdit{}, "already quoted"
		}
		e.flow = flowAt(lines, d.Line-1, start)
		e.end = scalarEnd(line, start, e.flow)
		e.old = line[start:e.end]
		if e.old == "" || d.Code == "V-YAML-TEMPLATE" && !strings.HasPrefix(e.old, "{{") {
			return fixEdit{}, "no value at its place"
		}
		e.new, e.why = singleQuoted(e.old), "quoted"
	case "V-UNKNOWN":
		m := didYouMeanRE.FindStringSubmatch(d.Fix)
		if m == nil {
			return fixEdit{}, "no single close key"
		}
		e.end = start
		for e.end < len(line) && line[e.end] != ':' && line[e.end] != ' ' && line[e.end] != '\t' {
			e.end++
		}
		e.old, e.new = line[start:e.end], m[1]
		if e.old == "" || !strings.HasPrefix(strings.TrimLeft(line[e.end:], " \t"), ":") || strings.ContainsAny(e.old, `'"{}[],`) {
			return fixEdit{}, "no plain key at its place"
		}
		e.why = "renamed"
	default:
		return fixEdit{}, "not a mechanical fix"
	}
	return e, ""
}

// yamlPath finds the node at line and col in doc (a value for a quote, a mapping key for a
// rename) and is its key path, list items as "*"; under is the node a rename's key holds. ok is
// false when no node starts there.
func yamlPath(doc *yaml.Node, line, col int, key bool) (path []string, under *yaml.Node, ok bool) {
	var walk func(n *yaml.Node, at []string) bool
	walk = func(n *yaml.Node, at []string) bool {
		switch n.Kind {
		case yaml.DocumentNode:
			for _, c := range n.Content {
				if walk(c, at) {
					return true
				}
			}
		case yaml.SequenceNode:
			item := append(slices.Clone(at), "*")
			for _, c := range n.Content {
				if !key && c.Line == line && c.Column == col {
					path, under, ok = item, c, true
					return true
				}
				if walk(c, item) {
					return true
				}
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				here := append(slices.Clone(at), k.Value)
				if key && k.Line == line && k.Column == col {
					path, under, ok = at, v, true
					return true
				}
				if !key && v.Line == line && v.Column == col {
					path, under, ok = here, v, true
					return true
				}
				if walk(v, here) {
					return true
				}
			}
		}
		return false
	}
	walk(doc, nil)
	return path, under, ok
}

// matchPath reports whether path matches a pattern of fixContexts.
func matchPath(pattern, path []string) bool {
	for i, p := range pattern {
		if p == "**" {
			return len(path) >= i
		}
		if i >= len(path) || p != "*" && p != path[i] {
			return false
		}
	}
	return len(path) == len(pattern)
}

// keysUnder are every mapping key in n's subtree.
func keysUnder(n *yaml.Node) []string {
	var out []string
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				out = append(out, n.Content[i].Value)
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	return out
}

// placeAllowed checks an edit's place in the edited file b: the quoted value's own key path in
// fixContexts, or the renamed key's place and target in renameTargets with nothing forbidden
// under it. It's why not, or "".
func placeAllowed(e fixEdit, old, b []byte) string {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return "the file doesn't parse after the edit"
	}
	if why := sameElsewhere(e, old, &doc); why != "" {
		return why
	}
	if e.code == "V-UNKNOWN" {
		path, under, ok := yamlPath(&doc, e.line, e.col, true)
		if !ok {
			return "no key at its place"
		}
		where := strings.Join(path, ".")
		if len(path) == 2 && path[0] == "cases" {
			where = "cases.*"
		}
		if !slices.Contains(renameTargets[where], e.new) {
			return "renaming " + e.old + " to " + e.new + " there could change what the config allows or proves: rename it yourself"
		}
		if slices.ContainsFunc(keysUnder(under), func(k string) bool { return slices.Contains(fixForbidden, k) }) {
			return "what " + e.old + " holds has a key no fix may touch: rename it yourself"
		}
		return ""
	}
	path, n, ok := yamlPath(&doc, e.line, e.col, false)
	if !ok || n.Kind != yaml.ScalarNode || n.Value != e.old {
		return "the quoted value isn't the value at its place"
	}
	for _, p := range fixContexts {
		if matchPath(p, path) {
			return ""
		}
	}
	return "it's at " + strings.Join(path, " > ") + ", where quoting could change what the config allows or proves: quote it yourself"
}

// flatYAML is n's tree as lines "path kind value", in order, keys and scalars by their text; skip
// leaves out the subtree at one path (the edited node), rename puts a key's new name in place of
// its old one in the mapping at renameAt.
func flatYAML(n *yaml.Node, skip string, rename [2]string, renameAt string) []string {
	var out []string
	var walk func(n *yaml.Node, at string)
	walk = func(n *yaml.Node, at string) {
		if skip != "" && at == skip {
			return
		}
		switch n.Kind {
		case yaml.DocumentNode:
			for _, c := range n.Content {
				walk(c, at)
			}
		case yaml.SequenceNode:
			out = append(out, at+"\tseq")
			for i, c := range n.Content {
				walk(c, fmt.Sprintf("%s[%d]", at, i))
			}
		case yaml.MappingNode:
			out = append(out, at+"\tmap")
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i].Value
				if at == renameAt && k == rename[0] {
					k = rename[1]
				}
				walk(n.Content[i+1], at+"."+k)
			}
		default:
			out = append(out, at+"\tscalar\t"+n.Tag+"\t"+n.Value)
		}
	}
	walk(n, "")
	return out
}

// pathAt is the dotted path (with list indexes) of the node at line and col: a value, or with
// key, the mapping a key at that place belongs to.
func pathAt(doc *yaml.Node, line, col int, key bool) (string, bool) {
	found, ok := "", false
	var walk func(n *yaml.Node, at string) bool
	walk = func(n *yaml.Node, at string) bool {
		switch n.Kind {
		case yaml.DocumentNode:
			for _, c := range n.Content {
				if walk(c, at) {
					return true
				}
			}
		case yaml.SequenceNode:
			for i, c := range n.Content {
				p := fmt.Sprintf("%s[%d]", at, i)
				if !key && c.Line == line && c.Column == col {
					found, ok = p, true
					return true
				}
				if walk(c, p) {
					return true
				}
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				p := at + "." + k.Value
				if key && k.Line == line && k.Column == col {
					found, ok = at, true
					return true
				}
				if !key && v.Line == line && v.Column == col {
					found, ok = p, true
					return true
				}
				if walk(v, p) {
					return true
				}
			}
		}
		return false
	}
	walk(doc, "")
	return found, ok
}

// sameElsewhere checks that an edit changed only its own node: the file before and after, read as
// YAML trees, are the same everywhere but the quoted value (or, for a rename, but the key's name).
// A file the decoder couldn't read before (a template it stopped at) has no tree to compare: then
// the quoted text may hold nothing YAML would have read as structure after the template.
func sameElsewhere(e fixEdit, old []byte, after *yaml.Node) string {
	var before yaml.Node
	if err := yaml.Unmarshal(old, &before); err != nil {
		if e.code != "V-YAML-TEMPLATE" {
			return "the file doesn't parse"
		}
		return fallbackSafe(e)
	}
	if e.code == "V-UNKNOWN" {
		at, ok := pathAt(&before, e.line, e.col, true)
		if !ok || !slices.Equal(flatYAML(&before, "", [2]string{e.old, e.new}, at), flatYAML(after, "", [2]string{}, "\x00")) {
			return "the rename changes more than the key's name"
		}
		return ""
	}
	at, ok := pathAt(after, e.line, e.col, false)
	if !ok || !slices.Equal(flatYAML(&before, at, [2]string{}, "\x00"), flatYAML(after, at, [2]string{}, "\x00")) {
		return "quoting it changes more than the value: quote it yourself"
	}
	return ""
}

// tokenRE is one whole template token, {{...}} with no brace inside.
var tokenRE = regexp.MustCompile(`\{\{[^{}]+\}\}`)

// fallbackSafe says why a quoting edit can't be made in a file the decoder couldn't read before
// it, "" when it can: with no tree to compare, the quoted text must be one plain scalar, never
// structure YAML would read. It's refused inside a flow collection (one open at its place,
// from the file's first line: flowAt), and when any text outside its template tokens (before,
// between or after them) holds , [ ] { } # or ": ", which YAML would read as structure the quote
// would swallow.
func fallbackSafe(e fixEdit) string {
	if e.flow {
		return "the value is inside a flow collection ([...] or {...}): quote it yourself"
	}
	rest := tokenRE.ReplaceAllString(e.old, "")
	if strings.ContainsAny(rest, ",[]{}#") || strings.Contains(rest, ": ") || strings.HasSuffix(rest, ":") {
		return "the value holds more than text beside its templates: quote it yourself"
	}
	return ""
}

// flowAt reports whether a flow collection ([...] or {...}) is open at byte start of lines[at]
// (0-based), reading the file from its first line: a collection opened on an earlier line
// counts. Comments, quoted scalars (a quote only where a scalar starts, with "\" escapes in
// double quotes and ” in single ones) and a block scalar's text (after | or >) hold no
// brackets that count. Where it can't tell, it errs toward a collection being open, which
// refuses the fix.
func flowAt(lines []string, at, start int) bool {
	depth := 0
	var quote byte
	block := -1 // a block scalar's parent's indent: its text is the lines indented past it
	for i := 0; i <= at && i < len(lines); i++ {
		l := lines[i]
		if i == at {
			l = l[:max(0, min(start, len(l)))]
		}
		if block >= 0 {
			if strings.TrimSpace(l) == "" || indentOf(l) > block {
				continue
			}
			block = -1
		}
		last, comment := -1, len(l) // the last token's byte on the line; where a comment starts
		for j := 0; j < len(l); j++ {
			c := l[j]
			if quote != 0 {
				switch {
				case quote == '"' && c == '\\':
					j++ // the escaped byte
				case quote == '\'' && c == '\'' && j+1 < len(l) && l[j+1] == '\'':
					j++ // '' is a quote inside single quotes
				case c == quote:
					quote, last = 0, j
				}
				continue
			}
			switch {
			case c == ' ' || c == '\t':
				continue
			case c == '#' && (j == 0 || l[j-1] == ' ' || l[j-1] == '\t'):
				comment, j = j, len(l)
				continue
			case (c == '\'' || c == '"') && scalarStarts(l, last, j, depth):
				quote = c
			case c == '[' || c == '{':
				depth++
			case (c == ']' || c == '}') && depth > 0:
				depth--
			}
			last = j
		}
		if i < at && quote == 0 && depth == 0 {
			block = blockIndicator(l[:comment])
		}
	}
	return depth > 0 || quote != 0
}

// scalarStarts reports whether a quote at j on line l starts a scalar, depth the flow
// collections open: after a flow indicator ([ { , inside a collection), after a key's indicator
// (: and a space, or : alone inside a collection, as JSON writes "k":"v"), after an item's or a
// complex key's indicator and a space (- ?), or first on its line inside a collection or as a
// quoted key ('k': ...). Anywhere else (it's, x, 'y, a plain scalar's next line) it's a
// character of a plain scalar.
func scalarStarts(l string, last, j, depth int) bool {
	if last < 0 {
		return depth > 0 || quotedKey(l, j)
	}
	switch l[last] {
	case '[', '{', ',':
		return depth > 0
	case ':':
		return depth > 0 || last < j-1
	case '-', '?':
		return last < j-1
	}
	return false
}

// quotedKey reports whether the quote at j on l closes on the line and a key's : follows it.
func quotedKey(l string, j int) bool {
	q := l[j]
	for k := j + 1; k < len(l); k++ {
		switch {
		case q == '"' && l[k] == '\\':
			k++
		case q == '\'' && l[k] == '\'' && k+1 < len(l) && l[k+1] == '\'':
			k++
		case l[k] == q:
			return strings.HasPrefix(strings.TrimLeft(l[k+1:], " \t"), ":")
		}
	}
	return false
}

// blockIndicator is the indent past which a block scalar's text runs when line l (its comment
// cut) ends in one (key: |, - >-), else -1: the key's column, or the item's dash when the
// item's value is the block itself.
func blockIndicator(l string) int {
	t := strings.TrimRight(l, " \t")
	i := strings.LastIndexAny(t, "|>")
	if i < 0 || strings.Trim(t[i+1:], "0123456789+-") != "" {
		return -1
	}
	before := strings.TrimRight(t[:i], " \t")
	if before != "" && len(before) == i || before != "" && !strings.ContainsRune(":-?", rune(before[len(before)-1])) {
		return -1
	}
	col := indentOf(t)
	dash := -1
	for strings.HasPrefix(t[col:], "- ") || strings.HasPrefix(t[col:], "-\t") {
		dash = col
		col += 1 + indentOf(t[col+1:])
	}
	if col == i && dash >= 0 {
		return dash
	}
	return col
}

// indentOf is how many spaces start l.
func indentOf(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }

// configFix is config check --fix: one fix a round, each checked against the allowlist in the
// parsed file and by checking the config again (it must remove its finding and add no error),
// until nothing fixable is left. --dry-run prints the edits as a diff and writes nothing.
func configFix(path string, dryRun bool, format string, stdout, stderr io.Writer) int {
	// The config's own file, never what a link leads to: the edits and their checks are made on
	// a copy, and a link there would send them to the file it names.
	if fi, err := os.Lstat(path); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	} else if !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "refused: --fix edits a plain file, and %s isn't one (a symbolic link, or not a file): pass the file itself with -config\n", path)
		return 2
	}
	if b, err := configv2.ReadFile(path); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	} else if v, _, err := configv2.DetectVersion(path, b); err == nil && v < 2 {
		fmt.Fprintln(stderr, "--fix fixes v2 configs (sax.yaml); this is a v1 config")
		return 2
	}
	dir := filepath.Dir(path)
	files := map[string][]byte{}     // what the fixes changed, by name in dir
	originals := map[string][]byte{} // what those files held when --fix read them
	var made []fixEdit
	var skipped []string
	work, err := os.MkdirTemp("", "sax-check-fix-")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer os.RemoveAll(work)
	wr, err := os.OpenRoot(work)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer wr.Close()
	// Only what config check reads is copied: the config's files and the folders and files it
	// names, as the copy names them after each fix (a fix can make a file readable that names
	// more).
	cp := &inputCopy{from: dir, to: work, root: filepath.Base(path), done: map[string]bool{}}
	if err := cp.sync(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	read := func(name string) ([]byte, error) { return readConfigFile(wr, name) }
	check := func() configv2.Diagnostics {
		if err := cp.sync(); err != nil {
			return configv2.Diagnostics{{File: filepath.Base(path), Code: "V-LOAD", Level: configv2.Error, Message: err.Error()}}
		}
		return checkDiagnostics(filepath.Join(work, filepath.Base(path)))
	}
	tried := map[string]bool{}
	before := check()
	for round := 0; round < maxFixRounds; round++ {
		progressed := false
		for _, d := range before {
			key := fmt.Sprintf("%s:%d:%d:%s:%s", d.File, d.Line, d.Col, d.Code, d.Path)
			if !slices.Contains(fixableCodes, d.Code) || tried[key] {
				continue
			}
			tried[key] = true
			where := fmt.Sprintf("%s:%d:%d %s", d.File, d.Line, d.Col, d.Code)
			b, err := read(d.File)
			if err != nil {
				skipped = append(skipped, where+" not fixed: "+err.Error())
				continue
			}
			if bytes.ContainsRune(b, '\r') {
				skipped = append(skipped, where+" not fixed: the file has CR line ends")
				continue
			}
			lines := strings.Split(string(b), "\n")
			e, why := editFor(d, lines)
			if why != "" {
				skipped = append(skipped, where+" not fixed: "+why)
				continue
			}
			e.before = lines[e.line-1]
			lines[e.line-1] = e.before[:e.start] + e.new + e.before[e.end:]
			e.after = lines[e.line-1]
			nb := []byte(strings.Join(lines, "\n"))
			if why := placeAllowed(e, b, nb); why != "" {
				skipped = append(skipped, where+" not fixed: "+why)
				continue
			}
			after, ok := tryEdit(wr, e, nb, b, before, check)
			if !ok {
				skipped = append(skipped, where+" not fixed: the edit didn't remove the finding, or added a problem")
				continue
			}
			if _, seen := originals[e.file]; !seen {
				originals[e.file] = b
			}
			files[e.file], before = nb, after
			made = append(made, e)
			progressed = true
			break // the findings' places moved: read them again
		}
		if !progressed {
			break
		}
		if round == maxFixRounds-1 {
			skipped = append(skipped, fmt.Sprintf("--fix stopped after %d fixes: run it again for the rest", maxFixRounds))
		}
	}
	return finishFix(fixOutcome{path: path, dir: dir, dryRun: dryRun, format: format, made: made, skipped: skipped,
		files: files, originals: originals, before: before}, stdout, stderr)

}

// fixOutcome is what --fix's rounds made, for finishFix.
type fixOutcome struct {
	path, dir, format string
	dryRun            bool
	made              []fixEdit
	skipped           []string
	files, originals  map[string][]byte
	before            configv2.Diagnostics // config check's findings on the fixed copy
}

// finishFix prints --fix's edits and what it didn't fix, then writes the fixed files (or, with
// --dry-run, config check's findings on the fixed copy), and is --fix's exit.
func finishFix(o fixOutcome, stdout, stderr io.Writer) int {
	path, dir, dryRun, format, made, skipped, files, originals, before := o.path, o.dir, o.dryRun, o.format, o.made, o.skipped, o.files, o.originals, o.before
	// Under --format json, one object: the fixes, what wasn't fixed, whether anything was
	// written, and config check's findings on the fixed config (the copy, or after writing, the
	// config itself).
	type fixJSON struct {
		File   string `json:"file"`
		Line   int    `json:"line"`
		Col    int    `json:"col"`
		Code   string `json:"code"`
		Fix    string `json:"fix"`
		Before string `json:"before"`
		After  string `json:"after"`
	}
	asJSON := format == "json"
	report := func(written bool, ds configv2.Diagnostics) {
		fixes := []fixJSON{}
		for _, e := range made {
			fixes = append(fixes, fixJSON{e.file, e.line, e.col, e.code, e.why, e.old, e.new})
		}
		if ds == nil {
			ds = configv2.Diagnostics{}
		}
		printJSON(stdout, map[string]any{"fixes": fixes, "not_fixed": append([]string{}, skipped...), "written": written,
			"diagnostics": ds, "errors": ds.HasErrors()})
	}
	if !asJSON {
		for _, e := range made {
			// The edited value alone, by its place: never the rest of its line, which may hold
			// other values (a token beside it in a flow map).
			fmt.Fprintf(stdout, "%s:%d:%d %s: %s\n-%s\n+%s\n", e.file, e.line, e.col, e.code, e.why, e.old, e.new)
		}
		for _, s := range skipped {
			fmt.Fprintln(stdout, s)
		}
	}
	switch {
	case dryRun:
		// What config check would say of the fixed config, and its exit: a preview that leaves
		// errors fails as the check would.
		if asJSON {
			report(false, before)
		} else {
			if len(made) == 0 {
				fmt.Fprintln(stdout, "no mechanical fixes")
			} else {
				fmt.Fprintf(stdout, "--dry-run: %d fixes, nothing written; config check on the fixed config:\n", len(made))
			}
			printDiagnostics(before, format, stdout)
		}
		if before.HasErrors() {
			return 1
		}
		return 0
	case len(made) == 0:
		if asJSON {
			ds := checkDiagnostics(path)
			report(false, ds)
			if ds.HasErrors() {
				return 1
			}
			return 0
		}
		fmt.Fprintln(stdout, "no mechanical fixes")
	default:
		names := make([]string, 0, len(files))
		for n := range files {
			names = append(names, n)
		}
		slices.Sort(names)
		if written, err := writeAllInside(dir, names, files, originals); err != nil {
			if len(written) == 0 {
				fmt.Fprintln(stderr, err, "(nothing written)")
			} else {
				fmt.Fprintf(stderr, "%v: %s written with its fixes, the rest not: check them and run --fix again\n", err, strings.Join(written, ", "))
			}
			return 1
		}
		if asJSON {
			ds := checkDiagnostics(path)
			report(true, ds)
			if ds.HasErrors() {
				return 1
			}
			return 0
		}
		fmt.Fprintf(stdout, "made %d fixes; checking the config again\n", len(made))
	}
	return 0
}

// writeAllInside writes the fixed files, every read and write through a root on the config's
// folder: each original is checked first (a plain file, never a link or a FIFO, still what
// --fix read), then each fixed file is written to a new file of a random name beside it (synced
// and closed), then, each original checked again just before, each moved over its original. It
// returns the files it moved: when a move fails part way, those are written and the rest
// aren't, and the error says so.
func writeAllInside(dir string, names []string, files, originals map[string][]byte) (written []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	unchanged := func(name string) error {
		fi, err := root.Lstat(filepath.FromSlash(name))
		if err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("%s isn't a plain file", name)
		}
		if now, err := readHead(root, filepath.FromSlash(name), int64(len(originals[name]))+1); err != nil || !bytes.Equal(now, originals[name]) {
			return fmt.Errorf("%s changed while --fix ran", name)
		}
		return nil
	}
	for _, name := range names {
		if err := unchanged(name); err != nil {
			return nil, err
		}
	}
	var temps []string
	defer func() {
		for _, t := range temps {
			if t != "" {
				_ = root.Remove(t)
			}
		}
	}()
	tag := randomTag()
	for _, name := range names {
		fi, err := root.Lstat(filepath.FromSlash(name))
		if err != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s isn't a plain file", name)
		}
		tmp := filepath.FromSlash(path.Join(path.Dir(name), "."+path.Base(name)+".sax-fix-"+tag))
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
		if err != nil {
			return nil, err
		}
		temps = append(temps, tmp)
		_, werr := f.Write(files[name])
		serr := f.Sync()
		if cerr := f.Close(); werr != nil || serr != nil || cerr != nil {
			return nil, fmt.Errorf("writing %s: %v", tmp, errors.Join(werr, serr, cerr))
		}
	}
	for i, name := range names {
		if err := unchanged(name); err != nil {
			return written, err
		}
		if err := root.Rename(temps[i], filepath.FromSlash(name)); err != nil {
			return written, err
		}
		temps[i] = "" // moved: nothing to remove
		written = append(written, name)
	}
	return written, nil
}

// tryEdit writes an edit into the working copy and checks the config: the edit holds when its
// finding is gone and no error appeared, except, past a template the decoder stopped at, the
// errors of the rest of the file it now reads for the first time (never a YAML error, nor a
// template at or before the edit). A refused edit is undone.
func tryEdit(work *os.Root, e fixEdit, nb, old []byte, before configv2.Diagnostics, check func() configv2.Diagnostics) (configv2.Diagnostics, bool) {
	if err := writeCopy(work, e.file, nb); err != nil {
		return nil, false
	}
	after := check()
	seen := map[string]int{}
	for _, d := range before {
		seen[d.Code+"\x00"+d.Path+"\x00"+d.Message]++
	}
	firstRead := e.code == "V-YAML-TEMPLATE" && decoderStopped(before)
	ok := true
	for _, d := range after {
		k := d.Code + "\x00" + d.Path + "\x00" + d.Message
		switch {
		case d.File == e.file && d.Line == e.line && d.Code == e.code && d.Col == e.col:
			ok = false // its finding is still there
		case seen[k] > 0:
			seen[k]--
		case d.Level == configv2.Warning && firstRead:
		case d.Code == "V-YAML":
			ok = false
		case d.Code == "V-YAML-TEMPLATE" && d.File == e.file && d.Line <= e.line:
			ok = false
		case !firstRead:
			ok = false
		}
	}
	if !ok {
		if err := writeCopy(work, e.file, old); err != nil {
			// The copy no longer holds what the next edits are made on: stop trying.
			return nil, false
		}
	}
	return after, ok
}

// writeCopy writes b over the working copy's file name: through the copy's root, never through
// a link (the copy holds none: inputCopy).
func writeCopy(work *os.Root, name string, b []byte) error {
	f, err := work.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_TRUNC|oNoFollow|oNonblock, 0)
	if err != nil {
		return err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return fmt.Errorf("%s isn't a plain file", name)
	}
	_, werr := f.Write(b)
	return errors.Join(werr, f.Close())
}

// readConfigFile reads one of the config's files (a name with /) through root: a regular file,
// never a link or a FIFO, and never more than a whole config's most (configv2.MaxTotalBytes).
func readConfigFile(root *os.Root, name string) ([]byte, error) {
	b, err := readHead(root, filepath.FromSlash(name), configv2.MaxTotalBytes+1)
	if err == nil && len(b) > configv2.MaxTotalBytes {
		return nil, fmt.Errorf("%s is larger than %d KiB", name, configv2.MaxTotalBytes>>10)
	}
	return b, err
}

// decoderStopped reports whether the findings are the decoder's alone (nothing past it was read).
func decoderStopped(ds configv2.Diagnostics) bool {
	return len(ds) > 0 && !slices.ContainsFunc(ds, func(d configv2.Diagnostic) bool {
		return d.Code != "V-YAML-TEMPLATE" && d.Code != "V-YAML"
	})
}

// The most --fix copies of a config's folder to check its edits on: past it, it refuses.
const (
	maxFixCopyEntries = 100_000
	maxFixCopyBytes   = 1 << 30
)

// inputCopy copies, from the config's folder into the working copy, what config check reads: the
// root file, its includes, each case's repo/<name> and setup_files folder, preference.repo, and
// each test's record_file, as the working copy names them (sync, again after each fix), each
// folder whole (.git and node_modules too: the folders' checks and digests read them). It
// reads only through a root on the folder and writes only through a root on the copy, and
// copies by content: the copy holds plain files and folders only, so no edit or check made in
// it reaches outside it (hard links between its files are kept, as config check reads them). A
// record file is read as the tests read it, through a link that stays in the folder; anywhere
// else a link (or anything but a plain file or folder, or anything it can't read) refuses --fix,
// since the copy couldn't read as config check reads the folder.
type inputCopy struct {
	from, to, root string
	done           map[string]bool
	entries        int
	bytes          int64
	dst            *os.Root
	ids            map[[2]uint64]string // each regular file copied, by its identity, the first name it was copied as
}

// fixInput is a file or folder config check reads, by its name in the config's folder (with /);
// follow is whether its readers follow links inside the folder (a test's record file).
type fixInput struct {
	name   string
	follow bool
}

// sync copies what the working copy names that isn't copied yet, until nothing new is named.
func (c *inputCopy) sync() error {
	src, err := os.OpenRoot(c.from)
	if err != nil {
		return err
	}
	defer src.Close()
	if c.dst, err = os.OpenRoot(c.to); err != nil {
		return err
	}
	defer func() { c.dst.Close(); c.dst = nil }()
	for {
		// The root first; what it and its includes name once they're in the copy.
		ins := append([]fixInput{{name: c.root}}, fixInputs(c.dst, c.root)...)
		progressed := false
		for _, in := range ins {
			if c.done[path.Clean(in.name)] {
				continue
			}
			progressed = true
			if err := c.copy(src, in); err != nil {
				return err
			}
		}
		if !progressed {
			return nil
		}
	}
}

// fixRel reports whether name is a path inside the config's folder as config check reads one:
// relative, with /, no NUL, never climbing out with "..", and not the folder itself.
func fixRel(name string) bool {
	switch {
	case name == "", strings.ContainsRune(name, 0), strings.Contains(name, `\`),
		path.IsAbs(name), filepath.IsAbs(name), filepath.VolumeName(name) != "":
		return false
	}
	if slices.Contains(strings.Split(name, "/"), "..") {
		return false
	}
	return path.Clean(name) != "."
}

// unreadable is --fix's refusal of a file or folder among what config check reads that it can't
// read: the copy can't leave it out, since config check on the folder says it can't be read.
func unreadable(name string, err error) error {
	return fmt.Errorf("refused: %s can't be read (%v): --fix checks its edits on a copy of what config check reads; make it readable, or make the fixes by hand", name, errors.Unwrap(err))
}

// linkRefused is --fix's refusal of a link (or anything but a plain file or folder) among what
// config check reads.
func linkRefused(name, what string) error {
	return fmt.Errorf("refused: %s is %s: --fix checks its edits on a copy of the config's files and copies only plain files and folders; make it one (config check reads no link there either), or make the fixes by hand", name, what)
}

// copy copies one named file or folder from src into the working copy. One that isn't there, or
// whose name config check refuses, is left out (config check says so in the copy too).
func (c *inputCopy) copy(src *os.Root, in fixInput) error {
	clean := path.Clean(in.name)
	if c.done[clean] {
		return nil
	}
	c.done[clean] = true
	if !fixRel(in.name) {
		return nil
	}
	if in.follow {
		return c.file(src, clean, true)
	}
	segs := strings.Split(clean, "/")
	for i := range segs {
		at := strings.Join(segs[:i+1], "/")
		fi, err := src.Lstat(filepath.FromSlash(at))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return unreadable(at, err)
		case fi.Mode()&fs.ModeSymlink != 0:
			return linkRefused(at, "a symbolic link")
		case fi.Mode().IsRegular():
			// The file itself, or a file in the way of a folder: config check finds it there.
			return c.file(src, at, false)
		case !fi.IsDir():
			return linkRefused(at, "not a plain file or folder")
		}
	}
	sub, err := src.OpenRoot(filepath.FromSlash(clean))
	if err != nil {
		return unreadable(clean, err)
	}
	defer sub.Close()
	return fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return unreadable(path.Join(clean, p), err)
		}
		at := clean
		if p != "." {
			at = clean + "/" + p
		}
		switch t := d.Type(); {
		case t&fs.ModeSymlink != 0:
			return linkRefused(at, "a symbolic link")
		case d.IsDir():
			if err := c.count(0); err != nil {
				return err
			}
			return c.dst.MkdirAll(filepath.FromSlash(at), 0o700)
		case t.IsRegular():
			return c.file(src, at, false)
		}
		return linkRefused(at, "not a plain file or folder")
	})
}

func (c *inputCopy) count(n int64) error {
	c.entries++
	c.bytes += n
	if c.entries > maxFixCopyEntries || c.bytes > maxFixCopyBytes {
		return fmt.Errorf("the config's files and folders are over %d files or %d MiB: --fix checks its edits on a copy of them", maxFixCopyEntries, maxFixCopyBytes>>20)
	}
	return nil
}

// file copies the regular file name by its content (a link at its end followed only with
// follow, and then only inside src); anything else is left out.
func (c *inputCopy) file(src *os.Root, name string, follow bool) error {
	flags := os.O_RDONLY | oNonblock
	if !follow {
		flags |= oNoFollow
	}
	f, err := src.OpenFile(filepath.FromSlash(name), flags, 0)
	switch {
	case err != nil && (follow || errors.Is(err, fs.ErrNotExist)):
		return nil // a record config check can't read either: left out, and it says so
	case err != nil:
		return unreadable(name, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	if dir := path.Dir(name); dir != "." {
		if err := c.dst.MkdirAll(filepath.FromSlash(dir), 0o700); err != nil {
			return err
		}
	}
	// A file already copied under another name (a hard link) is linked to it in the copy too:
	// config check reads two names of one file as one (an include listed twice).
	id, known := fileID(fi)
	if first, ok := c.ids[id]; known && ok {
		if err := c.count(0); err != nil {
			return err
		}
		if _, err := c.dst.Lstat(filepath.FromSlash(name)); err == nil {
			return nil
		}
		return c.dst.Link(filepath.FromSlash(first), filepath.FromSlash(name))
	}
	if err := c.count(fi.Size()); err != nil {
		return err
	}
	if known {
		if c.ids == nil {
			c.ids = map[[2]uint64]string{}
		}
		c.ids[id] = name
	}
	out, err := c.dst.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|oNoFollow, fi.Mode().Perm()&0o700|0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(f, fi.Size()))
	return errors.Join(err, out.Close())
}

// fixInputs are what config check reads beside the root file, as the working copy's files name
// them: the includes, each case's repo/<name> and setup_files, preference.repo (or pick.repo),
// and each test's and guard test's record_file. Each file is read through the copy's root (a
// plain file, at most a whole config's size); a name config check would refuse is left out, as
// is anything a file YAML can't read yet names.
func fixInputs(dst *os.Root, rootName string) []fixInput {
	var out []fixInput
	add := func(name string, follow bool) {
		if fixRel(name) {
			out = append(out, fixInput{name: name, follow: follow})
		}
	}
	parse := func(name string) *yaml.Node {
		if !fixRel(name) {
			return nil
		}
		b, err := readConfigFile(dst, name)
		if err != nil {
			return nil
		}
		var doc yaml.Node
		if yaml.Unmarshal(b, &doc) != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
			return nil
		}
		return doc.Content[0]
	}
	get := func(m *yaml.Node, key string) *yaml.Node {
		if m == nil || m.Kind != yaml.MappingNode {
			return nil
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return m.Content[i+1]
			}
		}
		return nil
	}
	items := func(n *yaml.Node) []*yaml.Node {
		if n == nil || n.Kind != yaml.SequenceNode {
			return nil
		}
		return n.Content
	}
	text := func(n *yaml.Node) string {
		if n == nil || n.Kind != yaml.ScalarNode {
			return ""
		}
		return n.Value
	}
	files := []*yaml.Node{parse(rootName)}
	for _, inc := range items(get(files[0], "include")) {
		if t := text(inc); fixRel(t) {
			add(t, false)
			files = append(files, parse(t))
		}
	}
	for _, f := range files {
		for _, c := range items(get(f, "cases")) {
			if r := text(get(c, "repo")); r != "" && !strings.Contains(r, "/") {
				add("repo/"+r, false)
			}
			add(text(get(c, "setup_files")), false)
		}
		for _, k := range []string{"preference", "pick"} {
			add(text(get(get(f, k), "repo")), false)
		}
		for _, k := range []string{"tests", "guard_tests"} {
			for _, t := range items(get(f, k)) {
				add(text(get(t, "record_file")), true)
			}
		}
	}
	return out
}
