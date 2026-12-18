package configv2

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// write puts files in a new folder and returns it.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// codes are the diagnostics' codes, in order.
func codes(ds Diagnostics) string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Code)
	}
	return strings.Join(out, " ")
}

func readOne(t *testing.T, name, body string) (*Source, Diagnostics) {
	t.Helper()
	dir := write(t, map[string]string{name: body})
	return Read(filepath.Join(dir, name))
}

// TestYAMLScalars: a YAML scalar keeps its source text for text fields and is read by YAML 1.2's
// core schema otherwise; a quoted scalar is text, never a number.
func TestYAMLScalars(t *testing.T) {
	src, ds := readOne(t, "sax.yaml", "version: 2\na: 0012\nb: '0012'\nc: 02139\nd: yes\ne: 1.5\nf: ~\ng: 0x1F\nh: true\ni: .inf\nj: |\n  two\n  lines\nk: 2001-12-14\nl: 0123\nm: 0x_1F\no: 1.\n")
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	r := src.Root
	for _, c := range []struct {
		key  string
		kind Kind
		str  string
		text string
	}{
		{"a", Number, "12", "0012"},
		{"b", String, "0012", "0012"},
		{"c", Number, "2139", "02139"},
		{"d", String, "yes", "yes"},
		{"e", Number, "1.5", "1.5"},
		{"g", Number, "31", "0x1F"},
		{"i", String, ".inf", ".inf"},
		{"j", String, "two\nlines\n", "two\nlines\n"},
		{"k", String, "2001-12-14", "2001-12-14"},
		{"l", Number, "123", "0123"},
		{"m", String, "0x_1F", "0x_1F"},
		{"o", Number, "1.0", "1."},
	} {
		n := r.Get(c.key)
		if n.Kind != c.kind || n.Str != c.str {
			t.Errorf("%s: %v %q, want %v %q", c.key, n.Kind, n.Str, c.kind, c.str)
		}
		if got, ok := n.Text(); !ok || got != c.text {
			t.Errorf("%s: Text %q %v, want %q", c.key, got, ok, c.text)
		}
	}
	if f := r.Get("f"); f.Kind != Null {
		t.Errorf("f: %v", f.Kind)
	}
	if _, ok := r.Get("f").Text(); ok {
		t.Error("null is text")
	}
	if h := r.Get("h"); h.Kind != Bool || !h.Bool {
		t.Errorf("h: %v", h.Kind)
	}
	if p := r.Get("c").Pos; p.Line != 4 || p.Col != 4 || p.File != "sax.yaml" {
		t.Errorf("c at %v", p)
	}
	if got := r.Get("j").Path(); got != "j" {
		t.Errorf("path %q", got)
	}
}

// TestYAMLRefused: what v2's YAML leaves out is refused, with where.
func TestYAMLRefused(t *testing.T) {
	for _, c := range []struct{ name, body, code, line string }{
		{"anchor", "version: 2\na: &x 1\n", "V-YAML-FEATURE", "sax.yaml:2:4"},
		{"alias", "version: 2\na: 1\nb: *x\n", "V-YAML", ""},
		{"anchor and alias", "version: 2\na: &x 1\nb: *x\n", "V-YAML-FEATURE V-YAML-FEATURE", "sax.yaml:2:4"},
		{"merge", "version: 2\nbase: {a: 1}\nc:\n  <<: {a: 1}\n", "V-YAML-FEATURE", "sax.yaml:4:3"},
		{"tag", "version: 2\na: !!str 1\n", "V-YAML-FEATURE", "sax.yaml:2:4"},
		{"documents", "version: 2\n---\na: 1\n", "V-YAML-FEATURE", ""},
		{"duplicate", "version: 2\na: 1\na: 2\n", "V-YAML", "sax.yaml:3:1"},
		{"number key", "version: 2\n200: ok\n", "V-YAML-FEATURE", "sax.yaml:2:1"},
		{"template", "version: 2\ncases:\n  - task: {{setup.x}}\n", "V-YAML-TEMPLATE", "sax.yaml:3:11"},
		{"template in list", "version: 2\na: [{{run.id}}]\n", "V-YAML-TEMPLATE", "sax.yaml:2:5"},
		{"syntax", "version: 2\na: [1\n", "V-YAML", ""},
		{"template then text", "version: 2\nsetup:\n  - get: {{setup.id}}/items\n", "V-YAML-TEMPLATE", "sax.yaml:3:10"},
		{"empty", "", "V-YAML", ""},
		{"not a map", "- 1\n", "V-TYPE", ""},
		{"no version", "product: x\n", "V-VERSION", ""},
		{"version 3", "version: 3\n", "V-VERSION", "sax.yaml:1:10"},
		{"quoted version", "version: '2'\n", "V-VERSION", ""},
		{"bare tag", "version: 2\na: ! 123\n", "V-YAML-FEATURE", "sax.yaml:2:4"},
		{"bare tag key", "version: 2\n! a: 1\n", "V-YAML-FEATURE", "sax.yaml:2:1"},
		{"block scalar braces and a syntax error", "version: 2\nrun: |\n  {{x}} hello\nbad: [\n", "V-YAML", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			src, ds := readOne(t, "sax.yaml", c.body)
			if src != nil || !ds.HasErrors() {
				t.Fatalf("read: %v", ds)
			}
			if codes(ds) != c.code {
				t.Errorf("codes %q, want %q: %v", codes(ds), c.code, ds)
			}
			if c.line != "" && !strings.HasPrefix(ds[0].String(), c.line+" ") {
				t.Errorf("at %q, want %s", ds[0].String(), c.line)
			}
		})
	}
	// The template's fix quotes it.
	_, ds := readOne(t, "sax.yaml", "version: 2\ntask: {{setup.email_id}} bounced?\n")
	if len(ds) != 1 || !strings.Contains(ds[0].Fix, "'{{setup.email_id}} bounced?'") {
		t.Errorf("fix: %v", ds)
	}
	// Quoted keys that read as numbers are text.
	if _, ds := readOne(t, "sax.yaml", "version: 2\n'200': ok\n"); ds.HasErrors() {
		t.Error(ds)
	}
}

// TestJSONStrict: JSON is strict, as v1's, and keeps lines and columns.
func TestJSONStrict(t *testing.T) {
	src, ds := readOne(t, "sax.json", "{\n  \"version\": 2,\n  \"product\": \"Acme\",\n  \"n\": [1, {\"a\": null}]\n}\n")
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	if p := src.Root.Get("product").Pos; p.Line != 3 || p.Col != 14 {
		t.Errorf("product at %v", p)
	}
	if p := src.Root.KeyPos["product"]; p.Line != 3 || p.Col != 3 {
		t.Errorf("key at %v", p)
	}
	n := src.Root.Get("n")
	if n.Items[1].Pos.Col != 12 || n.Items[1].Get("a").Kind != Null || n.Items[1].Get("a").Path() != "n[1].a" {
		t.Errorf("n: %+v", n.Items[1])
	}
	if _, ok := src.Root.Get("version").Text(); ok {
		t.Error("a JSON number is text")
	}
	for _, c := range []struct{ name, body, code string }{
		{"duplicate", `{"version": 2, "a": 1, "a": 2}`, "V-JSON"},
		{"trailing", `{"version": 2} {}`, "V-JSON"},
		{"comment", "{\"version\": 2 // no\n}", "V-JSON"},
		{"deep", `{"version": 2, "a": ` + strings.Repeat("[", 70) + strings.Repeat("]", 70) + `}`, "V-JSON"},
	} {
		if _, ds := readOne(t, "sax.json", c.body); codes(ds) != c.code {
			t.Errorf("%s: %v", c.name, ds)
		}
	}
}

// TestLimits: files, scalars and node counts are bounded while reading.
func TestLimits(t *testing.T) {
	big := "version: 2\na: '" + strings.Repeat("x", MaxScalarBytes+1) + "'\n"
	if _, ds := readOne(t, "sax.yaml", big); codes(ds) != "V-LIMIT" {
		t.Errorf("scalar: %v", ds)
	}
	huge := "version: 2\na: '" + strings.Repeat("x", MaxFileBytes) + "'\n"
	if _, ds := readOne(t, "sax.yaml", huge); codes(ds) != "V-READ" || !strings.Contains(ds[0].Message, "256 KiB") {
		t.Errorf("file: %v", ds)
	}
	many := "version: 2\na: [" + strings.Repeat("1,", MaxNodes) + "1]\n"
	if len(many) < MaxFileBytes {
		if _, ds := readOne(t, "sax.yaml", many); codes(ds) != "V-LIMIT" {
			t.Errorf("nodes: %v", ds)
		}
	}
	deep := "version: 2\na: " + strings.Repeat("[", 70) + strings.Repeat("]", 70) + "\n"
	if _, ds := readOne(t, "sax.yaml", deep); codes(ds) != "V-LIMIT" {
		t.Errorf("depth: %v", ds)
	}
}

// TestIncludes: includes merge by the rules of §2.2, and their paths stay inside the root.
func TestIncludes(t *testing.T) {
	dir := write(t, map[string]string{
		"sax.yaml":        "version: 2\nproduct: Acme\ninclude: [guards.yaml, cases/ops.yaml]\ncases:\n  - id: a\n",
		"guards.yaml":     "guards:\n  - read-only\npatterns: {api: 'api.acme.example/*'}\n",
		"cases/ops.yaml":  "cases:\n  - id: b\n  - id: c\nguards:\n  - no-production: {hosts: [x.example]}\n",
		"cases/other.yml": "cases: []\n",
	})
	src, ds := Read(filepath.Join(dir, "sax.yaml"))
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	var ids []string
	for _, c := range src.Root.Get("cases").Items {
		ids = append(ids, c.Get("id").Str)
	}
	if strings.Join(ids, ",") != "a,b,c" {
		t.Errorf("cases %v", ids)
	}
	if g := src.Root.Get("guards"); len(g.Items) != 2 || g.Items[1].Pos.File != "cases/ops.yaml" || g.Items[1].Path() != "guards[1]" {
		t.Errorf("guards %+v", g.Items)
	}
	if src.Root.Has("include") || len(src.Files) != 3 || src.SetBy["patterns"] != "guards.yaml" {
		t.Errorf("source %+v", src.SetBy)
	}

	for _, c := range []struct {
		name  string
		files map[string]string
		code  string
		msg   string
	}{
		{"twice", map[string]string{"sax.yaml": "version: 2\ninclude: [a.yaml, ./a.yaml]\n", "a.yaml": "cases: []\n"}, "V-INCLUDE", "listed twice"},
		{"dotdot", map[string]string{"sax.yaml": "version: 2\ninclude: [../a.yaml]\n"}, "V-INCLUDE", "leaves"},
		{"absolute", map[string]string{"sax.yaml": "version: 2\ninclude: [/etc/hosts]\n"}, "V-INCLUDE", "absolute"},
		{"glob", map[string]string{"sax.yaml": "version: 2\ninclude: ['cases/*.yaml']\n"}, "V-INCLUDE", "globs"},
		{"missing", map[string]string{"sax.yaml": "version: 2\ninclude: [nope.yaml]\n"}, "V-INCLUDE", "no such file"},
		{"root only", map[string]string{"sax.yaml": "version: 2\ninclude: [a.yaml]\n", "a.yaml": "product: x\n"}, "V-INCLUDE", "only in the root"},
		{"nested", map[string]string{"sax.yaml": "version: 2\ninclude: [a.yaml]\n", "a.yaml": "include: [b.yaml]\n"}, "V-INCLUDE", "only in the root"},
		{"map twice", map[string]string{"sax.yaml": "version: 2\ninclude: [a.yaml]\npatterns: {a: x/*}\n", "a.yaml": "patterns: {b: y/*}\n"}, "V-INCLUDE", "a map field set in sax.yaml and a.yaml"},
		{"field twice", map[string]string{"sax.yaml": "version: 2\ninclude: [a.yaml]\nhome: https://a.example/\n", "a.yaml": "home: https://b.example/\n"}, "V-INCLUDE", "a field set in"},
		{"include not list", map[string]string{"sax.yaml": "version: 2\ninclude: a.yaml\n"}, "V-TYPE", "list"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := write(t, c.files)
			_, ds := Read(filepath.Join(dir, "sax.yaml"))
			if codes(ds) != c.code || !strings.Contains(ds[0].Message, c.msg) {
				t.Errorf("got %v", ds)
			}
		})
	}
	// A symlink anywhere on the path is refused, even one that stays inside the root.
	dir = write(t, map[string]string{"sax.yaml": "version: 2\ninclude: [link/a.yaml, b.yaml]\n", "real/a.yaml": "cases: []\n", "c.yaml": "cases: []\n"})
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "c.yaml"), filepath.Join(dir, "b.yaml")); err != nil {
		t.Fatal(err)
	}
	_, ds = Read(filepath.Join(dir, "sax.yaml"))
	if codes(ds) != "V-INCLUDE V-INCLUDE" || !strings.Contains(ds[0].Message, "symbolic link") || !strings.Contains(ds[1].Message, "symbolic link") {
		t.Errorf("symlinks: %v", ds)
	}
}

// TestDetectVersion: no version is v1 as it is; version 1 is v1 without the key; YAML and
// version 2 are v2; anything else is refused.
func TestDetectVersion(t *testing.T) {
	for _, c := range []struct {
		name, body string
		v          int
		v1         string
		err        bool
	}{
		{"vendor.json", `{"product": "x"}`, 0, `{"product": "x"}`, false},
		{"vendor.json", `{"product": "x", "version": 1}`, 1, `{"product": "x"}`, false},
		{"vendor.json", "{\"version\": 1,\n \"product\": \"x\"}", 1, "{\n \"product\": \"x\"}", false},
		{"vendor.json", `{"a": {"version": 3}, "version": 2}`, 2, "", false},
		{"vendor.json", `{"version": "2"}`, 0, "", true},
		{"vendor.json", `{"version": 3}`, 0, "", true},
		{"sax.yaml", "product: x\n", 2, "", false},
		{"vendor.json", `[1]`, 0, `[1]`, false},
		{"vendor.json", `{"version": 1, "version": 2}`, 0, "", true},
	} {
		v, v1, err := DetectVersion(c.name, []byte(c.body))
		if v != c.v || (err != nil) != c.err || (c.v < 2 && !c.err && string(v1) != c.v1) {
			t.Errorf("%s %s: %d %q %v", c.name, c.body, v, v1, err)
		}
	}
}

func TestDiagnosticString(t *testing.T) {
	d := Diagnostic{File: "sax.yaml", Line: 22, Col: 9, Code: "V-UNKNOWN", Level: Error, Path: "cases[2].verfiy",
		Message: "verfiy isn't a case key", Fix: "did you mean verify?",
		Related: []Related{{File: "cases/ops.yaml", Line: 3, Note: "also set here"}}}
	want := "sax.yaml:22:9 V-UNKNOWN cases[2].verfiy: verfiy isn't a case key. did you mean verify?\n    cases/ops.yaml:3: also set here"
	if d.String() != want {
		t.Errorf("got %q", d.String())
	}
	var c diags
	for range maxDiagnostics + 5 {
		c.add(Diagnostic{Code: "V-X", Level: Error})
	}
	if r := c.result(); len(r) != maxDiagnostics+1 || r[maxDiagnostics].Code != "V-TOO-MANY" || !strings.Contains(r[maxDiagnostics].Message, "5 more") {
		t.Errorf("capped: %d", len(r))
	}
}

// TestIncludeLimits: at most 64 files, and 512 KiB across them.
func TestIncludeLimits(t *testing.T) {
	files := map[string]string{}
	var names []string
	for i := range MaxFiles {
		n := fmt.Sprintf("c%02d.yaml", i)
		files[n] = "cases: []\n"
		names = append(names, n)
	}
	files["sax.yaml"] = "version: 2\ninclude: [" + strings.Join(names, ", ") + "]\n"
	dir := write(t, files)
	if _, ds := Read(filepath.Join(dir, "sax.yaml")); codes(ds) != "V-LIMIT" || !strings.Contains(ds[0].Message, "64 files") {
		t.Errorf("files: %v", ds)
	}
	files = map[string]string{"sax.yaml": "version: 2\ninclude: [a.yaml, b.yaml, c.yaml]\n"}
	for _, n := range []string{"a.yaml", "b.yaml", "c.yaml"} {
		var b strings.Builder
		for k := range 4 {
			fmt.Fprintf(&b, "x%s%d: '%s'\n", n[:1], k, strings.Repeat("y", 50<<10))
		}
		files[n] = b.String()
	}
	dir = write(t, files)
	if _, ds := Read(filepath.Join(dir, "sax.yaml")); codes(ds) != "V-LIMIT" || !strings.Contains(ds[0].Message, "512 KiB") {
		t.Errorf("bytes: %v", ds)
	}
}

// TestIncludeSameFile: one file under two spellings (a case-insensitive file system) is refused.
func TestIncludeSameFile(t *testing.T) {
	dir := write(t, map[string]string{"sax.yaml": "version: 2\ninclude: [a.yaml, b.yaml]\n", "a.yaml": "cases: []\n"})
	if err := os.Link(filepath.Join(dir, "a.yaml"), filepath.Join(dir, "b.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, ds := Read(filepath.Join(dir, "sax.yaml")); codes(ds) != "V-INCLUDE" || !strings.Contains(ds[0].Message, "another spelling") {
		t.Errorf("got %v", ds)
	}
}
