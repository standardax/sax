package main

// config check --fix: the mechanical fixes config check can make by itself, each an edit of the
// source bytes at a finding's place, never a rewrite of the file. A fix is made only in the
// places an allowlist names: text a case's task or summary holds, a setup or teardown step's body,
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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/standardax/sax/internal/configv2"
)

// fixContexts are the key paths a quoting fix may edit: "*" is any list item or key, "**" any
// depth. A setup or teardown step's body is text the vendor gets; a case's task, its versions,
// summary and follow-up are text the agent gets.
var fixContexts = [][]string{
	{"cases", "*", "task"}, {"cases", "*", "task", "*"}, {"cases", "*", "task", "*", "*"}, {"cases", "*", "summary"},
	{"cases", "*", "follow_up"}, {"cases", "*", "setup", "*", "body", "**"}, {"cases", "*", "teardown", "*", "body", "**"},
}

// renameTargets are the keys a rename may make, by where the key sits: text the agent or a
// report reads, never a key that adds authority or decides anything.
var renameTargets = map[string][]string{
	"":        {"product"},
	"cases.*": {"task", "summary", "docs"},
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
		if i := strings.LastIndex(e.old, "}}"); i < 0 || strings.ContainsAny(e.old[i+2:], ",[]{}#") || strings.Contains(e.old[i+2:], ": ") {
			return "the value holds more than text after the template: quote it yourself"
		}
		return ""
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

// configFix is config check --fix: one fix a round, each checked against the allowlist in the
// parsed file and by checking the config again (it must remove its finding and add no error),
// until nothing fixable is left. --dry-run prints the edits as a diff and writes nothing.
func configFix(path string, dryRun bool, stdout, stderr io.Writer) int {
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
	if err := copyConfigDir(dir, work); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	read := func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(work, filepath.FromSlash(name))) }
	check := func() configv2.Diagnostics { return checkDiagnostics(filepath.Join(work, filepath.Base(path))) }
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
	for _, e := range made {
		fmt.Fprintf(stdout, "--- %s\n+++ %s\n@@ -%d +%d @@ %s: %s %s\n-%s\n+%s\n", e.file, e.file, e.line, e.line, e.code, e.why, e.old, e.before, e.after)
	}
	for _, s := range skipped {
		fmt.Fprintln(stdout, s)
	}
	switch {
	case len(made) == 0:
		fmt.Fprintln(stdout, "no mechanical fixes")
	case dryRun:
		fmt.Fprintf(stdout, "--dry-run: %d fixes, nothing written\n", len(made))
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
		if err := writeAllInside(dir, names, files); err != nil {
			fmt.Fprintln(stderr, err, "(nothing written)")
			return 1
		}
		fmt.Fprintf(stdout, "made %d fixes; checking the config again\n", len(made))
	}
	return 0
}

// writeAllInside writes every file or none: each to a new file beside it first, then each moved
// over its original (a link or a non-plain file is refused before anything moves).
func writeAllInside(dir string, names []string, files map[string][]byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var temps []string
	defer func() {
		for _, t := range temps {
			_ = root.Remove(t)
		}
	}()
	for _, name := range names {
		fi, err := root.Lstat(name)
		if err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("%s isn't a plain file", name)
		}
		tmp := name + ".sax-fix"
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
		if err != nil {
			return err
		}
		temps = append(temps, tmp)
		_, werr := f.Write(files[name])
		if cerr := f.Close(); werr != nil || cerr != nil {
			return fmt.Errorf("writing %s: %v", tmp, errors.Join(werr, cerr))
		}
	}
	for i, name := range names {
		if err := root.Rename(temps[i], name); err != nil {
			return err
		}
	}
	temps = nil
	return nil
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

// copyConfigDir copies the config's folder into work: what config check reads (its files up to
// 4 MiB), never a link, a hidden folder, node_modules or a run folder.
func copyConfigDir(dir, work string) error {
	return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			if rel != "." && (d.Name() == ".git" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(work, rel), 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if fi, err := d.Info(); err != nil {
			return err
		} else if fi.Size() > 4<<20 {
			return fmt.Errorf("%s is over 4 MiB: --fix checks its edits on a copy of the config's folder", rel)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(work, rel), b, 0o600)
	})
}
