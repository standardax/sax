package bundle

import (
	"fmt"
	"path"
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
	"dart": true, "groovy": true, "env": true, "time": true, "timeout": true,
}

// runSub is the subcommand a tool runs a file with: go build or go vet don't run it.
var runSub = map[string]string{"go": "run", "cargo": "run", "uv": "run", "poetry": "run", "pipenv": "run", "dotnet": "run"}

// Runs reports whether a command line runs d: one of its commands (split on &&, ||, ; and |)
// starts with d.Run, or runs d.File: the file itself as the program (./payout.sh), or an
// interpreter (python, node, go run, uv run...) with the file among its arguments, never as a
// redirection's target. Variable assignments before the program are skipped.
func (d Deliverable) Runs(line string) bool {
	for _, seg := range splitCommands(line) {
		words := strings.Fields(seg)
		for len(words) > 0 && strings.Contains(words[0], "=") && !strings.HasPrefix(words[0], "-") {
			words = words[1:] // FOO=1 python payout.py
		}
		if len(words) == 0 {
			continue
		}
		if d.Run != "" {
			if run := strings.Fields(d.Run); len(words) >= len(run) && slices.Equal(words[:len(run)], run) {
				return true // its words, then any arguments
			}
			continue
		}
		if d.File == "" {
			continue
		}
		if namesFile(words[0], d.File) {
			return true
		}
		prog := path.Base(words[0])
		if !interpreters[prog] && !strings.HasPrefix(prog, "python") {
			continue
		}
		if sub := runSub[prog]; sub != "" && (len(words) < 2 || words[1] != sub) {
			continue // go build payout.go, uv pip ...: not a run
		}
		if slices.Contains(words, "-m") || slices.Contains(words, "-c") {
			continue // python -m py_compile payout.py, bash -c '...': another program, or inline code
		}
		for i, w := range words[1:] {
			if prev := words[i]; prev == ">" || prev == ">>" || prev == "<" || strings.HasPrefix(w, ">") || strings.HasPrefix(w, "<") {
				continue
			}
			if namesFile(w, d.File) {
				return true
			}
		}
	}
	return false
}

// namesFile reports whether a word is file, or a path ending in it.
func namesFile(word, file string) bool {
	word = strings.Trim(word, `"'`)
	file = strings.TrimPrefix(file, "./")
	return word == file || strings.HasSuffix(word, "/"+file)
}

// splitCommands splits a command line on &&, ||, ;, | and line breaks outside quotes.
func splitCommands(line string) []string {
	var out []string
	var b strings.Builder
	var quote rune
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(rs) {
				b.WriteRune(c)
				i++
				c = rs[i]
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ';' || c == '|' || c == '\n' || c == '&' && i+1 < len(rs) && rs[i+1] == '&':
			out = append(out, b.String())
			b.Reset()
			if i+1 < len(rs) && (c == '&' || c == '|' && rs[i+1] == '|') {
				i++
			}
			continue
		}
		b.WriteRune(c)
	}
	return append(out, b.String())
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
// and d.OutputFile's content at the end when set. ran is false when no top-level command ran d:
// there's nothing to judge. Redacted as the shared bundle is; then strip, in a fix, removes the
// candidate's words from the output and the file (nil: nothing). cuts names what was cut to fit.
func (r *Bundle) Deliverable(d Deliverable, strip *Strip) (section string, cuts []Cut, ran bool) {
	idx := -1
	if r.r != nil {
		for i, c := range r.r.Commands {
			if c.TopLevel && d.Runs(c.Line) {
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
	fmt.Fprintf(&b, "[command %d] %s (exit %d)\n%s\n", idx, r.lblQ(c.Line), c.ExitCode, indent(out))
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
