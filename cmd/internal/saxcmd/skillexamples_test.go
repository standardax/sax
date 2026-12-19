package saxcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/authoring"
)

// TestSkillExamplesPassConfigCheck: every worked example folder the sax-author skill points at
// (skills/sax-author/examples/<shape>/) passes config check with no finding at all, as the skill says it does,
// and the build example's reference applies to its own starter app. internal/authoring's TestSkillExamples keeps the
// folders the same as what it generates; this keeps them right.
func TestSkillExamplesPassConfigCheck(t *testing.T) {
	root := filepath.Join("..", "..", "..", filepath.FromSlash(authoring.ExamplesDir))
	cfgs, err := filepath.Glob(filepath.Join(root, "*", "sax.yaml"))
	if err != nil || len(cfgs) < 3 {
		t.Fatalf("worked examples: %v (%v)", cfgs, err)
	}
	for _, cfg := range cfgs {
		if ds := checkDiagnostics(cfg); len(ds) > 0 {
			t.Errorf("%s: config check finds %v", cfg, ds)
		}
	}
	patch, _ := filepath.Abs(filepath.Join(root, "build", "reference", "verify-signup", "app.patch"))
	starter := filepath.Join(root, "build", "repo", "taskly")
	if _, err := os.Stat(patch); err != nil {
		t.Fatalf("the build example's reference: %v", err)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git: the patch isn't checked against its starter")
	}
	work := t.TempDir()
	if err := os.CopyFS(work, os.DirFS(starter)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "apply", "--check", patch)
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("the build example's app.patch doesn't apply to repo/taskly: %v\n%s", err, out)
	}
}
