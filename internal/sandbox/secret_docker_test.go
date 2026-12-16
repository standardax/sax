//go:build docker

package sandbox

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const dockerSecret = "REAL-made-up-docker-0123456789"

// The child's settings, from TestProxyConfigNeverOnDisk.
const (
	childDirEnv = "SAX_TEST_SANDBOX_CHILD_DIR"
	childIDEnv  = "SAX_TEST_SANDBOX_CHILD_ID"
	childBinEnv = "SAX_TEST_SANDBOX_CHILD_BIN"
)

func secretSpec(t *testing.T, bin, runDir string) Spec {
	spec := testSpec(t, bin)
	spec.MCPTap = false
	spec.RunDir = runDir
	spec.ProxyConfig = []byte(`{"listen":":3128","out_dir":"/sax/out","credentials":[{"name":"k","flow":"static","parts":{"key":{"placeholder":"ph_0123456789abcdef","real":"` + dockerSecret + `","placement":["header:Authorization"]}}}]}`)
	return spec
}

// TestKilledSandboxChild starts a sandbox and waits to be killed: the child of
// TestProxyConfigNeverOnDisk.
func TestKilledSandboxChild(t *testing.T) {
	runDir := os.Getenv(childDirEnv)
	if runDir == "" {
		t.Skip("run by TestProxyConfigNeverOnDisk")
	}
	id := os.Getenv(childIDEnv)
	newID = func() string { return id }
	if _, err := Start(context.Background(), secretSpec(t, os.Getenv(childBinEnv), runDir)); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(runDir, "started"), nil, 0o600)
	time.Sleep(10 * time.Minute)
}

// The proxy's config, every real value in it, is never on the host's disk: not while the sandbox
// runs, not after the process that started it is killed with SIGKILL (no teardown at all). The
// proxy has it (its CA, written to the config's out_dir, shows it read it); the agent's container
// doesn't, in its environment or its Docker config.
func TestProxyConfigNeverOnDisk(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	runDir := filepath.Join(t.TempDir(), "run")
	id := "test" + newID()
	sb := &Sandbox{runDir: runDir, agent: namePrefix + id + "-agent", proxy: namePrefix + id + "-proxy",
		internal: namePrefix + id + "-int", egress: namePrefix + id + "-ext"}
	t.Cleanup(func() { _ = sb.Stop(context.Background()) })

	cmd := exec.Command(os.Args[0], "-test.run=^TestKilledSandboxChild$", "-test.count=1", "-test.timeout=15m")
	// The child is a second sax process on the host: only one traces (this one may hold the socket).
	cmd.Env = append(os.Environ(), childDirEnv+"="+runDir, childIDEnv+"="+id, childBinEnv+"="+bin, TraceOffEnv+"=off")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if _, err := os.Stat(filepath.Join(runDir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child's sandbox never started: %s", out.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(runDir, "proxy", "out", "ca.pem")); err != nil {
		t.Fatalf("the proxy didn't read its config: %v", err)
	}
	scanForValue(t, runDir, dockerSecret)

	// The agent's container has no trace of it.
	ctx := context.Background()
	res, err := sb.Exec(ctx, []string{"sh", "-c", "env; cat /proc/1/environ"}, ExecOptions{})
	if err != nil || bytes.Contains(res.Stdout, []byte(dockerSecret)) {
		t.Errorf("the agent's environment: err %v, holds the value %v", err, bytes.Contains(res.Stdout, []byte(dockerSecret)))
	}
	if b, _ := exec.Command("docker", "inspect", sb.agent).Output(); len(b) == 0 || bytes.Contains(b, []byte(dockerSecret)) {
		t.Errorf("the agent's container config holds the value (or wasn't read: %d bytes)", len(b))
	}
	// The other direction: the proxy's container is where it is.
	if b, _ := exec.Command("docker", "inspect", sb.proxy).Output(); !bytes.Contains(b, []byte(dockerSecret)) {
		t.Error("the proxy's container wasn't given the config")
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	scanForValue(t, runDir, dockerSecret)
	if err := sb.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if l := leftovers(t, id); l != "" {
		t.Fatalf("left behind: %s", l)
	}
}
