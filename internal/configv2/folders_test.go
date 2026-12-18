package configv2

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const refPatchOK = "diff --git a/server.js b/server.js\n--- a/server.js\n+++ b/server.js\n@@ -1 +1 @@\n-listen(3000)\n+listen(3000) // done\n"

// readCase is a case with no starter repo, for a start.sh reference.
const readCase = `  - id: ops/did-it-bounce
    docs: [https://acme-mail.example/d]
    reference: ops-did-it-bounce
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`

func TestFolderName(t *testing.T) {
	for _, id := range []string{"ops/did-it-bounce", "a", strings.Repeat("abcdefghi/", 8) + "z"} {
		n := FolderName(id)
		if !folderNameRE.MatchString(n) || !strings.HasPrefix(n, strings.ReplaceAll(id, "/", "-")[:min(len(id), 20)]) {
			t.Errorf("FolderName(%q) = %q", id, n)
		}
	}
	if FolderName("ops/a-b") == FolderName("ops-a/b") {
		t.Fatal("two IDs share a folder name")
	}
}

func caseOfDoc(t *testing.T, exp *Expansion) map[string]any {
	t.Helper()
	var d struct {
		Cases []map[string]any `json:"cases"`
	}
	if err := json.Unmarshal(exp.Document, &d); err != nil || len(d.Cases) == 0 {
		t.Fatalf("document: %v", err)
	}
	return d.Cases[0]
}

func TestReferenceFound(t *testing.T) {
	dir := write(t, map[string]string{
		"sax.yaml":                             base + "cases:\n" + readCase,
		"reference/ops-did-it-bounce/start.sh": "sax-ref reply bounced\n",
	})
	exp, ds := Load(filepath.Join(dir, "sax.yaml"))
	if exp == nil {
		t.Fatal(ds)
	}
	if got := caseOfDoc(t, exp)["reference"]; got != "reference/ops-did-it-bounce" {
		t.Fatalf("reference = %v", got)
	}
	found := false
	for _, a := range exp.Assets {
		found = found || a.Kind == "reference" && a.Name == "reference/ops-did-it-bounce" && len(a.SHA256) == 64
	}
	if !found {
		t.Fatalf("no reference asset: %v", exp.Assets)
	}
	before := exp.Digest
	if err := os.WriteFile(filepath.Join(dir, "reference/ops-did-it-bounce/start.sh"), []byte("sax-ref reply delivered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if exp2, _ := Load(filepath.Join(dir, "sax.yaml")); exp2 == nil || exp2.Digest == before {
		t.Fatal("changing the reference didn't change the expansion's digest")
	}
	// A reference the case names must be there.
	if err := os.RemoveAll(filepath.Join(dir, "reference")); err != nil {
		t.Fatal(err)
	}
	if _, ds := Load(filepath.Join(dir, "sax.yaml")); !hasCode(ds, "V-REFERENCE") {
		t.Fatalf("a missing reference folder: want V-REFERENCE, got %v", ds)
	}
}

// A reference is in the plan's identity and not the case's: editing it changes the digest, never the case's assets.
func TestReferenceNotInCaseIdentity(t *testing.T) {
	dir := write(t, map[string]string{
		"sax.yaml":                             base + "cases:\n" + readCase,
		"reference/ops-did-it-bounce/start.sh": "sax-ref reply bounced\n",
	})
	exp, ds := Load(filepath.Join(dir, "sax.yaml"))
	if exp == nil {
		t.Fatal(ds)
	}
	for _, a := range exp.CaseAssets["ops/did-it-bounce"] {
		if a.Kind == "reference" {
			t.Fatal("the reference is among the case's assets (its hash)")
		}
	}
}

func TestReferenceName(t *testing.T) {
	cfg := strings.Replace(base+"cases:\n"+readCase, "reference: ops-did-it-bounce", "reference: Ops_Bounce", 1)
	dir := write(t, map[string]string{"sax.yaml": cfg})
	if _, ds := Load(filepath.Join(dir, "sax.yaml")); !hasCode(ds, "V-CASE") {
		t.Fatalf("want V-CASE, got %v", ds)
	}
}

func TestReferenceShapes(t *testing.T) {
	cases := map[string]struct {
		cfg   string
		files map[string]string
		want  string // a diagnostic code, "" for none
	}{
		"read case, start.sh":        {readCase, map[string]string{"reference/ops-did-it-bounce/start.sh": "x"}, ""},
		"read case, no start.sh":     {readCase, map[string]string{"reference/ops-did-it-bounce/helper.sh": "x"}, "V-REFERENCE"},
		"read case, app.patch":       {readCase, map[string]string{"reference/ops-did-it-bounce/start.sh": "x", "reference/ops-did-it-bounce/app.patch": refPatchOK}, "V-REFERENCE"},
		"read case, archive":         {readCase, map[string]string{"reference/ops-did-it-bounce/start.sh": "x", "reference/ops-did-it-bounce/lib.tgz": "x"}, "V-REFERENCE"},
		"build case, patch":          {"", map[string]string{"reference/a/app.patch": refPatchOK}, ""},
		"build case, start.sh":       {"", map[string]string{"reference/a/app.patch": refPatchOK, "reference/a/start.sh": "x"}, "V-REFERENCE"},
		"build case, no patch":       {"", map[string]string{"reference/a/notes.md": "x"}, "V-REFERENCE"},
		"build case, escaping patch": {"", map[string]string{"reference/a/app.patch": strings.ReplaceAll(refPatchOK, "server.js", "../../etc/x")}, "V-REFERENCE"},
		"build case, git patch":      {"", map[string]string{"reference/a/app.patch": strings.ReplaceAll(refPatchOK, "server.js", ".git/config")}, "V-REFERENCE"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"repo/app/server.js": "listen(3000)\n", "repo/app/package.json": "{}"}
			if c.cfg == "" {
				files["sax.yaml"] = strings.Replace(repoCase("app", false), "    repo: app\n", "    repo: app\n    reference: a\n", 1)
			} else {
				files["sax.yaml"] = base + "cases:\n" + c.cfg
			}
			for k, v := range c.files {
				files[k] = v
			}
			dir := write(t, files)
			_, ds := Load(filepath.Join(dir, "sax.yaml"))
			if c.want == "" && ds.HasErrors() {
				t.Fatalf("errors: %v", ds)
			}
			if c.want != "" && !hasCode(ds, c.want) {
				t.Fatalf("want %s, got %v", c.want, ds)
			}
		})
	}
}

func TestReferenceSymlinkRefused(t *testing.T) {
	outside := write(t, map[string]string{"start.sh": "x"})
	dir := write(t, map[string]string{"sax.yaml": base + "cases:\n" + readCase})
	symlink(t, outside, filepath.Join(dir, "reference/ops-did-it-bounce"))
	if _, ds := Load(filepath.Join(dir, "sax.yaml")); !hasCode(ds, "V-PATH") {
		t.Fatalf("want V-PATH, got %v", ds)
	}
	dir2 := write(t, map[string]string{"sax.yaml": base + "cases:\n" + readCase, "reference/ops-did-it-bounce/start.sh": "x"})
	symlink(t, filepath.Join(outside, "start.sh"), filepath.Join(dir2, "reference/ops-did-it-bounce/lib.sh"))
	if _, ds := Load(filepath.Join(dir2, "sax.yaml")); !hasCode(ds, "V-REFERENCE") {
		t.Fatalf("a link inside a reference: want V-REFERENCE, got %v", ds)
	}
}

func TestGradingFolder(t *testing.T) {
	cfg := strings.Replace(strings.Replace(base+"cases:\n"+readCase, "    task: x\n", "    task: x\n    grading: webhook\n", 1), "    reference: ops-did-it-bounce\n", "", 1)
	dir := write(t, map[string]string{"sax.yaml": cfg, "grading/webhook/check.sh": "exit 0\n"})
	exp, ds := Load(filepath.Join(dir, "sax.yaml"))
	if exp == nil {
		t.Fatal(ds)
	}
	if got := caseOfDoc(t, exp)["grading"]; got != "grading/webhook" {
		t.Fatalf("grading = %v", got)
	}
	ok := false
	for _, a := range exp.Assets {
		ok = ok || a.Kind == "grading" && a.Name == "grading/webhook"
	}
	if !ok {
		t.Fatalf("assets %v", exp.Assets)
	}
	missing := write(t, map[string]string{"sax.yaml": cfg})
	if _, ds := Load(filepath.Join(missing, "sax.yaml")); !hasCode(ds, "V-PATH") {
		t.Fatalf("a missing grading folder: want V-PATH, got %v", ds)
	}
	outside := write(t, map[string]string{"check.sh": "x"})
	dir2 := write(t, map[string]string{"sax.yaml": cfg})
	symlink(t, outside, filepath.Join(dir2, "grading/webhook"))
	if _, ds := Load(filepath.Join(dir2, "sax.yaml")); !hasCode(ds, "V-PATH") {
		t.Fatalf("want V-PATH, got %v", ds)
	}
}
