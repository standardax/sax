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
// base image built by make -C images). Under gVisor with a pod-init config that traces processes,
// the process trace's checks run too.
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
	ctx := context.Background()
	// SAX_TEST_PROCESS_TRACE=1 (CI's runsc job, whose runsc has the pod-init config): the host
	// must claim the process trace, so its checks never skip unseen.
	if os.Getenv("SAX_TEST_PROCESS_TRACE") == "1" {
		if c, notes, err := sandbox.CapabilitiesOn(ctx, sandbox.Docker{}); err != nil || !c.ProcessTrace {
			t.Fatalf("SAX_TEST_PROCESS_TRACE=1 but the host doesn't claim the process trace: %v %v", notes, err)
		}
	}
	wd, _ := os.Getwd()
	sandboxtest.Run(t, sandbox.Docker{}, sandboxtest.Config{Image: img, BuildDir: filepath.Join(wd, "..", ".."),
		HostSeesNoFIFOs: sandbox.IsGVisor(ctx), ProcessTraceEndpoint: sandbox.TraceEndpoint(ctx)})
}
