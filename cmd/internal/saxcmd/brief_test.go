package saxcmd

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDiscoverBrief: discover brief -local reads a dev server and writes brief.md and brief.json; the
// target may follow the flags; it won't write over a brief without -force, read a public URL
// under -local, or read http without it.
func TestDiscoverBrief(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<!doctype html><title>Acme</title><h1>Acme</h1><p>Docs: <a href="/docs">docs</a></p>`)
		case "/llms.txt":
			fmt.Fprint(w, "# Acme\n\n- [Docs](/docs)\n")
		case "/docs":
			fmt.Fprint(w, `<!doctype html><title>Docs</title><h2>Start</h2><p>Use the API.</p>`)
		case "/openapi.json":
			fmt.Fprint(w, `{"openapi":"3.1.0","info":{"title":"Acme API"},"paths":{"/v1/widgets/{id}":{"get":{"responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"object","properties":{"status":{"type":"string","enum":["on","off"]}}}}}}}}}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := probeOptions
	probeOptions.PerHost = time.Millisecond
	t.Cleanup(func() { probeOptions = old })
	dir := t.TempDir()
	md := filepath.Join(dir, "brief.md")
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"test", srv.URL, "-local", "-o", md, "-openapi", srv.URL + "/openapi.json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errb.String())
	}
	b, err := os.ReadFile(md)
	if err != nil || !strings.Contains(string(b), "# Authoring brief: 127.0.0.1") || !strings.Contains(string(b), "GET /v1/widgets/{{setup.widget_id}}") {
		t.Fatalf("brief.md: %v\n%s", err, b)
	}
	if _, err := os.Stat(filepath.Join(dir, "brief.json")); err != nil {
		t.Errorf("brief.json: %v", err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"test", "-local", "-o", md, srv.URL}, "-force replaces it"},
		{[]string{"test", "-local", "-force", "-o", md, "https://example.com"}, "isn't a loopback address"},
		{[]string{"test", "-local", "-force", "-o", md, "-mcp", "https://example.com/mcp", srv.URL}, "isn't a loopback URL"},
		{[]string{"test", "-force", "-o", md, srv.URL}, "over https"},
		{[]string{"test", "-o", filepath.Join(dir, "b.json"), "example.com"}, "give a .md name"},
		{[]string{"test", "-cli", "npm:x", "-o", md, "example.com"}, "go together"},
	} {
		out.Reset()
		errb.Reset()
		if code := run(context.Background(), c.args, &out, &errb); code != 2 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%v: exit %d, %q (want %q)", c.args, code, errb.String(), c.want)
		}
	}
	// The reader with no product (no new form gives it none) still says so.
	errb.Reset()
	if code := runOp(context.Background(), op{opBrief, nil}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "needs the product") {
		t.Errorf("no product: exit %d %q", code, errb.String())
	}
	// Printed: brief.md's text on stdout, no file; --out writes both in its folder.
	out.Reset()
	errb.Reset()
	if code := run(context.Background(), []string{"test", srv.URL, "-local"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "# Authoring brief: 127.0.0.1") || !strings.Contains(errb.String(), "brief: printed") {
		t.Errorf("printed: exit %d %q %q", code, out.String(), errb.String())
	}
	saved := filepath.Join(dir, "saved")
	if code := run(context.Background(), []string{"test", srv.URL, "-local", "--out", saved}, &out, &errb); code != 0 {
		t.Errorf("--out: exit %d %s", code, errb.String())
	}
	for _, f := range []string{"brief.md", "brief.json"} {
		if _, err := os.Stat(filepath.Join(saved, f)); err != nil {
			t.Errorf("--out: %v", err)
		}
	}
}
