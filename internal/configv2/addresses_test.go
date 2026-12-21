package configv2

import "testing"

// has_addresses beside only_addresses says what the recipients are: an answer matched by the pair
// isn't weak when only_addresses' own matcher names a value, and the pair carries the run's token
// when that matcher does. present beside only_addresses never did (it holds on []).
func TestAddressesPairing(t *testing.T) {
	for body, weak := range map[string]bool{
		`{to: {all_of: [{has_addresses: true}, {only_addresses: {suffix: '@test.acme-mail.example'}}]}}`: false,
		`{to: {all_of: [{present: true}, {only_addresses: {suffix: '@test.acme-mail.example'}}]}}`:       true,
		`{to: {all_of: [{has_addresses: true}, {only_addresses: {regex: '.*'}}]}}`:                       true,
		`{to: {has_addresses: true}}`: true,
	} {
		_, ds := load(t, base+`cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: Send the report.
    verify:
      - calls: POST /emails
        body: `+body+`
`)
		if got := diag(ds, "V-WEAK-ANSWER").Code != ""; got != weak {
			t.Errorf("%s: weak %v, want %v", body, got, weak)
		}
	}
	for src, want := range map[string]bool{
		`m: {all_of: [{has_addresses: true}, {only_addresses: {contains: '{{run.token}}'}}]}`: true,
		`m: {all_of: [{present: true}, {only_addresses: {contains: '{{run.token}}'}}]}`:       false,
		`m: {only_addresses: {contains: '{{run.token}}'}}`:                                    false,
	} {
		d := &diags{}
		root := readYAML("t.yaml", []byte(src+"\n"), &limits{nodes: MaxNodes, maxScalar: MaxScalarBytes, maxDepth: MaxDepth}, d)
		if root == nil {
			t.Fatalf("%s: %v", src, d)
		}
		if got := matcherRequiresToken(root.Get("m")); got != want {
			t.Errorf("%s: requires the token %v, want %v", src, got, want)
		}
	}
}
