package repocheck

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// shellPlaceholderRE is a placeholder such as <the branch in this skill's URL, or main> or <cap> in a shell block:
// "<", a letter, then no shell metacharacter or quote, and no space before the closing ">". It never starts right after
// another "<" (a here-doc) and can't span a redirect or a control operator, so it can't hide a real syntax error.
var shellPlaceholderRE = regexp.MustCompile("(^|[^<])<[A-Za-z](?:[^<>\n;|&$(){}`'\"\\\\]*[^<>\n;|&$(){}`'\"\\\\ \t])?>")

// shellBlock is a fenced block in a Markdown file: its info string (language) and body.
type shellBlock struct {
	file string
	line int
	lang string
	body string
	// unclosed: the file ended inside the block.
	unclosed bool
}

// fencedBlocks are the fenced code blocks in a Markdown text, parsed line by line: a fence closes only on the same
// character, at least as long, with nothing after it, so a 4-backtick fence can hold 3-backtick lines.
func fencedBlocks(file, text string) []shellBlock {
	var out []shellBlock
	var cur *shellBlock
	var fence string
	var body []string
	for i, ln := range strings.Split(text, "\n") {
		s := strings.TrimSpace(ln)
		if cur == nil {
			for _, c := range []string{"`", "~"} {
				if strings.HasPrefix(s, c+c+c) {
					n := len(s) - len(strings.TrimLeft(s, c))
					fence = s[:n]
					lang := ""
					if f := strings.Fields(s[n:]); len(f) > 0 {
						lang = strings.ToLower(f[0]) // the info string's first word ("bash title=x" is bash)
					}
					cur = &shellBlock{file: file, line: i + 1, lang: lang}
					body = nil
					break
				}
			}
			continue
		}
		if strings.HasPrefix(s, fence) && strings.TrimLeft(s, fence[:1]) == "" {
			cur.body = strings.Join(body, "\n") + "\n"
			out = append(out, *cur)
			cur = nil
			continue
		}
		body = append(body, ln)
	}
	if cur != nil {
		cur.body = strings.Join(body, "\n") + "\n"
		cur.unclosed = true
		out = append(out, *cur)
	}
	return out
}

// shellParses runs each shell's -n (parse only, nothing runs) over body with its placeholders replaced by a word,
// and returns each shell's complaint.
func shellParses(body string, shells []string) map[string]string {
	// Twice: the prefix character a match consumes can be the ">" of a touching placeholder (<case><flags>).
	src := shellPlaceholderRE.ReplaceAllString(shellPlaceholderRE.ReplaceAllString(body, "${1}PLACEHOLDER"), "${1}PLACEHOLDER")
	bad := map[string]string{}
	for _, sh := range shells {
		args := []string{"-n"}
		switch sh {
		case "bash":
			args = []string{"--norc", "--noprofile", "-n"}
		case "zsh":
			args = []string{"-f", "-n"} // no startup files
		}
		cmd := exec.Command(sh, args...)
		cmd.Env = shellEnv()
		cmd.Stdin = strings.NewReader(src)
		if out, err := cmd.CombinedOutput(); err != nil {
			bad[sh] = strings.TrimSpace(string(out))
		}
	}
	return bad
}

// shellEnv is the test's environment without the variables that make a shell read a startup file.
func shellEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "BASH_ENV=") && !strings.HasPrefix(kv, "ENV=") && !strings.HasPrefix(kv, "ZDOTDIR=") {
			env = append(env, kv)
		}
	}
	return env
}

// availableShells: sh always (go test needs it, CONTRIBUTING.md), then bash, dash and zsh where installed.
func availableShells(t *testing.T) []string {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on PATH")
	}
	shells := []string{"sh"}
	for _, s := range []string{"bash", "dash", "zsh"} {
		if _, err := exec.LookPath(s); err == nil {
			shells = append(shells, s)
		}
	}
	return shells
}

// TestShellSnippetsParse: every fenced block tagged bash, sh or shell in the docs and skills parses in sh, bash,
// dash and zsh (those installed), so a line a person or their coding agent pastes can't be a syntax error. Every
// shell parses every block, bash-tagged ones included, on purpose: people paste them into whatever shell they
// run, so they stay free of one shell's syntax (arrays, process substitution). Inline code spans are fragments and
// aren't parsed. Every fenced block under skills/ carries a language, so a shell block can't go untagged.
func TestShellSnippetsParse(t *testing.T) {
	shells := availableShells(t)
	chdirRoot(t)
	n := 0
	for _, p := range docFiles(t) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, blk := range fencedBlocks(p, string(b)) {
			if blk.unclosed {
				t.Errorf("%s:%d: a fenced block that never closes", p, blk.line)
			}
			if blk.lang == "" && strings.HasPrefix(p, "skills/") {
				t.Errorf("%s:%d: a fenced block with no language: tag it (bash, json, text...)", p, blk.line)
			}
			switch blk.lang {
			case "bash", "sh", "shell", "zsh":
			default:
				continue
			}
			n++
			for sh, why := range shellParses(blk.body, shells) {
				t.Errorf("%s:%d: the %s block doesn't parse in %s:\n%s", p, blk.line, blk.lang, sh, why)
			}
		}
	}
	if n < 20 {
		t.Errorf("parsed %d shell blocks: the extraction is broken", n)
	}
}

// TestShellSnippetsParseCatches: the parse check refuses a stray ";;" and passes the same line written right, and
// a placeholder never hides an error between a redirect and a later ">".
func TestShellSnippetsParseCatches(t *testing.T) {
	shells := availableShells(t)
	for _, c := range []struct {
		body string
		ok   bool
	}{
		{`[ -z "$(git status --porcelain)" ] || { echo "dirty" >&2; exit 1 ;; }` + "\n", false},
		{`[ -z "$(git status --porcelain)" ] || { echo "dirty" >&2; exit 1; }` + "\n", true},
		{"BRANCH=<the branch from the skill URL, or main>; echo \"$BRANCH\"\n", true},
		{"./.bin/sax fix <case> <change flags> --max-usd <cap>\n", true},
		{"./.bin/sax fix <case><flags> --max-usd <cap>\n", true},
		{"cat <in; fi ;; >out\n", false},
		{"cat <<EOF >out\nhello\nEOF\n", true},
		{"echo <it's>\n", false},
	} {
		bad := shellParses(c.body, shells)
		if c.ok && len(bad) > 0 {
			t.Errorf("%q: want it to parse, got %v", c.body, bad)
		}
		if !c.ok && len(bad) != len(shells) {
			t.Errorf("%q: want every shell (%v) to refuse it, got %v", c.body, shells, bad)
		}
	}
}

// TestFencedBlocks: a longer fence holds shorter ones, and a fence closes only on its own character.
func TestFencedBlocks(t *testing.T) {
	got := fencedBlocks("x.md", "a\n````markdown\n```bash\nnot a block\n```\n````\n~~~sh title=x\necho hi\n~~~\n")
	if len(got) != 2 || got[0].lang != "markdown" || got[1].lang != "sh" || got[1].body != "echo hi\n" || got[1].line != 7 {
		t.Fatalf("got %+v", got)
	}
	if open := fencedBlocks("y.md", "```bash\necho hi\n"); len(open) != 1 || !open[0].unclosed {
		t.Fatalf("an unclosed fence: got %+v", open)
	}
}
