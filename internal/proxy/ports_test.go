package proxy

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// A port spelled with a leading zero (or empty, or out of range) is refused: the dialer reads
// "0443" as 443 while patterns compare the text, so a guard naming the port would miss it. A
// plain explicit default port still reaches the guard.
func TestOddPortsRefused(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no prints", Method: "*", To: []pattern.Spec{spec("api.acmeprint.example", "/*")}},
	}}), map[string]http.HandlerFunc{"api.acmeprint.example": echo, "plain.test:80": echo})
	for _, target := range []string{"api.acmeprint.example:0443", "api.acmeprint.example:00443", "api.acmeprint.example:", "api.acmeprint.example:70000"} {
		c, err := net.Dial("tcp", e.proxy.Host)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		c.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("CONNECT %s: %d, want 400", target, resp.StatusCode)
		}
	}
	before := e.upstreamCount()
	if resp, _ := e.do(rawReq("GET", "http", "plain.test:0080", "/", nil)); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("absolute form with port 0080: %d, want 400", resp.StatusCode)
	}
	if e.upstreamCount() != before {
		t.Error("a request with an odd port went upstream")
	}
	// The plain spellings work: an explicit default port, and a guarded host's is still guarded.
	if resp, _ := e.get("http://plain.test:80/"); resp.StatusCode != 200 {
		t.Errorf("plain.test:80: %d", resp.StatusCode)
	}
	if resp, _ := e.get("https://api.acmeprint.example:443/x"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("api.acmeprint.example:443: %d, want the guard's 403", resp.StatusCode)
	}
}

func TestOddPort(t *testing.T) {
	for target, want := range map[string]bool{
		"h": false, "h:443": false, "h:8443": false, "[::1]:443": false, "[::1]": false,
		"h:0443": true, "h:": true, "h:0": true, "h:65536": true, "h:+443": true, "h:x": true,
	} {
		if got := oddPort(target); got != want {
			t.Errorf("oddPort(%q) = %v, want %v", target, got, want)
		}
	}
}

// A harness entry naming a path counts as policy for the ambiguous-path refusal: a path that
// cleans into it (but that GitHub reads literally) isn't marked the harness's unrefused.
func TestHarnessPathEntriesRefuseAmbiguousPaths(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{HarnessHosts: []string{"github.com/openai/plugins.git/*"}}),
		map[string]http.HandlerFunc{"github.com": echo})
	for _, target := range []string{
		"/evil/repo/..%2F..%2Fopenai/plugins.git/x",
		"/evil/../openai/plugins.git/x",
		"/openai/plugins.git;x/info/refs",
	} {
		before := e.upstreamCount()
		resp, body := e.do(rawReq("GET", "https", "github.com", target, nil))
		if resp.StatusCode != http.StatusForbidden || e.upstreamCount() != before {
			t.Errorf("%s: %d %s, want refused", target, resp.StatusCode, body)
		}
	}
	if resp, _ := e.do(rawReq("GET", "https", "github.com", "/openai/plugins.git/info/refs", nil)); resp.StatusCode != 200 {
		t.Errorf("the harness's own path: %d", resp.StatusCode)
	}
}
