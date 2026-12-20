package repocheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
)

// The docs are a router: a README per reader under a word budget, topic files below them. These
// tests keep them true to the code: links resolve, the API names they use exist, every guarantee
// names a test that exists, and every example is a validated suite.

// docFiles are the Markdown files the docs checks read, slash-separated from the module's root:
// the root's, docs/, skills/ and examples/, and .github/SECURITY.md, which GitHub shows from there.
func docFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, root := range []string{".", "docs", "skills", "examples"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != root && (root == "." || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, ".md") {
				out = append(out, filepath.ToSlash(p))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return append(out, ".github/SECURITY.md")
}

// exportedNames are a package directory's exported top-level names, and every exported method
// and field name of its types.
func exportedNames(t *testing.T, dir string) (top, members map[string]bool) {
	t.Helper()
	top, members = map[string]bool{}, map[string]bool{}
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		for _, f := range p.Files {
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if !d.Name.IsExported() {
						continue
					}
					if d.Recv == nil {
						top[d.Name.Name] = true
					} else {
						members[d.Name.Name] = true
					}
				case *ast.GenDecl:
					for _, sp := range d.Specs {
						switch sp := sp.(type) {
						case *ast.TypeSpec:
							top[sp.Name.Name] = sp.Name.IsExported()
							var fields *ast.FieldList // a struct's fields, an interface's methods
							switch ty := sp.Type.(type) {
							case *ast.StructType:
								fields = ty.Fields
							case *ast.InterfaceType:
								fields = ty.Methods
							}
							if fields != nil {
								for _, fl := range fields.List {
									for _, n := range fl.Names {
										members[n.Name] = n.IsExported()
									}
								}
							}
						case *ast.ValueSpec:
							for _, n := range sp.Names {
								top[n.Name] = n.IsExported()
							}
						}
					}
				}
			}
		}
	}
	return top, members
}

var (
	mdLink    = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	mdHeading = regexp.MustCompile("(?m)^#{1,6} +(.+?) *$")
	fence     = regexp.MustCompile("(?ms)^```.*?^```")
	qualified = regexp.MustCompile(`\b(sax|saxtest|checks|results|checkconfig|scan|saxconfig|ready|apianswer)\.([A-Z][A-Za-z0-9]*)`)
	mdMethod  = regexp.MustCompile(`([A-Za-z0-9_)\]]*)\.([A-Z][A-Za-z0-9]*)\(`)
	runCmd    = regexp.MustCompile("go run ./cmd/\\S+ ([a-z]+(?:-[a-z]+)*)(?: ([a-z]+(?:-[a-z]+)*))?")
	wordRE    = regexp.MustCompile(`\S+`)
)

// slug is GitHub's anchor for a heading: lowercase, punctuation but - and _ dropped, spaces as -.
func slug(h string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(h) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func anchors(text string) map[string]bool {
	a := map[string]bool{}
	for _, m := range mdHeading.FindAllStringSubmatch(fence.ReplaceAllString(text, ""), -1) {
		s := slug(m[1])
		for n := 0; a[s]; n++ {
			s = slug(m[1]) + "-" + strconv.Itoa(n+1)
		}
		a[s] = true
	}
	return a
}

// stdPackages are the standard library's import paths, internal and vendored ones aside.
func stdPackages(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("go", "list", "std").Output()
	if err != nil {
		t.Fatalf("go list std: %v", err)
	}
	var ps []string
	for _, p := range strings.Fields(string(out)) {
		if !strings.Contains(p, "internal") && !strings.HasPrefix(p, "vendor/") {
			ps = append(ps, p)
		}
	}
	return ps
}

// rawMain is the prefix of a raw link to a file on main: the skills loaded from a URL link this way.
const rawMain = "https://raw.githubusercontent.com/standardax/sax/main/"

// TestSkillLinksAbsolute: the sax skill is loaded from a URL, where a relative link resolves against that URL, not
// the repository, so its files link only absolutely (rawMain) or within the page (#anchor).
func TestSkillLinksAbsolute(t *testing.T) {
	chdirRoot(t)
	files, err := filepath.Glob("skills/sax/*.md")
	if err != nil || len(files) < 5 {
		t.Fatalf("found %d skill files (%v)", len(files), err)
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range mdLink.FindAllStringSubmatch(fence.ReplaceAllString(string(b), ""), -1) {
			switch {
			case !strings.Contains(m[1], "://") && !strings.HasPrefix(m[1], "#"):
				t.Errorf("%s links to %s: link with %s<path> so it resolves from a URL", name, m[1], rawMain)
			case (strings.Contains(m[1], "github.com/standardax/sax/") || strings.Contains(m[1], "githubusercontent.com/standardax/sax/")) &&
				!strings.HasPrefix(m[1], rawMain):
				t.Errorf("%s links to %s: link sax's own files with %s<path>, which TestDocs checks", name, m[1], rawMain)
			case m[1] == rawMain || strings.HasPrefix(m[1], rawMain+"#"):
				t.Errorf("%s links to %s: name a file", name, m[1])
			}
		}
	}
}

// TestDocs: every relative or raw-main link (and its #anchor) resolves, every sax.X, saxtest.X, checks.X,
// results.X, checkconfig.X and scan.X names an exported identifier, every method a recipe calls exists on
// some sax type, every "go run ./cmd/<suite> <command>" is one of Main's commands, and the routers
// keep to their word budgets.
func TestDocs(t *testing.T) {
	chdirRoot(t)
	saxTop, saxMembers := exportedNames(t, ".")
	pkgTop := map[string]map[string]bool{"sax": saxTop}
	for _, p := range []string{"saxtest", "checks", "results", "checkconfig", "scan", "saxconfig", "ready", "apianswer"} {
		var members map[string]bool
		pkgTop[p], members = exportedNames(t, p)
		if p == "saxtest" { // a saxtest.Result's methods are called in recipes too
			for m := range members {
				saxMembers[m] = saxMembers[m] || members[m]
			}
		}
	}
	commands := map[string]bool{}
	for _, c := range cli.Commands() {
		commands[strings.Fields(cli.CommandWords(c))[0]] = true // a suite's binary takes run as test
	}
	// Receivers in recipes that aren't sax's: the standard library's packages (every one, by its
	// name), sax's own package names, and *testing.T's methods.
	foreign := map[string]bool{"sax": true, "saxtest": true, "checks": true, "results": true, "checkconfig": true, "scan": true, "saxconfig": true, "ready": true, "apianswer": true,
		"Fatal": true, "Fatalf": true, "Error": true, "Errorf": true}
	for _, p := range stdPackages(t) {
		foreign[path.Base(p)] = true
	}
	if !foreign["bytes"] || !foreign["slices"] || !foreign["json"] {
		t.Fatalf("the standard library's package names weren't read")
	}
	files := docFiles(t)
	if len(files) < 20 {
		t.Fatalf("only %d docs found", len(files))
	}
	cache := map[string]map[string]bool{}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		for _, m := range mdLink.FindAllStringSubmatch(fence.ReplaceAllString(text, ""), -1) {
			target := m[1]
			dir := filepath.Dir(name)
			if rel, ok := strings.CutPrefix(target, rawMain); ok {
				target, dir = rel, "." // a raw link to main: checked as a path from the repository's root
				if f, _, _ := strings.Cut(rel, "#"); filepath.Clean(f) != f || strings.HasPrefix(f, "..") {
					t.Errorf("%s links to %s: a raw link names a file inside the repository, with no . or ..", name, m[1])
					continue
				} else if st, err := os.Stat(f); err == nil && st.IsDir() {
					t.Errorf("%s links to %s: a raw link to a folder is a 404; name a file", name, m[1])
					continue
				}
			} else if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			file, frag, _ := strings.Cut(target, "#")
			path := name
			if file != "" {
				path = filepath.ToSlash(filepath.Join(dir, file))
				if _, err := os.Stat(path); err != nil {
					t.Errorf("%s links to %s, which doesn't exist", name, target)
					continue
				}
			}
			if frag == "" || !strings.HasSuffix(path, ".md") {
				continue
			}
			if cache[path] == nil {
				tb, _ := os.ReadFile(path)
				cache[path] = anchors(string(tb))
			}
			if !cache[path][frag] {
				t.Errorf("%s links to %s: %s has no heading #%s", name, target, path, frag)
			}
		}
		for _, m := range qualified.FindAllStringSubmatch(text, -1) {
			if !pkgTop[m[1]][m[2]] {
				t.Errorf("%s names %s.%s, which package %s doesn't export", name, m[1], m[2], m[1])
			}
		}
		// Where readers call sax's API (internals and extension docs call internal packages').
		if !strings.HasPrefix(name, "docs/internals/") && !strings.HasPrefix(name, "docs/extend/") {
			for _, m := range mdMethod.FindAllStringSubmatch(text, -1) {
				if foreign[m[1]] || foreign[m[2]] {
					continue
				}
				if !saxMembers[m[2]] && !saxTop[m[2]] {
					t.Errorf("%s calls .%s(, which no sax type has", name, m[2])
				}
			}
		}
		for _, m := range runCmd.FindAllStringSubmatch(text, -1) {
			if !commands[m[1]] {
				t.Errorf("%s runs the command %q, which sax.Main doesn't have", name, m[1])
			} else if m[1] == "test" && m[2] != "" {
				if _, _, err := cli.ResolveCommand([]string{m[1], m[2]}); err != nil {
					t.Errorf("%s runs %q: %v", name, m[0], err)
				}
			}
		}
		budget := 0
		switch {
		case name == "README.md":
			// 1,300: the front page of the public repository also holds install, a quickstart,
			// costs and the prompt a user pastes into their coding agent; the detail stays in docs/.
			budget = 1300
		case strings.HasPrefix(name, "docs/") && strings.HasSuffix(name, "/README.md"):
			budget = 1500
		}
		if n := len(wordRE.FindAllString(text, -1)); budget > 0 && n > budget {
			t.Errorf("%s has %d words, over its budget of %d (internal/repocheck/docs_test.go): move detail into a topic file", name, n, budget)
		}
	}
}

// testNames are every Test function in the module's test files, whatever their build tags.
func testNames(t *testing.T) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	re := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(`)
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != "." && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(p, "_test.go") {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				names[m[1]] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// TestGuaranteesNameRealTests: every promise in docs/guarantees.md (a list item) names at least
// one test, and every test it names exists.
func TestGuaranteesNameRealTests(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("docs/guarantees.md")
	if err != nil {
		t.Fatal(err)
	}
	tests := testNames(t)
	named := regexp.MustCompile("`(Test[A-Za-z0-9_]+)`")
	text := string(b)
	n := 0
	for _, item := range listItems(text) {
		n++
		if !named.MatchString(item) {
			t.Errorf("guarantees.md: a promise names no test: %.80q", item)
		}
	}
	if n < 15 {
		t.Errorf("guarantees.md: only %d promises found; is the pattern right?", n)
	}
	for _, m := range named.FindAllStringSubmatch(text, -1) {
		if !tests[m[1]] {
			t.Errorf("guarantees.md names %s, which no test file declares", m[1])
		}
	}
}

// A promise's test runs in the required fast CI job (go test -short): no test docs/guarantees.md
// names skips under testing.Short().
func TestGuaranteeTestsDontSkipShort(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("docs/guarantees.md")
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for _, m := range regexp.MustCompile("`(Test[A-Za-z0-9_]+)`").FindAllStringSubmatch(string(b), -1) {
		named[m[1]] = true
	}
	fn := regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	n := 0
	err = filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, "_test.go") {
			return err
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := string(src)
		locs := fn.FindAllStringSubmatchIndex(s, -1)
		for _, l := range locs {
			end := len(s)
			if i := strings.Index(s[l[0]:], "\n}\n"); i >= 0 {
				end = l[0] + i // the function's closing brace
			}
			if name := s[l[2]:l[3]]; strings.Contains(s[l[0]:end], "if testing.Short() {") {
				n++
				if named[name] {
					t.Errorf("%s: %s skips under -short, but docs/guarantees.md names it: it must run in the fast job", p, name)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Error("no test asks testing.Short(): is the pattern right?")
	}
}

// listItems are a Markdown text's top-level list items ("- " at a line's start), each running to
// the next item or a blank line.
func listItems(text string) []string {
	var items []string
	cur := -1
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "- "):
			items = append(items, line)
			cur = len(items) - 1
		case strings.TrimSpace(line) == "":
			cur = -1
		case cur >= 0:
			items[cur] += "\n" + line
		}
	}
	return items
}

// Every item is read, consecutive ones included (a pattern that consumed the next item's "- "
// skipped every second one), and an item ends at a blank line.
func TestListItems(t *testing.T) {
	got := listItems("intro\n- one `TestA`\n  more\n- two\n- three `TestC`\n\nprose\n- four")
	want := []string{"- one `TestA`\n  more", "- two", "- three `TestC`", "- four"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("listItems = %q, want %q", got, want)
	}
}

// TestExamplesValidate: every example is a suite whose own tests validate it offline
// (saxtest.Validate) and pin its manifest, so go test ./... compiles and validates each.
func TestExamplesValidate(t *testing.T) {
	chdirRoot(t)
	dirs, err := os.ReadDir("examples")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range dirs {
		// ci is a workflow, check a vendor.json and v2 configs (sax.yaml), not suites: their own
		// tests check them (check's in cmd/internal/saxcmd, TestExampleConfigValidates; v2's in
		// internal/configv2 and saxconfig, TestV2AcmeMail).
		if !d.IsDir() || d.Name() == "ci" || d.Name() == "check" || d.Name() == "v2" {
			continue
		}
		n++
		b, err := os.ReadFile(filepath.Join("examples", d.Name(), "suite_test.go"))
		if err != nil {
			t.Errorf("examples/%s has no suite_test.go", d.Name())
			continue
		}
		for _, want := range []string{"saxtest.Validate(", "testdata/manifest.golden"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("examples/%s/suite_test.go doesn't call %s", d.Name(), want)
			}
		}
		if _, err := os.Stat(filepath.Join("examples", d.Name(), "cmd", d.Name(), "main.go")); err != nil {
			t.Errorf("examples/%s has no cmd/%s/main.go", d.Name(), d.Name())
		}
	}
	if n < 5 {
		t.Errorf("only %d examples", n)
	}
}

// htmlLineRE is a Markdown line, indentation aside, that starts with a block-level HTML tag
// (CommonMark's HTML block kinds 1 and 6: <dir>, </div>, <pre>): such a line starts an HTML block
// even in the middle of a paragraph, which tools that render these docs refuse. Placeholders
// that aren't HTML's block tags (<name>, <file>) and autolinks don't match.
var htmlLineRE = regexp.MustCompile(`(?i)^ {0,3}</?(address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|h[1-6]|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|nav|noframes|ol|optgroup|option|p|param|search|section|summary|table|tbody|td|tfoot|th|thead|title|tr|track|ul|script|pre|style|textarea)(\s|/?>|$)`)

// No doc line outside a code block starts with a block-level HTML tag: a wrapped line that begins
// "<dir>" is an HTML block to a Markdown renderer. Put the tag in backticks or wrap the line elsewhere.
func TestNoDocLineStartsWithHTML(t *testing.T) {
	for line, want := range map[string]bool{"  <dir>`'s calibration": true, "</div>": true, "<PRE>": true, "<name>@<version>": false,
		"<https://example.com>": false, "<!-- generated -->": false, "    <div>": false} {
		if htmlLineRE.MatchString(line) != want {
			t.Errorf("%q: matched %v", line, !want)
		}
	}
	chdirRoot(t)
	for _, name := range docFiles(t) {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		fence := ""
		for i, line := range strings.Split(string(b), "\n") {
			trimmed := strings.TrimLeft(line, " ")
			if f := fenceOf(trimmed); fence == "" && f != "" {
				fence = f // an opening fence may carry an info string
				continue
			} else if fence != "" && f != "" && f[0] == fence[0] && len(f) >= len(fence) && strings.TrimSpace(trimmed) == f {
				fence = "" // a closing fence holds nothing but its marks
				continue
			}
			if fence != "" || strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
				continue
			}
			if htmlLineRE.MatchString(line) {
				t.Errorf("%s:%d starts with a block-level HTML tag, which Markdown reads as an HTML block: %q", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// fenceOf is the fence a line opens or closes (``` or ~~~, at its length), or "".
func fenceOf(line string) string {
	for _, c := range []string{"`", "~"} {
		n := len(line) - len(strings.TrimLeft(line, c))
		if n >= 3 {
			return strings.Repeat(c, n)
		}
	}
	return ""
}
