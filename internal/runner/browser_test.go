package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// browserRun is a reference run with World.Browser on a fake backend with sidecars.
func browserRun(t *testing.T, name string, caps sandbox.Capabilities) (*fakeSidecarBackend, *fakeInstance, Spec) {
	t.Helper()
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{"ca.pem": []byte("-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n")}}
	b := &fakeSidecarBackend{fakeBackend: &fakeBackend{name: name, caps: caps, inst: inst}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(name) })
	suite := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, "x/browser")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox, spec.Browser = suite, true, "ref", name, true
	return b, inst, spec
}

func playwrightTar(t *testing.T) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte(`{"name":"playwright-core","version":"` + PlaywrightVersion + `"}`)
	tw.WriteHeader(&tar.Header{Name: "playwright-core/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "playwright-core/package.json", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
	tw.Write(body)
	tw.Close()
	return buf.Bytes()
}

func navLine(at time.Time, source, method, u string, status int, hdr map[string][]string) []byte {
	b, _ := json.Marshal(proxy.Line{T: at, Request: rec.Request{Event: rec.Event{Source: source}, Method: method, URL: u, Status: status, Header: hdr}})
	return append(b, '\n')
}

// The browser starts with the sidecars, before Reset; once the sandbox's proxy is up it gets the
// CA and its proxy user, and the run waits for it before Prepare and the first turn. The proxy
// stamps its user's requests "browser" and keeps their cookies out; the agent gets SAX_BROWSER_WS;
// the last page is screenshotted (not redacted, never uploaded), then every page closed before the
// record is read; its navigations are fetches; and the sidecar goes after the sandbox.
func TestBrowserLifecycle(t *testing.T) {
	b, inst, spec := browserRun(t, "fake-browser", sandbox.Capabilities{StrictEgress: true, Sidecars: true})
	var initJSON []byte
	png := []byte("\x89PNG\r\n\x1a\nfake")
	b.exec = func(name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if name == "browser" && strings.Join(argv, " ") == "node -" && bytes.Equal(opt.Stdin, browserCloseJS) && opt.Dir == "/opt/browser" {
			b.logf("browser close")
			return sandbox.ExecResult{Stdout: []byte("1\n")}, nil
		}
		if name != "browser" || len(argv) < 3 {
			return sandbox.ExecResult{}, nil
		}
		switch argv[0] + " " + argv[2] {
		case "node init":
			b.logf("browser init")
			initJSON = opt.Stdin
		case "node wait":
			b.logf("browser wait")
		case "node shot":
			b.logf("browser shot")
			now := time.Now()
			inst.mu.Lock()
			nav := map[string][]string{"Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}
			inst.proxy["requests.jsonl"] = append(append(append(append(inst.proxy["requests.jsonl"],
				navLine(now, "browser", "GET", "https://example.com/old", 301, nav)...),
				navLine(now.Add(time.Millisecond), "browser", "GET", "https://example.com/", 200, nav)...),
				navLine(now.Add(2*time.Millisecond), "browser", "GET", "https://example.com/style.css", 200,
					map[string][]string{"Sec-Fetch-Mode": {"no-cors"}, "Sec-Fetch-Dest": {"style"}})...),
				navLine(now.Add(3*time.Millisecond), "", "GET", "https://example.com/agent", 200, nav)...)
			inst.mu.Unlock()
			return sandbox.ExecResult{Stdout: png}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	b.exec = wrapTar(t, b.exec)
	res, err := Run(context.Background(), spec, Hooks{
		Reset: func(SetupHandle) error { b.logf("reset"); return nil },
		Drive: startOnly, Judge: passIfReplies,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	got := strings.Join(b.log, ", ")
	b.mu.Unlock()
	if want := "start browser, reset, sandbox start, browser init, browser wait, browser shot, browser close, sandbox stop, sidecars stop"; got != want {
		t.Errorf("order:\n got %s\nwant %s", got, want)
	}
	var in struct{ CA, Proxy, User, Password, Path string }
	if err := json.Unmarshal(initJSON, &in); err != nil || !strings.Contains(in.CA, "BEGIN CERTIFICATE") || in.Proxy != "proxy:3128" ||
		in.User != "browser" || len(in.Password) < 16 || in.Path != browserPath {
		t.Errorf("init %s (%v)", initJSON, err)
	}
	var cfg proxy.Config
	if err := json.Unmarshal(b.fakeBackend.spec.ProxyConfig, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Browser == nil || *cfg.Browser != (proxy.BrowserProxy{ProxyUser: "browser", ProxyPassword: in.Password, Host: browserName}) {
		t.Errorf("the proxy's browser user %+v", cfg.Browser)
	}
	if b.fakeBackend.spec.Env[AgentBrowserVar] != BrowserWS || BrowserWS != "ws://browser:3000/playwright-"+PlaywrightVersion {
		t.Errorf("%s %q", AgentBrowserVar, b.fakeBackend.spec.Env[AgentBrowserVar])
	}
	if _, ok := b.fakeBackend.spec.Env["SAX_BROWSER_WS"]; ok {
		t.Error("the agent's environment names sax")
	}
	for k, v := range b.fakeBackend.spec.Env {
		if strings.Contains(v, in.Password) {
			t.Errorf("the agent's %s holds the browser's proxy password", k)
		}
	}
	r := res.Record
	var fetches []string
	for _, f := range r.Fetches {
		fetches = append(fetches, f.Source+" "+f.URL)
	}
	if strings.Join(fetches, "; ") != "browser https://example.com/" {
		t.Errorf("fetches %v", fetches)
	}
	if b, err := os.ReadFile(filepath.Join(spec.RunDir, "snap", "browser", "final.png")); err != nil || !bytes.Equal(b, png) {
		t.Errorf("screenshot: %v", err)
	}
	if !containsStr(res.Unredacted, "snap/browser/final.png") {
		t.Errorf("unredacted %v", res.Unredacted)
	}
	if !strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "the browser's screenshots aren't redacted") {
		t.Errorf("notes %v", res.Verdict.Notes)
	}
	if _, err := os.Stat(filepath.Join(spec.RunDir, "sax-ref", "node_modules", "playwright-core", "package.json")); err != nil {
		t.Errorf("sax-ref browser's playwright-core: %v", err)
	}
	if sc := BrowserSidecar(); sc.Memory != BrowserMemory || sc.Image != BrowserImage {
		t.Errorf("sidecar %+v", sc)
	}
}

// wrapTar answers the copy of playwright-core for sax-ref browser.
func wrapTar(t *testing.T, next func(string, []string, sandbox.ExecOptions) (sandbox.ExecResult, error)) func(string, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	tb := playwrightTar(t)
	return func(name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if len(argv) > 0 && argv[0] == "tar" {
			return sandbox.ExecResult{Stdout: tb}, nil
		}
		return next(name, argv, opt)
	}
}

func containsStr(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// A browser that doesn't start fails the run, and its sidecar is removed.
func TestBrowserStartFails(t *testing.T) {
	b, _, spec := browserRun(t, "fake-browser-fail", sandbox.Capabilities{StrictEgress: true, Sidecars: true})
	b.exec = wrapTar(t, func(name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if len(argv) > 2 && argv[2] == "wait" {
			return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("certutil: bad CA")}, nil
		}
		return sandbox.ExecResult{}, nil
	})
	res, _ := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if res.Record == nil || !strings.Contains(res.Record.Incomplete, "certutil: bad CA") {
		t.Errorf("record %+v", res.Record)
	}
	b.mu.Lock()
	got := strings.Join(b.log, ", ")
	b.mu.Unlock()
	if !strings.HasSuffix(got, "sidecars stop") {
		t.Errorf("log %s", got)
	}
}

// A backend without sidecars can't run a browser.
func TestBrowserNeedsSidecars(t *testing.T) {
	_, _, spec := browserRun(t, "fake-browser-none", sandbox.Capabilities{StrictEgress: true})
	_, err := Run(context.Background(), spec, Hooks{Drive: startOnly})
	if err == nil || !strings.Contains(err.Error(), "has no sidecars") {
		t.Fatalf("err %v", err)
	}
}

// Only the browser's top-level navigations are fetches; over plain HTTP, Chromium sends no
// Sec-Fetch headers.
func TestBrowserFetches(t *testing.T) {
	q := func(src, method, u string, status int, h map[string][]string) rec.Request {
		return rec.Request{Event: rec.Event{Source: src}, Method: method, URL: u, Status: status, Header: h}
	}
	nav := map[string][]string{"Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}
	frame := map[string][]string{"Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"iframe"}}
	plain := map[string][]string{"Upgrade-Insecure-Requests": {"1"}, "Accept": {"text/html,application/xhtml+xml"}}
	xhr := map[string][]string{"Sec-Fetch-Mode": {"cors"}, "Sec-Fetch-Dest": {"empty"}}
	got := browserFetches([]rec.Request{
		q("browser", "GET", "https://a.test/", 200, nav),
		q("browser", "GET", "https://a.test/frame", 200, frame),
		q("browser", "GET", "http://b.test/", 200, plain),
		q("browser", "GET", "https://a.test/api", 200, xhr),
		q("browser", "GET", "https://a.test/moved", 302, nav),
		q("shell", "GET", "https://a.test/curl", 200, nav),
		q("browser", "POST", "https://a.test/form", 200, nav),
	})
	var urls []string
	for _, f := range got {
		urls = append(urls, f.URL)
		if f.Source != "browser" {
			t.Errorf("%s: source %q", f.URL, f.Source)
		}
	}
	if strings.Join(urls, " ") != "https://a.test/ http://b.test/ https://a.test/form" {
		t.Errorf("fetches %v", urls)
	}
}

func TestUntarRefusesEscapes(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644})
	tw.Close()
	if err := untar(&buf, t.TempDir()); err == nil {
		t.Error("an escaping path was extracted")
	}
}

func TestUntarRefusesLinksAndOversize(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "pkg/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	tw.Close()
	if err := untar(&buf, t.TempDir()); err == nil || !strings.Contains(err.Error(), "isn't a file") {
		t.Errorf("a symlink: %v", err)
	}
	buf.Reset()
	tw = tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "big", Typeflag: tar.TypeReg, Mode: 0o644, Size: untarMax + 1})
	if err := untar(&buf, t.TempDir()); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("oversize: %v", err)
	}
	// A size that would wrap the running total is refused before it's added.
	buf.Reset()
	tw = tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	tw.Write([]byte("a"))
	tw.WriteHeader(&tar.Header{Name: "wrap", Typeflag: tar.TypeReg, Mode: 0o644, Size: math.MaxInt64})
	if err := untar(&buf, t.TempDir()); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("a wrapping size: %v", err)
	}
}
