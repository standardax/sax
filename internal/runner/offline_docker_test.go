//go:build docker

// go test -tags docker -run TestOfflineExecDocker ./internal/runner (needs the agent image, make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineExecDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s isn't built (make -C images)", image)
	}
	dir, r := offlineRun(t)
	os.WriteFile(filepath.Join(dir, "grading", "check.sh"), []byte(`#!/bin/sh
set -u
sax-grade "grading mounted" ok "$(cat /grading/check.sh | head -c 9)"
routes=$(tail -n +2 /proc/net/route | wc -l)
if [ "$routes" -eq 0 ]; then sax-grade "network off" ok; else sax-grade "network off" fail "$routes routes"; fi
if curl -sS --max-time 5 -o /dev/null https://example.com 2>/dev/null; then sax-grade "no egress" fail "curl reached example.com"; else sax-grade "no egress" ok; fi
if touch /grading/x 2>/dev/null; then sax-grade "grading read-only" fail; else sax-grade "grading read-only" ok; fi
echo scratch > /tmp/scratch && sax-grade "tmp writable" ok
echo changed > main.js && sax-grade "workspace writable" ok "$(pwd)"
cat
`), 0o755)
	off := NewOffline(context.Background(), OfflineConfig{RunDir: dir, Record: r, CaseID: "x/off", Image: image,
		WorkDir: "/work/app", SuiteDir: dir, Grading: "grading", ReferenceLib: "lib"})

	res := off.Exec(ExecSpec{Argv: []string{"sh", "/grading/check.sh"}, Stdin: "from stdin"})
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "from stdin") {
		t.Fatalf("exit %d stdout %q stderr %q note %q", res.ExitCode, res.Stdout, res.Stderr, res.Note)
	}
	for _, name := range []string{"grading mounted", "network off", "no egress", "grading read-only", "tmp writable", "workspace writable"} {
		if !checkOK(res.Checks, name) {
			t.Errorf("check %q: %+v", name, res.Checks)
		}
	}
	for _, ch := range res.Checks {
		if ch.Name == "workspace writable" && ch.Detail != "/work/app" {
			t.Errorf("working directory %q", ch.Detail)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "snap/work/app/main.js")); string(b) != "console.log(1)\n" {
		t.Fatalf("the snapshot changed: %q", b)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".exec-*")); len(m) != 0 {
		t.Fatalf("left behind: %v", m)
	}
	out, _ := exec.Command("docker", "ps", "-a", "--filter", "label=ai.standardax.sax.exec", "--format", "{{.Names}}").Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("containers left: %s", out)
	}
}
