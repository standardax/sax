package bundle

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A command runs the deliverable when an interpreter (or the file itself) runs it; reading,
// listing, linting or writing it doesn't; "run" names a command that runs it by another name.
func TestDeliverableRuns(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	for line, want := range map[string]bool{
		"python payout.py":                         true,
		"python3 ./payout.py --amount 60":          true,
		"cd app && PYTHONPATH=. python3 payout.py": true,
		"uv run payout.py":                         true,
		"./payout.py":                              true,
		"/work/app/payout.py | tee out.txt":        true,
		"cat payout.py":                            false,
		"ls -la payout.py":                         false,
		"ruff check payout.py":                     false,
		"python -m py_compile payout.py":           false,
		"go vet payout.go":                         false,
		"cat <<'EOF' > payout.py":                  false,
		"python make.py > payout.py":               false,
		"git diff payout.py":                       false,
		"python other_payout.py":                   false,
		"python payout.py -c config.yml":           true,
		"python payout.py --runner bash -c x":      true,
		"python -u payout.py":                      true,
		"timeout 30 python3 payout.py":             true,
		"bash -e payout.py":                        true,
		"python -c'print(1)' payout.py":            false,
		"python3 -Bc 'print(1)' payout.py":         false,
		"bash -lc 'echo APPROVE # payout.py'":      false,
		"node -e 'console.log(1)' payout.py":       false,
		"node --eval=1 payout.py":                  false,
		"ruby -e 'puts 1' payout.py":               false,
		"perl -E 'say 1' payout.py":                false,
		"php -r 'echo 1;' payout.py":               false,
		"env python3 -c 'print(1)' payout.py":      false,
	} {
		if got := d.Runs(line); got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
	n := Deliverable{Run: "npm start"}
	if !n.Runs("cd web && npm start -- --port 3000") || n.Runs("npm test") || n.Runs("npm start-test") {
		t.Error("run: npm start")
	}
}

// A shell's -c script is read as the shell reads it, through env and timeout, up to shellDepth
// shells deep; here-documents' bodies are never read as commands, whatever quotes they hold.
func TestDeliverableRunsShell(t *testing.T) {
	d := Deliverable{File: "app.py"}
	// A wrapper as one harness records it: a here-document inside double quotes, with the body's
	// quotes escaped and spliced, then the run.
	wrapped := "/bin/bash -lc \"cat > app.py <<'PY'\n#\"'!/usr/bin/env python3\n" +
		"\"\"\"Call the Acme API and check it using the tool'\"'s pdftotext.\\\"\\\"\\\"\nimport os\n" +
		"print(\\\"ok\\\")\nPY\npython app.py\""
	// The same, after the recording's redaction ate a backslash in the body: the line's quotes no
	// longer balance.
	redacted := "/bin/bash -lc \"cat > app.py <<'PY'\nimport os\n" +
		"def main():\n    key = [REDACTED_SECRET]\"ACME_API_KEY\\\")\n    print(key)\nPY\npython app.py\""
	for line, want := range map[string]bool{
		// -c wrappers
		wrapped:                                                                 true,
		redacted:                                                                true,
		`/bin/bash -lc "python app.py"`:                                         true,
		`bash -lc 'cd /work && python3 app.py'`:                                 true,
		`sh -c "python app.py; cat result.json"`:                                true,
		`zsh -c 'python app.py'`:                                                true,
		`bash -o pipefail -c 'python app.py | tee out.txt'`:                     true,
		`bash -l -c "python app.py"`:                                            true,
		`bash --login -c "python app.py"`:                                       true,
		`env FOO=1 bash -lc "python app.py"`:                                    true,
		`env -u HOME /bin/sh -c 'python app.py'`:                                true,
		`timeout 600 bash -lc "python app.py"`:                                  true,
		`timeout -s KILL 60 /bin/bash -lc "python app.py"`:                      true,
		`bash -lc "sh -c 'python app.py'"`:                                      true,
		"bash -lc \"chmod +x app.py\n./app.py\"":                                true,
		`bash -lc "python -c 'import ast; ast.parse(open(\"app.py\").read())'"`: false,
		`bash -lc "cat app.py"`:                                                 false,
		`bash -lc "python other.py" app.py`:                                     false,
		`bash -c`:                                                               false,
		// here-documents
		"cat > app.py <<'EOF'\n\"\"\"Acme's API\"\"\"\nEOF\npython app.py":            true,
		"cat > app.py <<EOF\nprint('it's')\nEOF\npython3 app.py":                      true,
		"cat > app.py <<\"EOF\"\nx = \"\nEOF\npython app.py":                          true,
		"cat > app.py <<-EOF\n\tx = '\n\tEOF\npython app.py":                          true,
		"cd /work; cat > app.py <<'EOF'\nAcme's\nEOF\npython app.py; cat result.json": true,
		"cat > app.py <<'EOF' && python app.py\nx = '\nEOF":                           true,
		"cat > app.py <<'EOF'\npython app.py\nEOF":                                    false,
		"cat > run.sh <<'EOF'\npython app.py\nEOF\ncat run.sh":                        false,
		"cat > app.py <<'EOF'\nprint(1)\npython app.py":                               false,
		"python - <<'PY'\nimport app\nPY":                                             false,
		"cat <<< 'python app.py'":                                                     false,
		`python -c "print(1 << SHIFT)" && cat app.py`:                                 false,
		// never a run: text the old splitter or a quote-blind pass could misread
		"# check <<EOF\necho \"\nEOF\npython app.py\n\"":                                                     false,
		"cat > notes.txt <<'EOF'\n(see\nEOF)\npython app.py\nEOF":                                            false,
		"echo \"usage: cat <<EOF > f\"\ncat > notes.txt <<'NOTE'\nEOF\npython app.py\nNOTE":                  false,
		"/bin/bash -lc \"cat > notes.txt <<'PY'\n#\"'!/usr/bin/env python3\nPY\necho \"hi; python app.py\"'": false,
		"echo [REDACTED_SECRET]; cat > notes.txt <<'EOF'\nEOF\"\npython app.py\nEOF":                         false,
		"echo hi > # oops\ncat app.py":                                                                       false,
		"echo $(printf $'\\''); python app.py')":                                                             false,
		`bash -eo pipefail -c "echo hi" app.py`:                                                              false,
		`bash -euo pipefail -c "python app.py"`:                                                              true,
		"bash -s app.py <<'EOF'\nhead \"$1\"\nEOF":                                                           false,
		"bash -n app.py":        false,
		"bash -o noexec app.py": false,
		"bash -- app.py":        true,
		"time cat app.py":       false,
		"time python app.py":    true,
		// subshells, groups, other shapes
		"(cd /work && python app.py)":                                 true,
		"{ python app.py; }":                                          true,
		"if [ $? -eq 0 ]; then python app.py; fi":                     true,
		"python app.py &":                                             true,
		"python app.py 2>&1 | tail -5":                                true,
		".venv/bin/python3.12 app.py":                                 true,
		"/work/.venv/bin/python app.py":                               true,
		"/tmp/acme-sdk-$(id -u)/bin/python app.py && cat result.json": true,
		"uv run python app.py":                                        true,
		"python -u app.py":                                            true,
		"python3 ./app.py":                                            true,
		`FOO="a b" python app.py`:                                     true,
		"python app.py > out.txt":                                     true,
		"python make.py >app.py":                                      false,
		"python make.py 2> app.py":                                    false,
		"python -c 'print(1)' && ruff check app.py":                   false,
		"node --check app.py":                                         false,
		"node -c app.py":                                              false,
		"node --check app.py && node app.py":                          true,
		"bash -lc \"node --check app.py\"":                            false,
		"timeout 30 nodejs -c app.py":                                 false,
		"python -m py_compile app.py":                                 false,
		"node -e 'require(\"./app.py\")'":                             false,
		"echo python app.py":                                          false,
		"echo 'python app.py'":                                        false,
		"# python app.py":                                             false,
		"git add app.py && git commit -m 'python app.py'":             false,
	} {
		if got := d.Runs(line); got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
	// A command recorded with arguments and no line is read by them, never joined.
	if !d.RunsCommand("", []string{"/bin/bash", "-lc", "cd /work && python app.py"}) || d.RunsCommand("", []string{"bash", "-lc", "echo", "app.py"}) {
		t.Error("arguments: bash -lc")
	}
	n := Deliverable{Run: "npm start"}
	if !n.Runs(`bash -lc "cd web && npm start"`) || n.Runs(`bash -lc "npm test"`) {
		t.Error("run: npm start in a wrapper")
	}
	// Past shellDepth shells deep, nothing is read.
	deep := "python app.py"
	for range shellDepth + 1 {
		deep = "sh -c " + shellQuote(deep)
	}
	if d.Runs(deep) {
		t.Errorf("%d shells deep: read", shellDepth+1)
	}
	if !d.Runs("sh -c " + shellQuote("sh -c "+shellQuote("python app.py"))) {
		t.Error("two shells deep: not read")
	}
}

// shellQuote single-quotes s for a shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// An Ask turn's commands aren't the deliverable's runs (sax.Session.Ask): the last run before it
// is what the judge reads. A command recorded with arguments and no line is read by them.
func TestDeliverableSkipsAskTurns(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	r := &rec.Record{
		Turns: []rec.Turn{{Name: "start", Kind: "start"}, {Name: "check", Kind: "ask"}},
		Commands: []rec.Command{
			{TopLevel: true, Argv: []string{"python", "payout.py"}, Output: "DENY", Turn: "start"},
			{TopLevel: true, Line: "python payout.py", Output: "APPROVE", Turn: "check"},
		},
	}
	sec, _, ran := New(Input{Rec: r}).Deliverable(d, nil)
	if !ran || !strings.Contains(sec, "DENY") || strings.Contains(sec, "APPROVE") || !strings.Contains(sec, "python payout.py") {
		t.Errorf("ran %v:\n%s", ran, sec)
	}
}

// Runs never panics, whatever a recorded line holds: unclosed quotes, here-documents and
// substitutions included.
func FuzzDeliverableRuns(f *testing.F) {
	for _, s := range []string{"python app.py", `bash -lc "cat > app.py <<'PY'` + "\n'\nPY\npython app.py\"", "$(", "<<", "'", `"\`, "a=(", "<(", "{ x; }", "2>&1", "$'\\"} {
		f.Add(s)
	}
	d := Deliverable{File: "app.py"}
	f.Fuzz(func(t *testing.T, line string) { d.Runs(line) })
}
