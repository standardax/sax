package probe

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// specSite serves a home page, a docs root and, at /openapi.json on the main host, a spec whose
// servers are servers; its API answers 401 in JSON. It counts the requests each host got.
func specSite(t *testing.T, servers string) (*httptest.Server, map[string]int) {
	t.Helper()
	hits := map[string]int{}
	var mu = make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu <- struct{}{}
		hits[strings.Split(r.Host, ":")[0]]++
		<-mu
		switch {
		case r.URL.Path == "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nAllow: /\n")
		case strings.HasPrefix(r.URL.Path, "/api"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"missing API key: send the X-Key header"}}`)
		case r.URL.Path == "/openapi.json" && strings.HasPrefix(r.Host, "vendor.test"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"openapi":"3.0.3","servers":%s,"paths":{"/widgets":{"get":{}}}}`, servers)
		case r.URL.Path == "/" || r.URL.Path == "/docs":
			fmt.Fprint(w, "<!doctype html><html><body><h1>Widgets</h1><p>"+strings.Repeat("Widgets for developers. ", 40)+"</p></body></html>")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, hits
}

func resultsOf(rep *Report) map[string]Result {
	out := map[string]Result{}
	for _, r := range rep.Results {
		out[r.ID] = r
	}
	return out
}

// sax test <domain> (FindInputs) finds the spec on the main site and takes the API from its first
// server on the vendor's own hosts: a server with {variables} or on another company's domain is
// skipped and never read, and the API checks run.
func TestFindInputsTakesTheAPIFromTheSpecsServers(t *testing.T) {
	srv, hits := specSite(t, `[{"url":"https://{region}.vendor.test/api"},{"url":"http://api.othercompany.test/api"},{"url":"/api"}]`)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://vendor.test/docs"},
		Domains: []string{"vendor.test"}, FindInputs: true})
	rs := resultsOf(rep)
	if o := want(t, rs, "openapi-findable", Fact).ObservedState; o == nil || o.OpenAPI == nil || !o.OpenAPI.Found || o.OpenAPI.Via != ViaUsualPath {
		t.Errorf("spec on the main site: %+v", o)
	}
	if rep.Target.API != "http://vendor.test/api" || rep.Target.APIFrom != APIFromSpec {
		t.Errorf("target: %+v", rep.Target)
	}
	if r := want(t, rs, "auth-error-clarity", Fact); !strings.Contains(r.Summary, "401") {
		t.Errorf("auth-error-clarity: %+v", r)
	}
	for _, id := range []string{"error_format", "default-client-ua"} {
		if rs[id].Status == NotChecked {
			t.Errorf("%s not tested: %s", id, rs[id].Summary)
		}
	}
	if hits["api.othercompany.test"] > 0 {
		t.Errorf("read another company's host: %v", hits)
	}
	for _, e := range rep.Exchanges {
		if u, _ := url.Parse(e.URL); u != nil && strings.Contains(u.Host, "othercompany") {
			t.Errorf("an exchange with another company's host: %s", e.URL)
		}
	}
}

// A spec whose only servers are another company's sends nothing there: the API checks say none
// was given or named. Without FindInputs (a config's probe) nothing is derived and the texts are
// the config's, as before.
func TestFindInputsNeverReadsAnotherCompanysServer(t *testing.T) {
	srv, hits := specSite(t, `[{"url":"http://api.othercompany.test/api"}]`)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Domains: []string{"vendor.test"}, FindInputs: true})
	rs := resultsOf(rep)
	if rep.Target.API != "" || hits["api.othercompany.test"] > 0 {
		t.Errorf("api %q, hits %v", rep.Target.API, hits)
	}
	for _, id := range []string{"auth-error-clarity", "error_format", "default-client-ua"} {
		if r := want(t, rs, id, NotChecked); r.Summary != noAPIFound {
			t.Errorf("%s: %q", id, r.Summary)
		}
	}
	if r := want(t, rs, "docs-sign-in", NotChecked); r.Summary != noDocsFound {
		t.Errorf("docs-sign-in: %q", r.Summary)
	}
	if r := want(t, rs, "no_js_text", NotChecked); r.Summary != noDocsFound {
		t.Errorf("no_js_text: %q", r.Summary)
	}

	srv2, _ := specSite(t, `[{"url":"/api"}]`)
	rep = Run(context.Background(), testClient(srv2), Target{Main: "http://vendor.test/", Domains: []string{"vendor.test"}})
	rs = resultsOf(rep)
	if rep.Target.API != "" || rep.Target.APIFrom != "" {
		t.Errorf("a config's probe derived an API: %+v", rep.Target)
	}
	for id, text := range map[string]string{"auth-error-clarity": "no API configured", "error_format": "no API host configured",
		"docs-sign-in": "no docs root configured", "no_js_text": "no docs root answered 200 with HTML",
		"default-client-ua": "the API's unauthenticated answer wasn't read"} {
		if r := want(t, rs, id, NotChecked); r.Summary != text {
			t.Errorf("%s: %q, want %q", id, r.Summary, text)
		}
	}
}

// A docs root given on a shared host (another company's) doesn't make that host's API the vendor's: the API comes
// only from the vendor's domains or the main site's own host.
func TestFindInputsDocsHostIsntTheVendorsAPI(t *testing.T) {
	srv, hits := specSite(t, `[{"url":"http://api.shared.test/api"}]`)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://shared.test/docs"},
		Domains: []string{"vendor.test"}, FindInputs: true})
	if rep.Target.API != "" || hits["api.shared.test"] > 0 {
		t.Errorf("api %q, hits %v", rep.Target.API, hits)
	}
}

// A found spec (FoundOpenAPI) is read as a usual path, never as the configured spec; a peer's probe
// (FindChooseOnly) tries no spec path on the main site.
func TestFoundOpenAPIIsntConfigured(t *testing.T) {
	srv, _ := specSite(t, `[{"url":"/api"}]`)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://www.vendor.test/", Domains: []string{"vendor.test"},
		FoundOpenAPI: "http://vendor.test/openapi.json"})
	o := want(t, resultsOf(rep), "openapi-findable", Fact).ObservedState
	if rep.SpecConfigured || rep.Spec == nil || o == nil || o.OpenAPI.Via != ViaUsualPath || o.OpenAPI.Tried != 1 {
		t.Errorf("configured %v, spec %+v, observed %+v", rep.SpecConfigured, rep.Spec, o)
	}
	rep = Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", FindChooseOnly: true})
	if o := want(t, resultsOf(rep), "openapi-findable", Fact).ObservedState; o == nil || o.OpenAPI.Tried != 0 {
		t.Errorf("a peer tried spec paths: %+v", o)
	}
}

func TestAPIFromServers(t *testing.T) {
	own := func(h string) bool {
		u, _ := url.Parse("x://" + h)
		return u.Hostname() == "vendor.test" || strings.HasSuffix(u.Hostname(), ".vendor.test")
	}
	for _, c := range []struct {
		servers  []string
		base     string
		loopback bool
		port     string
		want     string
	}{
		{[]string{"https://api.vendor.test/v1?x=1#f"}, "", false, "", "https://api.vendor.test/v1"},
		{[]string{"http://api.vendor.test/v1", "https://api.vendor.test/v2"}, "", false, "", "https://api.vendor.test/v2"},
		{[]string{"https://api.vendor.test:8443/v1"}, "", false, "", ""},
		{[]string{"https://user:pw@api.vendor.test/v1"}, "", false, "", ""},
		{[]string{"https://{env}.vendor.test/v1", "https://api.other.test/v1"}, "", false, "", ""},
		{[]string{"/v1"}, "https://docs.vendor.test/openapi.json", false, "", "https://docs.vendor.test/v1"},
		{[]string{"/v1"}, "", false, "", ""},
		{[]string{"https:///v1"}, "", false, "", ""},
		{[]string{"http://vendor.test:9999/api", "http://vendor.test:8099/api"}, "", true, "8099", "http://vendor.test:8099/api"},
	} {
		if got := APIFromServers(c.servers, c.base, c.loopback, c.port, own); got != c.want {
			t.Errorf("%v (%q): %q, want %q", c.servers, c.base, got, c.want)
		}
	}
}

// KeepPace: a client that reads a host another just read waits out the other's pace.
func TestKeepPace(t *testing.T) {
	a, b := New(Options{PerHost: time.Hour}), New(Options{PerHost: time.Hour})
	a.last["vendor.test"] = time.Now()
	b.KeepPace(a)
	if _, ok := b.last["vendor.test"]; !ok {
		t.Error("pace not carried")
	}
}
