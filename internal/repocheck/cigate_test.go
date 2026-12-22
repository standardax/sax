package repocheck

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// securityPaths are the security-sensitive paths: a pull request that changes one waits for every
// full CI job (CONTRIBUTING.md, "Test"; ci.yml's changes job decides it). A name ending in a slash
// is a directory, with everything under it.
var securityPaths = []string{
	"go.mod", "go.sum", "images/", "backends/", ".github/workflows/",
	"internal/proxy/", "internal/proxyenv/", "internal/sandbox/", "internal/secrets/", "internal/redact/",
	"internal/netguard/", "internal/hostnet/", "internal/mcpauth/", "internal/gcp/", "internal/proctrace/",
	"internal/nocall/",
}

// The security-sensitive paths are the same in ci.yml's changes job and CONTRIBUTING.md, and each
// still exists; and merge-gate needs every full job, each of which runs only when changes says so.
func TestSecurityPathsInStep(t *testing.T) {
	chdirRoot(t)
	ci, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*git -c core\.quotepath=false diff -z --no-renames --name-only HEAD\^1 HEAD > "\$RUNNER_TEMP/changed"\n\s*security="\$\(grep -zE '([^']+)' "\$RUNNER_TEMP/changed"`).FindSubmatch(ci)
	if m == nil {
		t.Fatal("ci.yml's changes job has no grep -zE of the merge commit's changed paths")
	}
	re, err := regexp.Compile(string(m[1]))
	if err != nil {
		t.Fatalf("changes' pattern: %v", err)
	}
	contributing, err := os.ReadFile("CONTRIBUTING.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range securityPaths {
		changed := p
		if strings.HasSuffix(p, "/") {
			changed = p + "sub/x.go"
		}
		if !re.MatchString(changed) {
			t.Errorf("ci.yml's changes job doesn't count %s", changed)
		}
		if _, err := os.Stat(strings.TrimSuffix(p, "/")); err != nil {
			t.Errorf("%s: %v", p, err)
		}
		if !strings.Contains(string(contributing), "`"+p+"`") {
			t.Errorf("CONTRIBUTING.md doesn't name %s as a security-sensitive path", p)
		}
	}
	for _, other := range []string{"internal/runner/x.go", "internal/proxyx/x.go", "docs/x.md", "x/go.mod", "go.mod.orig", "imagesx/x", "internal/sandboxtest.go"} {
		if re.MatchString(other) {
			t.Errorf("ci.yml's changes job counts %s", other)
		}
	}
	jobs := regexp.MustCompile(`(?m)^  (full-[a-z0-9_-]+):\n    needs: changes\n    if: needs\.changes\.outputs\.full == 'true'\n`).FindAllSubmatch(ci, -1)
	all := regexp.MustCompile(`(?m)^  full-[a-z0-9_-]+:$`).FindAll(ci, -1)
	if len(jobs) == 0 || len(jobs) != len(all) {
		t.Errorf("%d full jobs, %d of them run only when changes says so", len(all), len(jobs))
	}
	gate := regexp.MustCompile(`(?m)^  merge-gate:\n    needs: \[([^\]]*)\]\n    if: always\(\)\n`).FindSubmatch(ci)
	if gate == nil {
		t.Fatal("ci.yml has no merge-gate job that needs a list of jobs and runs always()")
	}
	needs := strings.Split(string(gate[1]), ", ")
	// Every job but the fast ones (which fast gathers) and the gate itself is one the gate needs.
	for _, j := range regexp.MustCompile(`(?m)^  ([a-z0-9_-]+):$`).FindAllSubmatch(ci[strings.Index(string(ci), "\njobs:\n"):], -1) {
		name := string(j[1])
		if !strings.HasPrefix(name, "fast-") && name != "merge-gate" && !slices.Contains(needs, name) {
			t.Errorf("merge-gate doesn't need %s", name)
		}
	}
	gateJob := ci[strings.Index(string(ci), "\n  merge-gate:\n"):]
	for _, j := range jobs {
		if !slices.Contains(needs, string(j[1])) {
			t.Errorf("merge-gate doesn't need %s", j[1])
		}
		// Its result is read into a variable the check compares.
		v := regexp.MustCompile(`(?m)^          ([A-Z_]+): \$\{\{ needs\.` + regexp.QuoteMeta(string(j[1])) + `\.result \}\}$`).FindSubmatch(gateJob)
		loop := regexp.MustCompile(`(?m)^\s*for r in (.*); do$`).FindSubmatch(gateJob)
		if v == nil || loop == nil || !strings.Contains(string(loop[1]), `"$`+string(v[1])+`"`) {
			t.Errorf("merge-gate doesn't check %s's result", j[1])
		}
	}
}
