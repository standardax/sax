// Package ci holds a GitHub Actions workflow for a vendor's repository (sax.yml); its tests check
// the workflow's syntax and that every sax command it runs uses flags sax has.
package ci

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
)

const workflow = "sax.yml"

// The workflow parses: actionlint when it's installed (GitHub Actions' own rules), else a YAML
// parser at hand.
func TestWorkflowSyntax(t *testing.T) {
	b, err := os.ReadFile(workflow)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "\t") {
		t.Error("a tab in the workflow: YAML indents with spaces")
	}
	if p, err := exec.LookPath("actionlint"); err == nil {
		if out, err := exec.Command(p, workflow).CombinedOutput(); err != nil {
			t.Fatalf("actionlint: %v\n%s", err, out)
		}
		return
	}
	for _, try := range [][]string{
		{"ruby", "-ryaml", "-e", "YAML.load_file(ARGV[0])", workflow},
		{"python3", "-c", "import sys, yaml; yaml.safe_load(open(sys.argv[1]))", workflow},
	} {
		if _, err := exec.LookPath(try[0]); err != nil {
			continue
		}
		out, err := exec.Command(try[0], try[1:]...).CombinedOutput()
		if err == nil {
			return
		}
		if !strings.Contains(string(out), "yaml") || try[0] == "ruby" {
			t.Fatalf("%s: %v\n%s", try[0], err, out)
		}
	}
	if os.Getenv("CI") != "" {
		t.Fatal("no actionlint, Ruby or Python with PyYAML to parse the workflow: CI must check it")
	}
	t.Skip("no actionlint, Ruby or Python with PyYAML to parse the workflow")
}

// Every action is pinned by a full commit SHA (with its version in a comment), as sax's own
// workflows are: a moved tag can't change what a vendor's CI runs with its keys.
func TestActionsPinnedBySHA(t *testing.T) {
	b, err := os.ReadFile(workflow)
	if err != nil {
		t.Fatal(err)
	}
	uses := regexp.MustCompile(`(?m)^\s*(?:-\s*)?uses:\s*(\S+)`)
	pinned := regexp.MustCompile(`@[0-9a-f]{40}$`)
	ms := uses.FindAllStringSubmatch(string(b), -1)
	if len(ms) == 0 {
		t.Fatal("no uses: lines")
	}
	for _, m := range ms {
		if !pinned.MatchString(m[1]) {
			t.Errorf("%s isn't pinned by a commit SHA", m[1])
		}
	}
}

// A refusal for an unknown estimate fails the job (it would never run anything), and one over the
// cap only warns.
func TestUnknownEstimateFailsTheJob(t *testing.T) {
	b, err := os.ReadFile(workflow)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if msg := (&measure.CostRefused{MaxUSD: 10, Unknown: true}).Error(); !strings.Contains(msg, "part of the estimate is unknown") {
		t.Errorf("sax's refusal no longer says what the workflow greps for: %q", msg)
	}
	for _, want := range []string{`grep -q "part of the estimate is unknown"`, "::error::sax refused to start: part of the estimate is unknown", "-history"} {
		if !strings.Contains(s, want) {
			t.Errorf("the workflow lacks %q", want)
		}
	}
}

// flagSets are each command's flags, from the generated docs/run/flags.md.
func flagSets(t *testing.T) map[string]map[string]bool {
	t.Helper()
	b, err := os.ReadFile("../../docs/run/flags.md")
	if err != nil {
		t.Fatal(err)
	}
	sets := map[string]map[string]bool{}
	cmd := ""
	flag := regexp.MustCompile(`^  (-[a-z0-9-]+)`)
	for _, line := range strings.Split(string(b), "\n") {
		if c, ok := strings.CutPrefix(line, "## "); ok {
			cmd = c
			sets[cmd] = map[string]bool{}
			continue
		}
		if m := flag.FindStringSubmatch(line); m != nil && cmd != "" {
			sets[cmd][m[1]] = true
		}
	}
	return sets
}

// Every sax command the workflow runs is one of sax.Main's, with flags it has; the run is capped
// (-max-usd, never -yes, which would start past the cap), selected by the change (-changed), and
// reported as JSON in the job's summary; keys come only from the repository's secrets.
func TestWorkflowUsesRealFlags(t *testing.T) {
	b, err := os.ReadFile(workflow)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(b), "\\\n", " ")
	sets := flagSets(t)
	call := regexp.MustCompile(`go run "\$SUITE_CMD" ([a-z]+)([^\n]*)`)
	used := map[string]bool{}
	calls := call.FindAllStringSubmatch(text, -1)
	if len(calls) < 3 {
		t.Fatalf("only %d sax commands found", len(calls))
	}
	for _, m := range calls {
		cmd := m[1]
		if sets[cmd] == nil {
			t.Errorf("sax has no command %q", cmd)
			continue
		}
		for _, f := range regexp.MustCompile(`(?:^|\s)(-[a-z][a-z0-9-]*)`).FindAllStringSubmatch(m[2], -1) {
			used[cmd+" "+f[1]] = true
			if !sets[cmd][f[1]] {
				t.Errorf("sax %s has no flag %s", cmd, f[1])
			}
		}
	}
	for _, want := range []string{"run -changed", "run -max-usd", "run -run-dir", "report -json"} {
		if !used[want] {
			t.Errorf("the workflow doesn't use %s", want)
		}
	}
	if used["run -yes"] {
		t.Error("run -yes starts past the spending cap")
	}
	if !strings.Contains(text, "GITHUB_STEP_SUMMARY") {
		t.Error("the report isn't posted as the job's summary")
	}
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && strings.HasSuffix(k, "_KEY") && !strings.Contains(v, "${{ secrets.") {
			t.Errorf("a key not from the repository's secrets: %s", line)
		}
	}
}

// On a cold module cache go list -m gives no folder for sax: the workflow downloads it first.
func TestWorkflowDownloadsSaxBeforeListingIt(t *testing.T) {
	b, err := os.ReadFile(workflow)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	dl, list := strings.Index(s, "go mod download github.com/standardax/sax"), strings.Index(s, "go list -m -f '{{.Dir}}' github.com/standardax/sax")
	if dl < 0 || list < 0 || dl > list {
		t.Errorf("go mod download at %d, go list -m at %d: download first", dl, list)
	}
}
