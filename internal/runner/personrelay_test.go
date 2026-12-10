package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// person.js's relay outlives Chromium resetting what it refused (a CONNECT or an upgrade off the
// sign-in hosts, Chromium's own update traffic) and what it forwarded: an unhandled 'error' event
// on any of them ends the person's process (TestPersonDocker/signup failed so, on Linux, when
// Chromium reset a refused tunnel).
func TestPersonRelaySurvivesResets(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	src, _, ok := strings.Cut(string(personJS), "\nrun().then(")
	if !ok {
		t.Fatal("person.js's entry point moved")
	}
	start := "\nconst startRelay = (proxy) => { job.proxy = proxy; return relay(); };\n"
	cases := strings.ReplaceAll(`[
		["CONNECT elsewhere.test:443 HTTP/1.1\r\nHost: elsewhere.test:443\r\n\r\n", "reply"],
		["GET http://elsewhere.test/ws HTTP/1.1\r\nHost: elsewhere.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", "reply"],
		["POST http://elsewhere.test/form HTTP/1.1\r\nHost: elsewhere.test\r\nContent-Length: 100000\r\n\r\npartial", "later"],
		["CONNECT update.googleapis.com:443 HTTP/1.1\r\n\r\n", "reply"],
		["POST http://update.googleapis.com/service/update2/json HTTP/1.1\r\nHost: update.googleapis.com\r\nContent-Length: 100000\r\n\r\npartial", "later"],
		["POST http://DOCS/form HTTP/1.1\r\nHost: DOCS\r\nContent-Length: 100000\r\n\r\npartial", "later"],
		["GET http://DOCS/half HTTP/1.1\r\nHost: DOCS\r\n\r\n", "close"],
		["CONNECT DOCS HTTP/1.1\r\n\r\n", "later"],
		["GET http://DOCS/ws HTTP/1.1\r\nHost: DOCS\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", "later"]
	]`, "DOCS", "oauth:8080")
	harness, err := os.ReadFile("../../images/testdata/relayresets.js")
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "relay.js")
	if err := os.WriteFile(f, []byte(src+start+string(harness)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, f)
	cmd.Env = []string{`SAX_PERSON_JOB={"kind":"authorize","proxy_user":"person","sign_in_hosts":["oauth:8080"]}`, "CASES=" + cases}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "alive" {
		t.Errorf("after the clients' resets: %v\n%s", err, out)
	}
}
