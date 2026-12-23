package saxcmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/standardax/sax/internal/prebuilt"
)

// TestSkillCommandLines runs every sax command line the skills under skills/ give a user, as the release binary
// they install runs it, so a skill can't tell users to type a line the binary refuses (a flag it doesn't take, a
// flag a release binary refuses, a command that isn't there). Each line runs through the command's own entry point
// in a project made from the worked examples, with no Docker, no keys and nothing paid: a line that would spend
// runs as its estimate (--dry-run, or -estimate-only for sax-check suite), config record runs with an approval code
// that isn't the config's, and a line that would spend with neither fails the test before it runs. A line exits 0,
// or stops where skillStops says (a stop that comes only after the line's flags were read). A placeholder the test
// doesn't know fails it: a new skill line needs a value here, never a silent skip.
func TestSkillCommandLines(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	lines := skillLines(t, filepath.Join(root, "skills"))
	if len(lines) < 20 {
		t.Fatalf("found %d command lines in skills/: the extraction is broken", len(lines))
	}
	proj, saxDir := skillProject(t, root)

	// A release binary: it carries its proxy (and so refuses -sax-dir).
	defer prebuilt.Use(fstest.MapFS{"SHA256SUMS": {Data: []byte{}}})()
	oldDocker, oldResolve, oldGate, oldAs := doctorDocker, doctorResolve, gateDocker, invokedAs
	t.Cleanup(func() { doctorDocker, doctorResolve, gateDocker, invokedAs = oldDocker, oldResolve, oldGate, oldAs })
	doctorDocker = func(context.Context) error { return nil }
	doctorResolve = func(context.Context, string) error { return nil }
	gateDocker = func(context.Context, string, string) (string, error) { return "", errors.New("no Docker in this test") }
	for _, k := range []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "FIRECRAWL_API_KEY",
		"ACME_MAIL_TEST_KEY", "ACME_MAIL_API_KEY", "ACME_TEST_KEY", "ACME_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"} {
		t.Setenv(k, "")
	}
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(proj, "no-docker.sock"))
	t.Setenv("HOME", filepath.Join(proj, "home"))
	t.Chdir(proj)

	ran := 0
	for _, l := range lines {
		if why := skillSkip(l.text); why != "" {
			t.Logf("%s: not run (%s): %s", l.file, why, l.text)
			continue
		}
		args, binary, err := skillArgs(l, saxDir)
		if err != nil {
			t.Errorf("%s: %s: %v", l.file, l.text, err)
			continue
		}
		if err := skillSafe(args); err != nil {
			t.Errorf("%s: %s: refused to run it: %v", l.file, l.text, err)
			continue
		}
		invokedAs = binary
		var out, errb bytes.Buffer
		wo, we, restore, err := captureStd(&out, &errb) // what package cli prints to os.Stdout and os.Stderr too
		if err != nil {
			t.Fatal(err)
		}
		code := entry(context.Background(), args, wo, we)
		restore()
		ran++
		got := out.String() + errb.String()
		joined := binary + " " + strings.Join(args, " ")
		stop, stops := skillStop(joined)
		switch {
		case !stops && code != 0:
			t.Errorf("%s: %s\n  ran as: %s\n  exit %d:\n%s", l.file, l.text, joined, code, got)
		case stops && (code != stop.exit || !strings.Contains(got, stop.says)):
			t.Errorf("%s: %s\n  ran as: %s\n  exit %d, want exit %d saying %q:\n%s", l.file, l.text, joined, code, stop.exit, stop.says, got)
		}
		if strings.Contains(got, "carries its own proxy") {
			t.Errorf("%s: %s: the release binary refuses its -sax-dir:\n%s", l.file, l.text, got)
		}
	}
	if ran < 15 {
		t.Errorf("ran %d skill lines: too few", ran)
	}
}

// skillLine is a command line in a skill: a code span that starts with the installed binary's path, or with
// <suite> where a skill defines it as a sax-check suite prefix.
type skillLine struct {
	file, text string
	suite      string // the file's <suite>, for a line that starts with it
}

var (
	codeSpanRE = regexp.MustCompile("(?s)`([^`]+)`")
	fenceRE    = regexp.MustCompile("(?s)(?:````*|~~~~*)[^\n]*\n(.*?)(?:````*|~~~~*)")
)

// skillLines are the command lines in every markdown file under dir: inline code spans and the lines of fenced
// blocks that start with <sax>/.bin/ or <suite>.
func skillLines(t *testing.T, dir string) []skillLine {
	t.Helper()
	var out []skillLine
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		var spans []string
		body := fenceRE.ReplaceAllStringFunc(string(b), func(f string) string {
			for _, ln := range strings.Split(fenceRE.FindStringSubmatch(f)[1], "\n") {
				spans = append(spans, strings.TrimSpace(ln))
			}
			return ""
		})
		for _, m := range codeSpanRE.FindAllStringSubmatch(body, -1) {
			spans = append(spans, m[1])
		}
		for _, s := range spans {
			s = strings.Join(strings.Fields(s), " ")
			if strings.HasPrefix(s, "<sax>/.bin/") || strings.HasPrefix(s, "<suite> ") {
				out = append(out, skillLine{file: rel, text: s})
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// <suite> is sax-fix's sax-check suite prefix (a span that ends with "--"): every skill's <suite> lines use it.
	suite := ""
	for _, l := range out {
		if strings.HasPrefix(l.text, "<sax>/.bin/sax-check suite ") && strings.HasSuffix(l.text, " --") {
			if suite != "" && suite != l.text {
				t.Fatalf("two <suite> prefixes (%q, %q): give each skill's <suite> lines their own", suite, l.text)
			}
			suite = l.text
		}
	}
	for i := range out {
		if strings.HasPrefix(out[i].text, "<suite> ") {
			if suite == "" {
				t.Fatalf("%s uses <suite>, and no skill defines it as a sax-check suite prefix", out[i].file)
			}
			out[i].suite = suite
		}
	}
	return out
}

// skillSkip says why a line isn't run, or "" to run it.
func skillSkip(s string) string {
	switch {
	case s == "<sax>/.bin/sax" || s == "<sax>/.bin/sax-check":
		return "the binary's name"
	case strings.HasPrefix(s, "<suite> ") && len(strings.Fields(s)) <= 2:
		return "a command's name in prose"
	case strings.HasPrefix(s, "<sax>/.bin/sax test <domain>"):
		return "the brief probes a public site over the network; its flags are TestDiscoverBrief's"
	case strings.HasPrefix(s, "<sax>/.bin/sax config crawl ") && !strings.Contains(s, " -check"):
		return "a paid crawl, which has no estimate form"
	}
	return ""
}

var (
	maxUSDRE      = regexp.MustCompile(`--?max-usd <[^>]+>`)
	placeholderRE = regexp.MustCompile(`<[^>]+>`)
)

// skillArgs is a line's arguments, its placeholders given the test project's values, and the binary it runs as.
func skillArgs(l skillLine, saxDir string) (args []string, binary string, err error) {
	s := l.text
	if l.suite != "" {
		s = l.suite + strings.TrimPrefix(s, "<suite>")
	}
	if strings.HasPrefix(s, "<sax>/.bin/sax-check suite ") && strings.HasSuffix(s, " --") {
		// The prefix alone: run it with an estimate of a run, which reads every flag before it.
		s += " run -case <id> -max-usd <approved>"
	}
	suite := strings.HasPrefix(s, "<sax>/.bin/sax-check suite ")
	estimate := "--dry-run"
	files := "--files " + filepath.Join("sax", ".gitignore") + "=/work/x"
	id := "ops/cancel-reminder"
	if suite {
		estimate, files, id = "-estimate-only", "-files sax/.gitignore=/work/x", "use/extract-invoice"
	}
	s = maxUSDRE.ReplaceAllString(s, estimate)
	for _, r := range [][2]string{
		{"[change flags]", files}, {"<the same change flags>", files},
		{"<sax>/.bin/sax-check ", "sax-check "}, {"<sax>/.bin/sax ", "sax "},
		{"<sax>", saxDir}, {"<code>", "000000000000"}, {"<id>", id}, {"<case>", id},
		{"<one>", "claude-code"}, {"<harnesses>", "claude-code"}, {"<name>", "n"},
		{"<dir>", "sax/runs/none"}, {"<keyed-run-dir>", "sax/runs/none"},
	} {
		s = strings.ReplaceAll(s, r[0], r[1])
	}
	if p := placeholderRE.FindString(s); p != "" {
		return nil, "", &skillErr{"a placeholder the test doesn't know: " + p + " (give it a value in skillArgs)"}
	}
	f := strings.Fields(s)
	return f[1:], f[0], nil
}

type skillErr struct{ s string }

func (e *skillErr) Error() string { return e.s }

// skillSafe refuses a line that would spend or touch a product: one that runs agents, a fix, a pick study, a
// record or a live validate, unless it's an estimate (or a record whose approval code can't be the config's). Only
// a free command (help, doctor, report without --regrade, config check) is exempt, by its command word.
func skillSafe(args []string) error {
	line := " " + strings.Join(args, " ") + " "
	has := func(w ...string) bool {
		for _, x := range w {
			if strings.Contains(line, x) {
				return true
			}
		}
		return false
	}
	cmd := args
	if i := slices.Index(args, "--"); len(args) > 0 && args[0] == "suite" && i >= 0 {
		cmd = args[i+1:]
	}
	word := strings.Join(cmd[:min(2, len(cmd))], " ")
	free := len(cmd) > 0 && (cmd[0] == "help" || cmd[0] == "doctor" || cmd[0] == "report" && !has("regrade", "rejudge", "-judges") || word == "config check")
	estimate := has(" --dry-run ", " -dry-run ", " -estimate-only ", " --estimate-only ")
	switch {
	case free:
	case has(" record "):
		if !has(" -approve 000000000000 ") {
			return &skillErr{"record runs only with an approval code that isn't the config's"}
		}
	case has(" test ", " fix ", " run ", " pick ", " -live ", " --live ", " -judges ", " --judges ", " judge ", " accept ", " crawl "):
		if !estimate && !has(" -check ") {
			return &skillErr{"it would spend: no --dry-run, -estimate-only or --max-usd to turn into one"}
		}
	}
	return nil
}

// skillStop is where a line may stop short of exit 0: each comes after the line's flags were read, and says why.
type skillStopRule struct {
	match *regexp.Regexp
	exit  int
	says  string
}

var skillStops = []skillStopRule{
	// The approval comes before anything runs: reaching it means record took every flag.
	{regexp.MustCompile(` config record `), 2, "refused: config record"},
	// doctor fails on what this machine lacks (images, keys), never on the proxy build its runs need.
	{regexp.MustCompile(`^sax doctor `), 1, "sax's proxy builds"},
	// A run folder or a crawl's inventory the test doesn't have.
	{regexp.MustCompile(`^sax report sax/runs/none `), 2, "sax/runs/none"},
	{regexp.MustCompile(` -- report `), 2, "runs/"},
	{regexp.MustCompile(`^sax config inventory `), 2, "sax/runs/crawl"},
	// The example task has no outcome check: fix says so (after reading its flags), as sax-fix tells the agent.
	{regexp.MustCompile(` -- fix `), 2, "pass -status-only to compare it anyway"},
}

func skillStop(line string) (skillStopRule, bool) {
	for _, s := range skillStops {
		if s.match.MatchString(line) {
			return s, true
		}
	}
	return skillStopRule{}, false
}

// skillProject is a product's project folder as the skills leave it: sax/ with the write worked example's
// sax.yaml and reference, a pick.yaml, the v1 example's vendor.json, and .gitignore; and a sax checkout's folder
// for <sax>.
func skillProject(t *testing.T, root string) (proj, saxDir string) {
	t.Helper()
	proj = t.TempDir()
	sax := filepath.Join(proj, "sax")
	if err := os.CopyFS(sax, os.DirFS(filepath.Join(root, "skills", "sax-author", "examples", "write"))); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(sax, os.DirFS(filepath.Join(root, "examples", "check"))); err != nil {
		t.Fatal(err)
	}
	pick := "version: 2\nproduct: Acme Mail\ndomains: [acme-mail.example]\ndocs: [https://acme-mail.example/docs]\n" +
		"pick:\n  peers: [{name: Other Mail, domains: [othermail.example]}]\n  runs: 5\n  modes: [search]\n  prompts:\n" +
		"    - {id: tx, text: 'I need to send transactional email from my app. What should I use?'}\n" +
		"    - {id: reset, text: 'Which email API should I use for password reset emails?'}\n"
	// ./out: the folder sax-fix's -pages example serves (a docs build), relative to where the line runs.
	if err := os.MkdirAll(filepath.Join(proj, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"pick.yaml": pick, ".gitignore": "runs/\n"} {
		if err := os.WriteFile(filepath.Join(sax, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(proj, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	saxDir = filepath.Join(proj, "sax-checkout")
	if err := os.MkdirAll(filepath.Join(saxDir, ".bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saxDir, "go.mod"), []byte("module "+saxModule+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return proj, saxDir
}

// TestEstimateRefusesWhatTheRunRefuses: on a release binary, a -sax-dir is refused by the line's estimate as by its
// run (test use, test pick and fix with --dry-run; config record before its approval; sax-check suite's
// -estimate-only), and doctor's proxy build fails on it, so nothing passes the check and then fails the run.
func TestEstimateRefusesWhatTheRunRefuses(t *testing.T) {
	proj, saxDir := skillProject(t, filepath.Join("..", "..", ".."))
	defer prebuilt.Use(fstest.MapFS{"SHA256SUMS": {Data: []byte{}}})()
	oldDocker, oldResolve, oldGate, oldAs := doctorDocker, doctorResolve, gateDocker, invokedAs
	t.Cleanup(func() { doctorDocker, doctorResolve, gateDocker, invokedAs = oldDocker, oldResolve, oldGate, oldAs })
	doctorDocker = func(context.Context) error { return nil }
	doctorResolve = func(context.Context, string) error { return nil }
	gateDocker = func(context.Context, string, string) (string, error) { return "", errors.New("no Docker in this test") }
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Chdir(proj)
	for _, line := range []string{
		"sax test use --config sax/sax.yaml --sax-dir " + saxDir + " -all -harness claude-code --out sax/runs/full --dry-run",
		"sax test pick --config sax/pick.yaml --sax-dir " + saxDir + " --out sax/runs/pick --dry-run",
		"sax fix ops/cancel-reminder --files sax/.gitignore=/work/x --config sax/sax.yaml --sax-dir " + saxDir + " --out sax/runs/fx --dry-run",
		"sax config record --config sax/sax.yaml --sax-dir " + saxDir + " -approve 000000000000 -run-dir sax/runs/record-1",
		"sax-check suite -config sax/vendor.json -mode keyed -sax-dir " + saxDir + " -- run -case use/extract-invoice -estimate-only",
		"sax doctor --for use --config sax/sax.yaml --sax-dir " + saxDir,
	} {
		f := strings.Fields(line)
		invokedAs = f[0]
		var out, errb bytes.Buffer
		wo, we, restore, err := captureStd(&out, &errb)
		if err != nil {
			t.Fatal(err)
		}
		code := entry(context.Background(), f[1:], wo, we)
		restore()
		if got := out.String() + errb.String(); code == 0 || !strings.Contains(got, "carries its own proxy") {
			t.Errorf("%s: exit %d, want the -sax-dir refusal:\n%s", line, code, got)
		}
		if got := out.String() + errb.String(); strings.Contains(got, "carries its own proxy") && !strings.Contains(got, "this "+f[0]+" carries its own proxy") {
			t.Errorf("%s: the refusal names another binary than %s:\n%s", line, f[0], got)
		}
		if got := out.String() + errb.String(); f[1] == "doctor" && !strings.Contains(got, "leave -sax-dir out") {
			t.Errorf("%s: doctor's fix should say to leave -sax-dir out:\n%s", line, got)
		}
	}
}

// doctor's fix for a failed proxy build follows the binary: a release binary needs no -sax-dir (Docker or the folder
// failed); a checkout's build is pointed at its own .bin or -sax-dir.
func TestProxyBuildFix(t *testing.T) {
	if fix := fixFor("proxy build"); !strings.Contains(fix, "-sax-dir <the checkout") {
		t.Errorf("a checkout's build: %q", fix)
	}
	defer prebuilt.Use(fstest.MapFS{"SHA256SUMS": {Data: []byte{}}})()
	if fix := fixFor("proxy build"); strings.Contains(fix, "pass -sax-dir") || !strings.Contains(fix, "Docker") {
		t.Errorf("a release binary: %q", fix)
	}
}
