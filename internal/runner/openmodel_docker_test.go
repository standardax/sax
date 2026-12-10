//go:build docker

// go test -tags docker -run TestOpenModelProviderStandIn ./internal/runner (needs the opencode and
// pi images, make -C images opencode pi)

package runner

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/opencode"
	"github.com/standardax/sax/internal/harness/pi"
)

// OpenCode and Pi, configured by the runner for an openai-compatible/ model, reach the provider at
// the base URL with the key from MODEL_API_KEY, and their output parses: a stand-in
// OpenAI-compatible API (testdata/standin.py) answers a bash tool call, then text. Both run in
// their images on a network of their own with the stand-in, outside a sandbox (the proxy reaches
// only public addresses, and the stand-in is a container).
func TestOpenModelProviderStandIn(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("testdata", "standin.py"))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"opencode", "pi"} {
		t.Run(h, func(t *testing.T) {
			image := harnessapi.DefaultsOf(h).Image
			if exec.Command("docker", "image", "inspect", image).Run() != nil {
				t.Skipf("image %s isn't built (make -C images)", image)
			}
			b := make([]byte, 4)
			_, _ = rand.Read(b)
			id := "sax-standin-" + h + "-" + hex.EncodeToString(b)
			docker := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("docker", args...).CombinedOutput()
				if err != nil {
					t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
				}
				return string(out)
			}
			docker("network", "create", id)
			t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", id).Run() })
			server := id + "-api"
			docker("run", "-d", "--rm", "--name", server, "--network", id, "--network-alias", "standin", "--user", "agent",
				"--entrypoint", "python3", image, "-c", string(script), "8000")
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", server).Run() })

			// The runner's configuration for the model, written into a home as for a run.
			model := "openai-compatible/standin-coder"
			home := t.TempDir()
			hk := lookupHarness(h)
			base := "http://standin:8000/v1"
			if err := hk.WriteHome(harnessapi.Files{Home: home, Model: model, ProviderURL: base}); err != nil {
				t.Fatal(err)
			}
			keyVar, _ := hk.Key(model, base)
			cli := hk.CLIModel(model)
			var argv []string
			if h == "opencode" {
				argv = []string{"opencode", "run", "--format", "json", "--auto", "--model", cli}
			} else {
				p, m, _ := strings.Cut(cli, "/")
				argv = []string{"pi", "--mode", "json", "-p", "--session-id", "0b6c1f3e-0000-4000-9000-000000000031", "--provider", p, "--model", m}
			}
			// The home goes in as a tar on stdin, the message after it in a file.
			tarCmd := exec.Command("tar", "-C", home, "-c", ".")
			tarOut, err := tarCmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			run := exec.Command("docker", "run", "--rm", "-i", "--network", id, "-e", keyVar+"=sk-placeholder-0123456789abcdef",
				"--entrypoint", "sh", image, "-c",
				`tar -C "$HOME" -x && cd /work && echo "Run echo standin, then say PONG." | `+shellJoin(argv))
			run.Stdin = bytes.NewReader(tarOut)
			out, err := run.Output()
			if err != nil {
				t.Fatalf("%s: %v\n%s", h, err, out)
			}
			var reply string
			var cmds []string
			var tokens int64
			if h == "opencode" {
				res, err := opencode.Parse(out)
				if err != nil {
					t.Fatalf("parse: %v\n%s", err, out)
				}
				reply = res.Reply
				if res.Usage != nil {
					tokens = res.Usage.Input
				}
				for _, c := range res.Events.Commands {
					cmds = append(cmds, c.Line+"="+strings.TrimSpace(c.Output))
				}
			} else {
				res, err := pi.Parse(out)
				if err != nil {
					t.Fatalf("parse: %v\n%s", err, out)
				}
				reply = res.Reply
				if res.Usage != nil {
					tokens = res.Usage.Input
				}
				for _, c := range res.Events.Commands {
					cmds = append(cmds, c.Line+"="+strings.TrimSpace(c.Output))
				}
			}
			if reply != "PONG" || strings.Join(cmds, ",") != "echo standin=standin" || tokens == 0 {
				t.Fatalf("%s: reply %q, commands %v, input tokens %d\n%s", h, reply, cmds, tokens, out)
			}
			// Every request to the stand-in carried the key from the variable, on the base URL.
			log := docker("exec", server, "cat", "/tmp/standin.log")
			if !strings.Contains(log, `"path": "/v1/chat/completions"`) {
				t.Fatalf("the stand-in saw no chat completion:\n%s", log)
			}
			for _, l := range strings.Split(strings.TrimSpace(log), "\n") {
				if strings.Contains(l, `"POST"`) && !strings.Contains(l, `"auth": "Bearer sk-placeholder-0123456789abcdef"`) {
					t.Errorf("a request without the key: %s", l)
				}
			}
		})
	}
}

func shellJoin(argv []string) string {
	var q []string
	for _, a := range argv {
		q = append(q, shellQuote(a))
	}
	return strings.Join(q, " ")
}
