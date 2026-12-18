package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
)

// noPickConfig is examples/check/vendor.json without its pick block, in a temporary folder.
func noPickConfig(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "pick")
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "vendor.json")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A run that spends money without a pick block warns; -no-pick, -static-only, -report and a
// configured pick don't.
func TestPickWarning(t *testing.T) {
	without, err := LoadConfig(noPickConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	with, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		c    *Config
		o    options
		want bool
	}{
		{"keyless", without, options{}, true},
		{"keyed", without, options{keyed: true}, true},
		{"-max-usd 0", without, options{}, true},
		{"-no-pick", without, options{noPick: true}, false},
		{"-static-only", without, options{staticOnly: true}, false},
		{"-report", without, options{reportOnly: true}, false},
		{"pick configured", with, options{}, false},
	} {
		got := pickWarning(tc.c, tc.o)
		if (got != "") != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
		if tc.want && got != noPickWarning {
			t.Errorf("%s: text %q", tc.name, got)
		}
	}
	if !strings.HasPrefix(noPickWarning, "no pick in vendor.json: the Choose stage isn't measured") || !strings.Contains(noPickWarning, "-no-pick") {
		t.Errorf("text %q", noPickWarning)
	}
}

// -estimate-only prints the warning on stderr (stdout stays the estimate, -json valid JSON) and
// exits 0 as without it; -no-pick prints none.
func TestPickWarningEstimate(t *testing.T) {
	cfg := noPickConfig(t)
	for _, tc := range []struct {
		args []string
		warn bool
	}{
		{[]string{"-estimate-only"}, true},
		{[]string{"-estimate-only", "-json"}, true},
		{[]string{"-estimate-only", "-no-pick"}, false},
	} {
		var out, errb bytes.Buffer
		args := append([]string{"-config", cfg, "-harness", "claude-code"}, tc.args...)
		if code := run(context.Background(), args, &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d: %s", tc.args, code, errb.String())
		}
		if got := strings.Contains(errb.String(), "warning: "+noPickWarning); got != tc.warn {
			t.Errorf("%v: warning %v: %s", tc.args, got, errb.String())
		}
		if strings.Contains(out.String(), "no pick") {
			t.Errorf("%v: the warning on stdout: %s", tc.args, out.String())
		}
		if slices.Contains(tc.args, "-json") && !json.Valid(out.Bytes()) {
			t.Errorf("-json: not JSON: %s", out.String())
		}
	}
	// A configured pick: no warning.
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-harness", "claude-code", "-estimate-only"}, &bytes.Buffer{}, &errb); code != 0 || strings.Contains(errb.String(), "no pick") {
		t.Errorf("pick configured: exit %d: %s", code, errb.String())
	}
}

// -no-pick reads as skipped on purpose, whether or not pick is configured; without -no-pick a
// missing pick stays not configured, under -static-only too.
func TestNoPickReason(t *testing.T) {
	pickIDs := []string{checkcatalog.PickShare, checkcatalog.OutdatedAdvice}
	for _, tc := range []struct {
		name, cfg string
		args      []string
		want      string
	}{
		{"no pick, -no-pick", noPickConfig(t), []string{"-no-pick"}, resNotRun + " (" + noPickReason + ")"},
		{"pick, -no-pick", examplePath, []string{"-no-pick"}, resNotRun + " (" + noPickReason + ")"},
		{"no pick, -static-only", noPickConfig(t), []string{"-static-only"}, resNotConfigured + " (no pick in vendor.json)"},
	} {
		dir := t.TempDir()
		if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		args := append([]string{"-config", tc.cfg, "-run-dir", dir, "-report", "-json"}, tc.args...)
		if code := run(context.Background(), args, &out, &errb); code != 0 {
			t.Fatalf("%s: exit %d: %s", tc.name, code, errb.String())
		}
		var rep Report
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		for _, id := range pickIDs {
			if got := cheque(checkOf(t, &rep, id)); got != tc.want {
				t.Errorf("%s: %s: %s", tc.name, id, got)
			}
		}
		if strings.Contains(strings.Join(rep.Warnings, " "), "no pick in vendor.json") {
			t.Errorf("%s: warned: %q", tc.name, rep.Warnings)
		}
	}
}

// Ran lists what ran in a fixed order: the probe, each mode's tasks (incomplete runs count), the
// pick study.
func TestRan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(b *builder)
		want  []string
	}{
		{"probe only", func(b *builder) {}, []string{"probe"}},
		{"modes out of order, pick", func(b *builder) {
			b.runs = append(b.runs, run3("a", "codex", "t", Pack{Mode: modeAccountless}), run3("b", "codex", "t", Pack{Mode: modeKeyed}))
			b.incomplete = append(b.incomplete, run3("c", "codex", "t", Pack{Mode: modeKeyless}))
			b.rep.PickRuns = 2
		}, []string{"probe", "keyless tasks", "keyed tasks", "accountless tasks", "pick"}},
		{"pick only", func(b *builder) { b.rep.PickRuns = 1 }, []string{"probe", "pick"}},
		{"keyed tasks", func(b *builder) {
			b.runs = append(b.runs, run3("a", "codex", "t", Pack{Mode: modeKeyed}))
		}, []string{"probe", "keyed tasks"}},
	} {
		b := newBuilder(crawlkit(t), modeKeyless)
		b.addProbe(&probe.Report{}, "probe.json")
		tc.build(b)
		if got := b.finish().Ran; !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// No probe added: nothing listed.
	if got := newBuilder(crawlkit(t), modeKeyless).finish().Ran; len(got) != 0 {
		t.Errorf("no probe: %q", got)
	}
}

// The title lists what ran; a report without Ran (one from before it) shows its mode.
func TestTitleListsWhatRan(t *testing.T) {
	for _, tc := range []struct {
		rep   Report
		plain bool
		want  string
	}{
		{Report{Product: "Acme", Mode: modeKeyless, Date: "2026-12-07", Ran: []string{"probe", "keyless tasks", "pick"}}, false, "sax check — Acme (probe + keyless tasks + pick) · 2026-12-07"},
		{Report{Product: "Acme", Mode: modeKeyed, Date: "2026-12-07", Ran: []string{"probe", "keyed tasks"}}, true, "sax check - Acme (probe + keyed tasks) | 2026-12-07"},
		{Report{Product: "Acme", Mode: modeKeyless, Date: "2026-12-07"}, false, "sax check — Acme (keyless) · 2026-12-07"},
		{Report{Product: "Acme", Mode: modeKeyless, Date: "2026-12-07", Ran: []string{"probe\nforged"}}, false, `sax check — Acme (probe\nforged) · 2026-12-07`},
	} {
		var b bytes.Buffer
		if err := writeReport(&b, &tc.rep, tc.plain, false); err != nil {
			t.Fatal(err)
		}
		if first, _, _ := strings.Cut(b.String(), "\n"); first != tc.want {
			t.Errorf("title %q, want %q", first, tc.want)
		}
	}
}
