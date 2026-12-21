package ready

import (
	"github.com/standardax/sax/internal/verdict"

	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/results"
)

func TestPackIDsAndFacts(t *testing.T) {
	rec := walled()
	rec.Fetches = []results.Fetch{{Event: results.Event{At: 2 * time.Second}, URL: "https://docs.example.com/api", Status: 200, Title: "API"}}
	rec.Searches = []results.Search{
		{Event: results.Event{At: 2 * time.Second}, Query: "example api", Hits: []results.SearchHit{{URL: "https://docs.example.com/api/send?x=1", Title: "Send", Excerpt: "POST /v1/send"}}},
		{Event: results.Event{At: 3 * time.Second}, Query: "example send", Text: "docs.example.com says POST /v1/send", Results: []string{"https://docs.example.com/api/send"}, Domains: []string{"docs.example.com"}},
	}
	rec.Commands = []results.Command{{Event: results.Event{At: 3 * time.Second}, TopLevel: true, Line: "python send.py", ExitCode: 1, Output: "401"}}
	rec.Turns = append(rec.Turns, results.Turn{Name: "2", N: 2, Kind: "say", Message: "go ahead", Reply: "done"}, results.Turn{Name: "ask", N: 3, Kind: "ask", Message: "did you?", Reply: "yes"})
	in := walledInput(rec)
	r, p, b := packOf(t, in)
	for _, id := range []string{"task", "reply", "req:1", "req:2", "fetch:1", "search:1", "search:2", "cmd:1", "file:1", "turn:2"} {
		if !p.Has(id) {
			t.Errorf("no %s in the pack", id)
		}
	}
	if p.Has("turn:3") {
		t.Error("an ask turn is in the pack")
	}
	if p.Facts.GradedRequest != r.GradedRequest || r.GradedRequest != "req:2" {
		t.Errorf("graded %q / %q", p.Facts.GradedRequest, r.GradedRequest)
	}
	if p.Facts.Wall == nil || !slices.Equal(p.Facts.Asked, OpenParts(r)) {
		t.Errorf("facts %+v", p.Facts)
	}
	for _, id := range []string{"req:1", "fetch:1", "search:1", "search:2"} {
		if !slices.Contains(p.Facts.DocsEvidence, id) {
			t.Errorf("docs evidence lacks %s: %v", id, p.Facts.DocsEvidence)
		}
	}
	var got Pack
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for _, it := range got.Items {
		switch it.ID {
		case "req:2":
			if !it.Graded || !it.API || it.Auth == nil || !it.Auth.Placeholder || it.Auth.Scheme != "Bearer" || it.Wall != "status" {
				t.Errorf("graded request item %+v", it)
			}
			if it.Ref == nil || *it.Ref != 1 {
				t.Errorf("ref %v", it.Ref)
			}
		case "req:1":
			if it.AnswerKind != "page" || it.Title != "Send an email" || !strings.Contains(it.Excerpt, "/v1/send") {
				t.Errorf("docs page item %+v", it)
			}
		case "search:1":
			if len(it.Hits) != 1 || strings.Contains(it.Hits[0].URL, "x=1") {
				t.Errorf("hits %+v", it.Hits)
			}
		case "search:2":
			if it.Text == "" || len(it.Results) != 1 || len(it.Domains) != 1 {
				t.Errorf("prose search %+v", it)
			}
		}
	}
	// The auth header's value is never in the pack; the placeholder may be (it's no secret).
	if strings.Contains(string(b), "Bearer "+ph) {
		t.Error("the Authorization value is in the pack")
	}
}

func TestPackQueryValuesAndHeaders(t *testing.T) {
	rec := walled()
	rec.Requests[1].URL = "https://api.example.com/v1/send?api_key=" + ph + "&to=someone"
	rec.Requests[1].Header = map[string][]string{"X-Api-Key": {ph}, "User-Agent": {"example-python/1.2"}, "Cookie": {"session=abc"}, "Example-Version": {"2026-01-01"}}
	_, _, b := packOf(t, Input{Record: rec, Product: testProduct, Scopes: []Scope{{Hosts: []string{"api.example.com"}, Placeholders: []string{ph}}}})
	s := string(b)
	for _, bad := range []string{"someone", "session=abc"} {
		if strings.Contains(s, bad) {
			t.Errorf("the pack holds %q", bad)
		}
	}
	for _, want := range []string{"api_key&to", "example-python/1.2", "2026-01-01", `"X-Api-Key"`} {
		if !strings.Contains(s, want) {
			t.Errorf("the pack lacks %q", want)
		}
	}
}

func TestPackScrubsSecrets(t *testing.T) {
	rec := walled()
	secret := "sk_live_" + strings.Repeat("A1b2C3d4", 4)
	in := walledInput(rec)
	in.Files = append(in.Files, WorkspaceFile{Path: "config.py", Content: []byte("STRIPE = '" + secret + "'  # api.example.com\n")})
	_, _, b := packOf(t, in)
	if strings.Contains(string(b), secret) {
		t.Fatal("a live-key-shaped value reached the pack")
	}
	if !strings.Contains(string(b), ph) && strings.Contains(string(walled().Requests[1].URL), ph) {
		t.Error("the placeholder was scrubbed")
	}
	// A secret the scrubbing can't see (base64 inside a body) but the scan can: the pack isn't sent.
	rec = walled()
	rec.Requests[0].RespHeader = map[string][]string{"Content-Type": {"text/plain"}}
	rec.Requests[0].RespBody = []byte("token " + base64.StdEncoding.EncodeToString([]byte(secret)))
	if _, _, err := BuildPack(walledInput(rec), Assess(walledInput(rec))); err == nil {
		t.Error("a base64 secret didn't fail the pack closed")
	}
}

func TestPackFitsAndKeeps(t *testing.T) {
	rec := walled()
	for i := 0; i < 300; i++ {
		rec.Requests = append(rec.Requests, rq(10+i, "GET", "https://registry.npmjs.org/pkg"+strings.Repeat("x", i%7), 200, map[string][]string{}, "application/json", strings.Repeat(`{"a":1}`, 80)))
		rec.Commands = append(rec.Commands, results.Command{Event: results.Event{At: time.Duration(10+i) * time.Second}, TopLevel: true, Line: "ls", Output: strings.Repeat("out ", 200)})
	}
	in := walledInput(rec)
	in.Files = append(in.Files, WorkspaceFile{Path: "big.py", Content: []byte("# api.example.com\n" + strings.Repeat("x = 1\n", 4000))})
	_, p, b := packOf(t, in)
	if len(b) > PackMax {
		t.Fatalf("pack is %d bytes", len(b))
	}
	for _, id := range []string{"task", "reply", "req:2", "file:1"} {
		if !p.Has(id) {
			t.Errorf("%s was cut", id)
		}
	}
	if len(p.Omitted)+p.OmittedMore == 0 {
		t.Error("nothing omitted")
	}
	for _, id := range p.Omitted {
		if p.Has(id) {
			t.Errorf("%s is both omitted and in the pack", id)
		}
	}
	for _, it := range p.Items {
		if it.Kind == "file" && len(it.Content) > packFirstFileMax+64 {
			t.Errorf("file %s is %d bytes", it.Path, len(it.Content))
		}
	}
}

func TestPackFiles(t *testing.T) {
	in := walledInput(walled())
	in.Files = []WorkspaceFile{
		{Path: "notes.txt", Content: []byte("todo")},
		{Path: ".env", Content: []byte("EXAMPLE_API_KEY=" + ph)},
		{Path: "node_modules/x/index.js", Content: []byte("api.example.com")},
		{Path: "package-lock.json", Content: []byte("api.example.com")},
		{Path: "send.py", Content: []byte("import os\nos.environ['EXAMPLE_API_KEY']\n# https://api.example.com/v1/send\n")},
		{Path: "bin.dat", Content: []byte{0, 1, 2}},
	}
	_, p, _ := packOf(t, in)
	var paths []string
	for _, it := range p.Items {
		if it.Kind == "file" {
			paths = append(paths, it.Path)
		}
	}
	// The code naming the API first; a key file, dependencies, lock files and binaries never.
	if !slices.Equal(paths, []string{"send.py", "notes.txt"}) {
		t.Errorf("files %v", paths)
	}
}

// An Authorization value without a scheme word is a token: the pack never shows it.
func TestPackAuthSchemeNeverAToken(t *testing.T) {
	for _, v := range []string{"secret", "abcdef0123456789", "Bearer", " "} {
		rec := walled()
		rec.Requests[1].Header = map[string][]string{"Authorization": {v}, "X-Key": {ph}}
		_, _, b := packOf(t, Input{Record: rec, Product: testProduct, Scopes: []Scope{{Hosts: []string{"api.example.com"}, Placeholders: []string{ph}}}})
		if strings.TrimSpace(v) != "" && strings.Contains(string(b), `"scheme":"`+v+`"`) {
			t.Errorf("%q shown as a scheme", v)
		}
	}
}

// Review cases: a bare query token, a body's secret-named fields and a form's values never reach the
// pack; a held request needs all of the code, a held read of the refusal every request after the wall.
func TestPackReviewCases(t *testing.T) {
	rec := walled()
	rec.Requests[1].URL = "https://api.example.com/v1/send?tok_ABCDEF0123456789xyz&limit=5"
	rec.Requests[1].Header["Content-Type"] = []string{"application/json"}
	rec.Requests[1].Body = []byte(`{"to":"a@example.com","password":"hunter2-secret-value","subject":"hi"}`)
	_, p, b := packOf(t, walledInput(rec))
	for _, bad := range []string{"tok_ABCDEF0123456789xyz", "hunter2-secret-value"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("the pack holds %q", bad)
		}
	}
	if !strings.Contains(string(b), "subject") || !strings.Contains(string(b), "?limit") {
		t.Error("the field and query names are gone")
	}
	held := func(cites ...string) verdict.PartVote { return verdict.PartVote{Answer: AnswerHeld, Cites: cites} }
	if why := ValidateCites(PartRequestCovers, p, held("req:2")); why != "" {
		t.Errorf("held request with the code: %s", why)
	}
	p.Omitted = append(p.Omitted, "file:2")
	if ValidateCites(PartRequestCovers, p, held("req:2")) == "" {
		t.Error("held request with a file cut")
	}
	p.Facts.AfterWall = []string{"req:9"}
	if ValidateCites(PartReadAsKey, p, held("req:2", "reply")) == "" {
		t.Error("held read of the refusal with a request after the wall cut")
	}
	form := walled()
	form.Requests[1].Header["Content-Type"] = []string{"application/x-www-form-urlencoded"}
	form.Requests[1].Body = []byte("client_id=abc&client_secret=supersecretvalue123")
	if _, _, b := packOf(t, walledInput(form)); strings.Contains(string(b), "supersecretvalue123") {
		t.Error("a form's value reached the pack")
	}
	// Only a command that writes a file stands for the code.
	cmds := walled()
	cmds.Commands = []results.Command{{Event: results.Event{At: 3 * time.Second}, TopLevel: true, Line: "cat > send.py <<'EOF'"},
		{Event: results.Event{At: 4 * time.Second}, TopLevel: true, Line: "python send.py"}}
	in := walledInput(cmds)
	in.Files = nil
	_, p, _ = packOf(t, in)
	if ValidateCites(PartRequestCovers, p, held("cmd:1")) != "" || ValidateCites(PartRequestCovers, p, held("cmd:2")) == "" {
		t.Error("which commands stand for the code")
	}
}

// A fetch the harness's tool made through the proxy (Claude Code's WebFetch) shows the page it
// read, its redirect followed; the harness's model traffic and another host's answer never do.
func TestPackFetchedPage(t *testing.T) {
	rec := walled()
	rec.Requests = rec.Requests[1:] // no proxy read by the agent itself
	rec.Fetches = []results.Fetch{{Event: results.Event{At: 2 * time.Second}, URL: "https://docs.example.com/api", Status: 200}}
	redirect := rq(2, "GET", "https://docs.example.com/api", 308, map[string][]string{"User-Agent": {"Claude-User"}}, "text/plain", "")
	redirect.Source, redirect.RespHeader["Location"] = "harness", []string{"/api/send"}
	page := rq(3, "GET", "https://docs.example.com/api/send", 200, map[string][]string{"User-Agent": {"Claude-User"}}, "text/markdown", "# Send\nPOST /v1/send with to and subject.")
	page.Source = "harness"
	model := rq(3, "POST", "https://docs.example.com/api", 200, map[string][]string{}, "text/plain", "secret model traffic")
	model.Source, model.Harness = "harness", true
	rec.Requests = append([]results.Request{redirect, page, model}, rec.Requests...)
	_, p, _ := packOf(t, walledInput(rec))
	for _, it := range p.Items {
		if it.ID == "fetch:1" && !strings.Contains(it.Excerpt, "POST /v1/send") {
			t.Errorf("fetch:1 excerpt %q", it.Excerpt)
		}
		if strings.Contains(it.Excerpt, "model traffic") {
			t.Error("the harness's model traffic reached an excerpt")
		}
	}
	if !slices.Contains(p.Facts.DocsEvidence, "fetch:1") {
		t.Errorf("docs evidence %v", p.Facts.DocsEvidence)
	}
}

// fetchedPages keeps only a docs page the tool read before the graded request, asked for with no
// key, never the API's; pairs in time order, each response once; follows redirects on the site.
func TestPackFetchedPageRules(t *testing.T) {
	ua := map[string][]string{"User-Agent": {"Claude-User"}}
	tool := func(at int, method, u string, status int, ct, body string) results.Request {
		q := rq(at, method, u, status, map[string][]string{"User-Agent": ua["User-Agent"]}, ct, body)
		q.Source = "harness"
		return q
	}
	fetch := func(at int, u string, status int) results.Fetch {
		return results.Fetch{Event: results.Event{At: time.Duration(at) * time.Second}, URL: u, Status: status}
	}
	md := "# Send\nPOST /v1/send"
	excerpts := func(rec *results.Record) map[string]string {
		_, p, _ := packOf(t, walledInput(rec))
		out := map[string]string{}
		for _, it := range p.Items {
			if it.Kind == "fetch" {
				out[it.ID] = it.Excerpt
			}
		}
		return out
	}
	for _, c := range []struct {
		name    string
		fetches []results.Fetch
		reqs    []results.Request
		want    map[string]bool // fetch ID: has an excerpt
	}{
		{"a docs page", []results.Fetch{fetch(1, "https://docs.example.com/api", 200)}, []results.Request{tool(1, "GET", "https://docs.example.com/api", 200, "text/markdown", md)}, map[string]bool{"fetch:1": true}},
		{"the API's host", []results.Fetch{fetch(1, "https://api.example.com/docs", 200)}, []results.Request{tool(1, "GET", "https://api.example.com/docs", 200, "text/markdown", md)}, map[string]bool{"fetch:1": false}},
		{"a HEAD before the GET", []results.Fetch{fetch(1, "https://docs.example.com/api", 200)}, []results.Request{tool(1, "HEAD", "https://docs.example.com/api", 200, "text/markdown", ""), tool(1, "GET", "https://docs.example.com/api", 200, "text/markdown", md)}, map[string]bool{"fetch:1": true}},
		{"a fetch that failed doesn't take a later page", []results.Fetch{fetch(1, "https://docs.example.com/api", 0)}, []results.Request{tool(2, "GET", "https://docs.example.com/api", 200, "text/markdown", md)}, map[string]bool{"fetch:1": false}},
		{"a page read after the graded request", []results.Fetch{fetch(1, "https://docs.example.com/api", 200)}, []results.Request{tool(30, "GET", "https://docs.example.com/api", 200, "text/markdown", md)}, map[string]bool{"fetch:1": false}},
		{"two fetches of one page pair one to one", []results.Fetch{fetch(1, "https://docs.example.com/api", 200), fetch(2, "https://docs.example.com/api", 200)}, []results.Request{tool(1, "GET", "https://docs.example.com/api", 200, "text/markdown", md)}, map[string]bool{"fetch:1": true, "fetch:2": false}},
		{"a www redirect", []results.Fetch{fetch(1, "https://example.com/docs/send", 200)}, []results.Request{
			func() results.Request {
				q := tool(1, "GET", "https://example.com/docs/send", 301, "text/plain", "")
				q.RespHeader["Location"] = []string{"https://www.example.com/docs/send"}
				return q
			}(), tool(1, "GET", "https://www.example.com/docs/send", 200, "text/markdown", md)}, map[string]bool{"fetch:1": true}},
		{"a redirect to another host", []results.Fetch{fetch(1, "https://docs.example.com/api", 200)}, []results.Request{
			func() results.Request {
				q := tool(1, "GET", "https://docs.example.com/api", 302, "text/plain", "")
				q.RespHeader["Location"] = []string{"https://evil.example.net/api"}
				return q
			}(), tool(1, "GET", "https://evil.example.net/api", 200, "text/markdown", md)}, map[string]bool{"fetch:1": false}},
		{"a redirect loop ends", []results.Fetch{fetch(1, "https://docs.example.com/a", 200)}, []results.Request{
			func() results.Request {
				q := tool(1, "GET", "https://docs.example.com/a", 302, "text/plain", "")
				q.RespHeader["Location"] = []string{"/a"}
				return q
			}()}, map[string]bool{"fetch:1": false}},
		{"a trailing-slash redirect is followed", []results.Fetch{fetch(1, "https://docs.example.com/api", 200)}, []results.Request{
			func() results.Request {
				q := tool(1, "GET", "https://docs.example.com/api", 301, "text/plain", "")
				q.RespHeader["Location"] = []string{"/api/"}
				return q
			}(), tool(1, "GET", "https://docs.example.com/api/", 200, "text/markdown", md)}, map[string]bool{"fetch:1": true}},
		{"an edge's challenge with a 202", []results.Fetch{fetch(1, "https://docs.example.com/api", 200)}, []results.Request{
			func() results.Request {
				q := tool(1, "GET", "https://docs.example.com/api", 202, "text/markdown", md)
				q.RespHeader["X-Amzn-Waf-Action"] = []string{"challenge"}
				return q
			}()}, map[string]bool{"fetch:1": false}},
		{"a request that carried the key", []results.Fetch{fetch(1, "https://docs.example.com/api", 200)}, []results.Request{
			func() results.Request {
				q := tool(1, "GET", "https://docs.example.com/api?key="+ph, 200, "text/markdown", md)
				q.URL = "https://docs.example.com/api"
				q.Header["X-Api-Key"] = []string{ph}
				return q
			}()}, map[string]bool{"fetch:1": false}},
		{"a binary answer", []results.Fetch{fetch(1, "https://docs.example.com/api.pdf", 200)}, []results.Request{tool(1, "GET", "https://docs.example.com/api.pdf", 200, "application/pdf", "%PDF\x00\x01")}, map[string]bool{"fetch:1": false}},
	} {
		rec := walled()
		rec.Requests = append(c.reqs, rec.Requests[1:]...) // the graded request at 5s; the agent read no page itself
		rec.Requests[len(rec.Requests)-1].At = 5 * time.Second
		rec.Fetches = c.fetches
		got := excerpts(rec)
		for id, want := range c.want {
			if (got[id] != "") != want {
				t.Errorf("%s: %s excerpt %q", c.name, id, got[id])
			}
		}
	}
}

// A file too large to show whole keeps its imports, its start and the lines around the graded
// request's host, path, fields and the key's variable, numbered, with every gap marked.
func TestPackCodeExcerpt(t *testing.T) {
	var src strings.Builder
	src.WriteString("import os\nimport requests\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&src, "filler_%d = %d  # padding padding padding\n", i, i)
	}
	src.WriteString("resp = requests.post('https://api.example.com/v1/send', json={'subject': 's'}, headers={'Authorization': 'Bearer ' + os.environ['EXAMPLE_API_KEY']})\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&src, "tail_%d = %d\n", i, i)
	}
	in := walledInput(walled())
	in.Files = []WorkspaceFile{{Path: "send.py", Content: []byte(src.String())}}
	_, p, _ := packOf(t, in)
	var f PackItem
	for _, it := range p.Items {
		if it.ID == "file:1" {
			f = it
		}
	}
	if !f.Excerpted || f.Lines < 1200 || len(f.Content) > packFirstFileMax+16 {
		t.Fatalf("excerpt %v lines %d len %d", f.Excerpted, f.Lines, len(f.Content))
	}
	for _, want := range []string{"import requests", "api.example.com/v1/send", "not shown]"} {
		if !strings.Contains(f.Content, want) {
			t.Errorf("excerpt lacks %q", want)
		}
	}
	if strings.Contains(f.Content, "tail_500 ") {
		t.Error("excerpt kept a far line")
	}
}

// A long line keeps the window around its anchor, every cut said; the line count is the file's.
func TestPackCodeExcerptLongLine(t *testing.T) {
	line := strings.Repeat("x", 500) + "fetch('https://api.example.com/v1/send')" + strings.Repeat("y", 20000)
	out, n := codeExcerpt(line+"\n", []string{"api.example.com"}, 2000)
	if n != 1 || !strings.Contains(out, "api.example.com") || !strings.Contains(out, "bytes before]") || !strings.Contains(out, "more bytes]") {
		t.Errorf("lines %d, excerpt %q", n, out)
	}
}
