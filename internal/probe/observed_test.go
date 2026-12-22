package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// probeTarget runs the probe over s with tg, as probeSite does with its own target.
func probeTarget(t *testing.T, s *site, tg Target) (map[string]Result, *Report) {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), tg)
	cataloged(t, rep.Results)
	out := map[string]Result{}
	for _, r := range rep.Results {
		out[r.ID] = r
	}
	return out, rep
}

// pricing_text and openapi-findable record what they observed as structured values; no other
// check does. The report records the revision that probed and its target.
func TestObservedStates(t *testing.T) {
	rs, rep := probeSite(t, &site{stale: "legacy_widget_id"}, false)
	p := want(t, rs, "pricing_text", Fact).ObservedState
	if p == nil || p.Pricing == nil || p.OpenAPI != nil {
		t.Fatalf("pricing_text's observed state: %+v", p)
	}
	if got := *p.Pricing; got.Page != "http://vendor.test/pricing" || !slices.Equal(got.Prices, []string{"$0", "$49"}) || got.Count != 2 {
		t.Errorf("pricing: %+v", got)
	}
	o := want(t, rs, "openapi-findable", Fact).ObservedState
	if o == nil || o.OpenAPI == nil || o.Pricing != nil {
		t.Fatalf("openapi-findable's observed state: %+v", o)
	}
	if got := *o.OpenAPI; got != (OpenAPIState{Found: true, URL: "http://docs.vendor.test/openapi.json", Version: "3.1.0", Operations: 3, Via: ViaConfigured, Tried: 1}) {
		t.Errorf("openapi: %+v", got)
	}
	for id, r := range rs {
		if id != "pricing_text" && id != "openapi-findable" && r.ObservedState != nil {
			t.Errorf("%s has an observed state: %+v", id, r.ObservedState)
		}
	}
	if rep.SaxRev == "" {
		t.Error("no sax_rev")
	}
	if tg := rep.Target; tg == nil || tg.Main != "http://vendor.test/" || !slices.Equal(tg.Docs, []string{"http://docs.vendor.test/"}) ||
		tg.OpenAPI != "http://docs.vendor.test/openapi.json" || tg.API != "http://api.vendor.test/v1" || tg.MCP != "" {
		t.Errorf("target: %+v", rep.Target)
	}
}

// Prices that aren't text are an observed none ([], not null); a page read in part settles
// nothing, so it records no state; neither does a pricing page that isn't there.
func TestObservedPricingNoneAndUnknown(t *testing.T) {
	rs, _ := probeSite(t, &site{noPrice: true}, false)
	r := want(t, rs, "pricing_text", Fact)
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"observed_state":{"pricing":{"page":"http://vendor.test/pricing","prices":[],"count":0}}`) {
		t.Errorf("no prices: %s", b)
	}
	rs, _ = probeSite(t, &site{missingPricing: true}, false)
	if r := want(t, rs, "pricing_text", NotChecked); r.ObservedState != nil {
		t.Errorf("no pricing page: %+v", r.ObservedState)
	}
	// Prices only past the read cap: not settled.
	rs, _ = probeSite(t, &site{pricingHead: PageMaxBody + 1024}, false)
	if r := want(t, rs, "pricing_text", NotSettled); r.ObservedState != nil {
		t.Errorf("not settled kept a state: %+v", r.ObservedState)
	}
}

// openapi-findable says how it found the spec: from llms.txt's link when no spec is configured,
// and none (found false) when nothing parses.
func TestObservedOpenAPIVia(t *testing.T) {
	tg := Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"}}
	rs, _ := probeTarget(t, &site{docsLLMS: "# Vendor docs\n- [Spec](http://docs.vendor.test/openapi.json)\n"}, tg)
	if o := want(t, rs, "openapi-findable", Fact).ObservedState; o == nil || o.OpenAPI == nil || !o.OpenAPI.Found ||
		o.OpenAPI.Via != ViaLLMSTxt || o.OpenAPI.Operations != 3 {
		t.Errorf("via llms.txt: %+v", o)
	}
	// No docs root and no API: the main site's usual paths only, where nothing parses.
	rs, _ = probeTarget(t, &site{}, Target{Main: "http://vendor.test/"})
	if o := want(t, rs, "openapi-findable", Fact).ObservedState; o == nil || o.OpenAPI == nil ||
		*o.OpenAPI != (OpenAPIState{Tried: len(SpecPaths)}) {
		t.Errorf("none: %+v", o.OpenAPI)
	}
}

// The report's llms_txt: the files found, the links they list and read, the links that are gone,
// and those stale-pages flags. Not a check: the results' IDs stay the catalog's.
func TestReportLLMSTxt(t *testing.T) {
	_, rep := probeSite(t, &site{stale: "legacy_widget_id", docsLLMS: "# Vendor docs\n" +
		"- [Quickstart](http://docs.vendor.test/quickstart)\n- [Gone](http://docs.vendor.test/gone)\n- [Spec](http://docs.vendor.test/openapi.json)\n"}, false)
	ll := rep.LLMSTxt
	if ll == nil {
		t.Fatal("no llms_txt")
	}
	if !ll.Found || !slices.Equal(ll.URLs, []string{"http://docs.vendor.test/llms.txt", "http://vendor.test/llms.txt"}) ||
		!slices.Equal(ll.Tried, ll.URLs) || ll.Links != 4 || ll.LinksRead != 3 { // the https link gets no answer here
		t.Errorf("llms_txt: %+v", *ll)
	}
	if !slices.Equal(ll.DeadLinks, []string{"http://docs.vendor.test/gone"}) {
		t.Errorf("dead links: %q", ll.DeadLinks)
	}
	if !ll.StaleChecked || !slices.Equal(ll.StaleLinks, []string{"http://docs.vendor.test/quickstart"}) {
		t.Errorf("stale links: %v %q", ll.StaleChecked, ll.StaleLinks)
	}
	for _, r := range rep.Results {
		if strings.Contains(r.ID, "llms") {
			t.Errorf("llms.txt became a check: %s", r.ID)
		}
	}
}

// No llms.txt anywhere: found false, every list [] (never null), stale-pages not run without
// deprecated phrases.
func TestReportLLMSTxtNone(t *testing.T) {
	_, rep := probeTarget(t, &site{}, Target{Main: "http://api.vendor.test/v1/"})
	b, err := json.Marshal(rep.LLMSTxt)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"found":false,"urls":[],"tried":["http://api.vendor.test/llms.txt"],"unanswered":[],"links":0,"links_read":0,"dead_links":[],"stale_links":[],"stale_checked":false}`; string(b) != want {
		t.Errorf("llms_txt:\n%s\nwant\n%s", b, want)
	}
	// robots.txt keeps the probe off it: not found, and named as unanswered, so a compare can
	// tell it from a 404.
	_, rep = probeTarget(t, &site{robots: "User-agent: *\nDisallow: /llms.txt\n"}, Target{Main: "http://api.vendor.test/v1/"})
	if ll := rep.LLMSTxt; ll.Found || !slices.Equal(ll.Unanswered, []string{"http://api.vendor.test/llms.txt"}) {
		t.Errorf("refused llms.txt: %+v", *ll)
	}
}

// What wasn't settled isn't observed: a not-settled or not-checked result, or one cut by the
// deadline, drops its state.
func TestUnsettledDropsObservedState(t *testing.T) {
	ctx := context.Background()
	r := &run{ctx: ctx, rep: &Report{}}
	st := &ObservedState{Pricing: &PricingState{Page: "https://vellumtide.test/pricing", Prices: []string{}}}
	r.add(Result{ID: "pricing_text", Status: NotSettled, ObservedState: st})
	r.add(Result{ID: "pricing_text", Status: NotChecked, ObservedState: st})
	r.add(Result{ID: "pricing_text", Status: Fact, ObservedState: st})
	past, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	r.ctx = past
	r.add(Result{ID: "pricing_text", Status: Fact, ObservedState: st})
	for i, want := range []bool{false, false, true, false} {
		if got := r.rep.Results[i].ObservedState != nil; got != want {
			t.Errorf("result %d (%s): state kept %v, want %v", i, r.rep.Results[i].Status, got, want)
		}
	}
}

// A probe.json from before these fields reads as unknown (no state, no revision, no target, no
// llms_txt), never an error, and writes back without them.
func TestOldProbeJSONReadsAsUnknown(t *testing.T) {
	old := `{"schema_version":4,"results":[` +
		`{"id":"pricing_text","stage":"Choose","status":"fact","summary":"https://vellumtide.test/pricing shows prices as text: $12"},` +
		`{"id":"openapi-findable","stage":"Find","status":"fact","summary":"an OpenAPI 3.1.0 spec at https://vellumtide.test/openapi.json lists 4 operations"},` +
		`{"id":"llms-txt-standard","stage":"Find","status":"fact","summary":"found","observed":"found"}` +
		`],"exchanges":[]}`
	var rep Report
	if err := json.Unmarshal([]byte(old), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.SaxRev != "" || rep.Target != nil || rep.LLMSTxt != nil {
		t.Errorf("old report: %+v", rep)
	}
	for _, r := range rep.Results {
		if r.ObservedState != nil {
			t.Errorf("%s: %+v", r.ID, r.ObservedState)
		}
	}
	if rep.Results[2].Observed != ObservedFound {
		t.Errorf("observed: %q", rep.Results[2].Observed)
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"observed_state", "sax_rev", `"target"`, "llms_txt"} {
		if strings.Contains(string(b), k) {
			t.Errorf("written back with %s: %s", k, b)
		}
	}
}

// A pricing page cut at the read cap after its prices: the prices read, marked truncated.
func TestObservedPricingTruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pricing" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, page("Starter $15 a month, Team $60 a month. "+strings.Repeat("Plans for every team. ", PageMaxBody/20)))
	}))
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vellumtide.test/", FindChooseOnly: true})
	for _, r := range rep.Results {
		if r.ID != "pricing_text" {
			continue
		}
		if r.Status != Fact || r.ObservedState == nil || r.ObservedState.Pricing == nil {
			t.Fatalf("pricing_text: %s %+v", r.Status, r.ObservedState)
		}
		if got := *r.ObservedState.Pricing; !got.Truncated || !slices.Equal(got.Prices, []string{"$15", "$60"}) || got.Count != 2 {
			t.Errorf("pricing: %+v", got)
		}
		return
	}
	t.Fatal("no pricing_text")
}
