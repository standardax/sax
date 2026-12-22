package repocheck

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestDocClaimsMatchCode: the public docs' claims about what sax.yaml covers, what the free probe
// reads, what a Go suite adds and how many runs a full test makes stay true to the code (#441).
// When the code changes, change the docs with it.
func TestDocClaimsMatchCode(t *testing.T) {
	chdirRoot(t)
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// sax.yaml has no key for an attached MCP server, inboxes, services, a browser or a person, so
	// the docs send those jobs to a v1 vendor.json.
	// The JSON Schema is generated from internal/configv2 and kept in step by its TestSchema.
	var schema struct {
		Properties map[string]any `json:"properties"`
		Defs       map[string]struct {
			Properties map[string]any `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal([]byte(read("docs/check/config.v2.schema.json")), &schema); err != nil {
		t.Fatal(err)
	}
	caseDef, ok := schema.Defs["case"]
	if len(schema.Properties) == 0 || !ok || len(caseDef.Properties) == 0 {
		t.Fatal("docs/check/config.v2.schema.json: no config or case properties found")
	}
	for _, key := range []string{"mcp", "inboxes", "services", "browser", "person", "world"} {
		_, top := schema.Properties[key]
		_, inCase := caseDef.Properties[key]
		if top || inCase {
			t.Errorf("sax.yaml now has a %q key: update docs/README.md (When to graduate), docs/check/README.md and docs/check/fix.md, which say it hasn't", key)
		}
	}
	if !strings.Contains(read("docs/README.md"), "aren't in `sax.yaml` yet") {
		t.Error("docs/README.md no longer says which jobs aren't in sax.yaml yet")
	}

	// A Go suite can't register a harness, judge, inbox or secret backend (docs/extend/README.md).
	for _, name := range []string{"README.md", "docs/README.md", "context7.json"} {
		if strings.Contains(strings.ToLower(read(name)), "custom extensions") {
			t.Errorf("%s gives custom extensions as a reason for a Go suite: the registries are internal (docs/extend)", name)
		}
	}

	// The free probe reads an MCP server only when it's given one.
	for _, line := range strings.Split(read("README.md"), "\n") {
		if strings.Contains(line, "MCP handshakes") && !strings.Contains(line, "--mcp") {
			t.Errorf("README.md says the probe checks MCP handshakes without --mcp: %q", line)
		}
	}

	// The full test makes as many runs a case as -n says, 1 by default.
	n := regexp.MustCompile(`fs\.IntVar\(&f\.plan\.N, "n", (\d+),`).FindStringSubmatch(read("internal/cli/flagsets.go"))
	if n == nil {
		t.Fatal("internal/cli/flagsets.go: no -n flag found")
	}
	want := n[1] + " run a case"
	if n[1] != "1" {
		want = n[1] + " runs a case"
	}
	var row string
	for _, line := range strings.Split(read("skills/sax/names.md"), "\n") {
		if strings.HasPrefix(line, "| `full-test` |") {
			row = line
		}
	}
	if !strings.Contains(row, want) {
		t.Errorf("skills/sax/names.md's full-test row should say %q (-n defaults to %s): %q", want, n[1], row)
	}
}
