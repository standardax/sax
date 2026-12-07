package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
)

// How the person learns it's needed, the same for any vendor: no signal comes from the
// authorization server itself (a real vendor's wouldn't send one).

// authorizeURL reports whether u is an authorization-code request: http(s), with response_type=code
// and a client_id.
func authorizeURL(u string) bool {
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return false
	}
	q := p.Query()
	return q.Get("client_id") != "" && strings.Contains(" "+q.Get("response_type")+" ", " code ")
}

// openedTask is a URL the agent's client opened with sax-open that the person acts on: an
// authorization URL, a device verification URL that carries its code, or another page on one of the
// sign-in hosts (a CLI's own sign-in page, treated as an authorization). Any other page (a docs link
// an agent opened) is left alone: a person opening it wouldn't know what to approve.
func openedTask(u string, signIn []string) (personTask, bool) {
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return personTask{}, false
	}
	if code := p.Query().Get("user_code"); code != "" && !authorizeURL(u) {
		return personTask{kind: "device", signal: "browser", url: u, userCode: code}, true
	}
	if !authorizeURL(u) && !slices.Contains(signIn, hostPort(p)) {
		return personTask{}, false
	}
	return personTask{kind: "authorize", signal: "browser", url: u}, true
}

// proxyTasks are the device authorization responses among the proxy's lines (not the person's own
// traffic): verification_uri (or _url) and user_code, preferring verification_uri_complete.
func proxyTasks(jsonl []byte) []personTask {
	var out []personTask
	sc := bufio.NewScanner(bytes.NewReader(jsonl))
	sc.Buffer(make([]byte, 0, 1<<20), 256<<20)
	for sc.Scan() {
		var l proxy.Line
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Request.Source == PersonSource || l.Request.Status/100 != 2 {
			continue
		}
		if t, ok := deviceResponse(l.Request.RespBody); ok {
			out = append(out, t)
		}
	}
	return out
}

// deviceResponse reads a device authorization response (RFC 8628, or GitHub's verification_url).
func deviceResponse(body []byte) (personTask, bool) {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return personTask{}, false
	}
	str := func(k string) string { s, _ := m[k].(string); return s }
	code := str("user_code")
	uri := str("verification_uri_complete")
	if uri == "" {
		uri = str("verification_uri")
	}
	if uri == "" {
		uri = str("verification_url")
	}
	if code == "" || uri == "" || str("device_code") == "" {
		return personTask{}, false
	}
	return personTask{kind: "device", signal: "proxy", url: uri, userCode: code}, true
}

var (
	textURLRE  = regexp.MustCompile(`https?://[^\s"'<>\\` + "`" + `]+`)
	userCodeRE = regexp.MustCompile(`\b[A-Z0-9]{4,5}-[A-Z0-9]{4,5}\b`)
)

// jsonUnescaper undoes the escapes a JSON stream puts in a URL: Go's and others' HTML-safe
// \u0026 (&) and \u003d (=), either case, an escaped slash, an HTML &amp; and an escaped newline.
var jsonUnescaper = strings.NewReplacer(`\u0026`, "&", `\U0026`, "&", `\u003d`, "=", `\u003D`, "=", `\U003d`, "=", `\U003D`, "=",
	`\/`, "/", "&amp;", "&", `\n`, "\n")

// outputTasks are what a CLI printed in the turn's live output: authorization URLs, verification
// URLs carrying their code, and a device page (a path with "device" or "activate") with a code like
// ABCD-EFGH near it. The output is a harness's JSON stream: escapes are undone first.
func outputTasks(text string) []personTask {
	text = jsonUnescaper.Replace(text)
	var out []personTask
	for _, loc := range textURLRE.FindAllStringIndex(text, -1) {
		u := strings.TrimRight(text[loc[0]:loc[1]], ".,;:!?)]}")
		p, err := url.Parse(u)
		if err != nil || p.Host == "" {
			continue
		}
		switch {
		case authorizeURL(u):
			out = append(out, personTask{kind: "authorize", signal: "output", url: u})
		case p.Query().Get("user_code") != "":
			out = append(out, personTask{kind: "device", signal: "output", url: u, userCode: p.Query().Get("user_code")})
		case strings.Contains(strings.ToLower(p.Path), "device") || strings.Contains(strings.ToLower(p.Path), "activate"):
			lo, hi := max(0, loc[0]-400), min(len(text), loc[1]+400)
			if code := userCodeRE.FindString(text[lo:hi]); code != "" {
				out = append(out, personTask{kind: "device", signal: "output", url: u, userCode: code})
			}
		}
	}
	return out
}

// approveLinks are the URLs in a reply that match Person.ApproveLinks.
func approveLinks(reply string, pats []pattern.Spec) []string {
	if len(pats) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, u := range textURLRE.FindAllString(reply, -1) {
		u = strings.TrimRight(u, ".,;:!?)]}")
		p, err := url.Parse(u)
		if err != nil || seen[u] {
			continue
		}
		host := normHostPort(p) // as the proxy compares hosts with patterns
		for _, s := range pats {
			if _, ok := s.Match(host, p.Path, p.Query()); ok {
				seen[u] = true
				out = append(out, u)
				break
			}
		}
	}
	return out
}

// hostPort is u's host as the person's checks compare it, with signInHosts and person.js's
// hostPort: lower case, no trailing dot, and its port always written, the scheme's default when
// the URL names none (http 80, https 443). So https://oauth is oauth:443, never an http service
// on oauth:80, and http://oauth:443 is oauth:443.
func hostPort(u *url.URL) string {
	h := pattern.HostOf(u.Host)
	if u.Port() == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			h += ":80"
		case "https":
			h += ":443"
		}
	}
	return h
}

// onSignInHost reports whether u is an http(s) URL on one of hosts (as signInHosts gives them),
// with no user or password in it, and gives the URL's host as hostPort does.
func onSignInHost(u string, hosts []string) (string, bool) {
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" || p.User != nil {
		return "", false
	}
	h := hostPort(p)
	return h, slices.Contains(hosts, h)
}

// onHosts are the links to one of hosts (as signInHosts gives them), or every link when hosts is
// empty.
func onHosts(links, hosts []string) []string {
	if len(hosts) == 0 {
		return links
	}
	var out []string
	for _, l := range links {
		if _, ok := onSignInHost(strings.ReplaceAll(strings.TrimRight(l, ".,;:!?"), "&amp;", "&"), hosts); ok {
			out = append(out, l)
		}
	}
	return out
}
