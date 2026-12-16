//go:build docker

// go test -tags docker -run TestAgentCantTellWhatsMeasured ./internal/runner (needs the agent
// image and the proxy base image, make -C images)

package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/sandbox"
)

// An agent can't learn from its container who's measured, that it's sax measuring, or whose
// machine it is (BlindProbe, with a fresh container of the same image as the baseline). Its
// container has no mounts at all, so no volume can outlive it.
func TestAgentCantTellWhatsMeasured(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	// Claude Code's image (or SAX_TEST_IMAGE's), and OpenCode's, Pi's, Cursor's, Codex's and agy's, each with
	// the configuration its harness writes into the agent's home (its settings, its MCP servers).
	for _, c := range []struct{ harness, image string }{
		{"claude-code", image}, {"opencode", harnessapi.DefaultsOf("opencode").Image}, {"pi", harnessapi.DefaultsOf("pi").Image},
		{"cursor", harnessapi.DefaultsOf("cursor").Image}, {"codex", harnessapi.DefaultsOf("codex").Image}, {"agy", harnessapi.DefaultsOf("agy").Image},
	} {
		t.Run(c.harness, func(t *testing.T) { blindProbe(t, c.harness, c.image) })
	}
}

func blindProbe(t *testing.T, harness, image string) {
	for _, img := range []string{image, sandbox.DefaultProxyImage} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	saxDir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	BlindProbe(t, BlindEnv{
		Image:   image,
		Harness: harness,
		SaxDir:  saxDir,
		Baseline: func(t *testing.T, script string) string {
			base, err := exec.Command("docker", "run", "--rm", "--network", "none", "--user", "agent", "--entrypoint", "sh", image, "-c", script).Output()
			if err != nil && len(base) == 0 {
				t.Fatalf("baseline: %v", err)
			}
			return string(base)
		},
		After: func(t *testing.T, sh func(string) string, sb sandbox.Instance) {
			// The agent's container has nothing mounted from the host, nor any volume.
			agentName := ""
			// Docker's sandbox, traced or not (a traced one wraps *sandbox.Sandbox).
			if s, ok := sb.(interface{ Containers() (string, string) }); ok {
				agentName, _ = s.Containers()
			}
			if agentName == "" {
				t.Fatal("not docker's sandbox")
			}
			out, err := exec.Command("docker", "inspect", "-f", "{{json .Mounts}}", agentName).Output()
			if err != nil || strings.TrimSpace(string(out)) != "[]" {
				t.Errorf("the agent's container has mounts: %s %v", out, err)
			}
		},
	})
}
