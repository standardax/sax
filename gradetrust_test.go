package sax

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// validate names each grading command that trusts code the agent could write, from its text;
// one that runs only root's programs on what the agent left doesn't warn.
func TestGradeTrust(t *testing.T) {
	sysPath := map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin"}
	agentPATH := map[string]string{"PATH": "/tmp/runtimes/bin:/usr/bin:/bin"}
	for _, tc := range []struct {
		name     string
		cmd      []string
		env      map[string]string
		worldEnv map[string]string
		want     []string // substrings of the reasons; none: no warning
	}{
		{name: "root's script", cmd: []string{"bash", "/grading/receipt-ok.sh"}},
		{name: "root's tools inline", cmd: []string{"/bin/sh", "-c", "test -f /work/out.txt && sax-grade out ok || sax-grade out fail\ngrep -q done /work/log.txt"}},
		{name: "a function of its own", cmd: []string{"bash", "-c", "check() { sax-grade \"$1\" ok; }\ncheck a"}, worldEnv: agentPATH,
			want: []string{"finds sax-grade through PATH folder(s) the agent could write (/tmp/runtimes/bin)"}},
		{name: "npm", cmd: []string{"npm", "test"}, want: []string{"npm runs the project's own code"}},
		{name: "make in a script", cmd: []string{"bash", "-c", "set -e\ncd /work && make check"}, want: []string{"make runs the project's own code"}},
		{name: "the workspace's program", cmd: []string{"./run-tests.sh"}, want: []string{"it runs ./run-tests.sh, in a place the agent writes"}},
		{name: "the workspace's script", cmd: []string{"bash", "scripts/check.sh"}, want: []string{"it runs the script scripts/check.sh, in a place the agent writes"}},
		{name: "a PATH the agent writes", cmd: []string{"bash", "-c", "true"}, worldEnv: agentPATH,
			want: []string{"it finds bash through PATH folder(s) the agent could write (/tmp/runtimes/bin)"}},
		{name: "the command's own PATH", cmd: []string{"bash", "-c", "true"}, env: sysPath, worldEnv: agentPATH},
		{name: "python's user site", cmd: []string{"python3", "/grading/check.py"},
			want: []string{"Python loads the home's user site"}},
		{name: "python isolated", cmd: []string{"python3", "-I", "/grading/check.py"}},
		{name: "python -m pytest", cmd: []string{"python3", "-m", "pytest", "-q"},
			want: []string{"python -m pytest runs the project's own code", "python -m finds modules in the working folder first"}},
		{name: "node -e", cmd: []string{"node", "-e", "require('./src')"}, want: []string{"node -e in the workspace loads the modules"}},
		{name: "curl and jq", cmd: []string{"bash", "-c", "curl -s https://x.test | jq .n\nHOME=/nonexistent jq -n 1\ncurl -q -s https://y.test"},
			want: []string{"curl reads ~/.curlrc", "jq reads ~/.jq"}},
		{name: "jq kept from ~/.jq", cmd: []string{"bash", "-c", "HOME=/nonexistent jq -n 1"}},
		{name: "git", cmd: []string{"git", "diff", "--stat"}, want: []string{"git reads the repository's configuration"}},
		{name: "a login shell", cmd: []string{"bash", "-lc", "true"}, want: []string{"bash -lc reads the agent's shell startup files"}},
		{name: "loader variables", cmd: []string{"/bin/true"}, worldEnv: map[string]string{"NODE_OPTIONS": "--require /work/x.js"},
			want: []string{"its environment sets NODE_OPTIONS"}},
		{name: "a sourced file", cmd: []string{"sh", "-c", ". ~/.env && sax-grade x ok"}, want: []string{"it sources ~/.env, in a place the agent writes"}},
		{name: "timeout's duration isn't a program", cmd: []string{"sh", "-c", "timeout 5 /bin/true"}},
		{name: "an empty argument", cmd: []string{"sh", "-c", `env "" true; "" x`}},
		{name: "eval", cmd: []string{"sh", "-c", `eval "npm test"`}, want: []string{"npm runs the project's own code"}},
		{name: "eval nested too deep", cmd: []string{"sh", "-c", strings.Repeat("eval ", 20) + "true"},
			want: []string{"eval is nested more than 8 deep, so what it runs wasn't read"}},
		{name: "after -o pipefail", cmd: []string{"bash", "-o", "pipefail", "-c", `npm test`}, want: []string{"npm runs the project's own code"}},
		{name: "in a substitution", cmd: []string{"sh", "-c", `out=$(make check)`}, want: []string{"make runs the project's own code"}},
		{name: "the home's program", cmd: []string{"sh", "-c", "$HOME/.local/bin/tool"}, want: []string{"it runs $HOME/.local/bin/tool, in a place the agent writes"}},
	} {
		c := Case{ID: "c", Grading: "grading", World: World{Env: tc.worldEnv}}
		got := gradeTrust(dryGrade{name: "g", cmd: tc.cmd, env: tc.env}, c, t.TempDir())
		if len(tc.want) == 0 && len(got) > 0 {
			t.Errorf("%s: warned %q", tc.name, got)
		}
		all := strings.Join(got, "\n")
		for _, w := range tc.want {
			if !strings.Contains(all, w) {
				t.Errorf("%s: no %q in %q", tc.name, w, got)
			}
		}
	}
}

// A grading script in the case's Grading is read too: what it runs counts.
func TestGradeTrustReadsGradingScripts(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "grading"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "grading", "check.sh"), []byte("#!/bin/bash\nset -eu\ncd /work\nnpm test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "c", Grading: "grading"}
	got := gradeTrust(dryGrade{name: "g", cmd: []string{"bash", "/grading/check.sh"}}, c, dir)
	if len(got) != 1 || !strings.Contains(got[0], "npm runs the project's own code") {
		t.Fatalf("reasons %q", got)
	}
	// A path out of Grading isn't read.
	if got := gradeTrust(dryGrade{name: "g", cmd: []string{"bash", "/grading/../../etc/passwd"}}, c, dir); len(got) != 0 {
		t.Fatalf("reasons %q", got)
	}
}

// validate warns, not fails, for each such command a case's Grade runs.
func TestGradingTrustWarnings(t *testing.T) {
	drive := func(d *Driver) { d.Start() }
	s := NewSuite(Product{}, Cases(
		Case{ID: "tests", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) {
			g.Run("unit", []string{"npm", "test"})
			g.Run("own", []string{"/bin/sh", "-c", "test -s /work/out.txt && sax-grade out ok"})
		}},
		Case{ID: "clean", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) { g.Run("own", []string{"true"}) }},
	))
	w := gradingTrustWarnings(s, t.TempDir())
	if len(w) != 1 || !strings.HasPrefix(w[0], `tests: grading command "unit" trusts code the agent could write: npm runs the project's own code`) {
		t.Fatalf("warnings %q", w)
	}
	findings, tw := toolChecks(s, t.TempDir(), "docker")
	if !strings.Contains(strings.Join(tw, "\n"), `grading command "unit"`) || strings.Contains(strings.Join(findings, "\n"), "grading command") {
		t.Fatalf("toolChecks: findings %q, warnings %q", findings, tw)
	}
}
