package bundle

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/llm"
)

// Deliverable is the program a task asks for: File, run by a top-level command (RunsFile), or,
// with Run, by a top-level command starting with Run ("npm start"); OutputFile, when set, is a
// file it writes its answer to.
type Deliverable struct {
	File, Run, OutputFile string
}

// Name is the deliverable in words: its file, or the command that runs it.
func (d Deliverable) Name() string {
	if d.Run != "" {
		return "`" + d.Run + "`"
	}
	return d.File
}

// interpreters are the programs that run a file named after them (python payout.py, go run
// payout.go); any other program naming the file reads, edits, lints or lists it.
var interpreters = map[string]bool{
	"python": true, "python3": true, "py": true, "node": true, "nodejs": true, "deno": true, "bun": true,
	"tsx": true, "ts-node": true, "ruby": true, "php": true, "perl": true, "bash": true, "sh": true,
	"zsh": true, "java": true, "dotnet": true, "Rscript": true, "julia": true, "elixir": true,
	"lua": true, "swift": true, "kotlin": true, "scala": true, "pwsh": true, "go": true, "cargo": true,
	"uv": true, "poetry": true, "pipenv": true, "npx": true, "pnpm": true, "yarn": true, "npm": true,
	"dart": true, "groovy": true,
}

// runSub is the subcommand a tool runs a file with: go build or go vet don't run it.
var runSub = map[string]string{"go": "run", "cargo": "run", "uv": "run", "poetry": "run", "pipenv": "run", "dotnet": "run"}

// Runs reports whether a command line runs d: one of its simple commands (splitShell: split on
// &&, ||, ;, |, &, line breaks, subshells and groups, here-documents' bodies left out) starts
// with d.Run, or runs d.File: the file itself as the program (./payout.sh), or an interpreter
// (python, node, go run, uv run...) with the file among its arguments, never as a redirection's
// target. Variable assignments and the wrappers env, timeout and time are skipped first. A shell's -c
// script (bash -lc "...", sh -c '...') is read the same way, up to shellDepth shells deep.
//
// A line holding redactedMarker whose clean reading finds no run is read again with its
// here-documents dropped as raw text first (dropHeredocs): the redaction can unbalance its quotes.
func (d Deliverable) Runs(line string) bool {
	if d.runs(line, 0) {
		return true
	}
	return strings.Contains(line, redactedMarker) && d.runs(dropHeredocs(line), 0)
}

// RunsCommand is Runs of a recorded command: its line, else its arguments when it has no line,
// read as words, never joined and split again.
func (d Deliverable) RunsCommand(line string, argv []string) bool {
	if line != "" || len(argv) == 0 {
		return d.Runs(line)
	}
	return d.runsCommand(argv, 0)
}

// redactedMarker is what a harness's recording puts in a command line in place of a secret.
const redactedMarker = "[REDACTED"

// shellDepth is how many shells deep Runs reads -c scripts (bash -lc "sh -c '...'").
const shellDepth = 4

func (d Deliverable) runs(script string, depth int) bool {
	for _, c := range splitShell(script) {
		if d.runsCommand(c.words, depth) {
			return true
		}
	}
	return false
}

// runsCommand reports whether one simple command's words run d, reading a shell's -c script.
func (d Deliverable) runsCommand(words []string, depth int) bool {
	words = unwrap(words)
	if len(words) == 0 {
		return false
	}
	switch script, kind := shellScript(words); kind {
	case shellRunsScript:
		return depth < shellDepth && d.runs(script, depth+1)
	case shellRunsNothing:
		return false
	}
	return d.runsWords(words)
}

// runsWords reports whether one simple command, its wrappers removed, runs d.
func (d Deliverable) runsWords(words []string) bool {
	if d.Run != "" {
		run := strings.Fields(d.Run)
		return len(words) >= len(run) && slices.Equal(words[:len(run)], run) // its words, then any arguments
	}
	if d.File == "" {
		return false
	}
	if namesFile(words[0], d.File) {
		return true
	}
	prog := path.Base(words[0])
	if !interpreters[prog] && !strings.HasPrefix(prog, "python") {
		return false
	}
	if sub := runSub[prog]; sub != "" && (len(words) < 2 || words[1] != sub) {
		return false // go build payout.go, uv pip ...: not a run
	}
	if inlineCode(words, d.File) {
		return false // python -m py_compile payout.py, node -e '...': another program, or inline code
	}
	return slices.ContainsFunc(words[1:], func(w string) bool { return namesFile(w, d.File) })
}

// assignment is a variable assignment before a command's program (FOO=1, PATH+=:/x, a[0]=1).
var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[^\]]*\])?\+?=`)

// reserved are the shell's words that open a simple command without being its program (then
// python app.py).
var reserved = map[string]bool{"!": true, "if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true}

// wrapper is a program that runs the rest of its words as a command (env, timeout): its options
// that take a value, and how many operands come before the command (timeout's duration).
type wrapper struct {
	withValue map[string]bool
	operands  int
}

var wrappers = map[string]wrapper{
	"env":     {withValue: set("-u", "--unset", "-C", "--chdir", "-S", "--split-string")},
	"timeout": {withValue: set("-s", "--signal", "-k", "--kill-after"), operands: 1},
	"time":    {withValue: set("-f", "--format", "-o", "--output")},
}

func set(ws ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range ws {
		m[w] = true
	}
	return m
}

// unwrap is a simple command's words from its program on: leading assignments and reserved words
// (then, do) skipped, and each wrapper (env, timeout 30) with its options and operands. nil when
// there's no program.
func unwrap(words []string) []string {
	for {
		for len(words) > 0 && (assignment.MatchString(words[0]) || reserved[words[0]]) {
			words = words[1:]
		}
		if len(words) == 0 {
			return nil
		}
		w, ok := wrappers[path.Base(words[0])]
		if !ok {
			return words
		}
		i := 1
		for i < len(words) && len(words[i]) > 1 && words[i][0] == '-' {
			o := words[i]
			i++
			if o == "--" {
				break
			}
			if w.withValue[o] {
				i++ // -s KILL; --signal=KILL carries its own
			}
		}
		if i += w.operands; i > len(words) {
			return nil
		}
		words = words[i:]
	}
}

// shells are the programs whose -c option runs its argument as a script.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

// What a shell's options make it run (shellScript).
const (
	shellNot         = iota // not a shell: words are read as any program's
	shellRunsScript         // -c: its first argument after the options is a script
	shellRunsNothing        // -s reads commands from stdin, -n only checks them: its file never runs
	shellRunsFile           // a script file, read as any interpreter's
)

// shellScript is what words, a shell with its options, run: with -c alone or bundled (bash -lc,
// sh -ec, bash -euo pipefail -c), the script, its first argument after the options. Options taking a
// value (-o pipefail, bundled or not, -O, --rcfile) skip it.
func shellScript(words []string) (script string, kind int) {
	if !shells[path.Base(words[0])] {
		return "", shellNot
	}
	c, nothing := false, false
	for i := 1; i < len(words); i++ {
		o := words[i]
		switch {
		case o == "--" || o == "-":
			switch i++; {
			case i >= len(words) || nothing:
				return "", shellRunsNothing
			case c:
				return words[i], shellRunsScript
			}
			return "", shellRunsFile
		case o == "--rcfile" || o == "--init-file":
			i++
		case strings.HasPrefix(o, "--"):
		case len(o) > 1 && (o[0] == '-' || o[0] == '+'):
			for _, r := range o[1:] {
				switch {
				case r == 'o' || r == 'O':
					if i+1 < len(words) && words[i+1] == "noexec" {
						nothing = true
					}
					i++ // its value: -o pipefail, -euo pipefail
				case o[0] == '-' && r == 'c':
					c = true
				case o[0] == '-' && (r == 's' || r == 'n'):
					nothing = true
				}
			}
		default:
			switch {
			case c:
				return o, shellRunsScript
			case nothing:
				return "", shellRunsNothing
			}
			return "", shellRunsFile
		}
	}
	return "", shellRunsNothing
}

// inlineFlags are the short flags with which an interpreter runs inline code or another program in
// place of a file, or only checks the file's syntax (python -c, -m; node -e, -p, -c; bash -c; ruby
// -e; perl -e, -E; php -r).
var inlineFlags = map[string]string{
	"python": "cm", "py": "cm", "node": "epc", "nodejs": "epc", "bun": "ep", "deno": "", "bash": "c", "sh": "c", "zsh": "c",
	"ruby": "e", "perl": "eE", "php": "r", "pwsh": "c", "lua": "e", "julia": "e", "elixir": "e", "Rscript": "e",
}

// inlineFlag reports whether word w of interpreter prog runs inline code or a module in place of
// a file: one of its inlineFlags alone, bundled with others (bash -lc) or with the code
// attached (python -c"print(1)"), or a long --eval, --print, --command, --module or --check (node
// --check app.js only checks its syntax).
func inlineFlag(prog, w string) bool {
	for _, long := range []string{"--eval", "--print", "--command", "--module", "--check"} {
		if w == long || strings.HasPrefix(w, long+"=") {
			return true
		}
	}
	if strings.HasPrefix(prog, "python") {
		prog = "python"
	}
	if len(w) < 2 || w[0] != '-' || w[1] == '-' {
		return false
	}
	return strings.ContainsAny(w[1:], inlineFlags[prog])
}

// inlineCode reports whether an interpreter in words (the program, or one a wrapper starts: env,
// timeout, uv run) runs inline code by the options before its first argument (inlineFlag): node
// -e '...' payout.js runs no file, python payout.py -c x does. Words after the file are the
// program's arguments, never read for an interpreter.
func inlineCode(words []string, file string) bool {
	for i, w := range words {
		if namesFile(w, file) {
			return false
		}
		prog := path.Base(w)
		if !interpreters[prog] && !strings.HasPrefix(prog, "python") {
			continue
		}
		for _, o := range words[i+1:] {
			if !strings.HasPrefix(o, "-") {
				break
			}
			if inlineFlag(prog, o) {
				return true
			}
		}
	}
	return false
}

// namesFile reports whether a word, its quotes removed (splitShell), is file, or a path ending in
// it.
func namesFile(word, file string) bool {
	file = strings.TrimPrefix(file, "./")
	return word == file || strings.HasSuffix(word, "/"+file)
}

// The deliverable section's caps: a run's output keeps its first and last halves.
const (
	deliverableOutputMax = 8000
	deliverableFileMax   = 16000
)

// DeliverableIntro opens the deliverable section: the judge's prompt describes a conversation's
// bundle, and this evidence is a program's output.
const DeliverableIntro = "# deliverable\nThis evidence is not a conversation: it is only what the delivered program printed when it last ran (its command line, exit code and output)"

// Deliverable is the evidence a judge of d reads, and nothing else of the run: the last top-level
// command that ran d (its line, exit code and output, the output's middle cut past 8,000 bytes),
// and d.OutputFile's content at the end when set. Commands of an Ask turn don't count, as they
// don't in the record's commands (sax.Session.Ask). ran is false when no top-level command ran d:
// there's nothing to judge. Redacted as the shared bundle is; then strip, in a fix, removes the
// candidate's words from the output and the file (nil: nothing). cuts names what was cut to fit.
func (r *Bundle) Deliverable(d Deliverable, strip *Strip) (section string, cuts []Cut, ran bool) {
	idx := -1
	if r.r != nil {
		ask := map[string]bool{}
		for _, t := range r.r.Turns {
			if t.Kind == "ask" {
				ask[t.Name] = true
			}
		}
		for i, c := range r.r.Commands {
			if c.TopLevel && !ask[c.Turn] && d.RunsCommand(c.Line, c.Argv) {
				idx = i
			}
		}
	}
	if idx < 0 {
		return "", nil, false
	}
	c := r.r.Commands[idx]
	var b strings.Builder
	b.WriteString(DeliverableIntro)
	if d.OutputFile != "" {
		b.WriteString(", and the content of the file it writes its answer to")
	}
	b.WriteString(".\n")
	out, _ := strip.Apply(r.redactText(c.Output))
	if len(out) > deliverableOutputMax {
		cuts = append(cuts, Cut{Key: "deliverable", What: fmt.Sprintf("the output's middle, %d bytes", len(out)-deliverableOutputMax)})
		out = clipMiddle(out, deliverableOutputMax)
	}
	fmt.Fprintf(&b, "[command %d] %s (exit %d)\n%s\n", idx, r.lblQ(commandLine(c.Line, c.Argv)), c.ExitCode, indent(out))
	if d.OutputFile != "" {
		content, ok := r.ws.fs.Read(d.OutputFile)
		switch {
		case !ok:
			fmt.Fprintf(&b, "<file path=%s>(not there at the end)</file>\n", attrQuote(d.OutputFile))
		case !isText(content):
			fmt.Fprintf(&b, "<file path=%s>(%d bytes, binary)</file>\n", attrQuote(d.OutputFile), len(content))
		default:
			stripped, _ := strip.Apply(string(r.redactBytes(content)))
			text, cut := numberLines(stripped, deliverableFileMax)
			if cut {
				cuts = append(cuts, Cut{Key: "deliverable", What: r.lbl(d.OutputFile) + " cut by lines"})
			}
			fmt.Fprintf(&b, "<file path=%s>\n%s</file>\n", attrQuote(d.OutputFile), llm.EscapeClose(text, "file"))
		}
	}
	return r.backstop(b.String()), cuts, true
}

// commandLine is a command's line, else its arguments joined, as the record's commands read it.
func commandLine(line string, argv []string) string {
	if line == "" && len(argv) > 0 {
		return strings.Join(argv, " ")
	}
	return line
}
