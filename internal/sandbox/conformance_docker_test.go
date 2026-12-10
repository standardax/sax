//go:build docker

package sandbox_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// TestConformanceDocker runs the backend conformance suite against Docker: go test -tags docker
// -run TestConformanceDocker ./internal/sandbox (the agent image, SAX_TEST_IMAGE, and the proxy
// base image built by make -C images).
func TestConformanceDocker(t *testing.T) {
	img := os.Getenv("SAX_TEST_IMAGE")
	if img == "" {
		img = "sax/claude-code:2.1.336-r7"
	}
	for _, i := range []string{img, sandbox.DefaultProxyImage} {
		if err := exec.Command("docker", "image", "inspect", i).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", i)
		}
	}
	wd, _ := os.Getwd()
	sandboxtest.Run(t, sandbox.Docker{}, sandboxtest.Config{Image: img, BuildDir: filepath.Join(wd, "..", ".."),
		HostSeesNoFIFOs: sandbox.IsGVisor(context.Background())})
}
