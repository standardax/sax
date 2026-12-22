package probe

import (
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/mcptool"
)

// passwordInputRE is a password field in a page's markup: an input whose type is password,
// quoted or not, followed by a delimiter (never type=password_hint).
var passwordInputRE = regexp.MustCompile(`(?is)<input\b[^>]*\btype\s*=\s*(?:"password"|'password'|password(?:[\s/>]))`)

// signInRedirect is where a read was sent to sign in: the first hop (or the final URL) that is a
// sign-in page, by toSignIn, cleaned for a report; "" when none is. Each hop counts, since a
// redirect the envelope refused to follow (robots.txt on the sign-in host) leaves no final URL;
// but a read that ended on a page with text to read (a round trip through a single sign-on check
// back to the docs, an authentication guide under /auth) wasn't kept out.
func signInRedirect(p *Response) string {
	to := ""
	for _, h := range p.Hops {
		if toSignIn(p.URL, h.Location) {
			to = h.Location
			break
		}
	}
	if to == "" && toSignIn(p.URL, p.FinalURL) {
		to = p.FinalURL
	}
	if to == "" || p.OK() && p.Status >= 200 && p.Status < 300 && len(visibleText(string(p.Body))) >= 500 {
		return ""
	}
	return mcptool.Clean(to)
}

// signInPromptRE is a run of a page's text that asks its reader to sign in: "Sign in to …", "Log
// in with …", "Continue with <a provider>", at the start of the run. A bare "Sign in" or "Log in"
// link doesn't match, and neither does "… to continue with this site" mid-sentence.
var signInPromptRE = regexp.MustCompile(`(?i)^(?:(?:sign|log)[ -]?in\s+(?:to|with)\b|continue\s+with\s+\w)`)

// signInForm is why a page that answered 200 is a sign-in page (SignInFormHTML); "" when it isn't
// one.
func signInForm(p *Response) string {
	if !p.OK() || p.Status != 200 || !looksHTML(p.Body, p.Header["content-type"]) {
		return ""
	}
	return SignInFormHTML(p.Body, p.Truncated)
}

// SignInFormHTML is why an HTML body is a sign-in page, read outside scripts, styles, templates
// and comments: "a password field" on a page with under 500 characters of text (a docs page with
// a sign-in box in its header has its text too), or "a sign-in prompt" on one read in full
// (truncated false) with under 300, one of whose text runs (the text between two tags) asks to
// sign in (a single sign-on button, no form); "" when it isn't one. It needs no status, so the
// crawl's filter reads it too.
func SignInFormHTML(body []byte, truncated bool) string {
	page := DropHidden(string(body))
	text := visibleText(page)
	switch {
	case passwordInputRE.MatchString(page) && len(text) < 500:
		return "a password field"
	case len(text) < 300 && !truncated:
		for _, run := range tagRE.Split(page, -1) {
			if signInPromptRE.MatchString(strings.TrimSpace(spaceRE.ReplaceAllString(html.UnescapeString(run), " "))) {
				return "a sign-in prompt"
			}
		}
	}
	return ""
}

// behindSignIn is why a docs root is behind sign-in, from generic signals only: a redirect to a
// sign-in page (toSignIn), a 401 that isn't a bot wall's challenge, a 403 that names a sign-in
// scheme (WWW-Authenticate), or a sparse page with a password field. "" when it isn't. A bare
// 403 isn't sign-in: a firewall answers so too (signInUnsure).
func behindSignIn(d *Response) string {
	if to := signInRedirect(d); to != "" {
		return fmt.Sprintf("%s redirects to a sign-in page, %s", mcptool.Clean(d.URL), to)
	}
	if !d.OK() || kind(d) == "challenge" {
		return ""
	}
	switch {
	case d.Status == 401:
		return fmt.Sprintf("%s answers 401%s", d.URL, redirectedTo(d.URL, d.FinalURL))
	case d.Status == 403 && d.Header["www-authenticate"] != "":
		return fmt.Sprintf("%s answers 403 asking for sign-in (WWW-Authenticate)%s", d.URL, redirectedTo(d.URL, d.FinalURL))
	}
	if why := signInForm(d); why != "" {
		return fmt.Sprintf("%s%s is a sign-in page (%s and little else)", d.URL, redirectedTo(d.URL, d.FinalURL), why)
	}
	return ""
}

// signInUnsure is why a docs root's answer can't tell sign-in from a firewall: a bare 403.
func signInUnsure(d *Response) string {
	if d.OK() && d.Status == 403 && kind(d) != "challenge" && behindSignIn(d) == "" {
		return fmt.Sprintf("%s answered 403%s: sign-in or a firewall; can't tell", d.URL, redirectedTo(d.URL, d.FinalURL))
	}
	return ""
}

// openDocs are the docs roots not behind sign-in: the ones whose pages, hosts and robots.txt the
// other checks read.
func (r *run) openDocs() []*Response {
	var out []*Response
	for _, d := range r.docs {
		if r.walled[d] == "" {
			out = append(out, d)
		}
	}
	return out
}

// docsWalled is the reason a docs check has nothing to read when every root it would have read
// is behind sign-in.
func (r *run) docsWalled() string {
	n := len(r.docs) - len(r.openDocs())
	if n > 1 {
		return "the docs roots are behind sign-in"
	}
	return "the docs root is behind sign-in"
}

// docsSignIn: the docs roots answer without sign-in. Agents can't sign in to read docs, so a
// root behind sign-in fails, with what to do.
func (r *run) docsSignIn() {
	res := Result{ID: checkcatalog.DocsSignIn, Stage: "Find", Hard: true}
	var walled, unsure, other []string
	open := 0
	for _, d := range r.docs {
		switch {
		case r.walled[d] != "":
			walled = append(walled, r.walled[d])
			res.Evidence = appendN(res.Evidence, d.N)
		case signInUnsure(d) != "":
			unsure = append(unsure, signInUnsure(d))
			res.Evidence = appendN(res.Evidence, d.N)
		case d.OK() && d.Status >= 200 && d.Status < 300:
			open++
			res.Evidence = appendN(res.Evidence, d.N)
		default:
			other = append(other, fmt.Sprintf("%s: %s", d.URL, statusText(d.Status, d.Error+d.Refused)))
		}
	}
	switch {
	case len(r.docs) == 0:
		res.Status, res.Summary = NotChecked, r.noInput(noDocsFound, "no docs root configured")
	case len(walled) > 0:
		res.Status = Fail
		res.Summary = "docs require sign-in: agents can't read them: " + strings.Join(walled, "; ") +
			". Publish public docs, or, if these docs are private on purpose, point sax-check at the public docs root (vendor.json's docs)"
	case len(unsure) > 0:
		res.Status, res.Summary = NotSettled, strings.Join(unsure, "; ")
	case open == 0:
		res.Status, res.Summary = NotChecked, "no docs root answered with a page: "+strings.Join(other, "; ")
	default:
		res.Status, res.Summary = Pass, "the docs roots answer without sign-in"
	}
	if res.Status == Fail {
		res.Details = append(res.Details, unsure...) // the summary names the walled roots only
	}
	res.Details = append(res.Details, other...)
	r.add(res)
}

// BehindSignIn reports whether a read is behind sign-in (behindSignIn), for the brief's guessed docs hosts: a
// yes or no, so the brief never quotes a redirect's target outside its evidence.
func BehindSignIn(d *Response) bool { return behindSignIn(d) != "" }
