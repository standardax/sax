package configv2

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestSetupFilesCopiedIn: a case with setup files and no prepare of its own gets them copied into the workspace
// (v1 keeps setup files at /setup for Prepare alone); a case with a prepare, or a starter repo, keeps its own.
func TestSetupFilesCopiedIn(t *testing.T) {
	copyIn := []any{[]any{"/bin/cp", "-R", "/setup/.", "."}}
	for name, c := range map[string]struct {
		cfg  string
		want any
	}{
		"setup files alone": {setupCase("setup/"), copyIn},
		"with a prepare": {strings.Replace(repoCase("app", true), "    repo: app\n", "    repo: app\n    setup_files: setup/\n", 1),
			[]any{[]any{"npm", "ci"}}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := write(t, map[string]string{"sax.yaml": c.cfg, "setup/invoice.txt": "total 12\n", "repo/app/index.js": "x\n"})
			x, ds := Load(filepath.Join(dir, "sax.yaml"))
			if ds.HasErrors() {
				t.Fatalf("load: %v", ds)
			}
			var doc struct {
				Cases []struct {
					World map[string]any `json:"world"`
				} `json:"cases"`
			}
			if err := json.Unmarshal(x.Document, &doc); err != nil {
				t.Fatal(err)
			}
			if got := doc.Cases[0].World["prepare"]; !reflect.DeepEqual(got, c.want) {
				t.Fatalf("world.prepare = %v, want %v", got, c.want)
			}
		})
	}
}

// TestSetupFilesWithRepoNeedPrepare: a starter repo's case gets its setup files only while its own prepare runs, so
// setup files without one are refused rather than silently left out.
func TestSetupFilesWithRepoNeedPrepare(t *testing.T) {
	dir := write(t, map[string]string{"sax.yaml": strings.Replace(repoCase("app", false), "    repo: app\n", "    repo: app\n    setup_files: setup/\n", 1),
		"setup/invoice.txt": "total 12\n", "repo/app/index.js": "x\n"})
	_, ds := Load(filepath.Join(dir, "sax.yaml"))
	if !hasCode(ds, "V-SETUP-FILES") {
		t.Fatalf("want V-SETUP-FILES, got %v", ds)
	}
}
