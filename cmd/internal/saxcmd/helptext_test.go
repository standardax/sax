package saxcmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestConfigCommandsHelp: -h on every command sax config -h lists exits 0 and prints that command's usage or
// flags, in a folder with no config and with one (plan, samples and record had no help: they aren't
// internal/cli's commands).
func TestConfigCommandsHelp(t *testing.T) {
	m := regexp.MustCompile(`usage: sax config ([a-z|-]+) `).FindStringSubmatch(configUsage)
	if m == nil {
		t.Fatal("configUsage lists no commands")
	}
	cmds := strings.Split(m[1], "|")
	for _, withConfig := range []bool{false, true} {
		for _, c := range cmds {
			name := c
			if withConfig {
				name += "/config"
			}
			t.Run(name, func(t *testing.T) {
				if withConfig {
					readExampleAt(t, ".")
				} else {
					t.Chdir(t.TempDir())
				}
				code, out := processOutput(t, func(o, e *bytes.Buffer) int {
					return entry(context.Background(), []string{"config", c, "-h"}, o, e)
				})
				if code != 0 {
					t.Fatalf("exit %d:\n%s", code, out)
				}
				if strings.Contains(out, "unknown command") || !strings.Contains(out, "\n  -") && !strings.Contains(out, "usage") {
					t.Errorf("no help for %s:\n%s", c, out)
				}
			})
		}
	}
	for _, c := range []string{"plan", "samples", "record"} {
		var out bytes.Buffer
		if !casesHelp(c, &out) || !strings.Contains(out.String(), "usage: sax config "+c) || !strings.Contains(out.String(), "-config") {
			t.Errorf("casesHelp(%s): %s", c, out.String())
		}
	}
}

// TestDoctorNoConfigNoPickStudy: with no config, doctor names no missing pick study (there's no config to
// miss one); the config row says the config's checks were skipped.
func TestDoctorNoConfigNoPickStudy(t *testing.T) {
	old := doctorDocker
	doctorDocker = func(context.Context) error { return errors.New("no Docker here") }
	t.Cleanup(func() { doctorDocker = old })
	t.Chdir(t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	var out, errb bytes.Buffer
	if code := runDoctorCmd(context.Background(), []string{"-for", "pick"}, &out, &errb); code == 0 {
		t.Errorf("exit 0 with no Docker and no classifier key:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "classifier key") {
		t.Errorf("the classifier's key isn't checked:\n%s", out.String())
	}
	if strings.Contains(out.String(), " pick study:") {
		t.Errorf("pick study checked with no config:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "no config here") {
		t.Errorf("no config row:\n%s%s", out.String(), errb.String())
	}
}

// TestReportNeedsAFolder: sax report with no folder says it needs a run folder (never a config), lists the
// run folders sax named in this one, newest first, and keeps its help.
func TestReportNeedsAFolder(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	run := func(line ...string) (int, string) {
		var out, errb bytes.Buffer
		code := entry(context.Background(), line, &out, &errb)
		return code, out.String() + errb.String()
	}
	for _, line := range [][]string{{"report"}, {"report", "--format", "json"}, {"report", "--config", "sax.yaml"}} {
		code, out := run(line...)
		if code != 2 || !strings.Contains(out, "sax report needs a run folder: sax report <folder>") || strings.Contains(out, "no config here") {
			t.Errorf("%q: exit %d\n%s", line, code, out)
		}
		if line[len(line)-1] == "json" && !strings.Contains(out, `"U-ARGS"`) {
			t.Errorf("json: %s", out)
		}
	}
	for _, d := range []string{"sax-use-20261201-100000", "sax-quick-20261202-100000", "sax-find-20261130-100000", "sax-use-20261203-100000", "notes"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, d, "probe.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sax-use-20261204-100000"), 0o755); err != nil { // empty: no run in it
		t.Fatal(err)
	}
	_, out := run("report")
	if want := "recent run folders here: sax-use-20261203-100000, sax-quick-20261202-100000, sax-use-20261201-100000"; !strings.Contains(out, want) {
		t.Errorf("got %s\nwant %s", out, want)
	}
	if code, out := run("report", "-h"); code != 0 || strings.Contains(out, "needs a run folder") {
		t.Errorf("help: exit %d\n%s", code, out)
	}
}
