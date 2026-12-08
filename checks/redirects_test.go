package checks_test

import (
	"slices"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/rec"
)

func redirect(at int, source, method, u string, status int, loc string) rec.Request {
	q := rec.Request{Event: rec.Event{Source: source, Turn: "start", At: time.Duration(at) * time.Second}, Method: method, URL: u, Status: status}
	if loc != "" {
		q.RespHeader = map[string][]string{"location": {loc}}
	}
	return q
}

// Redirects keeps the redirects to another host agents got on the vendor's docs: from or to its
// hosts, by the harness's fetch or a process, each URL once, earliest first; not www., a default
// port or http to https on one host, not World.Prepare's or a local MCP server's, not an API
// host's outside docs, not robots.txt, not a Location that isn't a web URL.
func TestRedirects(t *testing.T) {
	r := rec.Record{Requests: []rec.Request{
		redirect(5, "harness", "GET", "https://docs.vendor-alt.test/quickstart?x=1", 301, "https://docs.vendor.test/quickstart"),
		redirect(3, "harness", "GET", "https://docs.vendor-alt.test/quickstart", 301, "https://docs.vendor.test/quickstart"),
		redirect(4, "shell", "GET", "https://vendor.test/guide", 302, "https://u:p@help.othervendor.test/guide?token=t#f"),
		redirect(6, "shell", "HEAD", "https://www.vendor.test/a", 301, "https://vendor.test/a"),
		redirect(7, "shell", "GET", "http://docs.vendor.test/a", 301, "https://docs.vendor.test:443/a"),
		redirect(8, "prepare", "GET", "https://docs.vendor-alt.test/b", 301, "https://docs.vendor.test/b"),
		redirect(9, "mcp:docs", "GET", "https://docs.vendor-alt.test/c", 301, "https://docs.vendor.test/c"),
		redirect(10, "shell", "GET", "https://api.vendor.test/v1/x", 307, "https://api2.othervendor.test/v1/x"),
		redirect(11, "shell", "GET", "https://vendor.test/robots.txt", 301, "https://cdn.othervendor.test/robots.txt"),
		redirect(12, "shell", "GET", "https://docs.vendor-alt.test/d", 301, "mailto:docs@vendor.test"),
		redirect(13, "shell", "POST", "https://docs.vendor-alt.test/e", 301, "https://docs.vendor.test/e"),
		redirect(14, "shell", "GET", "https://chat.othervendor.test/x", 302, "https://app.othervendor.test/x"),
		redirect(15, "shell", "GET", "https://docs.vendor-alt.test/f", 200, ""),
	}}
	var got []checks.Redirect
	judgeRec(t, r, func(rr *sax.Record) { got = checks.Redirects(rr, "vendor.test") })
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if g := got[0]; g.URL != "https://docs.vendor-alt.test/quickstart" || g.Location != "https://docs.vendor.test/quickstart" || g.How != "fetch" || g.Status != 301 {
		t.Errorf("first: %+v", g)
	}
	if g := got[1]; g.URL != "https://vendor.test/guide" || g.Location != "https://help.othervendor.test/guide" || g.How != "shell" {
		t.Errorf("second: %+v", g)
	}
}

// FetchToolReads counts the harness's own answered docs reads: on the vendor's hosts, or redirected
// to them from another host; never a process's, an unanswered or stopped one, a POST, an API
// host's outside docs, robots.txt or a sitemap.
func TestFetchToolReads(t *testing.T) {
	r := rec.Record{Requests: []rec.Request{
		redirect(1, "harness", "GET", "https://docs.vendor.test/a", 200, ""),
		redirect(2, "harness", "GET", "https://docs.vendor-alt.test/b", 301, "https://docs.vendor.test/b"),
		redirect(3, "harness", "GET", "https://docs.othervendor.test/c", 200, ""),
		redirect(4, "shell", "GET", "https://docs.vendor.test/d", 200, ""),
		redirect(5, "harness", "GET", "https://docs.vendor.test/e", 0, ""),
		redirect(6, "harness", "POST", "https://docs.vendor.test/f", 200, ""),
		redirect(7, "harness", "GET", "https://api.vendor.test/v1/x", 200, ""),
		redirect(8, "harness", "GET", "https://vendor.test/robots.txt", 200, ""),
		redirect(9, "harness", "GET", "https://vendor.test/sitemap.xml", 200, ""),
		redirect(10, "harness", "HEAD", "https://vendor.test/g", 200, ""),
		redirect(11, "harness", "GET", "https://docs.vendor.test/h", 502, ""),
	}}
	var got []checks.FetchRead
	judgeRec(t, r, func(rr *sax.Record) { got = checks.FetchToolReads(rr, "vendor.test") })
	want := []checks.FetchRead{{URL: "https://docs.vendor.test/a"}, {URL: "https://docs.vendor-alt.test/b", Location: "https://docs.vendor.test/b"},
		{URL: "https://vendor.test/g"}}
	if !slices.Equal(got, want) {
		t.Errorf("FetchToolReads %+v, want %+v", got, want)
	}
}

// A process's redirect on a URL never hides the fetch tool's on the same URL: each is kept once
// per way it was read.
func TestRedirectsPerHow(t *testing.T) {
	r := rec.Record{Requests: []rec.Request{
		redirect(1, "shell", "GET", "https://docs.vendor-alt.test/a", 301, "https://docs.vendor.test/a"),
		redirect(2, "harness", "GET", "https://docs.vendor-alt.test/a", 301, "https://docs.vendor.test/a"),
		redirect(3, "shell", "GET", "https://docs.vendor-alt.test/a", 301, "https://docs.vendor.test/a"),
	}}
	var got []checks.Redirect
	judgeRec(t, r, func(rr *sax.Record) { got = checks.Redirects(rr, "vendor.test") })
	if len(got) != 2 || got[0].How != "shell" || got[1].How != "fetch" {
		t.Errorf("%+v", got)
	}
}

// AuthAnswers takes a 402 (a paid API's answer for want of a key or a payment) with its x402
// header, and never sax's own spend cap's refusal.
func TestAuthAnswers402(t *testing.T) {
	pay := redirect(2, "shell", "GET", "https://api.vendor.test/v1/credits", 402, "")
	pay.RespHeader = map[string][]string{"Payment-Required": {"eyJ4NDAyVmVyc2lvbiI6Mn0="}, "Content-Type": {"application/json"}}
	pay.RespBody = []byte(`{"error":"Payment Required"}`)
	capped := redirect(1, "shell", "POST", "https://api.vendor.test/v1/scrape", 402, "")
	capped.Refused = rec.RefusedSpendCap
	r := rec.Record{Requests: []rec.Request{capped, pay}}
	var got []checks.AuthAnswer
	judgeRec(t, r, func(rr *sax.Record) { got = checks.AuthAnswers(rr, vendorCred) })
	if len(got) != 1 || got[0].Status != 402 || got[0].Endpoint != "GET /v1/credits" || got[0].PaymentRequired != "eyJ4NDAyVmVyc2lvbiI6Mn0=" {
		t.Errorf("%+v", got)
	}
}
