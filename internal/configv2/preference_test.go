package configv2

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// TestPreferenceLowers: preference is v1's pick with its peers apart, and a config with only a
// preference expands.
func TestPreferenceLowers(t *testing.T) {
	dir := write(t, map[string]string{"sax.yaml": `version: 2
product: Veridex Identity
domains: [veridex.example]
docs: [https://docs.veridex.example]
preference:
  segment: developers verifying identity at signup
  peers:
    - {name: Idwell, domains: [idwell.example]}
  prompts:
    - {id: kyc, text: 'We add identity checks to signup, US only. Which API should we use?'}
  head_to_head:
    - {id: kyc-signup, candidates: [Veridex Identity, Idwell], use_case: 'We verify users at signup. We need one call.', runs: 4}
`})
	exp, ds := Load(filepath.Join(dir, "sax.yaml"))
	if exp == nil || ds.HasErrors() {
		t.Fatalf("%v", ds)
	}
	var doc struct {
		Pick  map[string]any   `json:"pick"`
		Peers []map[string]any `json:"peers"`
	}
	if err := json.Unmarshal(exp.Document, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Pick["segment"] == nil || doc.Pick["head_to_head"] == nil || doc.Pick["peers"] != nil || len(doc.Peers) != 1 || doc.Peers[0]["name"] != "Idwell" {
		t.Errorf("%s", exp.Document)
	}
}

// TestPreferenceChecked: a preference's keys are the tables' (a typo is V-UNKNOWN at its line,
// a number where text goes is text), and its findings point at their own lines.
func TestPreferenceChecked(t *testing.T) {
	head := "version: 2\nproduct: Veridex Identity\ndomains: [veridex.example]\ndocs: [https://docs.veridex.example]\n"
	dir := write(t, map[string]string{"sax.yaml": head + "preference:\n  segmnt: x\n  peers:\n    - {name: 2048, domains: [idwell.example]}\n  prompts:\n    - {id: kyc, text: 'Which API should we use?'}\n"})
	exp, ds := Load(filepath.Join(dir, "sax.yaml"))
	var unknown bool
	for _, d := range ds {
		unknown = unknown || d.Code == "V-UNKNOWN" && d.Line == 6
	}
	if !unknown {
		t.Errorf("a typo: %v", ds)
	}
	_ = exp
	dir = write(t, map[string]string{"sax.yaml": head + "preference:\n  peers:\n    - {name: 2048, domains: [idwell.example]}\n  prompts:\n    - {id: kyc, text: 'Which API should we use?'}\n"})
	exp, ds = Load(filepath.Join(dir, "sax.yaml"))
	if exp == nil || ds.HasErrors() || !strings.Contains(string(exp.Document), `"name": "2048"`) {
		t.Fatalf("%v %s", ds, exp.Document)
	}
	if p := exp.SourceMap["/pick/prompts/0"]; p.Line != 9 {
		t.Errorf("/pick/prompts/0 at %v", p)
	}
}

// A preference study asks open prompts, head-to-heads or both: prompts may be left out beside a
// head-to-head, and a study with neither is refused.
func TestPreferencePromptsOrHeadToHead(t *testing.T) {
	head := "version: 2\nproduct: Veridex Identity\ndomains: [veridex.example]\ndocs: [https://docs.veridex.example]\npreference:\n  peers:\n    - {name: Idwell, domains: [idwell.example]}\n"
	h2h := "  head_to_head:\n    - {id: kyc-signup, candidates: [Veridex Identity, Idwell], use_case: 'We verify users at signup. We need one call.', runs: 4}\n"
	if exp, ds := Load(filepath.Join(write(t, map[string]string{"sax.yaml": head + h2h}), "sax.yaml")); exp == nil || ds.HasErrors() {
		t.Errorf("head-to-head alone: %v", ds)
	}
	if _, ds := Load(filepath.Join(write(t, map[string]string{"sax.yaml": head}), "sax.yaml")); !hasCode(ds, "V-REQUIRED") {
		t.Errorf("neither: %v", ds)
	}
}
