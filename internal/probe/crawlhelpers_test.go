package probe

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// ChallengeBody is kind's body-marker branch, with no status: kind's verdicts don't change.
func TestChallengeBody(t *testing.T) {
	for _, b := range []string{
		"<html><title>Just a moment...</title>challenge-platform</html>",
		"<html>Vercel Security Checkpoint</html>",
		"<script src=/_Incapsula_Resource?x></script>",
		"<script src=https://ct.captcha-delivery.com/c.js></script>",
		"<div id=px-captcha></div>",
	} {
		if !ChallengeBody([]byte(b)) {
			t.Errorf("not a challenge: %q", b)
		}
		for _, st := range []int{200, 403} {
			if k := kind(&Response{Status: st, Body: []byte(b)}); k != "challenge" {
				t.Errorf("kind(%d, %q) = %s", st, b, k)
			}
		}
	}
	for _, b := range []string{"<html>Just a moment...</html>", "<html>Access denied. Reference #1</html>", "<p>hello</p>"} {
		if ChallengeBody([]byte(b)) {
			t.Errorf("a challenge: %q", b)
		}
	}
	// "access denied … reference #" needs a blocking status: kind only.
	if k := kind(&Response{Status: 403, Body: []byte("<html>Access denied. Reference #1</html>")}); k != "challenge" {
		t.Errorf("kind(403, access denied) = %s", k)
	}
}

// SignInFormHTML gives no verdict on a truncated body, on both its branches; a fully read body is
// judged as signInForm judged it.
func TestSignInFormHTMLTruncated(t *testing.T) {
	pw := "<html><body><form><input type=password name=p></form></body></html>"
	prompt := "<html><body><button>Sign in with GitHub</button></body></html>"
	for _, b := range []string{pw, prompt} {
		if SignInFormHTML([]byte(b), false) == "" {
			t.Errorf("full body not a sign-in page: %q", b)
		}
		if why := SignInFormHTML([]byte(b), true); why != "" {
			t.Errorf("truncated body judged %q: %q", why, b)
		}
		if signInForm(&Response{Status: 200, Body: []byte(b), Header: map[string]string{"content-type": "text/html"}}) == "" {
			t.Errorf("signInForm changed on a full body: %q", b)
		}
		if why := signInForm(&Response{Status: 200, Body: []byte(b), Truncated: true, Header: map[string]string{"content-type": "text/html"}}); why != "" {
			t.Errorf("signInForm judged a truncated body %q", why)
		}
	}
	if SignInFormHTML([]byte("<html><body>"+strings.Repeat("Docs text. ", 100)+"<input type=password></body></html>"), false) != "" {
		t.Error("a page with its text and a sign-in box is a sign-in page")
	}
}

// home_hosts: the hosts on the config's domains the home page links to, but its own and its www.
// pair, at most 10, from the home page already read.
func TestHomeHosts(t *testing.T) {
	var links strings.Builder
	for _, h := range []string{"docs.vendor.test", "DOCS.vendor.test.", "app.vendor.test:8443", "other.test", "vendor.test", "www.vendor.test", "bad_host.vendor.test"} {
		fmt.Fprintf(&links, `<a href="https://%s/x">x</a>`, h)
	}
	links.WriteString(`<a href="/pricing">p</a><script>var a = '<a href="https://hidden.vendor.test/">';</script><!-- <a href="https://comment.vendor.test/"> -->`)
	for i := range 12 {
		fmt.Fprintf(&links, `<a href="https://h%d.vendor.test/">x</a>`, i)
	}
	home := &Response{URL: "https://vendor.test/", FinalURL: "https://www.vendor.test/", Status: 200,
		Header: map[string]string{"content-type": "text/html"}, Body: []byte("<html><body>" + strings.Repeat("Widgets. ", 80) + links.String() + "</body></html>")}
	got := homeHosts(home, []string{"vendor.test"})
	want := []string{"docs.vendor.test", "app.vendor.test", "h0.vendor.test", "h1.vendor.test", "h2.vendor.test", "h3.vendor.test",
		"h4.vendor.test", "h5.vendor.test", "h6.vendor.test", "h7.vendor.test"}
	if !slices.Equal(got, want) {
		t.Errorf("homeHosts = %v, want %v", got, want)
	}
	for name, r := range map[string]*Response{
		"a 404":         {Status: 404, Body: home.Body, Header: home.Header},
		"not HTML":      {Status: 200, Body: []byte(`{"a":"https://docs.vendor.test/"}`), Header: map[string]string{"content-type": "application/json"}},
		"sent to login": {URL: home.URL, FinalURL: "https://login.vendor.test/", Status: 200, Body: []byte(`<html><a href="https://docs.vendor.test/">d</a></html>`), Header: home.Header},
		"a sign-in form": {URL: home.URL, FinalURL: home.URL, Status: 200, Header: home.Header,
			Body: []byte(`<html><form><input type=password></form><a href="https://docs.vendor.test/">d</a></html>`)},
	} {
		if got := homeHosts(r, []string{"vendor.test"}); got != nil {
			t.Errorf("%s: %v", name, got)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && strings.HasPrefix(r.Host, "vendor.test") {
			fmt.Fprint(w, `<!doctype html><html><body>`+strings.Repeat("Widgets. ", 80)+`<a href="https://docs.vendor.test/">Docs</a><a href="/about">About</a></body></html>`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Domains: []string{"vendor.test"}})
	if !slices.Equal(rep.HomeHosts, []string{"docs.vendor.test"}) {
		t.Errorf("Run's home_hosts = %v", rep.HomeHosts)
	}
	peer := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Domains: []string{"vendor.test"}, FindChooseOnly: true})
	if peer.HomeHosts != nil {
		t.Errorf("a peer's home_hosts = %v", peer.HomeHosts)
	}
}

func TestJSONLDTypes(t *testing.T) {
	page := `<script type="application/ld+json">{"@type":"TechArticle"}</script>` +
		`<script type="application/ld+json">{"@graph":[{"@type":["BlogPosting","Article"]}]}</script>` +
		`<script type="application/ld+json">{not json</script>`
	if got := JSONLDTypes(page); !slices.Equal(got, []string{"TechArticle", "BlogPosting", "Article"}) {
		t.Errorf("JSONLDTypes = %v", got)
	}
}
