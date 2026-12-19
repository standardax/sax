package saxcmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/standardax/sax/internal/authoring"
)

// TestSkillExamplesPassConfigCheck: every worked example folder the sax-author skill points at
// (skills/sax-author/examples/<shape>/) passes config check with no finding at all, as the skill says it does,
// and the build example works as its case says: its lockfile matches its package.json (npm ci, the case's prepare,
// needs that), its starter answers the exercise's ready and signup requests, and its reference applies to it and
// parses. internal/authoring's TestSkillExamples keeps the folders the same as what it generates; this keeps them right.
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
	starter := filepath.Join(root, "build", "repo", "taskly")
	checkLockfile(t, starter)
	patch, _ := filepath.Abs(filepath.Join(root, "build", "reference", "verify-signup", "app.patch"))
	if _, err := os.Stat(patch); err != nil {
		t.Fatalf("the build example's reference: %v", err)
	}
	work := t.TempDir()
	if err := os.CopyFS(work, os.DirFS(starter)); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("node"); err == nil {
		checkStarterServes(t, work)
	} else {
		t.Log("no node: the starter isn't run")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git: the patch isn't checked against its starter")
	}
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v in a copy of repo/taskly: %v\n%s", name, args, err, out)
		}
	}
	run("git", "apply", "--check", patch)
	run("git", "apply", patch)
	if _, err := exec.LookPath("node"); err == nil {
		run("node", "--check", filepath.Join("src", "signup.js"))
	}
}

// checkLockfile: the starter's package-lock.json describes its package.json (name, version and every dependency
// field), so the case's npm ci doesn't refuse it.
func checkLockfile(t *testing.T, dir string) {
	t.Helper()
	var pkg map[string]any
	var lock struct {
		Name     string                    `json:"name"`
		Version  string                    `json:"version"`
		Packages map[string]map[string]any `json:"packages"`
	}
	for name, v := range map[string]any{"package.json": &pkg, "package-lock.json": &lock} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	root := lock.Packages[""]
	if root == nil || lock.Name != pkg["name"] || lock.Version != pkg["version"] {
		t.Fatalf("package-lock.json doesn't describe package.json: %v %v", lock.Name, lock.Version)
	}
	for _, k := range []string{"name", "version", "dependencies", "devDependencies", "optionalDependencies", "engines"} {
		if !reflect.DeepEqual(pkg[k], root[k]) {
			t.Errorf("package-lock.json's %s is %v, package.json's %v", k, root[k], pkg[k])
		}
	}
	if len(lock.Packages) != 1 {
		t.Errorf("package-lock.json locks %d packages: the starter has no dependencies", len(lock.Packages)-1)
	}
}

// checkStarterServes starts the starter on a free port and makes the exercise's requests: GET /health answers
// 200, and a signup with an address answers 201.
func checkStarterServes(t *testing.T, dir string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cmd := exec.Command("node", filepath.Join("src", "server.js"))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), fmt.Sprintf("PORT=%d", port))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	var resp *http.Response
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if resp, err = http.Get(base + "/health"); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("the starter never answered /health: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("GET /health: %d, want 200", resp.StatusCode)
	}
	resp, err = http.Post(base+"/signup", "application/json", bytes.NewBufferString(`{"email": "new+token@test.acme-mail.example"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Errorf("POST /signup: %d, want 201", resp.StatusCode)
	}
}
