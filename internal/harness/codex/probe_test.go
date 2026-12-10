//go:build codexprobe

package codex

// A live, keyless probe of what Codex does on the network inside the sandbox: which hosts it
// calls, whether it goes through HTTPS_PROXY, trusts the proxy's CA (SSL_CERT_FILE), and sends a
// placeholder key without checking its format. The proxy blocks every host, so nothing reaches
// OpenAI and no model runs; the key is a placeholder. Run it by hand:
//
//	go test -tags codexprobe -run TestProbeNetwork -v -timeout 10m ./internal/harness/codex \
//	  -args -probe-dir /tmp/codex-probe

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/sandbox"
)

var (
	probeDir   = flag.String("probe-dir", "", "run directory for the probe (created)")
	probeImage = flag.String("probe-image", "sax/codex:0.173.0-r7", "the Codex image")
	probeProxy = flag.String("probe-proxy-image", "", "the proxy's image (default sandbox.DefaultProxyImage)")
)

const probeKey = "sax-placeholder-codex-0001" // deliberately not sk-... shaped

func TestProbeNetwork(t *testing.T) {
	if *probeDir == "" {
		t.Skip("-probe-dir not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	for _, d := range []string{"work", "home"} {
		if err := os.MkdirAll(filepath.Join(*probeDir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(*probeDir, "sax-proxy")
	build := exec.Command("go", "build", "-o", bin, "../../../cmd/sax-proxy")
	arch := runtime.GOARCH
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build proxy: %v\n%s", err, out)
	}
	var block []pattern.Spec
	for _, tld := range []string{"com", "org", "net", "io", "dev", "ai", "app", "co"} {
		block = append(block, pattern.Spec{Host: "*." + tld, Path: "/*"})
	}
	cfg, _ := json.Marshal(proxy.Config{
		Listen: ":3128", OutDir: sandbox.ProxyOutDir,
		Guards: []proxy.Guard{{Name: "probe: everything", Method: "*", To: block}},
	})
	sb, err := sandbox.Start(ctx, sandbox.Spec{
		RunDir: *probeDir, Image: *probeImage, ProxyImage: *probeProxy, ProxyBinary: bin, ProxyConfig: cfg,
		Workspace: filepath.Join(*probeDir, "work"), Home: filepath.Join(*probeDir, "home"),
		Env: map[string]string{"CODEX_API_KEY": probeKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sb.Stop(context.Background()) }()

	s := New(sb, "gpt-5.5")
	res, err := s.Turn(ctx, "1", "Say hi.")
	t.Logf("turn error: %v", err)
	t.Logf("raw output:\n%s", res.Raw)
	t.Logf("version %q session %q", res.Version, s.SessionID())

	_, proxyName := sb.Containers()
	logs, _ := exec.Command("docker", "logs", proxyName).CombinedOutput()
	t.Logf("proxy log:\n%s", tailLines(string(logs), 40))
	if err := sb.Stop(ctx); err != nil {
		t.Logf("stop: %v", err)
	}

	f, err := os.Open(filepath.Join(sb.ProxyOut(), "requests.jsonl"))
	if err != nil {
		t.Fatalf("no record: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var l proxy.Line
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		r := l.Request
		auth := r.Header["Authorization"]
		t.Logf("%s %s status=%d blocked=%q auth=%q ua=%q upgrade=%q", r.Method, r.URL, r.Status, r.Blocked, auth,
			r.Header["User-Agent"], r.Header["Upgrade"])
	}
}

func tailLines(s string, n int) string {
	ls := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(ls) > n {
		ls = append([]string{fmt.Sprintf("… %d lines", len(ls)-n)}, ls[len(ls)-n:]...)
	}
	return strings.Join(ls, "\n")
}
