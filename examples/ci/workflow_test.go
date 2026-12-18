// Package ci holds GitHub Actions workflows for a vendor's repository: sax.yml for a Go suite and
// sax-check.yml for a vendor.json. Its tests check each workflow's syntax, that every sax and
// sax-check command in them uses flags they have, and that sax-check.yml's gate fails on exactly
// the probe's failing hard blockers.
package ci

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/measure"
)

const (
	workflow      = "sax.yml"
	checkWorkflow = "sax-check.yml"
)

var workflows = []string{workflow, checkWorkflow}

// Each workflow parses: actionlint when it's installed (GitHub Actions' own rules), else a YAML
// parser at hand.
func TestWorkflowSyntax(t *testing.T) {
	for _, w := range workflows {
		t.Run(w, func(t *testing.T) { checkSyntax(t, w) })
	}
}

func checkSyntax(t *testing.T, workflow string) {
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
	uses := regexp.MustCompile(`(?m)^\s*(?:-\s*)?uses:\s*(\S+)`)
	pinned := regexp.MustCompile(`@[0-9a-f]{40}$`)
	for _, w := range workflows {
		b, err := os.ReadFile(w)
		if err != nil {
			t.Fatal(err)
		}
		ms := uses.FindAllStringSubmatch(string(b), -1)
		if len(ms) == 0 {
			t.Fatalf("%s: no uses: lines", w)
		}
		for _, m := range ms {
			if !pinned.MatchString(m[1]) {
				t.Errorf("%s: %s isn't pinned by a commit SHA", w, m[1])
			}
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
	for _, want := range []string{"test -changed", "test -max-usd", "test -run-dir", "report -json"} {
		if !used[want] {
			t.Errorf("the workflow doesn't use %s", want)
		}
	}
	if used["test -yes"] {
		t.Error("test -yes starts past the spending cap")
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

// checkFlags are sax-check's flags, read from where cmd/internal/saxcmd defines them.
func checkFlags(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile("../../cmd/internal/saxcmd/main.go")
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]bool{}
	for _, m := range regexp.MustCompile(`fs\.[A-Za-z0-9]*Var\([^,]+, "([a-z-]+)"`).FindAllStringSubmatch(string(b), -1) {
		flags["-"+m[1]] = true
	}
	if !flags["-static-only"] || !flags["-max-usd"] {
		t.Fatalf("sax-check's flags weren't read: %v", flags)
	}
	return flags
}

// Every sax-check command in sax-check.yml uses flags sax-check has: the static job runs the probe
// only (-static-only), the full one under a cap (-max-usd, never -yes), and both post report.txt
// as the job's summary; keys come only from the repository's secrets.
func TestCheckWorkflowUsesRealFlags(t *testing.T) {
	b, err := os.ReadFile(checkWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(b), "\\\n", " ")
	flags := checkFlags(t)
	calls := regexp.MustCompile(`"\$RUNNER_TEMP/bin/sax-check"([^\n]*)`).FindAllStringSubmatch(text, -1)
	if len(calls) != 2 {
		t.Fatalf("%d sax-check commands, want the static job's and the full one's", len(calls))
	}
	var used []map[string]bool
	for _, m := range calls {
		u := map[string]bool{}
		for _, f := range regexp.MustCompile(`(?:^|\s)(-[a-z][a-z0-9-]*)`).FindAllStringSubmatch(m[1], -1) {
			u[f[1]] = true
			if !flags[f[1]] {
				t.Errorf("sax-check has no flag %s", f[1])
			}
		}
		used = append(used, u)
	}
	if !used[0]["-static-only"] || used[1]["-static-only"] {
		t.Errorf("the static job's command (%v) must be -static-only and the full one's (%v) not", used[0], used[1])
	}
	if !regexp.MustCompile(`(?m)^  SAX_REF: [0-9a-f]{40}$`).MatchString(text) {
		t.Error("SAX_REF isn't a commit: the full job runs that sax with the repository's model keys")
	}
	if !used[1]["-max-usd"] || used[1]["-yes"] {
		t.Errorf("the full job must run under -max-usd and never -yes: %v", used[1])
	}
	for _, want := range []string{`cat "$RUNNER_TEMP/static/report.txt"`, `cat "$RUNNER_TEMP/full/report.txt"`} {
		if !strings.Contains(text, want) {
			t.Errorf("the workflow lacks %s", want)
		}
	}
	if n := strings.Count(text, `>> "$GITHUB_STEP_SUMMARY"`); n < 2 {
		t.Errorf("%d writes to the job's summary, want each job's report", n)
	}
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && strings.HasSuffix(k, "_KEY") && !strings.Contains(v, "${{ secrets.") {
			t.Errorf("a key not from the repository's secrets: %s", line)
		}
	}
}

// The hard blockers sax-check.yml lists for GATE_CHECKS are the catalog's: every probe check whose
// kind is Hard, and no other.
func TestCheckWorkflowListsTheHardBlockers(t *testing.T) {
	b, err := os.ReadFile(checkWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)The hard blockers \(docs/check/checks\.md, the Hard column\):(.*?)\n\s*GATE_CHECKS:`).FindStringSubmatch(string(b))
	if m == nil {
		t.Fatal("no list of hard blockers above GATE_CHECKS")
	}
	listed := strings.Fields(strings.ReplaceAll(m[1], "#", " "))
	var want []string
	for _, c := range checkcatalog.All {
		if c.Kind == checkcatalog.Hard && slices.Equal(c.Sources, []string{checkcatalog.SourceProbe}) {
			want = append(want, c.ID)
		}
	}
	if !slices.Equal(listed, want) {
		t.Errorf("the workflow lists %v, the catalog's hard blockers are %v", listed, want)
	}
}

// gateFilter is the jq program sax-check.yml's gate runs on report.json.
func gateFilter(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(checkWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`jq -r --arg only "\$GATE_CHECKS" '([^']*)'`).FindStringSubmatch(string(b))
	if m == nil {
		t.Fatal("no jq gate in the workflow")
	}
	// The README shows the same program, dedented from the workflow's step.
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	if shown := strings.TrimSpace(strings.ReplaceAll(m[1], "\n            ", "\n  ")); !strings.Contains(string(readme), shown) {
		t.Errorf("README.md doesn't show the workflow's jq program:\n%s", shown)
	}
	return m[1]
}

// The gate's jq program, run on sax-check's own report.json golden, names the probe's failing hard
// blockers and nothing else: not the check that agents' runs failed too (auth-error-clarity), not
// an inconclusive one. Narrowed by GATE_CHECKS, it names only those listed; on a report whose hard
// blockers passed, nothing.
func TestCheckWorkflowGate(t *testing.T) {
	filter := gateFilter(t)
	jq, err := exec.LookPath("jq")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("no jq to run the workflow's gate: CI must check it")
		}
		t.Skip("no jq to run the workflow's gate")
	}
	golden, err := os.ReadFile("../../cmd/internal/saxcmd/testdata/report.json.golden")
	if err != nil {
		t.Fatal(err)
	}
	var rep map[string]any
	if err := json.Unmarshal(golden, &rep); err != nil {
		t.Fatal(err)
	}
	gate := func(report []byte, only string) []string {
		t.Helper()
		cmd := exec.Command(jq, "-r", "--arg", "only", only, filter)
		cmd.Stdin = bytes.NewReader(report)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("jq: %v", err)
		}
		var ids []string
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if id, _, ok := strings.Cut(line, ":"); ok {
				ids = append(ids, id)
			}
		}
		return ids
	}
	if got, want := gate(golden, ""), []string{checkcatalog.DefaultClientUA, checkcatalog.Honest404}; !slices.Equal(got, want) {
		t.Errorf("gate on the golden: %v, want %v", got, want)
	}
	if got, want := gate(golden, " robots_purpose  honest_404 "), []string{checkcatalog.Honest404}; !slices.Equal(got, want) {
		t.Errorf("gate narrowed to robots_purpose and honest_404: %v, want %v", got, want)
	}
	// The same report with its hard blockers passed.
	for _, c := range rep["checks"].([]any) {
		if c := c.(map[string]any); c["source"] == checkcatalog.SourceProbe && c["result"] == "fail" {
			c["result"] = "pass"
		}
	}
	clean, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if got := gate(clean, ""); len(got) != 0 {
		t.Errorf("gate on a clean report: %v, want nothing", got)
	}
}

// runFiles are the files a run folder's artifact keeps: the JSON files sax writes redacted. A run's
// own folders are left out (runSkipped): its snapshots, workspace and home (the agent's files,
// symlinks included, which the upload would follow), the proxy's files, the MCP servers' and the
// person's, a reference run's. A glob can't leave out what redaction couldn't clean, as the store
// does (Result.Unredacted), so no snapshot is kept at all.
var runFiles = []string{"record.json", "verdict.json", "judgments.json", "classification.json", "selection.json", "pick.json", "fix.json", "vendor-spend.json"}

var runSkipped = []string{"work", "home", "snap", "start", "proxy", "mcp", "person", "sax-ref"}

// runPaths is the path: block a run folder's upload under root (runner.temp's runs or full) has.
func runPaths(root string) []string {
	var out []string
	for _, f := range runFiles {
		out = append(out, "${{ runner.temp }}/"+root+"/**/"+f)
	}
	for _, d := range runSkipped {
		out = append(out, "!${{ runner.temp }}/"+root+"/**/"+d+"/**") // rooted: a relative pattern is the workspace's
	}
	return out
}

// uploadStep is an upload-artifact step of a workflow: its if:, artifact name and paths.
type uploadStep struct{ cond, name string }

// uploadSteps reads a workflow's upload-artifact steps, by text (the core module takes no YAML
// dependency): each step starts at "      - ", its with: keys at ten spaces, a block path's lines
// at twelve.
func uploadSteps(t *testing.T, workflow string) map[uploadStep][]string {
	t.Helper()
	b, err := os.ReadFile(workflow)
	if err != nil {
		t.Fatal(err)
	}
	out := map[uploadStep][]string{}
	for _, step := range regexp.MustCompile(`(?m)^      - `).Split(string(b), -1) {
		if !strings.Contains(step, "uses: actions/upload-artifact@") {
			continue
		}
		var u uploadStep
		var paths []string
		inPath := false
		for _, line := range strings.Split(step, "\n") {
			trimmed := strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "        if: "):
				u.cond = strings.TrimPrefix(line, "        if: ")
			case strings.HasPrefix(line, "          name: "):
				u.name = strings.TrimPrefix(line, "          name: ")
			case strings.HasPrefix(line, "          path: |"):
				inPath = true
				continue
			case strings.HasPrefix(line, "          path: "):
				paths = append(paths, strings.TrimPrefix(line, "          path: "))
			}
			if inPath {
				if !strings.HasPrefix(line, "            ") {
					inPath = false
				} else {
					paths = append(paths, trimmed)
				}
			}
		}
		out[u] = paths
	}
	return out
}

// A run folder is kept as an artifact only once sax (or sax-check) exited 0 or 3, every run torn
// down: a job killed part way (a timeout, a cancel past the grace) or a crash can leave real values
// that teardown would have removed. Even then only the JSON files sax writes redacted are kept
// (runPaths), never a folder whole. The reports are kept on their own, whatever happened, under a
// name of their own, and no checkout leaves its token in .git/config.
func TestRunFoldersUploadedOnlyAfterACleanExit(t *testing.T) {
	for w, c := range map[string]struct{ step, root string }{workflow: {"run", "runs"}, checkWorkflow: {"check", "full"}} {
		names := map[string]bool{}
		runUploads := 0
		for u, paths := range uploadSteps(t, w) {
			if names[u.name] {
				t.Errorf("%s: two artifacts named %s", w, u.name)
			}
			names[u.name] = true
			run := false
			for _, p := range paths {
				if p == "${{ runner.temp }}/"+c.root || p == "${{ runner.temp }}/"+c.root+"/" {
					t.Errorf("%s: %s uploads the run folder whole", w, u.name)
				}
				run = run || strings.HasPrefix(p, "${{ runner.temp }}/"+c.root+"/**")
			}
			if !run {
				continue
			}
			runUploads++
			want := "always() && (steps." + c.step + ".outputs.exit == '0' || steps." + c.step + ".outputs.exit == '3')"
			if u.cond != want {
				t.Errorf("%s: %s uploads runs if %q, want %q", w, u.name, u.cond, want)
			}
			if !slices.Equal(paths, runPaths(c.root)) {
				t.Errorf("%s: %s keeps\n%s\nwant\n%s", w, u.name, strings.Join(paths, "\n"), strings.Join(runPaths(c.root), "\n"))
			}
		}
		if runUploads != 1 {
			t.Errorf("%s: %d run uploads, want 1", w, runUploads)
		}
		b, err := os.ReadFile(w)
		if err != nil {
			t.Fatal(err)
		}
		if n, m := strings.Count(string(b), "uses: actions/checkout@"), strings.Count(string(b), "persist-credentials: false"); n != m {
			t.Errorf("%s: %d checkouts, %d without their token kept", w, n, m)
		}
	}
}
