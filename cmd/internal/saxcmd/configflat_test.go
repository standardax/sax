package saxcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/saxconfig"
)

func saxconfigProblem(path, msg string) saxconfig.Problem {
	return saxconfig.Problem{Path: path, Message: msg}
}

// acmeCopy copies the acme-mail example into a new folder.
func acmeCopy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range []string{"sax.yaml", "tests.yaml", "samples/ops-did-it-bounce.json"} {
		b, err := os.ReadFile(filepath.Join("../../../examples/v2/acme-mail", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runConfig(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(t.Context(), append([]string{"config"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

// Flatten never writes over one of the config's files (the map's name too), a file it didn't
// write, or a file of the config under another name (a hard link), and never writes through an
// existing file: it stages both files and renames them in. Its own earlier output it replaces.
func TestFlattenTargets(t *testing.T) {
	dir := acmeCopy(t)
	cfg := filepath.Join(dir, "sax.yaml")
	// The map's name is an include: refused, nothing written.
	inc := strings.Replace(mustRead(t, cfg), "include: [tests.yaml]", "include: [tests.yaml, out.map.json]", 1)
	if inc == mustRead(t, cfg) {
		t.Fatal("the example has no include line to extend")
	}
	os.WriteFile(filepath.Join(dir, "out.map.json"), []byte(`{"tests": []}`), 0o644)
	os.WriteFile(cfg, []byte(inc), 0o644)
	if code, _, errs := runConfig(t, "flatten", "-config", cfg, "-o", "out.yaml"); code != 2 || !strings.Contains(errs, "one of the config's own files") {
		t.Errorf("map over an include: %d %s", code, errs)
	}
	if b := mustRead(t, filepath.Join(dir, "out.map.json")); b != `{"tests": []}` {
		t.Error("the include was written over")
	}

	dir = acmeCopy(t)
	cfg = filepath.Join(dir, "sax.yaml")
	// A file flatten didn't write is never replaced.
	os.WriteFile(filepath.Join(dir, "sax.flat.yaml"), []byte("notes: mine\n"), 0o644)
	if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 1 || !strings.Contains(errs, "didn't write it") {
		t.Errorf("over another file: %d %s", code, errs)
	}
	if mustRead(t, filepath.Join(dir, "sax.flat.yaml")) != "notes: mine\n" {
		t.Error("another file was written over")
	}
	os.Remove(filepath.Join(dir, "sax.flat.yaml"))
	// A hard link to an include under the output's name is one of the config's files.
	if err := os.Link(filepath.Join(dir, "tests.yaml"), filepath.Join(dir, "sax.flat.yaml")); err == nil {
		if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 1 || !strings.Contains(errs, "one of the config's own files") {
			t.Errorf("over a hard link to an include: %d %s", code, errs)
		}
		os.Remove(filepath.Join(dir, "sax.flat.yaml"))
	}
	// Its own output, hard-linked from outside: replaced by a rename, the outside file kept.
	code, out, errs := runConfig(t, "flatten", "-config", cfg, "-format", "json")
	var res map[string]string
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || res["config"] != filepath.Join(dir, "sax.flat.yaml") || res["map"] == "" || res["digest"] == "" {
		t.Fatalf("flatten json: %d %q %s", code, out, errs)
	}
	outside := filepath.Join(t.TempDir(), "kept.yaml")
	if err := os.Link(filepath.Join(dir, "sax.flat.yaml"), outside); err == nil {
		before := mustRead(t, outside)
		os.WriteFile(cfg, []byte(strings.Replace(mustRead(t, cfg), "product: Acme Mail", "product: Acme Mail  # renamed", 1)), 0o644)
		if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 0 {
			t.Fatalf("flatten again: %d %s", code, errs)
		}
		if mustRead(t, outside) != before {
			t.Error("flatten wrote through a hard link")
		}
	}
	for _, e := range mustList(t, dir) {
		if strings.Contains(e, ".sax-flatten-") {
			t.Errorf("a staged file was left: %s", e)
		}
	}
}

// Flatten writes over its own earlier output only while the file is what it wrote: the map
// records the file's digest, so an edited flattened file (its header kept), a copied header,
// or a file whose map is gone is never replaced. A private config's output stays private.
func TestFlattenOwnOutputOnly(t *testing.T) {
	dir := acmeCopy(t)
	cfg := filepath.Join(dir, "sax.yaml")
	flat, flatMap := filepath.Join(dir, "sax.flat.yaml"), filepath.Join(dir, "sax.flat.map.json")
	if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 0 {
		t.Fatalf("flatten: %d %s", code, errs)
	}
	if !configv2.FlatPair("sax.flat.yaml", []byte(mustRead(t, flat)), []byte(mustRead(t, flatMap))) {
		t.Fatal("flatten's own pair doesn't check")
	}
	if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 0 {
		t.Fatalf("flatten over its own output: %d %s", code, errs)
	}
	edited := mustRead(t, flat) + "# my notes\n"
	os.WriteFile(flat, []byte(edited), 0o644)
	if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 1 || !strings.Contains(errs, "changed since") || mustRead(t, flat) != edited {
		t.Errorf("over an edited flattened file: %d %s", code, errs)
	}
	os.Remove(flatMap)
	if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 1 || mustRead(t, flat) != edited {
		t.Errorf("without its map: %d %s", code, errs)
	}
	// A copied header on a file of one's own.
	header, _, _ := strings.Cut(edited, "\n")
	mine := header + "\nnotes: mine\n"
	os.WriteFile(flat, []byte(mine), 0o644)
	os.WriteFile(flatMap, []byte(`{"file": "sax.flat.yaml", "digest": "x", "lines": {}}`), 0o644)
	if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 1 || mustRead(t, flat) != mine {
		t.Errorf("over a copied header: %d %s", code, errs)
	}
	// 0600 sources give 0600 outputs, whatever the umask.
	dir = acmeCopy(t)
	cfg = filepath.Join(dir, "sax.yaml")
	os.Chmod(cfg, 0o600)
	if code, _, errs := runConfig(t, "flatten", "-config", cfg); code != 0 {
		t.Fatalf("flatten: %d %s", code, errs)
	}
	for _, name := range []string{"sax.flat.yaml", "sax.flat.map.json"} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", name, fi.Mode(), err)
		}
	}
}

// A flattened file's header is the exact line flatten writes, never a line that merely holds
// its words.
func TestIsFlatExact(t *testing.T) {
	for b, want := range map[string]bool{
		"# One file of sax.yaml and its includes, from sax-check config flatten: edit those, not this.\nx: 1\n": true,
		"# One file of sax.yaml and its includes, from sax-check config flatten: edit those, not this. extra\n": false,
		"# One file of my notes, from sax-check config flatten\n":                                               false,
		"x: 1 # One file of sax.yaml and its includes, from sax-check config flatten: edit those, not this.\n":  false,
	} {
		if configv2.IsFlat([]byte(b)) != want {
			t.Errorf("%q: %v", b, !want)
		}
	}
}

// A config of 256 to 512 KiB across its files flattens into one file that reads back: a
// flattened file may be as large as a whole config.
func TestFlattenLargeConfig(t *testing.T) {
	dir := acmeCopy(t)
	cfg := filepath.Join(dir, "sax.yaml")
	// not_secrets concatenate across files: 4 long ones in the root, 2 in the include.
	long := func(c string, n int) string {
		var b strings.Builder
		b.WriteString("not_secrets:\n")
		for i := range n {
			b.WriteString("  - {pattern: '" + strings.Repeat(c, 50<<10) + string(rune('a'+i)) + "'}\n")
		}
		return b.String()
	}
	os.WriteFile(cfg, []byte(mustRead(t, cfg)+long("p", 4)), 0o644)
	os.WriteFile(filepath.Join(dir, "tests.yaml"), []byte(mustRead(t, filepath.Join(dir, "tests.yaml"))+long("q", 2)), 0o644)
	if code, out, errs := runConfig(t, "flatten", "-config", cfg); code != 0 {
		t.Fatalf("flatten: %d %s %s", code, out, errs)
	}
	if fi, err := os.Stat(filepath.Join(dir, "sax.flat.yaml")); err != nil || fi.Size() <= 256<<10 {
		t.Fatalf("the flattened file: %v %v", fi, err)
	}
	if code, out, _ := runConfig(t, "check", "-config", filepath.Join(dir, "sax.flat.yaml")); code != 0 {
		t.Errorf("the flattened file: %d %.500s", code, out)
	}
}

// A config whose folders don't resolve (a repo reached through a link) isn't flattened: flatten
// loads the config against its own folder first.
func TestFlattenResolvesFirst(t *testing.T) {
	dir := acmeCopy(t)
	cfg := filepath.Join(dir, "sax.yaml")
	os.WriteFile(cfg, []byte(strings.Replace(mustRead(t, cfg), "product: Acme Mail", "product: Acme Mail\npreference:\n  repo: starter\n  peers:\n    - {name: Postbox, domains: [postbox.example]}\n  prompts:\n    - {id: receipts, text: 'Which email API should I use for receipts?'}", 1)), 0o644)
	os.Symlink(t.TempDir(), filepath.Join(dir, "starter"))
	if code, out, _ := runConfig(t, "flatten", "-config", cfg); code != 1 || !strings.Contains(out, "V-PATH") {
		t.Errorf("flatten with a linked repo: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "sax.flat.yaml")); err == nil {
		t.Error("written")
	}
}

// config expand writes nothing on stderr when the config is clean.
func TestExpandQuietWhenClean(t *testing.T) {
	if code, _, errs := runConfig(t, "expand", "-config", "../../../examples/v2/acme-mail/sax.yaml"); code != 0 || errs != "" {
		t.Errorf("%d %q", code, errs)
	}
}

// config expand --format json carries its warnings beside the document, on stdout, in one
// object (a reader of stdout alone sees them); in text, the document is as it was.
func TestExpandJSONWarnings(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "sax.yaml")
	os.WriteFile(cfg, []byte(fixBase+"cases:\n  - id: ops/x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs/emails]\n    task: Did it bounce?\n    standard: {skip: [stray]}\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"), 0o644)
	code, out, errs := runConfig(t, "expand", "-config", cfg, "--format", "json")
	var res struct {
		Document json.RawMessage       `json:"document"`
		Warnings []configv2.Diagnostic `json:"warnings"`
	}
	if code != 0 || errs != "" || json.Unmarshal([]byte(out), &res) != nil || len(res.Warnings) != 1 || res.Warnings[0].Code != "W-STANDARD-OFF" || !json.Valid(res.Document) {
		t.Errorf("json: %d %q %q", code, out, errs)
	}
	code, out, errs = runConfig(t, "expand", "-config", cfg, "-map", "--format", "json")
	var m map[string]json.RawMessage
	if code != 0 || json.Unmarshal([]byte(out), &m) != nil || m["warnings"] == nil || m["map"] == nil {
		t.Errorf("map json: %d %q %q", code, out, errs)
	}
	code, out, errs = runConfig(t, "expand", "-config", cfg)
	if code != 0 || !strings.Contains(errs, "W-STANDARD-OFF") || !json.Valid([]byte(out)) || strings.Contains(out, `"warnings"`) {
		t.Errorf("text: %d %q %q", code, out, errs)
	}
}

// config -h prints its usage and exits 0 whatever follows it (the global --format json among
// them).
func TestConfigHelpWithFlags(t *testing.T) {
	var out, errb bytes.Buffer
	if code := entry(t.Context(), []string{"--format", "json", "config", "-h"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "usage: sax-check config") {
		t.Errorf("%d %q %q", code, out.String(), errb.String())
	}
	if code, out, _ := runConfig(t, "--help", "--format", "json"); code != 0 || !strings.Contains(out, "usage: sax-check config") {
		t.Errorf("%d %q", code, out)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustList(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// config check reports what sax-check's own loader refuses (a pick study's starter folder that
// names the product), and a starter folder reached through a link (V-PATH).
func TestCheckReportsPickRepo(t *testing.T) {
	dir := acmeCopy(t)
	cfg := filepath.Join(dir, "sax.yaml")
	os.WriteFile(cfg, []byte(strings.Replace(mustRead(t, cfg), "product: Acme Mail", "product: Acme Mail\npreference:\n  repo: starter\n  peers:\n    - {name: Postbox, domains: [postbox.example]}\n  prompts:\n    - {id: receipts, text: 'Which email API should I use for receipts?'}", 1)), 0o644)
	os.MkdirAll(filepath.Join(dir, "starter"), 0o755)
	os.WriteFile(filepath.Join(dir, "starter", "README.md"), []byte("We send receipts with Acme Mail.\n"), 0o644)
	if code, out, _ := runConfig(t, "check", "-config", cfg); code != 1 || !strings.Contains(out, "pick.repo") || !strings.Contains(out, "names the product") {
		t.Errorf("a starter folder naming the product: %d %s", code, out)
	}
	// Placed where the config wrote the starter folder, not at the root file's start.
	_, out, _ := runConfig(t, "check", "-config", cfg, "--format", "json")
	var res struct{ Diagnostics []configv2.Diagnostic }
	json.Unmarshal([]byte(out), &res)
	placed := false
	for _, d := range res.Diagnostics {
		placed = placed || d.Code == "V-CONFIG" && d.File == "sax.yaml" && d.Line > 1 && d.Path == "/pick/repo"
	}
	if !placed {
		t.Errorf("the starter folder's finding has no place: %s", out)
	}
	os.RemoveAll(filepath.Join(dir, "starter"))
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "notes.md"), []byte("x"), 0o644)
	os.Symlink(outside, filepath.Join(dir, "starter"))
	if code, out, _ := runConfig(t, "check", "-config", cfg); code != 1 || !strings.Contains(out, "V-PATH") {
		t.Errorf("a linked starter folder: %d %s", code, out)
	}
}

// A downstream problem in a v2 config has its file, line and column as fields, its own code, and
// the expansion's pointer as its path.
func TestDownstreamStructured(t *testing.T) {
	d := problemDiagnostic(saxconfigProblem("cases/ops.yaml:12:7 (expanded /cases/0/checks/2)", "V-H2H-BARE the use case is bare"), "V-LOAD", configv2.Error, "sax.yaml", nil)
	if d.File != "cases/ops.yaml" || d.Line != 12 || d.Col != 7 || d.Path != "/cases/0/checks/2" || d.Code != "V-H2H-BARE" || d.Message != "the use case is bare" {
		t.Errorf("%+v", d)
	}
	d = problemDiagnostic(saxconfigProblem("", "something wrong"), "V-LOAD", configv2.Error, "/x/sax.yaml", nil)
	if d.File != "sax.yaml" || d.Code != "V-LOAD" {
		t.Errorf("%+v", d)
	}
	// A pointer the loader didn't place (a test's failure) is placed through the source map,
	// at the nearest pointer above it the v2 config wrote; the file is always a file, the
	// pointer always the path.
	exp := &configv2.Expansion{SourceMap: map[string]configv2.Pos{"/tests/2": {File: "tests.yaml", Line: 24, Col: 5}}}
	d = problemDiagnostic(saxconfigProblem("/tests/2/expect", "the test fails"), "V-TEST", configv2.Error, "/x/sax.yaml", exp)
	if d.File != "tests.yaml" || d.Line != 24 || d.Col != 5 || d.Path != "/tests/2/expect" || d.Code != "V-TEST" {
		t.Errorf("mapped: %+v", d)
	}
	for _, e := range []*configv2.Expansion{exp, nil} {
		d = problemDiagnostic(saxconfigProblem("/tests/9", "the test fails"), "V-TEST", configv2.Error, "/x/sax.yaml", e)
		if d.File != "sax.yaml" || d.Line != 0 || d.Path != "/tests/9" {
			t.Errorf("unmapped: %+v", d)
		}
	}
	// Several problems in one message: one code, never repeated in the message.
	d = problemDiagnostic(saxconfigProblem("/pick/prompts/0/id", "V-CONFIG pick.prompts[0].id: want an ID\npick.repo: not a folder"), "V-CONFIG", configv2.Error, "/x/vendor.json", nil)
	if d.Code != "V-CONFIG" || strings.HasPrefix(d.Message, "V-") || !strings.Contains(d.Message, "\npick.repo") {
		t.Errorf("several problems: %+v", d)
	}
	if p := fieldPointer("pick.prompts[0].id: want an ID"); p != "/pick/prompts/0/id" {
		t.Errorf("fieldPointer %q", p)
	}
	if p := fieldPointer("the config isn't valid"); p != "" {
		t.Errorf("fieldPointer %q", p)
	}
}
