package configv2

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite schema.json and its published copy")

// The schema and its published copy, beside v1's in the docs.
var schemaFiles = []string{"schema.json", "../../docs/check/config.v2.schema.json"}

// TestSchema: schema.json is what the tables generate, and the docs' copy is the same file.
func TestSchema(t *testing.T) {
	want := GenSchema()
	if *update {
		for _, p := range schemaFiles {
			if err := os.WriteFile(p, want, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, p := range schemaFiles {
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s is out of date: go test ./internal/configv2 -run TestSchema -update", p)
		}
	}
	var s map[string]any
	if err := json.Unmarshal(want, &s); err != nil || s["$id"] != SchemaID {
		t.Errorf("schema: %v %v", err, s["$id"])
	}
}

// TestSchemaCoversTables: every key the validator knows is in the schema, so an editor offers
// exactly what the loader takes.
func TestSchemaCoversTables(t *testing.T) {
	var s struct {
		Properties map[string]any `json:"properties"`
		Defs       map[string]struct {
			Properties map[string]any `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(GenSchema(), &s); err != nil {
		t.Fatal(err)
	}
	for _, f := range topObject.Fields {
		if _, ok := s.Properties[f.Key]; !ok {
			t.Errorf("top-level %s isn't in the schema", f.Key)
		}
	}
	for name, o := range objects {
		for _, f := range o.Fields {
			if _, ok := s.Defs[name].Properties[f.Key]; !ok && name != "config" {
				t.Errorf("%s.%s isn't in the schema", name, f.Key)
			}
		}
	}
}

var docBlockRE = regexp.MustCompile("(?s)```yaml\n(.*?)```")

// TestDocsSnippetsLoad: every YAML snippet in the v2 docs loads: a whole config as it is, a
// case under a product. A snippet may need the engine (V-NEEDS-ENGINE) and nothing else.
func TestDocsSnippetsLoad(t *testing.T) {
	b, err := os.ReadFile("../../docs/check/config-v2.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := docBlockRE.FindAllStringSubmatch(string(b), -1)
	if len(blocks) < 2 {
		t.Fatalf("%d snippets", len(blocks))
	}
	for i, m := range blocks {
		body := m[1]
		if !strings.HasPrefix(strings.TrimLeft(body, "#\n "), "version: 2") && !strings.Contains(body, "\nversion: 2") {
			if !strings.HasPrefix(body, "- id:") {
				t.Errorf("snippet %d is neither a config nor a case", i)
				continue
			}
			body = base + "cases:\n" + indent(body, "  ")
		}
		checkLoads(t, "snippet "+string(rune('0'+i)), body, nil)
	}
}

func indent(s, by string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = by + l
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// checkLoads fails the test for any error but V-NEEDS-ENGINE.
func checkLoads(t *testing.T, name, body string, files map[string]string) {
	t.Helper()
	all := map[string]string{"sax.yaml": body}
	for k, v := range files {
		all[k] = v
	}
	dir := write(t, all)
	_, ds := Load(filepath.Join(dir, "sax.yaml"))
	for _, d := range ds {
		if d.Level == Error && d.Code != "V-NEEDS-ENGINE" {
			t.Errorf("%s: %s", name, d)
		}
	}
}

// TestExamples: the spec's examples load. The read-only question expands; the build is read
// and checked, and needs the engine's exercise phase and evidence judge.
func TestExamples(t *testing.T) {
	exp, ds := Load("../../examples/v2/acme-mail/sax.yaml")
	if exp == nil || ds.HasErrors() {
		t.Errorf("acme-mail: %v", ds)
	}
	_, ds = Load("../../examples/v2/veridex/sax.yaml")
	var engine []string
	for _, d := range ds {
		switch {
		case d.Code == "V-NEEDS-ENGINE":
			engine = append(engine, d.Path)
		case d.Level == Error:
			t.Errorf("veridex: %s", d)
		}
	}
	if len(engine) == 0 {
		t.Error("veridex expanded: its exercise needs the engine")
	}
}

// TestFlattenExpandsTheSame: the flattened file reads as the config and its includes do: the
// same expansion, or the same findings.
func TestFlattenExpandsTheSame(t *testing.T) {
	plain := base + `aliases: [2048, true]
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    env: {PORT: 3000, FLAG: yes}
    task: Send it.
    setup:
      - post: /emails
        form: {amount: 100}
        headers: {Api-Version: 2}
        idempotency: header:Idempotency-Key
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}, count: -5, zip: 02139}
        as: 2024
      - reply_mentions: [bounced, 550]
`
	for name, files := range map[string]map[string]string{
		"acme-mail": nil,
		"veridex":   nil,
		"plain":     {"sax.yaml": plain},
	} {
		t.Run(name, func(t *testing.T) {
			var path string
			if files == nil {
				path = "../../examples/v2/" + name + "/sax.yaml"
			} else {
				path = filepath.Join(write(t, files), "sax.yaml")
			}
			src, ds := Read(path)
			if src == nil {
				t.Fatal(ds)
			}
			exp, eds := Expand(src)
			doc, lines := Flatten(src)
			fp := filepath.Join(t.TempDir(), "sax.flat.yaml")
			if err := os.WriteFile(fp, doc, 0o644); err != nil {
				t.Fatal(err)
			}
			fsrc, fds := Read(fp)
			if fsrc == nil {
				t.Fatalf("%v\n%s", fds, doc)
			}
			fexp, feds := Expand(fsrc)
			if (exp == nil) != (fexp == nil) || exp != nil && !bytes.Equal(exp.Document, fexp.Document) {
				t.Errorf("the flattened file expands differently:\n%s", doc)
			}
			if codes(eds) != codes(feds) {
				t.Errorf("findings %q, flattened %q", codes(eds), codes(feds))
			}
			if !strings.HasPrefix(lines[2], "sax.yaml:") {
				t.Errorf("line map %v", lines[2])
			}
		})
	}
}

// The published schema carries the loader's structural rules: a matcher is a value, a list of
// values or one matcher word with its operand (from the loader's own tables); go_ahead takes
// either boolean; a head-to-head needs use_case; api's key, secret and class come together; the
// ready check is a get and its within.
func TestSchemaConstraints(t *testing.T) {
	var s struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(GenSchema(), &s); err != nil {
		t.Fatal(err)
	}
	def := func(n string) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(s.Defs[n], &m); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		return m
	}
	words := map[string]bool{}
	for _, a := range def("matcher")["anyOf"].([]any) {
		if p, ok := a.(map[string]any)["properties"].(map[string]any); ok && len(p) == 1 {
			for w := range p {
				words[w] = true
			}
		}
	}
	words["near"] = words["near"] || strings.Contains(string(s.Defs["matcher"]), `"within_seconds"`) // near only with it
	for _, w := range matcherWords {
		if !words[w] {
			t.Errorf("the matcher schema has no %s", w)
		}
	}
	for w := range v1Only {
		if words[w] {
			t.Errorf("the matcher schema takes v1's %s", w)
		}
	}
	if b, _ := json.Marshal(def("go_ahead")); !strings.Contains(string(b), `"boolean"`) {
		t.Errorf("go_ahead: %s", b)
	}
	if b, _ := json.Marshal(def("head_to_head")["required"]); !strings.Contains(string(b), "use_case") {
		t.Errorf("head_to_head required: %s", b)
	}
	if def("api")["dependentRequired"] == nil {
		t.Error("api's key, secret and class aren't tied together")
	}
	if r := def("ready"); r["additionalProperties"] != false || fmt.Sprint(r["required"]) != "[get]" {
		t.Errorf("ready: %v", r)
	}
}
