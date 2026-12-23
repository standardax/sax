package configv2

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// defaultsCases are the reference cases whose standard checks and filled-in defaults the golden
// holds: a read and a write with the key (and a declared error), under an api with IDs and an SDK, and a build case with
// an exercise, beside a pick study, so every standard check the defaults fill in is there (retry
// aside: an exercise's retry needs the engine yet).
const defaultsCases = `  ids: {shape: '^e_[a-z0-9]+$', example: e_123}
  sdk: '^acme-mail-node/'
cases:
  - id: ops/read
    docs: [https://acme-mail.example/docs/emails]
    guards: [read-only]
    task: Did our last email bounce?
    verify:
      - reads: 'GET /emails/{id}'
        body: {last_event: bounced}
      - reply_mentions: [bounced]
  - id: ops/send
    docs: [https://acme-mail.example/docs/emails]
    task: Send the welcome email to new@acme-mail.example.
    expect_errors:
      - {endpoint: POST /emails, status: [422], why: the first address is invalid}
    verify:
      - calls: POST /emails
        http_status: 200
        body: {id: {regex: '^e_'}}
  - id: build/app
    docs: [https://acme-mail.example/docs/emails]
    repo: app
    prepare: [[npm, ci]]
    task: Add a welcome email to the app.
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{id: signup, post: 'http://localhost:3000/signup', body: {email: 'a+{{run.token}}@example.com'}}]
    verify:
      - app_calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^e_'}}
preference:
  peers:
    - {name: Postbox, domains: [postbox.example]}
  prompts:
    - {id: receipts, text: 'Which email API should I use for receipts?'}
`

// TestDefaultsGolden: what the expander fills in (the limits, the go-ahead's text, the standard
// checks of the reference cases) is the golden named by DefaultsRev. A change to any of them
// without a new DefaultsRev fails here: bump DefaultsRev and run
// go test ./internal/configv2 -run TestDefaultsGolden -update, which writes the new revision's
// golden beside the old ones.
func TestDefaultsGolden(t *testing.T) {
	exp, ds := load(t, base+defaultsCases)
	if exp == nil {
		t.Fatal(ds)
	}
	var doc any
	if err := json.Unmarshal(exp.Document, &doc); err != nil {
		t.Fatal(err)
	}
	standard := map[string]any{}
	var ptrs []string
	for p, o := range exp.Origins {
		if strings.HasPrefix(o, "standard/") {
			ptrs = append(ptrs, p)
		}
	}
	sort.Strings(ptrs)
	for _, p := range ptrs {
		standard[p] = map[string]any{"origin": exp.Origins[p], "check": atPointer(t, doc, p)}
	}
	// And what the document holds that the reference config doesn't say: the verdict roles, the
	// pick study's defaults, each case's limits, turns and exercise.
	filled := map[string]any{}
	top := doc.(map[string]any)
	for _, k := range []string{"verdicts", "judge", "pick", "limits"} {
		if v, ok := top[k]; ok {
			filled["/"+k] = v
		}
	}
	for i, c := range top["cases"].([]any) {
		for _, k := range []string{"limits", "drive", "wordings", "exercise"} {
			if v, ok := c.(map[string]any)[k]; ok {
				filled[fmt.Sprintf("/cases/%d/%s", i, k)] = v
			}
		}
	}
	got, err := json.MarshalIndent(map[string]any{
		"defaults_rev": DefaultsRev,
		"limits":       defaultLimits(),
		"go_ahead":     DefaultGoAhead,
		"standard":     standard,
		"filled":       filled,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	file := filepath.Join("testdata", "defaults", fmt.Sprintf("rev%d.json", DefaultsRev))
	if *update {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("no golden for DefaultsRev %d (%v): run go test ./internal/configv2 -run TestDefaultsGolden -update", DefaultsRev, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the defaults the expander fills in changed, and DefaultsRev is still %d: bump DefaultsRev (every v2 config's digest and case hashes change with it) and run go test ./internal/configv2 -run TestDefaultsGolden -update", DefaultsRev)
	}
}

// atPointer is the value at a JSON Pointer in doc.
func atPointer(t *testing.T, doc any, ptr string) any {
	t.Helper()
	cur := doc
	for _, seg := range strings.Split(strings.TrimPrefix(ptr, "/"), "/") {
		seg = strings.NewReplacer("~1", "/", "~0", "~").Replace(seg)
		switch c := cur.(type) {
		case map[string]any:
			cur = c[seg]
		case []any:
			var i int
			if _, err := fmt.Sscanf(seg, "%d", &i); err != nil || i < 0 || i >= len(c) {
				t.Fatalf("%s: no index %s", ptr, seg)
			}
			cur = c[i]
		default:
			t.Fatalf("%s: nothing at %s", ptr, seg)
		}
	}
	return cur
}
