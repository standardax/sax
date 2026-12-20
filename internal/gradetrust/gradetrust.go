// Package gradetrust reads a grading command's text for code the agent could write that it
// trusts: validate's grading-trust warnings. It imports only the standard library.
package gradetrust

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Grading commands run on the grading snapshot, as the agent's user: what one runs that the
// agent wrote (the project's tests, a program on a PATH folder it writes, a dotfile a tool reads)
// can write that command's checks. Reasons names each such reason, from the command's text: the
// argv, its Env and World.Env, and its script (an inline -c, or a file under the case's
// Grading). Code reached another way (a branch of Grade that empty replies don't take, a
// program a script calls by a name built at run time) isn't seen.

// rootPathFolders are the PATH folders only root writes in the images: a program found there is
// the image's or sax's.
var rootPathFolders = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin",
	"/opt/sax/bin", "/usr/local/overrides/bin"}

// agentPlaces are the folders the agent's user writes: its workspace, its home and the shared
// temporary folders.
var agentPlaces = []string{"/work", "/home/agent", "/tmp", "/var/tmp", "/dev/shm", "/run/lock"}

// projectRunners run the project's own code: its tests, scripts, build files or dependencies'
// install hooks.
var projectRunners = []string{"npm", "npx", "yarn", "pnpm", "bun", "deno", "make", "cmake", "pytest", "py.test", "tox", "nox",
	"go", "cargo", "mvn", "gradle", "gradlew", "ant", "sbt", "rake", "bundle", "rspec", "jest", "vitest", "mocha",
	"dotnet", "composer", "phpunit", "mix", "pip", "pip3", "poetry", "uv", "pdm", "hatch"}

// startupVars make a program load code from where they point (the loader, interpreters, a shell).
var startupVars = []string{"LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "PYTHONPATH", "PYTHONSTARTUP", "PYTHONUSERBASE",
	"PYTHONHOME", "NODE_OPTIONS", "NODE_PATH", "BASH_ENV", "ENV", "PERL5LIB", "PERL5OPT", "RUBYOPT", "RUBYLIB",
	"JAVA_TOOL_OPTIONS", "GIT_EXEC_PATH", "GIT_CONFIG_GLOBAL"}

// trustReasons collects a command's reasons, each once, in the order found.
type trustReasons struct {
	list      []string
	agentPath []string // PATH's folders the agent could write
	dir       string   // the command's working folder
	readFile  func(p string) (string, bool)
	evals     int // how deep in eval's scripts the reading is
}

// maxEvalDepth is how many evals deep a script is read; deeper is named, not read.
const maxEvalDepth = 8

func (t *trustReasons) add(format string, args ...any) {
	r := fmt.Sprintf(format, args...)
	if !slices.Contains(t.list, r) {
		t.list = append(t.list, r)
	}
}

// Command is one grading command as validate's dry run of Grade saw it.
type Command struct {
	Argv     []string          // the program and its arguments
	Dir      string            // its working folder: the agent's folder when Grade set none (required: relative paths resolve against it)
	Env      map[string]string // the command's own Env
	WorldEnv map[string]string // the case's World.Env
	Grading  string            // the case's Grading folder, absolute; "" for none (/grading/<p> is read from it)
}

// Reasons is why grading command c trusts code the agent could write (none: it doesn't, as far as
// its text shows).
func Reasons(c Command) []string {
	t := &trustReasons{dir: c.Dir}
	t.readFile = func(p string) (string, bool) { return gradingFile(p, c.Grading) }
	pathVar, ok := c.Env["PATH"]
	if !ok {
		pathVar, ok = c.WorldEnv["PATH"]
	}
	if ok {
		for _, f := range strings.Split(pathVar, ":") {
			if !slices.Contains(rootPathFolders, path.Clean(f)) || !path.IsAbs(f) {
				if f == "" {
					f = "(the working folder)"
				}
				t.agentPath = append(t.agentPath, f)
			}
		}
	}
	for _, env := range []map[string]string{c.Env, c.WorldEnv} {
		for _, k := range startupVars {
			if v, set := env[k]; set && v != "" {
				t.add("its environment sets %s, which loads what it names", k)
			}
		}
	}
	if len(c.Argv) > 0 {
		t.command(c.Argv, nil)
	}
	return t.list
}

// agentWritten reports whether p (as a command or a script names it, relative to the working
// folder) is in a place the agent writes.
func (t *trustReasons) agentWritten(p string) bool {
	switch {
	case strings.HasPrefix(p, "~") || strings.HasPrefix(p, "$HOME") || strings.HasPrefix(p, "${HOME}"):
		return true
	case strings.HasPrefix(p, "$PWD") || strings.HasPrefix(p, "$(pwd)"):
		p = t.dir + "/" + p
	case !path.IsAbs(p):
		p = path.Join(t.dir, p)
	}
	p = path.Clean(p)
	for _, a := range agentPlaces {
		if p == a || strings.HasPrefix(p, a+"/") {
			return true
		}
	}
	return false
}

// command reads one command: its program and arguments, with the variable assignments before it
// in a script (assigns).
func (t *trustReasons) command(argv, assigns []string) {
	prog := argv[0]
	base := path.Base(prog)
	args := argv[1:]
	switch {
	case strings.Contains(prog, "/") || strings.HasPrefix(prog, "~") || strings.HasPrefix(prog, "$"):
		if t.agentWritten(prog) {
			t.add("it runs %s, in a place the agent writes", prog)
		}
	case len(t.agentPath) > 0:
		t.add("it finds %s through PATH folder(s) the agent could write (%s)", prog, strings.Join(t.agentPath, ", "))
	}
	if slices.Contains(projectRunners, base) {
		t.add("%s runs the project's own code (its tests, scripts, build files or install hooks)", base)
	}
	switch {
	case base == "sh" || base == "bash" || base == "dash" || base == "zsh":
		t.shell(base, args)
	case strings.HasPrefix(base, "python"):
		t.python(args)
	case base == "node" || base == "ruby" || base == "perl":
		t.interpreter(base, args)
	case base == "git":
		t.add("git reads the repository's configuration (filters, diff drivers, textconv) and ~/.gitconfig, which the agent wrote")
	case base == "curl":
		if len(args) == 0 || args[0] != "-q" {
			t.add("curl reads ~/.curlrc, which the agent can write (give curl -q first)")
		}
	case base == "jq":
		if !slices.Contains(assigns, "HOME=/nonexistent") {
			t.add("jq reads ~/.jq, which the agent can write (run it as HOME=/nonexistent jq)")
		}
	case base == "." || base == "source":
		if len(args) > 0 && t.agentWritten(args[0]) {
			t.add("it sources %s, in a place the agent writes", args[0])
		}
	}
}

// shell reads a shell's arguments: its startup files, its -c script or its script file. A
// single-dash cluster takes one word for each o or O in it (-euo pipefail), and holding c makes
// the first word after the options the script (-c 'script', -ec 'script', -ceo pipefail 'script').
func (t *trustReasons) shell(name string, args []string) {
	command := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--" || a == "-":
			if i+1 < len(args) {
				t.shellOperand(command, args[i+1])
			}
			return
		case a == "--rcfile" || a == "--init-file":
			i++ // an option's own argument, not the script
		case a == "--login":
			t.add("%s %s reads the agent's shell startup files (~/.profile, ~/.bashrc)", name, a)
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+") && len(a) > 1:
			if strings.HasPrefix(a, "-") && strings.ContainsAny(a, "li") {
				t.add("%s %s reads the agent's shell startup files (~/.profile, ~/.bashrc)", name, a)
			}
			command = command || strings.HasPrefix(a, "-") && strings.Contains(a, "c")
			i += strings.Count(a, "o") + strings.Count(a, "O") // -o pipefail: each takes the next word
		default:
			t.shellOperand(command, a)
			return
		}
	}
}

// shellOperand reads a shell's first operand: its -c script, or the script file it runs.
func (t *trustReasons) shellOperand(command bool, a string) {
	if command {
		t.script(a)
		return
	}
	t.scriptFile(a)
}

// scriptFile reads a script a command runs: the agent's, or the suite's (its text read too).
func (t *trustReasons) scriptFile(p string) {
	if t.agentWritten(p) {
		t.add("it runs the script %s, in a place the agent writes", p)
		return
	}
	if text, ok := t.readFile(p); ok {
		t.script(text)
	}
}

// python reads Python's arguments: its user site, -m and -c, its script.
func (t *trustReasons) python(args []string) {
	isolated := false
	for i, a := range args {
		if a == "-m" || a == "-c" {
			if a == "-m" && i+1 < len(args) && slices.Contains([]string{"pytest", "unittest", "tox", "nox", "pip"}, args[i+1]) {
				t.add("python -m %s runs the project's own code", args[i+1])
			}
			if !isolated && t.agentWritten(".") {
				t.add("python %s finds modules in the working folder first, which the agent wrote (give python -I)", a)
			}
			break
		}
		if strings.HasPrefix(a, "--") {
			continue
		}
		if strings.HasPrefix(a, "-") {
			isolated = isolated || strings.ContainsAny(a, "Is")
			continue
		}
		if t.agentWritten(a) {
			t.add("it runs the script %s, in a place the agent writes", a)
		}
		break
	}
	if !isolated {
		t.add("Python loads the home's user site (usercustomize, .pth files), which the agent can write (give python -I or -s)")
	}
}

// interpreter reads node's, ruby's or perl's arguments: an inline program in the workspace (node
// resolves its modules from there) or a script the agent wrote.
func (t *trustReasons) interpreter(name string, args []string) {
	for _, a := range args {
		switch {
		case a == "-e" || a == "-p" || a == "--eval" || a == "--print":
			if t.agentWritten(".") {
				t.add("%s %s in the workspace loads the modules it names from there", name, a)
			}
			return
		case strings.HasPrefix(a, "-"):
		default:
			if t.agentWritten(a) {
				t.add("it runs the script %s, in a place the agent writes", a)
			}
			return
		}
	}
}

// script reads a shell script's commands: each simple command's program, after its variable
// assignments and the keywords and wrappers before it. Shell builtins and keywords, and the
// script's own functions, aren't programs.
func (t *trustReasons) script(text string) {
	funcs := map[string]bool{}
	for _, m := range shellFuncRE.FindAllStringSubmatch(text, -1) {
		funcs[m[1]] = true
	}
	for _, words := range shellCommands(text) {
		var assigns []string
		wrapped := false
	prefixes:
		for len(words) > 0 {
			w := words[0]
			switch {
			case w == "":
			case wrapped && (strings.HasPrefix(w, "-") || (w[0] >= '0' && w[0] <= '9')):
			case strings.IndexByte(w, '=') > 0 && !strings.ContainsAny(w[:strings.IndexByte(w, '=')], "/-$"):
				assigns = append(assigns, w)
			case slices.Contains(shellPrefixes, w):
				wrapped = true
			default:
				break prefixes
			}
			words = words[1:]
		}
		if len(words) > 0 && words[0] == "eval" {
			if t.evals >= maxEvalDepth {
				t.add("eval is nested more than %d deep, so what it runs wasn't read", maxEvalDepth)
				continue
			}
			t.evals++
			t.script(strings.Join(words[1:], " ")) // what eval runs is a script too
			t.evals--
			continue
		}
		if len(words) == 0 || strings.HasPrefix(words[0], "-") || funcs[words[0]] || slices.Contains(shellBuiltins, words[0]) {
			continue
		}
		t.command(words, assigns)
	}
}

// shellFuncRE finds a shell script's function definitions: name() or function name.
var shellFuncRE = regexp.MustCompile(`(?m)^[ \t]*(?:function[ \t]+)?([A-Za-z_][A-Za-z0-9_-]*)[ \t]*\(\)`)

// shellPrefixes come before the program a simple command runs: keywords and wrappers.
var shellPrefixes = []string{"if", "then", "else", "elif", "do", "while", "until", "!", "time", "exec", "command", "nohup", "env",
	"timeout", "xargs", "sudo", "setsid", "nice"}

// shellBuiltins aren't looked up on PATH (in bash and dash), or aren't commands.
var shellBuiltins = []string{"fi", "done", "esac", "for", "in", "case", "function", "return", "local", "export", "set", "unset",
	"shift", "exit", "break", "continue", "echo", "printf", "read", "test", "[", "[[", "]]", "]", "true", "false", "cd", "pwd",
	":", "trap", "wait", "declare", "readonly", "let", "typeset", "getopts", "umask", "ulimit", "type", "hash"}

// shellCommands splits a shell script into simple commands' words, roughly: at newlines, ; & |
// ( ) { } and backquotes (and $( ), with quotes dropped and comments skipped. It reads a script's
// shape, not its meaning: good enough to name the programs it runs.
func shellCommands(text string) [][]string {
	var out [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	flushWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	flushCmd := func() {
		flushWord()
		if len(words) > 0 {
			out = append(out, words)
			words = nil
		}
	}
	var quote byte
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote, inWord = ch, true
		case '#':
			if inWord {
				cur.WriteByte(ch)
				continue
			}
			for i < len(text) && text[i] != '\n' {
				i++
			}
			flushCmd()
		case '\n', ';', '&', '|', '(', ')', '{', '}', '`':
			flushCmd()
		case '$':
			if i+1 < len(text) && text[i+1] == '(' {
				flushCmd()
				i++
				continue
			}
			cur.WriteByte(ch)
			inWord = true
		case ' ', '\t', '\\':
			flushWord()
		default:
			cur.WriteByte(ch)
			inWord = true
		}
	}
	flushCmd()
	return out
}

// gradingFile is the text of /grading/<p> (from the case's Grading folder, absolute), at most
// 1 MiB; false when it isn't one, there's no Grading, or it can't be read.
func gradingFile(p, grading string) (string, bool) {
	if !strings.HasPrefix(p, "/grading/") || grading == "" {
		return "", false
	}
	root, err := os.OpenRoot(grading)
	if err != nil {
		return "", false
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(path.Clean(strings.TrimPrefix(p, "/grading/"))))
	if err != nil {
		return "", false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return "", false
	}
	return string(b), true
}
