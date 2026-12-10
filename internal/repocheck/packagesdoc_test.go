package repocheck

import (
	"bytes"
	"errors"
	"fmt"
	"go/build"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// docs/internals/packages.md is checked against the code. Its table of packages is written by
// hand: every package of the module has one row (its responsibility) and every row is a package.
// Each package's size and its imports from the module are a generated list at the end of the file,
// one entry per package with a blank line between entries, so two pull requests that change
// different packages change lines git merges apart. go generate ./... (sax.go) rewrites the list
// with -update; a size is rewritten only once it's off by more than a quarter of the package's
// lines of Go outside tests (or 40 lines), so a change rewrites only the entries it moved.

const (
	packagesDoc = "docs/internals/packages.md"
	genBegin    = "<!-- generated: begin (go generate ./... writes this list; don't edit it) -->"
	genEnd      = "<!-- generated: end -->"
)

// modulePackage is one package of this module: its non-test lines, and its imports from this
// module, named as the docs name them.
type modulePackage struct {
	lines int
	deps  []string
}

// depName is how packages.md names a package of this module by its path from the root:
// internal/ dropped from imports, "sax" for the root.
func depName(rel string) string {
	if rel == "." || rel == "" {
		return "sax"
	}
	return strings.TrimPrefix(rel, "internal/")
}

// modulePackages reads every package under the module's root but examples/, images/ (the
// images' own tools), backends/, testdata and hidden folders, keyed by path from the root ("."
// for the root).
func modulePackages(t *testing.T) map[string]modulePackage {
	t.Helper()
	const module = "github.com/standardax/sax"
	out := map[string]modulePackage{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if p != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || p == "examples" || p == "images" || p == "backends") {
			return filepath.SkipDir
		}
		bp, err := build.Default.ImportDir(p, 0)
		if err != nil {
			return nil // no Go files here
		}
		var mp modulePackage
		for _, f := range bp.GoFiles {
			b, err := os.ReadFile(filepath.Join(p, f))
			if err != nil {
				return err
			}
			mp.lines += bytes.Count(b, []byte("\n"))
		}
		for _, imp := range bp.Imports {
			if imp == module || strings.HasPrefix(imp, module+"/") {
				mp.deps = append(mp.deps, depName(strings.TrimPrefix(strings.TrimPrefix(imp, module), "/")))
			}
		}
		sort.Strings(mp.deps)
		out[filepath.ToSlash(p)] = mp
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// sizeCell reads a size: "250", "1.2k", "~21k".
func sizeCell(s string) (int, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "~")
	mult := 1.0
	if strings.HasSuffix(s, "k") {
		s, mult = strings.TrimSuffix(s, "k"), 1000
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return int(f * mult), true
}

// sizeText is how the list writes n lines: tens under 1,000, a tenth of a thousand under
// 10,000, thousands above.
func sizeText(n int) string {
	switch {
	case n < 1000:
		return strconv.Itoa(int(math.Round(float64(n)/10) * 10))
	case n < 10000:
		return strconv.FormatFloat(math.Round(float64(n)/100)/10, 'f', -1, 64) + "k"
	default:
		return fmt.Sprintf("~%dk", int(math.Round(float64(n)/1000)))
	}
}

// closeEnough reports whether a written size still stands for a package of lines lines.
func closeEnough(written string, lines int) bool {
	n, ok := sizeCell(written)
	return ok && math.Abs(float64(n-lines)) <= math.Max(0.25*float64(lines), 40)
}

var (
	// tableRow is one row of the hand-written table: the package and its one responsibility cell.
	tableRow = regexp.MustCompile("^\\| `([^`]+)`(?: \\(root\\))? \\| [^|]+ \\|$")
	// genEntry is one entry of the generated list.
	genEntry = regexp.MustCompile("^- `([^`]+)`(?: \\(root\\))?: (\\S+) lines; imports (.*)\\.$")
)

// relPath is a package's path from the root as the docs name it: "." for "sax".
func relPath(name string) string {
	if name == "sax" {
		return "."
	}
	return name
}

// splitGenerated cuts packages.md at its generated list's markers.
func splitGenerated(doc string) (before, body, after string, err error) {
	if strings.Count(doc, genBegin) != 1 || strings.Count(doc, genEnd) != 1 {
		return "", "", "", errors.New("packages.md needs exactly one pair of the generated list's markers")
	}
	i, j := strings.Index(doc, genBegin), strings.Index(doc, genEnd)
	if j < i {
		return "", "", "", errors.New("packages.md's generated list ends before it begins")
	}
	return doc[:i], doc[i+len(genBegin) : j], doc[j+len(genEnd):], nil
}

// genEntries reads the list's entries by path: each package's whole line, and its size.
func genEntries(body string) (lines, sizes map[string]string) {
	lines, sizes = map[string]string{}, map[string]string{}
	for _, l := range strings.Split(body, "\n") {
		if m := genEntry.FindStringSubmatch(l); m != nil {
			lines[relPath(m[1])], sizes[relPath(m[1])] = l, m[2]
		}
	}
	return lines, sizes
}

// genLine writes one package's entry, keeping its old size while it's close enough.
func genLine(rel string, p modulePackage, oldSize string) string {
	name := "`" + rel + "`"
	if rel == "." {
		name = "`sax` (root)"
	}
	size := oldSize
	if !closeEnough(size, p.lines) {
		size = sizeText(p.lines)
	}
	deps := "nothing from the module"
	if len(p.deps) > 0 {
		deps = strings.Join(p.deps, ", ")
	}
	return fmt.Sprintf("- %s: %s lines; imports %s.", name, size, deps)
}

// regenerate rewrites packages.md's generated list from pkgs, sorted by path, root first.
func regenerate(doc string, pkgs map[string]modulePackage) (string, error) {
	before, body, after, err := splitGenerated(doc)
	if err != nil {
		return "", err
	}
	_, sizes := genEntries(body)
	rels := make([]string, 0, len(pkgs))
	for rel := range pkgs {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	entries := make([]string, len(rels))
	for i, rel := range rels {
		entries[i] = genLine(rel, pkgs[rel], sizes[rel])
	}
	return before + genBegin + "\n\n" + strings.Join(entries, "\n\n") + "\n\n" + genEnd + after, nil
}

// tableRows reads the hand-written table under "## Packages": each row's package, and the lines
// in it that look like a package's row but aren't one row with one responsibility cell.
func tableRows(doc string) (rows, bad []string) {
	i := strings.Index(doc, "\n## Packages\n")
	if i < 0 {
		return nil, []string{"no \"## Packages\" section"}
	}
	section := doc[i+1:]
	if j := strings.Index(section[1:], "\n## "); j >= 0 {
		section = section[:j+1]
	}
	for _, l := range strings.Split(section, "\n") {
		if !strings.HasPrefix(l, "| `") {
			continue
		}
		if m := tableRow.FindStringSubmatch(l); m != nil {
			rows = append(rows, m[1])
		} else {
			bad = append(bad, l)
		}
	}
	return rows, bad
}

func TestPackagesDoc(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile(packagesDoc)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	pkgs := modulePackages(t)
	want, err := regenerate(doc, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	if *updateGolden && want != doc {
		if err := os.WriteFile(packagesDoc, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		doc = want
	}
	if want != doc {
		_, body, _, _ := splitGenerated(doc)
		_, wbody, _, _ := splitGenerated(want)
		got, _ := genEntries(body)
		wexp, _ := genEntries(wbody)
		for rel, w := range wexp {
			if got[rel] != w {
				t.Errorf("packages.md's generated list: %s should read %q", rel, w)
			}
		}
		for rel := range got {
			if _, ok := wexp[rel]; !ok {
				t.Errorf("packages.md's generated list has %s, which isn't a package of the module", rel)
			}
		}
		t.Errorf("packages.md's generated list is out of date: run go generate ./...")
	}
	rows, bad := tableRows(doc)
	if len(rows) < 20 {
		t.Fatalf("only %d package rows found in packages.md's table; is the pattern right?", len(rows))
	}
	for _, l := range bad {
		t.Errorf("packages.md's table: a row should be | `package` | responsibility |: %.80s", l)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		rel := relPath(r)
		if seen[rel] {
			t.Errorf("packages.md's table has two rows for %s", r)
		}
		seen[rel] = true
		if _, ok := pkgs[rel]; !ok {
			t.Errorf("packages.md has a row for %s, which isn't a package of the module", r)
		}
	}
	var missing []string
	for rel := range pkgs {
		if !seen[rel] {
			missing = append(missing, rel)
		}
	}
	sort.Strings(missing)
	for _, rel := range missing {
		t.Errorf("packages.md has no row for %s (%s lines): write its responsibility by hand", rel, sizeText(pkgs[rel].lines))
	}
}

// The list's sizes read and write alike.
func TestPackagesDocCells(t *testing.T) {
	for in, want := range map[string]int{"250": 250, "1.2k": 1200, "~21k": 21000, " 80 ": 80} {
		if got, ok := sizeCell(in); !ok || got != want {
			t.Errorf("sizeCell(%q) = %d, %v", in, got, ok)
		}
	}
	for n, want := range map[int]string{67: "70", 1825: "1.8k", 9924: "9.9k", 21129: "~21k"} {
		if got := sizeText(n); got != want {
			t.Errorf("sizeText(%d) = %q, want %q", n, got, want)
		}
	}
}

// The generated list keeps a size still close to the code, rewrites one that isn't and every
// import list, separates entries with a blank line, writes the root as sax, and is stable.
func TestPackagesDocRegenerate(t *testing.T) {
	doc := "# Packages\n\n" + genBegin + "\n\n" +
		"- `sax` (root): ~16k lines; imports rec.\n\n" +
		"- `internal/a`: 900 lines; imports nothing from the module.\n\n" +
		"- `internal/b`: 100 lines; imports rec.\n\n" +
		genEnd + "\nafter\n"
	pkgs := map[string]modulePackage{
		".":          {lines: 16900, deps: []string{"a", "rec"}},
		"internal/a": {lines: 1000},                     // within a quarter: 900 stays
		"internal/b": {lines: 400, deps: []string{"a"}}, // past it: rewritten
		"internal/c": {lines: 50},                       // new
	}
	got, err := regenerate(doc, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Packages\n\n" + genBegin + "\n\n" +
		"- `sax` (root): ~16k lines; imports a, rec.\n\n" +
		"- `internal/a`: 900 lines; imports nothing from the module.\n\n" +
		"- `internal/b`: 400 lines; imports a.\n\n" +
		"- `internal/c`: 50 lines; imports nothing from the module.\n\n" +
		genEnd + "\nafter\n"
	if got != want {
		t.Fatalf("regenerate:\n%s\nwant:\n%s", got, want)
	}
	if again, _ := regenerate(got, pkgs); again != got {
		t.Errorf("regenerate isn't stable:\n%s", again)
	}
	for _, bad := range []string{"no markers", genEnd + genBegin, genBegin + genBegin + genEnd} {
		if _, err := regenerate(bad, pkgs); err == nil {
			t.Errorf("regenerate(%q) took bad markers", bad)
		}
	}
}

// The table's rows are read only under "## Packages", and a row with more cells is refused.
func TestPackagesDocTable(t *testing.T) {
	doc := "## Types\n\n| `Case` | `sax.go` | A task. |\n\n## Packages\n\n| Package | Responsibility |\n|---|---|\n" +
		"| `sax` (root) | The API. |\n| `internal/rec` | 920 | Records. | — |\n\n## Next\n\n| `x` | y |\n"
	rows, bad := tableRows(doc)
	if strings.Join(rows, ",") != "sax" || len(bad) != 1 {
		t.Errorf("tableRows = %q, bad %q", rows, bad)
	}
}
