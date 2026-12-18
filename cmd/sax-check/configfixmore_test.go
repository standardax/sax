package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// --fix --dry-run exits as config check would on the fixed config: an error no fix makes leaves
// it failing; a config the fixes make clean passes.
func TestFixDryRunExit(t *testing.T) {
	bad := "cases:\n  - id: ops/x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs/emails]\n    task: Did it bounce?\n    verify:\n      - reply_mentions: [bounced]\n"
	_, out, code := fixConfig(t, bad, true)
	if code != 1 || !strings.Contains(out, "no mechanical fixes") || !strings.Contains(out, "V-NO-PROOF") {
		t.Errorf("an unfixable error: %d\n%s", code, out)
	}
	good := "cases:\n  - id: ops/x\n    guards: [read-only]\n    doc: [https://acme-mail.example/docs/emails]\n    task: Did it bounce?\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"
	if _, out, code := fixConfig(t, good, true); code != 0 || !strings.Contains(out, "no findings") {
		t.Errorf("a config the fix makes clean: %d\n%s", code, out)
	}
}

// In a file YAML couldn't read before the edit, a quote is refused inside a flow collection, and
// when the text beside its templates holds structure: a flow map's quote would otherwise
// swallow the case's guards.
func TestFixFallbackRefusesStructure(t *testing.T) {
	body := "cases:\n  - {id: ops/a, task: {{setup.x}, guards: [read-only], note: {{setup.y}}}\n"
	dir, out, _ := fixConfig(t, body, false)
	if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); string(b) != fixBase+body {
		t.Errorf("the flow map was edited:\n%s\n%s", b, out)
	}
	for _, c := range []struct {
		before, old string
		ok          bool
	}{
		{"    task: ", "{{setup.x}} went out", true},
		{"    task: ", "{{setup.x}} and {{run.id}}", true},
		{"  - {id: a, task: ", "{{setup.x}}", false},
		{"    task: ", "{{setup.x}, guards: [read-only], note: {{setup.y}}", false},
		{"    task: ", "{{setup.x}} # a comment", false},
		{"    task: ", "{{setup.x}} key: value", false},
		{"    task: '[' ", "{{setup.x}}", true},
	} {
		e := fixEdit{before: c.before + c.old, start: len(c.before), old: c.old}
		if got := fallbackSafe(e) == ""; got != c.ok {
			t.Errorf("%q after %q: %v", c.old, c.before, got)
		}
	}
}

// --fix copies only what config check reads: a large unrelated file, or a secret beside the
// config, isn't read.
func TestFixCopiesOnlyInputs(t *testing.T) {
	body := "include: [more.yaml]\ncases:\n  - id: ops/x\n    guards: [read-only]\n    doc: [https://acme-mail.example/docs/emails]\n    task: Did it bounce?\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(fixBase+body), 0o644)
	os.WriteFile(filepath.Join(dir, "more.yaml"), []byte("tests: []\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "big.bin"), make([]byte, 5<<20), 0o644)
	work := t.TempDir()
	cp := &inputCopy{from: dir, to: work, root: "sax.yaml", done: map[string]bool{}}
	if err := cp.sync(); err != nil {
		t.Fatal(err)
	}
	var got []string
	filepath.WalkDir(work, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(work, p)
			got = append(got, rel)
		}
		return nil
	})
	slices.Sort(got)
	if strings.Join(got, " ") != "more.yaml sax.yaml" {
		t.Errorf("copied %v", got)
	}
	if _, out, code := fixConfigIn(t, dir, false); code != 0 || !strings.Contains(out, "made 1 fixes") {
		t.Errorf("--fix beside a large file: %d\n%s", code, out)
	}
	// What the copy names: includes, repos, setup files, the pick study's repo, test records.
	os.WriteFile(filepath.Join(work, "sax.yaml"), []byte(fixBase+"include: [more.yaml]\npreference: {repo: starter}\ncases:\n  - {id: a, repo: app, setup_files: seed/}\n"), 0o644)
	os.WriteFile(filepath.Join(work, "more.yaml"), []byte("tests:\n  - {record_file: samples/a.json}\n"), 0o644)
	if in := strings.Join(fixInputs(work, "sax.yaml"), " "); in != "more.yaml repo/app seed/ starter samples/a.json" {
		t.Errorf("inputs %q", in)
	}
}

// A fix's preview shows the edit and a little around it, never the whole line.
func TestFixPreviewBounded(t *testing.T) {
	line := "  - {id: a, task: " + strings.Repeat("x", 30) + " {{setup.x}} " + strings.Repeat("y", 30) + ", secret_ref: VERY_LONG_REFERENCE_NAME_" + strings.Repeat("z", 80) + "}"
	start := strings.Index(line, "{{setup.x}}")
	p := preview(line, start, start+len("{{setup.x}}"))
	if strings.Contains(p, "zzzzzzzzzz") || !strings.Contains(p, "{{setup.x}}") || !strings.HasSuffix(p, "…") {
		t.Errorf("%q", p)
	}
}

// When a move fails part way, the files moved are reported as written, the rest not.
func TestFixWritesReportPartial(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("a: 1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.yaml"), []byte("b: 1\n"), 0o644)
	files := map[string][]byte{"a.yaml": []byte("a: 2\n"), "b.yaml": []byte("b: 2\n")}
	// b.yaml changed since --fix read it: a.yaml is moved, b.yaml isn't.
	originals := map[string][]byte{"a.yaml": []byte("a: 1\n"), "b.yaml": []byte("b: 0\n")}
	written, err := writeAllInside(dir, []string{"a.yaml", "b.yaml"}, files, originals)
	if err == nil || strings.Join(written, ",") != "a.yaml" {
		t.Fatalf("%v %v", written, err)
	}
	if mustRead(t, filepath.Join(dir, "a.yaml")) != "a: 2\n" || mustRead(t, filepath.Join(dir, "b.yaml")) != "b: 1\n" {
		t.Error("what was written isn't what was reported")
	}
	for _, e := range mustList(t, dir) {
		if strings.HasSuffix(e, ".sax-fix") {
			t.Errorf("a staged file was left: %s", e)
		}
	}
}

// A case has no summary in v2: --fix neither quotes in one nor renames a key to it.
func TestFixNoSummary(t *testing.T) {
	if slices.ContainsFunc(fixContexts, func(p []string) bool { return slices.Contains(p, "summary") }) || slices.Contains(renameTargets["cases.*"], "summary") {
		t.Error("summary is still fixable")
	}
}

func fixConfigIn(t *testing.T, dir string, dry bool) (string, string, int) {
	t.Helper()
	args := []string{"check", "-config", filepath.Join(dir, "sax.yaml"), "--fix"}
	if dry {
		args = append(args, "--dry-run")
	}
	var o, e strings.Builder
	code := runConfigCmd(args, &o, &e)
	return dir, o.String() + e.String(), code
}

// A link inside the folder is copied as a link with what it leads to, so a record read through it
// reads the same in the copy; a pick study's starter folder is copied whole (.git included: the
// check refuses one there), a starter repo's .git and node_modules aren't.
func TestFixCopyLinksAndStarters(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"sax.yaml":                fixBase + "preference: {repo: starter}\ntests:\n  - {record_file: samples/a.json}\ncases:\n  - {id: a, repo: app}\n",
		"records/a.json":          "{}",
		"starter/.git/HEAD":       "x",
		"repo/app/.git/HEAD":      "x",
		"repo/app/node_modules/m": "x",
		"repo/app/index.js":       "x",
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	os.MkdirAll(filepath.Join(dir, "samples"), 0o755)
	os.Symlink("../records/a.json", filepath.Join(dir, "samples", "a.json"))
	work := t.TempDir()
	cp := &inputCopy{from: dir, to: work, root: "sax.yaml", done: map[string]bool{}}
	if err := cp.sync(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(work, "samples", "a.json")); err != nil || string(b) != "{}" {
		t.Errorf("the record through its link: %q %v", b, err)
	}
	if fi, err := os.Lstat(filepath.Join(work, "samples", "a.json")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the link wasn't copied as a link")
	}
	for name, want := range map[string]bool{"starter/.git/HEAD": true, "repo/app/index.js": true, "repo/app/.git/HEAD": false, "repo/app/node_modules/m": false} {
		if _, err := os.Stat(filepath.Join(work, filepath.FromSlash(name))); (err == nil) != want {
			t.Errorf("%s copied: %v", name, err == nil)
		}
	}
}

// --fix --format json prints one JSON object: the fixes, what wasn't fixed, whether anything was
// written, and the findings.
func TestFixJSON(t *testing.T) {
	dir := t.TempDir()
	body := "cases:\n  - id: ops/x\n    guards: [read-only]\n    doc: [https://acme-mail.example/docs/emails]\n    task: Did it bounce?\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"
	os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(fixBase+body), 0o644)
	for _, dry := range []bool{true, false} {
		args := []string{"check", "-config", filepath.Join(dir, "sax.yaml"), "--fix", "--format", "json"}
		if dry {
			args = append(args, "--dry-run")
		}
		var o, e strings.Builder
		code := runConfigCmd(args, &o, &e)
		var res struct {
			Fixes   []map[string]any `json:"fixes"`
			Written bool             `json:"written"`
			Errors  bool             `json:"errors"`
		}
		if err := json.Unmarshal([]byte(o.String()), &res); err != nil || code != 0 || len(res.Fixes) != 1 || res.Written == dry || res.Errors {
			t.Errorf("dry %v: %d %v %q %q", dry, code, err, o.String(), e.String())
		}
	}
}
