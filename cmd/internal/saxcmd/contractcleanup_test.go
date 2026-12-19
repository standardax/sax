package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/refusal"
)

// declinedRec is the spend question a person on a terminal answered no to, as the cost check
// records it.
var declinedRec = func() refusal.Record {
	r := spendRec
	// Asked on a terminal: the notice is the question the person answered no to.
	r.Notice, r.Declined = "the estimate, about $4.76, is over -max-usd $2.00: start anyway? [y/N] ", true
	return r
}()

// runModes runs line through entry in each mode (setup before each) and compares with
// testdata/contract/<name><suffix>: stdout, or when stdout is empty (a failure before any data:
// sax.error.v1 and its text are on stderr), stderr.
func runModes(t *testing.T, name string, line []string, wantExit int, folder func(t *testing.T), setup func(t *testing.T)) {
	t.Helper()
	for _, m := range contractModes {
		t.Run(name+m.suffix, func(t *testing.T) {
			folder(t)
			fixedClock(t)
			setup(t)
			var out, errb bytes.Buffer
			args := append(append(append([]string{}, m.pre...), line...), m.post...)
			if code := entry(context.Background(), args, &out, &errb); code != wantExit {
				t.Fatalf("exit %d, want %d; stdout %s; stderr %s", code, wantExit, out.String(), errb.String())
			}
			got := out.String()
			if out.Len() == 0 {
				got = errb.String() // a failure before any data: on stderr, stdout empty
			}
			if m.suffix == ".json" {
				if out.Len() != 0 && errb.Len() != 0 {
					t.Errorf("--format json wrote stdout and stderr: %q", errb.String())
				}
				if env := oneObject(t, got); env.Exit != wantExit || env.OK != (wantExit == 0) {
					t.Errorf("envelope exit %d ok %v", env.Exit, env.OK)
				}
			}
			got = versionRE.ReplaceAllString(got, `"sax_version": "(masked)"`)
			compareContractGolden(t, filepath.Join(contractDir, name+m.suffix), got)
		})
	}
}

// TestDeclinedSpend: a person at a terminal who answers no to the spend question gets a plain
// "not run": R-CAP, exit 3, no approval; next is the line with a cap of theirs and its plan.
func TestDeclinedSpend(t *testing.T) {
	runModes(t, "declined-spend", []string{"test", "use", "--max-usd", "2"}, 3, inConfigFolder, func(t *testing.T) {
		consentStub(t, 3, "", declinedRec.Notice+"n\n", &declinedRec)
	})
	t.Run("no approval", func(t *testing.T) {
		inConfigFolder(t)
		consentStub(t, 3, "", declinedRec.Notice, &declinedRec)
		var out, errb bytes.Buffer
		entry(context.Background(), []string{"test", "use", "--max-usd", "2"}, &out, &errb)
		if out.Len() != 0 || strings.Contains(errb.String(), "approval") || strings.Contains(errb.String(), "answer with") || !strings.Contains(errb.String(), "R-CAP") {
			t.Errorf("stdout %q\nstderr %s", out.String(), errb.String())
		}
	})
	// The reader rule holds for a declined record too: only exit 3 counts.
	for _, code := range []int{0, 2} {
		inConfigFolder(t)
		consentStub(t, code, "LEGACY\n", "said\n", &declinedRec)
		var out, errb bytes.Buffer
		if got := entry(context.Background(), []string{"test", "use"}, &out, &errb); got != code || out.String() != "LEGACY\n" {
			t.Errorf("declined, exit %d: got exit %d, stdout %q", code, got, out.String())
		}
	}
	// A new form without a builder of its own (sax config record) prints what it printed, exit 3.
	inConfigFolder(t)
	consentStub(t, 3, "OWN OUTPUT\n", "", &declinedRec)
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"config", "record"}, &out, &errb); code != 3 || out.String() != "OWN OUTPUT\n" {
		t.Errorf("config record: exit %d, stdout %q", code, out.String())
	}
}

// The cost check records Declined only when it asked a person and they answered no.
func TestDeclinedRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refusal.json")
	t.Setenv(refusal.EnvVar, path)
	_ = measure.CostCheck{MaxUSD: 2, Capped: true}.Allow(io.Discard, 4.76, false)
	if rec, _, _ := refusal.Read(path); rec.Declined {
		t.Errorf("not asked, recorded declined: %+v", rec)
	}
	_ = measure.CostCheck{MaxUSD: 2, Capped: true, Confirm: func(string) bool { return false }}.Allow(io.Discard, 4.76, false)
	if rec, _, _ := refusal.Read(path); !rec.Declined || rec.Kind != refusal.KindSpend {
		t.Errorf("asked and declined: %+v", rec)
	}
	_ = measure.CostCheck{MaxUSD: 0, Capped: true, Confirm: func(string) bool { return false }}.Allow(io.Discard, 4.76, false)
	if rec, _, _ := refusal.Read(path); rec.Declined || rec.Kind != refusal.KindCap {
		t.Errorf("-max-usd 0: %+v", rec)
	}
	bad := capRec
	bad.Declined = true
	if bad.Check() == nil {
		t.Error("a declined cap record passed Check")
	}
}

// bareStub stands in for a config's bare sax test: find's check writes the fixture probe.json (or
// none) and exits findCode; use writes rec and exits useCode.
func bareStub(t *testing.T, findCode int, probe bool, useCode int, rec *refusal.Record) {
	t.Helper()
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		if o.Handler == opCheck {
			if probe {
				dir := argValue(o.Args, "run-dir")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "probe.json"), contractFixture(t, "probe.json"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if findCode != 0 {
				fmt.Fprintln(stderr, "sax: couldn't reach the network: dial tcp: lookup acme-mail.example: no such host")
			}
			return findCode
		}
		fmt.Fprint(stderr, rec.Notice)
		measure.WriteRefusal(*rec)
		return useCode
	}
}

// TestBareTestStopped: a config's bare sax test whose use stopped for a refusal keeps find's
// stage and checks, says when find failed, and still shows use's approval (exit 2), the decline
// (exit 3) or the hard cap (exit 3).
func TestBareTestStopped(t *testing.T) {
	line := []string{"test", "--out", "runs/q", "--max-usd", "2"}
	runModes(t, "test-stopped-approval", line, 2, inSuiteFolder, func(t *testing.T) { bareStub(t, 1, true, 3, &spendRec) })
	runModes(t, "test-stopped-declined", line, 3, inSuiteFolder, func(t *testing.T) { bareStub(t, 0, true, 3, &declinedRec) })
	runModes(t, "test-stopped-cap", []string{"test", "--out", "runs/q", "--max-usd", "0"}, 3, inSuiteFolder, func(t *testing.T) { bareStub(t, 0, true, 3, &capRec) })
	t.Run("find wrote no probe.json", func(t *testing.T) {
		inSuiteFolder(t)
		bareStub(t, 1, false, 3, &spendRec)
		var out, errb bytes.Buffer
		if code := entry(context.Background(), append([]string{"--format", "json"}, line...), &out, &errb); code != 2 {
			t.Fatalf("exit %d: %s %s", code, out.String(), errb.String())
		}
		env := oneObject(t, out.String())
		if env.Data.Approval == nil || len(env.Data.Header.Stages) != 0 || !notTestedHas(env.Data.NotTested, "find") ||
			!strings.Contains(strings.Join(env.Warnings, "\n"), "find failed (exit 1) before it wrote probe.json") {
			t.Errorf("%s", out.String())
		}
	})
}

// buildRE is sax.version.v1's build, and versionLineRE the text line: masked in goldens.
var (
	buildRE       = regexp.MustCompile(`"(version|commit)": "[^"]*"`)
	versionLineRE = regexp.MustCompile(`^sax \S+ \(commit \S+\)\n$`)
)

// TestVersionCommand: sax version prints -version's one line, and with --format json
// sax.version.v1; anything else on its line is refused (U-ARGS, U-FLAG; sax.error.v1 in JSON).
func TestVersionCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"version"}, &out, &errb); code != 0 || !versionLineRE.MatchString(out.String()) || errb.Len() != 0 {
		t.Fatalf("text: exit %d %q %q", code, out.String(), errb.String())
	}
	var dash bytes.Buffer
	entry(context.Background(), []string{"-version"}, &dash, &errb)
	if dash.String() != out.String() {
		t.Errorf("sax version %q, sax -version %q", out.String(), dash.String())
	}
	for _, line := range [][]string{{"version", "--format", "json"}, {"--format", "json", "version"}, {"version", "--format=json", "--non-interactive"}} {
		out.Reset()
		errb.Reset()
		if code := entry(context.Background(), line, &out, &errb); code != 0 || errb.Len() != 0 {
			t.Fatalf("%v: exit %d %q", line, code, errb.String())
		}
		env := oneObject(t, out.String())
		if env.Schema != clicontract.SchemaVersion || env.Data.Build == nil || env.Data.Build.Version != env.SaxVersion || env.Command != "sax version" {
			t.Errorf("%v: %s", line, out.String())
		}
		got := buildRE.ReplaceAllString(versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`), `"$1": "(masked)"`)
		compareContractGolden(t, filepath.Join(contractDir, "version.json"), got)
	}
	for arg, code := range map[string]string{"extra": "U-ARGS", "-v": "U-FLAG", "--quick": "U-FLAG", "--fail-on": "U-FLAG"} {
		out.Reset()
		errb.Reset()
		if got := entry(context.Background(), []string{"--format", "json", "version", arg}, &out, &errb); got != 2 || out.Len() != 0 {
			t.Errorf("%s: exit %d stdout %q", arg, got, out.String())
			continue
		}
		if env := oneObject(t, errb.String()); env.Schema != clicontract.SchemaError || env.Error.Code != code {
			t.Errorf("%s: %s", arg, errb.String())
		}
	}
	out.Reset()
	if code := entry(context.Background(), []string{"version", "-h"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "sax version") {
		t.Errorf("version -h: exit %d %q", code, out.String())
	}
}

// The default check's usage line names the commands for a stray word run as sax; run as
// sax-check, or with an old form's flags, it is as it was.
func TestUsageLineNamesBinary(t *testing.T) {
	inConfigFolder(t)
	t.Cleanup(func() { invokedAs = "sax" })
	oldLine := "usage: sax-check -config vendor.json [flags]; -h lists them; sax-check help lists the commands\n"
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"sax", []string{"stray"}, "usage: sax <command> [flags]; sax help lists the commands\n"},
		{"sax", []string{"-config", "x.json", "stray"}, oldLine},
		{"sax", []string{"-n", "3"}, oldLine},
		{oldName, []string{"stray"}, oldLine},
	} {
		invokedAs = c.name
		var out, errb bytes.Buffer
		_, code, _ := parseOptions(c.args, &out, &errb)
		if code != 2 || errb.String() != c.want {
			t.Errorf("as %s %v: exit %d %q", c.name, c.args, code, errb.String())
		}
	}
}

// sax-check has no sax version: its line, text and JSON, its help and its command tree read as
// they did before.
func TestSaxCheckVersionUnchanged(t *testing.T) {
	inConfigFolder(t)
	invokedAs = oldName
	t.Cleanup(func() { invokedAs = "sax" })
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"version"}, &out, &errb); code != 2 || out.Len() != 0 ||
		!strings.Contains(errb.String(), "usage: sax-check -config vendor.json") {
		t.Errorf("sax-check version: exit %d %q %q", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	entry(context.Background(), []string{"--format", "json", "version"}, &out, &errb)
	if strings.Contains(out.String()+errb.String(), clicontract.SchemaVersion) {
		t.Errorf("sax-check --format json version: %q", out.String())
	}
	out.Reset()
	entry(context.Background(), []string{"help"}, &out, &errb)
	if strings.Contains(out.String(), "version") || !strings.Contains(out.String(), "More: auth  config  help <command|topic>") {
		t.Errorf("sax-check help: %q", out.String())
	}
	invokedAs = "sax"
	out.Reset()
	entry(context.Background(), []string{"help"}, &out, &errb)
	if !strings.Contains(out.String(), "More: auth  config  version  help <command|topic>") {
		t.Errorf("sax help: %q", out.String())
	}
}

// TestDoctorCleanup: sax doctor shows sax's name in a detail the engine wrote under its old name
// (the row and the error), and with no check that applies (--for find with a config) says so
// instead of its earlier output.
func TestDoctorCleanup(t *testing.T) {
	keys := func() string {
		checks := []doctorCheck{
			{Stages: []string{"use"}, Name: "proxy build", Status: "fail", Detail: "couldn't build sax's proxy, which every run needs: this sax-check was built from a checkout: pass -sax-dir <the checkout's module folder> so its proxy can be built", Fix: "pass -sax-dir <a sax checkout>, or use a release binary, which carries its proxy"},
			{Stages: []string{"use"}, Name: "harness keys", Status: "fail", Detail: "sax-check: no default harness has its key: set ANTHROPIC_API_KEY (claude-code), or pass -harness to choose harnesses", Fix: "export the key of at least one agent"},
		}
		b, _ := json.Marshal(map[string]any{"ok": false, "for": []string{"use"}, "config": "vendor.json", "checks": checks})
		return string(b) + "\n"
	}()
	runGolden(t, "doctor-old-name", []string{"doctor", "--for", "use"}, 1, func(t *testing.T) { consentStub(t, 1, keys, "", nil) })
	find := `{"checks":null,"config":"vendor.json","for":["find"],"ok":true}` + "\n"
	runGolden(t, "doctor-for-find", []string{"doctor", "--for", "find"}, 0, func(t *testing.T) { consentStub(t, 0, find, "", nil) })
	t.Run("sax-check doctor keeps the old name", func(t *testing.T) {
		inConfigFolder(t)
		invokedAs = oldName
		t.Cleanup(func() { invokedAs = "sax" })
		consentStub(t, 1, keys, "", nil)
		var out, errb bytes.Buffer
		if entry(context.Background(), []string{"doctor", "--format", "json"}, &out, &errb); out.String() != keys {
			t.Errorf("%q", out.String())
		}
	})
}
