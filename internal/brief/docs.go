package brief

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/probe"
)

var (
	titleRE   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	headingRE = regexp.MustCompile(`(?is)<h[1-3][^>]*>(.*?)</h[1-3]>`)
	tagRE     = regexp.MustCompile(`(?s)<[^>]*>`)
	mdLinkRE  = regexp.MustCompile(`\[([^\]\n]{0,200})\]\(([^)\s]+)\)`)
	installRE = regexp.MustCompile(`\b(npm (?:install|i)|pnpm add|yarn add|bun add|pip3? install|uv add|poetry add|go get|go install|gem install|bundle add|composer require|cargo add|dotnet add package|brew install)\s+((?:-[\w-]+\s+)*)([@\w][\w@./:-]*)`)
	deprecRE  = regexp.MustCompile(`(?i)[^.!?]{0,160}\b(deprecated|removed|legacy|sunset|no longer supported)\b[^.!?]{0,160}[.!?]?`)
)

// readMCP reads the tool lists the probe's handshake got (tools/list pages), if t names a server.
func readMCP(c *Client, t Target) *MCP {
	if t.MCP == "" {
		return nil
	}
	m := &MCP{URL: t.MCP, Tools: []Tool{}}
	c.cap.mu.Lock()
	lists := append([]*probe.Response(nil), c.cap.lists...)
	c.cap.mu.Unlock()
	seen := map[string]bool{}
	for _, r := range lists {
		if r.Status == 401 || r.Status == 403 {
			m.Note = "listing the tools asks for sign-in"
			continue
		}
		result := rpcResult(r.Body)
		if result == nil {
			continue
		}
		p, ok := mcptool.ReadPage(result)
		if !ok {
			continue
		}
		for _, tl := range mcptool.Parse(p.Tools) {
			name := word(tl.Name)
			if name == "" || seen[name] || len(m.Tools) >= MaxTools {
				continue
			}
			seen[name] = true
			out := Tool{Name: name, Title: clip(tl.Title, 80), Description: clip(tl.Description, DescChars)}
			var sch struct {
				Required []string `json:"required"`
			}
			if json.Unmarshal(tl.InputSchema, &sch) == nil {
				for _, r := range sch.Required {
					out.Required = addOnce(out.Required, word(r))
				}
			}
			out.ReadOnly, out.Destructive = tl.Annotations.ReadOnlyHint, tl.Annotations.DestructiveHint
			m.Tools = append(m.Tools, out)
		}
	}
	if len(m.Tools) == 0 && m.Note == "" {
		m.Note = "no tool list was read: the handshake didn't complete, or the server lists none (the probe's results say which)"
	}
	return m
}

// rpcResult is a JSON-RPC answer's result: from a JSON body, or the first SSE data line holding one.
func rpcResult(body []byte) json.RawMessage {
	try := func(b []byte) json.RawMessage {
		var m struct {
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(bytes.TrimSpace(b), &m) == nil && len(m.Result) > 0 {
			return m.Result
		}
		return nil
	}
	if r := try(body); r != nil {
		return r
	}
	for _, l := range bytes.Split(body, []byte("\n")) {
		if d, ok := bytes.CutPrefix(bytes.TrimSpace(l), []byte("data:")); ok {
			if r := try(d); r != nil {
				return r
			}
		}
	}
	return nil
}

// readDocs reads llms.txt (what the probe read, at the site's root and the docs roots) and up to
// MaxPages docs pages on the product's own hosts: what the probe read first, then the links
// llms.txt lists and the docs roots given.
//
// With discovery (d, nil for none), the docs hosts it found (found) are read as docs roots after the given
// ones, and llms.txt there and at the URLs robots.txt named (hinted) is read through d, within its cap.
//
// The static probe's own record (read: the llms.txt files it read, where each landed) is the source of truth for which
// exist: those are read too, from what it read, so the brief never says "none" beside a probe that found one (the probe
// asks where the home page landed, example.com/ moving to www.example.com/, and the given URLs may never lead there).
// landed is the host the home page landed on (""), whose pages llms.txt lists are the product's too.
func readDocs(ctx context.Context, c *Client, t Target, domains []string, notes *[]string, d *discovery, found, hinted, read []string,
	landed string) ([]LLMSFile, []Page) {
	llms := []LLMSFile{}
	var queue []string
	roots := append(append([]string{t.URL}, t.Docs...), found...)
	var cands []string
	for _, root := range roots {
		u, err := url.Parse(root)
		if err != nil || u.Host == "" {
			continue
		}
		for _, p := range []string{"/llms.txt", strings.TrimRight(u.Path, "/") + "/llms.txt"} {
			cands = append(cands, u.Scheme+"://"+u.Host+p)
		}
	}
	discovered := map[string]bool{}
	byDiscovery := map[string]bool{} // pages only discovery led to: read within its cap
	for _, r := range found {
		if u, err := url.Parse(r); err == nil {
			discovered[u.Scheme+"://"+u.Host+"/llms.txt"] = true
		}
	}
	for _, h := range hinted {
		discovered[h] = true
	}
	// The probe's files after the roots' (their order as before): a root the probe never asked is skipped (not captured),
	// and a file read at two URLs is read once (where it landed).
	cands = uniqStrings(append(append(cands, hinted...), read...))
	for _, lu := range cands {
		if hasLLMS(llms, lu) {
			continue
		}
		r := c.cap.get(lu)
		if r == nil && d != nil && discovered[lu] {
			r = d.get(lu, "brief-docs", probe.PageMaxBody)
		}
		if r == nil {
			continue
		}
		// The probe's own test of an llms.txt (a 200 that isn't a page), so both read the same files.
		if r.Status != 200 || probe.LooksHTML(r.Body, r.Header["content-type"]) {
			continue
		}
		// Where it landed: a file asked for at two URLs (one redirecting to the other) is read once.
		at := lu
		if r.FinalURL != "" {
			at = r.FinalURL
		}
		if hasLLMS(llms, at) {
			continue
		}
		f := LLMSFile{URL: at, Links: []Link{}}
		for _, m := range mdLinkRE.FindAllStringSubmatch(string(r.Body), 200) {
			abs := absolute(at, m[2])
			if abs == "" {
				continue
			}
			f.Links = append(f.Links, Link{Title: clip(m[1], 120), URL: abs})
			queue = append(queue, abs)
			if discovered[lu] {
				byDiscovery[abs] = true
			}
		}
		llms = append(llms, f)
	}
	given := append([]string{t.URL}, t.Docs...) // the person's own: read wherever they are
	queue = append(append(append([]string{}, given...), found...), queue...)
	pages := []Page{}
	seen := map[string]bool{}
	for i, u := range queue {
		if len(pages) >= MaxPages || ctx.Err() != nil {
			break
		}
		if !c.local && strings.HasPrefix(u, "http://") {
			u = "https://" + strings.TrimPrefix(u, "http://") // as an agent's fetch tool reads it
		}
		if seen[u] || (i >= len(given) && !ownHost(u, domains) && !sameHost(u, landed)) || strings.HasSuffix(u, ".txt") || strings.HasSuffix(u, ".json") ||
			strings.HasSuffix(u, ".yaml") || strings.HasSuffix(u, ".yml") {
			continue
		}
		seen[u] = true
		r := c.cap.get(u)
		if r == nil && d != nil && (byDiscovery[u] || slices.Contains(found, u)) {
			if r = d.get(u, "brief-docs", probe.PageMaxBody); r == nil {
				continue
			}
		}
		if r == nil {
			r = c.Do(ctx, probe.Request{URL: u, Check: "brief-docs", MaxBody: probe.PageMaxBody})
		}
		if !r.OK() || r.Status != 200 {
			continue
		}
		pages = append(pages, readPage(u, r.Body))
	}
	if len(llms) == 0 {
		*notes = append(*notes, "no llms.txt was found at the site's root or the docs roots")
	}
	return llms, pages
}

// sameHost reports whether u is on host (with its port, as a URL's Host), "" for none.
func sameHost(u, host string) bool {
	p, err := url.Parse(u)
	return err == nil && host != "" && strings.EqualFold(p.Host, host)
}

func hasLLMS(l []LLMSFile, u string) bool {
	for _, f := range l {
		if f.URL == u {
			return true
		}
	}
	return false
}

func looksHTML(b []byte) bool {
	t := bytes.ToLower(bytes.TrimSpace(b))
	return bytes.HasPrefix(t, []byte("<!doctype")) || bytes.HasPrefix(t, []byte("<html"))
}

// readPage keeps a page's title, headings, the start of its visible text, the install commands
// it shows and what it calls deprecated.
func readPage(u string, body []byte) Page {
	s := string(body)
	p := Page{URL: u, Headings: []string{}, Installs: []string{}, Deprecated: []string{}}
	if m := titleRE.FindStringSubmatch(s); m != nil {
		p.Title = clip(html.UnescapeString(tagRE.ReplaceAllString(m[1], " ")), 120)
	}
	for _, m := range headingRE.FindAllStringSubmatch(s, 40) {
		if h := clip(html.UnescapeString(tagRE.ReplaceAllString(m[1], " ")), 120); h != "" && len(p.Headings) < 20 {
			p.Headings = addOnce(p.Headings, h)
		}
	}
	text := probe.VisibleText(s)
	if !looksHTML(body) {
		text = strings.Join(strings.Fields(s), " ") // markdown or plain text
	}
	p.Excerpt = clip(text, ExcerptChars)
	for _, m := range installRE.FindAllStringSubmatch(text, 20) {
		p.Installs = addOnce(p.Installs, m[1]+" "+pkgWord(m[3]))
	}
	for _, m := range deprecRE.FindAllString(text, 5) {
		p.Deprecated = addOnce(p.Deprecated, clip(m, 240))
	}
	return p
}

// pkgWord is a package name as an install line shows it: word's characters, '@' and '/'.
func pkgWord(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.@/", r)) {
			b.WriteRune(r)
		}
		if b.Len() >= 100 {
			break
		}
	}
	return b.String()
}

// absolute is ref resolved against base, http(s) only, without a fragment; "" otherwise.
func absolute(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	u, err := b.Parse(strings.TrimSpace(ref))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return ""
	}
	u.Fragment = ""
	return u.String()
}

// ownHost reports whether u is on one of the product's domains (or a subdomain), or on the
// loopback target itself.
func ownHost(u string, domains []string) bool {
	p, err := url.Parse(u)
	if err != nil {
		return false
	}
	h := strings.ToLower(p.Hostname())
	for _, d := range domains {
		d = strings.ToLower(d)
		if h == d || strings.HasSuffix(h, "."+d) || h == "www."+d {
			return true
		}
	}
	return false
}
