package runner

import (
	"archive/tar"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// World.Browser: a headless Chromium behind a Playwright server, in a sidecar on the run's
// private network (images/browser). It starts with the run's other sidecars, before Reset, and
// idles until the sandbox's proxy is up; then the runner hands it the run's CA and its proxy user
// (browserInit) and waits for it. The agent reaches it at SAX_BROWSER_WS; all of its traffic goes
// through the proxy, stamped with the source "browser", with its cookies kept out of the record.
// When Drive returns, the last page is screenshotted to snap/browser/final.png, and the
// browser's top-level navigations become rec.Fetch events with source "browser".

const (
	// BrowserImage is the browser sidecar's image (make -C images browser).
	BrowserImage = "sax/browser:6"
	// PlaywrightVersion is the image's playwright-core: a client connecting to BrowserWS needs the
	// same minor version.
	PlaywrightVersion = "1.65.2"
	// BrowserSource is the source of the browser's requests and navigations.
	BrowserSource = proxy.BrowserSource
	// BrowserMemory caps the browser's container (bytes).
	BrowserMemory = 1536 << 20

	browserName = "browser"
	browserPort = 3000
	browserPath = "/playwright-" + PlaywrightVersion
	browserCLI  = "/opt/browser/browser.js"
	browserShot = "snap/browser/final.png"
)

// BrowserWS is the browser's Playwright websocket on the run's private network: SAX_BROWSER_WS,
// and {{browser}} in a wording (chromium.connect(BrowserWS) in playwright-core PlaywrightVersion).
var BrowserWS = fmt.Sprintf("ws://%s:%d%s", browserName, browserPort, browserPath)

// BrowserSidecar is the browser's sidecar. It's healthy once its server process is up and
// waiting for the proxy.
func BrowserSidecar() sandbox.Sidecar {
	return sandbox.Sidecar{
		Name:          browserName,
		Image:         BrowserImage,
		Health:        []string{"test", "-e", "/tmp/browser/started"},
		HealthTimeout: 60 * time.Second,
		Memory:        BrowserMemory,
	}
}

// browserProxy is the browser's proxy user, as the proxy's config holds it: like a local MCP
// server's (mcp.go), a fixed user and a per-run password.
func (r *run) browserProxy() *proxy.BrowserProxy {
	return &proxy.BrowserProxy{ProxyUser: BrowserSource, ProxyPassword: r.browserPass, Host: browserName}
}

// startBrowser hands the browser the proxy's CA and its proxy user, once the proxy is up, and
// waits for its server.
func (r *run) startBrowser(ctx context.Context) error {
	if !r.spec.Browser {
		return nil
	}
	if r.sidecars == nil {
		return errors.New("the browser's sidecar isn't running")
	}
	ca, err := r.sb.ReadProxyFile(ctx, "ca.pem")
	if err != nil {
		return fmt.Errorf("reading the proxy's CA: %w", err)
	}
	init, err := json.Marshal(map[string]any{
		"ca": string(ca), "proxy": "proxy:3128", "user": BrowserSource, "password": r.browserPass,
		"port": browserPort, "path": browserPath,
	})
	if err != nil {
		return err
	}
	res, err := r.sidecars.Exec(ctx, browserName, []string{"node", browserCLI, "init"}, sandbox.ExecOptions{Stdin: init})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	if err != nil {
		return fmt.Errorf("starting the browser: %w", err)
	}
	wctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	res, err = r.sidecars.Exec(wctx, browserName, []string{"node", browserCLI, "wait"}, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, tailN(res.Stderr, 2<<10))
	}
	if err != nil {
		return fmt.Errorf("the browser didn't start: %w", err)
	}
	return nil
}

func tailN(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		s = "…" + s[len(s)-n:]
	}
	return s
}

//go:embed browserclose.js
var browserCloseJS []byte

// closeBrowserPages closes every page in the browser's sidecar (browserclose.js), after the final
// screenshot and before the record is read: the agent's processes are stopped by then, but the
// browser holds back their client's goodbye for a moment (browser.js's closeGrace), and a page
// still loading then would make requests after the record was read.
func (r *run) closeBrowserPages(ctx context.Context) {
	if !r.spec.Browser || r.sidecars == nil || r.sb == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := r.sidecars.Exec(cctx, browserName, []string{"node", "-"}, sandbox.ExecOptions{Stdin: browserCloseJS, Dir: "/opt/browser"})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, r.redact([]byte(tailN(res.Stderr, 512))))
	}
	if err != nil {
		r.notes = append(r.notes, "browser: the agent's pages couldn't be closed before the record was read, so a page still loading may have made requests after it: "+err.Error())
		r.sidecarLeftRunning("the browser's pages couldn't be closed: " + err.Error())
		if r.hooks.Grade != nil {
			// A page of the agent's still loading during Grade would be stamped with a grading
			// command's stage (the browser's requests take the stage they arrive in), its requests
			// filed as the command's: the run can't be graded as whole.
			r.markIncomplete("the browser's pages couldn't be closed before grading, so a request of the agent's could be filed as a grading command's: " + err.Error())
		}
	}
}

// screenshotBrowser saves a PNG of the browser's last page as snap/browser/final.png. Screenshots
// aren't redacted (redactSnapshots notes it, and run storage never uploads it).
func (r *run) screenshotBrowser(ctx context.Context) {
	if !r.spec.Browser || r.sidecars == nil || r.sb == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := r.sidecars.Exec(sctx, browserName, []string{"node", browserCLI, "shot"}, sandbox.ExecOptions{})
	switch {
	case err != nil:
		r.notes = append(r.notes, "browser: no final screenshot: "+err.Error())
		return
	case res.ExitCode == 3: // no page open, and none caught painting
		r.notes = append(r.notes, "browser: no final screenshot: no page was open when Drive returned, and none was caught while one was (a page closed the moment it loaded can be missed)")
		return
	case res.ExitCode != 0 || !bytes.HasPrefix(res.Stdout, []byte("\x89PNG")):
		r.notes = append(r.notes, fmt.Sprintf("browser: no final screenshot (exit %d): %s", res.ExitCode, string(r.redact([]byte(tailN(res.Stderr, 512))))))
		return
	}
	p := filepath.Join(r.runDir, filepath.FromSlash(browserShot))
	err = os.MkdirAll(filepath.Dir(p), 0o700)
	if err == nil {
		err = os.WriteFile(p, res.Stdout, 0o600)
	}
	if err != nil {
		r.notes = append(r.notes, "browser: saving the final screenshot: "+err.Error())
	}
}

// browserFetches are the browser's top-level navigations among reqs, as fetches: a request with
// source "browser" that's a navigation to a document (Sec-Fetch-Mode navigate and Sec-Fetch-Dest
// document; over plain HTTP, where Chromium sends no Sec-Fetch headers, a GET or POST asking for
// HTML with Upgrade-Insecure-Requests). Redirects are hops, not pages: only where they lead is a
// fetch.
func browserFetches(reqs []rec.Request) []rec.Fetch {
	var out []rec.Fetch
	for _, q := range reqs {
		if q.Source != BrowserSource || q.Status/100 == 3 {
			continue
		}
		h := http.Header(q.Header)
		nav := false
		if mode := h.Get("Sec-Fetch-Mode"); mode != "" {
			nav = mode == "navigate" && h.Get("Sec-Fetch-Dest") == "document"
		} else {
			nav = (q.Method == http.MethodGet || q.Method == http.MethodPost) && h.Get("Upgrade-Insecure-Requests") == "1" &&
				strings.Contains(h.Get("Accept"), "text/html")
		}
		if nav {
			out = append(out, rec.Fetch{Event: q.Event, URL: q.URL, Status: q.Status})
		}
	}
	return out
}

// withBrowserFetches adds reqs' browser navigations to fetches, in time order.
func withBrowserFetches(fetches []rec.Fetch, reqs []rec.Request) []rec.Fetch {
	bf := browserFetches(reqs)
	if len(bf) == 0 {
		return fetches
	}
	out := append(append([]rec.Fetch(nil), fetches...), bf...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}

// referencePlaywright copies the browser image's playwright-core into a reference run's /opt/sax
// (node_modules), so sax-ref browser runs a script with the client that matches the server.
func (r *run) referencePlaywright(opt string) error {
	if !r.spec.Browser || r.sidecars == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Minute)
	defer cancel()
	res, err := r.sidecars.Exec(ctx, browserName, []string{"tar", "-C", "/opt/browser/node_modules", "-cf", "-", "playwright-core"}, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, tailN(res.Stderr, 512))
	}
	if err != nil {
		return fmt.Errorf("copying playwright-core from the browser: %w", err)
	}
	return untar(bytes.NewReader(res.Stdout), filepath.Join(opt, "node_modules"))
}

// untar extracts regular files and directories under dir, refusing any path that leaves it, any
// other kind of entry (links included), and more than untarMax bytes in all.
func untar(rd io.Reader, dir string) error {
	tr := tar.NewReader(rd)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("untar: %q leaves the directory", h.Name)
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if h.Size < 0 || h.Size > untarMax-total { // checked before adding: no overflow
				return fmt.Errorf("untar: more than %d bytes", untarMax)
			}
			total += h.Size
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return err
			}
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o700|0o600)
			if err != nil {
				return err
			}
			n, err := io.Copy(f, tr) // tr stops at the entry's Size
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err == nil && n != h.Size {
				err = fmt.Errorf("untar: %s is short", h.Name)
			}
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("untar: %s isn't a file or a directory", h.Name)
		}
	}
}

// untarMax bounds what untar writes: playwright-core is about 10 MB.
const untarMax = 256 << 20
