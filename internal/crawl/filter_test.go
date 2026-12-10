package crawl

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/probe"
)

func testScope(t *testing.T) *Scope {
	t.Helper()
	sc, _, err := NewScope([]string{"acme.example"}, []string{"https://acme.example/", "https://docs.acme.example/"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func htmlPage(title, text string) []byte {
	return []byte("<!doctype html><html><head><title>" + title + "</title></head><body><main>" + text + "</main></body></html>")
}

var longText = strings.Repeat("Acme reconciles invoices for finance teams. ", 30)

// Each page's reason is the first check in the filter's order that it fails.
func TestFilterOrder(t *testing.T) {
	challenge := []byte("<html><title>Just a moment...</title>challenge-platform</html>")
	signIn := []byte("<html><body><form><input type=password name=p><button>Log in</button></form></body></html>")
	comments := append([]byte("\n  "+strings.Repeat("<!-- generated -->", 120)+"\n"), htmlPage("Late", longText)...)
	cases := []struct {
		name string
		p    Page
		want string // "" kept
	}{
		{"redirect to a sign-in host", Page{SourceURL: "https://acme.example/app", URL: "https://login.acme.example/", Status: 200, Body: htmlPage("x", longText)}, "sign_in"},
		{"redirect to a sign-in path", Page{SourceURL: "https://acme.example/settings", URL: "https://acme.example/login?next=/settings", Status: 200, Body: htmlPage("x", longText)}, "sign_in"},
		{"out of scope", Page{URL: "https://other.example/", Status: 200, Body: htmlPage("x", longText)}, "out_of_scope"},
		{"sign-in path", Page{URL: "https://acme.example/en/login", Status: 200, Body: htmlPage("x", longText)}, "out_of_scope"},
		{"challenge 200", Page{URL: "https://acme.example/a", Status: 200, Body: challenge}, "blocked"},
		{"challenge 403", Page{URL: "https://acme.example/b", Status: 403, Body: challenge}, "blocked"},
		{"challenge 0", Page{URL: "https://acme.example/c", Body: challenge}, "blocked"},
		{"404", Page{URL: "https://acme.example/d", Status: 404, Body: htmlPage("Not found", longText)}, "status"},
		{"301", Page{URL: "https://acme.example/e", Status: 301, Body: htmlPage("Moved", longText)}, "status"},
		{"html after comments, no content type", Page{URL: "https://acme.example/f", Body: comments}, ""},
		{"json labeled text", Page{URL: "https://acme.example/g", Status: 200, ContentType: "text/plain", Body: []byte(`{"a":1}`)}, "not_html"},
		{"xml no content type", Page{URL: "https://acme.example/h", Body: []byte(`<?xml version="1.0"?><rss></rss>`)}, "not_html"},
		{"binary", Page{URL: "https://acme.example/i", ContentType: "application/octet-stream", Body: []byte("\x00\x01")}, "not_html"},
		{"sign-in form, status 0", Page{URL: "https://acme.example/j", Body: signIn}, "sign_in"},
		{"markdown quoting a password field and noindex", Page{URL: "https://docs.acme.example/forms.md", Status: 200, ContentType: "text/markdown",
			Body: []byte("# Forms\n\nUse `<input type=password>` and `<meta name=robots content=noindex>`.\n")}, ""},
		{"a crawler's truncated flag skips no check", Page{URL: "https://acme.example/k", Status: 200, Truncated: true,
			Body: []byte("<html><body><div class=modal><input type=password></div>")}, "sign_in"},
		{"a crawler's truncated flag skips no sign-in prompt", Page{URL: "https://acme.example/k2", Status: 200, Truncated: true,
			Body: []byte("<html><body><p>Sign in to Acme</p></body></html>")}, "sign_in"},
		{"noindex meta", Page{URL: "https://acme.example/l", Status: 200, Body: []byte(`<html><head><meta name="robots" content="index, NOINDEX"></head><body>` + longText + `</body></html>`)}, "noindex"},
		{"none for sax-crawl", Page{URL: "https://acme.example/m", Status: 200, Body: []byte(`<html><head><meta content="none" name="sax-crawl"></head><body>` + longText + `</body></html>`)}, "noindex"},
		{"another bot's noindex", Page{URL: "https://acme.example/n", Status: 200, Body: []byte(`<html><head><meta name="googlebot" content="noindex"></head><body>` + longText + `</body></html>`)}, ""},
		{"x-robots-tag scoped", Page{URL: "https://acme.example/o", Status: 200, XRobots: "otherbot: none, sax-check: noindex", Body: htmlPage("o", longText)}, "noindex"},
		{"x-robots-tag other bot", Page{URL: "https://acme.example/p", Status: 200, XRobots: "otherbot: noindex", Body: htmlPage("p", longText)}, ""},
		{"x-robots-tag bare", Page{URL: "https://acme.example/q", Status: 200, XRobots: "noindex", Body: htmlPage("q", longText)}, "noindex"},
		{"duplicate", Page{URL: "https://ACME.example/f#top", Status: 200, Body: htmlPage("dup", longText)}, "duplicate"},
	}
	var res Result
	for _, c := range cases {
		res.Pages = append(res.Pages, c.p)
	}
	f := Filter(res, testScope(t), Limits{MaxPages: 100, MaxBytes: 32 << 20})
	got := map[string]string{}
	for _, l := range f.Lines {
		if l.Kind != "page" {
			t.Fatalf("a line of kind %q", l.Kind)
		}
	}
	if len(f.Lines) != len(cases) {
		t.Fatalf("%d lines for %d pages", len(f.Lines), len(cases))
	}
	for i, c := range cases {
		got[c.name] = f.Lines[i].Reason
		if got[c.name] != c.want {
			t.Errorf("%s: reason %q, want %q", c.name, got[c.name], c.want)
		}
	}
	kept := 0
	for _, c := range cases {
		if c.want == "" {
			kept++
		}
	}
	if len(f.Kept) != kept {
		t.Errorf("%d kept, want %d", len(f.Kept), kept)
	}
	if f.Skipped["blocked"] != 3 || f.Skipped["sign_in"] != 5 || f.Skipped["noindex"] != 4 {
		t.Errorf("skipped = %v", f.Skipped)
	}
}

// A dropped page's line holds its scheme, host and path, cleaned and cut, never its query; a kept
// page's its canonical URL and status. No body anywhere.
func TestCrawlJSONLines(t *testing.T) {
	long := "/" + strings.Repeat("a", 300)
	res := Result{Pages: []Page{
		{URL: "https://other.example" + long + "?token=s3cret#frag", Status: 200, Body: htmlPage("x", "BODYTEXT")},
		{URL: "https://acme.example/ok", Status: 200, Body: htmlPage("x", "BODYTEXT "+longText)},
		{URL: "https://acme.example/‮bad?k=v", Status: 404, Body: htmlPage("x", "BODYTEXT")},
	}}
	f := Filter(res, testScope(t), Limits{MaxPages: 10, MaxBytes: 1 << 20})
	if l := f.Lines[0]; l.Reason != "out_of_scope" || strings.Contains(l.URL, "s3cret") || strings.Contains(l.URL, "frag") || len(l.URL) > 200 || !strings.HasPrefix(l.URL, "https://other.example/aaa") {
		t.Errorf("dropped line: %+v", l)
	}
	if l := f.Lines[1]; l.URL != "https://acme.example/ok" || l.Status != 200 || l.Reason != "" {
		t.Errorf("kept line: %+v", l)
	}
	if l := f.Lines[2]; strings.ContainsRune(l.URL, '‮') || strings.Contains(l.URL, "k=v") {
		t.Errorf("dropped line not cleaned: %+v", l)
	}
	for _, l := range f.Lines {
		if strings.Contains(l.URL, "BODYTEXT") {
			t.Errorf("a body in a line: %+v", l)
		}
	}
}

// The page cap and max_mb hold on what's kept; a crawler's body over 4 MiB is cut.
func TestFilterCaps(t *testing.T) {
	var res Result
	for i := range 5 {
		res.Pages = append(res.Pages, Page{URL: "https://acme.example/p" + string(rune('a'+i)), Status: 200, Body: htmlPage("p", longText)})
	}
	f := Filter(res, testScope(t), Limits{MaxPages: 3, MaxBytes: 1 << 20})
	if len(f.Kept) != 3 || f.Skipped["over_limit"] != 2 || !f.PagesFull {
		t.Errorf("page cap: kept %d, skipped %v, full %v", len(f.Kept), f.Skipped, f.PagesFull)
	}
	size := int64(len(htmlPage("p", longText)))
	f = Filter(res, testScope(t), Limits{MaxPages: 100, MaxBytes: 2*size + 1})
	if len(f.Kept) != 2 || f.Skipped["over_limit"] != 3 || !f.BytesFull {
		t.Errorf("byte cap: kept %d, skipped %v", len(f.Kept), f.Skipped)
	}
	big := append(htmlPage("big", longText), bytes.Repeat([]byte("x"), PageMaxBody)...)
	f = Filter(Result{Pages: []Page{{URL: "https://acme.example/big", Status: 200, Body: big}}}, testScope(t), Limits{MaxPages: 1, MaxBytes: 32 << 20})
	if len(f.Kept) != 1 || len(f.Kept[0].Body) != PageMaxBody || !f.Kept[0].Truncated {
		t.Errorf("4 MiB cut: %d bytes, truncated %v", len(f.Kept[0].Body), f.Kept[0].Truncated)
	}
}

// Bodies that aren't HTML or plain text are dropped whatever they're labeled.
func TestFilterNotHTML(t *testing.T) {
	cases := map[string]Page{
		"BOM and JSON as text":       {ContentType: "text/plain; charset=utf-8", Body: []byte("\xef\xbb\xbf  {\"secret\": 1}")},
		"BOM and XML as text":        {ContentType: "text/plain", Body: []byte("\xef\xbb\xbf<?xml version=\"1.0\"?><a/>")},
		"a PDF as text":              {ContentType: "text/plain", Body: []byte("%PDF-1.7 ...")},
		"a NUL byte":                 {ContentType: "text/plain", Body: []byte("hello\x00world")},
		"empty text":                 {ContentType: "text/markdown", Body: []byte(" \n ")},
		"JSON noting html":           {ContentType: "application/json; note=html", Body: []byte(`{"a":1}`)},
		"script, no content type":    {Body: []byte("window.x = 1;")},
		"css, no content type":       {Body: []byte("body { color: red }")},
		"header tag, not head":       {Body: []byte("<header>hi</header>")},
		"an unclosed comment":        {Body: []byte("<!-- never closed <html><body>hi</body></html>")},
		"xhtml":                      {ContentType: "application/xhtml+xml", Body: htmlPage("x", longText)},
		"text with charset":          {ContentType: "text/plain; charset=utf-8", Body: []byte("Plain words about Acme.")},
		"x-markdown":                 {ContentType: "text/x-markdown", Body: []byte("# Acme\n\nWords.")},
		"html with charset":          {ContentType: "text/html; charset=utf-8", Body: htmlPage("x", longText)},
		"doctype after BOM, no type": {Body: append([]byte("\xef\xbb\xbf\n<!-- a --><!-- b -->"), htmlPage("x", longText)...)},
	}
	keep := map[string]bool{"xhtml": true, "text with charset": true, "x-markdown": true, "html with charset": true, "doctype after BOM, no type": true}
	for name, p := range cases {
		p.URL, p.Status = "https://acme.example/"+strings.ReplaceAll(name, " ", "-"), 200
		f := Filter(Result{Pages: []Page{p}}, testScope(t), Limits{MaxPages: 10, MaxBytes: 1 << 20})
		if got := len(f.Kept) == 1; got != keep[name] {
			t.Errorf("%s: kept %v, want %v (%+v)", name, got, keep[name], f.Lines)
		}
	}
}

// X-Robots-Tag and meta tags: parameterized directives aren't agents, each header line has its own
// agent, -1 is no limit, and an X-Robots-Tag noindex drops a text page too.
func TestFilterRobotsDirectives(t *testing.T) {
	for _, c := range []struct {
		name, xr, meta string
		ct             string
		drop           bool
		snip           int
		nosnip         bool
	}{
		{name: "max-snippet:0 header", xr: "max-snippet:0", snip: 0},
		{name: "max-snippet:50 header", xr: "max-snippet: 50", snip: 50},
		{name: "max-snippet:-1", xr: "max-snippet:-1", snip: -1},
		{name: "two header lines", xr: "otherbot: nofollow\nnoindex", drop: true},
		{name: "scoped then bare in one line", xr: "otherbot: noindex, nofollow", snip: -1},
		{name: "unavailable_after", xr: "unavailable_after: 2026-01-01", snip: -1},
		{name: "max-snippet then noindex", xr: "max-snippet:0, noindex", drop: true},
		{name: "another agent's list", xr: "otherbot: max-snippet:0, noindex", snip: -1},
		{name: "noindex on text", xr: "noindex", ct: "text/plain", drop: true},
		{name: "content before name", meta: `<meta content="noindex" name="ROBOTS">`, drop: true},
		{name: "meta in a script", meta: `<script>document.write('<meta name="robots" content="noindex">')</script>`, snip: -1},
		{name: "meta in a comment", meta: `<!-- <meta name="robots" content="noindex"> -->`, snip: -1},
		{name: "smallest snippet wins", meta: `<meta name="robots" content="max-snippet:80"><meta name="sax-crawl" content="max-snippet:30">`, snip: 30},
		{name: "nosnippet", meta: `<meta name="robots" content="nosnippet">`, snip: -1, nosnip: true},
	} {
		p := Page{URL: "https://acme.example/r", Status: 200, XRobots: c.xr, ContentType: c.ct,
			Body: []byte("<html><head>" + c.meta + "</head><body>" + longText + "</body></html>")}
		if c.ct != "" {
			p.Body = []byte(longText)
		}
		f := Filter(Result{Pages: []Page{p}}, testScope(t), Limits{MaxPages: 10, MaxBytes: 1 << 20})
		switch {
		case c.drop && (len(f.Kept) != 0 || f.Skipped["noindex"] != 1):
			t.Errorf("%s: not dropped: %+v", c.name, f.Lines)
		case !c.drop && len(f.Kept) != 1:
			t.Errorf("%s: dropped: %+v", c.name, f.Lines)
		case !c.drop && (f.Kept[0].MaxSnippet != c.snip || f.Kept[0].NoSnippet != c.nosnip):
			t.Errorf("%s: max-snippet %d nosnippet %v", c.name, f.Kept[0].MaxSnippet, f.Kept[0].NoSnippet)
		}
	}
}

// The byte cap is monotonic, a crawler's own skipped counts are merged, and the hosts on domains
// left out of scope are listed.
func TestFilterBytesSkippedAndHosts(t *testing.T) {
	big, small := htmlPage("big", strings.Repeat("x", 5000)), htmlPage("s", "y")
	res := Result{Skipped: map[string]int{"status": 2, "robots": 1, "bogus": 9, "noindex": -3}, Pages: []Page{
		{URL: "https://blog.acme.example/x", Status: 200, Body: small},
		{URL: "https://blog.acme.example/y", Status: 200, Body: small},
		{URL: "https://help.acme.example/z", Status: 200, Body: small},
		{URL: "https://other.example/z", Status: 200, Body: small},
		{URL: "https://acme.example/a", Status: 200, Body: big},
		{URL: "https://acme.example/b", Status: 200, Body: big},
		{URL: "https://acme.example/c", Status: 200, Body: small},
	}}
	f := Filter(res, testScope(t), Limits{MaxPages: 100, MaxBytes: int64(len(big)) + 10})
	if len(f.Kept) != 1 || f.Skipped["over_limit"] != 2 || !f.BytesFull {
		t.Errorf("bytes: kept %d, skipped %v", len(f.Kept), f.Skipped)
	}
	if f.Skipped["status"] != 2 || f.Skipped["robots"] != 1 || f.Skipped["bogus"] != 0 || f.Skipped["noindex"] != 0 {
		t.Errorf("merged: %v", f.Skipped)
	}
	if strings.Join(f.OffScopeHosts, ",") != "blog.acme.example,help.acme.example" {
		t.Errorf("off-scope hosts: %v", f.OffScopeHosts)
	}
	if l := droppedURL("ht!tp://\x7f", nil); l != "" {
		t.Errorf("an unparseable URL: %q", l)
	}
	if l := droppedURL("https://user:pw@acme.example/p?q=1#f", nil); l != "https://acme.example/p" {
		t.Errorf("userinfo kept: %q", l)
	}
}

// raceEnabled is true under the race detector (race_test.go).
var raceEnabled bool

// A body built to make a regex scan quadratic is read in linear time: well under a second, held to
// 10 s for a busy machine. The race detector slows the scan up to eightyfold, so there the limit is
// twelve times longer; a quadratic scan of this body (100000 openers, each read to the end of 2 MiB)
// takes minutes even without the race detector.
func TestFilterPathologicalBody(t *testing.T) {
	limit := 10 * time.Second
	if raceEnabled {
		limit *= 12
	}
	body := []byte("<html><head>" + strings.Repeat("<!--<script></script>", 100000) + "</head><body>" + longText + "</body></html>")
	start := time.Now()
	f := Filter(Result{Pages: []Page{{URL: "https://acme.example/slow", Status: 200, Body: body}}}, testScope(t), Limits{MaxPages: 1, MaxBytes: 32 << 20})
	Entries(f.Kept, Facts{})
	if d := time.Since(start); d > limit {
		t.Errorf("a 2 MiB page took %v, over %v", d, limit)
	}
}

// A crawler's own lines keep only a call's method, template, job, status and bytes, cleaned.
func TestCrawlerLinesRebuilt(t *testing.T) {
	ls := callLines([]Line{{Kind: "page", Method: "GET\x1b[2J", Path: "/v2/crawl/{id}", Job: "j\u202e1", URL: "https://acme.example/?token=x", Reason: "anything", Status: 200, Bytes: 9}}, nil)
	if len(ls) != 1 || ls[0] != (Line{Kind: "call", Method: "GET[2J", Path: "/v2/crawl/{id}", Job: "j1", Status: 200, Bytes: 9}) {
		t.Errorf("lines: %+v", ls)
	}
}

// A denied host (an app, a sign-in host) on a scope's domain is never offered as an include_hosts
// candidate: naming it there is refused.
func TestFilterOffScopeHostsLeaveOutDenied(t *testing.T) {
	small := htmlPage("s", "y")
	res := Result{Pages: []Page{
		{URL: "https://app.acme.example/x", Status: 200, Body: small},
		{URL: "https://login.acme.example/y", Status: 200, Body: small},
		{URL: "https://blog.acme.example/z", Status: 200, Body: small},
	}}
	f := Filter(res, testScope(t), Limits{MaxPages: 100, MaxBytes: 1 << 20})
	if strings.Join(f.OffScopeHosts, ",") != "blog.acme.example" {
		t.Errorf("off-scope hosts: %v", f.OffScopeHosts)
	}
}

// A body the service layer already cut to the page cap (and trimmed of a partial key) is read as
// cut: a sparse sign-in prompt at its start isn't taken for the whole page.
func TestFilterKeepsTheServiceCut(t *testing.T) {
	prompt := "<html><body><p>Sign in with your work account</p>"
	body := []byte(prompt + "<style>" + strings.Repeat("x", PageMaxBody-len(prompt)-100) + "</style>")
	f := Filter(Result{Pages: []Page{{URL: "https://acme.example/k", Status: 200, Body: body, Truncated: true, cut: true}}},
		testScope(t), Limits{MaxPages: 10, MaxBytes: 2 * PageMaxBody})
	if probe.SignInFormHTML(body, false) == "" {
		t.Fatal("the fixture isn't a sparse sign-in prompt read whole")
	}
	if len(f.Kept) != 1 || !f.Kept[0].Truncated {
		t.Errorf("a cut page: kept %d, skipped %v", len(f.Kept), f.Skipped)
	}
}

// window cuts back to a space whenever it cut the text, also when the cut fell before a multi-byte
// rune and left it under 4 KiB.
func TestWindowCutBeforeARune(t *testing.T) {
	s := "word " + strings.Repeat("a", 4089) + "€tail"
	if got := window(s); got != "word" {
		t.Errorf("window: %d bytes, ends %q", len(got), got[max(0, len(got)-8):])
	}
	short := strings.Repeat("b", 4094)
	if got := window(short); got != short {
		t.Errorf("an uncut text was cut: %d bytes", len(got))
	}
}
