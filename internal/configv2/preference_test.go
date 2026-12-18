package configv2

import (
	"encoding/json"
	"path/filepath"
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
