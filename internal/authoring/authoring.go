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

//go:embed topics/*.md examples/*.yaml skill/*.md
var files embed.FS

// SchemaVersion is the config format the guidance describes.
const SchemaVersion = "config.v2"

// Topics are the topics, in the order the index lists them.
var Topics = []string{"flow", "brief", "config", "tasks", "verify", "proof", "exercise", "guards", "assets", "approval", "examples", "convert"}

// Summary is each topic's one line, for the index.
var Summary = map[string]string{
	"flow":     "the authoring flow: write, check, approve, record, review",
	"brief":    "reading sax-check discover brief's brief",
	"config":   "writing sax.yaml, start to finish",
	"proof":    "what proves a case: facts, the exercise, criteria",
	"verify":   "verify and advise facts, strongest first",
	"exercise": "trying the work: exercise run or prompt, retry, go-ahead",
	"guards":   "guards, keys and their classes",
	"tasks":    "writing tasks in a developer's words",
	"assets":   "starter repos and the exercise",
	"approval": "what a person approves: consent, spend, live keys",
	"examples": "a passing and a failing case of each shape",
	"convert":  "converting a v1 vendor.json",
}

var exampleRE = regexp.MustCompile(`\{\{example ([a-z-]+)\}\}`)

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
	return out, missing
}

// Example is a named example's YAML: a case list, under the product in Example("base").
func Example(name string) (string, error) {
	b, err := files.ReadFile("examples/" + name + ".yaml")
	return string(b), err
}

// Examples are the case examples' names (base, the product they share, aside).
func Examples() []string {
	ents, _ := files.ReadDir("examples")
	var out []string
	for _, e := range ents {
		if n := strings.TrimSuffix(e.Name(), ".yaml"); n != "base" {
			out = append(out, n)
		}
	}
	return out
}

// Index is the topic list, a line each.
func Index() string {
	var b strings.Builder
	fmt.Fprintf(&b, "sax-check instructions <topic>: how to write a %s config (sax.yaml)\n\n", SchemaVersion)
	for _, t := range Topics {
		fmt.Fprintf(&b, "  %-9s %s\n", t, Summary[t])
	}
	b.WriteString("\nsax-check instructions skill prints all of it: the sax-author skill.\n")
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
