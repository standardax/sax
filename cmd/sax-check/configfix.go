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
	"syscall"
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
	// before and after are the whole line, for the diff.
	before, after string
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
		e.end = scalarEnd(line, start, strings.ContainsAny(line[:start], "[{"))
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
// structure YAML would read. It's refused inside a flow collection ([ or { open before it on
// its line), and when any text outside its template tokens (before, between or after them)
// holds , [ ] { } # or ": ", which YAML would read as structure the quote would swallow.
func fallbackSafe(e fixEdit) string {
	if inFlow(e.before[:e.start]) {
		return "the value is inside a flow collection ([...] or {...}): quote it yourself"
	}
	rest := tokenRE.ReplaceAllString(e.old, "")
	if strings.ContainsAny(rest, ",[]{}#") || strings.Contains(rest, ": ") || strings.HasSuffix(rest, ":") {
		return "the value holds more than text beside its templates: quote it yourself"
	}
	return ""
}

// inFlow reports whether a flow collection is open at the end of s (a line's text before a
// value): a [ or { outside quotes not closed before it.
func inFlow(s string) bool {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return depth > 0
		case c == '[' || c == '{':
			depth++
		case (c == ']' || c == '}') && depth > 0:
			depth--
		}
	}
	return depth > 0
}

// configFix is config check --fix: one fix a round, each checked against the allowlist in the
// parsed file and by checking the config again (it must remove its finding and add no error),
// until nothing fixable is left. --dry-run prints the edits as a diff and writes nothing.
func configFix(path string, dryRun bool, format string, stdout, stderr io.Writer) int {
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
	// Only what config check reads is copied: the config's files and the folders and files it
	// names, as the copy names them after each fix (a fix can make a file readable that names
	// more).
	cp := &inputCopy{from: dir, to: work, root: filepath.Base(path), done: map[string]bool{}}
	if err := cp.sync(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	read := func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(work, filepath.FromSlash(name))) }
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
			after, ok := tryEdit(work, e, nb, b, before, check)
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
		Code   string `json:"code"`
		Fix    string `json:"fix"`
		Before string `json:"before"`
		After  string `json:"after"`
	}
	asJSON := format == "json"
	report := func(written bool, ds configv2.Diagnostics) {
		fixes := []fixJSON{}
		for _, e := range made {
			fixes = append(fixes, fixJSON{e.file, e.line, e.code, e.why, preview(e.before, e.start, e.end), preview(e.after, e.start, e.start+len(e.new))})
		}
		if ds == nil {
			ds = configv2.Diagnostics{}
		}
		printJSON(stdout, map[string]any{"fixes": fixes, "not_fixed": append([]string{}, skipped...), "written": written,
			"diagnostics": ds, "errors": ds.HasErrors()})
	}
	if !asJSON {
		for _, e := range made {
			fmt.Fprintf(stdout, "--- %s\n+++ %s\n@@ -%d +%d @@ %s: %s\n-%s\n+%s\n", e.file, e.file, e.line, e.line, e.code, e.why,
				preview(e.before, e.start, e.end), preview(e.after, e.start, e.start+len(e.new)))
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
		for _, name := range names {
			if now, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name))); err != nil || !bytes.Equal(now, originals[name]) {
				fmt.Fprintf(stderr, "%s changed while --fix ran: nothing written\n", name)
				return 1
			}
		}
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

// writeAllInside writes the fixed files: each to a new file beside it first (synced and closed),
// then, each original checked again just before, each moved over its original (a link or a
// non-plain file is refused before anything moves). It returns the files it moved: when a move
// fails part way, those are written and the rest aren't, and the error says so.
func writeAllInside(dir string, names []string, files, originals map[string][]byte) (written []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var temps []string
	defer func() {
		for _, t := range temps {
			if t != "" {
				_ = root.Remove(t)
			}
		}
	}()
	for _, name := range names {
		fi, err := root.Lstat(name)
		if err != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s isn't a plain file", name)
		}
		tmp := name + ".sax-fix"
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
		if now, err := readHead(root, name, int64(len(originals[name]))+1); err != nil || !bytes.Equal(now, originals[name]) {
			return written, fmt.Errorf("%s changed while --fix ran", name)
		}
		if err := root.Rename(temps[i], name); err != nil {
			return written, err
		}
		temps[i] = "" // moved: nothing to remove
		written = append(written, name)
	}
	return written, nil
}

// preview is a diff line of a fix: the edited span with a little of the line around it, never
// the whole line (a long flow line may hold other values the fix doesn't touch).
func preview(line string, start, end int) string {
	const around = 40
	from, to := max(0, start-around), min(len(line), end+around)
	for from > 0 && !utf8.RuneStart(line[from]) {
		from--
	}
	for to < len(line) && !utf8.RuneStart(line[to]) {
		to++
	}
	out := line[from:to]
	if from > 0 {
		out = "…" + out
	}
	if to < len(line) {
		out += "…"
	}
	return out
}

// tryEdit writes an edit into the working copy and checks the config: the edit holds when its
// finding is gone and no error appeared, except, past a template the decoder stopped at, the
// errors of the rest of the file it now reads for the first time (never a YAML error, nor a
// template at or before the edit). A refused edit is undone.
func tryEdit(work string, e fixEdit, nb, old []byte, before configv2.Diagnostics, check func() configv2.Diagnostics) (configv2.Diagnostics, bool) {
	file := filepath.Join(work, filepath.FromSlash(e.file))
	if err := os.WriteFile(file, nb, 0o600); err != nil {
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
		_ = os.WriteFile(file, old, 0o600)
	}
	return after, ok
}

// decoderStopped reports whether the findings are the decoder's alone (nothing past it was read).
func decoderStopped(ds configv2.Diagnostics) bool {
	return len(ds) > 0 && !slices.ContainsFunc(ds, func(d configv2.Diagnostic) bool {
		return d.Code != "V-YAML-TEMPLATE" && d.Code != "V-YAML"
	})
}

// The most --fix copies of a config's folder to check its edits on: past it, it refuses.
const (
	maxFixCopyEntries = 20_000
	maxFixCopyBytes   = 256 << 20
)

// inputCopy copies, from the config's folder into the working copy, what config check reads: the
// root file, its includes, each case's repo/<name> and setup_files folder, preference.repo, and
// each test's record_file, as the working copy names them (sync, again after each fix). It reads
// only through a root on the folder and writes only through a root on the copy. A link is copied
// as a link (config check refuses one where the folder's would be refused), and what a link
// inside the folder leads to is copied too, so whatever reads through it in the folder reads the
// same in the copy.
type inputCopy struct {
	from, to, root string
	done           map[string]bool
	entries        int
	bytes          int64
	dst            *os.Root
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
		names := append([]string{c.root}, fixInputs(c.to, c.root)...)
		progressed := false
		for _, n := range names {
			if c.done[path.Clean(n)] {
				continue
			}
			progressed = true
			if err := c.copy(src, n); err != nil {
				return err
			}
		}
		if !progressed {
			return nil
		}
	}
}

// copy copies one named file or folder (relative, with /) from src into the working copy: one
// that isn't there, or leads outside src, is left out (config check says so in the copy too).
func (c *inputCopy) copy(src *os.Root, name string) error {
	clean := path.Clean(name)
	if c.done[clean] {
		return nil
	}
	c.done[clean] = true
	if clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return nil
	}
	// The folders on the way: plain ones are made; a link is copied as a link.
	segs := strings.Split(clean, "/")
	for i := range segs {
		at := strings.Join(segs[:i+1], "/")
		fi, err := src.Lstat(filepath.FromSlash(at))
		if err != nil {
			return nil
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			if err := c.link(src, at); err != nil {
				return err
			}
			if i < len(segs)-1 {
				// Read on through the link, as the folder's readers do: its target's part.
				return c.copyThrough(src, at, strings.Join(segs[i+1:], "/"))
			}
			return nil
		}
		if i < len(segs)-1 {
			if !fi.IsDir() {
				return nil
			}
			if err := c.dst.MkdirAll(filepath.FromSlash(at), 0o700); err != nil {
				return err
			}
		}
	}
	fi, err := src.Lstat(filepath.FromSlash(clean))
	if err != nil {
		return nil
	}
	if !fi.IsDir() {
		return c.file(src, clean)
	}
	sub, err := src.OpenRoot(filepath.FromSlash(clean))
	if err != nil {
		return nil
	}
	defer sub.Close()
	// A starter repo's dependencies and history are nothing config check reads (and often most
	// of it); a pick study's starter folder is scanned whole, so it's copied whole.
	skipDeps := strings.HasPrefix(clean, "repo/")
	return fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		at := clean
		if p != "." {
			at = clean + "/" + p
		}
		switch t := d.Type(); {
		case t&fs.ModeSymlink != 0:
			return c.link(src, at)
		case d.IsDir():
			if skipDeps && p != "." && (d.Name() == ".git" || d.Name() == "node_modules") {
				return fs.SkipDir
			}
			if err := c.count(0); err != nil {
				return err
			}
			return c.dst.MkdirAll(filepath.FromSlash(at), 0o700)
		case t.IsRegular():
			return c.file(src, at)
		}
		return nil
	})
}

// copyThrough copies rest under the link at, as reached through it: what the link leads to
// inside the folder.
func (c *inputCopy) copyThrough(src *os.Root, at, rest string) error {
	if t, ok := c.linkTarget(src, at); ok {
		return c.copy(src, path.Join(t, rest))
	}
	return nil
}

func (c *inputCopy) count(n int64) error {
	c.entries++
	c.bytes += n
	if c.entries > maxFixCopyEntries || c.bytes > maxFixCopyBytes {
		return fmt.Errorf("the config's files and folders are over %d files or %d MiB: --fix checks its edits on a copy of them", maxFixCopyEntries, maxFixCopyBytes>>20)
	}
	return nil
}

func (c *inputCopy) file(src *os.Root, name string) error {
	f, err := src.OpenFile(filepath.FromSlash(name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	if err := c.count(fi.Size()); err != nil {
		return err
	}
	if dir := path.Dir(name); dir != "." {
		if err := c.dst.MkdirAll(filepath.FromSlash(dir), 0o700); err != nil {
			return err
		}
	}
	out, err := c.dst.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm()&0o700|0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(f, fi.Size()))
	return errors.Join(err, out.Close())
}

// linkTarget is where the link at leads, relative to the folder, when that's inside it.
func (c *inputCopy) linkTarget(src *os.Root, at string) (string, bool) {
	target, err := src.Readlink(filepath.FromSlash(at))
	if err != nil || filepath.IsAbs(target) {
		return "", false
	}
	t := path.Clean(path.Join(path.Dir(at), filepath.ToSlash(target)))
	if t == "." || t == ".." || strings.HasPrefix(t, "../") {
		return "", false
	}
	return t, true
}

// link copies the link at as a link, and what it leads to inside the folder.
func (c *inputCopy) link(src *os.Root, name string) error {
	target, err := src.Readlink(filepath.FromSlash(name))
	if err != nil {
		return nil
	}
	if err := c.count(0); err != nil {
		return err
	}
	if dir := path.Dir(name); dir != "." {
		if err := c.dst.MkdirAll(filepath.FromSlash(dir), 0o700); err != nil {
			return err
		}
	}
	if _, err := c.dst.Lstat(filepath.FromSlash(name)); err != nil {
		if err := c.dst.Symlink(target, filepath.FromSlash(name)); err != nil {
			return err
		}
	}
	if t, ok := c.linkTarget(src, name); ok {
		return c.copy(src, t)
	}
	return nil
}

// fixInputs are what config check reads beside the root file, as the working copy's files name
// them: the includes, each case's repo/<name> and setup_files, preference.repo (or pick.repo),
// and each test's and guard test's record_file. A file YAML can't read names nothing yet.
func fixInputs(dir, rootName string) []string {
	var out []string
	parse := func(name string) *yaml.Node {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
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
		if t := text(inc); t != "" {
			out = append(out, t)
			files = append(files, parse(t))
		}
	}
	for _, f := range files {
		for _, c := range items(get(f, "cases")) {
			if r := text(get(c, "repo")); r != "" {
				out = append(out, "repo/"+r)
			}
			if sf := text(get(c, "setup_files")); sf != "" {
				out = append(out, sf)
			}
		}
		for _, k := range []string{"preference", "pick"} {
			if r := text(get(get(f, k), "repo")); r != "" {
				out = append(out, r)
			}
		}
		for _, k := range []string{"tests", "guard_tests"} {
			for _, t := range items(get(f, k)) {
				if r := text(get(t, "record_file")); r != "" {
					out = append(out, r)
				}
			}
		}
	}
	return out
}
