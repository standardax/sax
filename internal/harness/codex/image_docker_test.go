//go:build docker

// go test -tags docker -run TestImageRuns ./internal/harness/codex (needs make -C images codex)

package codex

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestImageRunsCodex checks the built image: codex --version runs, as agent. It needs Docker and
// the image (make -C images codex); it's skipped without them.
func TestImageRunsCodex(t *testing.T) {
	image := os.Getenv("SAX_CODEX_IMAGE")
	if image == "" {
		image = "sax/codex:0.173.0-r7"
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker unavailable")
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s not built", image)
	}
	name := "sax-codex-version-check"
	_ = exec.Command("docker", "rm", "-f", name).Run()
	defer func() { _ = exec.Command("docker", "rm", "-f", name).Run() }()
	out, err := exec.Command("docker", "run", "--rm", "--name", name, "--network", "none", image,
		"sh", "-c", `id -un; echo "$HOME"; pwd; codex --version`).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 4 || lines[0] != "agent" || lines[1] != "/home/agent" || lines[2] != "/work" ||
		!strings.HasPrefix(lines[3], "codex-cli ") {
		t.Fatalf("output %q", lines)
	}
}
