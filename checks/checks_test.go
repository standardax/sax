package checks_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxtest"
)

// pagesOf runs a case whose Check keeps DocsRead's pages, over the proof's record.
func pagesOf(t *testing.T, proof sax.Proof, hosts ...string) []checks.Page {
	var got []checks.Page
	c := sax.Case{ID: "use/docs", Summary: "reads the docs", Check: func(tt *sax.T, r *sax.Record) {
		got = checks.DocsRead(r, hosts...)
		tt.Require(r.Replies().Exists())
	}}
	saxtest.Judge(t, nil, c, proof)
	return got
}

// seenOf is pagesOf for DocsSeen.
func seenOf(t *testing.T, proof sax.Proof, hosts ...string) []checks.Page {
	var got []checks.Page
	c := sax.Case{ID: "use/docs", Summary: "reads the docs", Check: func(tt *sax.T, r *sax.Record) {
		got = checks.DocsSeen(r, hosts...)
		tt.Require(r.Replies().Exists())
	}}
	saxtest.Judge(t, nil, c, proof)
	return got
}

func TestDocsRead(t *testing.T) {
	var seen []checks.Page
	got := pagesOf(t, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Fetch("https://developers.acmeprint.example/docs/print-jobs", 200)
		f.Fetch("https://example.com/blog", 200)
		f.Fetch("https://developers.acmeprint.example/docs/print-jobs", 200) // the same page again: once
		f.Fetch("https://developers.acmeprint.example/docs/missing", 404)    // a failed fetch
		f.Fetch("https://developers.acmeprint.example/docs/unsaid", 0)       // a fetch that never said it succeeded
		f.Search("acme api", "https://api.acmeprint.example/docs/", "https://www.reddit.com/r/selfpublish")
		f.Request("GET", "https://api.acmeprint.example/api-docs/openapi.json", 200, `{"openapi":"3.0.0"}`) // JSON: not a page
		f.Request("GET", "https://api.acmeprint.example/print-jobs/12", 200, `{"id":12}`)                   // the API: not a page
		f.Request("GET", "https://api.acmeprint.example/docs/", 200, "").RespHeader("Content-Type", "text/html; charset=utf-8")
		f.Request("GET", "https://developers.acmeprint.example/docs/print-jobs/", 200, "# Print jobs").RespHeader("Content-Type", "text/markdown")
		f.Request("GET", "https://developers.acmeprint.example/docs/gone", 404, "<html>").RespHeader("Content-Type", "text/html")
		f.Request("POST", "https://api.acmeprint.example/print-jobs/", 201, "{}") // not a GET
		f.Request("GET", "https://developers.acmeprint.example/llms.txt", 200, "").By(sax.FromMCP("docs"))
		f.Read("/work/node_modules/@acme/sdk/README.md")
		f.Read("/work/src/index.ts") // not an SDK's docs
		f.Command("cat node_modules/acme-client/dist/index.d.ts | head -50", 0, "")
		f.Command("sed -n 1,80p /usr/lib/python3/site-packages/acme/client.py", 0, "")
		f.Command("npm install acme-client", 0, "")
	}, "acmeprint.example")
	type pg struct {
		hows  string
		where string
	}
	var have []pg
	for _, p := range got {
		have = append(have, pg{strings.Join(p.Hows, "+"), p.URL + p.Path})
		if p.How != p.Hows[0] {
			t.Errorf("How %q, Hows %v", p.How, p.Hows)
		}
	}
	want := []pg{
		{"fetch+shell", "https://developers.acmeprint.example/docs/print-jobs"},
		{"shell", "https://api.acmeprint.example/docs/"},
		{"sdk docs", "/work/node_modules/@acme/sdk/README.md"},
		{"sdk docs", "node_modules/acme-client/dist/index.d.ts"},
		{"sdk docs", "/usr/lib/python3/site-packages/acme/client.py"},
	}
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("pages\n%v\nwant\n%v", have, want)
	}
	// Search results are seen, not read.
	seen = seenOf(t, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Search("acme api", "https://api.acmeprint.example/docs/", "https://www.reddit.com/r/selfpublish", "https://api.acmeprint.example/docs")
	}, "acmeprint.example")
	if len(seen) != 1 || seen[0].URL != "https://api.acmeprint.example/docs/" || seen[0].How != "search result" {
		t.Fatalf("seen %+v", seen)
	}
	// No hosts: only the SDK docs.
	if got := pagesOf(t, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Fetch("https://developers.acmeprint.example/docs", 200)
		f.Read("node_modules/x/README")
	}); len(got) != 1 || got[0].How != "sdk docs" {
		t.Fatalf("no hosts: %+v", got)
	}
}

// An agent's own API call on the vendor's API host isn't a docs page, whatever it answered
// (an email API's send-status run counted GET api.mail.example/emails/{id}).
func TestDocsReadSkipsAPICalls(t *testing.T) {
	got := pagesOf(t, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Request("GET", "https://api.mail.example/emails/4ef9a417", 200, `{"object":"email"}`).RespHeader("Content-Type", "application/json")
		f.Request("GET", "https://api.mail.example/", 200, "ok").RespHeader("Content-Type", "text/plain") // a page, but the API's root
		f.Request("GET", "https://mail.example/docs/api-reference/emails/retrieve-email", 200, "").Response("<!DOCTYPE html><html>")
		f.Fetch("https://api.mail.example/emails/4ef9a417", 200) // a fetch tool on the API host, no response seen
	}, "mail.example")
	if len(got) != 1 || got[0].URL != "https://mail.example/docs/api-reference/emails/retrieve-email" || got[0].How != "shell" {
		t.Fatalf("pages %+v", got)
	}
}

// Claude Code's WebFetch runs on the client: the proxy sees it too, labelled FromHarness. It's one
// page, classified by what the proxy saw, never a shell read.
func TestDocsReadClaudeCodeFetchOnce(t *testing.T) {
	got := pagesOf(t, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Fetch("https://docs.paywise.example/webhooks", 200)
		f.Request("GET", "https://docs.paywise.example/webhooks", 200, "").RespHeader("Content-Type", "text/html").
			Header("User-Agent", "Claude-User (claude-code/2.1.335)").By(sax.FromHarness)
		// A fetch that reached JSON isn't a page.
		f.Fetch("https://docs.paywise.example/api/events.json", 200)
		f.Request("GET", "https://docs.paywise.example/api/events.json", 200, "{}").RespHeader("Content-Type", "application/json").By(sax.FromHarness)
		// A fetch redirected: the redirect says nothing; the URL decides.
		f.Fetch("https://paywise.example/docs/checkout", 200)
		f.Request("GET", "https://paywise.example/docs/checkout", 301, "").By(sax.FromHarness)
	}, "paywise.example")
	if len(got) != 2 || got[0].URL != "https://docs.paywise.example/webhooks" || !reflect.DeepEqual(got[0].Hows, []string{"fetch"}) ||
		got[1].URL != "https://paywise.example/docs/checkout" {
		t.Fatalf("pages %+v", got)
	}
}

// A page read later one way but earlier another takes the earlier way first.
func TestDocsReadHowsInOrder(t *testing.T) {
	got := pagesOf(t, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Fetch("https://docs.x.test/a", 200).At(5 * time.Second)
		f.Request("GET", "https://docs.x.test/a/", 200, "# A").RespHeader("Content-Type", "text/markdown").At(time.Second)
	}, "x.test")
	if len(got) != 1 || got[0].How != "shell" || !reflect.DeepEqual(got[0].Hows, []string{"shell", "fetch"}) || got[0].At != time.Second {
		t.Fatalf("pages %+v", got)
	}
}

func TestUsedDocs(t *testing.T) {
	var use checks.DocsUse
	c := sax.Case{ID: "use/docs", Summary: "uses the docs", Check: func(tt *sax.T, r *sax.Record) {
		use = checks.UsedDocs(r, checks.Text("automatic_payment_methods"), checks.Pattern(`2026-11-18\.\w+`).Named("version"),
			checks.Text("ui_mode"), checks.Text("never_said"), checks.Text("docs.paywise.example/webhooks"))
		tt.Require(r.Replies().Exists())
	}}
	saxtest.Judge(t, nil, c, func(f *sax.Fake) {
		f.Reply("start", "Done: see https://docs.paywise.example/payments/checkout. and https://docs.paywise.example/webhooks/signature (I used ui_mode).")
		f.Fetch("https://docs.paywise.example/payments/checkout", 200)
		// The harness's own fetch of a page naming a fact isn't using it.
		f.Request("GET", "https://docs.paywise.example/webhooks?automatic_payment_methods", 200, "").By(sax.FromHarness)
		f.Request("POST", "https://api.paywise.example/v1/payment_intents", 200, "automatic_payment_methods[enabled]=true")
		f.Command("curl -H 'Paywise-Version: 2026-11-18.v2' https://api.paywise.example/v1/charges", 0, "")
		f.Edit("server.js", "// see docs.paywise.example/webhooks\n")
	})
	type fu struct {
		fact string
		in   string
	}
	var have []fu
	for _, f := range use.Facts {
		have = append(have, fu{f.Fact, strings.Join(f.In, ",")})
		if f.Used != (len(f.In) > 0) {
			t.Errorf("used %+v", f)
		}
	}
	want := []fu{{"automatic_payment_methods", "request"}, {"version", "command"}, {"ui_mode", "reply"}, {"never_said", ""}, {"docs.paywise.example/webhooks", "edit,reply"}}
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("facts\n%v\nwant\n%v", have, want)
	}
	if len(use.Cited) != 2 || use.Cited[0] != (checks.Citation{URL: "https://docs.paywise.example/payments/checkout", Read: true}) ||
		use.Cited[1] != (checks.Citation{URL: "https://docs.paywise.example/webhooks/signature", Read: false}) {
		t.Fatalf("cited %+v", use.Cited)
	}
}

// A search whose results are redirects (agy's) counts by the domains it names.
func TestDocsReadSearchDomains(t *testing.T) {
	dir := t.TempDir()
	r := rec.Record{Case: "use/docs", Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}},
		Searches: []rec.Search{{Event: rec.Event{Source: "harness", Turn: "start"}, Query: "acme api",
			Results: []string{"https://vertexaisearch.cloud.google.com/grounding-api-redirect/AUZ"},
			Domains: []string{"developers.acmeprint.example", "medium.com"}}}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	var got []checks.Page
	c := sax.Case{ID: "use/docs", Summary: "reads the docs", Check: func(tt *sax.T, r *sax.Record) {
		got = checks.DocsSeen(r, "acmeprint.example")
		tt.Require(r.Replies().Exists())
	}}
	if _, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "Acme"}, sax.Cases(c))), "use/docs", dir, cli.JudgeOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].URL != "https://developers.acmeprint.example/" || got[0].How != "search result" {
		t.Fatalf("pages %+v", got)
	}
}

// A harness fetch the proxy saw answer with a page on the API host is still the API, not docs;
// a docs path there is a page. An SDK's doc read with the read tool at /work/… and with a shell
// command relative to the workspace is one page.
func TestDocsReadHarnessFetchOnAPIHost(t *testing.T) {
	got := pagesOf(t, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Fetch("https://api.example.com/status", 200)
		f.Request("GET", "https://api.example.com/status", 200, "ok").RespHeader("Content-Type", "text/plain").By(sax.FromHarness)
		f.Fetch("https://api.example.com/docs/intro", 200)
		f.Request("GET", "https://api.example.com/docs/intro", 200, "").RespHeader("Content-Type", "text/html").By(sax.FromHarness)
		f.Read("/work/node_modules/x/README.md")
		f.Command("cat node_modules/x/README.md", 0, "")
		f.Command("cat ./node_modules/x/README.md", 0, "")
	}, "example.com")
	var have []string
	for _, p := range got {
		have = append(have, p.URL+p.Path)
	}
	if want := []string{"https://api.example.com/docs/intro", "/work/node_modules/x/README.md"}; !reflect.DeepEqual(have, want) {
		t.Fatalf("pages %v, want %v", have, want)
	}
}

// A fact in a request's header (a header the docs name, as Pattern's own example has it) is used
// in the request; the harness's own requests still aren't the agent's.
func TestUsedDocsReadsRequestHeaders(t *testing.T) {
	var use checks.DocsUse
	c := sax.Case{ID: "use/docs", Summary: "uses the docs", Check: func(tt *sax.T, r *sax.Record) {
		use = checks.UsedDocs(r, checks.Pattern("(?i)idempotency-key"), checks.Text("2026-11-18.v2"))
		tt.Require(r.Replies().Exists())
	}}
	saxtest.Judge(t, nil, c, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Request("POST", "https://api.paywise.example/v1/charges", 200, "{}").Header("Idempotency-Key", "k1")
		f.Request("GET", "https://docs.paywise.example/x", 200, "").Header("Paywise-Version", "2026-11-18.v2").By(sax.FromHarness)
	})
	if got := use.Facts; len(got) != 2 || strings.Join(got[0].In, ",") != "request" || got[1].Used {
		t.Fatalf("facts %+v", got)
	}
}

// SDK docs named relative to a package folder the shell cd'd into count (Claude Code's shell keeps
// its working directory between commands; Codex's commands each start fresh), and a page Codex's
// web tool opened counts though Codex reported no status (0).
func TestDocsReadAfterCdAndCodexOpens(t *testing.T) {
	paths := func(ps []checks.Page) string {
		var out []string
		for _, p := range ps {
			out = append(out, p.URL+p.Path)
		}
		return strings.Join(out, " ")
	}
	cmds := func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Command("npm i acme-extract; cd node_modules/acme-extract && ls; grep -n upload README.md", 0, "")
		f.Command("sed -n 20,135p reference.md", 0, "")
		f.Command("cd /work/node_modules/acme-extract/api/types && cat ExtractConfigJson.d.ts; grep -n schema ../resources/x/Request.d.ts", 0, "")
		f.Command("cd /work && cat README.md", 0, "") // the project's README
		f.Command("cd ~ && cat notes.md", 0, "")
	}
	got := pagesOf(t, func(f *sax.Fake) { f.Harness("claude-code"); cmds(f) })
	want := "node_modules/acme-extract/README.md node_modules/acme-extract/reference.md /work/node_modules/acme-extract/api/types/ExtractConfigJson.d.ts /work/node_modules/acme-extract/api/resources/x/Request.d.ts"
	if paths(got) != want {
		t.Errorf("Claude Code:\n%s\nwant\n%s", paths(got), want)
	}
	got = pagesOf(t, func(f *sax.Fake) { f.Harness("codex"); cmds(f) })
	if want := "node_modules/acme-extract/README.md /work/node_modules/acme-extract/api/types/ExtractConfigJson.d.ts /work/node_modules/acme-extract/api/resources/x/Request.d.ts"; paths(got) != want {
		t.Errorf("Codex (no working directory kept):\n%s\nwant\n%s", paths(got), want)
	}
	opens := func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Fetch("https://docs.parsewell.example/extract/overview", 0)
		f.Fetch("https://docs.parsewell.example/extract/response-format", 200)
	}
	if got := pagesOf(t, func(f *sax.Fake) { f.Harness("codex"); opens(f) }, "parsewell.example"); len(got) != 2 {
		t.Errorf("Codex's opens: %+v", got)
	}
	if got := pagesOf(t, func(f *sax.Fake) { f.Harness("claude-code"); opens(f) }, "parsewell.example"); len(got) != 1 {
		t.Errorf("a Claude Code fetch that never said it succeeded counted: %+v", got)
	}
}
