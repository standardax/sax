//go:build docker

// go test -tags docker -run TestBrowserDocker ./internal/runner (needs the agent image, the proxy
// base image and the browser image, make -C images, and reaches https://example.com)

package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// The real browser sidecar loads a page through the run's proxy: the proxy records it with source
// browser, the run's CA is trusted (the title comes back, no TLS error), the navigation is a
// fetch, the last page is screenshotted, and nothing is left behind.
func TestBrowserDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:3", BrowserImage} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/browser")
	spec.Image, spec.Reference, spec.ReferenceDir, spec.Browser = image, true, "testdata/browserref", true
	var memory string
	reset := func(SetupHandle) error { // the sidecar is up before Reset: read its memory cap
		out, _ := exec.Command("docker", "ps", "--filter", "name=-sc-browser", "--format", "{{.Names}}").Output()
		if names := strings.Fields(string(out)); len(names) == 1 {
			m, _ := exec.Command("docker", "inspect", "-f", "{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.Config.User}}", names[0]).Output()
			memory = strings.TrimSpace(string(m))
		}
		return nil
	}
	res, err := Run(context.Background(), spec, Hooks{Reset: reset, Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d %d browser", BrowserMemory, BrowserMemory); memory != want {
		t.Errorf("the browser's container: %q, want %q (memory, swap, user)", memory, want)
	}
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	if len(r.Turns) != 1 || r.Turns[0].Reply != "Example Domain" {
		t.Fatalf("turns %+v", r.Turns)
	}
	var page bool
	for _, q := range r.Requests {
		if q.URL == "https://example.com/" {
			page = q.Source == "browser" && q.Status == 200
			if _, ok := q.Header["Cookie"]; ok {
				t.Error("the browser's cookies are recorded")
			}
		}
		// Chromium's update traffic never leaves the sidecar; its sign-in check stays (docs/internals/browser-and-person.md).
		if q.Source == "browser" && !strings.HasPrefix(q.URL, "https://example.com/") && !strings.HasPrefix(q.URL, "https://accounts.google.com/ListAccounts") && !spareTunnel(q) {
			t.Errorf("the browser's own traffic: %s %s", q.Method, q.URL)
		}
		if q.Source != "browser" && strings.Contains(q.URL, "example.com") {
			t.Errorf("not stamped: %s %s (%s)", q.Method, q.URL, q.Source)
		}
	}
	if !page {
		t.Errorf("no browser request for https://example.com/ in %d requests", len(r.Requests))
	}
	if len(r.Fetches) != 1 || r.Fetches[0].URL != "https://example.com/" || r.Fetches[0].Source != "browser" || r.Fetches[0].Status != 200 {
		t.Errorf("fetches %+v", r.Fetches)
	}
	if keep := os.Getenv("SAX_KEEP_SCREENSHOT"); keep != "" {
		if b, err := os.ReadFile(filepath.Join(spec.RunDir, "snap", "browser", "final.png")); err == nil {
			_ = os.WriteFile(keep, b, 0o600)
		}
	}
	if st, err := os.Stat(filepath.Join(spec.RunDir, "snap", "browser", "final.png")); err != nil || st.Size() < 1000 {
		t.Errorf("screenshot: %v (notes %q)", err, res.Verdict.Notes)
	}
	if strings.Contains(strings.Join(res.Verdict.Notes, "|"), "couldn't be closed") {
		t.Errorf("the pages weren't closed: %q", res.Verdict.Notes)
	}
	out, _ := exec.Command("docker", "ps", "-a", "--filter", "name=dev-", "--format", "{{.Names}}").Output()
	for _, n := range strings.Fields(string(out)) {
		if strings.Contains(n, "-sc-browser") {
			t.Errorf("left behind: %s", n)
		}
	}
}

// spareTunnel reports whether q is a tunnel that carried no request, to a host the browser was
// right to reach (the page's, or its sign-in check's), which the proxy records as a CONNECT line of
// its own. Chromium's connection pool opens a second connection to a host when a request finds the
// first one busy (the page's script, asked for while the page itself still loads), and sends the
// request on whichever is ready first: when the first frees up before the new tunnel's handshake is
// done, the new one stays idle until the browser closes. It's the page's traffic, not Chromium's own,
// and gVisor's slower networking makes it likelier. A handshake the browser failed isn't one.
func spareTunnel(q rec.Request) bool {
	return q.Method == "CONNECT" && (q.URL == "https://example.com:443" || q.URL == "https://accounts.google.com:443") &&
		q.Status == 200 && q.TLS == "" && q.TLSAlert == "" && q.Refused == "" && q.Blocked == "" && q.Lookup == ""
}
