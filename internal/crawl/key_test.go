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

// A crawler's lines, and a known stop only, without a key change nothing.
func TestCrawlNoKeyNoChange(t *testing.T) {
	c := &fakeCrawler{res: Result{Stopped: "weird", Evidence: []Line{{Kind: "call", Method: "GET", Path: "/v2/crawl/{id}", Status: 200}}}}
	_, ev, _ := Run(context.Background(), c, Options{Crawler: "fake", Scope: testScope(t), Limits: Limits{MaxPages: 1, MaxBytes: 1}})
	if ev.Stopped != "" || len(ev.Lines) != 1 || ev.Lines[0].Path != "/v2/crawl/{id}" {
		t.Errorf("evidence %+v", ev)
	}
}
