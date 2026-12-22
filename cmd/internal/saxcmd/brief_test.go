package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/brief"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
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
	// --out writes the probe's whole report beside them, as sax test find does; the line it prints
	// names brief.md and brief.json only, as before. -o writes no probe.json.
	if want := "\nbrief: " + filepath.Join(saved, "brief.md") + " and " + filepath.Join(saved, "brief.json") + ": 1 operations"; !strings.Contains(out.String(), want) {
		t.Errorf("--out printed %q, want %q", out.String(), want)
	}
	if _, err := os.Stat(filepath.Join(dir, "probe.json")); !os.IsNotExist(err) {
		t.Errorf("-o wrote probe.json: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(saved, "probe.json"))
	if err != nil {
		t.Fatal(err)
	}
	var prep probe.Report
	if err := json.Unmarshal(raw, &prep); err != nil || len(prep.Results) == 0 || len(prep.Exchanges) == 0 {
		t.Fatalf("probe.json: %v, %d results, %d exchanges", err, len(prep.Results), len(prep.Exchanges))
	}
	if prep.SaxRev == "" || prep.Target == nil || prep.Target.Main != srv.URL+"/" || prep.LLMSTxt == nil || !prep.LLMSTxt.Found {
		t.Errorf("probe.json: sax_rev %q, target %+v, llms_txt %+v", prep.SaxRev, prep.Target, prep.LLMSTxt)
	}
	for _, r := range prep.Results {
		if r.ID == checkcatalog.OpenAPIFindable {
			// The probe finds the spec where agents look on the site, the one the brief lists (internal#440).
			if s := r.ObservedState; s == nil || s.OpenAPI == nil || !s.OpenAPI.Found || s.OpenAPI.Via != probe.ViaUsualPath ||
				s.OpenAPI.URL != srv.URL+"/openapi.json" {
				t.Errorf("openapi-findable's observed state: %+v", s)
			}
		}
	}
	// Again without -force: probe.json is there, and refused like the brief's files.
	errb.Reset()
	if code := run(context.Background(), []string{"test", srv.URL, "-local", "--out", saved}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "-force replaces it") {
		t.Errorf("--out again: exit %d %q", code, errb.String())
	}
	if err := os.Remove(filepath.Join(saved, "brief.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(saved, "brief.json")); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if code := run(context.Background(), []string{"test", srv.URL, "-local", "--out", saved}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "probe.json is already there") {
		t.Errorf("--out over probe.json: exit %d %q", code, errb.String())
	}
}

// writeBrief writes every file beside its place first: one that can't be written leaves the folder
// as it was, -force or not.
func TestWriteBriefRollback(t *testing.T) {
	dir := t.TempDir()
	md, js := filepath.Join(dir, "brief.md"), filepath.Join(dir, "brief.json")
	bad := filepath.Join(dir, "missing", "probe.json") // its folder isn't there: the write fails
	b := &brief.Brief{}
	if err := writeBrief(b, &probe.Report{}, md, js, bad, false); err == nil {
		t.Fatal("no error")
	}
	for _, p := range []string{md, js} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", p, err)
		}
	}
	if err := os.WriteFile(md, []byte("an earlier brief\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeBrief(b, &probe.Report{}, md, js, bad, true); err == nil {
		t.Fatal("no error")
	}
	if got, err := os.ReadFile(md); err != nil || string(got) != "an earlier brief\n" {
		t.Errorf("a failed write changed brief.md: %v %q", err, got)
	}
	if _, err := os.Stat(js); !os.IsNotExist(err) {
		t.Errorf("brief.json left behind: %v", err)
	}
	// All three written.
	if err := writeBrief(b, &probe.Report{}, md, js, filepath.Join(dir, "probe.json"), true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "probe.json"))
	if err != nil || !strings.HasSuffix(string(raw), "}\n") || !strings.Contains(string(raw), `"results": []`) {
		t.Errorf("probe.json: %v %s", err, raw)
	}
}
