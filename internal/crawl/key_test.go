package crawl

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// The crawler's key is scrubbed after sax's own decoding and cleaning, before any cut, from
// everything a crawl writes: a page whose path decodes to it isn't kept, a title holding it through
// an HTML character reference, an excerpt holding it split by a format character across the cut, a
// dropped page's path re-escaped around it across crawl.json's cut, a call line and the error.
func TestCrawlKeyScrubbedAfterNormalization(t *testing.T) {
	key := "Fc-" + strings.Repeat("aB3", 8)
	escaped := "%46" + key[1:]                           // a letter percent-escaped: decodes to the key
	entity := "Fc-&#97;" + key[4:]                       // a character reference: unescapes to the key
	split := key[:5] + "​" + key[5:]                     // a format character: the cleaning drops it
	long := "/a b/" + strings.Repeat("x", 160) + escaped // re-escaped: the space forces it
	body := "<!doctype html><html><head><title>Guide " + entity + "</title></head><body><main>" +
		strings.Repeat("Acme ", 115) + split + " tail</main></body></html>"
	c := &fakeCrawler{err: errors.New("the service said " + split), res: Result{Stopped: "done", Pages: []Page{
		{URL: "https://acme.example/docs/" + escaped, Status: 200, Body: []byte(body)},
		{URL: "https://acme.example/guide", Status: 200, Body: []byte(body)},
		{URL: "https://other.example" + long, Status: 200, Body: []byte(body)},
	}, Evidence: []Line{{Kind: "call", Method: "GET", Path: "/v2/crawl/" + split, Status: 200}}}}
	inv, ev, err := Run(context.Background(), c, Options{Crawler: "fake", Scope: testScope(t), Key: Key(key),
		Limits: Limits{MaxPages: 10, MaxBytes: 1 << 20}})
	if inv == nil || len(inv.Pages) != 1 || inv.Pages[0].URL != "https://acme.example/guide" || inv.Skipped["out_of_scope"] != 2 {
		t.Fatalf("inventory: %+v", inv)
	}
	b, _ := json.Marshal([]any{inv, ev, err.Error()})
	for _, part := range []string{key, key[:12]} {
		if strings.Contains(string(b), part) {
			t.Errorf("%q in %s", part, b)
		}
	}
	if !strings.Contains(inv.Pages[0].Title, "[redacted]") {
		t.Errorf("title %q", inv.Pages[0].Title)
	}
}

// Without a key, a crawler's lines are kept as they were; crawl.json keeps only a stop sax knows.
func TestCrawlUnknownStopWithoutKey(t *testing.T) {
	c := &fakeCrawler{res: Result{Stopped: "weird", Evidence: []Line{{Kind: "call", Method: "GET", Path: "/v2/crawl/{id}", Status: 200}}}}
	_, ev, _ := Run(context.Background(), c, Options{Crawler: "fake", Scope: testScope(t), Limits: Limits{MaxPages: 1, MaxBytes: 1}})
	if ev.Stopped != "" || len(ev.Lines) != 1 || ev.Lines[0].Path != "/v2/crawl/{id}" {
		t.Errorf("evidence %+v", ev)
	}
}

// A key the crawl's own lowercasing of a host would rebuild isn't listed; one across the 4 KiB
// window's cut, joined by a character reference, isn't kept.
func TestCrawlKeyAcrossCuts(t *testing.T) {
	key := "fc-0123456789abcdef0123"
	entity := "&#102;" + key[1:]
	wide := "<html><body><main>sk-" + strings.Repeat("A", 4070) + "," + entity + " tail</main></body></html>"
	c := &fakeCrawler{res: Result{Stopped: "done", Pages: []Page{
		{URL: "https://" + strings.ToUpper(key) + ".acme.example/x", Status: 200, Body: []byte("<html>x</html>")},
		{URL: "https://acme.example/wide", Status: 200, Body: []byte(wide)},
	}}}
	inv, ev, _ := Run(context.Background(), c, Options{Crawler: "fake", Scope: testScope(t), Key: Key(key),
		Limits: Limits{MaxPages: 10, MaxBytes: 32 << 20}})
	b, _ := json.Marshal([]any{inv, ev})
	if strings.Contains(string(b), key[:12]) || len(ev.OffScopeHosts) != 0 {
		t.Errorf("%.2000s", b)
	}
}

// A hosted job's page over 4 MiB, cut by the service's redaction 15 decoded characters into the
// key (written with a character reference, which that redaction doesn't know), leaves none of it.
func TestCrawlKeyAtAHostedBodysCut(t *testing.T) {
	key := "fc-0123456789abcdef0123"
	head := "<html><body><!--" + strings.Repeat("p", PageMaxBody) + "--><main><p>Acme docs "
	head = head[:PageMaxBody-200] + "--><main><p>Acme docs " // the comment closed, the text near the cut
	body := head + strings.Repeat("x", PageMaxBody-len(head)-21) + " &#102;" + key[1:] + " tail</p></main></body></html>"
	if cut := body[:PageMaxBody]; !strings.HasSuffix(cut, "&#102;"+key[1:15]) {
		t.Fatalf("the cut ends %q", cut[len(cut)-30:])
	}
	s := &Service{Price: testPrice, Budget: Micros(1), Key: Key(key), Resolve: publicResolve,
		Run: func(context.Context, ServiceJob, func([]Line)) (JobResult, error) {
			return JobResult{Completed: true, Returned: 1, Result: Result{Stopped: "done",
				Pages: []Page{{URL: "https://acme.example/big", Status: 200, Body: []byte(body)}}}}, nil
		}}
	inv, ev, err := Run(context.Background(), s, Options{Crawler: "fake", Scope: testScope(t), Seeds: []string{"https://acme.example/"},
		Key: Key(key), Limits: Limits{MaxPages: 10, MaxBytes: 32 << 20}})
	if err != nil || inv == nil || len(inv.Pages) != 1 {
		t.Fatalf("err %v, inventory %+v", err, inv)
	}
	b, _ := json.Marshal([]any{inv, ev})
	if strings.Contains(string(b), key[:12]) {
		t.Errorf("%.400s", inv.Pages[0].Excerpt)
	}
}
