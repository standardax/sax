package saxcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/saxconfig"
)

// validate's mutants and coverage, and the manifest's generated part, as printed.
func TestPrintGenerated(t *testing.T) {
	c, dir := acmeConfig(t)
	var w bytes.Buffer
	printManifestGenerated(c, &w)
	if !strings.Contains(w.String(), "no recorded references yet") {
		t.Errorf("manifest without references:\n%s", w.String())
	}
	// The example's recorded run, made a recorded reference.
	p := filepath.Join(dir, "samples", "ops-did-it-bounce.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	m["format"], m["settled"], m["given"] = 2, map[string]any{"state": "pass"}, []string{}
	for i, q := range m["requests"].([]any) {
		q.(map[string]any)["at"] = i + 1 // format 2 records each request's time
	}
	m["recorded"] = map[string]any{"provenance": "reference", "case": "ops/did-it-bounce", "task_version": "task", "by": "test"}
	b, _ = json.Marshal(m)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err = saxconfig.Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Reset()
	printGenerated(&w, c, c.RunTests())
	out := w.String()
	for _, want := range []string{"Mutants of the recorded references (warnings):", "ops/did-it-bounce:", "none survived",
		"Coverage of the recorded references:", "task versions recorded 1 of 1 (task)"} {
		if !strings.Contains(out, want) {
			t.Errorf("validate's generated part lacks %q:\n%s", want, out)
		}
	}
	w.Reset()
	printManifestGenerated(c, &w)
	if !strings.Contains(w.String(), `test "a recorded run passes" grades samples/ops-did-it-bounce.json (task version task, recorded by test), expects pass`) {
		t.Errorf("manifest's generated part:\n%s", w.String())
	}
}
