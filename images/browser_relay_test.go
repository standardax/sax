package images

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// browser.js's relay outlives Chromium resetting what it refused (its own update traffic) and what
// it forwarded: an unhandled 'error' event on any of them would end the browser sidecar's process.
// Runs browser.js's relay under the host's node, when there is one, with testdata/relayresets.js
// (internal/runner's TestPersonRelaySurvivesResets runs the person's relay with it too).
func TestBrowserRelaySurvivesResets(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	b, err := os.ReadFile("browser/browser.js")
	if err != nil {
		t.Fatal(err)
	}
	src, _, ok := strings.Cut(string(b), "const cmd = process.argv[2]")
	if !ok {
		t.Fatal("browser.js's entry point moved")
	}
	start := "\nconst startRelay = (proxy) => relay({ proxy, user: 'browser', password: 'x' }, 0);\n"
	cases := strings.ReplaceAll(`[
		["CONNECT update.googleapis.com:443 HTTP/1.1\r\n\r\n", "reply"],
		["POST http://update.googleapis.com/service/update2/json HTTP/1.1\r\nHost: update.googleapis.com\r\nContent-Length: 100000\r\n\r\npartial", "later"],
		["POST http://DOCS/form HTTP/1.1\r\nHost: DOCS\r\nContent-Length: 100000\r\n\r\npartial", "later"],
		["GET http://DOCS/half HTTP/1.1\r\nHost: DOCS\r\n\r\n", "close"],
		["CONNECT DOCS HTTP/1.1\r\n\r\n", "later"],
		["GET http://DOCS/ws HTTP/1.1\r\nHost: DOCS\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", "later"]
	]`, "DOCS", "docs.example.test")
	harness, err := os.ReadFile("testdata/relayresets.js")
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "relay.js")
	if err := os.WriteFile(f, []byte(src+start+string(harness)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, f)
	cmd.Env = []string{"CASES=" + cases}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "alive" {
		t.Errorf("after the clients' resets: %v\n%s", err, out)
	}
}
