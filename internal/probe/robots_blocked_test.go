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

// RobotsBlocked is robots.txt's refusal when robots.txt answered: a Disallow, or a 429 or 5xx that
// disallows every path; not when it got no answer, and not another refusal.
func TestRobotsBlocked(t *testing.T) {
	for refused, want := range map[string]bool{
		"robots.txt on api.x.example disallows /v1/files for sax-check":                               true,
		"robots.txt on api.x.example answered 503, which disallows every path":                        true,
		"robots.txt on api.x.example answered 0 (dial tcp: no such host), which disallows every path": false,
		"a private address": false,
		"":                  false,
	} {
		if got := RobotsBlocked(Exchange{Refused: refused}); got != want {
			t.Errorf("%q: %v, want %v", refused, got, want)
		}
	}
}

// A docs host whose robots.txt redirects to a sign-in page has no robots file: the sign-in page
// isn't read as one, and the docs root's redirect into the main host is judged by the main host's
// robots.txt, which keeps user-action agents out of it.
func TestRobotsSignInPageIsNoRobotsFile(t *testing.T) {
	signIn := page("Sign in to Acme. " + strings.Repeat("Welcome back. ", 5))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		switch {
		case host == "docs.vendor.test":
			http.Redirect(w, r, "http://vendor.test/research/docs"+r.URL.Path, http.StatusPermanentRedirect)
		case r.URL.Path == "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nAllow: /\nDisallow: /research/\n")
		case strings.HasPrefix(r.URL.Path, "/research/"):
			http.Redirect(w, r, "/auth/signin?callbackUrl=%2Fplatform", http.StatusTemporaryRedirect)
		case r.URL.Path == "/auth/signin":
			fmt.Fprint(w, signIn)
		default:
			fmt.Fprint(w, page("Acme home. "+strings.Repeat("Widgets for everyone. ", 30)))
		}
	}))
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"}})
	var r Result
	for _, x := range rep.Results {
		if x.ID == "robots_purpose" {
			r = x
		}
	}
	if r.Status != Fail || !strings.Contains(r.Summary, "Claude-User is disallowed at /research/docs/ on vendor.test") {
		t.Errorf("robots_purpose: %s %s %v", r.Status, r.Summary, r.Details)
	}
	if !strings.Contains(strings.Join(r.Details, "; "), "robots.txt on docs.vendor.test is a sign-in page") {
		t.Errorf("robots_purpose details: %v", r.Details)
	}
}

// A site that answers /robots.txt with its HTML page (an app serving one page for every path) has
// no robots file: nothing limits agents, so robots_purpose passes, saying so in its summary (a
// pass's details aren't shown), without citing it.
func TestRobotsHTMLPageAllowsEverything(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, page("Acme. "+strings.Repeat("Widgets for everyone. ", 30)))
	}))
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/"})
	for _, r := range rep.Results {
		if r.ID != "robots_purpose" {
			continue
		}
		if r.Status != Pass || len(r.Evidence) != 0 || !strings.Contains(r.Summary, "robots.txt on vendor.test is an HTML page, not a robots file") {
			t.Errorf("robots_purpose: %s %s %v %v", r.Status, r.Summary, r.Details, r.Evidence)
		}
	}
}

// A robots.txt that redirects to a host named like a sign-in host but answers a plain-text robots
// file is that file (RFC 9309 follows the redirect): only an HTML answer is a sign-in page.
func TestRobotsRedirectToTextFileIsRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		switch {
		case host == "vendor.test" && r.URL.Path == "/robots.txt":
			http.Redirect(w, r, "http://accounts.vendor.test/robots.txt", http.StatusMovedPermanently)
		case r.URL.Path == "/robots.txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "User-agent: *\nDisallow: /\n")
		default:
			fmt.Fprint(w, page("Acme. "+strings.Repeat("Widgets for everyone. ", 30)))
		}
	}))
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/"})
	for _, r := range rep.Results {
		if r.ID == "robots_purpose" && (r.Status != Fail || strings.Contains(r.Summary+strings.Join(r.Details, ";"), "not a robots file")) {
			t.Errorf("robots_purpose: %s %s %v", r.Status, r.Summary, r.Details)
		}
	}
}

// A training crawler and OpenAI's ad reviewer (OAI-AdsBot) kept out are listed, each with its
// purpose, and never judged: robots_purpose still passes. The ad reviewer is listed only where a
// group names it: not through "*" (as training crawlers are), and not when its own group allows it.
func TestRobotsListsTrainingAndAdsBlocks(t *testing.T) {
	gpt := "GPTBot (training) is disallowed at / on vendor.test"
	ads := "OAI-AdsBot (ad review) is disallowed at / on vendor.test"
	for _, c := range []struct {
		robots string
		status string
		want   []string
	}{
		{"User-agent: GPTBot\nUser-agent: OAI-AdsBot\nDisallow: /\n\nUser-agent: *\nAllow: /\n", Pass, []string{gpt, ads}},
		{"User-agent: GPTBot\nDisallow: /\n\nUser-agent: OAI-AdsBot\nAllow: /\n\nUser-agent: *\nAllow: /\n", Pass, []string{gpt}},
		{"User-agent: OAI-SearchBot\nUser-agent: ChatGPT-User\nUser-agent: Claude-SearchBot\nUser-agent: Claude-User\n" +
			"User-agent: PerplexityBot\nUser-agent: Perplexity-User\nAllow: /\n\nUser-agent: *\nDisallow: /\n", Pass, []string{gpt}},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/robots.txt" {
				fmt.Fprint(w, c.robots)
				return
			}
			fmt.Fprint(w, page("Acme. "+strings.Repeat("Widgets for everyone. ", 30)))
		}))
		rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/"})
		srv.Close()
		found := false
		for _, r := range rep.Results {
			if r.ID != "robots_purpose" {
				continue
			}
			found = true
			var listed []string
			for _, d := range r.Details {
				if strings.Contains(d, "OAI-AdsBot") || strings.Contains(d, "GPTBot") {
					listed = append(listed, d)
				}
			}
			if r.Status != c.status || !slices.Equal(listed, c.want) {
				t.Errorf("%q: robots_purpose: %s %s %q", c.robots, r.Status, r.Summary, r.Details)
			}
		}
		if !found {
			t.Fatalf("%q: no robots_purpose result", c.robots)
		}
	}
}
