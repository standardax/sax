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

// TestPickKey: pick: names the pick study and preference: is read as the same key, so a config
// written either way expands to the same document and digest (its starter folder's included);
// a config with both is refused (V-PICK-TWICE), and findings name the key as written.
func TestPickKey(t *testing.T) {
	head := "version: 2\nproduct: Veridex Identity\ndomains: [veridex.example]\ndocs: [https://docs.veridex.example]\n"
	study := `  segment: developers verifying identity at signup
  repo: starter
  peers:
    - {name: Idwell, domains: [idwell.example]}
  prompts:
    - {id: kyc, text: 'We add identity checks to signup, US only. Which API should we use?'}
`
	cases := "" // a config may hold only a pick study
	load := func(key string) *Expansion {
		t.Helper()
		dir := write(t, map[string]string{"sax.yaml": head + key + ":\n" + study + cases, "starter/README.md": "start here\n"})
		exp, ds := Load(filepath.Join(dir, "sax.yaml"))
		if exp == nil || ds.HasErrors() {
			t.Fatalf("%s: %v", key, ds)
		}
		return exp
	}
	pick, pref := load("pick"), load("preference")
	if string(pick.Document) != string(pref.Document) || pick.Digest != pref.Digest || len(pick.Assets) != 1 || pick.Assets[0] != pref.Assets[0] {
		t.Errorf("pick: and preference: expand differently:\n%s\n%s\n%v %v", pick.Document, pref.Document, pick.Assets, pref.Assets)
	}
	if pick.SourceMap["/pick/segment"] != pref.SourceMap["/pick/segment"] {
		t.Errorf("source maps: %v %v", pick.SourceMap["/pick/segment"], pref.SourceMap["/pick/segment"])
	}

	both := head + "pick:\n" + study + "preference:\n" + study + cases
	exp, ds := Load(filepath.Join(write(t, map[string]string{"sax.yaml": both, "starter/README.md": "x\n"}), "sax.yaml"))
	if exp != nil || !hasCode(ds, "V-PICK-TWICE") {
		t.Errorf("both keys: %v", ds)
	}
	for _, d := range ds {
		if d.Code == "V-PICK-TWICE" && (d.Line != 12 || d.Path != "preference") {
			t.Errorf("V-PICK-TWICE at %d %q", d.Line, d.Path)
		}
	}

	for _, key := range []string{"pick", "preference"} {
		bad := head + key + ":\n  repo: ../out\n  peers:\n    - {name: Idwell}\n" + cases
		_, ds := Load(filepath.Join(write(t, map[string]string{"sax.yaml": bad}), "sax.yaml"))
		if !hasCode(ds, "V-PATH") || !strings.Contains(ds.Error(), key+".repo") {
			t.Errorf("%s.repo: %v", key, ds)
		}
		_, ds = Load(filepath.Join(write(t, map[string]string{"sax.yaml": head + key + ":\n  peers:\n    - {name: Idwell}\n"}), "sax.yaml"))
		if !strings.Contains(ds.Error(), "a pick study asks") {
			t.Errorf("%s with neither: %v", key, ds)
		}
	}
}
