package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
)

// The agent's environment holds no harness's key variable, nor the run's harness key, unless its
// harness reads its key only from there (KeyInEnv): then the run notes it. A harness that reads
// it from its own configuration finds it in the agent's home after the workspace is seeded.
func TestHarnessKeyOutOfAgentEnv(t *testing.T) {
	const ph = "sk-ph-0123456789abcdefABCDEF"
	for _, d := range harnessapi.All() {
		if !d.Agent || d.ToolsOnly {
			continue
		}
		t.Run(d.Name, func(t *testing.T) {
			model := d.Defaults.Model
			if d.Providers != nil {
				model = "openrouter/qwen/qwen3-coder-next"
			}
			r := &run{spec: Spec{Harness: d.Name, Model: model}, h: lookupHarness(d.Name), rec: &rec.Record{}, given: map[string]bool{},
				runDir: t.TempDir()}
			r.store.harness = &credRun{ph: map[string]string{"api_key": ph}}
			env, _, err := r.agentEnv()
			if err != nil {
				t.Fatal(err)
			}
			keyVar, _ := r.h.Key(model, "")
			for k, v := range env {
				inEnv := slices.Contains(harnessapi.KeyVars(), k) || strings.Contains(v, ph)
				if inEnv && (d.KeyInEnv == "" || k != keyVar) {
					t.Errorf("the agent's environment has %s", k)
				}
			}
			if d.KeyInEnv != "" && (env[keyVar] != ph || !slices.Contains(r.notes, d.KeyInEnv)) {
				t.Errorf("%s reads its key only from %s: env %q, notes %q", d.Name, keyVar, env[keyVar], r.notes)
			}
			if d.KeyInEnv == "" && len(r.notes) > 0 {
				t.Errorf("notes %q", r.notes)
			}
			if err := r.seedWorkspace(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := r.writeHarnessKey(); err != nil {
				t.Fatal(err)
			}
			found := false
			filepath.WalkDir(filepath.Join(r.runDir, "home"), func(p string, e os.DirEntry, err error) error {
				if err == nil && !e.IsDir() {
					b, _ := os.ReadFile(p)
					if strings.Contains(string(b), ph) {
						found = true
						if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
							t.Errorf("%s holds the key with mode %o", p, st.Mode().Perm())
						}
					}
				}
				return nil
			})
			if found != (d.WriteKey != nil) {
				t.Errorf("key in the home: %v, WriteKey: %v", found, d.WriteKey != nil)
			}
		})
	}
	// A reference run has no harness key: nothing is written, nothing noted.
	r := &run{spec: Spec{Harness: "agy", Reference: true}, h: lookupHarness("agy"), rec: &rec.Record{}, given: map[string]bool{}, runDir: t.TempDir()}
	if env, _, err := r.agentEnv(); err != nil || env["GEMINI_API_KEY"] != "" || len(r.notes) > 0 {
		t.Errorf("a reference run: env %v, notes %q, %v", env, r.notes, err)
	}
}
