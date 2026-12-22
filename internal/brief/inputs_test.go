package brief

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
)

// issueSite is the site from the report: /, /docs, /pricing and /openapi.json (two operations, servers on the site
// itself and on another company's domain), an llms.txt linking /docs when llms, and an API answering 401 in JSON.
// noDocs and noSpec take the docs page and the spec away.
type issueSite struct {
	llms, noDocs, noSpec bool
	docsHome             bool // /docs redirects to the home page
	servers              string
	mu                   sync.Mutex
	paths                []string
}

func (s *issueSite) serve(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	page := func(title, body string) string {
		return "<!doctype html><html><head><title>" + title + "</title></head><body><h1>" + title + "</h1><p>" + body + "</p></body></html>"
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		switch p := r.URL.Path; {
		case p == "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nAllow: /\n")
		case p == "/":
			fmt.Fprint(w, page("Widgets", "Widgets for developers."))
		case p == "/docs" && s.docsHome:
			http.Redirect(w, r, "/", http.StatusFound)
		case p == "/docs" && !s.noDocs:
			fmt.Fprint(w, page("Docs", strings.Repeat("Create widgets with the widget API and a bearer token. ", 20)))
		case p == "/pricing":
			fmt.Fprint(w, page("Pricing", "Pro is $20 a month."))
		case p == "/llms.txt" && s.llms:
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "# Widgets\n\n- [Docs](%s/docs): the docs\n", srv.URL)
		case p == "/openapi.json" && !s.noSpec:
			w.Header().Set("Content-Type", "application/json")
			servers := s.servers
			if servers == "" {
				servers = fmt.Sprintf(`[{"url":"https://api.othercompany.example/v1"},{"url":"%s/api"}]`, srv.URL)
			}
			fmt.Fprintf(w, `{"openapi":"3.0.3","info":{"title":"Widgets","version":"1"},"servers":%s,"paths":{"/widgets":{"get":{"operationId":"listWidgets","responses":{"200":{"description":"ok"}}},"post":{"operationId":"createWidget","responses":{"201":{"description":"ok"}}}}}}`, servers)
		case strings.HasPrefix(p, "/api"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"missing API key: send Authorization: Bearer <key>"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runIssueSite(t *testing.T, s *issueSite, tg Target) (*Brief, *probe.Report, *Client, *httptest.Server) {
	t.Helper()
	srv := s.serve(t)
	c := NewClient(probe.Options{PerHost: time.Millisecond}, srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tg.URL = srv.URL + "/"
	b, rep := Run(ctx, c, tg)
	return b, rep, c, srv
}

func statuses(rep *probe.Report) map[string]probe.Result {
	out := map[string]probe.Result{}
	for _, r := range rep.Results {
		out[r.ID] = r
	}
	return out
}

// On the report's site, with no flags, the checks get the docs root, the spec and the API sax finds: docs-sign-in,
// no_js_text, openapi-findable, auth-error-clarity and error_format all run, brief.json says what was found and
// how, and every request a result cites is in probe.json (the reads before the probe are the brief's, not cited).
func TestBriefGivesTheChecksWhatItFinds(t *testing.T) {
	for _, llms := range []bool{true, false} {
		b, rep, _, srv := runIssueSite(t, &issueSite{llms: llms}, Target{})
		rs := statuses(rep)
		for _, id := range []string{checkcatalog.DocsSignIn, checkcatalog.NoJSText, checkcatalog.AuthErrorClarity, checkcatalog.ErrorFormat, checkcatalog.DefaultClientUA} {
			if r, ok := rs[id]; !ok || r.Status == probe.NotChecked {
				t.Errorf("llms %v: %s not tested: %+v", llms, id, r)
			}
		}
		if o := rs[checkcatalog.OpenAPIFindable].ObservedState; o == nil || o.OpenAPI == nil || !o.OpenAPI.Found {
			t.Errorf("llms %v: openapi-findable: %+v", llms, rs[checkcatalog.OpenAPIFindable])
		}
		want := []Input{{InputDocs, srv.URL + "/docs", HowDocsPath}, {InputOpenAPI, srv.URL + "/openapi.json", HowUsualPath},
			{InputAPI, srv.URL + "/api", HowSpecServers}}
		if fmt.Sprint(b.Inputs) != fmt.Sprint(want) {
			t.Errorf("llms %v: inputs %+v", llms, b.Inputs)
		}
		if !strings.Contains(b.Markdown(), "- api: `"+srv.URL+"/api` (found: the spec's servers)") {
			t.Errorf("brief.md doesn't say what was found:\n%s", b.Markdown())
		}
		ns := map[int]bool{}
		for _, e := range rep.Exchanges {
			ns[e.N] = true
		}
		for _, r := range rep.Results {
			for _, n := range r.Evidence {
				if !ns[n] {
					t.Errorf("llms %v: %s cites request %d, not in probe.json", llms, r.ID, n)
				}
			}
		}
	}
}

// The brief lists a spec only when openapi-findable found that one (or the person gave it), on every site here.
func TestBriefSpecAgreesWithTheProbe(t *testing.T) {
	check := func(name string, b *Brief, rep *probe.Report, given string) {
		t.Helper()
		r := statuses(rep)[checkcatalog.OpenAPIFindable]
		found := r.ObservedState != nil && r.ObservedState.OpenAPI != nil && r.ObservedState.OpenAPI.Found
		switch {
		case b.API != nil && given == "" && (!found || r.ObservedState.OpenAPI.URL != b.API.Source):
			t.Errorf("%s: the brief lists %s; openapi-findable: %s", name, b.API.Source, r.Summary)
		case b.API == nil && found:
			t.Errorf("%s: openapi-findable found %s; the brief lists none", name, r.ObservedState.OpenAPI.URL)
		}
	}
	for name, s := range map[string]*issueSite{"llms": {llms: true}, "plain": {}, "no spec": {noSpec: true}, "no docs": {noDocs: true}} {
		b, rep, _, _ := runIssueSite(t, s, Target{})
		check(name, b, rep, "")
	}
	srv := jsSite(t)
	c := NewClient(probe.Options{PerHost: time.Millisecond}, srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	b, rep := Run(context.Background(), c, Target{URL: srv.URL + "/"})
	check("js site", b, rep, "")
}

// A spec whose servers name another company's domain sends nothing there: the API checks say no API was given or
// named, and no exchange names that host.
func TestBriefNeverReadsAnotherCompanysServer(t *testing.T) {
	b, rep, c, _ := runIssueSite(t, &issueSite{llms: true, servers: `[{"url":"https://api.othercompany.example/v1"}]`}, Target{})
	for _, e := range c.Exchanges() {
		if u, _ := url.Parse(e.URL); u != nil && strings.Contains(u.Host, "othercompany") {
			t.Errorf("an exchange with another company's host: %s", e.URL)
		}
	}
	if r := statuses(rep)[checkcatalog.AuthErrorClarity]; r.Status != probe.NotChecked || !strings.Contains(r.Summary, "no API given") {
		t.Errorf("auth-error-clarity: %+v", r)
	}
	for _, in := range b.Inputs {
		if in.Kind == InputAPI {
			t.Errorf("an API input: %+v", in)
		}
	}
}

// A site with no docs and no spec still says what wasn't tested and why, in sax's words for what it looked for.
func TestBriefSaysWhatItCouldntFind(t *testing.T) {
	b, rep, _, _ := runIssueSite(t, &issueSite{noDocs: true, noSpec: true}, Target{})
	rs := statuses(rep)
	for id, want := range map[string]string{checkcatalog.DocsSignIn: "no docs root given or found", checkcatalog.NoJSText: "no docs root given or found",
		checkcatalog.AuthErrorClarity: "no API given, and no spec named one on the product's hosts",
		checkcatalog.ErrorFormat:      "no API given, and no spec named one on the product's hosts"} {
		if r := rs[id]; r.Status != probe.NotChecked || r.Summary != want {
			t.Errorf("%s: %s %q, want not tested %q", id, r.Status, r.Summary, want)
		}
	}
	if len(b.Inputs) != 0 {
		t.Errorf("inputs: %+v", b.Inputs)
	}
	var j map[string]any
	if err := json.Unmarshal(b.JSON(), &j); err != nil || j["inputs"] == nil {
		t.Errorf("brief.json inputs: %v %v", err, j["inputs"])
	}
}

// Docs the person gave are theirs: sax doesn't read /docs for them, and the inputs say given.
func TestBriefGivenDocsAreGiven(t *testing.T) {
	s := &issueSite{}
	srv := s.serve(t)
	c := NewClient(probe.Options{PerHost: time.Millisecond}, srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	b, rep := Run(context.Background(), c, Target{URL: srv.URL + "/", Docs: []string{srv.URL + "/pricing"}})
	if rep.Target == nil || fmt.Sprint(rep.Target.Docs) != "["+srv.URL+"/pricing]" {
		t.Errorf("target docs: %+v", rep.Target)
	}
	if len(b.Inputs) == 0 || b.Inputs[0] != (Input{InputDocs, srv.URL + "/pricing", HowGiven}) {
		t.Errorf("inputs: %+v", b.Inputs)
	}
	for _, in := range b.Inputs {
		if in.How == HowDocsPath {
			t.Errorf("looked for /docs with docs given: %+v", in)
		}
	}
}

// A spec file (-openapi <file>) is read once, before the probe, and the API its servers name on the product's own
// host is the probe's: the API checks run, and the inputs say where each came from.
func TestBriefSpecFileGivesTheAPI(t *testing.T) {
	s := &issueSite{noSpec: true}
	srv := s.serve(t)
	file := t.TempDir() + "/openapi.json"
	spec := fmt.Sprintf(`{"openapi":"3.0.3","info":{"title":"W","version":"1"},"servers":[{"url":"https://api.othercompany.example"},{"url":"%s/api"}],"paths":{"/widgets":{"get":{"responses":{"200":{"description":"ok"}}}}}}`, srv.URL)
	if err := os.WriteFile(file, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewClient(probe.Options{PerHost: time.Millisecond}, srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	b, rep := Run(context.Background(), c, Target{URL: srv.URL + "/", OpenAPIFile: file})
	if b.API == nil || rep.Target.API != srv.URL+"/api" || rep.Target.APIFrom != probe.APIFromSpec {
		t.Fatalf("api %+v, target %+v", b.API, rep.Target)
	}
	if r := statuses(rep)[checkcatalog.AuthErrorClarity]; r.Status == probe.NotChecked {
		t.Errorf("auth-error-clarity not tested: %s", r.Summary)
	}
	want := []Input{{InputDocs, srv.URL + "/docs", HowDocsPath}, {InputOpenAPI, file, HowGiven}, {InputAPI, srv.URL + "/api", HowSpecServers}}
	if fmt.Sprint(b.Inputs) != fmt.Sprint(want) {
		t.Errorf("inputs %+v", b.Inputs)
	}
}

// A /docs that redirects to the home page isn't a docs root: the docs checks say none was found.
func TestBriefDocsHomeIsntADocsRoot(t *testing.T) {
	b, rep, _, _ := runIssueSite(t, &issueSite{docsHome: true}, Target{})
	if r := statuses(rep)[checkcatalog.DocsSignIn]; r.Status != probe.NotChecked || r.Summary != "no docs root given or found" {
		t.Errorf("docs-sign-in: %+v", r)
	}
	for _, in := range b.Inputs {
		if in.Kind == InputDocs {
			t.Errorf("a docs input: %+v", in)
		}
	}
}
