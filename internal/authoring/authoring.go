// Package authoring is the guidance for writing a v2 config (sax.yaml) that sax-check
// instructions prints: one topic at a time, with examples that config check passes or refuses by
// a named code (TestExamplesCheck keeps them true).
package authoring

import (
	"embed"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

//go:embed topics/*.md examples/*.yaml examples/refs all:examples/repo skill/*.md
var files embed.FS

// SchemaVersion is the config format the guidance describes.
const SchemaVersion = "config.v2"

// Topics are the topics, in the order the index lists them.
var Topics = []string{"flow", "brief", "config", "tasks", "verify", "proof", "references", "exercise", "guards", "assets", "approval", "examples", "convert"}

// Summary is each topic's one line, for the index.
var Summary = map[string]string{
	"flow":       "the authoring flow: write, check, approve, record, review",
	"brief":      "reading the brief sax test <domain> writes",
	"config":     "writing sax.yaml, start to finish",
	"proof":      "what proves a case: facts, the exercise, criteria",
	"verify":     "verify and advise facts, strongest first",
	"exercise":   "trying the work: exercise run or prompt, retry, go-ahead",
	"guards":     "guards, keys and their classes",
	"tasks":      "writing tasks in a developer's words",
	"assets":     "starter repos and the exercise",
	"approval":   "what a person approves: consent, spend, live keys",
	"references": "writing a case's reference: start.sh or app.patch",
	"examples":   "a complete case of each shape, with its reference",
	"convert":    "converting a v1 vendor.json",
}

var (
	exampleRE = regexp.MustCompile(`\{\{example ([a-z-]+)\}\}`)
	refRE     = regexp.MustCompile(`\{\{ref ([a-z-]+/[a-z.]+)\}\}`)
)

// Text is a topic's text, its examples written in.
func Text(topic string) (string, error) {
	if !slices.Contains(Topics, topic) {
		return "", fmt.Errorf("no topic %q: the topics are %s; or skill, the whole skill", topic, strings.Join(Topics, ", "))
	}
	b, err := files.ReadFile("topics/" + topic + ".md")
	if err != nil {
		return "", err
	}
	var missing error
	out := exampleRE.ReplaceAllStringFunc(string(b), func(m string) string {
		name := exampleRE.FindStringSubmatch(m)[1]
		ex, err := Example(name)
		if err != nil {
			missing = err
			return m
		}
		return "```yaml\n" + ex + "```"
	})
	out = refRE.ReplaceAllStringFunc(out, func(m string) string {
		p := refRE.FindStringSubmatch(m)[1]
		b, err := Reference(p)
		if err != nil {
			missing = err
			return m
		}
		lang := "sh"
		if strings.HasSuffix(p, ".patch") {
			lang = "diff"
		}
		return "```" + lang + "\n" + b + "```"
	})
	return out, missing
}

// Reference is an example's reference file, by its path under examples/refs/ (did-it-bounce/start.sh); a config
// keeps it under reference/.
func Reference(p string) (string, error) {
	b, err := files.ReadFile("examples/refs/" + p)
	return string(b), err
}

// References are the example references' paths under examples/refs/, sorted.
func References() []string {
	var out []string
	dirs, _ := files.ReadDir("examples/refs")
	for _, d := range dirs {
		ents, _ := files.ReadDir("examples/refs/" + d.Name())
		for _, e := range ents {
			out = append(out, d.Name()+"/"+e.Name())
		}
	}
	return out
}

// WholeConfig reports whether an example is a whole config (its own product and keys) rather than a case list
// under Example("base"): it has a version: 2 line.
func WholeConfig(example string) bool {
	return strings.HasPrefix(example, "version: 2\n") || strings.Contains(example, "\nversion: 2\n")
}

// Example is a named example's YAML: a case list under the product in Example("base"), or a whole config
// (WholeConfig).
func Example(name string) (string, error) {
	b, err := files.ReadFile("examples/" + name + ".yaml")
	return string(b), err
}

// Examples are the case examples' names (base, the product they share, aside).
func Examples() []string {
	ents, _ := files.ReadDir("examples")
	var out []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		if n := strings.TrimSuffix(e.Name(), ".yaml"); n != "base" {
			out = append(out, n)
		}
	}
	return out
}

// Index is the topic list, a line each.
func Index() string {
	var b strings.Builder
	fmt.Fprintf(&b, "sax help <topic>: how to write a %s config (sax.yaml)\n\n", SchemaVersion)
	for _, t := range Topics {
		fmt.Fprintf(&b, "  %-10s %s\n", t, Summary[t])
	}
	b.WriteString("\nsax help skill prints all of it: the sax-author skill.\n")
	return b.String()
}

// FailsWith is the diagnostic code a failing example says it fails with ("# fails: V-..."), "" for
// a passing one.
func FailsWith(example string) string {
	first, _, _ := strings.Cut(example, "\n")
	code, ok := strings.CutPrefix(first, "# fails: ")
	if !ok {
		return ""
	}
	code, _, _ = strings.Cut(code, " ")
	return code
}
