package saxcmd

import (
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
)

// allKnownCLIFlags returns every CLI flag name registered by sax, sax-check and sax.Main.
func allKnownCLIFlags() map[string]struct{} {
	all := map[string]struct{}{}
	addNames := func(names ...string) {
		for _, n := range names {
			all[n] = struct{}{}
		}
	}
	addFS := func(fs *flag.FlagSet) {
		if fs != nil {
			fs.VisitAll(func(f *flag.Flag) { all[f.Name] = struct{}{} })
		}
	}

	addNames("h", "help", "version", "accept", "examples", "autofix", "dry-run")
	addNames(globalValued...)
	addNames(globalBools...)
	addNames(pillarValued...)
	addNames(boolFlags...)
	addNames(testValued...)
	addNames(testBools...)
	addNames(reportViewOwn...)
	addNames(reportBools...)
	addNames(contractVerbose...)

	checkFS, _ := checkFlagSet(&options{})
	addFS(checkFS)

	suiteFS := flag.NewFlagSet("suite", flag.ContinueOnError)
	new(suiteOwn).register(suiteFS)
	addFS(suiteFS)

	samplesFS := flag.NewFlagSet("samples", flag.ContinueOnError)
	samplesFlagSet(samplesFS)
	addFS(samplesFS)

	addFS(briefFlagSet(&briefOpts{}))
	addFS(crawlFlagSet(&crawlFlags{}))
	var s1, s2, s3, s4, s5 string
	var b1, b2 bool
	var f1 float64
	addFS(inventoryFlagSet(&s1, &s2, &b1))
	addFS(doctorFlagSet(&s1, &s2, &s3, &s4, &s5))
	addFS(keyUploadFlagSet(&s1, &s2, &s3, &s4, &b1))
	addFS(liveNoticeFlagSet(&s1, &s2, &f1, &b1, &b2))
	for _, sub := range []string{"check", "expand", "flatten", "pack", "schema"} {
		if fs, ok := configFlagSet(sub, &configCmdOpts{}); ok {
			addFS(fs)
		}
	}
	for _, c := range cli.Commands() {
		if fs, ok := commandFlagSet(c); ok {
			addFS(fs)
		}
	}
	for c := range casesOnlyFlagSets {
		if fs, ok := commandFlagSet(c); ok {
			addFS(fs)
		}
	}
	return all
}

var (
	docFlagTokenRE = regexp.MustCompile(`^--?([a-z][a-z0-9-]*)(?:=(.*))?$`)
	negNumberRE    = regexp.MustCompile(`^-[0-9]+(?:\.[0-9]+)?$`)
	docFenceRE     = regexp.MustCompile("(?m)^(`{3,}|~{3,})([^\\n]*)\\n(?s:(.*?))^(`{3,}|~{3,})[ \\t]*$")
	docSpanRE      = regexp.MustCompile("(?s)``.+?``|`([^`]+)`")
)

// nonSaxStandaloneFlags are backticked flags in docs/check/*.md that belong to an outside tool
// named in prose, not to sax.
var nonSaxStandaloneFlags = map[string]string{
	"L":              "curl -L (docs/check/checks.md)",
	"c":              "sh -c / bash -c (docs/check/config.md)",
	"ignore-scripts": "npm ci --ignore-scripts (docs/check/commands.md)",
	"odd.json":       "-config=-odd.json example of a value starting with - (docs/check/commands.md)",
}

// TestDocsFlagsTable checks that every flag listed in docs/check/flags.md's Common flags table
// exists on sax, sax-check or sax.Main.
func TestDocsFlagsTable(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "check", "flags.md"))
	if err != nil {
		t.Fatal(err)
	}
	all := allKnownCLIFlags()
	checked := 0
	for i, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "| Flag ") || strings.HasPrefix(line, "|---") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 3 {
			continue
		}
		for _, m := range docSpanRE.FindAllStringSubmatch(cols[1], -1) {
			if m[1] == "" {
				continue
			}
			tok := strings.Fields(m[1])[0]
			if !strings.HasPrefix(tok, "-") {
				continue
			}
			checked++
			if fm := docFlagTokenRE.FindStringSubmatch(tok); fm == nil {
				t.Errorf("docs/check/flags.md:%d lists malformed flag %q", i+1, tok)
			} else if _, ok := all[fm[1]]; !ok {
				t.Errorf("docs/check/flags.md:%d lists %q, which no sax or sax.Main command defines", i+1, tok)
			}
		}
	}
	if checked < 30 {
		t.Errorf("checked only %d flags in docs/check/flags.md: table parsing may be broken", checked)
	}
}

// TestDocsStandaloneCheckFlags checks that every backticked flag span (`-foo`, `--foo`, or
// `--foo <val>`) outside fenced blocks in README.md and docs/check/*.md exists on sax, sax-check
// or sax.Main.
func TestDocsStandaloneCheckFlags(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	checkDocs, err := filepath.Glob(filepath.Join(root, "docs", "check", "*.md"))
	if err != nil || len(checkDocs) < 5 {
		t.Fatalf("found %d files in docs/check (%v)", len(checkDocs), err)
	}
	all := allKnownCLIFlags()
	checked := 0
	for _, p := range append([]string{filepath.Join(root, "README.md")}, checkDocs...) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		prose := stripFencesKeepLines(string(b))
		for _, idx := range docSpanRE.FindAllStringSubmatchIndex(prose, -1) {
			if idx[2] < 0 {
				continue
			}
			span := prose[idx[2]:idx[3]]
			if strings.Contains(span, "\n") {
				continue
			}
			cmds := splitShellCommands(span)
			if len(cmds) == 0 || len(cmds[0]) == 0 {
				continue
			}
			first := cmds[0][0]
			if !strings.HasPrefix(first, "-") || first == "-" || first == "--" || negNumberRE.MatchString(first) {
				continue
			}
			lineNo := 1 + strings.Count(prose[:idx[0]], "\n")
			for _, tok := range cmds[0] {
				if tok == "--" {
					break
				}
				if !strings.HasPrefix(tok, "-") || tok == "-" || negNumberRE.MatchString(tok) {
					continue
				}
				fm := docFlagTokenRE.FindStringSubmatch(tok)
				if fm == nil {
					if _, ok := nonSaxStandaloneFlags[strings.TrimLeft(tok, "-")]; !ok {
						t.Errorf("%s:%d names malformed flag %q", rel, lineNo, tok)
					}
					continue
				}
				if _, ok := nonSaxStandaloneFlags[fm[1]]; ok {
					continue
				}
				checked++
				if _, ok := all[fm[1]]; !ok {
					t.Errorf("%s:%d names %q, which no sax, sax-check or sax.Main command defines", rel, lineNo, tok)
				}
			}
		}
	}
	if checked < 200 {
		t.Errorf("checked only %d flag spans in README.md and docs/check/*.md: extraction may be broken", checked)
	}
}

// TestDocsCommandFlags checks that every flag on every sax, sax-check and `go run ./cmd/<suite>`
// command line in README.md, docs/, skills/, examples/ and internal/authoring/ exists on sax,
// sax-check or sax.Main.
func TestDocsCommandFlags(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	files := docMarkdownFiles(t, root)
	if len(files) < 20 {
		t.Fatalf("only %d markdown files found", len(files))
	}
	all := allKnownCLIFlags()
	checkedCmds, checkedFlags := 0, 0
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		for _, cmd := range extractDocCommands(rel, string(b)) {
			checkedCmds++
			errs, n := checkDocCommandFlags(cmd.toks, all)
			checkedFlags += n
			for _, msg := range errs {
				t.Errorf("%s:%d: %s\n  line: %s", cmd.file, cmd.line, msg, strings.Join(cmd.toks, " "))
			}
		}
	}
	if checkedCmds < 100 || checkedFlags < 300 {
		t.Errorf("checked only %d command lines and %d flags: extraction may be broken", checkedCmds, checkedFlags)
	}
}

// TestDocsCommandFlagsCatches ensures unknown and malformed flags are rejected (including in
// wrapped inline spans and table-escaped pipes) while valid commands pass.
func TestDocsCommandFlagsCatches(t *testing.T) {
	all := allKnownCLIFlags()
	checkLine := func(s string) []string {
		var errs []string
		for _, toks := range splitShellCommands(s) {
			e, _ := checkDocCommandFlags(toks, all)
			errs = append(errs, e...)
		}
		return errs
	}
	for _, line := range []string{
		"sax test find --nonexistent",
		"sax test use [--full] [--keyless|--no-account] [--bogus]",
		"sax report out --bogus",
		"sax-check -config vendor.json -not-a-flag",
		"sax-check -config vendor.json --max_usd 5",
		"sax-check -config vendor.json --Bogus",
		"sax-check suite -bad-suite-flag -- run",
		"sax-check suite -config vendor.json -- run -not-a-flag",
		"go run ./cmd/notes validate -bogus",
	} {
		if len(checkLine(line)) == 0 {
			t.Errorf("expected error for %q, got none", line)
		}
	}
	for _, line := range []string{
		"sax test find --config sax.yaml --out out",
		"sax test use [--full] [--keyless|--no-account]",
		"sax fix signup --pages https://docs.example=./out --max-usd 5",
		"sax-check suite -config vendor.json -- run -case signup -estimate-only",
		"go run ./cmd/notes validate -live",
	} {
		if errs := checkLine(line); len(errs) > 0 {
			t.Errorf("unexpected error for %q: %v", line, errs)
		}
	}
	wrapped := "See ``the command `c` passed`` then `sax test use\n--full --bogus` and | `sax test use [--keyless\\|--no-account] --bad2` |"
	cmds := extractDocCommands("x.md", wrapped)
	if len(cmds) != 2 {
		t.Fatalf("extracted %d commands from wrapped/escaped doc, want 2: %+v", len(cmds), cmds)
	}
	for _, c := range cmds {
		if errs, _ := checkDocCommandFlags(c.toks, all); len(errs) == 0 {
			t.Errorf("expected error for extracted %q, got none", strings.Join(c.toks, " "))
		}
	}
}

func docMarkdownFiles(t *testing.T, root string) []string {
	t.Helper()
	out := []string{filepath.Join(root, "README.md")}
	for _, sub := range []string{"docs", "skills", "examples", filepath.Join("internal", "authoring")} {
		err := filepath.WalkDir(filepath.Join(root, sub), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, ".md") {
				out = append(out, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func stripFencesKeepLines(text string) string {
	return docFenceRE.ReplaceAllStringFunc(text, func(f string) string {
		return strings.Repeat("\n", strings.Count(f, "\n"))
	})
}

type docCmd struct {
	file string
	line int
	toks []string
}

// extractDocCommands collects sax, sax-check and `go run ./cmd/<suite>` commands from fenced code
// blocks and inline code spans (including spans that wrap across lines).
func extractDocCommands(file, text string) []docCmd {
	var out []docCmd
	add := func(lineNo int, s string) {
		for _, toks := range splitShellCommands(s) {
			if prog, _ := commandHead(toks); prog != "" && len(toks) >= 2 {
				out = append(out, docCmd{file: file, line: lineNo, toks: toks})
			}
		}
	}
	for _, idx := range docFenceRE.FindAllStringSubmatchIndex(text, -1) {
		lang := ""
		if fields := strings.Fields(text[idx[4]:idx[5]]); len(fields) > 0 {
			lang = strings.ToLower(fields[0])
		}
		switch lang {
		case "", "bash", "sh", "shell", "zsh", "text":
		default:
			continue
		}
		bodyLine := 1 + strings.Count(text[:idx[6]], "\n")
		var buf []string
		bufLine := 0
		flush := func() {
			if len(buf) > 0 {
				add(bufLine, strings.Join(buf, " "))
				buf = nil
			}
		}
		for i, raw := range strings.Split(text[idx[6]:idx[7]], "\n") {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				flush()
				continue
			}
			if len(buf) == 0 {
				bufLine = bodyLine + i
			}
			if strings.HasSuffix(trimmed, `\`) {
				buf = append(buf, strings.TrimSpace(strings.TrimSuffix(trimmed, `\`)))
				continue
			}
			buf = append(buf, trimmed)
			flush()
		}
		flush()
	}
	prose := stripFencesKeepLines(text)
	for _, idx := range docSpanRE.FindAllStringSubmatchIndex(prose, -1) {
		if idx[2] < 0 {
			continue
		}
		span := prose[idx[2]:idx[3]]
		if strings.Contains(span, "\n\n") {
			continue
		}
		span = strings.ReplaceAll(span, `\|`, "|")
		span = strings.Join(strings.Fields(span), " ")
		add(1+strings.Count(prose[:idx[0]], "\n"), span)
	}
	return out
}

// splitShellCommands tokenizes a shell line into separate commands split on &&, ||, ; and spaced
// ` | `, keeping quoted strings and `<...>` placeholders intact and treating `#` comments as EOL.
func splitShellCommands(s string) [][]string {
	var cmds [][]string
	var cur []string
	var tok strings.Builder
	inSingle, inDouble, angle, bracket := false, false, 0, 0
	flushTok := func() {
		if tok.Len() > 0 {
			cur = append(cur, tok.String())
			tok.Reset()
		}
	}
	flushCmd := func() {
		flushTok()
		if len(cur) > 0 {
			cmds = append(cmds, cur)
			cur = nil
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case c == '#' && !inSingle && !inDouble && tok.Len() == 0:
			flushCmd()
			return cmds
		case c == '<' && !inSingle && !inDouble:
			angle++
			tok.WriteByte(c)
		case c == '>' && !inSingle && !inDouble && angle > 0:
			angle--
			tok.WriteByte(c)
		case c == '[' && !inSingle && !inDouble && angle == 0:
			bracket++
			tok.WriteByte(c)
		case c == ']' && !inSingle && !inDouble && angle == 0 && bracket > 0:
			bracket--
			tok.WriteByte(c)
		case !inSingle && !inDouble && angle == 0 && bracket == 0 &&
			(c == ';' || (c == '&' && i+1 < len(s) && s[i+1] == '&') || (c == '|' && i+1 < len(s) && s[i+1] == '|')):
			if c == '&' || c == '|' {
				i++
			}
			flushCmd()
		case !inSingle && !inDouble && angle == 0 && bracket == 0 &&
			c == '|' && i > 0 && i+1 < len(s) && s[i-1] == ' ' && s[i+1] == ' ':
			flushCmd()
		case !inSingle && !inDouble && angle == 0 && (c == ' ' || c == '\t'):
			flushTok()
		default:
			tok.WriteByte(c)
		}
	}
	flushCmd()
	return cmds
}

func commandHead(toks []string) (string, []string) {
	i := 0
	for i < len(toks) {
		k, _, ok := strings.Cut(toks[i], "=")
		if !ok || k == "" || strings.HasPrefix(k, "-") || strings.ContainsAny(k, "/.:") {
			break
		}
		i++
	}
	if i >= len(toks) {
		return "", nil
	}
	p := strings.Trim(toks[i], `"'`)
	switch {
	case p == "sax" || strings.HasSuffix(p, "/sax"):
		return "sax", toks[i+1:]
	case p == "sax-check" || strings.HasSuffix(p, "/sax-check"):
		return "sax-check", toks[i+1:]
	case p == "go" && i+2 < len(toks) && toks[i+1] == "run" && strings.HasPrefix(toks[i+2], "./cmd/"):
		return "suite", toks[i+3:]
	}
	return "", nil
}

// checkDocCommandFlags verifies every flag token on a documented sax, sax-check or `go run ./cmd/...`
// command line against all known CLI flags.
func checkDocCommandFlags(toks []string, all map[string]struct{}) ([]string, int) {
	prog, args := commandHead(toks)
	if prog == "" || len(args) == 0 {
		return nil, 0
	}
	isSuite := (prog == "sax" || prog == "sax-check") && args[0] == "suite"
	var errs []string
	checked := 0
	for _, raw := range args {
		a := strings.TrimRight(strings.TrimLeft(raw, "[("), "]).,;:")
		if a == "" || a == "…" || a == "..." || strings.HasPrefix(a, "<") {
			continue
		}
		if a == "--" {
			if isSuite {
				continue // suite separates its own flags from the subcommand's flags with --
			}
			break
		}
		parts := []string{a}
		if strings.Contains(a, "|") && strings.HasPrefix(a, "-") {
			parts = strings.Split(a, "|")
		}
		for _, tok := range parts {
			tok = strings.Trim(tok, "[]()")
			if !strings.HasPrefix(tok, "-") || tok == "-" || negNumberRE.MatchString(tok) {
				continue
			}
			m := docFlagTokenRE.FindStringSubmatch(tok)
			if m == nil {
				errs = append(errs, "malformed flag "+tok)
				continue
			}
			checked++
			if _, ok := all[m[1]]; !ok {
				errs = append(errs, "unknown flag "+tok)
			}
		}
	}
	return errs, checked
}
