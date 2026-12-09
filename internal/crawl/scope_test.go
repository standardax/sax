package crawl

import (
	"slices"
	"strings"
	"testing"
)

func TestScope(t *testing.T) {
	sc, warns, err := NewScope([]string{"acme.example"},
		[]string{"https://acme.example/", "https://docs.acme.example/start", "https://acme.example.hosted.test/docs"},
		[]string{"blog.acme.example"}, []string{"/careers"})
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "acme.example.hosted.test") {
		t.Errorf("warnings: %q", warns)
	}
	want := []string{"acme.example", "blog.acme.example", "docs.acme.example", "www.acme.example", "www.docs.acme.example"}
	if !slices.Equal(sc.Hosts(), want) {
		t.Errorf("hosts = %v, want %v", sc.Hosts(), want)
	}
	for raw, canon := range map[string]string{
		"https://WWW.Acme.Example.:443/pricing#plans": "https://www.acme.example/pricing",
		"https://acme.example":                        "https://acme.example/",
		"https://docs.acme.example/auth/tokens":       "https://docs.acme.example/auth/tokens",
		"https://docs.acme.example/guides/sso":        "https://docs.acme.example/guides/sso",
		"https://blog.acme.example/post":              "https://blog.acme.example/post",
		"https://acme.example/careers-at-acme":        "https://acme.example/careers-at-acme",
		"https://acme.example/docs/accounting":        "https://acme.example/docs/accounting",
		"HTTPS://ACME.EXAMPLE.:443/Docs/":             "https://acme.example/Docs/",
		"https://acme.example:/":                      "https://acme.example/",
		"https://acme.example/%61bout":                "https://acme.example/about",
		"https://acme.example/a%20b":                  "https://acme.example/a%20b",
	} {
		if got, ok := sc.URL(raw); !ok || got != canon {
			t.Errorf("URL(%q) = %q, %v; want %q", raw, got, ok, canon)
		}
	}
	for _, raw := range []string{
		"http://acme.example/",                // not https
		"https://acme.example:8443/",          // another port
		"https://user@acme.example/",          // userinfo
		"https://app.acme.example/",           // not a seed host
		"https://acme.example.hosted.test/",   // off domains
		"https://acme.example/?q=1",           // a query
		"https://acme.example/en/login",       // a sign-in segment
		"https://acme.example/sign_in",        // another spelling
		"https://acme.example/login.html",     // with a page suffix
		"https://acme.example/account/plan",   // account
		"https://acme.example/dashboard",      // dashboard
		"https://acme.example/community/x",    // user content
		"https://acme.example/u/someone",      // user content
		"https://acme.example/careers",        // exclude
		"https://acme.example/careers/eng",    // under exclude
		"https://acme.example/whitepaper.PDF", // an asset
		"https://acme.example/logo.svg",
		"https://acme.example/app.js",
		"https://acme.example/docs?",           // an empty query
		"https://acme.example//account",        // a doubled slash
		"https://acme.example/./account",       // a dot segment
		"https://acme.example/docs/../account", // a dot-dot segment
		"https://acme.example//blog/post",
		"https://acme.example/docs%2f..%2faccount",
		"https://acme.example/LOGIN",
		"https://acme.example/en/login.html",
		"https://acme.example/signin.php",
		"https://acme.example/robots.txt",
		"https://[::1]/",
		"https://acme.example/%6Cogin", // needless escapes decode to a denied path
		"https://acme.example/%61ccount/x",
		"https://acme.example/%75sers/bob",
		"https://acme.example/%72obots.txt",
		"https://acme.example/file%2Epdf",
		"https://acme.example/c%61reers",      // and to an excluded one
		"https://acme.example/%2e%2e/account", // an encoded dot-dot
		"https://acme.example/login;x",        // a path parameter
		"https://acme.example/account;x/settings",
		"https://acme.example/" + strings.Repeat("a", MaxURLBytes),
		"not a url\x7f",
	} {
		if got, ok := sc.URL(raw); ok {
			t.Errorf("URL(%q) in scope as %q", raw, got)
		}
	}
	if !slices.Contains(sc.Exclude(), "/careers") || !slices.Contains(sc.Exclude(), "/login") {
		t.Errorf("Exclude = %v", sc.Exclude())
	}
}

// The deny list is for subdomains: a vendor whose own domain starts with a denied label is crawled.
func TestScopeDeniedLabelIsForSubdomains(t *testing.T) {
	sc, _, err := NewScope([]string{"auth.example"}, []string{"https://auth.example/", "https://www.auth.example/docs"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sc.URL("https://www.auth.example/pricing"); !ok {
		t.Error("the vendor's own domain is out of scope")
	}
	if _, _, err := NewScope([]string{"auth.example"}, []string{"https://auth.example/"}, []string{"login.auth.example"}, nil); err == nil {
		t.Error("a denied subdomain was taken")
	}
}

func TestScopeRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		domains, seeds, include []string
	}{
		"denied include":   {[]string{"acme.example"}, []string{"https://acme.example/"}, []string{"app.acme.example"}},
		"denied www":       {[]string{"acme.example"}, []string{"https://acme.example/"}, []string{"www.login.acme.example"}},
		"include off":      {[]string{"acme.example"}, []string{"https://acme.example/"}, []string{"other.example"}},
		"include ip":       {[]string{"acme.example"}, []string{"https://acme.example/"}, []string{"192.0.2.1"}},
		"denied seed host": {[]string{"acme.example"}, []string{"https://console.acme.example/"}, nil},
		"ip seed":          {[]string{"acme.example"}, []string{"https://[2001:db8::1]/"}, nil},
		"ip domain":        {[]string{"198.51.100.7"}, []string{"https://acme.example/"}, nil},
		"no seed in scope": {[]string{"acme.example"}, []string{"https://other.example/"}, nil},
	} {
		if _, _, err := NewScope(tc.domains, tc.seeds, tc.include, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
