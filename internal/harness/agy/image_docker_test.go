//go:build docker

// go test -tags docker -run TestImageRuns ./internal/harness/agy (needs make -C images agy)

package agy

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestImageRunsAgy checks the built image: agy --version runs, as agent, with auto-update off.
// It needs Docker and the image (make -C images agy); it's skipped without them.
func TestImageRunsAgy(t *testing.T) {
	image := os.Getenv("SAX_AGY_IMAGE")
	if image == "" {
		image = "sax/agy:1.5.24-r7"
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker unavailable")
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s not built", image)
	}
	name := "sax-agy-version-check"
	_ = exec.Command("docker", "rm", "-f", name).Run()
	defer func() { _ = exec.Command("docker", "rm", "-f", name).Run() }()
	out, err := exec.Command("docker", "run", "--rm", "--name", name, "--network", "none", image,
		"sh", "-c", `id -un; echo "$HOME"; pwd; echo "$AGY_CLI_DISABLE_AUTO_UPDATE"; agy --version`).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 5 || lines[0] != "agent" || lines[1] != "/home/agent" || lines[2] != "/work" || lines[3] != "true" ||
		!strings.HasPrefix(image, "sax/agy:"+lines[4]) {
		t.Fatalf("output %q", lines)
	}
}
