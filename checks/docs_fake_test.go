package checks_test

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
)

// DocsRead leaves out a site's files for crawlers (robots.txt, sitemaps); llms.txt is docs.
func TestDocsReadSkipsCrawlerFiles(t *testing.T) {
	var got []string
	onFake(t, func(f *sax.Fake) {
		f.Request("GET", "https://docs.vendor.test/robots.txt", 200, "").RespHeader("Content-Type", "text/plain").Response("User-agent: *")
		f.Request("GET", "https://docs.vendor.test/sitemap-0.xml", 200, "").RespHeader("Content-Type", "text/plain").Response("<urlset/>")
		f.Fetch("https://docs.vendor.test/sitemap.xml", 200)
		f.Request("GET", "https://docs.vendor.test/llms.txt", 200, "").RespHeader("Content-Type", "text/plain").Response("# Vendor")
	}, func(r *sax.Record) {
		for _, p := range checks.DocsRead(r, "docs.vendor.test") {
			got = append(got, p.URL)
		}
	})
	if !reflect.DeepEqual(got, []string{"https://docs.vendor.test/llms.txt"}) {
		t.Errorf("got %v", got)
	}
}

// UsedDocs: a page saved as fetched isn't the agent's edit; an edit tool's /work/ path is read
// from the workspace.
func TestUsedDocsSavedPageAndWorkPaths(t *testing.T) {
	page := "<html>Use automatic_payment_methods.</html>"
	var use checks.DocsUse
	onFake(t, func(f *sax.Fake) {
		f.Request("GET", "https://docs.vendor.test/pay", 200, "").Response(page)
		f.Command("curl -s https://docs.vendor.test/pay > notes.html", 0, "")
		f.Edit("notes.html", page+"\n")
		f.Edit("/work/pay.py", "stripe.PaymentIntent.create(idempotency_window=1)")
	}, func(r *sax.Record) {
		use = checks.UsedDocs(r, checks.Text("automatic_payment_methods"), checks.Text("idempotency_window"))
	})
	if use.Facts[0].Used || !reflect.DeepEqual(use.Facts[1].In, []string{"edit"}) {
		t.Errorf("facts %+v", use.Facts)
	}
}

// Rules: a repeated header uses (or has) a value when any of its values is it; an escaped "/"
// stays inside its path segment.
func TestRuleRepeatedValuesAndEscapedPaths(t *testing.T) {
	hosts := []string{"api.vendor.test"}
	var dep, miss, esc []checks.RuleHit
	onFake(t, func(f *sax.Fake) {
		f.Request("GET", "https://api.vendor.test/v1/a", 200, "").Header("X-Version", "2026-01").Header("X-Version", "2024-01")
		f.Request("GET", "https://api.vendor.test/v1/b", 200, "").Header("X-Version", "2024-01").Header("X-Version", "2023-01")
		f.Request("GET", "https://api.vendor.test/v1/files/a%2Fb", 200, "")
	}, func(r *sax.Record) {
		dep = checks.Deprecated(r, hosts, checks.Rule{Header: "X-Version", Value: "2024-01"})
		miss = checks.Missing(r, hosts, checks.Rule{Header: "X-Version", Value: "2026-01"})
		esc = checks.Deprecated(r, hosts, checks.Rule{Endpoint: "GET /v1/files/{id}"}, checks.Rule{Endpoint: "GET /v1/files/a/b"})
	})
	if len(dep) != 2 || dep[0].Got != "2024-01" {
		t.Errorf("deprecated %+v", dep)
	}
	if len(miss) != 2 || miss[0].Endpoint != "GET /v1/b" || miss[0].Got != "2024-01, 2023-01" {
		t.Errorf("missing %+v", miss)
	}
	if len(esc) != 1 || esc[0].Rule.Endpoint != "GET /v1/files/{id}" {
		t.Errorf("escaped %+v", esc)
	}
}

// AuthAnswer.Body is cut at a character's boundary.
func TestAuthAnswerBodyRuneCut(t *testing.T) {
	var as []checks.AuthAnswer
	onFake(t, func(f *sax.Fake) {
		f.Request("GET", "https://api.vendor.test/v1/x", 401, "").Response("a" + strings.Repeat("é", 2000))
	}, func(r *sax.Record) { as = checks.AuthAnswers(r, vendorCred) })
	if len(as) != 1 || !utf8.ValidString(as[0].Body) || len(as[0].Body) != 2047 {
		t.Errorf("body: %d bytes, valid %v", len(as[0].Body), utf8.ValidString(as[0].Body))
	}
}
