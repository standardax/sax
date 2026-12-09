package crawl

import (
	"bytes"
	"mime"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/probe"
)

// Limits are the caps on what's kept: pages, and the bytes of their bodies.
type Limits struct {
	MaxPages int
	MaxBytes int64
}

// Kept is a page the filter kept, with what the inventory reads of it.
type Kept struct {
	URL         string // canonical
	Status      int
	ContentType string
	Body        []byte
	Truncated   bool
	HTML        bool
	// NoSnippet and MaxSnippet are its robots directives on excerpts: none, or at most MaxSnippet
	// bytes (-1: no limit).
	NoSnippet  bool
	MaxSnippet int
}

// Filtered is what Filter decided.
type Filtered struct {
	Kept    []Kept
	Skipped map[string]int
	Lines   []Line
	// PagesFull and BytesFull are whether a page was left out for the page cap or the byte cap.
	PagesFull, BytesFull bool
	// OffScopeHosts are hosts on the domains whose pages were out of scope, sorted, at most
	// maxOffScopeHosts: where include_hosts may be wanted.
	OffScopeHosts []string
}

const maxOffScopeHosts = 10

// Filter decides which of a crawler's pages are kept, the same way for every crawler, in the order
// they were returned. Each page's body is cut to PageMaxBody first (a crawler's own cut isn't
// trusted); the first check it fails names why it's left out:
//
//  1. its source URL redirected to a sign-in page (probe.ToSignIn): sign_in;
//  2. its URL isn't in scope (Scope.URL): out_of_scope;
//  3. its body is a bot wall's challenge (probe.ChallengeBody): blocked;
//  4. its status is reported and isn't 2xx: status;
//  5. it isn't HTML or plain text or Markdown (isHTML, isText): not_html;
//  6. HTML only: it's a sign-in form (probe.SignInFormHTML): sign_in;
//  7. a robots meta tag (HTML only) or its X-Robots-Tag says noindex or none: noindex;
//  8. its canonical URL was already kept: duplicate;
//  9. the page cap, or the byte cap, is reached: over_limit.
//
// The crawler's own skipped counts are added, for the reasons sax knows.
func Filter(res Result, sc *Scope, lim Limits) Filtered {
	f := Filtered{Skipped: map[string]int{}}
	for k, n := range res.Skipped {
		if slices.Contains(Reasons, k) && n > 0 {
			f.Skipped[k] += n
		}
	}
	seen, off := map[string]bool{}, map[string]bool{}
	var kept int64
	for _, p := range res.Pages {
		if len(p.Body) > PageMaxBody {
			p.Body, p.Truncated = p.Body[:PageMaxBody], true
		}
		k, why := judge(p, sc)
		switch {
		case why != "":
		case seen[k.URL]:
			why = "duplicate"
		case f.PagesFull || len(f.Kept) >= lim.MaxPages:
			why, f.PagesFull = "over_limit", true
		case f.BytesFull || kept+int64(len(p.Body)) > lim.MaxBytes:
			// Monotonic: once a page is over, every later one is, small or not.
			why, f.BytesFull = "over_limit", true
		}
		if why == "out_of_scope" {
			if u, err := url.Parse(p.URL); err == nil && hostRE.MatchString(canonHost(u.Hostname())) && sc.OnDomains(u.Hostname()) {
				off[canonHost(u.Hostname())] = true
			}
		}
		if why != "" {
			f.Skipped[why]++
			f.Lines = append(f.Lines, Line{Kind: "page", URL: droppedURL(p.URL), Status: p.Status, Reason: why})
			continue
		}
		seen[k.URL] = true
		kept += int64(len(p.Body))
		f.Kept = append(f.Kept, k)
		f.Lines = append(f.Lines, Line{Kind: "page", URL: k.URL, Status: p.Status})
	}
	for h := range off {
		f.OffScopeHosts = append(f.OffScopeHosts, h)
	}
	slices.Sort(f.OffScopeHosts)
	f.OffScopeHosts = f.OffScopeHosts[:min(len(f.OffScopeHosts), maxOffScopeHosts)]
	return f
}

// judge is checks 1 to 7 of Filter: the page as kept, or why it isn't.
func judge(p Page, sc *Scope) (Kept, string) {
	if p.SourceURL != "" && probe.ToSignIn(p.SourceURL, p.URL) {
		return Kept{}, "sign_in"
	}
	canon, ok := sc.URL(p.URL)
	switch {
	case !ok:
		return Kept{}, "out_of_scope"
	case probe.ChallengeBody(p.Body):
		return Kept{}, "blocked"
	case p.Status != 0 && (p.Status < 200 || p.Status > 299):
		return Kept{}, "status"
	}
	k := Kept{URL: canon, Status: p.Status, ContentType: p.ContentType, Body: p.Body, Truncated: p.Truncated,
		HTML: isHTML(p.Body, p.ContentType), MaxSnippet: -1}
	if !k.HTML && !isText(p.Body, p.ContentType) {
		return Kept{}, "not_html"
	}
	var directives []string
	if k.HTML {
		if probe.SignInFormHTML(p.Body, p.Truncated) != "" {
			return Kept{}, "sign_in"
		}
		directives = metaRobots(p.Body)
	}
	directives = append(directives, xRobots(p.XRobots)...)
	for _, d := range directives {
		switch {
		case d == "noindex" || d == "none":
			return Kept{}, "noindex"
		case d == "nosnippet":
			k.NoSnippet = true
		case strings.HasPrefix(d, "max-snippet:"):
			// -1 is no limit.
			if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(d, "max-snippet:"))); err == nil && n >= 0 &&
				(k.MaxSnippet < 0 || n < k.MaxSnippet) {
				k.MaxSnippet = n
			}
		}
	}
	return k, ""
}

var (
	commentRE = regexp.MustCompile(`(?s)^<!--.*?-->`)
	xmlDeclRE = regexp.MustCompile(`(?s)^<\?xml.*?\?>`)
	// htmlStartRE is how an HTML document starts, a tag's name ended by a delimiter.
	htmlStartRE = regexp.MustCompile(`(?i)^<(?:!doctype\s+html|html|head)(?:[\s/>]|$)`)
	bom         = []byte("\xef\xbb\xbf")
)

// isHTML reports whether a body is HTML: by its media type (text/html, application/xhtml+xml), else
// (no content type, as the crawl services give) by its start, past whitespace, a byte-order mark,
// comments and an XML declaration, within the first 4 KiB.
func isHTML(b []byte, contentType string) bool {
	if contentType != "" {
		media, _, _ := mime.ParseMediaType(contentType)
		return media == "text/html" || media == "application/xhtml+xml"
	}
	head := bytes.TrimPrefix(b[:min(len(b), 4096)], bom)
	for {
		head = bytes.TrimLeft(head, " \t\r\n\f")
		if m := commentRE.Find(head); m != nil {
			head = head[len(m):]
		} else if m := xmlDeclRE.Find(head); m != nil {
			head = head[len(m):]
		} else {
			break
		}
	}
	return htmlStartRE.Match(head)
}

// isText reports whether a body is plain text or Markdown worth keeping: labeled text/plain or
// Markdown, not empty, no NUL byte, not a PDF, and not starting (past a byte-order mark and spaces)
// like markup or JSON.
func isText(b []byte, contentType string) bool {
	media, _, _ := mime.ParseMediaType(contentType)
	if media != "text/plain" && media != "text/markdown" && media != "text/x-markdown" {
		return false
	}
	t := bytes.TrimLeft(bytes.TrimPrefix(b, bom), " \t\r\n\f")
	return len(t) > 0 && bytes.IndexByte(b, 0) < 0 && !bytes.HasPrefix(t, []byte("%PDF-")) && !bytes.ContainsAny(t[:1], "<{[")
}

var (
	metaRE = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	attrRE = regexp.MustCompile(`(?is)\b(name|content)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	// codeRE is an element whose content isn't markup: a meta tag inside one isn't the page's.
	codeRE    = regexp.MustCompile(`(?is)<(script|style|template)\b.*?</(?:script|style|template)\s*>|<!--.*?-->`)
	robotsFor = map[string]bool{"robots": true, "sax-check": true, "sax-crawl": true}
	// paramDirectives are directives with a parameter after a colon: never an agent's name.
	paramDirectives = map[string]bool{"max-snippet": true, "max-image-preview": true, "max-video-preview": true,
		"unavailable_after": true}
)

// metaRobots are the directives of a page's robots meta tags (robots, sax-check, sax-crawl),
// lowercased, read outside comments, scripts, styles and templates.
func metaRobots(body []byte) []string {
	var out []string
	for _, tag := range metaRE.FindAll(codeRE.ReplaceAll(body, []byte(" ")), -1) {
		var name, content string
		for _, m := range attrRE.FindAllSubmatch(tag, -1) {
			v := string(m[2]) + string(m[3]) + string(m[4])
			switch strings.ToLower(string(m[1])) {
			case "name":
				name = strings.ToLower(strings.TrimSpace(v))
			case "content":
				content = v
			}
		}
		if robotsFor[name] {
			out = append(out, splitDirectives(content)...)
		}
	}
	return out
}

// xRobots are the directives of an X-Robots-Tag (one header a line) that apply to sax: bare ones,
// and those after "sax-check:" or "sax-crawl:"; another agent's are ignored.
func xRobots(v string) []string {
	var out []string
	for _, line := range strings.Split(v, "\n") {
		agent := ""
		for _, d := range splitDirectives(line) {
			if name, rest, ok := strings.Cut(d, ":"); ok && !paramDirectives[name] && !strings.Contains(name, " ") {
				agent, d = name, strings.TrimSpace(rest)
			}
			if agent == "" || agent == "sax-check" || agent == "sax-crawl" {
				out = append(out, d)
			}
		}
	}
	return out
}

func splitDirectives(s string) []string {
	var out []string
	for _, d := range strings.Split(s, ",") {
		if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
			out = append(out, d)
		}
	}
	return out
}

// droppedURL is a dropped page's URL as crawl.json keeps it: scheme, host and path only, cleaned and
// cut at 200 bytes.
func droppedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" {
		return ""
	}
	return mcptool.CleanMax(u.Scheme+"://"+u.Host+u.EscapedPath(), 200)
}
