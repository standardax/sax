package main

// config check --fix: the mechanical fixes config check can make by itself, each an edit of the
// source bytes at a finding's place, never a rewrite of the file: quoting a value that starts with
// {{ (V-YAML-TEMPLATE), quoting a scalar other YAML readers would retype (W-QUOTE), and renaming a
// misspelled key to the one it's closest to (V-UNKNOWN). None ever touches a key's class, local,
// a secret, guards, allow, expect_errors or a proof fact: a fix there could add authority or
// weaken a proof, so it stays the author's (docs/check/config-v2.md, "Fixes").

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/configv2"
)

// fixForbidden are the keys under which (or to which) no mechanical fix is made.
var fixForbidden = []string{"class", "local", "secret", "guards", "guard_tests", "allow", "expect_errors", "keys", "live",
	"verify", "advise", "criteria", "exercise", "reads", "calls", "app_calls", "state", "app_state", "response",
	"reply_mentions", "any", "not", "standard", "go_ahead"}

// fixableCodes are the findings --fix knows how to make.
var fixableCodes = []string{"V-YAML-TEMPLATE", "W-QUOTE", "V-UNKNOWN"}

// maxFixRounds bounds --fix's rounds: a template the decoder stops at is one finding a round.
const maxFixRounds = 50

// fixEdit is one edit: a span of a line of a file replaced.
type fixEdit struct {
	file       string // as the finding names it, relative to the config's folder
	line       int    // 1-based
	start, end int    // byte offsets in the line
	old, new   string
	code, why  string
	// before and after are the whole line, for the diff.
	before, after string
}

// pathKeys are a finding's path's keys: "cases[2].verify[0].body.zip" is cases, verify, body, zip.
func pathKeys(path string) []string {
	var out []string
	for _, part := range strings.Split(path, ".") {
		if i := strings.IndexByte(part, '['); i >= 0 {
			part = part[:i]
		}
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// forbidden reports whether any key is one no fix may touch.
func forbidden(keys ...string) bool {
	return slices.ContainsFunc(keys, func(k string) bool { return slices.Contains(fixForbidden, k) })
}

var keyLineRE = regexp.MustCompile(`^(\s*)(?:-\s+)*([A-Za-z0-9_.-]+)\s*:`)

// ancestorKeys are the block keys above line i (0-based) at col (1-based), nearest first: for a
// finding the decoder stopped at, which has no path.
func ancestorKeys(lines []string, i, col int) []string {
	var out []string
	indent := col - 1
	if m := keyLineRE.FindStringSubmatch(lines[i]); m != nil {
		out = append(out, m[2])
		indent = len(m[1])
	}
	for j := i - 1; j >= 0 && indent > 0; j-- {
		m := keyLineRE.FindStringSubmatch(lines[j])
		if m == nil {
			continue
		}
		keyCol := strings.Index(lines[j], m[2])
		if keyCol < indent {
			out = append(out, m[2])
			indent = keyCol
		}
	}
	return out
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

// inFlow reports whether col (0-based) on line sits inside a [ or { the line opens.
func inFlow(line string, col int) bool {
	depth := 0
	for _, c := range line[:col] {
		switch c {
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		}
	}
	return depth > 0
}

// singleQuoted is s as a YAML single-quoted scalar.
func singleQuoted(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

var didYouMeanRE = regexp.MustCompile(`^did you mean ([A-Za-z0-9_.-]+)\?$`)

// editFor is the edit that makes a finding's fix, or why it can't be made mechanically.
func editFor(d configv2.Diagnostic, lines []string) (fixEdit, string) {
	if d.Line < 1 || d.Line > len(lines) || d.Col < 1 {
		return fixEdit{}, "no place to edit"
	}
	line := lines[d.Line-1]
	col := d.Col - 1
	if col >= len(line) {
		return fixEdit{}, "no place to edit"
	}
	keys := pathKeys(d.Path)
	if d.Path == "" {
		keys = ancestorKeys(lines, d.Line-1, d.Col)
	}
	e := fixEdit{file: d.File, line: d.Line, code: d.Code}
	switch d.Code {
	case "V-YAML-TEMPLATE", "W-QUOTE":
		if forbidden(keys...) {
			return fixEdit{}, "it's under " + strings.Join(keys, " > ") + ": quote it yourself, if that's what you mean"
		}
		if c := line[col]; c == '\'' || c == '"' {
			return fixEdit{}, "already quoted"
		}
		e.start, e.end = col, scalarEnd(line, col, inFlow(line, col))
		e.old = line[e.start:e.end]
		if e.old == "" || d.Code == "V-YAML-TEMPLATE" && !strings.HasPrefix(e.old, "{{") {
			return fixEdit{}, "no value at its place"
		}
		e.new, e.why = singleQuoted(e.old), "quoted"
	case "V-UNKNOWN":
		m := didYouMeanRE.FindStringSubmatch(d.Fix)
		if m == nil {
			return fixEdit{}, "no single close key"
		}
		e.start, e.end = col, col
		for e.end < len(line) && line[e.end] != ':' && line[e.end] != ' ' && line[e.end] != '\t' {
			e.end++
		}
		e.old, e.new = line[e.start:e.end], m[1]
		rest := strings.TrimLeft(line[e.end:], " \t")
		if e.old == "" || !strings.HasPrefix(rest, ":") || strings.ContainsAny(e.old, `'"{}[],`) {
			return fixEdit{}, "no plain key at its place"
		}
		if forbidden(append(keys, e.old, e.new)...) {
			return fixEdit{}, "renaming " + e.old + " to " + m[1] + " touches a key no fix may: rename it yourself"
		}
		e.why = "renamed"
	default:
		return fixEdit{}, "not a mechanical fix"
	}
	return e, ""
}

// configFix is config check --fix: rounds of findings and their edits until nothing fixable is
// left, each round's edits checked by loading the config again (a fix must remove its finding and
// add none). --dry-run prints the edits as a diff and writes nothing.
func configFix(path string, dryRun bool, stdout, stderr io.Writer) int {
	if b, err := os.ReadFile(path); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	} else if v, _, err := configv2.DetectVersion(path, b); err == nil && v < 2 {
		fmt.Fprintln(stderr, "--fix fixes v2 configs (sax.yaml); this is a v1 config")
		return 2
	}
	dir := filepath.Dir(path)
	files := map[string][]byte{} // what the fixes changed, by name in dir
	var made []fixEdit
	var skipped []string
	read := func(name string) ([]byte, error) {
		if b, ok := files[name]; ok {
			return b, nil
		}
		return os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	}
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
	load := func() configv2.Diagnostics {
		_, ds := configv2.Load(filepath.Join(work, filepath.Base(path)))
		return ds
	}
	tried := map[string]bool{}
	before := load()
	for round := 0; round < maxFixRounds; round++ {
		var edits []fixEdit
		for _, d := range before {
			key := fmt.Sprintf("%s:%d:%d:%s", d.File, d.Line, d.Col, d.Code)
			if !slices.Contains(fixableCodes, d.Code) || tried[key] {
				continue
			}
			tried[key] = true
			b, err := read(d.File)
			if err != nil {
				skipped = append(skipped, fmt.Sprintf("%s: %v", d.String(), err))
				continue
			}
			e, why := editFor(d, strings.Split(string(b), "\n"))
			if why != "" {
				skipped = append(skipped, fmt.Sprintf("%s:%d:%d %s not fixed: %s", d.File, d.Line, d.Col, d.Code, why))
				continue
			}
			edits = append(edits, e)
		}
		if len(edits) == 0 {
			break
		}
		for _, e := range edits {
			b, _ := read(e.file)
			lines := strings.Split(string(b), "\n")
			l := lines[e.line-1]
			if e.end > len(l) || l[e.start:e.end] != e.old {
				continue // two edits on one line: the next round makes the other
			}
			lines[e.line-1] = l[:e.start] + e.new + l[e.end:]
			e.before, e.after = l, lines[e.line-1]
			nb := []byte(strings.Join(lines, "\n"))
			after, ok := checkFix(work, path, e, nb, before, load)
			if !ok {
				skipped = append(skipped, fmt.Sprintf("%s:%d:%d %s not fixed: the edit didn't remove the finding, or added another", e.file, e.line, e.start+1, e.code))
				restoreWork(work, e.file, b)
				continue
			}
			files[e.file], before = nb, after
			made = append(made, e)
		}
	}
	for _, e := range made {
		fmt.Fprintf(stdout, "--- %s\n+++ %s\n@@ -%d +%d @@ %s: %s %s\n-%s\n+%s\n", e.file, e.file, e.line, e.line, e.code, e.why, e.old, e.before, e.after)
	}
	for _, s := range skipped {
		fmt.Fprintln(stdout, s)
	}
	if len(made) == 0 {
		fmt.Fprintln(stdout, "no mechanical fixes")
	}
	if !dryRun {
		for _, name := range sortedKeys(files) {
			if err := writeInside(dir, name, files[name]); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
		if len(made) > 0 {
			fmt.Fprintf(stdout, "made %d fixes; run config check again\n", len(made))
		}
	} else if len(made) > 0 {
		fmt.Fprintf(stdout, "--dry-run: %d fixes, nothing written\n", len(made))
	}
	return 0
}

// checkFix writes an edit into the working copy and loads it: the edit holds when its finding is
// gone and nothing new is an error, except where the fix lets the reader see more: past a
// template the decoder stopped at (the rest of the file is read for the first time), or under a
// key a rename made known.
func checkFix(work, path string, e fixEdit, b []byte, before configv2.Diagnostics, load func() configv2.Diagnostics) (configv2.Diagnostics, bool) {
	if err := os.WriteFile(filepath.Join(work, filepath.FromSlash(e.file)), b, 0o600); err != nil {
		return nil, false
	}
	after := load()
	seen := map[string]int{}
	for _, d := range before {
		seen[d.Code+"\x00"+d.Path+"\x00"+d.Message]++
	}
	firstRead := e.code == "V-YAML-TEMPLATE" && decoderStopped(before)
	for _, d := range after {
		if d.File == e.file && d.Line == e.line && d.Col == e.start+1 && d.Code == e.code {
			return after, false // its finding is still there
		}
		k := d.Code + "\x00" + d.Path + "\x00" + d.Message
		if seen[k] > 0 {
			seen[k]--
			continue
		}
		switch {
		case firstRead, d.Level == configv2.Warning:
		case e.code == "V-UNKNOWN" && slices.Contains(pathKeys(d.Path), e.new):
		default:
			return after, false
		}
	}
	return after, true
}

// decoderStopped reports whether the findings are the decoder's alone (nothing past it was read).
func decoderStopped(ds configv2.Diagnostics) bool {
	return len(ds) > 0 && !slices.ContainsFunc(ds, func(d configv2.Diagnostic) bool {
		return d.Code != "V-YAML-TEMPLATE" && d.Code != "V-YAML"
	})
}

func restoreWork(work, name string, b []byte) {
	_ = os.WriteFile(filepath.Join(work, filepath.FromSlash(name)), b, 0o600)
}

// copyConfigDir copies the config's folder's YAML and JSON files (where includes live) into work.
func copyConfigDir(dir, work string) error {
	return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "runs") {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(work, rel), 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".yaml", ".yml", ".json":
		default:
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(work, rel), b, 0o600)
	})
}

func sortedKeys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
