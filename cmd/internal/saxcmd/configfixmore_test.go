package saxcmd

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
		e := fixEdit{before: c.before + c.old, start: len(c.before), old: c.old, flow: flowAt([]string{c.before + c.old}, 0, len(c.before))}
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
	if in := inputNames(t, work); in != "more.yaml repo/app seed/ starter samples/a.json" {
		t.Errorf("inputs %q", in)
	}
	// pick:, the key's new name, names its repo the same way.
	os.WriteFile(filepath.Join(work, "sax.yaml"), []byte(fixBase+"include: [more.yaml]\npick: {repo: starter}\ncases:\n  - {id: a, repo: app, setup_files: seed/}\n"), 0o644)
	if in := inputNames(t, work); in != "more.yaml repo/app seed/ starter samples/a.json" {
		t.Errorf("pick: inputs %q", in)
	}
	// A name config check refuses is never read or named: an include out of the folder, a repo
	// name with a path in it, an absolute setup folder.
	os.WriteFile(filepath.Join(work, "sax.yaml"), []byte(fixBase+"include: [../outside.yaml, /etc/x.yaml]\ncases:\n  - {id: a, repo: ../app, setup_files: /etc}\n"), 0o644)
	if in := inputNames(t, work); in != "" {
		t.Errorf("inputs %q", in)
	}
}

// inputNames are fixInputs of the copy work's sax.yaml, by name.
func inputNames(t *testing.T, work string) string {
	t.Helper()
	root, err := os.OpenRoot(work)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var names []string
	for _, in := range fixInputs(root, "sax.yaml") {
		names = append(names, in.name)
	}
	return strings.Join(names, " ")
}

// A fix's preview shows the edited value alone, by its place, never what's beside it on its
// line (a token in the same flow map), in text and in JSON.
func TestFixPreviewOnlyTheValue(t *testing.T) {
	body := "cases:\n  - id: x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs]\n    task: t\n    setup:\n      - post: /emails\n        body: {flag: on, token: tok_NEIGHBOR_VALUE}\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"
	_, out, code := fixConfig(t, body, true)
	if code != 0 || strings.Contains(out, "NEIGHBOR") || !strings.Contains(out, "sax.yaml:18:22 W-QUOTE: quoted\n-on\n+'on'\n") {
		t.Errorf("text: %d\n%s", code, out)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(fixBase+body), 0o644)
	var o, e strings.Builder
	runConfigCmd([]string{"check", "-config", filepath.Join(dir, "sax.yaml"), "--fix", "--dry-run", "--format", "json"}, &o, &e)
	var res struct {
		Fixes []struct {
			Line, Col     int
			Before, After string
		} `json:"fixes"`
	}
	if err := json.Unmarshal([]byte(o.String()), &res); err != nil || strings.Contains(o.String(), "NEIGHBOR") || len(res.Fixes) != 1 ||
		res.Fixes[0].Before != "on" || res.Fixes[0].After != "'on'" || res.Fixes[0].Line != 18 || res.Fixes[0].Col != 22 {
		t.Errorf("json: %v %s", err, o.String())
	}
}

// Every original is checked before anything is written: one that changed since --fix read it
// leaves every file as it was, and no staged file behind.
func TestFixWritesNothingWhenChanged(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("a: 1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.yaml"), []byte("b: 1\n"), 0o644)
	files := map[string][]byte{"a.yaml": []byte("a: 2\n"), "b.yaml": []byte("b: 2\n")}
	// b.yaml changed since --fix read it.
	originals := map[string][]byte{"a.yaml": []byte("a: 1\n"), "b.yaml": []byte("b: 0\n")}
	written, err := writeAllInside(dir, []string{"a.yaml", "b.yaml"}, files, originals)
	if err == nil || len(written) != 0 || !strings.Contains(err.Error(), "b.yaml changed while --fix ran") {
		t.Fatalf("%v %v", written, err)
	}
	if mustRead(t, filepath.Join(dir, "a.yaml")) != "a: 1\n" || mustRead(t, filepath.Join(dir, "b.yaml")) != "b: 1\n" {
		t.Error("a file was written")
	}
	// An original replaced by a link: not a plain file, nothing written.
	os.Remove(filepath.Join(dir, "b.yaml"))
	os.Symlink("a.yaml", filepath.Join(dir, "b.yaml"))
	if written, err := writeAllInside(dir, []string{"a.yaml", "b.yaml"}, files, map[string][]byte{"a.yaml": []byte("a: 1\n"), "b.yaml": []byte("a: 1\n")}); err == nil || len(written) != 0 {
		t.Errorf("through a link: %v %v", written, err)
	}
	files = map[string][]byte{"a.yaml": []byte("a: 2\n")}
	if written, err := writeAllInside(dir, []string{"a.yaml"}, files, map[string][]byte{"a.yaml": []byte("a: 1\n")}); err != nil || len(written) != 1 || mustRead(t, filepath.Join(dir, "a.yaml")) != "a: 2\n" {
		t.Errorf("a plain write: %v %v", written, err)
	}
	for _, e := range mustList(t, dir) {
		if strings.Contains(e, ".sax-fix") {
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

// The copy holds plain files and folders only: a record read through a link inside the folder
// is copied as the file it leads to; every folder config check reads is copied whole (a
// starter repo's .git and node_modules too: its digest and checks read them); a link anywhere
// else, or a config that is itself a link, refuses --fix, and nothing is written through it.
func TestFixCopyByContent(t *testing.T) {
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
	if fi, err := os.Lstat(filepath.Join(work, "samples", "a.json")); err != nil || !fi.Mode().IsRegular() || mustRead(t, filepath.Join(work, "samples", "a.json")) != "{}" {
		t.Errorf("the record through its link: %v %v", fi, err)
	}
	// A record linked out of the folder (absolute or relative) isn't read: the copy goes
	// through a root on the folder, which follows no link out of it.
	secret := filepath.Join(t.TempDir(), "outside.json")
	os.WriteFile(secret, []byte(`{"outside": true}`), 0o644)
	os.Symlink(secret, filepath.Join(dir, "samples", "abs.json"))
	rel, _ := filepath.Rel(filepath.Join(dir, "samples"), secret)
	os.Symlink(rel, filepath.Join(dir, "samples", "rel.json"))
	for _, name := range []string{"samples/abs.json", "samples/rel.json"} {
		if err := cp.copy(mustRoot(t, dir), fixInput{name: name, follow: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(work, filepath.FromSlash(name))); err == nil {
			t.Errorf("%s: a record out of the folder was copied", name)
		}
	}
	for _, name := range []string{"starter/.git/HEAD", "repo/app/index.js", "repo/app/.git/HEAD", "repo/app/node_modules/m"} {
		if _, err := os.Stat(filepath.Join(work, filepath.FromSlash(name))); err != nil {
			t.Errorf("%s not copied", name)
		}
	}
	// A link inside a starter repo refuses --fix.
	os.Symlink("index.js", filepath.Join(dir, "repo", "app", "main.js"))
	cp = &inputCopy{from: dir, to: t.TempDir(), root: "sax.yaml", done: map[string]bool{}}
	if err := cp.sync(); err == nil || !strings.Contains(err.Error(), "repo/app/main.js is a symbolic link") {
		t.Errorf("a link in a repo: %v", err)
	}
	// A config that is a link to a file elsewhere: refused before anything is copied or written.
	outside := filepath.Join(t.TempDir(), "real.yaml")
	body := "cases:\n  - id: ops/x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs/emails]\n    task: {{setup.x}} went out\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"
	os.WriteFile(outside, []byte(fixBase+body), 0o644)
	linked := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(linked, "sax.yaml")); err != nil {
		t.Skip(err)
	}
	for _, dry := range []bool{true, false} {
		if _, out, code := fixConfigIn(t, linked, dry); code != 2 || !strings.Contains(out, "refused: --fix edits a plain file") {
			t.Errorf("dry %v: %d %s", dry, code, out)
		}
		if mustRead(t, outside) != fixBase+body {
			t.Fatalf("dry %v: the linked file was edited", dry)
		}
	}
}

// The copy reads as config check reads the folder: a file in the way of a folder is copied as
// the file (config check says it isn't a folder), two names of one file stay one file (config
// check refuses an include listed twice), and a file or folder --fix can't read refuses it
// rather than being left out.
func TestFixCopyFaithful(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(fixBase+"include: [a.yaml, b.yaml]\ncases:\n  - {id: x, setup_files: seed/data}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("{}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "seed"), []byte("a file"), 0o644)
	if err := os.Link(filepath.Join(dir, "a.yaml"), filepath.Join(dir, "b.yaml")); err != nil {
		t.Skip(err)
	}
	work := t.TempDir()
	cp := &inputCopy{from: dir, to: work, root: "sax.yaml", done: map[string]bool{}}
	if err := cp.sync(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(work, "seed")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the file in the way: %v", err)
	}
	a, _ := os.Stat(filepath.Join(work, "a.yaml"))
	b, _ := os.Stat(filepath.Join(work, "b.yaml"))
	if a == nil || b == nil || !os.SameFile(a, b) {
		t.Error("two names of one include are two files in the copy")
	}
	if os.Geteuid() == 0 {
		return // root reads what mode 000 keeps from others
	}
	os.MkdirAll(filepath.Join(dir, "repo", "app"), 0o755)
	os.WriteFile(filepath.Join(dir, "repo", "app", "secret.txt"), []byte("x"), 0o000)
	os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(fixBase+"cases:\n  - {id: x, repo: app}\n"), 0o644)
	cp = &inputCopy{from: dir, to: t.TempDir(), root: "sax.yaml", done: map[string]bool{}}
	if err := cp.sync(); err == nil || !strings.Contains(err.Error(), "repo/app/secret.txt can't be read") {
		t.Errorf("an unreadable file in a repo: %v", err)
	}
}

// A flow collection opened on an earlier line counts; brackets in comments, quoted scalars
// (with their escapes) and block scalars don't; a quote inside a plain scalar isn't one.
func TestFlowAt(t *testing.T) {
	for _, c := range []struct {
		text string
		want bool
	}{
		{"cases: [\n  {id: a,\n   task: X", true},
		{"cases:\n  - {id: a}\n  - task: X", false},
		{"a: \"[\\\" {\"\nb: X", false},
		{"a: '[ '' {'\nb: X", false},
		{"a: it's [\nb: X", true},
		{"a: don't\nb: [x,\n  X", true},
		{"a: 1 # [ {\nb: X", false},
		{"a: |\n  [ text {\n  'q\nb: X", false},
		{"- task: >-\n    {[\n  id: [a,\n   X", true},
		{"- |\n  ['\n- X", false},
		{"a: {b: \"x\",\n  c: 'y'}\nd: X", false},
		{"- {\"k\":\"}\", task: X", true},
		{"a: x, 'y\nb: [c, 'd',\n  e: X", true},
		{"a: x\n  'y\nb: [c,\n  X", true},
		{"'a [b': 1\nc: X", false},
		{"\"a # b\": [x,\n  X", true},
	} {
		lines := strings.Split(c.text, "\n")
		last := lines[len(lines)-1]
		if got := flowAt(lines, len(lines)-1, strings.Index(last, "X")); got != c.want {
			t.Errorf("%q: %v", c.text, got)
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

func mustRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}
