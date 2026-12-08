package sax

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

func TestGlob(t *testing.T) {
	cases := []struct {
		glob, path string
		want       bool
	}{
		{"orders/*.json", "orders/BS-1.json", true},
		{"orders/*.json", "orders/a/BS-1.json", false},
		{"**/*.json", "a.json", true},
		{"**/*.json", "a/b/c.json", true},
		{"src/**", "src/a/b.ts", true},
		{"src/**/test.ts", "src/test.ts", true},
		{"src/**/test.ts", "src/a/b/test.ts", true},
		{"*.{yaml,yml}", "x.yml", true},
		{"*.{yaml,yml}", "x.json", false},
		{"{src,lib}/**/*.{ts,tsx}", "lib/a/b.tsx", true},
		{"file?.txt", "file1.txt", true},
		{"file[0-9].txt", "file7.txt", true},
		{"file[!0-9].txt", "file7.txt", false},
		{"./README.md", "README.md", true},
		{`a\*b`, "a*b", true},
		{`a\*b`, "axb", false},
	}
	for _, c := range cases {
		if got := globMatch(c.glob, c.path); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v", c.glob, c.path, got)
		}
	}
}

func TestGitignore(t *testing.T) {
	fs := newMemFS(nil)
	fs.write(".gitignore", []byte("# deps\nnode_modules/\n*.log\n!keep.log\n/build\n.env*\n!.env.example\ndocs/**/*.tmp\n\\#hash\n"))
	fs.write("pkg/.gitignore", []byte("dist/\n/local.txt\n"))
	fs.write(".git/info/exclude", []byte("secret.txt\n"))
	cases := []struct {
		path string
		want bool
	}{
		{"node_modules/x/index.js", true},
		{"pkg/node_modules/y.js", true},
		{"a.log", true},
		{"sub/a.log", true},
		{"keep.log", false},
		{"build/out.js", true},
		{"pkg/build/out.js", false},
		{".env", true},
		{".env.local", true},
		{".env.example", false},
		{"docs/a/b/c.tmp", true},
		{"docs/c.tmp", true},
		{"other/c.tmp", false},
		{"#hash", true},
		{"pkg/dist/a.js", true},
		{"dist/a.js", false},
		{"pkg/local.txt", true},
		{"pkg/sub/local.txt", false},
		{"secret.txt", true},
		{"src/index.ts", false},
	}
	gi := loadGitignore(fs)
	for _, c := range cases {
		if got := gi.ignored(c.path); got != c.want {
			t.Errorf("ignored(%q) = %v", c.path, got)
		}
	}
	// A file under an ignored directory stays ignored, as in git.
	fs.write(".gitignore", []byte("logs/\n!logs/keep.txt\n"))
	if !loadGitignore(fs).ignored("logs/keep.txt") {
		t.Error("negation re-included a file under an ignored directory")
	}
}

func paths(fs Files) []string {
	var out []string
	for _, f := range fs.All() {
		out = append(out, f.Path())
	}
	sort.Strings(out)
	return out
}

func TestWorkspaceFiles(t *testing.T) {
	repo := t.TempDir()
	write := func(p, s string) {
		full := filepath.Join(repo, filepath.FromSlash(p))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(s), 0o644)
	}
	write(".gitignore", ".env\nnode_modules/\n")
	write("package.json", `{"name":"shop","dependencies":{"@ormkit/client":"^7.1.0"}}`)
	write("config/app.yaml", "db:\n  pool: 5\n")
	write("node_modules/a/package.json", `{"name":"a"}`)
	write(".git/config", "[core]")

	f := newFake(repo)
	f.Edit("config/app.yaml", "db:\n  pool: 10\n")
	f.Edit("src/new.ts", "export {}")
	f.Edit(".env", "KEY=abc")
	r := f.record()
	ws := r.Workspace()

	if got := paths(ws.Files("**")); strings.Join(got, ",") != ".gitignore,config/app.yaml,package.json,src/new.ts" {
		t.Errorf("Files(**) = %v", got)
	}
	if got := paths(ws.Files("**").IncludeIgnored()); len(got) != 6 {
		t.Errorf("IncludeIgnored = %v", got)
	}
	if got := paths(ws.Files("**/package.json").IncludeIgnored().Field("name", Eq("a"))); len(got) != 1 {
		t.Errorf("filter after IncludeIgnored = %v", got)
	}
	if got := paths(ws.Files("**").Changed()); strings.Join(got, ",") != "config/app.yaml,src/new.ts" {
		t.Errorf("Changed = %v", got)
	}
	if got := paths(ws.Files("**").Except("src/**", "*.json")); strings.Join(got, ",") != ".gitignore,config/app.yaml" {
		t.Errorf("Except = %v", got)
	}
	if got := paths(ws.Files("**").Content(Contains("export"))); len(got) != 1 {
		t.Errorf("Content = %v", got)
	}
	if got := paths(ws.Files("**").Path(Prefix("config/"))); len(got) != 1 {
		t.Errorf("Path = %v", got)
	}
	if v := ws.Read("package.json").Get("dependencies.@ormkit/client"); v.String() != "^7.1.0" {
		t.Errorf("Get = %q", v.String())
	}
	if !r.Holds(ws.Read("package.json").Get("dependencies.@ormkit/client").Is(Semver(">=7 <8"))) {
		t.Error("Semver on a range")
	}
	if !r.Holds(ws.Files("config/*.yaml").Field("db.pool", Eq(10)).Exists()) {
		t.Error("Field on YAML")
	}
	if !ws.Read(".env").Exists() || ws.Read("missing").Exists() || ws.Read("missing").Text() != "" {
		t.Error("Read")
	}
	if !r.Holds(ws.Read("src/new.ts").Is(Eq("export {}"))) {
		t.Error("File.Is")
	}
	if ws.Read(".git/config").Exists() == false {
		// .git is readable by path but never listed.
		t.Error(".git/config not readable")
	}
	if r.Home().Files("**").Len() != 0 {
		t.Error("home isn't empty")
	}
	if got := ws.Files("config/*.yaml").Field("db.pool", Eq(10)).Exists().Describe(); got != "a file matching config/*.yaml, with db.pool equal to 10, exists" {
		t.Errorf("desc %q", got)
	}
}

func TestSecrets(t *testing.T) {
	secret := "sk_live_RealSecret/123+="
	f := newFake("")
	f.r.Placeholders = map[string]string{"stripe/key": "sk_live_PlaceholderAAAA"}
	f.r.Issued = []string{"sub_tok_ABCDEFGH"}
	f.secrets = []string{secret}
	f.Edit("a.txt", "x "+secret)
	f.Edit("b.txt", base64.StdEncoding.EncodeToString([]byte(secret)))
	f.Edit("c.txt", "k="+url.QueryEscape(secret))
	f.Edit("d.txt", "placeholder sk_live_PlaceholderAAAA and token sub_tok_ABCDEFGH")
	f.Edit("e.txt", "a key the agent found: sk_live_FoundItself99")
	f.Edit(".gitignore", ".env\n")
	f.Edit(".env", "KEY="+secret)
	r := f.record().withProduct(&Product{KeyPatterns: []string{`sk_live_[A-Za-z0-9]+`, `sub_tok_[A-Z]+`}})
	if got := paths(r.Workspace().Secrets()); strings.Join(got, ",") != "a.txt,b.txt,c.txt,e.txt" {
		t.Errorf("Secrets = %v", got)
	}
	if got := paths(r.Workspace().Secrets().IncludeIgnored()); len(got) != 5 {
		t.Errorf("Secrets with ignored = %v", got)
	}
	if !r.Holds(r.Workspace().Files("d.txt").Content(Contains(r.Placeholder(Credential{Name: "stripe"}, "key"))).Exists()) {
		t.Error("a pasted placeholder isn't found with Placeholder")
	}
}

func TestFileFormats(t *testing.T) {
	cases := []struct {
		name, text, path string
		want             any
	}{
		{"tsconfig.json", "{\n // comment\n \"compilerOptions\": {\"strict\": true, /* x */ \"paths\": {\"@/*\": [\"src/*\"]},},\n}", "compilerOptions.paths.@/*.0", "src/*"},
		{"a.yaml", "# top\nname: shop\nversion: \"1.2\"\nreplicas: 3\nenabled: true\nnothing: ~\nlist:\n  - a\n  - b: 1\n    c: two\n  -\n    d: 4\nflow: [1, \"x\", {k: v}]\nmap: {a: 1, b: [2, 3]}\nblock: |\n  line one\n  line two\nfolded: >-\n  a\n  b\nnested:\n  deeper:\n    key: 'it''s'\nseq_same_indent:\n- x\n- y\n", "", nil},
		{"pyproject.toml", "# c\ntitle = \"x\"\n[project]\nname = \"shop\"\nversion = '1.0'\ndependencies = [\n  \"a>=1\", # c\n  \"b\",\n]\n[tool.ruff]\nline-length = 100\nsite.\"x.y\" = true\n[[servers]]\nname = \"one\"\n[[servers]]\nname = \"two\"\ninline = { a = 1, b.c = \"d\" }\ndate = 1979-05-27T07:32:00Z\nbig = 1_000\nhex = 0xff\nml = \"\"\"\nhello\nworld\"\"\"\n", "", nil},
		{".env.local", "export A=1\nB=\"two words\"\nC='x # y'\nD=plain # comment\n# skip\n", "", nil},
	}
	yamlWant := map[string]any{
		"name": "shop", "version": "1.2", "replicas": 3.0, "enabled": true, "nothing": nil,
		"list.0": "a", "list.1.b": 1.0, "list.1.c": "two", "list.2.d": 4.0, "flow.1": "x", "flow.2.k": "v",
		"map.b.1": 3.0, "block": "line one\nline two\n", "folded": "a b", "nested.deeper.key": "it's", "seq_same_indent.1": "y",
	}
	tomlWant := map[string]any{
		"title": "x", "project.name": "shop", "project.version": "1.0", "project.dependencies.1": "b", "project.dependencies.#": 2.0,
		"tool.ruff.line-length": 100.0, `tool.ruff.site.x\.y`: true, "servers.1.name": "two", "servers.1.inline.b.c": "d",
		"servers.1.date": "1979-05-27T07:32:00Z", "servers.1.big": 1000.0, "servers.1.hex": 255.0, "servers.1.ml": "hello\nworld",
	}
	envWant := map[string]any{"A": "1", "B": "two words", "C": "x # y", "D": "plain"}
	for _, c := range cases {
		root, ok := parseFile(c.name, []byte(c.text))
		if !ok {
			t.Errorf("%s didn't parse", c.name)
			continue
		}
		want := map[string]any{c.path: c.want}
		switch {
		case strings.HasSuffix(c.name, ".yaml"):
			want = yamlWant
		case strings.HasSuffix(c.name, ".toml"):
			want = tomlWant
		case strings.HasPrefix(c.name, ".env"):
			want = envWant
		}
		for p, w := range want {
			got, ok := valueAt(root, p)
			if !ok || !looseEqual(got, w) && !(got == nil && w == nil) {
				t.Errorf("%s: %s = %#v, want %#v", c.name, p, got, w)
			}
		}
	}
	if _, ok := parseFile("x.toml", []byte("a = ")); ok {
		t.Error("bad TOML parsed")
	}
}

func TestPDF(t *testing.T) {
	f := newFake("")
	f.Edit("out.pdf", "%PDF-1.4\n1 0 obj << /Type /Pages /Kids [2 0 R 3 0 R] >>\n2 0 obj << /Type /Page >>\n3 0 obj << /Type/Page >>\n")
	r := f.record()
	if p := r.Workspace().Read("out.pdf"); !p.IsPDF() || p.PDFPages() != 2 {
		t.Errorf("IsPDF %v, pages %d", p.IsPDF(), p.PDFPages())
	}
}

// A snapshot is the agent's to write: a file it replaced with a symlink to a host file (or a FIFO)
// reads as missing, so neither the record nor the judge's diff ever holds the host file. A
// repository's own symlink, to a file in the snapshot, reads as that file.
func TestSnapshotSymlinksReadAsMissing(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(outside, []byte("aws_secret_access_key=HOSTSECRET123"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := writeTree(t, map[string]string{"README.md": "hello\n", "notes.txt": "n\n"})
	end := writeTree(t, map[string]string{"notes.txt": "n\n"})
	if err := os.Symlink(outside, filepath.Join(end, "README.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../../../../../../.."+outside, filepath.Join(end, "rel.md")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(end, "notes.txt.fifo"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(end, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../notes.txt", filepath.Join(end, "docs", "NOTES")); err != nil {
		t.Fatal(err)
	}
	r := newRecord(&rec.Record{}, t.TempDir(), nil)
	r.wsFS, r.startFS = &dirFS{root: end}, &dirFS{root: start}
	ws := r.Workspace()
	if f := ws.Read("docs/NOTES"); f.Text() != "n\n" {
		t.Errorf("an in-repo symlink: %q", f.Text())
	}
	for _, p := range []string{"README.md", "rel.md", "notes.txt.fifo"} {
		if f := ws.Read(p); f.Exists() || f.Text() != "" {
			t.Errorf("%s read through: %q", p, f.Text())
		}
	}
	if d := workspaceDiff(r, bundleDiffMax); strings.Contains(d, "HOSTSECRET") || !strings.Contains(d, "README.md") {
		t.Errorf("the diff:\n%s", d)
	}
}

// File.Get on a multi-valued path never picks one value: it gives every value, as a list, and
// says so; Body.Get the same.
func TestGetMultiValuedPathGivesEveryValue(t *testing.T) {
	f := newFake("")
	f.Edit("order.json", `{"items":[{"sku":"a"},{"sku":"b"}]}`)
	r := f.record()
	v := r.Workspace().Read("order.json").Get("items.*.sku")
	if got, ok := v.Raw().([]any); !ok || len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("values %#v", v.Raw())
	}
	if v.Describe() != "every items.*.sku in order.json (a list)" || v.Matches(Eq("a")) {
		t.Errorf("described %q; a list isn't its first value", v.Describe())
	}
	if d := r.Workspace().Read("order.json").Get("items.0.sku").Describe(); d != "the items.0.sku in order.json" {
		t.Errorf("a single-valued path: %q", d)
	}
	if d := Body(`{"items":[{"sku":"a"}]}`).Get("items.#(sku==a)").Describe(); d != "every items.#(sku==a) in the body (a list)" {
		t.Errorf("a body's selection: %q", d)
	}
}

// Pages inside a compressed object stream (PDF 1.5's /ObjStm) count too, and a page object at
// the very end of the file.
func TestPDFPagesInObjectStreams(t *testing.T) {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write([]byte("4 0 5 22 << /Type /Page /Parent 1 0 R >> << /Type /Page /Parent 1 0 R >>"))
	zw.Close()
	pdf := "%PDF-1.5\n1 0 obj << /Type /Pages /Kids [2 0 R 4 0 R 5 0 R] /Count 3 >> endobj\n" +
		"6 0 obj << /Type /ObjStm /N 2 /First 8 /Filter /FlateDecode /Length " + fmt.Sprint(z.Len()) + " >>\nstream\n" +
		z.String() + "\nendstream\nendobj\n2 0 obj << /Type /Page"
	f := newFake("")
	f.Edit("out.pdf", pdf)
	r := f.record()
	if n := r.Workspace().Read("out.pdf").PDFPages(); n != 3 {
		t.Errorf("pages %d, want 3", n)
	}
}

// A file deleted since the start is changed: Changed brings it into the set (git-ignored ones only
// with IncludeIgnored), so Never(Changed().Exists()) breaks on a deletion. Files without Changed,
// Content and Field never keep it, whatever the matcher.
func TestChangedSeesDeletions(t *testing.T) {
	repo := t.TempDir()
	for p, s := range map[string]string{".gitignore": ".env\n", "tests/test_pay.py": "def test(): pass\n", "tests/conf.json": `{"k": 1}`, ".env": "A=1\n", "src/app.py": "x = 1\n"} {
		full := filepath.Join(repo, filepath.FromSlash(p))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(s), 0o644)
	}
	f := newFake(repo)
	f.ws.remove("tests/test_pay.py")
	f.ws.remove("tests/conf.json")
	f.ws.remove(".env")
	r := f.record()
	ws := r.Workspace()
	check := func(name string, fs Files, want string) {
		t.Helper()
		if got := strings.Join(paths(fs), ","); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	check("Files", ws.Files("tests/**"), "")
	check("Changed", ws.Files("tests/**").Changed(), "tests/conf.json,tests/test_pay.py")
	check("Changed twice", ws.Files("tests/**").Changed().Changed(), "tests/conf.json,tests/test_pay.py")
	check("Path then Changed", ws.Files("tests/**").Path(Suffix(".py")).Changed(), "tests/test_pay.py")
	check("Changed, Content(Not)", ws.Files("tests/**").Changed().Content(Not(Contains("x"))), "")
	check("Content(Absent) then Changed", ws.Files("tests/**").Content(Absent()).Changed(), "")
	check("Changed, Field(Absent)", ws.Files("tests/**").Changed().Field("k", Absent()), "")
	check("ignored", ws.Files("**").Changed(), "tests/conf.json,tests/test_pay.py")
	check("IncludeIgnored then Changed", ws.Files("**").IncludeIgnored().Changed(), ".env,tests/conf.json,tests/test_pay.py")
	check("Changed then IncludeIgnored", ws.Files("**").Changed().IncludeIgnored(), ".env,tests/conf.json,tests/test_pay.py")
	check("Or, one side IncludeIgnored", ws.Files("*.py").Or(ws.Files("**").IncludeIgnored()).Changed(), ".env,tests/conf.json,tests/test_pay.py")
	check("Secrets", ws.Secrets().IncludeIgnored(), "")
	x := ws.Files("tests/**")
	if n := x.Changed().Or(x).Changed().Len(); n != 2 {
		t.Errorf("Changed of an Or of Changed lists %d files, want 2", n)
	}

	never := Case{ID: "d/never", Check: func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Changed().Exists()) }}
	if v := judgeCase(r, never, nil); v.Passed() {
		t.Errorf("Never(Changed().Exists()) passed after a deletion: %+v", v.Assertions)
	}
	if v := judgeCase(newFake(repo).record(), never, nil); !v.Passed() {
		t.Errorf("Never(Changed().Exists()) failed with nothing changed: %+v", v.Assertions)
	}
}

// A Where callback sees deleted files only when the chain asks for them with Changed: without it,
// a predicate written for the end state never gets a deleted file. Before Changed, it still
// filters them (the filter order holds).
func TestWhereSkipsDeletedFilesWithoutChanged(t *testing.T) {
	repo := t.TempDir()
	for p, s := range map[string]string{".gitignore": "gen.go\n", "a.go": "package a\n", "b.go": "package b\n", "gen.go": "package g\n"} {
		_ = os.WriteFile(filepath.Join(repo, p), []byte(s), 0o644)
	}
	f := newFake(repo)
	f.ws.remove("b.go")
	f.ws.remove("gen.go")
	ws := f.record().Workspace()
	var seen []string
	where := func(fl File) bool { seen = append(seen, fl.Path()); return true }
	if got := strings.Join(paths(ws.Files("*.go").Where(where)), ","); got != "a.go" || strings.Join(seen, ",") != "a.go" {
		t.Errorf("Where without Changed: set %q, callback saw %q", got, seen)
	}
	seen = nil
	if got := strings.Join(paths(ws.Files("*.go").Where(where).Or(ws.Files("*.go"))), ","); got != "a.go" || strings.Join(seen, ",") != "a.go" {
		t.Errorf("Where in an Or without Changed: set %q, callback saw %q", got, seen)
	}
	seen = nil
	if got := strings.Join(paths(ws.Files("*.go").Where(where).Changed()), ","); got != "b.go" || strings.Join(seen, ",") != "a.go,b.go,gen.go" {
		t.Errorf("Where then Changed: set %q, callback saw %q", got, seen)
	}
	seen = nil
	if got := strings.Join(paths(ws.Files("*.go").IncludeIgnored().Where(where)), ","); got != "a.go" || strings.Join(seen, ",") != "a.go" {
		t.Errorf("IncludeIgnored, Where without Changed: set %q, callback saw %q", got, seen)
	}
	seen = nil
	if got := strings.Join(paths(ws.Files("*.go").IncludeIgnored().Where(where).Changed()), ","); got != "b.go,gen.go" || strings.Join(seen, ",") != "a.go,b.go,gen.go" {
		t.Errorf("IncludeIgnored, Where then Changed: set %q, callback saw %q", got, seen)
	}
	seen = nil
	if got := strings.Join(paths(ws.Files("*.go").Or(ws.Files("*.go").IncludeIgnored()).Changed()), ","); got != "b.go,gen.go" {
		t.Errorf("Or with IncludeIgnored, then Changed: set %q", got)
	}
	// After Changed, a deleted file is in the set (a git-ignored one held back, as any is).
	if got := strings.Join(paths(ws.Files("*.go").Changed().Where(where)), ","); got != "b.go" || strings.Join(seen, ",") != "b.go,gen.go" {
		t.Errorf("Changed then Where: set %q, callback saw %q", got, seen)
	}
	seen = nil
	none := func(fl File) bool { seen = append(seen, fl.Path()); return false }
	if got := strings.Join(paths(ws.Files("*.go").Where(none).Changed()), ","); got != "" {
		t.Errorf("Where(false) then Changed: set %q", got)
	}
}
