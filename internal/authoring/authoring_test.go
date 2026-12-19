package authoring

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/configv2"
)

// load writes base and the example's cases into a folder and loads them as a v2 config.
func load(t *testing.T, name string, extra map[string]string) configv2.Diagnostics {
	t.Helper()
	base, _ := Example("base")
	ex, err := Example(name)
	if err != nil {
		t.Fatal(err)
	}
	var cases strings.Builder
	for _, l := range strings.Split(strings.TrimRight(ex, "\n"), "\n") {
		cases.WriteString("  " + l + "\n")
	}
	dir := t.TempDir()
	files := map[string]string{"sax.yaml": base + "cases:\n" + cases.String()}
	if WholeConfig(ex) {
		files["sax.yaml"] = ex
	}
	for k, v := range extra {
		files[k] = v
	}
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, ds := configv2.Load(filepath.Join(dir, "sax.yaml"))
	return ds
}

// TestExamplesCheck: a passing example loads with no finding at all (none filtered, the
// engine's refusals included: the instructions teach only what this sax accepts), and a failing
// one is refused with the code it names.
func TestExamplesCheck(t *testing.T) {
	repo := map[string]string{}
	_ = fs.WalkDir(files, "examples/repo", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := files.ReadFile(p)
			repo[strings.TrimPrefix(p, "examples/")] = string(b)
		}
		return err
	})
	for _, p := range References() {
		b, _ := Reference(p)
		repo["reference/"+p] = b
	}
	for _, name := range Examples() {
		ex, _ := Example(name)
		ds := load(t, name, repo)
		var codes []string
		for _, d := range ds {
			if d.Level == configv2.Error {
				codes = append(codes, d.Code)
			}
		}
		switch want := FailsWith(ex); {
		case want == "" && len(ds) > 0:
			t.Errorf("%s should pass config check with no finding: %v", name, ds)
		case want != "" && !slices.Contains(codes, want):
			t.Errorf("%s should fail with %s: %v", name, want, ds)
		}
	}
}

// TestBuildExampleLoads: the fuller build example the examples topic names loads with no error.
func TestBuildExampleLoads(t *testing.T) {
	_, ds := configv2.Load(filepath.Join("..", "..", "examples", "v2", "veridex", "sax.yaml"))
	for _, d := range ds {
		if d.Level == configv2.Error {
			t.Errorf("veridex: %v", d)
		}
	}
}

// TestTopics: every topic has its text, every example a topic names exists, and the index lists
// them all.
func TestTopics(t *testing.T) {
	idx := Index()
	for _, topic := range Topics {
		s, err := Text(topic)
		if err != nil || !strings.HasPrefix(s, "# ") || strings.Contains(s, "{{example") {
			t.Errorf("%s: %v %.80q", topic, err, s)
		}
		if !strings.Contains(idx, topic) || Summary[topic] == "" {
			t.Errorf("index misses %s", topic)
		}
	}
	if _, err := Text("kinds"); err == nil {
		t.Error("an unknown topic")
	}
	if !strings.Contains(idx, SchemaVersion) {
		t.Error("the index names no schema version")
	}
}

// TestTopicCodesExist: every finding code the topics name is one config check can report.
func TestTopicCodesExist(t *testing.T) {
	var src strings.Builder
	files, _ := filepath.Glob(filepath.Join("..", "configv2", "*.go"))
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			b, _ := os.ReadFile(f)
			src.Write(b)
		}
	}
	codeRE := regexp.MustCompile("`([VW]-[A-Z][A-Z0-9-]+)`")
	for _, topic := range Topics {
		text, _ := Text(topic)
		for _, m := range codeRE.FindAllStringSubmatch(text, -1) {
			if !strings.Contains(src.String(), `"`+m[1]+`"`) {
				t.Errorf("%s names %s, which config check never reports", topic, m[1])
			}
		}
	}
}

// TestWorkedExamples: the three worked examples (a read, a state-proved write, a build) name a reference, and
// each reference the examples topic prints is one of the example references, so a copied case finds its folder.
func TestWorkedExamples(t *testing.T) {
	text, err := Text("examples")
	if err != nil {
		t.Fatal(err)
	}
	for name, ref := range map[string]string{"read-pass": "did-it-bounce/start.sh", "write-state": "cancel-reminder/start.sh", "build-pass": "verify-signup/app.patch"} {
		ex, _ := Example(name)
		dir, _, _ := strings.Cut(ref, "/")
		if !strings.Contains(ex, "reference: "+dir+"\n") || !slices.Contains(References(), ref) {
			t.Errorf("%s: no reference %s", name, ref)
		}
		body, _ := Reference(ref)
		if !strings.Contains(text, body) {
			t.Errorf("the examples topic doesn't print %s", ref)
		}
	}
	for _, ref := range References() {
		body, _ := Reference(ref)
		if strings.HasSuffix(ref, ".sh") && (!strings.Contains(body, "set -eu") || !strings.Contains(body, "--fail-with-body") || !strings.Contains(body, "sax-ref reply")) {
			t.Errorf("%s doesn't follow the references topic's rules", ref)
		}
	}
}

// TestExamplesMatchListsAsLists: mail APIs send `to` as a list, and a text matcher never matches a list, so every
// example's `to:` fact matches it with a list or address matcher.
func TestExamplesMatchListsAsLists(t *testing.T) {
	toRE := regexp.MustCompile(`\b(sent: \{body: \{|^\s+)to: (\{(\w+):|[^{\s])`)
	for _, name := range Examples() {
		ex, err := Example(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(ex, "\n") {
			if !strings.Contains(line, "sent:") {
				continue // a request body's to:, not a fact
			}
			for _, m := range toRE.FindAllStringSubmatch(line, -1) {
				if m[3] == "" || !slices.Contains([]string{"has", "includes", "each", "only_addresses"}, m[3]) {
					t.Errorf("%s matches to: with %q, which never matches a list: use has: or includes:", name, m[2])
				}
			}
		}
	}
}
