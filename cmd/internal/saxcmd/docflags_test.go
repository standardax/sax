package saxcmd

import (
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
)

// flagSpec records whether a flag exists on a command and whether it takes a separate value.
type flagSpec map[string]bool // flag name -> takes a value (false for bool flags)

func (m flagSpec) addFlagSet(fs *flag.FlagSet) {
	if fs == nil {
		return
	}
	fs.VisitAll(func(f *flag.Flag) {
		m[f.Name] = !isBoolFlag(f)
	})
}

func (m flagSpec) addValued(names ...string) {
	for _, n := range names {
		m[n] = true
	}
}

func (m flagSpec) addBools(names ...string) {
	for _, n := range names {
		m[n] = false
	}
}

func (m flagSpec) remove(names ...string) {
	for _, n := range names {
		delete(m, n)
	}
}

func (m flagSpec) addGlobals() {
	m.addValued(globalValued...)
	m.addBools(globalBools...)
	m.addBools("h", "help")
}

func (m flagSpec) addCommand(cmd string) {
	if fs, ok := commandFlagSet(cmd); ok {
		m.addFlagSet(fs)
	}
}

func (m flagSpec) addSuiteOwn() {
	fs := flag.NewFlagSet("suite", flag.ContinueOnError)
	new(suiteOwn).register(fs)
	m.addFlagSet(fs)
}

func (m flagSpec) addSamples() {
	fs := flag.NewFlagSet("samples", flag.ContinueOnError)
	samplesFlagSet(fs)
	m.addFlagSet(fs)
}

func (m flagSpec) addCheck() {
	fs, _ := checkFlagSet(&options{})
	m.addFlagSet(fs)
}

func (m flagSpec) addBrief() {
	m.addFlagSet(briefFlagSet(&briefOpts{}))
}

func (m flagSpec) addCrawl() {
	m.addFlagSet(crawlFlagSet(&crawlFlags{}))
}

func (m flagSpec) addInventory() {
	var r, f string
	var s bool
	m.addFlagSet(inventoryFlagSet(&r, &f, &s))
}

func (m flagSpec) addDoctor() {
	var a, b, c, d, e string
	m.addFlagSet(doctorFlagSet(&a, &b, &c, &d, &e))
}

func (m flagSpec) addKeyUpload() {
	var a, b, c, d string
	var v bool
	m.addFlagSet(keyUploadFlagSet(&a, &b, &c, &d, &v))
}

func (m flagSpec) addLiveNotice() {
	var a, b string
	var u float64
	var v, j bool
	m.addFlagSet(liveNoticeFlagSet(&a, &b, &u, &v, &j))
}

func (m flagSpec) addConfigSub(sub string) bool {
	fs, ok := configFlagSet(sub, &configCmdOpts{})
	if ok {
		m.addFlagSet(fs)
	}
	return ok
}

// allKnownCLIFlags is the union of every flag registered by sax, sax-check and sax.Main.
func allKnownCLIFlags() flagSpec {
	all := flagSpec{}
	all.addGlobals()
	all.addCheck()
	all.addSuiteOwn()
	all.addBrief()
	all.addCrawl()
	all.addInventory()
	all.addDoctor()
	all.addKeyUpload()
	all.addLiveNotice()
	for _, sub := range []string{"check", "expand", "flatten", "pack", "schema"} {
		all.addConfigSub(sub)
	}
	all.addSamples()
	all.addValued(pillarValued...)
	all.addBools(boolFlags...)
	all.addValued(testValued...)
	all.addBools(testBools...)
	all.addValued(reportViewOwn...)
	all.addBools(reportBools...)
	all.addBools(contractVerbose...)
	all.addValued("accept")
	all.addBools("examples", "autofix", "dry-run")
	for _, c := range cli.Commands() {
		all.addCommand(c)
	}
	for c := range casesOnlyFlagSets {
		all.addCommand(c)
	}
	all.addBools("version")
	return all
}

var (
	docFlagTokenRE = regexp.MustCompile(`^--?([a-z][a-z0-9-]*)(?:=(.*))?$`)
	negNumberRE    = regexp.MustCompile(`^-[0-9]+(?:\.[0-9]+)?$`)
)

// TestDocsFlagsTable checks that every flag listed in docs/check/flags.md's Common flags table
// exists on sax, sax-check or sax.Main.
func TestDocsFlagsTable(t *testing.T) {
	path := filepath.Join("..", "..", "..", "docs", "check", "flags.md")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	all := allKnownCLIFlags()
	spanRE := regexp.MustCompile("`([^`]+)`")
	checked := 0
	for i, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "| Flag ") || strings.HasPrefix(line, "|---") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 3 {
			continue
		}
		for _, m := range spanRE.FindAllStringSubmatch(cols[1], -1) {
			tok := strings.Fields(m[1])[0]
			if !strings.HasPrefix(tok, "-") {
				continue
			}
			checked++
			fm := docFlagTokenRE.FindStringSubmatch(tok)
			if fm == nil {
				t.Errorf("docs/check/flags.md:%d lists malformed flag %q", i+1, tok)
				continue
			}
			if _, ok := all[fm[1]]; !ok {
				t.Errorf("docs/check/flags.md:%d lists %q, which no sax or sax.Main command defines", i+1, tok)
			}
		}
	}
	if checked < 30 {
		t.Errorf("checked only %d flags in docs/check/flags.md: table parsing may be broken", checked)
	}
}

// nonSaxStandaloneFlags are backticked flags in docs/check/*.md that belong to an outside tool
// named in prose, not to sax.
var nonSaxStandaloneFlags = map[string]string{
	"L":              "curl -L (docs/check/checks.md)",
	"c":              "sh -c / bash -c (docs/check/config.md)",
	"ignore-scripts": "npm ci --ignore-scripts (docs/check/commands.md)",
	"odd.json":       "-config=-odd.json example of a value starting with - (docs/check/commands.md)",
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
	files := append([]string{filepath.Join(root, "README.md")}, checkDocs...)
	all := allKnownCLIFlags()
	spanRE := regexp.MustCompile("`([^`\n]+)`")
	checked := 0
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		fence := ""
		for i, line := range strings.Split(string(b), "\n") {
			trimmed := strings.TrimSpace(line)
			if fence == "" {
				if f, _ := openFence(trimmed); f != "" {
					fence = f
					continue
				}
			} else {
				if closeFence(trimmed, fence) {
					fence = ""
				}
				continue
			}
			for _, m := range spanRE.FindAllStringSubmatch(line, -1) {
				toks := tokenizeCommand(m[1])
				if len(toks) == 0 || !strings.HasPrefix(toks[0], "-") || toks[0] == "-" || toks[0] == "--" || negNumberRE.MatchString(toks[0]) {
					continue
				}
				for _, tok := range toks {
					if tok == "--" {
						break
					}
					if !strings.HasPrefix(tok, "-") || tok == "-" || negNumberRE.MatchString(tok) {
						continue
					}
					fm := docFlagTokenRE.FindStringSubmatch(tok)
					if fm == nil {
						if _, ok := nonSaxStandaloneFlags[strings.TrimLeft(tok, "-")]; ok {
							continue
						}
						t.Errorf("%s:%d names malformed flag %q", rel, i+1, tok)
						continue
					}
					if _, ok := nonSaxStandaloneFlags[fm[1]]; ok {
						continue
					}
					checked++
					if _, ok := all[fm[1]]; !ok {
						t.Errorf("%s:%d names %q, which no sax, sax-check or sax.Main command defines", rel, i+1, tok)
					}
				}
			}
		}
	}
	if checked < 200 {
		t.Errorf("checked only %d flag spans in README.md and docs/check/*.md: extraction may be broken", checked)
	}
}

// docMarkdownFiles lists README.md and every non-testdata .md file under docs/, skills/,
// examples/, and internal/authoring/.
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

type docCmd struct {
	file string
	line int
	text string
}

// extractDocCommands collects command lines starting with sax, sax-check or `go run ./cmd/<suite>`
// from fenced code blocks and inline code spans (including spans that wrap across lines).
func extractDocCommands(file, text string) []docCmd {
	var out []docCmd
	lines := strings.Split(text, "\n")
	fence := ""
	fenceLang := ""
	var buf []string
	bufLine := 0
	flush := func() {
		if len(buf) == 0 {
			return
		}
		joined := strings.Join(buf, " ")
		buf = nil
		for _, seg := range splitShellSegments(joined) {
			if isSaxCommandText(seg) {
				out = append(out, docCmd{file: file, line: bufLine, text: seg})
			}
		}
	}
	// Collect non-fenced text with blank lines replacing fenced blocks so line numbers stay exact
	// when scanning inline code spans that wrap across adjacent prose lines.
	prose := make([]string, len(lines))
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if fence == "" {
			if f, lang := openFence(trimmed); f != "" {
				fence, fenceLang = f, lang
				continue
			}
			prose[i] = raw
			continue
		}
		if closeFence(trimmed, fence) {
			flush()
			fence, fenceLang = "", ""
			continue
		}
		switch fenceLang {
		case "", "bash", "sh", "shell", "zsh", "text":
		default:
			continue
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			flush()
			continue
		}
		clean := stripLineComment(trimmed)
		if len(buf) == 0 {
			bufLine = i + 1
		}
		if strings.HasSuffix(clean, `\`) {
			buf = append(buf, strings.TrimSpace(strings.TrimSuffix(clean, `\`)))
			continue
		}
		buf = append(buf, clean)
		flush()
	}
	flush()

	// Scan inline code spans across prose, allowing a span to wrap across lines (never across a
	// blank paragraph boundary).
	proseText := strings.Join(prose, "\n")
	lineNo := 1
	for i := 0; i < len(proseText); i++ {
		if proseText[i] == '\n' {
			lineNo++
			continue
		}
		if proseText[i] != '`' {
			continue
		}
		startLine := lineNo
		j := i + 1
		for j < len(proseText) && proseText[j] != '`' {
			if proseText[j] == '\n' {
				lineNo++
			}
			j++
		}
		if j >= len(proseText) {
			break
		}
		span := proseText[i+1 : j]
		i = j
		if strings.Contains(span, "\n\n") {
			continue
		}
		// Unescape Markdown table cell pipes (`\|`) and collapse wrapped lines.
		span = strings.ReplaceAll(span, `\|`, "|")
		span = strings.Join(strings.Fields(span), " ")
		for _, seg := range splitShellSegments(span) {
			if isSaxCommandText(seg) {
				out = append(out, docCmd{file: file, line: startLine, text: seg})
			}
		}
	}
	return out
}

func openFence(trimmed string) (fence, lang string) {
	for _, c := range []string{"`", "~"} {
		if strings.HasPrefix(trimmed, c+c+c) {
			n := len(trimmed) - len(strings.TrimLeft(trimmed, c))
			f := trimmed[:n]
			l := ""
			if fields := strings.Fields(trimmed[n:]); len(fields) > 0 {
				l = strings.ToLower(fields[0])
			}
			return f, l
		}
	}
	return "", ""
}

func closeFence(trimmed, fence string) bool {
	return strings.HasPrefix(trimmed, fence) && strings.TrimLeft(trimmed, fence[:1]) == ""
}

func stripLineComment(s string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return s
}

// splitShellSegments splits a shell line on &&, ||, ; and spaced ` | ` outside quotes, `<...>` and
// `[...]` brackets, so usage syntax like `[--keyless|--no-account]` or `manifest|plan` stays intact.
func splitShellSegments(s string) []string {
	var out []string
	var cur strings.Builder
	inSingle, inDouble, angle, bracket := false, false, 0, 0
	flush := func() {
		seg := strings.TrimSpace(cur.String())
		cur.Reset()
		if seg != "" {
			out = append(out, seg)
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
			cur.WriteByte(c)
		case c == '"' && !inSingle:
			inDouble = !inDouble
			cur.WriteByte(c)
		case c == '<' && !inSingle && !inDouble:
			angle++
			cur.WriteByte(c)
		case c == '>' && !inSingle && !inDouble && angle > 0:
			angle--
			cur.WriteByte(c)
		case c == '[' && !inSingle && !inDouble && angle == 0:
			bracket++
			cur.WriteByte(c)
		case c == ']' && !inSingle && !inDouble && angle == 0 && bracket > 0:
			bracket--
			cur.WriteByte(c)
		case !inSingle && !inDouble && angle == 0 && bracket == 0 && (c == ';' || (c == '&' && i+1 < len(s) && s[i+1] == '&') || (c == '|' && i+1 < len(s) && s[i+1] == '|')):
			if c == '&' || c == '|' {
				i++
			}
			flush()
		case !inSingle && !inDouble && angle == 0 && bracket == 0 && c == '|' && i > 0 && i+1 < len(s) && s[i-1] == ' ' && s[i+1] == ' ':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// isSaxCommandText reports whether seg begins with a sax, sax-check or `go run ./cmd/<suite>` invocation.
func isSaxCommandText(seg string) bool {
	toks := tokenizeCommand(seg)
	if len(toks) < 2 {
		return false
	}
	prog, _ := commandHead(toks)
	return prog != ""
}

// commandHead recognizes sax, sax-check (with optional leading env assignments or bin path) or
// `go run ./cmd/<suite>`, returning ("sax"|"sax-check"|"suite", rest args).
func commandHead(toks []string) (string, []string) {
	i := 0
	for i < len(toks) && isEnvAssign(toks[i]) {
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

func isEnvAssign(tok string) bool {
	k, _, ok := strings.Cut(tok, "=")
	if !ok || k == "" || strings.HasPrefix(k, "-") {
		return false
	}
	for _, r := range k {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

// tokenizeCommand splits a documented command line into shell-like tokens while keeping quoted
// strings and `<...>` placeholders intact as single tokens.
func tokenizeCommand(s string) []string {
	var out []string
	var cur strings.Builder
	inSingle, inDouble, angle := false, false, 0
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case c == '<' && !inSingle && !inDouble:
			angle++
			cur.WriteByte(c)
		case c == '>' && !inSingle && !inDouble && angle > 0:
			angle--
			cur.WriteByte(c)
		case !inSingle && !inDouble && angle == 0 && (c == ' ' || c == '\t'):
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// checkDocCommand validates every flag token on a documented sax, sax-check or `go run ./cmd/...`
// command line against that specific command's registered flags, returning any errors and the count
// of flags verified.
func checkDocCommand(seg string) ([]string, int) {
	toks := tokenizeCommand(seg)
	prog, args := commandHead(toks)
	if prog == "" || len(args) == 0 {
		return nil, 0
	}
	args = expandDocOptionalTokens(args)
	switch prog {
	case "suite":
		return checkSuiteDocArgs(args)
	case "sax", "sax-check":
		return checkSaxDocArgs(prog, args)
	}
	return nil, 0
}

func expandDocOptionalTokens(args []string) []string {
	var out []string
	for _, a := range args {
		a = strings.TrimLeft(a, "[(")
		a = strings.TrimRight(a, "]).,;:")
		if a == "" {
			continue
		}
		if a == "…" || a == "..." || strings.HasPrefix(a, "<") {
			out = append(out, a)
			continue
		}
		if strings.Contains(a, "|") && strings.HasPrefix(a, "-") {
			for _, part := range strings.Split(a, "|") {
				part = strings.Trim(part, "[]()")
				if part != "" {
					out = append(out, part)
				}
			}
			continue
		}
		out = append(out, a)
	}
	return out
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if m := docFlagTokenRE.FindStringSubmatch(a); m != nil && m[1] == name {
			return true
		}
	}
	return false
}

func anyFlagToken(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "-") && a != "-" && a != "--" && !negNumberRE.MatchString(a) {
			return true
		}
	}
	return false
}

func isPlaceholderWord(word string) bool {
	return strings.HasPrefix(word, "<") || word == "…" || word == "..."
}

func checkSuiteDocArgs(args []string) ([]string, int) {
	if len(args) == 0 {
		return nil, 0
	}
	if args[0] == "-version" || args[0] == "--version" || args[0] == "-h" || args[0] == "--help" {
		return nil, 1
	}
	if isPlaceholderWord(args[0]) {
		return nil, 0
	}
	canon, rest, err := cli.ResolveCommand(args)
	if err != nil {
		if anyFlagToken(args) {
			return []string{"go run ./cmd/...: unknown command " + args[0]}, 0
		}
		return nil, 0
	}
	spec := flagSpec{}
	spec.addBools("h", "help")
	if fs, ok := cli.CommandFlagSet(canon); ok {
		spec.addFlagSet(fs)
	}
	return verifyFlags(rest, spec, "go run ./cmd/... "+canon)
}

func checkSaxDocArgs(prog string, args []string) ([]string, int) {
	g := flagSpec{}
	g.addGlobals()
	i := 0
	n := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if m := docFlagTokenRE.FindStringSubmatch(args[i]); m != nil {
			if takesVal, ok := g[m[1]]; ok {
				n++
				if takesVal && !strings.Contains(args[i], "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i += 2
				} else {
					i++
				}
				continue
			}
		}
		break
	}
	if i >= len(args) {
		return nil, n
	}
	word := args[i]
	rest := args[i+1:]
	if strings.HasPrefix(word, "-") {
		spec := flagSpec{}
		spec.addGlobals()
		spec.addCheck()
		errs, k := verifyFlags(args[i:], spec, prog)
		return errs, n + k
	}
	if isPlaceholderWord(word) {
		return nil, n
	}
	var errs []string
	var k int
	switch word {
	case "suite":
		errs, k = checkSaxSuiteDocArgs(rest)
	case "crawl":
		spec := flagSpec{}
		spec.addGlobals()
		spec.addCrawl()
		errs, k = verifyFlags(rest, spec, prog+" crawl")
	case "inventory":
		spec := flagSpec{}
		spec.addGlobals()
		spec.addInventory()
		errs, k = verifyFlags(rest, spec, prog+" inventory")
	case "live-notice":
		spec := flagSpec{}
		spec.addGlobals()
		spec.addLiveNotice()
		errs, k = verifyFlags(rest, spec, prog+" live-notice")
	case "doctor":
		spec := flagSpec{}
		spec.addGlobals()
		spec.addDoctor()
		spec.addBools(contractVerbose...)
		errs, k = verifyFlags(rest, spec, prog+" doctor")
	case "instructions", "help":
		spec := flagSpec{}
		spec.addGlobals()
		errs, k = verifyFlags(rest, spec, prog+" "+word)
	case "version":
		spec := flagSpec{}
		spec.addValued("format")
		spec.addBools("non-interactive", "h", "help")
		errs, k = verifyFlags(rest, spec, prog+" version")
	case "key":
		if len(rest) > 0 && rest[0] == "upload" {
			spec := flagSpec{}
			spec.addGlobals()
			spec.addKeyUpload()
			errs, k = verifyFlags(rest[1:], spec, prog+" key upload")
		} else if anyFlagToken(rest) {
			errs = []string{prog + " key: unknown subcommand"}
		}
	case "auth":
		if len(rest) > 0 && rest[0] == "mcp" {
			spec := flagSpec{}
			spec.addGlobals()
			spec.addValued("config", "sax-dir", "mode")
			spec.addCommand("mcp-auth")
			errs, k = verifyFlags(rest[1:], spec, prog+" auth mcp")
		} else if anyFlagToken(rest) {
			errs = []string{prog + " auth: unknown subcommand"}
		}
	case "test":
		errs, k = checkSaxTestDocArgs(rest)
	case "fix":
		spec := flagSpec{}
		spec.addGlobals()
		spec.addValued(pillarValued...)
		spec.addBools(boolFlags...)
		spec.addValued("out")
		spec.addBools("dry-run")
		spec.addBools(contractVerbose...)
		spec.addCommand("fix")
		spec.remove("case") // sax fix takes its case positionally
		errs, k = verifyFlags(rest, spec, "sax fix")
	case "report":
		errs, k = checkSaxReportDocArgs(rest)
	case "validate":
		errs, k = checkSaxValidateDocArgs(rest)
	case "config":
		errs, k = checkSaxConfigDocArgs(rest)
	default:
		if anyFlagToken(rest) {
			errs = []string{prog + ": unknown command " + word}
		}
	}
	return errs, n + k
}

func checkSaxTestDocArgs(rest []string) ([]string, int) {
	spec := flagSpec{}
	spec.addGlobals()
	spec.addValued(testValued...)
	spec.addBools(contractVerbose...)
	stage := ""
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		stage = rest[0]
		rest = rest[1:]
	}
	switch stage {
	case "find":
		spec.addValued("config")
		spec.addCheck()
		spec.remove(probeRefuses...)
		return verifyFlags(rest, spec, "sax test find")
	case "pick":
		spec.addValued("config", "sax-dir", "inventory")
		spec.addBools("full", "dry-run")
		spec.addCommand("pick")
		return verifyFlags(rest, spec, "sax test pick")
	case "use":
		spec.addValued(pillarValued...)
		spec.addBools(boolFlags...)
		if hasFlag(rest, "list") {
			spec.addBools("list")
			spec.addCommand("list")
			return verifyFlags(rest, spec, "sax test use --list")
		}
		spec.addBools(testBools...)
		spec.remove("list")
		spec.addCommand("run")
		return verifyFlags(rest, spec, "sax test use")
	case "":
		spec.addValued(pillarValued...)
		spec.addBools(boolFlags...)
		spec.addBools("full", "dry-run")
		spec.addCheck()
		spec.addCommand("run")
		spec.remove("list", "keyless", "no-account")
		return verifyFlags(rest, spec, "sax test")
	default:
		// `sax test <domain|url>` (authoring brief)
		spec.addBrief()
		return verifyFlags(rest, spec, "sax test <domain>")
	}
}

func checkSaxReportDocArgs(rest []string) ([]string, int) {
	spec := flagSpec{}
	spec.addGlobals()
	spec.addValued(pillarValued...)
	spec.addBools(boolFlags...)
	spec.addBools(contractVerbose...)
	switch {
	case hasFlag(rest, "rebuild"):
		spec.addBools("rebuild", "regrade")
		spec.addCheck()
		spec.remove("report")
		return verifyFlags(rest, spec, "sax report --rebuild")
	case hasFlag(rest, "outcomes"):
		spec.addBools("outcomes")
		spec.addCommand("outcomes")
		return verifyFlags(rest, spec, "sax report --outcomes")
	case hasFlag(rest, "regrade") && hasFlag(rest, "case"):
		spec.addBools("regrade")
		spec.addValued("case")
		spec.addCommand("judge")
		return verifyFlags(rest, spec, "sax report --regrade --case")
	case hasFlag(rest, "regrade"):
		spec.addBools("regrade", "dry-run")
		spec.addCheck()
		spec.addCommand("pick")
		return verifyFlags(rest, spec, "sax report --regrade")
	default:
		spec.addValued(reportViewOwn...)
		spec.addBools("compare")
		spec.addCommand("report")
		return verifyFlags(rest, spec, "sax report")
	}
}

func checkSaxValidateDocArgs(rest []string) ([]string, int) {
	spec := flagSpec{}
	spec.addGlobals()
	switch {
	case hasFlag(rest, "accept"):
		spec.addValued("config", "sax-dir", "mode")
		spec.addValued("accept")
		spec.addCommand("accept")
		return verifyFlags(rest, spec, "sax validate --accept")
	case hasFlag(rest, "autofix"):
		spec.addBools("autofix", "dry-run")
		spec.addConfigSub("check")
		return verifyFlags(rest, spec, "sax validate --autofix")
	case hasFlag(rest, "examples"):
		spec.addValued("config", "sax-dir")
		spec.addBools("examples")
		return verifyFlags(rest, spec, "sax validate --examples")
	default:
		spec.addValued(pillarValued...)
		spec.addBools(boolFlags...)
		spec.addBools(contractVerbose...)
		spec.addCommand("validate")
		return verifyFlags(rest, spec, "sax validate")
	}
}

func checkSaxConfigDocArgs(rest []string) ([]string, int) {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") || isPlaceholderWord(rest[0]) {
		return nil, 0
	}
	sub := rest[0]
	args := rest[1:]
	if strings.Contains(sub, "|") {
		spec := flagSpec{}
		spec.addGlobals()
		spec.addValued(pillarValued...)
		spec.addBools(boolFlags...)
		for _, s := range strings.Split(sub, "|") {
			if !spec.addConfigSub(s) {
				addConfigSubSpec(spec, s)
			}
		}
		return verifyFlags(args, spec, "sax config "+sub)
	}
	spec := flagSpec{}
	spec.addGlobals()
	if spec.addConfigSub(sub) {
		return verifyFlags(args, spec, "sax config "+sub)
	}
	if !addConfigSubSpec(spec, sub) {
		if anyFlagToken(args) {
			return []string{"sax config: unknown subcommand " + sub}, 0
		}
		return nil, 0
	}
	return verifyFlags(args, spec, "sax config "+sub)
}

func addConfigSubSpec(spec flagSpec, sub string) bool {
	switch sub {
	case "crawl":
		spec.addCrawl()
	case "inventory":
		spec.addInventory()
	case "live-notice":
		spec.addLiveNotice()
	case "record":
		spec.addValued(pillarValued...)
		spec.addCommand("record")
	case "manifest", "pin":
		spec.addValued(pillarValued...)
		spec.addCommand(sub)
	case "plan":
		spec.addValued(pillarValued...)
	case "samples":
		spec.addValued(pillarValued...)
		spec.addSamples()
	default:
		return false
	}
	return true
}

func checkSaxSuiteDocArgs(rest []string) ([]string, int) {
	sep := slices.Index(rest, "--")
	ownArgs := rest
	var subArgs []string
	if sep >= 0 {
		ownArgs = rest[:sep]
		subArgs = rest[sep+1:]
	}
	ownSpec := flagSpec{}
	ownSpec.addGlobals()
	ownSpec.addSuiteOwn()
	errs, n := verifyFlags(ownArgs, ownSpec, "sax-check suite")
	if len(subArgs) == 0 {
		return errs, n
	}
	cmd := subArgs[0]
	cmdArgs := subArgs[1:]
	if isPlaceholderWord(cmd) {
		return errs, n
	}
	if strings.Contains(cmd, "|") {
		spec := flagSpec{}
		spec.addGlobals()
		for _, c := range strings.Split(cmd, "|") {
			addSuiteSubSpec(spec, c)
		}
		e2, k := verifyFlags(cmdArgs, spec, "sax-check suite -- "+cmd)
		return append(errs, e2...), n + k
	}
	spec := flagSpec{}
	spec.addGlobals()
	if !addSuiteSubSpec(spec, cmd) {
		if anyFlagToken(cmdArgs) {
			errs = append(errs, "sax-check suite: unknown command "+cmd)
		}
		return errs, n
	}
	e2, k := verifyFlags(cmdArgs, spec, "sax-check suite -- "+cmd)
	return append(errs, e2...), n + k
}

func addSuiteSubSpec(spec flagSpec, cmd string) bool {
	if fs, ok := commandFlagSet(cmd); ok {
		spec.addFlagSet(fs)
		return true
	}
	switch cmd {
	case "samples":
		spec.addSamples()
		return true
	case "test", "plan", "schema":
		return true
	}
	return false
}

// verifyFlags checks every flag token in args against spec, skipping values of valued flags.
func verifyFlags(args []string, spec flagSpec, label string) ([]string, int) {
	var errs []string
	checked := 0
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" || negNumberRE.MatchString(tok) {
			continue
		}
		m := docFlagTokenRE.FindStringSubmatch(tok)
		if m == nil {
			errs = append(errs, label+": malformed flag "+tok)
			continue
		}
		checked++
		name, hasEq := m[1], strings.Contains(tok, "=")
		takesVal, ok := spec[name]
		if !ok {
			errs = append(errs, label+": unknown flag "+tok)
			continue
		}
		if takesVal && !hasEq && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
		}
	}
	return errs, checked
}

// TestDocsCommandFlags checks that every flag on every sax, sax-check and `go run ./cmd/<suite>`
// command line in README.md, docs/, skills/, examples/ and internal/authoring/ exists on that command.
func TestDocsCommandFlags(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	files := docMarkdownFiles(t, root)
	if len(files) < 20 {
		t.Fatalf("only %d markdown files found", len(files))
	}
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
			errs, n := checkDocCommand(cmd.text)
			checkedFlags += n
			for _, msg := range errs {
				t.Errorf("%s:%d: %s\n  line: %s", cmd.file, cmd.line, msg, cmd.text)
			}
		}
	}
	if checkedCmds < 100 || checkedFlags < 300 {
		t.Errorf("checked only %d command lines and %d flags: extraction may be broken", checkedCmds, checkedFlags)
	}
}

// TestDocsCommandFlagsCatches ensures checkDocCommand rejects unknown flags, malformed flags,
// unknown commands with flags, and flags placed on the wrong command or stage, while accepting
// valid commands (including wrapped and bracketed-alternation usage lines).
func TestDocsCommandFlagsCatches(t *testing.T) {
	bad := []string{
		"sax test find --nonexistent",
		"sax test find --out --nonexistent",
		"sax test find --via-proxy",
		"sax test find --full",
		"sax test find --keyed",
		"sax test find --accountless",
		"sax test pick --keyless",
		"sax test pick --status-only",
		"sax test pick --accountless",
		"sax test pick --assert x",
		"sax test example.com --full",
		"sax test --keyless",
		"sax test use [--full] [--keyless|--no-account] [--bogus]",
		"sax fix signup --autofix --max-usd 5",
		"sax fix signup --case signup --max-usd 5",
		"sax report out --bogus",
		"sax report out --outcomes --compare",
		"sax report out --rebuild --report",
		"sax validate --autofix --live",
		"sax validate --autofix --mode keyed",
		"sax validate --autofix --status-only",
		"sax version --quick",
		"sax config check --v1",
		"sax config bogus --x",
		"sax tset find --bogus",
		"sax key --bogus",
		"sax-check -config vendor.json -not-a-flag",
		"sax-check -config vendor.json --max_usd 5",
		"sax-check -config vendor.json --Bogus",
		"sax-check suite -bad-suite-flag -- run",
		"sax-check suite -config vendor.json -- run -not-a-flag",
		"sax-check suite -config vendor.json -- zz -bogus",
		"go run ./cmd/notes validate -bogus",
		"go run ./cmd/notes bogus -x",
	}
	for _, line := range bad {
		if errs, _ := checkDocCommand(line); len(errs) == 0 {
			t.Errorf("expected error for %q, got none", line)
		}
	}
	good := []string{
		"sax test find --config sax.yaml --out out",
		"sax test pick --full --harness claude-code --max-usd 5",
		"sax test use --full --harness claude-code --max-usd 5",
		"sax test use [--full] [--keyless|--no-account]",
		"sax test example.com --mcp https://mcp.example --out out",
		"sax fix signup --pages https://docs.example=./out --max-usd 5",
		"sax report out --compare older newer",
		"sax config schema --v1",
		"sax key upload --test t1 --env KEY --url https://share.example/k/1 --via-proxy",
		"sax version --format json",
		"go run ./cmd/notes validate -live",
	}
	for _, line := range good {
		if errs, _ := checkDocCommand(line); len(errs) > 0 {
			t.Errorf("unexpected error for %q: %v", line, errs)
		}
	}
	// Wrapped inline code spans and table-escaped pipes are extracted whole.
	wrapped := "Run `sax test use\n--full --bogus` and | `sax test use [--keyless\\|--no-account] --bad2` |"
	cmds := extractDocCommands("x.md", wrapped)
	if len(cmds) != 2 {
		t.Fatalf("extracted %d commands from wrapped/escaped doc, want 2: %+v", len(cmds), cmds)
	}
	for _, c := range cmds {
		if errs, _ := checkDocCommand(c.text); len(errs) == 0 {
			t.Errorf("expected error for extracted %q, got none", c.text)
		}
	}
}
