package images

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// browser.js's front holds a client's close frame and what follows it for a moment; what it holds
// is capped at maxFrame, past which the client is cut off. Runs browser.js's front under
// the host's node, when there is one.
func TestBrowserFrontHoldIsCapped(t *testing.T) {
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
	harness := `
const upSrv = net.createServer((s) => { s.on('data', () => {}); });
upSrv.listen(0, '127.0.0.1', async () => {
  const upPort = upSrv.address().port;
  const probe = net.createServer(); await new Promise((r) => probe.listen(0, '127.0.0.1', r));
  const port = probe.address().port; await new Promise((r) => probe.close(r));
  await front(port, upPort);
  const c = net.connect(port, '127.0.0.1', () => {
    c.write('GET / HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\n\r\n');
    c.write(Buffer.from([0x88, 0x80, 0, 0, 0, 0])); // a masked, empty close frame
    const chunk = Buffer.alloc(1 << 20, 1);
    let sent = 0;
    const pump = () => {
      while (sent < 200 && c.write(chunk)) sent++;
      if (sent < 200) c.once('drain', pump); else { console.log('held'); process.exit(0); }
    };
    pump();
  });
  c.on('close', () => { console.log('cut'); process.exit(0); });
  c.on('error', () => {});
});
`
	f := filepath.Join(t.TempDir(), "front.js")
	if err := os.WriteFile(f, []byte(src+harness), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, f).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "cut" {
		t.Errorf("200 MiB after a close frame: %q %v, want the client cut off", out, err)
	}
}
