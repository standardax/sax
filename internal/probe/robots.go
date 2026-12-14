package probe

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// robotsFile is one host's robots.txt, read once (RFC 9309).
type robotsFile struct {
	Status int    // the answer's status; 0 for no answer
	Err    string // no answer
	N      int    // the exchange that read it
	groups []robotsGroup
	all    bool // allow everything (a 4xx, or something that isn't a robots file)
	// page is why the answer isn't a robots file though it answered 200 ("an HTML page", "a
	// sign-in page, <url>"): read as allowing everything, never as a robots file.
	page   string
	none   bool // disallow everything (a 5xx, a 429 or no answer)
	unread bool // a robots.txt request the envelope never sent (the cap, the deadline)
	// sitemaps are its Sitemap: lines' URLs, in order, each once.
	sitemaps []string
}

type robotsGroup struct {
	agents []string
	rules  []robotsRule
}

type robotsRule struct {
	allow bool
	path  string
}

// robots reads (once) and returns u's host's robots.txt.
func (c *Client) robots(ctx context.Context, u *url.URL) *robotsFile {
	key := u.Scheme + "://" + hostKey(u)
	c.mu.Lock()
	rf, ok := c.rob[key]
	c.mu.Unlock()
	if ok {
		return rf
	}
	rf = &robotsFile{}
	resp := c.Do(ctx, Request{URL: key + "/robots.txt", Check: "robots.txt", NoRobots: true})
	rf.N, rf.Status = resp.N, resp.Status
	switch {
	case resp.Refused != "":
		// Never sent (the cap, the deadline): nothing answered, so nothing may be read either.
		rf.unread, rf.Err, rf.none = true, resp.Refused, true
	case !resp.OK():
		rf.Err, rf.none = resp.Error+resp.Refused, true
	case resp.Status == 429 || resp.Status >= 500:
		rf.none = true
	case resp.Status >= 400:
		rf.all = true
	case looksHTML(resp.Body, resp.Header["content-type"]):
		// A page, not a robots file (a plain-text file is read wherever a redirect led).
		rf.all, rf.page = true, "an HTML page"
		if to := signInRedirect(resp); to != "" {
			rf.page = "a sign-in page, " + to
		}
	default:
		rf.groups = parseRobots(string(resp.Body))
		rf.sitemaps = robotsSitemaps(string(resp.Body))
	}
	if ctx.Err() != nil {
		return rf // cut by the deadline or an interruption: not the site's answer, so not kept
	}
	c.mu.Lock()
	c.rob[key] = rf
	c.mu.Unlock()
	return rf
}

// robotsRefuse is why robots.txt keeps the probe (and the tested token also, if any) from u, or "".
func (c *Client) robotsRefuse(ctx context.Context, u *url.URL, also string) string {
	rf := c.robots(ctx, u)
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	for _, tok := range []string{RobotsToken, also} {
		if tok == "" {
			continue
		}
		if !rf.Allows(tok, p) {
			if rf.unread {
				return fmt.Sprintf("robots.txt on %s wasn't read (%s); nothing on the host is read without it", u.Host, rf.Err)
			}
			if rf.none {
				return fmt.Sprintf("robots.txt on %s answered %d%s, which disallows every path", u.Host, rf.Status, errSuffix(rf.Err))
			}
			return fmt.Sprintf("robots.txt on %s disallows %s for %s", u.Host, p, tok)
		}
	}
	return ""
}

// RobotsBlocked reports whether the envelope refused e because the host's robots.txt, which
// answered, keeps the probe off its path: a Disallow, or a 429 or 5xx (RFC 9309: disallow
// everything). A robots.txt that got no answer is the network's failure, not the site's choice.
func RobotsBlocked(e Exchange) bool {
	r := e.Refused
	if !strings.HasPrefix(r, "robots.txt on ") {
		return false
	}
	return strings.Contains(r, " disallows ") && !strings.Contains(r, " answered 0")
}

func errSuffix(e string) string {
	if e == "" {
		return ""
	}
	return " (" + e + ")"
}

// parseRobots reads robots.txt's groups: consecutive user-agent lines, then their rules.
func parseRobots(s string) []robotsGroup {
	s = strings.TrimPrefix(s, "\ufeff") // a UTF-8 byte order mark would hide the first line's key
	var gs []robotsGroup
	var cur *robotsGroup
	inAgents := false
	for _, line := range strings.Split(s, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "user-agent":
			if !inAgents {
				gs = append(gs, robotsGroup{})
				cur = &gs[len(gs)-1]
			}
			cur.agents = append(cur.agents, strings.ToLower(v))
			inAgents = true
		case "allow", "disallow":
			inAgents = false
			if cur == nil {
				continue
			}
			cur.rules = append(cur.rules, robotsRule{allow: k == "allow", path: robotsPath(v)})
		default:
			// sitemap, crawl-delay, content-signal: not rules, and they don't end a group's agents
		}
	}
	return gs
}

// robotsSitemaps are a robots.txt's Sitemap: lines' values (outside the groups: any line,
// anywhere), in order, each once.
func robotsSitemaps(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimPrefix(s, "\ufeff"), "\n") {
		if len(out) >= maxSitemapLines {
			break
		}
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(line, ":")
		if v = strings.TrimSpace(v); ok && strings.EqualFold(strings.TrimSpace(k), "sitemap") && v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// maxSitemapLines is the most Sitemap: lines kept from one robots.txt.
const maxSitemapLines = 50

// names reports whether a group of the file names token itself, not only through "*".
func (rf *robotsFile) names(token string) bool {
	token = strings.ToLower(token)
	for _, g := range rf.groups {
		for _, a := range g.agents {
			if a == token {
				return true
			}
		}
	}
	return false
}

// Allows reports whether token may read path (with its query): the groups naming token (or "*"
// when none does) merged, the longest matching rule winning, allow on a tie.
func (rf *robotsFile) Allows(token, path string) bool {
	if rf.none {
		return false
	}
	if rf.all {
		return true
	}
	token = strings.ToLower(token)
	var rules []robotsRule
	for _, g := range rf.groups {
		for _, a := range g.agents {
			if a == token {
				rules = append(rules, g.rules...)
				break
			}
		}
	}
	if rules == nil {
		for _, g := range rf.groups {
			for _, a := range g.agents {
				if a == "*" {
					rules = append(rules, g.rules...)
					break
				}
			}
		}
	}
	best, allow := -1, true
	path = robotsPath(path)
	for _, r := range rules {
		if r.path == "" {
			continue // "Disallow:" with no path allows everything
		}
		if n, ok := robotsMatch(r.path, path); ok && (n > best || n == best && r.allow) {
			best, allow = n, r.allow
		}
	}
	return allow
}

// robotsPath is a rule's or a request's path in one form, as RFC 9309 compares them: a %XX
// escape of an unreserved character (letters, digits, "-", ".", "_", "~") decoded, and other
// escapes upper-cased ("/%7euser/%2f" is "/~user/%2F"), and bytes outside ASCII percent-encoded
// ("/café" is "/caf%C3%A9", as a request's EscapedPath writes it).
func robotsPath(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] == '%' && i+2 < len(p) && isHex(p[i+1]) && isHex(p[i+2]) {
			c := unhex(p[i+1])<<4 | unhex(p[i+2])
			if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
				b.WriteByte(c)
			} else {
				b.WriteString(strings.ToUpper(p[i : i+3]))
			}
			i += 2
			continue
		}
		if p[i] >= 0x80 {
			fmt.Fprintf(&b, "%%%02X", p[i])
			continue
		}
		b.WriteByte(p[i])
	}
	return b.String()
}

func isHex(c byte) bool { return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// robotsMatch reports whether pattern (with * and a trailing $) matches the start of path, and
// the pattern's length (its priority).
func robotsMatch(pattern, path string) (int, bool) {
	anchored := strings.HasSuffix(pattern, "$")
	pat := strings.TrimSuffix(pattern, "$")
	parts := strings.Split(pat, "*")
	pos := 0
	for i, part := range parts {
		if i == 0 {
			if !strings.HasPrefix(path, part) {
				return 0, false
			}
			pos = len(part)
			continue
		}
		j := strings.Index(path[pos:], part)
		if j < 0 {
			return 0, false
		}
		pos += j + len(part)
	}
	if anchored && pos != len(path) {
		// the last part must end the path: try matching it at the end instead
		last := parts[len(parts)-1]
		if len(parts) == 1 || !strings.HasSuffix(path, last) {
			return 0, false
		}
	}
	return len(pattern), true
}
