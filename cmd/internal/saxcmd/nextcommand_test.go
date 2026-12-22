package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/refusal"
)

// readExampleAt copies the sax-author read example into dir/sub (sax.yaml and its reference folder), the
// layout the README uses (sax/sax.yaml), and chdirs to dir.
func readExampleAt(t *testing.T, sub string) string {
	t.Helper()
	src := filepath.Join("..", "..", "..", "skills", "sax-author", "examples", "read")
	src, err := filepath.Abs(src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, sub), os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "pages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pages", "index.html"), []byte("<p>docs</p>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	return dir
}

// shellSplit is line's words as sh splits them: spaces separate, a single-quoted part is literal
// ('\” is a quote inside one). Enough for the lines sax prints (shellWord's quoting).
func shellSplit(t *testing.T, line string) []string {
	t.Helper()
	var words []string
	var cur strings.Builder
	in, started := false, false
	for _, r := range line {
		switch {
		case r == '\'':
			in, started = !in, true
		case r == ' ' && !in:
			if started {
				words = append(words, cur.String())
				cur.Reset()
				started = false
			}
		case r == '\\' && !in:
			// only in '\'' (an escaped quote between two quoted parts): the next ' is literal
			t.Fatalf("unexpected backslash outside quotes in %q", line)
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if in {
		t.Fatalf("unterminated quote in %q", line)
	}
	if started {
		words = append(words, cur.String())
	}
	return words
}

// nextPlanOf runs line (sax's arguments) with --format json and returns its envelope, exit 0 required.
func nextPlanOf(t *testing.T, line []string) clicontract.Output {
	t.Helper()
	var out, errb bytes.Buffer
	if code := entry(context.Background(), append([]string{"--format", "json"}, line...), &out, &errb); code != 0 {
		t.Fatalf("%q: exit %d\nstdout %s\nstderr %s", line, code, out.String(), errb.String())
	}
	var o clicontract.Output
	if err := json.Unmarshal(out.Bytes(), &o); err != nil || o.Data == nil || o.Data.Plan == nil {
		t.Fatalf("%q: %v %s", line, err, out.String())
	}
	return o
}

// TestNextCommandRunsAsPrinted: a dry run's next command, with the cap swapped for --dry-run, runs from the
// same folder and plans the same, for a config named with a folder, an absolute path and a path with a space:
// the config's path and --quick are kept.
func TestNextCommandRunsAsPrinted(t *testing.T) {
	for _, sub := range []string{"sax", "my sax"} {
		for _, abs := range []bool{false, true} {
			for _, line := range [][]string{
				{"test", "use", "--full", "--harness", "claude-code"},
				{"test", "use", "--quick", "--harness", "claude-code"},
				{"fix", "ops/did-it-bounce", "--harness", "claude-code", "--pages", "https://docs.acme-mail.example=pages"},
			} {
				name := sub + "/" + strings.Join(line[:2], " ")
				if abs {
					name += "/abs"
				}
				t.Run(name, func(t *testing.T) {
					dir := readExampleAt(t, sub)
					cfg := filepath.Join(sub, "sax.yaml")
					if abs {
						cfg = filepath.Join(dir, cfg)
					}
					first := nextPlanOf(t, append(append([]string{}, line...), "--config", cfg, "--dry-run"))
					if len(first.Next) == 0 {
						t.Fatal("no next command")
					}
					next := first.Next[0].Command
					if !strings.HasSuffix(next, " "+clicontract.CapFlag) {
						t.Fatalf("next %q doesn't end with the cap", next)
					}
					words := shellSplit(t, strings.TrimSuffix(next, " "+clicontract.CapFlag)+" --dry-run")
					if words[0] != "sax" {
						t.Fatalf("next %q", next)
					}
					if !strings.Contains(strings.Join(words, "\x00"), "--config\x00"+cfg) {
						t.Errorf("next %q doesn't name the config %q", next, cfg)
					}
					if line[2] == "--quick" && !strings.Contains(next, "--quick") {
						t.Errorf("next %q lost --quick", next)
					}
					again := nextPlanOf(t, words[1:])
					a, _ := json.Marshal(first.Data.Plan)
					b, _ := json.Marshal(again.Data.Plan)
					if !bytes.Equal(a, b) {
						t.Errorf("the next command plans differently:\n%s\n%s", a, b)
					}
					if again.Data.Header.Subject != first.Data.Header.Subject {
						t.Errorf("subject %q, then %q", first.Data.Header.Subject, again.Data.Header.Subject)
					}
					if !strings.Contains(first.Command, cfg) && !strings.Contains(first.Command, shellWord(cfg)) {
						t.Errorf("command %q doesn't record the config's path", first.Command)
					}
				})
			}
		}
	}
}

// TestFixedNextCommandsNameTheConfig: the fixed next commands of doctor, validate and an approval name the
// line's config; with none named they're as before.
func TestFixedNextCommandsNameTheConfig(t *testing.T) {
	shown := []string{"doctor", "--config", "my sax/sax.yaml"}
	for cmd, want := range map[string]string{
		"sax validate":        "sax validate --config 'my sax/sax.yaml'",
		"sax validate --live": "sax validate --live --config 'my sax/sax.yaml'",
		"sax config pin":      "sax config pin --config 'my sax/sax.yaml'",
		"sax config record":   "sax config record --config 'my sax/sax.yaml'",
		"start Docker":        "start Docker",
		"sax help config":     "sax help config",
	} {
		if got := withConfig(cmd, shown); got != want {
			t.Errorf("withConfig(%q) = %q, want %q", cmd, got, want)
		}
		if got := withConfig(cmd, []string{"doctor"}); got != cmd {
			t.Errorf("withConfig(%q) with no config = %q", cmd, got)
		}
	}

	t.Run("doctor", func(t *testing.T) {
		readExampleAt(t, "sax")
		consentStub(t, 0, doctorJSON(false), "", nil)
		var out, errb bytes.Buffer
		entry(context.Background(), []string{"--format", "json", "doctor", "--config", "sax/sax.yaml"}, &out, &errb)
		var o clicontract.Output
		if err := json.Unmarshal(out.Bytes(), &o); err != nil {
			t.Fatalf("%v %s %s", err, out.String(), errb.String())
		}
		var got []string
		for _, n := range o.Next {
			got = append(got, n.Command)
		}
		if strings.Join(got, "|") != "sax config pin --config sax/sax.yaml|sax validate --config sax/sax.yaml" {
			t.Errorf("doctor's next: %q", got)
		}
	})

	t.Run("validate", func(t *testing.T) {
		readExampleAt(t, "sax")
		var out, errb bytes.Buffer
		entry(context.Background(), []string{"--format", "json", "validate", "--config", "sax/sax.yaml"}, &out, &errb)
		var o clicontract.Output
		if err := json.Unmarshal(out.Bytes(), &o); err != nil {
			t.Fatalf("%v %s %s", err, out.String(), errb.String())
		}
		if len(o.Next) == 0 || !strings.HasSuffix(o.Next[0].Command, " --config sax/sax.yaml") {
			t.Errorf("validate's next: %+v", o.Next)
		}
	})

	t.Run("approval", func(t *testing.T) {
		line := contractLine{shown: []string{"config", "record", "--config", "sax/sax.yaml"}}
		rec := refusal.Record{Kind: refusal.KindApprovalCode}
		for _, n := range approvalNext(line, &rec) {
			if !strings.HasSuffix(n.Command, " --config sax/sax.yaml") {
				t.Errorf("approval's next %q", n.Command)
			}
		}
	})
}

// TestDeprecationNoteShortensConfig: a deprecation note still names a config by its base name; it's never run.
func TestDeprecationNoteShortensConfig(t *testing.T) {
	note := deprecationNote([]string{"experience", "run", "-config", "/a/b/sax.yaml"}, []string{"test", "use", "-config", "/a/b/sax.yaml"})
	if strings.Contains(note, "/a/b") || !strings.Contains(note, "-config sax.yaml") {
		t.Errorf("note %q", note)
	}
}

// TestLineArgsQuickBeforeSeparator: --quick goes before a "--", where the global flags are read.
func TestLineArgsQuickBeforeSeparator(t *testing.T) {
	l := contractLine{shown: []string{"test", "use", "--", "x"}, quick: true}
	if got := strings.Join(l.args(), " "); got != "test use --quick -- x" {
		t.Errorf("args %q", got)
	}
	l = contractLine{shown: []string{"test", "use"}, quick: true}
	if got := strings.Join(l.args(), " "); got != "test use --quick" {
		t.Errorf("args %q", got)
	}
}

// TestPrintedLinesHideAPastedConfig: a key or a URL's credentials pasted as --config is never printed, in the
// envelope's command, a next command (configFlag) or a deprecation note; and every word of a line to run is
// shell-quoted, so the shell expands nothing in it.
func TestPrintedLinesHideAPastedConfig(t *testing.T) {
	for _, v := range []string{"sk_test_" + "PASTEDKEYVALUE1234567890", "https://admin:hunter2@acme.example/sax.yaml"} {
		shown := []string{"test", "use", "--config", v}
		for _, got := range []string{
			shownLine(shown), configFlag(shown), withConfig("sax validate", shown),
			shownLine([]string{"test", "use", "--config=" + v}),
			deprecationNote([]string{"experience", "run", "-config", v}, shown),
		} {
			if strings.Contains(got, "PASTEDKEYVALUE") || strings.Contains(got, "hunter2") {
				t.Errorf("%q printed as %q", v, got)
			}
		}
	}
	for _, l := range [][]string{
		{"test", "--harness-key-env", "--config", "PASTEDKEYVALUE1234567890abcdef"},
		{"test", "--api-token", "--config", "PASTEDKEYVALUE1234567890abcdef"},
	} {
		if got := shownLine(l) + configFlag(l) + withConfig("sax validate", l); strings.Contains(got, "PASTEDKEYVALUE") {
			t.Errorf("%q shown as %q", l, got)
		}
	}
	got := shownLineAs("sax", []string{"test", "use", "--out", "a$(id)", "--config", "it's/sax.yaml"})
	if want := `sax test use --out 'a$(id)' --config 'it'\''s/sax.yaml'`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
