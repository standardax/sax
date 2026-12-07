package sax

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeStaleConfig leaves a proxy config (a made-up real value in it) where a killed pick run would
// have, and returns its path.
func writeStaleConfig(t *testing.T, runDir string) string {
	t.Helper()
	dir := filepath.Join(runDir, "study", "prompt", "claude-code", "memory", "0", "proxy")
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "proxy.json")
	if err := os.WriteFile(f, []byte(`{"out_dir":"/out","credentials":[{"parts":{"k":{"real":"made-up-stale-0123456789"}}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// pick, fix and validate -live remove the stale proxy configs under -run-dir before they start, as
// run does (each noted on stderr: diagnostics, not the command's output).
func TestCommandsSweepStaleConfigs(t *testing.T) {
	s := NewSuite(Product{Name: "P"}, JudgeWith("openai-decisions", ""), Cases(Case{ID: "x"}))
	for name, cmd := range map[string]func(dir string, w *bytes.Buffer){
		"pick": func(dir string, w *bytes.Buffer) {
			runPicks(context.Background(), w, s.lower(), pickOptions{RunDir: dir, SuiteDir: t.TempDir()})
		},
		"fix": func(dir string, w *bytes.Buffer) {
			// Fix sweeps once it knows the case: an unknown one touches no folder.
			runFix(context.Background(), w, s.lower(), fixArgs{O: runOptions{RunDir: dir, Case: "x"}}, nil)
		},
		"validate -live": func(dir string, w *bytes.Buffer) {
			validateLiveV(context.Background(), w, s.lower(), runOptions{RunDir: dir, SuiteDir: t.TempDir()}, false)
		},
	} {
		dir := t.TempDir()
		f := writeStaleConfig(t, dir)
		var w bytes.Buffer
		cmd(dir, &w)
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s: the stale config stayed", name)
		}
		if strings.Contains(w.String(), "removed "+f) {
			t.Errorf("%s: the sweep's note went to the command's output: %s", name, w.String())
		}
	}
}
