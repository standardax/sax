package repocheck

import (
	"bytes"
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

// docs/internals/packages.md's table of packages is checked against the code: every package of
// the module has a row and every row a package, each row's "Depends on" is the package's imports
// from this module (outside its tests), and each "Size" is within a quarter of its lines of Go
// outside tests. go test ./internal/repocheck -run TestPackagesDoc -update rewrites every row's
// size and dependencies from the code; a new package's row (its responsibility) is written by hand.

// modulePackage is one package of this module: its path from the module's root ("sax" for the
// root), its non-test lines, and its imports from this module, named as the table names them.
type modulePackage struct {
	lines int
	deps  []string
}

// depName is how packages.md names a package of this module by its path from the root:
// internal/ dropped in "Depends on", "sax" for the root (and "internal/sax" kept whole).
func depName(rel string) string {
	if rel == "." || rel == "" {
		return "sax"
	}
	if rel == "internal/sax" {
		return rel
	}
	return strings.TrimPrefix(rel, "internal/")
}

// modulePackages reads every package under the module's root but examples/, images/ (the
// images' own tools), testdata and hidden folders.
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

// sizeCell reads a table's size: "250", "1.2k", "~21k lines".
func sizeCell(s string) (int, bool) {
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "~"), " lines")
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

// sizeText is how the table writes n lines: tens under 1,000, a tenth of a thousand under
// 10,000, thousands above.
func sizeText(n int) string {
	switch {
	case n < 1000:
		return strconv.Itoa(int(math.Round(float64(n)/10) * 10))
	case n < 10000:
		return strconv.FormatFloat(math.Round(float64(n)/100)/10, 'f', -1, 64) + "k"
	default:
		return fmt.Sprintf("~%dk lines", int(math.Round(float64(n)/1000)))
	}
}

var (
	tableRow    = regexp.MustCompile("(?m)^\\| `([^`]+)`(?: \\(root\\))? \\| ([^|]+) \\| .* \\| ([^|]+) \\|$")
	parenthesis = regexp.MustCompile(`\s*\([^)]*\)`)
)

// depsCell reads "rec, verdict, proxy (its guard type)" or "—" as sorted names.
func depsCell(s string) []string {
	s = strings.TrimSpace(parenthesis.ReplaceAllString(s, ""))
	if s == "—" || s == "" {
		return nil
	}
	var out []string
	for _, d := range strings.Split(s, ",") {
		out = append(out, strings.TrimSpace(d))
	}
	sort.Strings(out)
	return out
}

func TestPackagesDoc(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("docs/internals/packages.md")
	if err != nil {
		t.Fatal(err)
	}
	pkgs := modulePackages(t)
	rows := tableRow.FindAllStringSubmatch(string(b), -1)
	if len(rows) < 20 {
		t.Fatalf("only %d package rows found; is the pattern right?", len(rows))
	}
	if *updateGolden {
		text := tableRow.ReplaceAllStringFunc(string(b), func(row string) string {
			r := tableRow.FindStringSubmatch(row)
			rel := r[1]
			if rel == "sax" {
				rel = "."
			}
			p, ok := pkgs[rel]
			if !ok {
				return row
			}
			deps := strings.Join(p.deps, ", ")
			if deps == "" {
				deps = "—"
			}
			cells := strings.Split(row, " | ")
			cells[1] = sizeText(p.lines)
			cells[len(cells)-1] = deps + " |"
			return strings.Join(cells, " | ")
		})
		if err := os.WriteFile("docs/internals/packages.md", []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		b = []byte(text)
		rows = tableRow.FindAllStringSubmatch(text, -1)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		rel := r[1]
		if rel == "sax" {
			rel = "."
		}
		seen[rel] = true
		p, ok := pkgs[rel]
		if !ok {
			t.Errorf("packages.md has a row for %s, which isn't a package of the module", r[1])
			continue
		}
		if n, ok := sizeCell(r[2]); !ok || math.Abs(float64(n-p.lines)) > math.Max(0.25*float64(p.lines), 40) {
			t.Errorf("packages.md: %s's size is %q; it has %d lines outside tests: write %s", r[1], strings.TrimSpace(r[2]), p.lines, sizeText(p.lines))
		}
		if got, want := depsCell(r[3]), p.deps; strings.Join(got, ", ") != strings.Join(want, ", ") {
			w := strings.Join(want, ", ")
			if w == "" {
				w = "—"
			}
			t.Errorf("packages.md: %s depends on %q; its imports from the module are: %s", r[1], strings.Join(got, ", "), w)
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
		t.Errorf("packages.md has no row for %s (%s lines, depends on %s)", rel, sizeText(pkgs[rel].lines), strings.Join(pkgs[rel].deps, ", "))
	}
}

// The table's sizes read and write alike, and a cell's notes don't count as dependencies.
func TestPackagesDocCells(t *testing.T) {
	for in, want := range map[string]int{"250": 250, "1.2k": 1200, "~21k lines": 21000, " 80 ": 80} {
		if got, ok := sizeCell(in); !ok || got != want {
			t.Errorf("sizeCell(%q) = %d, %v", in, got, ok)
		}
	}
	for n, want := range map[int]string{67: "70", 1825: "1.8k", 9924: "9.9k", 21129: "~21k lines"} {
		if got := sizeText(n); got != want {
			t.Errorf("sizeText(%d) = %q, want %q", n, got, want)
		}
	}
	if got := depsCell("rec, proxy (its guard type), mcpauth (`mcp-auth`)"); strings.Join(got, ",") != "mcpauth,proxy,rec" {
		t.Errorf("depsCell = %q", got)
	}
	if got := depsCell(" — "); got != nil {
		t.Errorf("depsCell(—) = %q", got)
	}
}
